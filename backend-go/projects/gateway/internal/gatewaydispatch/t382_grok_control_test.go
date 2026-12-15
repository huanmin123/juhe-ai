package gatewaydispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

func TestT382GrokFallbackControlSignalsReachEngine(t *testing.T) {
	for _, kind := range []string{"first_byte_abort", "total_time_abort", "soft_continue_wall", "preparation_wall_stream", "preparation_wall_nonstream", "total_continue_no_firstbyte_stream", "total_continue_no_firstbyte_nonstream"} {
		t.Run(kind, func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				<-release
			}))
			defer server.Close()
			defer close(release)
			engine, driver, dispatcher := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			if kind == "preparation_wall_stream" || kind == "preparation_wall_nonstream" {
				engine.Transport.Governor = &t382SecondQueueGovernor{delay: 600 * time.Millisecond}
			}
			stream := "true"
			if kind == "preparation_wall_nonstream" || kind == "total_continue_no_firstbyte_nonstream" {
				stream = "false"
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":`+stream+`}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			args.RequestCoordination.GatewayRequestWallBudget, _ = gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2350)}, nil)
			audit := &fakeAuditSink{}
			args.AuditCapture.Sink = audit
			var reservationReleased atomic.Bool
			var reservation *SpeedFirstCutoverReservationView
			if kind == "first_byte_abort" || kind == "soft_continue_wall" {
				args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 80}
				args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(_ FirstByteDeadlineDecisionInput, _ AccountCandidate, _ gatewayrouting.NormalRouteAttemptFirstByteDeadline, coordinator *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
					if kind == "soft_continue_wall" {
						return FirstByteDeadlineActionContinue
					}
					reservation = &SpeedFirstCutoverReservationView{ReleaseFunc: func() { reservationReleased.Store(true) }}
					coordinator.AttachReservation(reservation)
					return FirstByteDeadlineActionAbort
				}
			}
			var totalObserved atomic.Int64
			if kind == "total_time_abort" || kind == "total_continue_no_firstbyte_stream" || kind == "total_continue_no_firstbyte_nonstream" {
				threshold := int64(80)
				args.RequestCoordination.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{TotalTimeDeadlineMs: &threshold}
				args.RequestCoordination.OnNormalRouteTotalTimeDeadline = func(gatewayupstream.TotalTimeDeadlineDecisionInput, AccountCandidate, int64) FirstByteDeadlineAction {
					totalObserved.Add(1)
					if kind == "total_time_abort" {
						return FirstByteDeadlineActionAbort
					}
					return FirstByteDeadlineActionContinue
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			args.Signal = ctx
			_, err := engine.FetchFirstAvailableUpstream(ctx, args)
			if kind == "first_byte_abort" {
				var cutover *NormalRouteFirstByteCutoverError
				if !errors.As(err, &cutover) || cutover.CutoverReservation == nil || cutover.CutoverReservation != reservation || reservationReleased.Load() {
					t.Fatalf("首字切号及预留未转交：err=%T %v reservation=%p released=%v", err, err, reservation, reservationReleased.Load())
				}
			}
			if kind == "total_time_abort" {
				var cutoff *NormalRouteTotalTimeTimeoutError
				if !errors.As(err, &cutoff) || cutoff.TimeoutMs != 80 || cutoff.ElapsedMs < 65 {
					t.Fatalf("总时间切号未到链面：err=%T %v", err, err)
				}
			}
			if kind == "soft_continue_wall" || kind == "preparation_wall_stream" || kind == "preparation_wall_nonstream" || kind == "total_continue_no_firstbyte_stream" || kind == "total_continue_no_firstbyte_nonstream" {
				var wall *GatewayRequestWallBudgetExhaustedError
				if !errors.As(err, &wall) {
					t.Errorf("应交接墙钟终态，got %T %v", err, err)
				}
				records := engine.Usage.(*fakeUsage).records
				if audit.started != 1 || audit.completed != 1 || len(records) != 1 || records[0].FailureAttribution != "gateway_policy" || dispatcher.handleErrorCalls.Load() != 0 || len(engine.Affinity.(*fakeAffinity).forgotten) != 1 {
					t.Errorf("已发逻辑尝试须中性结算：audit=%d/%d records=%+v failures=%d affinity=%v", audit.started, audit.completed, records, dispatcher.handleErrorCalls.Load(), engine.Affinity.(*fakeAffinity).forgotten)
				}
			}
			if (kind == "total_continue_no_firstbyte_stream" || kind == "total_continue_no_firstbyte_nonstream") && totalObserved.Load() != 1 {
				t.Errorf("总时间软观察次数=%d", totalObserved.Load())
			}
			expectedCalls := int64(2)
			if kind == "preparation_wall_stream" || kind == "preparation_wall_nonstream" {
				expectedCalls = 1
			}
			if calls.Load() != expectedCalls {
				t.Errorf("上游请求数=%d want=%d", calls.Load(), expectedCalls)
			}
		})
	}
}

