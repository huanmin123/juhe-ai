package gatewayaccounteffects

import (
	"strconv"
	"testing"
	"time"
)

// 16 个请求同时到达。用原子准入的串行顺序模拟竞争，一波全部申请完才
// 释放。每波假设用时 1 秒，忙请求下一波再试。未模拟真实网络和网关排队。
func TestKeyModelLimitComparison(t *testing.T) {
	const arrivals = 16
	if KeyModelForegroundLimit != 4 {
		t.Fatal("对照基线要求正式前台上限为 4")
	}
	for _, limit := range []int{KeyModelForegroundLimit, 8} {
		for _, scenario := range []string{"healthy", "upstream_limit_4", "first_wave_failure"} {
			t.Run(scenario+"/limit_"+strconv.Itoa(limit), func(t *testing.T) {
				ctx := t.Context()
				store, server, _ := redisStoreForTest(t)
				client, err := store.clientForUse(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if limit != KeyModelForegroundLimit {
					// 仅实验组替换准入 Lua 的 ARGV[3]，其余操作沿用原脚本与参数。
					store.evalRunner = func(script string, keys, args []string) (any, error) {
						if script == admitKeyModelForegroundScript {
							if args[2] != strconv.Itoa(KeyModelForegroundLimit) {
								t.Fatalf("准入脚本的限额参数已改变 %v", args)
							}
							args = append([]string(nil), args...)
							args[2] = strconv.Itoa(limit)
						}
						return client.Eval(ctx, script, keys, toAnySlice(args)).Result()
					}
				}
				route := GatewayKeyModelCapability{Capability: testCapability()}
				pending := make([]string, arrivals)
				for i := range pending {
					pending[i] = "req-" + strconv.Itoa(i)
				}
				var waves, peak, firstBusy, firstRejected, successes, rejected, failed int
				for len(pending) > 0 {
					waves++
					var permits []KeyModelForegroundPermit
					var waiting []string
					for _, id := range pending {
						result, err := store.AdmitForeground(ctx, route, id)
						if err != nil {
							t.Fatal(err)
						}
						switch result.Status {
						case ForegroundAdmitted:
							permits = append(permits, *result.Permit)
						case ForegroundBusy:
							waiting = append(waiting, id)
						default:
							t.Fatalf("非预期准入状态 %s", result.Status)
						}
					}
					if len(permits) != min(len(pending), limit) {
						t.Fatalf("第 %d 波在途 %d，待申请 %d，上限 %d", waves, len(permits), len(pending), limit)
					}
					if waves == 1 {
						firstBusy = len(waiting)
					}
					peak = max(peak, len(permits))
					for i, permit := range permits {
						switch {
						case scenario == "first_wave_failure":
							failed++
						case scenario == "upstream_limit_4" && i >= 4:
							rejected++
							if waves == 1 {
								firstRejected++
							}
						default:
							successes++
						}
						if released, err := store.ReleaseForeground(ctx, permit); err != nil || !released {
							t.Fatalf("释放 %s 未成功，err=%v", permit.AttemptID, err)
						}
						if server.Exists(store.keys.AdmissionLease(permit.CapabilityHash, permit.AttemptID)) {
							t.Fatalf("租约未释放 %s", permit.AttemptID)
						}
					}
					if server.Exists(store.keys.Admission(permits[0].CapabilityHash)) {
						t.Fatal("本波结束后仍有在途许可")
					}
					pending = waiting
					// 故障组只测首波已暴露的请求数，不推演后续熔断和恢复。
					if scenario == "first_wave_failure" {
						break
					}
				}
				t.Logf("上限=%d 首波放行=%d 首波忙=%d 峰值=%d 成功=%d 首波429=%d 模拟429总计=%d 故障=%d 未发送=%d 模拟耗时=%s（每波1s）",
					limit, arrivals-firstBusy, firstBusy, peak, successes, firstRejected, rejected, failed, len(pending), time.Duration(waves)*time.Second)
				if firstBusy != arrivals-limit || peak != limit || successes+rejected+failed+len(pending) != arrivals {
					t.Fatal("首波准入、峰值或请求总数不符")
				}
				switch scenario {
				case "healthy":
					if waves != arrivals/limit || successes != arrivals {
						t.Fatal("健康波次或成功数不符")
					}
				case "upstream_limit_4":
					if waves != arrivals/limit || firstRejected != limit-4 || rejected != waves*(limit-4) || successes != waves*4 {
						t.Fatal("上游限流结果不符")
					}
				case "first_wave_failure":
					if waves != 1 || failed != limit || len(pending) != firstBusy {
						t.Fatal("首波故障暴露数不符")
					}
				}
			})
		}
	}
}

func TestKeyModelLimitComparisonScope(t *testing.T) {
	store, server, _ := redisStoreForTest(t)
	ctx := t.Context()
	var permits []KeyModelForegroundPermit
	check := func(route GatewayKeyModelCapability, id string, want KeyModelForegroundDecision) {
		t.Helper()
		result, err := store.AdmitForeground(ctx, route, id)
		if err != nil || result.Status != want {
			t.Fatalf("%s 准入状态 %s，预期 %s，err=%v", id, result.Status, want, err)
		}
		if result.Permit != nil {
			permits = append(permits, *result.Permit)
		}
	}
	route := GatewayKeyModelCapability{AccountID: "child-a", Capability: testCapability()}
	for i := range KeyModelForegroundLimit {
		check(route, "fill-"+strconv.Itoa(i), ForegroundAdmitted)
	}
	route.AccountID = "child-b"
	check(route, "shared-source", ForegroundBusy)
	anotherModel := route
	anotherModel.Capability.ClientModel = "second-model"
	check(anotherModel, "other-model", ForegroundBusy)
	anotherSource := route
	anotherSource.Capability.CredentialSourceAccountID = "second-source"
	check(anotherSource, "other-source", ForegroundAdmitted)
	for _, permit := range permits {
		if released, err := store.ReleaseForeground(ctx, permit); err != nil || !released {
			t.Fatalf("释放 %s 未成功，err=%v", permit.AttemptID, err)
		}
	}
	if err := store.RecordCompleteSuccess(ctx, route); err != nil {
		t.Fatal(err)
	}
	var modelPermits []KeyModelForegroundPermit
	for i := 0; i < KeyModelForegroundLimit; i++ {
		result, err := store.AdmitForeground(ctx, anotherModel, "verified-model-"+strconv.Itoa(i))
		if err != nil || result.Status != ForegroundAdmitted || result.Permit == nil {
			t.Fatalf("verified model admit %d = %+v err=%v", i, result, err)
		}
		modelPermits = append(modelPermits, *result.Permit)
	}
	if result, err := store.AdmitForeground(ctx, anotherModel, "verified-model-overflow"); err != nil || result.Status != ForegroundBusy {
		t.Fatalf("verified model overflow = %+v err=%v", result, err)
	}
	for _, permit := range modelPermits {
		if released, err := store.ReleaseForeground(ctx, permit); err != nil || !released {
			t.Fatalf("释放 verified model %s 未成功，err=%v", permit.AttemptID, err)
		}
	}
	for _, permit := range permits {
		if server.Exists(store.keys.Admission(permit.AdmissionHash)) {
			t.Fatal("仍有未释放的许可")
		}
	}
}
