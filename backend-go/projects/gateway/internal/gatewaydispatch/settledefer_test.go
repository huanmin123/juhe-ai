package gatewaydispatch

// BUG-0379 区分性回归：函数级 defer 兜底结算「已取得、尚未交接」的 Key 模型
// 前台许可。既有 TestKeyModelPermitReleasedOnUndispatchedExit 走响应失败臂
// （两次许可都落在既有显式结算点），无法区分 defer 是否存在；本文件构造
// 「第二次许可取得后命中 dispatchsingle.go 尝试循环内『锁行读失败且本请求已
// 观察到锁行』的 attemptStopLocked 出口」——该出口无任何既有结算点，第二次
// 许可只能由函数级 defer 按 unknown 结算。
//
// 区分性断言（defer 缺位时全部失败）：2 次准入 = 2 次释放；第二次许可的
// WaitTerminal() 关闭；对准入捕获的 permit 再 ReleaseForeground 返回 false
// （未重复结算）。出站尝试数 = 1 证明第二次许可从未交接给出站执行。

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
)

// observationThenErrorLocks：第一次 FindStateAsync 返回非 nil 锁行（使本请求
// 写入账户锁观察），之后返回错误。同账户第二次尝试的派发前锁行读命中错误 +
// 已观察锁行 → attemptStopLocked 出口。
type observationThenErrorLocks struct {
	fakeLocks
	calls atomic.Int64
}

func (f *observationThenErrorLocks) FindStateAsync(_ context.Context, _ string) (*AccountLockStateView, error) {
	if f.calls.Add(1) == 1 {
		return &AccountLockStateView{Generation: 1, IncidentID: "bug0379-defer-regression"}, nil
	}
	return nil, errors.New("锁运行态读取失败")
}

// admitRecordingAdmission 包装真实准入状态机，捕获每次 Admitted 的 attempt
// 句柄，供断言 WaitTerminal。
type admitRecordingAdmission struct {
	mu       sync.Mutex
	attempts []*gatewayaccounteffects.GatewayKeyModelAttempt
}

func (a *admitRecordingAdmission) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	preparation, err := gatewayaccounteffects.PrepareGatewayKeyModelAttempt(ctx, store, input)
	if err == nil && preparation.Attempt != nil {
		a.mu.Lock()
		a.attempts = append(a.attempts, preparation.Attempt)
		a.mu.Unlock()
	}
	return preparation, err
}

func (a *admitRecordingAdmission) snapshotAttempts() []*gatewayaccounteffects.GatewayKeyModelAttempt {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*gatewayaccounteffects.GatewayKeyModelAttempt(nil), a.attempts...)
}

// admitCountingKeyModelStore 在 recordingKeyModelStore（已有 ReleaseForeground
// 计数）之上补记 AdmitForeground 次数与准入 permit。
type admitCountingKeyModelStore struct {
	*recordingKeyModelStore
	admitCalls atomic.Int64
	mu         sync.Mutex
	permits    []gatewayaccounteffects.KeyModelForegroundPermit
}

func (s *admitCountingKeyModelStore) AdmitForeground(ctx context.Context, capability gatewayaccounteffects.CapabilityKey, attemptID string) (gatewayaccounteffects.KeyModelAdmissionResult, error) {
	result, err := s.inner.AdmitForeground(ctx, capability, attemptID)
	if err == nil && result.Permit != nil {
		s.admitCalls.Add(1)
		s.mu.Lock()
		s.permits = append(s.permits, *result.Permit)
		s.mu.Unlock()
	}
	return result, err
}

func (s *admitCountingKeyModelStore) capturedPermits() []gatewayaccounteffects.KeyModelForegroundPermit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gatewayaccounteffects.KeyModelForegroundPermit(nil), s.permits...)
}

