package gatewaydispatch

// BUG-0379 收口（交接后出口的 Key 模型前台许可结算）：许可在
// dispatchsingle.go 交接（pendingKeyModelAttempt = nil）给出站执行与响应/
// 错误处理链之后，attemptoutcomes.go 的下列出口此前既不随结果转出、也不落
// 既有显式结算点，直接把错误上抛出引擎——前台许可与续租悬挂至 lease 过期：
//   - handleUpstreamAttemptResponse 失败响应臂 HandleFailedUpstreamResponse
//     内部错误出口（unknown：响应已收到、协议结局无法判定，与拿到响应的
//     失败分支同语义）；
//   - handleUpstreamAttemptError 墙钟预算耗尽 rethrow 出口（unknown：请求
//     生命周期中止、无上游协议结局证据，与取消/首字截止分支同语义）；
//   - handleUpstreamAttemptError 已证实传输失败主路径的派发器内部错误出口
//     （upstream_not_complete：与下方跳过/换 Key 臂同语义）；
//   - handleUpstreamAttemptError 同账户重试预约失败出口（unknown：与紧邻的
//     RetrySameAccount 臂同语义）；
//   - handleUpstreamAttemptError 尾部出口（upstream_not_complete：与跳过臂
//     同语义；当前生产派发器不可达，防御性收口）。
//
// 断言口径：恰好一次释放（unknown → ReleaseForeground 恰 1 次；
// upstream_not_complete → RecordFailure 恰 1 次，前台许可随失败意图在
// store 内消费，不走独立释放）、续租停止（已武装的续租 timer 被 settle
// 取消，直测另断言 settle 终态关闭）、未结算许可数为 0（对准入捕获的
// permit 再做 ReleaseForeground 探测应返回 false，即许可不再活动）。
// 错误臂四条出口复用 attemptErrorHarness 直测；响应臂经
// FetchFirstAvailableUpstream 端到端驱动（失败派发器注入内部错误）。全程
// 不依赖 sleep/墙钟：续租 timer 用手工 scheduler 只武装不点火。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// handoffRenewalScheduler 记录续租 timer 的手工 scheduler：只武装不点火，
// 供断言 settle 后续租 timer 已取消（续租停止）。
type handoffRenewalScheduler struct {
	mu      sync.Mutex
	handles []*handoffRenewalHandle
}

type handoffRenewalHandle struct {
	cancelled atomic.Bool
}

func (s *handoffRenewalScheduler) After(_ int64, _ func()) gatewayaccounteffects.SchedulerHandle {
	handle := &handoffRenewalHandle{}
	s.mu.Lock()
	s.handles = append(s.handles, handle)
	s.mu.Unlock()
	return handle
}

func (h *handoffRenewalHandle) Cancel() { h.cancelled.Store(true) }

func (s *handoffRenewalScheduler) allCancelled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, handle := range s.handles {
		if !handle.cancelled.Load() {
			return false
		}
	}
	return true
}

// handoffAdmissionWithScheduler 用真实准入状态机驱动前台许可，并注入手工
// 续租 scheduler（端到端用例借它断言续租停止）。
type handoffAdmissionWithScheduler struct {
	scheduler *handoffRenewalScheduler
}

func (a handoffAdmissionWithScheduler) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	input.Scheduler = a.scheduler
	return gatewayaccounteffects.PrepareGatewayKeyModelAttempt(ctx, store, input)
}

// handoffProbeKeyModelStore 在 recordingKeyModelStore 上补记 RecordFailure
// 与准入 permit：upstream_not_complete 结算的「释放」发生在 store 的
// RecordFailure 内部（失败意图消费前台许可），不产生 ReleaseForeground。
type handoffProbeKeyModelStore struct {
	*recordingKeyModelStore
	mu                 sync.Mutex
	recordFailureCalls atomic.Int64
	capturedPermit     *gatewayaccounteffects.KeyModelForegroundPermit
}

func newHandoffProbeKeyModelStore() *handoffProbeKeyModelStore {
	return &handoffProbeKeyModelStore{
		recordingKeyModelStore: &recordingKeyModelStore{inner: gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(nil)},
	}
}

func (s *handoffProbeKeyModelStore) AdmitForeground(ctx context.Context, capability gatewayaccounteffects.CapabilityKey, attemptID string) (gatewayaccounteffects.KeyModelAdmissionResult, error) {
	result, err := s.inner.AdmitForeground(ctx, capability, attemptID)
	if err == nil && result.Permit != nil {
		permit := *result.Permit
		s.mu.Lock()
		s.capturedPermit = &permit
		s.mu.Unlock()
	}
	return result, err
}

