package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

type t382Governor struct {
	delay    time.Duration
	releases atomic.Int64
}

func (g *t382Governor) Acquire(ctx context.Context) (func(), error) {
	timer := time.NewTimer(g.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return func() { g.releases.Add(1) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestT382C1RecheckedAfterLocalQueue(t *testing.T) {
	for _, queue := range []string{"key_model", "governor"} {
		t.Run(queue, func(t *testing.T) {
			server, calls := t302CountingServer(t, http.StatusOK)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			store := &t161RPMCountingStore{}
			engine.Concurrency = store
			account := revisedSingleKeyTestAccount("a-1")
			account.RPMLimit = 10
			var governor *t382Governor
			if queue == "key_model" {
				setKeyModelForegroundQueue(t, 1000, 100)
				engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted}}}
			} else {
				governor = &t382Governor{delay: 200 * time.Millisecond}
				engine.Transport.Governor = governor
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			args.Settings.GatewayAttemptStartMinWindowMs = 30_000
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(32_100)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if result.Response != nil && result.Response.Body != nil {
				_ = result.Response.Body.Close()
			}
			if err == nil {
				t.Error("排队后不足启动门槛应返回墙钟终态")
			}
			if got := calls.Load(); got != 0 {
				t.Errorf("排队后不应出站，got %d", got)
			}
			if got := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(); got != 0 {
				t.Errorf("真实出站数=%d", got)
			}
			acquires, consumes, refunds := store.countsWithRefunds()
			if acquires+consumes-refunds != 0 {
				t.Errorf("未用 RPM 未退还：%d+%d-%d", acquires, consumes, refunds)
			}
			if governor != nil && governor.releases.Load() != 0 {
				t.Errorf("传输槽释放次数=%d", governor.releases.Load())
			}
		})
	}
}

type t382Quality struct{ firstByte float64 }

func (q *t382Quality) MarkFirstByte(ms *float64) {
	if ms != nil {
		q.firstByte = *ms
	}
}
func (*t382Quality) RecordTerminal(context.Context, HotQualityTerminal) {}

func TestT382QueueExcludedFromFirstByteSample(t *testing.T) {
	for _, queue := range []string{"key_model", "governor"} {
		t.Run(queue, func(t *testing.T) {
			server, _ := t302CountingServer(t, http.StatusOK)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			q := &t382Quality{}
			engine.HotQualityAttemptFactory = func(HotQualityLifecycleInput) HotQualityAttemptLifecycle { return q }
			if queue == "key_model" {
				setKeyModelForegroundQueue(t, 1000, 100)
				engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted}}}
			} else {
				engine.Transport.Governor = &t382Governor{delay: 200 * time.Millisecond}
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1")})
			start := time.Now()
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Response.Body.Close()
			result.MarkFirstOutput()
			if time.Since(start) < 180*time.Millisecond {
				t.Fatal("没有观察到队列等待")
			}
			if q.firstByte >= 100 {
				t.Fatalf("本地排队计入上游首字：%f ms", q.firstByte)
			}
		})
	}
}

func TestT382WallDeadlineDoesNotMoveWithQueue(t *testing.T) {
	for _, mode := range []string{"cost_first", "speed_first"} {
		t.Run(mode, func(t *testing.T) {
			releaseHandler := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-releaseHandler }))
			defer server.Close()
			defer close(releaseHandler)
			engine, driver, _ := newTestEngine(t)
			engine.Config.RequestRealAttemptLimit = 1
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			governor := &t382Governor{delay: 300 * time.Millisecond}
			engine.Transport.Governor = governor
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2700)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			if mode == "speed_first" {
				args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 30_000}
			}
			started := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
			elapsed := time.Since(started)
			if err == nil {
				t.Fatal("上游没有响应应超时")
			}
			if elapsed < 550*time.Millisecond || elapsed > 900*time.Millisecond {
				t.Fatalf("预提交绝对截止被排队平移，elapsed=%v err=%v", elapsed, err)
			}
			if governor.releases.Load() != 1 {
				t.Fatalf("传输槽释放次数=%d", governor.releases.Load())
			}
		})
	}
}

type t382DelayedRPM struct {
	t161RPMCountingStore
	delay        time.Duration
	cancel       context.CancelFunc
	retryRefunds atomic.Int64
}