// TestUnhandedOffPermitSettledByFunctionLevelDeferOnLockReadFailure：第一次
// 尝试成功读到锁行（写观察）→ 出站 500 → 响应失败臂按既有结算点结算第一次
// 许可 → 同账户重试；第二次尝试重新取得许可后，锁行读失败且本请求已观察到
// 锁行 → attemptStopLocked 出口（无既有结算点）→ 函数级 defer 结算第二次
// 许可。defer 缺位时第二次许可泄漏：releaseCalls=1、第二次 WaitTerminal 不
// 关闭、捕获 permit 仍可释放。
func TestUnhandedOffPermitSettledByFunctionLevelDeferOnLockReadFailure(t *testing.T) {
	// sequentialServer 的 failFirst 语义是「前 N 次调用失败」；注入远超调用
	// 次数的失败额度，保证任何计划外重试也不会意外成功选中。
	failServer := sequentialServer(t, 1<<30, http.StatusInternalServerError)
	t.Cleanup(failServer.Close)
	engine, driver, _ := newTestEngine(t)
	store := &admitCountingKeyModelStore{recordingKeyModelStore: &recordingKeyModelStore{inner: gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(nil)}}
	engine.KeyModelStore = store
	admission := &admitRecordingAdmission{}
	engine.KeyModel = admission
	engine.Locks = &observationThenErrorLocks{}
	// 双 Key 账户是 Key 模型能力解析的前提：单 Key 候选的 SelectedAPIKeyFingerprint
	// 为空，能力解析返回 nil，准入保持 disabled（许可从未取得，断言空转）。
	account := multiKeyTestAccount("a-1", "key-a", "key-b")
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	audit := &recordingAudit{sink: &fakeAuditSink{}}
	args.AuditCapture = AuditCapture{Context: audit, Sink: audit.sink}

	_, dispatchErr := engine.FetchFirstAvailableUpstream(context.Background(), args)

	// 出口到达证明：attemptStopLocked → dispatchResultLocked → 整请求以
	// AccountLockHoldError 终态；审计带锁行读失败 metadata；出站尝试数 = 1
	// 证明第二次许可从未交接给出站执行。
	var lockHoldErr *AccountLockHoldError
	if !errors.As(dispatchErr, &lockHoldErr) {
		t.Fatalf("第二次尝试应命中锁行读失败 fail-closed 出口（AccountLockHoldError），err=%v", dispatchErr)
	}
	assertAuditLabel(t, audit, "account_lock_state_read_failed")
	if audit.sink.started != 1 {
		t.Fatalf("第二次许可必须未交接出站（出站尝试数应为 1），started=%d", audit.sink.started)
	}

	// 区分性断言：2 次准入 = 2 次释放。第一次许可由响应失败臂（既有显式结算
	// 点）结算；第二次许可不经任何既有结算点，只能由函数级 defer 结算。
	if store.admitCalls.Load() != 2 {
		t.Fatalf("两次尝试应各取得一次前台许可，admitCalls=%d", store.admitCalls.Load())
	}
	if store.releaseCalls.Load() != store.admitCalls.Load() {
		t.Fatalf("准入次数与释放次数应相等（第二次许可由 defer 兜底结算），admitCalls=%d releaseCalls=%d", store.admitCalls.Load(), store.releaseCalls.Load())
	}
	attempts := admission.snapshotAttempts()
	if len(attempts) != 2 {
		t.Fatalf("应捕获两次准入的 attempt 句柄，attempts=%d", len(attempts))
	}
	for i, attempt := range attempts {
		select {
		case <-attempt.WaitTerminal():
		case <-time.After(2 * time.Second):
			t.Fatalf("第 %d 次许可的终态信号未关闭（defer 兜底缺位）", i+1)
		}
	}
	for i, permit := range store.capturedPermits() {
		releasedAgain, err := store.inner.ReleaseForeground(context.Background(), permit)
		if err != nil {
			t.Fatalf("第 %d 次许可重复释放探测失败：%v", i+1, err)
		}
		if releasedAgain {
			t.Fatalf("第 %d 次许可已被结算释放，再 ReleaseForeground 应返回 false（未重复结算）", i+1)
		}
	}
}