func (s *handoffProbeKeyModelStore) RecordFailure(ctx context.Context, intent gatewayaccounteffects.KeyModelFailureIntent) (gatewayaccounteffects.KeyModelFailureResult, error) {
	s.recordFailureCalls.Add(1)
	return s.inner.RecordFailure(ctx, intent)
}

// newHandoffRealKeyModelAttempt 通过真实准入状态机取得带续租 timer 的前台
// 许可 attempt，供错误臂直测把许可交接进错误处理上下文。
func newHandoffRealKeyModelAttempt(t *testing.T, store *handoffProbeKeyModelStore, scheduler *handoffRenewalScheduler) *gatewayaccounteffects.GatewayKeyModelAttempt {
	t.Helper()
	preparation, err := gatewayaccounteffects.PrepareGatewayKeyModelAttempt(context.Background(), store, gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
		Route: gatewayaccounteffects.GatewayKeyModelCapability{
			AccountID: "a-1",
			Capability: gatewayaccounteffects.CapabilityKey{
				CredentialSourceAccountID: "a-1",
				KeyFingerprint:            "key-a",
				ClientModel:               "gpt-test",
				ClientEndpointFamily:      "openai_chat",
				FinalUpstreamModel:        "gpt-test",
				UpstreamEndpointMode:      "chat",
				DispatchRevision:          1,
			},
		},
		RequestID:     "req-keymodel-handoff",
		AttemptID:     "attempt-keymodel-handoff",
		FailureBudget: gatewayaccounteffects.NewGatewayKeyModelFailureBudget(),
		Scheduler:     scheduler,
	})
	if err != nil {
		t.Fatalf("Key 模型前台准入失败：%v", err)
	}
	if preparation.Status != gatewayaccounteffects.AttemptPreparationAdmitted || preparation.Attempt == nil {
		t.Fatalf("Key 模型前台准入应成功，status=%s", preparation.Status)
	}
	return preparation.Attempt
}

// assertHandedOffPermitSettled 断言已交接的 Key 模型前台许可已按期望 outcome
// 结算：恰好一次释放、settle 终态关闭（续租停止）、未结算许可数为 0。
func assertHandedOffPermitSettled(t *testing.T, store *handoffProbeKeyModelStore, attempt *gatewayaccounteffects.GatewayKeyModelAttempt, expectUpstreamNotComplete bool) {
	t.Helper()
	releases := store.releaseCalls.Load()
	failures := store.recordFailureCalls.Load()
	if expectUpstreamNotComplete {
		if failures != 1 || releases != 0 {
			t.Fatalf("许可应按 upstream_not_complete 恰好结算一次（失败意图恰 1 次、许可随意图消费无独立释放），recordFailure=%d release=%d", failures, releases)
		}
	} else {
		if releases != 1 || failures != 0 {
			t.Fatalf("许可应按 unknown 恰好释放一次，release=%d recordFailure=%d", releases, failures)
		}
	}
	select {
	case <-attempt.WaitTerminal():
	default:
		t.Fatalf("许可 settle 终态应已关闭（续租应停止）")
	}
	store.mu.Lock()
	permit := store.capturedPermit
	store.mu.Unlock()
	if permit == nil {
		t.Fatalf("准入应捕获前台 permit")
	}
	releasedAgain, err := store.inner.ReleaseForeground(context.Background(), *permit)
	if err != nil {
		t.Fatalf("permit 活动状态探测失败：%v", err)
	}
	if releasedAgain {
		t.Fatalf("许可仍处于活动状态（未结算许可数应为 0）")
	}
}

// handoffStubFailureDispatcher 可编程失败派发器：注入 HandleUpstreamRequestError
// 的返回值，驱动派发器内部错误出口与非法动作尾部出口。
type handoffStubFailureDispatcher struct {
	handleErrorCalls atomic.Int64
	action           string
	err              error
}

func (d *handoffStubFailureDispatcher) HandleFailedUpstreamResponse(_ context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	if input.Response != nil && input.Response.Body != nil {
		_, _ = io.Copy(io.Discard, input.Response.Body)
		_ = input.Response.Body.Close()
	}
	return FailedUpstreamResponseResult{}, d.err
}

func (d *handoffStubFailureDispatcher) HandleUpstreamRequestError(_ context.Context, input UpstreamRequestErrorInput) (UpstreamRequestErrorResult, error) {
	d.handleErrorCalls.Add(1)
	return UpstreamRequestErrorResult{
		Action:      d.action,
		LastAttempt: &UpstreamAttempt{AccountID: input.Account.ID, UpstreamURL: input.UpstreamURL, Message: input.Error.Error()},
	}, d.err
}

func (d *handoffStubFailureDispatcher) IsOpaqueUpstreamFailoverAllowed(_ *gatewaypreauth.GatewayRequest) bool {
	return false
}