func (s *t382DelayedRPM) TryAcquireAsync(ctx context.Context, id string, limit int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	slot, err := s.t161RPMCountingStore.TryAcquireAsync(ctx, id, limit, options)
	slot.ReleaseUnusedRetryRPM = func(resetAt int64) {
		if resetAt <= 0 {
			panic("missing RPM window")
		}
		s.retryRefunds.Add(1)
		s.refund(id)
	}
	return slot, err
}
func (s *t382DelayedRPM) ConsumeRPM(ctx context.Context, id string, limit int) (bool, int, int64, error) {
	allowed, current, reset, err := s.t161RPMCountingStore.ConsumeRPM(ctx, id, limit)
	time.Sleep(s.delay)
	if s.cancel != nil {
		s.cancel()
	}
	return allowed, current, reset, err
}
func TestT382RetryRPMRefundAfterBlockingConsume(t *testing.T) {
	for _, reason := range []string{"wall", "cancel"} {
		t.Run(reason, func(t *testing.T) {
			server, calls := countUpstream(t, http.StatusInternalServerError)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			store := &t382DelayedRPM{delay: 250 * time.Millisecond}
			engine.Concurrency = store
			account := testAccounts("a-1")[0]
			account.RPMLimit = 10
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			args.Settings.SameAccountRetryFastFailMaxMs = 60_000
			args.Settings.GatewayAttemptStartMinWindowMs = 30_000
			budget := int64(32_100)
			if reason == "cancel" {
				budget = 60_000
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				args.Signal = ctx
				store.cancel = cancel
			}
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: &budget}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err == nil {
				t.Fatal("未出站的重试必须终止")
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("实际出站=%d, want 1", got)
			}
			if got := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(); got != 1 {
				t.Errorf("真实出站数=%d", got)
			}
			a, c, r := store.countsWithRefunds()
			if a+c-r != 1 || store.retryRefunds.Load() != 1 {
				t.Errorf("RPM=%d+%d-%d，续次退款=%d", a, c, r, store.retryRefunds.Load())
			}
			store.mu.Lock()
			active := store.active["a-1"]
			store.mu.Unlock()
			if active != 0 {
				t.Errorf("并发槽未释放：%d", active)
			}
		})
	}
}

func TestT382GovernorC1RejectionSettlesRealPermit(t *testing.T) {
	server, calls := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	permitStore := newHandoffProbeKeyModelStore()
	scheduler := &handoffRenewalScheduler{}
	engine.KeyModelStore = permitStore
	engine.KeyModel = handoffAdmissionWithScheduler{scheduler: scheduler}
	engine.Transport.Governor = &t382Governor{delay: 200 * time.Millisecond}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1")})
	args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(32_100)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	args.RequestCoordination.GatewayRequestWallBudget = wall
	_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err == nil {
		t.Fatal("墙钟不足应拒启")
	}
	if calls.Load() != 0 || permitStore.releaseCalls.Load() != 1 || permitStore.recordFailureCalls.Load() != 0 || !scheduler.allCancelled() {
		t.Fatalf("permit: outbound=%d release=%d failure=%d timersCancelled=%v", calls.Load(), permitStore.releaseCalls.Load(), permitStore.recordFailureCalls.Load(), scheduler.allCancelled())
	}
	permitStore.mu.Lock()
	permit := permitStore.capturedPermit
	permitStore.mu.Unlock()
	if permit == nil {
		t.Fatal("未取得真实许可")
	}
	released, err := permitStore.inner.ReleaseForeground(context.Background(), *permit)
	if err != nil || released {
		t.Fatalf("许可仍占用：released=%v err=%v", released, err)
	}
}

func TestT382SameAccountFastFailureExcludesQueue(t *testing.T) {
	server, calls := countUpstream(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	setKeyModelForegroundQueue(t, 1000, 100)
	engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted}}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1")})
	args.Settings.SameAccountRetryFastFailMaxMs = 100
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err == nil {
		t.Fatal("上游失败应返回错误")
	}
	if calls.Load() != 3 {
		t.Fatalf("本地排队不应把即时失败算成慢失败：outbound=%d, want 3", calls.Load())
	}
}

func TestT382KeyModelQueueDoesNotMoveWallDeadline(t *testing.T) {
	for _, mode := range []string{"cost_first", "speed_first"} {
		t.Run(mode, func(t *testing.T) {
			releaseHandler := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-releaseHandler }))
			defer server.Close()
			defer close(releaseHandler)
			engine, driver, _ := newTestEngine(t)
			engine.Config.RequestRealAttemptLimit = 1
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			setKeyModelForegroundQueue(t, 1000, 100)
			engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted}}}
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1")})
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2700)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			if mode == "speed_first" {
				args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 30_000}
			}
			started := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
			elapsed := time.Since(started)
			if err == nil || elapsed < 550*time.Millisecond || elapsed > 850*time.Millisecond {
				t.Fatalf("绝对截止不应随键模等待平移：elapsed=%v err=%v", elapsed, err)
			}
		})
	}
}

