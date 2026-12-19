package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	effects "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// 在虚拟时间中控制各账户的可用时刻。只读提示、原子准入和 HTTP 出站分别计数，
// 让位、重新获取、RPM 冲正和等待计时均由真实引擎执行。
type foregroundBusyFixture struct {
	effects.KeyModelRuntimeStore
	fakeLocks
	t161RPMCountingStore
	t                       *testing.T
	engine                  *Engine
	args                    FetchFirstAvailableUpstreamArgs
	start                   time.Time
	busyFor                 map[string]time.Duration
	lock                    func(int) (*AccountLockStateView, error)
	lockReads, peeks, sends int
	falseReady              bool
	peek                    func(string) (effects.KeyModelForegroundDecision, error)
}

func newForegroundBusyFixture(t *testing.T, ids ...string) *foregroundBusyFixture {
	t.Helper()
	engine, driver, _ := newTestEngine(t)
	pool := upstreamhttp.NewClientPool()
	t.Cleanup(pool.CloseIdleConnections)
	client, err := pool.Client("", upstreamhttp.TransportOptions{DialGuard: engine.Transport.DialGuard})
	if err != nil {
		t.Fatal(err)
	}
	driver.urlByAccount = map[string][]string{}
	for _, id := range []string{"a", "b", "rpm"} {
		driver.urlByAccount[id] = []string{"https://" + id + ".invalid/v1/chat/completions"}
	}
	h := &foregroundBusyFixture{
		t: t, engine: engine, start: time.Now(),
		args:                 dispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), nil),
		KeyModelRuntimeStore: engine.KeyModelStore,
		busyFor:              map[string]time.Duration{"a": time.Minute},
	}
	h.candidates(ids...)
	h.args.RequestCoordination.ServerRetryBudget.WaitBudgetMs = 270_000
	h.args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	h.args.Settings.TextNonStreamFirstResponseTimeoutSeconds = 600
	withWallBudgetMs(t, &h.args, h.start.UnixMilli(), 720_000)
	client.Transport = h
	engine.Transport.ClientPool = pool
	engine.Concurrency, engine.KeyModel, engine.KeyModelStore, engine.Locks = h, h, h, h
	return h
}

func (h *foregroundBusyFixture) candidates(ids ...string) {
	h.args.Accounts = nil
	for _, id := range ids {
		a := revisedSingleKeyTestAccount(id)
		a.RPMLimit = 20
		h.args.Accounts = append(h.args.Accounts, a)
	}
}

func (h *foregroundBusyFixture) TryAcquireAsync(ctx context.Context, id string, limit int, opts AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	if id == "rpm" {
		return (&t302RPMFullStore{}).TryAcquireAsync(ctx, id, limit, opts)
	}
	return h.t161RPMCountingStore.TryAcquireAsync(ctx, id, limit, opts)
}

func (h *foregroundBusyFixture) FindStateAsync(context.Context, string) (*AccountLockStateView, error) {
	h.lockReads++
	if h.lock != nil {
		return h.lock(h.lockReads)
	}
	return nil, nil
}

func (h *foregroundBusyFixture) Prepare(_ context.Context, _ effects.KeyModelRuntimeStore, in effects.PrepareGatewayKeyModelAttemptInput) (effects.GatewayKeyModelAttemptPreparation, error) {
	hash, err := effects.CapabilityHash(in.Route.Capability)
	status := effects.AttemptPreparationAdmitted
	if time.Since(h.start) < h.busyFor[in.Route.AccountID] {
		status = effects.AttemptPreparationBusy
	}
	return effects.GatewayKeyModelAttemptPreparation{Status: status, CapabilityHash: hash}, err
}

func (h *foregroundBusyFixture) PeekForeground(_ context.Context, route effects.GatewayKeyModelCapability) (effects.KeyModelForegroundDecision, error) {
	h.peeks++
	h.checkSlots(0)
	if h.peek != nil {
		return h.peek(route.AccountID)
	}
	if h.falseReady && h.peeks == 1 {
		return effects.ForegroundAdmitted, nil // 看见空位，重新申请时已被其他请求占用。
	}
	if time.Since(h.start) < h.busyFor[route.AccountID] {
		return effects.ForegroundBusy, nil
	}
	return effects.ForegroundAdmitted, nil
}

