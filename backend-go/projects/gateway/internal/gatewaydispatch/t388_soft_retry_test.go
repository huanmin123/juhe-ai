package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// 观察继续本身既不触发也不禁止重试。用响应顺序控制后续的真实故障，
// 缩短观察等待时间，快失败预算使用可配置的 60 秒。
func TestT388SoftObservationRetry(t *testing.T) {
	for _, failure := range []string{"eof", "http_503", "slow_eof", "slow_503", "non_transient_400", "truncated_gzip"} {
		t.Run(failure, func(t *testing.T) {
			testSoftFailureRetry(t, failure, false)
		})
	}
}

func TestManualAccountAfterSoftObservation(t *testing.T) {
	for _, failure := range []string{"slow_eof", "truncated_gzip", "http_503"} {
		t.Run(failure, func(t *testing.T) {
			testSoftFailureRetryWithMode(t, failure, false, true)
		})
	}
}

func testSoftFailureRetry(t *testing.T, failure string, blockDecision bool) {
	t.Helper()
	testSoftFailureRetryWithMode(t, failure, blockDecision, false)
}

func testSoftFailureRetryWithMode(t *testing.T, failure string, blockDecision, manual bool) {
	t.Helper()
	observed, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls, decisions atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusOK)
			return
		}
		select {
		case <-observed:
		case <-r.Context().Done():
			return
		}
		switch failure {
		case "eof", "slow_eof":
			panic(http.ErrAbortHandler)
		case "truncated_gzip":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0x1f, 0x8b})
		case "non_transient_400":
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	if failure == "truncated_gzip" {
		driver.partsHeaders = map[string]string{"Accept-Encoding": "gzip"}
	}
	store := newHandoffProbeKeyModelStore()
	scheduler := &handoffRenewalScheduler{}
	engine.KeyModelStore = store
	engine.KeyModel = handoffAdmissionWithScheduler{scheduler}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := revisedSingleKeyTestAccount("a-1")
	account.BackgroundProbeDisabled = manual
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":true}`), []AccountCandidate{account})
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	if failure == "slow_503" || failure == "slow_eof" {
		args.Settings.SameAccountRetryFastFailMaxMs = 1
	}
	args.Settings.GatewayAttemptStartMinWindowMs = 0
	args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 50}
	args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(FirstByteDeadlineDecisionInput, AccountCandidate, gatewayrouting.NormalRouteAttemptFirstByteDeadline, *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
		if decisions.Add(1) == 1 {
			close(observed)
			if blockDecision {
				<-release
			}
			close(returned)
		}
		return FirstByteDeadlineActionContinue
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	args.Signal = ctx
	result, err := engine.FetchFirstAvailableUpstream(ctx, args)
	close(release)
	if result.Response != nil {
		defer result.Response.Body.Close()
	}
	select {
	case <-returned:
	case <-ctx.Done():
		t.Fatal("首字观察未完成")
	}
	if failure == "truncated_gzip" {
		// 流式 gzip 在首次正文读取时才初始化。与链面一致，收到响应头
		// 后仍要按真实读取结果结算，正文截断不能判成功或同账户重放。
		if err != nil || result.Response == nil || result.KeyModelAttempt == nil {
			t.Fatalf("流响应未交接给正文消费者: %v", err)
		}
		_, err = io.ReadAll(result.Response.Body)
		var started *gatewayupstream.StartedBodyTransportError
		if !errors.As(err, &started) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("未保留 gzip 头截断证据: %v", err)
		}
		if settleErr := result.KeyModelAttempt.ReportUpstreamNotComplete(ctx); settleErr != nil {
			t.Fatalf("正文失败结算: %v", settleErr)
		}
	} else if result.KeyModelAttempt != nil {
		_ = result.KeyModelAttempt.ReportCompleteSuccess(ctx)
	}
	wantFailures := int64(0)
	// D-149：关闭后台探测仍保留真实业务的精确路径失败。
	if failure == "slow_eof" || failure == "truncated_gzip" {
		wantFailures = 1
	}
	if got := store.recordFailureCalls.Load(); int64(got) != wantFailures || !scheduler.allCancelled() {
		t.Errorf("中间失败不写入模型失败，最终真实中断才记录，got=%d want=%d", got, wantFailures)
	}
	wantRetry := failure == "eof" || failure == "http_503"
	wantCalls := int64(1)
	if wantRetry {
		wantCalls++
	}
	if (err == nil) != wantRetry || calls.Load() != wantCalls || int64(args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()) != wantCalls {
		t.Fatalf("观察后重试错误，HTTP=%d 预期=%d err=%v", calls.Load(), wantCalls, err)
	}
}