func TestT382ExistingWallExemptionsRemain(t *testing.T) {
	for _, exemption := range []string{"image", "unbounded"} {
		t.Run(exemption, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(500 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			engine.Transport.Governor = &t382Governor{delay: 150 * time.Millisecond}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			opts := gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2400)}
			if exemption == "image" {
				args.RequestLane = "image"
			} else {
				opts.Unbounded = true
			}
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err != nil {
				t.Fatalf("原豁免路径不应在文本预提交线中止：%v", err)
			}
			defer result.Response.Body.Close()
		})
	}
}

func TestT382RetryRefundSharesReleaseOnce(t *testing.T) {
	var normal, first, retry atomic.Int64
	slot := ConcurrencySlot{Release: func() { normal.Add(1) }, ReleaseUnused: func() { first.Add(1) }, ReleaseUnusedRetryRPM: func(reset int64) {
		if reset != 42 {
			t.Errorf("reset=%d", reset)
		}
		retry.Add(1)
	}}
	wrapConcurrencySlotRPMRefund(&slot)
	slot.MarkFirstDispatch()
	slot.ReleaseUnusedRetryRPM(42)
	slot.Release()
	slot.ReleaseUnusedRetryRPM(42)
	if normal.Load() != 0 || first.Load() != 0 || retry.Load() != 1 {
		t.Fatalf("释放必须共享 once：normal=%d first=%d retry=%d", normal.Load(), first.Load(), retry.Load())
	}
}

type t382LocalURLPolicy struct{ target string }

func (p t382LocalURLPolicy) PrepareSafeUpstreamRequestURL(_ context.Context, _ string) (*url.URL, error) {
	return url.Parse(p.target)
}

func TestT382SoftContinueStillStopsAtWall(t *testing.T) {
	for _, kind := range []string{"ordinary", "grok_fallback"} {
		t.Run(kind, func(t *testing.T) {
			releaseHandler := make(chan struct{})
			var calls, soft atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 && kind == "grok_fallback" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				<-releaseHandler
			}))
			defer server.Close()
			defer close(releaseHandler)
			engine, driver, dispatcher := newTestEngine(t)
			engine.Config.RequestRealAttemptLimit = 1
			engine.Transport.Governor = &t382Governor{delay: 100 * time.Millisecond}
			if kind == "grok_fallback" {
				driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
				driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
				engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			} else {
				driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			audit := &fakeAuditSink{}
			args.AuditCapture.Sink = audit
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2700)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 100}
			args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(FirstByteDeadlineDecisionInput, AccountCandidate, gatewayrouting.NormalRouteAttemptFirstByteDeadline, *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
				soft.Add(1)
				return FirstByteDeadlineActionContinue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer cancel()
			args.Signal = ctx
			start := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(ctx, args)
			elapsed := time.Since(start)
			if err == nil || elapsed < 550*time.Millisecond || elapsed > 900*time.Millisecond {
				t.Errorf("软截止 continue 后仍须在绝对墙钟退出：elapsed=%v err=%v", elapsed, err)
			}
			if kind == "ordinary" {
				var wallError *GatewayRequestWallBudgetExhaustedError
				if !errors.As(err, &wallError) {
					t.Errorf("硬截止应为墙钟终态，got %T: %v", err, err)
				}
				records := engine.Usage.(*fakeUsage).records
				if audit.started != 1 || audit.completed != 1 || len(records) != 1 || records[0].FailureAttribution != "gateway_policy" || records[0].InterpretUpstreamSemantics == nil || *records[0].InterpretUpstreamSemantics || len(engine.Affinity.(*fakeAffinity).forgotten) != 1 || dispatcher.handleErrorCalls.Load() != 0 {
					t.Errorf("墙钟中性结算错误：audit=%d/%d records=%+v affinity=%v transportFailures=%d", audit.started, audit.completed, records, engine.Affinity.(*fakeAffinity).forgotten, dispatcher.handleErrorCalls.Load())
				}
			}
			if soft.Load() != 1 {
				t.Errorf("软截止观察次数=%d", soft.Load())
			}
			expectedCalls := int64(1)
			if kind == "grok_fallback" {
				expectedCalls = 2
			}
			if calls.Load() != expectedCalls {
				t.Errorf("真实 HTTP 请求数=%d, want %d", calls.Load(), expectedCalls)
			}
		})
	}
}