// provenStartedTransportFailure 构造已证实的「上游已启动未完成」传输失败
// （PrimaryStartedGatewayTransportError 包 StartedTransportError），使错误
// 臂进入主路径（635 行观察结算臂不覆盖该形态）。
func provenStartedTransportFailure() error {
	return &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("上游连接被重置")}}
}

// TestHandleUpstreamAttemptResponseHandleErrorSettlesKeyModelPermit：响应臂
// 失败派发器内部错误出口。修复前许可既不随结果转出也不结算（release=0、
// 续租 timer 未取消、permit 仍活动）；修复后就地按 unknown 结算。
func TestHandleUpstreamAttemptResponseHandleErrorSettlesKeyModelPermit(t *testing.T) {
	t.Run("失败响应派发器内部错误出口结算已交接许可", func(t *testing.T) {
		failServer := sequentialServer(t, 1<<30, http.StatusInternalServerError)
		t.Cleanup(failServer.Close)
		engine, driver, _ := newTestEngine(t)
		store := newHandoffProbeKeyModelStore()
		scheduler := &handoffRenewalScheduler{}
		engine.KeyModelStore = store
		engine.KeyModel = handoffAdmissionWithScheduler{scheduler: scheduler}
		engine.FailureDispatcher = &handoffStubFailureDispatcher{err: errors.New("失败派发器内部错误")}
		account := multiKeyTestAccount("a-1", "key-a", "key-b")
		driver.urlByAccount = map[string][]string{
			"a-1": {failServer.URL + "/v1/chat/completions"},
		}
		req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
		args := fastDispatchArgs(t, req, []AccountCandidate{account})
		if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
			t.Fatalf("失败派发器内部错误应整请求上抛")
		}
		if store.releaseCalls.Load() != 1 {
			t.Fatalf("许可应按 unknown 恰好释放一次，release=%d", store.releaseCalls.Load())
		}
		if !scheduler.allCancelled() {
			t.Fatalf("许可结算后续租 timer 应已取消（续租停止）")
		}
		store.mu.Lock()
		permit := store.capturedPermit
		store.mu.Unlock()
		if permit == nil {
			t.Fatalf("准入应捕获前台 permit")
		}
		releasedAgain, err := store.inner.ReleaseForeground(context.Background(), *permit)
		if err != nil {
			t.Fatalf("permit 活动状态探测失败：%v", err)
		}
		if releasedAgain {
			t.Fatalf("许可仍处于活动状态（未结算许可数应为 0）")
		}
	})
}

// TestHandleUpstreamAttemptErrorWallBudgetRethrowSettlesKeyModelPermit：错误
// 臂墙钟预算耗尽 rethrow 出口。修复前错误直接上抛出引擎、许可悬挂；修复后
// 按 unknown 结算再 rethrow。
func TestHandleUpstreamAttemptErrorWallBudgetRethrowSettlesKeyModelPermit(t *testing.T) {
	t.Run("墙钟预算耗尽 rethrow 出口结算已交接许可", func(t *testing.T) {
		harness := newAttemptErrorHarness(t)
		store := newHandoffProbeKeyModelStore()
		scheduler := &handoffRenewalScheduler{}
		attempt := newHandoffRealKeyModelAttempt(t, store, scheduler)
		wallErr := &GatewayRequestWallBudgetExhaustedError{BudgetKind: WallBudgetKindWall}
		_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], wallErr, func(errorCtx *upstreamAttemptErrorContext) {
			errorCtx.keyModelAttempt = attempt
		})
		if err != nil {
			t.Fatalf("墙钟耗尽 rethrow 出口不应产生二次错误：%v", err)
		}
		if kind != errorKindRethrow || stop.rethrown != wallErr {
			t.Fatalf("墙钟耗尽错误应原样上抛，kind=%v rethrown=%v", kind, stop.rethrown)
		}
		assertHandedOffPermitSettled(t, store, attempt, false)
		if !scheduler.allCancelled() {
			t.Fatalf("许可结算后续租 timer 应已取消（续租停止）")
		}
	})
}

