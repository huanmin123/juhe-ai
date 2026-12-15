package gatewayaccounteffects

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// T312：Key 模型前台许可的结算结果、释放/续租失败在指标与日志中可观测，
// 不改变许可语义（settle 仍恒返回 nil、幂等）。

type t312FaultStore struct {
	KeyModelRuntimeStore

	mu                sync.Mutex
	renewErr          error
	renewNil          bool
	releaseErr        error
	mainProbeErr      error
	recordFailureErr  error
	recordFailureCall int
}

func (s *t312FaultStore) RenewForeground(ctx context.Context, permit KeyModelForegroundPermit) (*KeyModelForegroundPermit, error) {
	s.mu.Lock()
	renewErr, renewNil := s.renewErr, s.renewNil
	s.mu.Unlock()
	if renewErr != nil {
		return nil, renewErr
	}
	if renewNil {
		return nil, nil
	}
	return s.KeyModelRuntimeStore.RenewForeground(ctx, permit)
}

func (s *t312FaultStore) ReleaseForeground(ctx context.Context, permit KeyModelForegroundPermit) (bool, error) {
	s.mu.Lock()
	releaseErr := s.releaseErr
	s.mu.Unlock()
	if releaseErr != nil {
		return false, releaseErr
	}
	return s.KeyModelRuntimeStore.ReleaseForeground(ctx, permit)
}

func (s *t312FaultStore) RecordMainProbeFailure(ctx context.Context, capability CapabilityKey, permit KeyModelForegroundPermit) error {
	s.mu.Lock()
	err := s.mainProbeErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.KeyModelRuntimeStore.RecordMainProbeFailure(ctx, capability, permit)
}

func (s *t312FaultStore) RecordFailure(ctx context.Context, intent KeyModelFailureIntent) (KeyModelFailureResult, error) {
	s.mu.Lock()
	s.recordFailureCall++
	err := s.recordFailureErr
	s.mu.Unlock()
	if err != nil {
		return KeyModelFailureResult{}, err
	}
	return s.KeyModelRuntimeStore.RecordFailure(ctx, intent)
}

type t312CapturingLogger struct {
	mu     sync.Mutex
	events []string
}

func (l *t312CapturingLogger) Info(map[string]any, string) {}
func (l *t312CapturingLogger) Warn(fields map[string]any, _ string) {
	event, _ := fields["event"].(string)
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}
func (l *t312CapturingLogger) Error(map[string]any, string) {}

func (l *t312CapturingLogger) has(event string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, got := range l.events {
		if got == event {
			return true
		}
	}
	return false
}

func t312Prepare(t *testing.T, store KeyModelRuntimeStore, route GatewayKeyModelCapability, logger Logger) (*GatewayKeyModelAttempt, *ManualScheduler) {
	t.Helper()
	scheduler := NewManualScheduler()
	preparation, err := PrepareGatewayKeyModelAttempt(context.Background(), store, PrepareGatewayKeyModelAttemptInput{
		Route:         route,
		RequestID:     "req-t312",
		AttemptID:     "att-t312",
		FailureBudget: NewGatewayKeyModelFailureBudget(),
		Scheduler:     scheduler,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if preparation.Status != AttemptPreparationAdmitted || preparation.Attempt == nil {
		t.Fatalf("preparation = %+v，want admitted + attempt", preparation)
	}
	return preparation.Attempt, scheduler
}

func t312MetricValue(t *testing.T, prefix string) float64 {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/__aisys__/metrics", nil)
	recorder := httptest.NewRecorder()
	gatewayusage.MetricsHandler().ServeHTTP(recorder, request)
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		if !strings.HasPrefix(line, prefix+" ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			break
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatalf("解析指标 %q 失败: %v\n%s", line, err, recorder.Body.String())
		}
		return value
	}
	t.Fatalf("指标序列缺失 %q:\n%s", prefix, recorder.Body.String())
	return 0
}

func t312WaitFor(t *testing.T, cond func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(message)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestT312SettlementAndReleaseFailureObservable(t *testing.T) {
	store := &t312FaultStore{
		KeyModelRuntimeStore: newMockKeyModelStore(),
		releaseErr:           errors.New("redis release 失败"),
	}
	logger := &t312CapturingLogger{}
	route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
	attempt, _ := t312Prepare(t, store, route, logger)

	const settlementPrefix = `juhe_ai_gateway_key_model_permit_settlements_total{outcome="complete_success",service="juhe-ai"}`
	const failurePrefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="release_failed"}`
	beforeSettlement := t312MetricValue(t, settlementPrefix)
	beforeFailure := t312MetricValue(t, failurePrefix)

	if err := attempt.ReportCompleteSuccess(context.Background()); err != nil {
		t.Fatalf("ReportCompleteSuccess: %v", err)
	}
	if got := t312MetricValue(t, settlementPrefix); got != beforeSettlement+1 {
		t.Fatalf("结算结果计数未增加: before=%v after=%v", beforeSettlement, got)
	}
	if got := t312MetricValue(t, failurePrefix); got != beforeFailure+1 {
		t.Fatalf("释放失败计数未增加: before=%v after=%v", beforeFailure, got)
	}
	if !logger.has("foreground_permit_release_failed") {
		t.Fatalf("释放失败告警未记录: %v", logger.events)
	}
	// settle 语义保持不变：重复上报幂等且仍返回 nil。
	if err := attempt.ReportUnknown(context.Background()); err != nil {
		t.Fatalf("重复 settle 应返回 nil: %v", err)
	}
	if got := t312MetricValue(t, settlementPrefix); got != beforeSettlement+1 {
		t.Fatalf("重复 settle 不得重复计结算: got=%v", got)
	}
}

func TestT312RenewFailureObservable(t *testing.T) {
	t.Run("renew_failed", func(t *testing.T) {
		store := &t312FaultStore{
			KeyModelRuntimeStore: newMockKeyModelStore(),
			renewErr:             errors.New("redis renew 失败"),
		}
		logger := &t312CapturingLogger{}
		route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
		attempt, scheduler := t312Prepare(t, store, route, logger)

		const prefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_failed"}`
		before := t312MetricValue(t, prefix)
		if fired := scheduler.Fire(); fired != 1 {
			t.Fatalf("renew timer fired = %d, want 1", fired)
		}
		if got := t312MetricValue(t, prefix); got != before+1 {
			t.Fatalf("续租失败计数未增加: before=%v after=%v", before, got)
		}
		if !logger.has("foreground_permit_renew_failed") {
			t.Fatalf("续租失败告警未记录: %v", logger.events)
		}
		// 失去许可后终态有效结果为 unknown。
		const settlementPrefix = `juhe_ai_gateway_key_model_permit_settlements_total{outcome="unknown",service="juhe-ai"}`
		beforeSettlement := t312MetricValue(t, settlementPrefix)
		if err := attempt.ReportCompleteSuccess(context.Background()); err != nil {
			t.Fatalf("settle: %v", err)
		}
		if got := t312MetricValue(t, settlementPrefix); got != beforeSettlement+1 {
			t.Fatalf("许可丢失后应按 unknown 结算: before=%v after=%v", beforeSettlement, got)
		}
	})

	t.Run("renew_lost", func(t *testing.T) {
		store := &t312FaultStore{
			KeyModelRuntimeStore: newMockKeyModelStore(),
			renewNil:             true,
		}
		logger := &t312CapturingLogger{}
		route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
		attempt, scheduler := t312Prepare(t, store, route, logger)

		const prefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_lost"}`
		before := t312MetricValue(t, prefix)
		scheduler.Fire()
		if got := t312MetricValue(t, prefix); got != before+1 {
			t.Fatalf("续租丢失计数未增加: before=%v after=%v", before, got)
		}
		if !logger.has("foreground_permit_renew_lost") {
			t.Fatalf("续租丢失告警未记录: %v", logger.events)
		}
		_ = attempt.ReportUnknown(context.Background())
	})
}