type t382BlockingGovernor struct{ calls atomic.Int64 }

func (g *t382BlockingGovernor) Acquire(ctx context.Context) (func(), error) {
	g.calls.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

type t382FastRenewalScheduler struct{}
type t382TimerHandle struct{ timer *time.Timer }

func (h t382TimerHandle) Cancel() { h.timer.Stop() }
func (t382FastRenewalScheduler) After(_ int64, fn func()) gatewayaccounteffects.SchedulerHandle {
	return t382TimerHandle{timer: time.AfterFunc(80*time.Millisecond, fn)}
}

type t382LostPermitStore struct{ *handoffProbeKeyModelStore }

func (*t382LostPermitStore) RenewForeground(context.Context, gatewayaccounteffects.KeyModelForegroundPermit) (*gatewayaccounteffects.KeyModelForegroundPermit, error) {
	return nil, errors.New("renew lost")
}

type t382LostAdmission struct{}

func (t382LostAdmission) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	input.Scheduler = t382FastRenewalScheduler{}
	return gatewayaccounteffects.PrepareGatewayKeyModelAttempt(ctx, store, input)
}

func TestT382GovernorWaitBoundedAndPermitLoss(t *testing.T) {
	for _, kind := range []string{"wall", "permit_lost", "key_model_before_governor"} {
		t.Run(kind, func(t *testing.T) {
			server, calls := t302CountingServer(t, http.StatusOK)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
			governor := &t382BlockingGovernor{}
			engine.Transport.Governor = governor
			rpm := &t161RPMCountingStore{}
			engine.Concurrency = rpm
			account := revisedSingleKeyTestAccount("a-1")
			account.RPMLimit = 10
			if kind == "permit_lost" {
				engine.KeyModelStore = &t382LostPermitStore{newHandoffProbeKeyModelStore()}
				engine.KeyModel = t382LostAdmission{}
			}
			if kind == "key_model_before_governor" {
				setKeyModelForegroundQueue(t, 1000, 100)
				engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted}}}
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			args.Settings.GatewayAttemptStartMinWindowMs = 30_000
			budget := int64(32_150)
			if kind == "permit_lost" {
				budget = 60_000
			}
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: &budget}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			defer cancel()
			args.Signal = ctx
			start := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(ctx, args)
			elapsed := time.Since(start)
			if err == nil || elapsed > 500*time.Millisecond {
				t.Errorf("等待未及时结束：elapsed=%v err=%v", elapsed, err)
			}
			expected := int64(1)
			if kind == "key_model_before_governor" {
				expected = 0
			}
			if governor.calls.Load() != expected {
				t.Errorf("governor 调用=%d want %d", governor.calls.Load(), expected)
			}
			if calls.Load() != 0 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 0 {
				t.Errorf("未出站计数错误：http=%d tracker=%d", calls.Load(), args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts())
			}
			a, c, r := rpm.countsWithRefunds()
			if a+c-r != 0 {
				t.Errorf("RPM=%d+%d-%d", a, c, r)
			}
		})
	}
}

type t382SlowAudit struct {
	fakeAuditSink
	delay     time.Duration
	prepared  atomic.Int64
	committed atomic.Int64
	cancel    context.CancelFunc
}