func TestT382GrokFallbackControlSignalClosesOriginal(t *testing.T) {
	for _, errValue := range []error{&GatewayFirstByteTimeoutError{Source: FirstByteTimeoutSourceConfiguredDeadline}, &NormalRouteTotalTimeTimeoutError{}, &GatewayResponsePrecommitDeadlineError{}, &GatewayRequestWallBudgetExhaustedError{}} {
		t.Run(errValue.Error(), func(t *testing.T) {
			original, body := newGrokFallbackResponse(http.StatusForbidden, "access denied")
			input := grokFallbackInputFor(original)
			input.RequestFallback = func(string, http.Header) (*GatewayUpstreamResponse, error) { return nil, errValue }
			result, err := applyGrokAccessDeniedFallback(input)
			if !errors.Is(err, errValue) || result.Response != nil || !body.closed {
				t.Fatalf("控制信号必须原样返回并释放原正文：result=%+v err=%v closed=%v", result, err, body.closed)
			}
		})
	}
}

type t382AdvanceSecondGovernor struct {
	calls  atomic.Int64
	clock  *atomic.Int64
	target int64
}

func (g *t382AdvanceSecondGovernor) Acquire(context.Context) (func(), error) {
	if g.calls.Add(1) == 2 {
		g.clock.Store(g.target)
	}
	return func() {}, nil
}
func TestT382GrokSecondPreparationC1Control(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "nonstream"}[stream], func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("access denied"))
			}))
			defer server.Close()
			engine, driver, dispatcher := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			now := gatewayupstream.NowMs()
			clock := &atomic.Int64{}
			clock.Store(now)
			engine.Transport.Governor = &t382AdvanceSecondGovernor{clock: clock, target: now + 10_000}
			req := newTestRequest(t, `{"model":"gpt-test","stream":`+map[bool]string{true: "true", false: "false"}[stream]+`}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: now, BudgetMs: ptrInt64(10_000), Now: clock.Load}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			audit := &fakeAuditSink{}
			args.AuditCapture.Sink = audit
			_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
			var wallError *GatewayRequestWallBudgetExhaustedError
			records := engine.Usage.(*fakeUsage).records
			if !errors.As(err, &wallError) || calls.Load() != 1 || audit.started != 1 || audit.completed != 1 || len(records) != 1 || records[0].FailureAttribution != "gateway_policy" || dispatcher.handleErrorCalls.Load() != 0 {
				t.Fatalf("二跳 C1 必须中性墙钟收尾：err=%T %v calls=%d audit=%d/%d records=%+v failures=%d", err, err, calls.Load(), audit.started, audit.completed, records, dispatcher.handleErrorCalls.Load())
			}
		})
	}
}

func TestT382GrokFallbackHardTimeoutKeepsOriginal403(t *testing.T) {
	original, _ := newGrokFallbackResponse(http.StatusForbidden, "access denied")
	input := grokFallbackInputFor(original)
	input.RequestFallback = func(string, http.Header) (*GatewayUpstreamResponse, error) {
		return nil, &GatewayFirstByteTimeoutError{Source: FirstByteTimeoutSourceHardTimeout}
	}
	result, err := applyGrokAccessDeniedFallback(input)
	if err != nil || result.Response != original || result.Response.Status() != http.StatusForbidden {
		t.Fatalf("普通传输超时应保留原 403：result=%+v err=%v", result, err)
	}
	_ = result.Response.Body.Close()
}

func TestT382GrokEarlierNetworkTimeoutRetainsOriginal403(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "nonstream"}[stream], func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				<-release
			}))
			defer server.Close()
			defer close(release)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			req := newTestRequest(t, `{"model":"gpt-test","stream":`+map[bool]string{true: "true", false: "false"}[stream]+`}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			args.Settings.TextFirstResponseTimeoutSeconds = 1
			args.Settings.TextNonStreamFirstResponseTimeoutSeconds = 1
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(4000)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			threshold := int64(80)
			args.RequestCoordination.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{TotalTimeDeadlineMs: &threshold}
			args.RequestCoordination.OnNormalRouteTotalTimeDeadline = func(gatewayupstream.TotalTimeDeadlineDecisionInput, AccountCandidate, int64) FirstByteDeadlineAction {
				return FirstByteDeadlineActionContinue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			args.Signal = ctx
			start := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(ctx, args)
			elapsed := time.Since(start)
			var attempt *UpstreamAttemptError
			if !errors.As(err, &attempt) || attempt.LastAttempt == nil || attempt.LastAttempt.Status != http.StatusForbidden || calls.Load() != 2 || elapsed < 850*time.Millisecond || elapsed > 1600*time.Millisecond {
				t.Fatalf("更早网络超时须保留原 403：err=%T %v elapsed=%v calls=%d", err, err, elapsed, calls.Load())
			}
		})
	}
}

func TestT382HeaderSocketSuppressionKeepsBodyWatchdog(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}))
	defer server.Close()
	defer close(release)
	timeout := int64(80)
	response, err := gatewayupstream.RequestUpstream(context.Background(), server.URL, gatewayupstream.UpstreamRequestOptions{Method: http.MethodGet, TimeoutMs: &timeout, DisableHeaderSocketTimeout: true}, gatewayupstream.TransportDeps{})
	if err != nil {
		t.Fatalf("等头阶段不应误触发被墙钟覆盖的 socket timer: %v", err)
	}
	defer response.Body.Close()
	start := time.Now()
	_, err = response.Body.Read(make([]byte, 1))
	var timeoutErr *gatewayupstream.UpstreamRequestTimeoutError
	if !errors.As(err, &timeoutErr) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("正文 watchdog 必须保持原 TimeoutMs：elapsed=%v err=%T %v", time.Since(start), err, err)
	}
}
