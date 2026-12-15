package gatewaydispatch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync/atomic"
	"testing"
	"time"
)

// 每次失败出站在 mock 等待屏障；健康请求运行在该请求后续出站期间，非排队压测。
func TestT387ConcurrentHealthP95(t *testing.T) {
	for _, budget := range []int{1, 2, 3, 4, 8, 16, 32, 64} {
		t.Run(fmt.Sprintf("budget_%d", budget), func(t *testing.T) {
			entered := make(chan int)
			release := make(chan struct{})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			var failHits, healthHits, overlapHits atomic.Int64
			var active atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t387AssertChatRequest(t, r, "hi")
				if r.URL.Path == "/healthy/v1/chat/completions" {
					healthHits.Add(1)
					if active.Load() {
						overlapHits.Add(1)
					} else {
						t.Error("健康出站没有重叠故障出站")
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
					return
				}
				n := int(failHits.Add(1))
				want := fmt.Sprintf("/fail-%02d/v1/chat/completions", n-1)
				if r.URL.Path != want {
					t.Errorf("故障第 %d 次路径 %s want %s", n, r.URL.Path, want)
				}
				active.Store(true)
				select {
				case entered <- n:
				case <-ctx.Done():
					active.Store(false)
					return
				}
				select {
				case <-release:
				case <-ctx.Done():
					active.Store(false)
					return
				}
				active.Store(false)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"message":"mock failure"}}`)
			}))
			defer func() { cancel(); server.Close() }()
			engine, driver, _ := newTestEngine(t)
			driver.partsHeaders = map[string]string{"Content-Type": "application/json"}
			engine.Config.RequestRealAttemptLimit = budget
			driver.partsBody = `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"stream":false}`
			driver.urlByAccount = map[string][]string{"healthy": {server.URL + "/healthy/v1/chat/completions"}}
			ids := make([]string, 65)
			for i := range ids {
				ids[i] = fmt.Sprintf("fail-%02d", i)
				driver.urlByAccount[ids[i]] = []string{server.URL + "/" + ids[i] + "/v1/chat/completions"}
			}
			makeArgs := func(ids []string, trace string) FetchFirstAvailableUpstreamArgs {
				accounts := testAccounts(ids...)
				for i := range accounts {
					accounts[i].SupportedModels = []string{"gpt-5.6-sol"}
				}
				args := fastDispatchArgs(t, newTestRequest(t, driver.partsBody), accounts)
				args.UsageContext.TraceID = trace
				args.WaitForRecoverableFailures = false
				args.Settings.SameAccountRetryFastFailMaxMs = 0
				return args
			}
			failArgs := makeArgs(ids, "t387-overlap-fail")
			failed := make(chan error, 1)
			go func() { _, err := engine.FetchFirstAvailableUpstream(ctx, failArgs); failed <- err }()
			samples := make([]time.Duration, 0, 20)
			sampleByAttempt := make([]int, budget+1)
			for i := 0; i < 20; i++ {
				index := 1
				if budget > 1 {
					index = 2 + i%(budget-1)
				}
				sampleByAttempt[index]++
			}
			sampledRetries := 0
			for expected := 1; expected <= budget; expected++ {
				select {
				case n := <-entered:
					if n != expected {
						t.Fatalf("故障出站序数=%d want=%d", n, expected)
					}
				case err := <-failed:
					t.Fatalf("故障提前结束: %v", err)
				case <-ctx.Done():
					t.Fatal("等待故障出站超时")
				}
				if expected > 1 && sampleByAttempt[expected] > 0 {
					sampledRetries++
				}
				for j := 0; j < sampleByAttempt[expected]; j++ {
					args := makeArgs([]string{"healthy"}, fmt.Sprintf("t387-overlap-healthy-%d-%d", expected, j))
					started := time.Now()
					result, err := engine.FetchFirstAvailableUpstream(ctx, args)
					elapsed := time.Since(started)
					if err != nil {
						t.Fatalf("健康派发: %v", err)
					}
					if result.Response == nil || !result.Response.OK() || result.Account.ID != "healthy" {
						t.Fatalf("健康结果: %+v", result)
					}
					_, err = io.Copy(io.Discard, result.Response.Body)
					_ = result.Response.Body.Close()
					if result.ReleaseConcurrency != nil {
						result.ReleaseConcurrency()
					}
					if err != nil || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 {
						t.Fatalf("健康请求读取/次数异常: %v", err)
					}
					samples = append(samples, elapsed)
				}
				select {
				case release <- struct{}{}:
				case <-ctx.Done():
					t.Fatal("释放故障出站超时")
				}
			}
			select {
			case err := <-failed:
				var ae *UpstreamAttemptError
				if !errorsAs(err, &ae) || !ae.AttemptBudgetExhausted {
					t.Fatalf("故障终态非预算耗尽: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("故障请求未结束")
			}
			if failHits.Load() != int64(budget) || healthHits.Load() != 20 || overlapHits.Load() != 20 || failArgs.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != budget || (budget > 1 && sampledRetries == 0) {
				t.Fatalf("重叠或预算不符: fail=%d healthy=%d overlap=%d sampledRetries=%d tracker=%d", failHits.Load(), healthHits.Load(), overlapHits.Load(), sampledRetries, failArgs.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts())
			}
			sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
			t.Logf("HEALTH_SAMPLES mode=overlap budget=%d sorted=%v", budget, samples)
			t.Logf("OVERLAP budget=%d fail_outbound=%d healthy=20 overlapping=20 retry_attempts_sampled=%d healthy_p95_ms=%.3f", budget, failHits.Load(), sampledRetries, float64(samples[18].Microseconds())/1000)
		})
	}
}