func (a *t382SlowAudit) PrepareStartAttempt(_ context.Context, input StartAttemptInput) func() string {
	a.prepared.Add(1)
	time.Sleep(a.delay)
	if a.cancel != nil {
		a.cancel()
	}
	return func() string { a.committed.Add(1); return a.fakeAuditSink.StartAttempt(input) }
}
func TestT382AuditPreparationBeforeFinalGate(t *testing.T) {
	for _, kind := range []string{"wall", "cancel", "allowed"} {
		t.Run(kind, func(t *testing.T) {
			server, calls := t302CountingServer(t, http.StatusOK)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
			rpm := &t161RPMCountingStore{}
			engine.Concurrency = rpm
			account := testAccounts("a-1")[0]
			account.RPMLimit = 10
			audit := &t382SlowAudit{delay: 200 * time.Millisecond}
			q := &t382Quality{}
			engine.HotQualityAttemptFactory = func(HotQualityLifecycleInput) HotQualityAttemptLifecycle { return q }
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			args.AuditCapture.Sink = audit
			args.Settings.GatewayAttemptStartMinWindowMs = 30_000
			budget := int64(32_100)
			if kind != "wall" {
				budget = 60_000
			}
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: &budget}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			if kind == "cancel" {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				args.Signal = ctx
				audit.cancel = cancel
			}
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if kind == "allowed" {
				if err != nil {
					t.Fatal(err)
				}
				defer result.Response.Body.Close()
				result.MarkFirstOutput()
				if audit.committed.Load() != 1 || calls.Load() != 1 || q.firstByte >= 100 {
					t.Fatalf("audit=%d calls=%d firstByte=%f", audit.committed.Load(), calls.Load(), q.firstByte)
				}
			} else {
				if err == nil || audit.committed.Load() != 0 || calls.Load() != 0 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 0 {
					t.Fatalf("未出站 audit=%d calls=%d err=%v", audit.committed.Load(), calls.Load(), err)
				}
				a, c, r := rpm.countsWithRefunds()
				if a+c-r != 0 {
					t.Errorf("未出站 RPM=%d+%d-%d", a, c, r)
				}
			}
			if audit.prepared.Load() != 1 {
				t.Errorf("audit prepare=%d", audit.prepared.Load())
			}
		})
	}
}

type t382BlockingURLPolicy struct{ calls atomic.Int64 }

func (p *t382BlockingURLPolicy) PrepareSafeUpstreamRequestURL(ctx context.Context, _ string) (*url.URL, error) {
	p.calls.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestT382URLPreparationBoundedByC1(t *testing.T) {
	server, calls := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
	governor := &t382Governor{}
	policy := &t382BlockingURLPolicy{}
	engine.Transport.Governor = governor
	engine.Transport.URLPolicy = policy
	rpm := &t161RPMCountingStore{}
	engine.Concurrency = rpm
	account := testAccounts("a-1")[0]
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(32_150)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	args.RequestCoordination.GatewayRequestWallBudget = wall
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	args.Signal = ctx
	start := time.Now()
	_, err = engine.FetchFirstAvailableUpstream(ctx, args)
	if err == nil || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("URL 预备未受墙钟约束: elapsed=%v err=%v", time.Since(start), err)
	}
	a, c, r := rpm.countsWithRefunds()
	if calls.Load() != 0 || policy.calls.Load() != 1 || governor.releases.Load() != 1 || a+c-r != 0 {
		t.Fatalf("calls=%d policy=%d slots=%d rpm=%d+%d-%d", calls.Load(), policy.calls.Load(), governor.releases.Load(), a, c, r)
	}
}

func TestT382HeaderWallTimerDoesNotAbortBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(550 * time.Millisecond)
		_, _ = w.Write([]byte("data: ok\n\n"))
	}))
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.Settings.GatewayAttemptStartMinWindowMs = 0
	wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2400)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	args.RequestCoordination.GatewayRequestWallBudget = wall
	args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 100}
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Response.Body.Close()
	body, err := io.ReadAll(result.Response.Body)
	if err != nil || string(body) != "data: ok\n\n" {
		t.Fatalf("响应头后传输层墙钟 timer 不得中断正文：body=%q err=%v", body, err)
	}
}

type t382CancellableAudit struct {
	fakeAuditSink
	committed atomic.Int64
	started   chan struct{}
}

func (a *t382CancellableAudit) PrepareStartAttempt(ctx context.Context, input StartAttemptInput) func() string {
	close(a.started)
	<-ctx.Done()
	return func() string { a.committed.Add(1); return a.fakeAuditSink.StartAttempt(input) }
}
func TestT382AuditPreparationStopsAtDeadlineOrCancellation(t *testing.T) {
	for _, kind := range []string{"wall", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			server, calls := t302CountingServer(t, http.StatusOK)
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
			rpm := &t161RPMCountingStore{}
			engine.Concurrency = rpm
			account := testAccounts("a-1")[0]
			account.RPMLimit = 10
			audit := &t382CancellableAudit{started: make(chan struct{})}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			args.AuditCapture.Sink = audit
			args.Settings.GatewayAttemptStartMinWindowMs = 30_000
			budget := int64(32_150)
			if kind == "cancel" {
				budget = 60_000
			}
			wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: &budget}, nil)
			if err != nil {
				t.Fatal(err)
			}
			args.RequestCoordination.GatewayRequestWallBudget = wall
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			args.Signal = ctx
			if kind == "cancel" {
				go func() { <-audit.started; cancel() }()
			}
			start := time.Now()
			_, err = engine.FetchFirstAvailableUpstream(ctx, args)
			elapsed := time.Since(start)
			a, c, r := rpm.countsWithRefunds()
			if err == nil || elapsed > 500*time.Millisecond || calls.Load() != 0 || audit.committed.Load() != 0 || a+c-r != 0 {
				t.Fatalf("准备未有界中止：elapsed=%v err=%v http=%d audit=%d rpm=%d+%d-%d", elapsed, err, calls.Load(), audit.committed.Load(), a, c, r)
			}
		})
	}
}