func TestT312FenceAndIntentWriteFailuresObservable(t *testing.T) {
	t.Run("main_probe_fence_write_failed", func(t *testing.T) {
		store := &t312FaultStore{
			KeyModelRuntimeStore: newMockKeyModelStore(),
			mainProbeErr:         errors.New("fence write 失败"),
		}
		logger := &t312CapturingLogger{}
		route := GatewayKeyModelCapability{AccountID: "acc-1", IsMainProbe: true, Capability: testCapability()}
		attempt, _ := t312Prepare(t, store, route, logger)
		const prefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="main_probe_fence_write_failed"}`
		before := t312MetricValue(t, prefix)
		if err := attempt.ReportUpstreamNotComplete(context.Background()); err != nil {
			t.Fatalf("settle: %v", err)
		}
		if got := t312MetricValue(t, prefix); got != before+1 {
			t.Fatalf("主探测 fence 写失败计数未增加: before=%v after=%v", before, got)
		}
		if !logger.has("main_probe_fence_write_failed") {
			t.Fatalf("主探测 fence 写失败告警未记录: %v", logger.events)
		}
	})

	t.Run("failure_intent_write_failed", func(t *testing.T) {
		store := &t312FaultStore{
			KeyModelRuntimeStore: newMockKeyModelStore(),
			recordFailureErr:     errors.New("intent write 失败"),
		}
		logger := &t312CapturingLogger{}
		route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
		attempt, _ := t312Prepare(t, store, route, logger)
		const prefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="failure_intent_write_failed"}`
		before := t312MetricValue(t, prefix)
		if err := attempt.ReportUpstreamNotComplete(context.Background()); err != nil {
			t.Fatalf("settle: %v", err)
		}
		if got := t312MetricValue(t, prefix); got != before+1 {
			t.Fatalf("失败意图写失败计数未增加: before=%v after=%v", before, got)
		}
		if !logger.has("key_model_failure_intent_write_failed") {
			t.Fatalf("失败意图写失败告警未记录: %v", logger.events)
		}
	})
}

func TestT312PrecommitReleaseFailureObservable(t *testing.T) {
	store := &t312FaultStore{
		KeyModelRuntimeStore: newMockKeyModelStore(),
		releaseErr:           errors.New("redis precommit release 失败"),
	}
	logger := &t312CapturingLogger{}
	route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
	attempt, _ := t312Prepare(t, store, route, logger)

	const prefix = `juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="precommit_release_failed"}`
	before := t312MetricValue(t, prefix)
	attempt.MarkPrecommit()
	t312WaitFor(t, func() bool { return logger.has("foreground_precommit_release_failed") }, "precommit 释放失败告警未记录")
	if got := t312MetricValue(t, prefix); got != before+1 {
		t.Fatalf("precommit 释放失败计数未增加: before=%v after=%v", before, got)
	}
}
