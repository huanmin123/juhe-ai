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
)

type grokCancelDispatcher struct {
	*fakeFailureDispatcher
	requestError error
}

func (d *grokCancelDispatcher) HandleUpstreamRequestError(ctx context.Context, input UpstreamRequestErrorInput) (UpstreamRequestErrorResult, error) {
	d.requestError = input.Error
	return d.fakeFailureDispatcher.HandleUpstreamRequestError(ctx, input)
}

type grokCancelGovernor struct {
	calls       atomic.Int64
	releases    atomic.Int64
	queue       chan struct{}
	blockSecond bool
}

func (g *grokCancelGovernor) Acquire(ctx context.Context) (func(), error) {
	if g.calls.Add(1) == 2 && g.blockSecond {
		close(g.queue)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return func() { g.releases.Add(1) }, nil
}

func TestGrokFallbackClientCancel(t *testing.T) {
	for _, stage := range []string{"queue", "headers"} {
		t.Run(stage, func(t *testing.T) {
			var calls atomic.Int64
			secondStarted := make(chan struct{})
			secondClosed := make(chan struct{})
			releaseServer := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				call := calls.Add(1)
				if call == 1 || call > 2 || stage == "queue" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				close(secondStarted)
				select {
				case <-r.Context().Done():
					close(secondClosed)
				case <-releaseServer:
				}
			}))
			defer server.Close()
			defer close(releaseServer)
			engine, driver, inner := newTestEngine(t)
			dispatcher := &grokCancelDispatcher{fakeFailureDispatcher: inner}
			engine.FailureDispatcher = dispatcher
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			governor := &grokCancelGovernor{queue: make(chan struct{}), blockSecond: stage == "queue"}
			engine.Transport.Governor = governor
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			signal, cancel := context.WithCancel(context.Background())
			defer cancel()
			args.Signal = signal
			done := make(chan error, 1)
			go func() {
				_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
				done <- err
			}()
			ready := secondStarted
			if stage == "queue" {
				ready = governor.queue
			}
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				t.Fatal("二跳未到达指定阶段")
			}
			cancel()
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("取消后引擎未退出")
			}
			if stage == "headers" {
				select {
				case <-secondClosed:
				case <-time.After(3 * time.Second):
					t.Error("二跳上游请求未释放")
				}
			}
			var aborted *UpstreamRequestAbortedError
			if !errors.As(err, &aborted) || !aborted.UpstreamRequestStarted {
				t.Errorf("应返回已出站的取消错误，got %T %v", err, err)
			}
			var dispatchedAbort *UpstreamRequestAbortedError
			if inner.handleErrorCalls.Load() != 1 || !errors.As(dispatcher.requestError, &dispatchedAbort) || !dispatchedAbort.UpstreamRequestStarted || inner.handleFailedCalls.Load() != 0 {
				t.Errorf("应派发已出站取消而非 403：request=%d err=%T %v response=%d", inner.handleErrorCalls.Load(), dispatcher.requestError, dispatcher.requestError, inner.handleFailedCalls.Load())
			}
			if records := engine.Usage.(*fakeUsage).records; len(records) != 0 {
				t.Errorf("不应归因为上游失败：%+v", records)
			}
			wantCalls := int64(2)
			wantReleases := int64(2)
			if stage == "queue" {
				wantCalls, wantReleases = 1, 1
			}
			if calls.Load() != wantCalls || governor.releases.Load() != wantReleases {
				t.Errorf("上游调用或 governor 释放不符：calls=%d releases=%d", calls.Load(), governor.releases.Load())
			}
			slots := engine.Concurrency.(*fakeConcurrencyStore)
			if slots.acquired.Load() != 1 || slots.released.Load() != 1 {
				t.Errorf("账户槽未释放：acquired=%d released=%d", slots.acquired.Load(), slots.released.Load())
			}
		})
	}
}

func TestGrokFallbackClientCancelPermitLossIsStarted(t *testing.T) {
	original, _ := newGrokFallbackResponse(http.StatusForbidden, "access denied")
	input := grokFallbackInputFor(original)
	merged, cancel := context.WithCancel(context.Background())
	input.Signal = merged
	input.RequestContext = context.Background()
	input.RequestFallback = func(string, http.Header) (*GatewayUpstreamResponse, error) {
		cancel()
		return nil, &UpstreamRequestAbortedError{Message: "请求已取消"}
	}
	result, err := applyGrokAccessDeniedFallback(input)
	var aborted *UpstreamRequestAbortedError
	if result.Response != nil || !errors.As(err, &aborted) || !aborted.UpstreamRequestStarted {
		t.Fatalf("首跳已发，二跳失租应上传已出站取消：result=%+v err=%T %v", result, err, err)
	}
}