type t382FirstBlockedGovernor struct{ calls atomic.Int64 }

func (g *t382FirstBlockedGovernor) Acquire(ctx context.Context) (func(), error) {
	if g.calls.Add(1) == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return func() {}, nil
}
func TestT382PermitLostBeforeDispatchSelectsNextAccount(t *testing.T) {
	server, calls := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}, "a-2": {server.URL}}
	store := &t382LostPermitStore{newHandoffProbeKeyModelStore()}
	engine.KeyModelStore = store
	engine.KeyModel = t382LostAdmission{}
	governor := &t382FirstBlockedGovernor{}
	engine.Transport.Governor = governor
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1"), revisedSingleKeyTestAccount("a-2")})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	args.Signal = ctx
	result, err := engine.FetchFirstAvailableUpstream(ctx, args)
	if err != nil {
		t.Fatalf("许可丢失应重新选号，不应伪装客户端取消：%v", err)
	}
	defer result.Response.Body.Close()
	if result.Account.ID != "a-2" || calls.Load() != 1 || governor.calls.Load() != 2 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 || ctx.Err() != nil {
		t.Fatalf("account=%s http=%d governor=%d attempts=%d ctx=%v", result.Account.ID, calls.Load(), governor.calls.Load(), args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(), ctx.Err())
	}
}

type t382AmbiguousRPM struct {
	t161RPMCountingStore
	err error
}

func (s *t382AmbiguousRPM) ConsumeRPM(ctx context.Context, id string, limit int) (bool, int, int64, error) {
	_, _, _, _ = s.t161RPMCountingStore.ConsumeRPM(ctx, id, limit)
	<-ctx.Done()
	return false, 0, 0, s.err
}
func TestT382AmbiguousRPMErrorPreserved(t *testing.T) {
	server, calls := countUpstream(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
	original := errors.New("RPM result unknown after EVAL")
	store := &t382AmbiguousRPM{err: original}
	engine.Concurrency = store
	account := testAccounts("a-1")[0]
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(32_150)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	args.RequestCoordination.GatewayRequestWallBudget = wall
	_, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
	if !errors.Is(err, original) || calls.Load() != 1 {
		t.Fatalf("必须保留不可判定消费的原始错误：err=%v calls=%d", err, calls.Load())
	}
	_, _, refunds := store.countsWithRefunds()
	if refunds != 0 {
		t.Fatalf("不可判定消费不得盲退：refunds=%d", refunds)
	}
}

type t382SecondQueueGovernor struct {
	calls atomic.Int64
	delay time.Duration
}

func (g *t382SecondQueueGovernor) Acquire(ctx context.Context) (func(), error) {
	if g.calls.Add(1) == 2 {
		timer := time.NewTimer(g.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return func() {}, nil
}

func TestT382GrokFallbackLocalQueueExcluded(t *testing.T) {
	var requests, soft atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			time.Sleep(60 * time.Millisecond)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("access denied"))
			return
		}
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: ok\n\n"))
	}))
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
	driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
	engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
	governor := &t382SecondQueueGovernor{delay: 220 * time.Millisecond}
	engine.Transport.Governor = governor
	rpm := &t161RPMCountingStore{}
	engine.Concurrency = rpm
	quality := &t382Quality{}
	engine.HotQualityAttemptFactory = func(HotQualityLifecycleInput) HotQualityAttemptLifecycle { return quality }
	account := testAccounts("a-1")[0]
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.Settings.GatewayAttemptStartMinWindowMs = 0
	args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: 160}
	args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(FirstByteDeadlineDecisionInput, AccountCandidate, gatewayrouting.NormalRouteAttemptFirstByteDeadline, *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
		soft.Add(1)
		return FirstByteDeadlineActionContinue
	}
	start := time.Now()
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Response.Body.Close()
	result.MarkFirstOutput()
	if elapsed < 270*time.Millisecond {
		t.Errorf("用户请求总耗时缺少回退排队：%v", elapsed)
	}
	if quality.firstByte < 40 || quality.firstByte > 150 {
		t.Errorf("首字应保留首轮上游时间并扣除回退排队，got %.1f ms", quality.firstByte)
	}
	if soft.Load() != 0 {
		t.Errorf("本地等待错误触发软截止 %d 次", soft.Load())
	}
	a, c, r := rpm.countsWithRefunds()
	if requests.Load() != 2 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 || a+c-r != 1 {
		t.Errorf("回退逻辑记账错误 http=%d attempt=%d rpm=%d+%d-%d", requests.Load(), args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(), a, c, r)
	}
}