func (h *foregroundBusyFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	h.sends++
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"chatcmpl-ok"}`)), Request: req,
	}, nil
}

func (h *foregroundBusyFixture) checkSlots(sent int) {
	h.t.Helper()
	acquires, consumes, refunds := h.countsWithRefunds()
	if acquires+consumes-refunds != sent || h.releases != sent || h.sends != sent ||
		h.args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != sent {
		h.t.Fatalf("占槽 %d 补扣 %d 冲正 %d 已发释放 %d HTTP 出站 %d，预期真实出站 %d", acquires, consumes, refunds, h.releases, h.sends, sent)
	}
}

func (h *foregroundBusyFixture) dispatch(wantAccount string) error {
	h.t.Helper()
	result, err := h.engine.FetchFirstAvailableUpstream(h.args.Signal, h.args)
	if err != nil {
		if wantAccount != "" {
			h.t.Fatalf("预期 %s 成功，实际 %v", wantAccount, err)
		}
		h.checkSlots(0)
		return err
	}
	_ = result.Response.Body.Close()
	result.ReleaseConcurrency()
	h.checkSlots(1)
	if wantAccount == "" || result.Account.ID != wantAccount {
		h.t.Fatalf("预期账户 %q，实际 %q", wantAccount, result.Account.ID)
	}
	return nil
}

func TestForegroundBusyYieldsBeforeWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a", "b")
		h.dispatch("b")
		if elapsed := time.Since(h.start); elapsed != 0 || h.peeks != 0 || h.refunds != 1 {
			t.Fatalf("下一账户可用时应直接让位，耗时 %v，复查 %d，冲正 %d", elapsed, h.peeks, h.refunds)
		}
	})
}

func TestForegroundBusyReadonlyWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a", "b")
		h.busyFor["b"] = time.Minute
		err := h.dispatch("")
		var attempt *UpstreamAttemptError
		if !errors.As(err, &attempt) || attempt.LastAttempt == nil || attempt.LastAttempt.UpstreamURL != "account:key_model_unavailable" {
			t.Fatalf("纯繁忙应保留模型暂不可用归因，实际 %v", err)
		}
		waited := h.args.RequestCoordination.ServerRetryBudget.ElapsedMs(nil)
		if elapsed := time.Since(h.start); elapsed != 10*time.Second || waited != 10_000 {
			t.Fatalf("两个繁忙候选应共用 10 秒且只累计一次，耗时 %v，零可派发 %dms", elapsed, waited)
		}
		if h.peeks < 15 || h.peeks > 32 || h.lockReads > 4 || h.acquires != 2 {
			t.Fatalf("持续繁忙时只能做轻量复查，复查 %d，查锁 %d，占槽 %d", h.peeks, h.lockReads, h.acquires)
		}
	})
}

func TestForegroundBusyLosesRaceThenRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a")
		h.falseReady = true
		h.busyFor["a"] = time.Second
		h.dispatch("a")
		if elapsed := time.Since(h.start); elapsed < time.Second || elapsed > 2*time.Second || h.acquires != 3 || h.refunds != 2 {
			t.Fatalf("空位提示不能绕过原子准入，耗时 %v，占槽 %d，冲正 %d", elapsed, h.acquires, h.refunds)
		}
	})
}

func TestForegroundBusyRecheckOutcomes(t *testing.T) {
	for _, tc := range []string{"已屏蔽", "存储异常", "空位提示迟到", "轮到第二个候选"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newForegroundBusyFixture(t, "a")
				h.peek = func(id string) (effects.KeyModelForegroundDecision, error) {
					switch tc {
					case "已屏蔽":
						return effects.ForegroundBlocked, nil
					case "存储异常":
						return "", errors.New("peek unavailable")
					case "空位提示迟到":
						time.Sleep(100 * time.Millisecond)
						return effects.ForegroundAdmitted, nil
					default:
						if id == "b" {
							return effects.ForegroundAdmitted, nil
						}
						return effects.ForegroundBusy, nil
					}
				}
				if tc == "轮到第二个候选" {
					h.candidates("a", "b")
					h.busyFor["b"] = 200 * time.Millisecond
					h.dispatch("b")
					if h.peeks != 2 || h.acquires != 3 {
						t.Fatalf("应轮询前两个候选并只重占 b，复查 %d 占槽 %d", h.peeks, h.acquires)
					}
					return
				}
				if tc == "空位提示迟到" {
					withWallBudgetMs(t, &h.args, h.start.UnixMilli(), 32_150)
				}
				var attempt *UpstreamAttemptError
				if err := h.dispatch(""); !errors.As(err, &attempt) || h.peeks != 1 || h.acquires != 1 || h.refunds != 1 {
					t.Fatalf("不可用的提示不能重占或发送，err=%v peeks=%d acquires=%d refunds=%d", err, h.peeks, h.acquires, h.refunds)
				}
			})
		})
	}
}

func TestForegroundBusyCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.args.Signal = ctx
		time.AfterFunc(250*time.Millisecond, cancel)
		err := h.dispatch("")
		var abort *UpstreamRequestAbortedError
		if !errors.As(err, &abort) || h.refunds != 1 || time.Since(h.start) != 250*time.Millisecond {
			t.Fatalf("等待取消应立即结束，耗时 %v，冲正 %d，错误 %v", time.Since(h.start), h.refunds, err)
		}
		time.Sleep(time.Second)
		if got := h.args.RequestCoordination.ServerRetryBudget.ElapsedMs(nil); got != 250 {
			t.Fatalf("取消后等待计时未停止，已累计 %dms", got)
		}
	})
}

func TestForegroundBusyProtectedCandidate(t *testing.T) {
	for _, tc := range []string{"锁死", "锁读取失败", "SSE", "协议指定SSE", "亲和", "族锁", "指定目标", "速度预占"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newForegroundBusyFixture(t, "a", "b")
				h.busyFor["a"] = time.Second
				switch tc {
				case "锁死":
					h.lock = func(int) (*AccountLockStateView, error) {
						return &AccountLockStateView{BlocksCrossAccount: true, Generation: 1, IncidentID: "incident"}, nil
					}
				case "锁读取失败":
					h.lock = func(read int) (*AccountLockStateView, error) {
						if read == 1 {
							return nil, errors.New("lock read failed")
						}
						return nil, nil
					}
				case "SSE":
					h.args.Req = newTestRequest(t, `{"model":"gpt-test","stream":true}`)
				case "亲和":
					h.args.SessionAffinityOwnerAccountID = "a"
				case "协议指定SSE":
					h.args.DownstreamProtocol = "gemini_stream_generate_content_sse"
				case "指定目标":
					h.args.ForegroundTargetPinned = true
				case "速度预占":
					h.args.PreAcquiredConcurrency = &SpeedFirstCutoverReservationHandle{
						TakeForAccount: func(AccountCandidate) (ConcurrencySlot, bool) { return ConcurrencySlot{}, false },
					}
				case "族锁":
					h.args.Accounts[0].FamilyID = "family"
					h.args.Accounts[0].FamilyLockEnabled = true
				}
				h.dispatch("a")
				if elapsed := time.Since(h.start); elapsed != time.Second || h.peeks != 0 || h.acquires != 1 {
					t.Fatalf("应在原号等待恢复，耗时 %v，复查 %d，占槽 %d", elapsed, h.peeks, h.acquires)
				}
			})
		})
	}
}

func TestForegroundBusyFinalLockGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a", "b")
		h.lock = func(read int) (*AccountLockStateView, error) {
			if read == 1 {
				return nil, nil
			}
			return &AccountLockStateView{BlocksCrossAccount: true}, nil
		}
		var hold *AccountLockHoldError
		if err := h.dispatch(""); !errors.As(err, &hold) || hold.AccountID != "a" || h.refunds != 1 {
			t.Fatalf("首次让位后锁死，不得发送给后续候选，错误 %v，冲正 %d", err, h.refunds)
		}
	})
}

func TestForegroundBusyObservedLockReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newForegroundBusyFixture(t, "a", "b")
		h.lock = func(read int) (*AccountLockStateView, error) {
			if read == 1 {
				return &AccountLockStateView{Generation: 1}, nil
			}
			return nil, errors.New("lock changed")
		}
		var hold *AccountLockHoldError
		if err := h.dispatch(""); !errors.As(err, &hold) || h.refunds != 1 {
			t.Fatalf("已观察到锁行后复核失败不能换号，err=%v", err)
		}
	})
}

func TestForegroundBusyFallback(t *testing.T) {
	for _, tc := range []string{"切组未成", "新组繁忙", "新组可用"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newForegroundBusyFixture(t, "a")
				h.args.CapacityWaitSingleRound = true
				h.args.WaitForRecoverableFailures = false
				err := h.dispatch("")
				var attempt *UpstreamAttemptError
				elapsed := time.Since(h.start)
				if !errors.As(err, &attempt) || !slices.Contains(attempt.RecoverableAccountIDs, "a") || elapsed <= 0 || elapsed > time.Second {
					t.Fatalf("应短退避并导出可恢复账户，耗时 %v，错误 %#v", elapsed, err)
				}
				h.args.CapacityWaitSingleRound = false
				h.args.WaitForRecoverableFailures = true
				if tc != "切组未成" {
					h.args.UsageContext.GroupID = "group-2"
					h.candidates("b")
					if tc == "新组可用" {
						time.Sleep(11 * time.Second)
						h.dispatch("b")
						return
					}
					h.busyFor["b"] = time.Minute
				}
				h.dispatch("")
				want := 1
				if tc == "新组繁忙" {
					want = 2
				}
				if elapsed := time.Since(h.start); elapsed != 10*time.Second || h.acquires != want {
					t.Fatalf("重入不重置等待时间或重复首试，耗时 %v，占槽 %d", elapsed, h.acquires)
				}
			})
		})
	}
}

// 初始候选健康，单账户复检时 b 出现短屏蔽。到期后的过滤已看不到旧屏蔽记录。
type foregroundTransientSuppression struct {
	fakeSuppression
	until time.Time
}

func (s *foregroundTransientSuppression) FilterAsync(ctx context.Context, accounts []AccountCandidate, opts SuppressionFilterOptions) (SuppressionFilterResult, error) {
	if len(accounts) == 1 && accounts[0].ID == "b" && time.Now().Before(s.until) {
		return SuppressionFilterResult{
			AllSuppressed: true, SuppressedCount: 1, SuppressedAccountIDs: []string{"b"},
			NextRetryAfterMs: ptrInt64(time.Until(s.until).Milliseconds()),
		}, nil
	}
	return s.fakeSuppression.FilterAsync(ctx, accounts, opts)
}

func TestForegroundBusyMixedSuppression(t *testing.T) {
	for _, tc := range []string{"短屏蔽先恢复", "切组未成", "模型先恢复", "混合RPM"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newForegroundBusyFixture(t, "a", "b")
				h.engine.Suppression = &foregroundTransientSuppression{until: h.start.Add(time.Second)}
				switch tc {
				case "切组未成":
					h.args.CapacityWaitSingleRound = true
					h.args.WaitForRecoverableFailures = false
					var attempt *UpstreamAttemptError
					if err := h.dispatch(""); !errors.As(err, &attempt) || !slices.Contains(attempt.RecoverableAccountIDs, "b") {
						t.Fatalf("应保留可恢复的短屏蔽候选，err=%#v", err)
					}
					h.args.CapacityWaitSingleRound = false
					h.args.WaitForRecoverableFailures = true
				case "模型先恢复":
					h.busyFor["a"] = 200 * time.Millisecond
					h.dispatch("a")
					if time.Since(h.start) >= time.Second {
						t.Fatal("不应因短屏蔽错过更早恢复的模型许可")
					}
					return
				case "混合RPM":
					h.candidates("a", "b", "rpm")
				}
				h.dispatch("b")
				if elapsed := time.Since(h.start); elapsed != time.Second || h.acquires != 2 || h.refunds != 1 {
					t.Fatalf("应在 1 秒重查并发送 b，持续忙的 a 只占槽一次，耗时 %v 占槽 %d 冲正 %d", elapsed, h.acquires, h.refunds)
				}
			})
		})
	}
}

func TestForegroundBusyMixedRPM(t *testing.T) {
	t.Run("模型恢复早于RPM", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newForegroundBusyFixture(t, "a", "rpm")
			h.busyFor["a"] = time.Second
			h.dispatch("a")
			if elapsed := time.Since(h.start); elapsed > 2*time.Second {
				t.Fatalf("RPM 重置点不应遮住有空位的模型，耗时 %v", elapsed)
			}
		})
	})
	t.Run("复查到期保留RPM归因", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newForegroundBusyFixture(t, "a", "rpm")
			h.args.RequestCoordination.ServerRetryBudget.WaitBudgetMs = 12_000
			err := h.dispatch("")
			var attempt *UpstreamAttemptError
			if !errors.As(err, &attempt) || attempt.LastAttempt == nil || attempt.LastAttempt.UpstreamURL != capacityLimitUpstreamURLRPM || h.peeks == 0 {
				t.Fatalf("复查到期应保留真实 RPM 拒绝，错误 %#v，复查 %d", err, h.peeks)
			}
		})
	})
}

func TestForegroundBusyWaitBudgets(t *testing.T) {
	for _, tc := range []string{"派发门槛", "零可派发余额"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newForegroundBusyFixture(t, "a")
				if tc == "派发门槛" {
					withWallBudgetMs(t, &h.args, h.start.UnixMilli(), 32_500)
				} else {
					h.args.RequestCoordination.ServerRetryBudget.WaitBudgetMs = 500
				}
				h.dispatch("")
				if elapsed := time.Since(h.start); elapsed != 500*time.Millisecond {
					t.Fatalf("复查窗口未按更早的预算边界裁剪，耗时 %v", elapsed)
				}
			})
		})
	}
}