// TestHandleUpstreamAttemptErrorHandleErrorSettlesKeyModelPermit：错误臂主
// 路径（已证实传输失败）的派发器内部错误出口。修复前 handleErr 直接上抛、
// 许可悬挂；修复后按 upstream_not_complete 结算（与下方跳过/换 Key 臂同语义）。
func TestHandleUpstreamAttemptErrorHandleErrorSettlesKeyModelPermit(t *testing.T) {
	t.Run("传输失败派发器内部错误出口结算已交接许可", func(t *testing.T) {
		harness := newAttemptErrorHarness(t)
		store := newHandoffProbeKeyModelStore()
		scheduler := &handoffRenewalScheduler{}
		attempt := newHandoffRealKeyModelAttempt(t, store, scheduler)
		dispatcher := &handoffStubFailureDispatcher{action: FailedResponseActionSkipAccount, err: errors.New("失败派发器内部错误")}
		harness.engine.FailureDispatcher = dispatcher
		handlerErr := provenStartedTransportFailure()
		_, kind, _, err := harness.errorContext(testAccounts("a-1")[0], handlerErr, func(errorCtx *upstreamAttemptErrorContext) {
			errorCtx.keyModelAttempt = attempt
		})
		if dispatcher.handleErrorCalls.Load() != 1 {
			t.Fatalf("应真实到达失败派发器调用点，calls=%d", dispatcher.handleErrorCalls.Load())
		}
		if err == nil || err.Error() != "失败派发器内部错误" {
			t.Fatalf("派发器内部错误应原样上抛，err=%v", err)
		}
		if kind != errorKindHandled {
			t.Fatalf("kind = %v", kind)
		}
		assertHandedOffPermitSettled(t, store, attempt, true)
		if !scheduler.allCancelled() {
			t.Fatalf("许可结算后续租 timer 应已取消（续租停止）")
		}
	})
}

// TestHandleUpstreamAttemptErrorSameAccountRetryReserveErrorSettlesKeyModelPermit：
// 错误臂同账户重试预约失败出口（早于下方既有结算点）。修复前 retryErr 直接
// 上抛、许可悬挂；修复后按 unknown 结算（与紧邻的 RetrySameAccount 臂同语义）。
func TestHandleUpstreamAttemptErrorSameAccountRetryReserveErrorSettlesKeyModelPermit(t *testing.T) {
	t.Run("同账户重试预约失败出口结算已交接许可", func(t *testing.T) {
		harness := newAttemptErrorHarness(t)
		harness.input.settings.SameAccountRetryFastFailMaxMs = 60_000
		reserveCalls := atomic.Int64{}
		harness.input.reserveSameAccountRetry = func(_ gatewayrouting.GatewayDispatchAttemptIdentity, _ string, _ string) (string, error) {
			reserveCalls.Add(1)
			return "", errors.New("同账户重试预约失败")
		}
		store := newHandoffProbeKeyModelStore()
		scheduler := &handoffRenewalScheduler{}
		attempt := newHandoffRealKeyModelAttempt(t, store, scheduler)
		handlerErr := provenStartedTransportFailure()
		_, kind, _, err := harness.errorContext(testAccounts("a-1")[0], handlerErr, func(errorCtx *upstreamAttemptErrorContext) {
			errorCtx.keyModelAttempt = attempt
		})
		if reserveCalls.Load() != 1 {
			t.Fatalf("应真实到达同账户重试预约点，calls=%d", reserveCalls.Load())
		}
		if err == nil || err.Error() != "同账户重试预约失败" {
			t.Fatalf("预约错误应原样上抛，err=%v", err)
		}
		if kind != errorKindHandled {
			t.Fatalf("kind = %v", kind)
		}
		assertHandedOffPermitSettled(t, store, attempt, false)
		if !scheduler.allCancelled() {
			t.Fatalf("许可结算后续租 timer 应已取消（续租停止）")
		}
	})
}

// TestHandleUpstreamAttemptErrorTailSkipSettlesKeyModelPermit：错误臂尾部
// 出口（派发器返回非 skip_account 动作时落到 errorStopSkipAccount）。当前
// 生产派发器不可达，属防御性收口：修复后按 upstream_not_complete 结算。
func TestHandleUpstreamAttemptErrorTailSkipSettlesKeyModelPermit(t *testing.T) {
	t.Run("传输失败尾部出口结算已交接许可", func(t *testing.T) {
		harness := newAttemptErrorHarness(t)
		store := newHandoffProbeKeyModelStore()
		scheduler := &handoffRenewalScheduler{}
		attempt := newHandoffRealKeyModelAttempt(t, store, scheduler)
		dispatcher := &handoffStubFailureDispatcher{action: ""}
		harness.engine.FailureDispatcher = dispatcher
		handlerErr := provenStartedTransportFailure()
		_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], handlerErr, func(errorCtx *upstreamAttemptErrorContext) {
			errorCtx.keyModelAttempt = attempt
		})
		if dispatcher.handleErrorCalls.Load() != 1 {
			t.Fatalf("应真实到达失败派发器调用点，calls=%d", dispatcher.handleErrorCalls.Load())
		}
		if err != nil {
			t.Fatalf("尾部出口不应上抛错误：%v", err)
		}
		if kind != errorKindHandled || stop.kind != errorStopSkipAccount {
			t.Fatalf("尾部出口应按跳过账户停止，kind=%v stop=%v", kind, stop.kind)
		}
		assertHandedOffPermitSettled(t, store, attempt, true)
		if !scheduler.allCancelled() {
			t.Fatalf("许可结算后续租 timer 应已取消（续租停止）")
		}
	})
}