func TestT382GrokFallbackSoftDeadlineKeepsUpstreamElapsed(t *testing.T) {
	cases := []struct {
		name                     string
		first, second, threshold time.Duration
	}{
		{name: "prior_upstream_time", first: 100 * time.Millisecond, second: 150 * time.Millisecond, threshold: 200 * time.Millisecond},
		{name: "already_observed_once", first: 100 * time.Millisecond, second: 20 * time.Millisecond, threshold: 50 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests, soft atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					time.Sleep(tc.first)
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				time.Sleep(tc.second)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: ok\n\n"))
			}))
			defer server.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			engine.Transport.Governor = &t382SecondQueueGovernor{delay: 200 * time.Millisecond}
			quality := &t382Quality{}
			engine.HotQualityAttemptFactory = func(HotQualityLifecycleInput) HotQualityAttemptLifecycle { return quality }
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: tc.threshold.Milliseconds()}
			args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(FirstByteDeadlineDecisionInput, AccountCandidate, gatewayrouting.NormalRouteAttemptFirstByteDeadline, *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
				soft.Add(1)
				return FirstByteDeadlineActionContinue
			}
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Response.Body.Close()
			result.MarkFirstOutput()
			if soft.Load() != 1 {
				t.Errorf("逻辑 attempt 应恰好观察一次已消耗的上游时间，got %d", soft.Load())
			}
			expected := float64((tc.first + tc.second).Milliseconds())
			if quality.firstByte < expected-35 || quality.firstByte > expected+80 {
				t.Errorf("首字上游时间 got %.1fms, expected near %.1fms", quality.firstByte, expected)
			}
		})
	}
}

type t382FailSecondGovernor struct{ calls atomic.Int64 }

func (g *t382FailSecondGovernor) Acquire(ctx context.Context) (func(), error) {
	if g.calls.Add(1) == 2 {
		timer := time.NewTimer(220 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil, errors.New("fallback governor unavailable")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return func() {}, nil
}

type t382CaptureFailedDispatcher struct {
	fakeFailureDispatcher
	elapsed atomic.Int64
}

func (d *t382CaptureFailedDispatcher) HandleFailedUpstreamResponse(ctx context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	d.elapsed.Store(gatewayupstream.NowMs() - input.AttemptStartedAt)
	return d.fakeFailureDispatcher.HandleFailedUpstreamResponse(ctx, input)
}
func TestT382GrokFailedFallbackQueueExcluded(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("access denied"))
	}))
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
	driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
	engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
	engine.Transport.Governor = &t382FailSecondGovernor{}
	dispatcher := &t382CaptureFailedDispatcher{fakeFailureDispatcher: fakeFailureDispatcher{failedResult: FailedUpstreamResponseResult{Action: FailedResponseActionSkipAccount}}}
	engine.FailureDispatcher = dispatcher
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	start := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err == nil || time.Since(start) < 260*time.Millisecond || calls.Load() != 1 {
		t.Fatalf("fallback 场景错误：elapsed=%v err=%v calls=%d", time.Since(start), err, calls.Load())
	}
	if got := dispatcher.elapsed.Load(); got < 40 || got > 150 {
		t.Errorf("回退未出站的本地等待不能算上游耗时：%dms", got)
	}
}