func TestGrokFallbackClientCancelPermitLoss(t *testing.T) {
	for _, stage := range []string{"queue", "headers"} {
		t.Run(stage, func(t *testing.T) {
			var calls atomic.Int64
			secondStarted := make(chan struct{})
			secondClosed := make(chan struct{})
			releaseServer := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				call := calls.Add(1)
				if call == 1 || call > 2 || stage == "queue" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				close(secondStarted)
				select {
				case <-r.Context().Done():
					close(secondClosed)
				case <-releaseServer:
				}
			}))
			defer server.Close()
			defer close(releaseServer)
			engine, driver, dispatcher := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}, "a-2": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			governor := &grokCancelGovernor{queue: make(chan struct{}), blockSecond: stage == "queue"}
			engine.Transport.Governor = governor
			store := &inflightLostPermitStore{handoffProbeKeyModelStore: newHandoffProbeKeyModelStore()}
			scheduler := &inflightPermitScheduler{callbacks: make(chan func(), 4)}
			engine.KeyModelStore = store
			engine.KeyModel = inflightPermitAdmission{scheduler: scheduler}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1"), revisedSingleKeyTestAccount("a-2")})
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			signal, cancel := context.WithCancel(context.Background())
			defer cancel()
			args.Signal = signal
			audit := &t388Audit{}
			args.AuditCapture = AuditCapture{Context: &frozenAudit{}, Sink: audit}
			done := make(chan error, 1)
			go func() {
				result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
				if result.Response != nil && result.Response.Body != nil {
					_ = result.Response.Body.Close()
				}
				done <- err
			}()
			ready := secondStarted
			if stage == "queue" {
				ready = governor.queue
			}
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				t.Fatal("二跳未到达指定阶段")
			}
			select {
			case renew := <-scheduler.callbacks:
				renew()
			case <-time.After(3 * time.Second):
				t.Fatal("未取得真实许可续租回调")
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("失租后引擎未退出")
			}
			if stage == "headers" {
				select {
				case <-secondClosed:
				case <-time.After(3 * time.Second):
					t.Error("二跳上游请求未释放")
				}
			}
			if !errors.Is(err, ErrKeyModelPermitLost) {
				t.Errorf("失租须返回专用终态：%T %v", err, err)
			}
			var aborted *UpstreamRequestAbortedError
			if errors.As(err, &aborted) || signal.Err() != nil || store.renewals.Load() != 1 {
				t.Errorf("失租不能误报断连：err=%T %v signal=%v renewals=%d", err, err, signal.Err(), store.renewals.Load())
			}
			if dispatcher.handleFailedCalls.Load() != 0 || dispatcher.handleErrorCalls.Load() != 0 || store.recordFailureCalls.Load() != 0 || len(engine.Usage.(*fakeUsage).records) != 0 {
				t.Errorf("不得派发 403 或归因上游失败：response=%d request=%d keyModel=%d usage=%+v", dispatcher.handleFailedCalls.Load(), dispatcher.handleErrorCalls.Load(), store.recordFailureCalls.Load(), engine.Usage.(*fakeUsage).records)
			}
			if len(audit.completions) != 1 || audit.completions[0].ErrorPhase != "gateway_local_dispatch" || audit.completions[0].ErrorCode != KeyModelPermitLostCode {
				t.Errorf("失租审计错误：%+v", audit.completions)
			}
			wantCalls, wantReleases := int64(2), int64(2)
			if stage == "queue" {
				wantCalls, wantReleases = 1, 1
			}
			if calls.Load() != wantCalls || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 || governor.releases.Load() != wantReleases {
				t.Errorf("不得重放且须释放：HTTP=%d 出站=%d governor=%d", calls.Load(), args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(), governor.releases.Load())
			}
			slots := engine.Concurrency.(*fakeConcurrencyStore)
			if slots.acquired.Load() != 1 || slots.released.Load() != 1 {
				t.Errorf("账户槽未释放：acquired=%d released=%d", slots.acquired.Load(), slots.released.Load())
			}
		})
	}
}