func TestT382GrokFallbackObservationReportsLogicalTime(t *testing.T) {
	cases := []struct {
		name                     string
		first, second, threshold time.Duration
	}{
		{name: "observation_in_fallback", first: 100 * time.Millisecond, second: 150 * time.Millisecond, threshold: 200 * time.Millisecond},
		{name: "observation_before_fallback", first: 100 * time.Millisecond, second: 20 * time.Millisecond, threshold: 50 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					time.Sleep(tc.first)
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				time.Sleep(tc.second)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: ok\n\n"))
			}))
			defer server.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://cli-chat-proxy.grok.com/v1/chat/completions"}}
			driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			engine.Transport.Governor = &t382SecondQueueGovernor{delay: 200 * time.Millisecond}
			req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			threshold := tc.threshold.Milliseconds()
			args.RequestCoordination.NormalRouteFirstByteConfig = &gatewayrouting.NormalRouteFirstByteRuntimeConfig{SchedulingPreference: "speed_first", FirstByteDeadlineMs: threshold}
			args.RequestCoordination.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{TotalTimeDeadlineMs: &threshold}
			firstEvents := make(chan FirstByteDeadlineDecisionInput, 4)
			totalEvents := make(chan gatewayupstream.TotalTimeDeadlineDecisionInput, 4)
			thresholdEvents := make(chan int64, 4)
			args.RequestCoordination.OnNormalRouteFirstByteDeadline = func(input FirstByteDeadlineDecisionInput, _ AccountCandidate, _ gatewayrouting.NormalRouteAttemptFirstByteDeadline, _ *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction {
				firstEvents <- input
				return FirstByteDeadlineActionContinue
			}
			args.RequestCoordination.OnNormalRouteTotalTimeDeadline = func(input gatewayupstream.TotalTimeDeadlineDecisionInput, _ AccountCandidate, configured int64) FirstByteDeadlineAction {
				totalEvents <- input
				thresholdEvents <- configured
				return FirstByteDeadlineActionContinue
			}
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Response.Body.Close()
			if len(firstEvents) != 1 || len(totalEvents) != 1 {
				t.Fatalf("同一逻辑 attempt 各维度应恰好观察一次：first=%d total=%d", len(firstEvents), len(totalEvents))
			}
			first, total, configured := <-firstEvents, <-totalEvents, <-thresholdEvents
			if first.TimeoutMs != threshold || first.ElapsedMs < threshold-20 || first.ElapsedMs > threshold+100 {
				t.Errorf("首字回调口径错误：elapsed=%d timeout=%d threshold=%d", first.ElapsedMs, first.TimeoutMs, threshold)
			}
			if total.TimeoutMs != threshold || total.ElapsedMs < threshold-20 || total.ElapsedMs > threshold+100 || configured != threshold {
				t.Errorf("总时间回调口径错误：elapsed=%d timeout=%d threshold=%d configured=%d", total.ElapsedMs, total.TimeoutMs, threshold, configured)
			}
		})
	}
}

func TestT382FallbackDeadlineErrorReportsLogicalThreshold(t *testing.T) {
	for _, dimension := range []string{"first_byte", "total_time"} {
		t.Run(dimension, func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
			defer server.Close()
			defer close(release)
			delay := int64(80)
			report := &gatewayupstream.DeadlineReport{ElapsedOffsetMs: 120, TimeoutMs: 200}
			options := gatewayupstream.UpstreamRequestOptions{Method: http.MethodGet}
			if dimension == "first_byte" {
				options.FirstByteDeadlineMs = &delay
				options.FirstByteDeadlineReport = report
				options.OnFirstByteDeadline = func(FirstByteDeadlineDecisionInput) FirstByteDeadlineAction { return FirstByteDeadlineActionAbort }
			} else {
				options.TotalTimeDeadlineMs = &delay
				options.TotalTimeDeadlineReport = report
				options.OnTotalTimeDeadline = func(gatewayupstream.TotalTimeDeadlineDecisionInput) FirstByteDeadlineAction {
					return FirstByteDeadlineActionAbort
				}
			}
			_, err := gatewayupstream.RequestUpstream(context.Background(), server.URL, options, gatewayupstream.TransportDeps{})
			if dimension == "first_byte" {
				var deadline *gatewayupstream.GatewayFirstByteTimeoutError
				if !errors.As(err, &deadline) || deadline.TimeoutMs != 200 {
					t.Fatalf("首字超时应报告原阈值：%T %v", err, err)
				}
			} else {
				var deadline *gatewayupstream.NormalRouteTotalTimeTimeoutError
				if !errors.As(err, &deadline) || deadline.TimeoutMs != 200 || deadline.ElapsedMs < 180 || deadline.ElapsedMs > 300 {
					t.Fatalf("总时间错误应报告逻辑耗时和原阈值：%T %+v", err, deadline)
				}
			}
		})
	}
}
