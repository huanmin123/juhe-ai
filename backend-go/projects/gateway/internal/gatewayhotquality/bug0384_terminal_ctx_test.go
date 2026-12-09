package gatewayhotquality

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// BUG-0384：热质量终态记账（含 completed_response / client_canceled）是交付后
// 记账，不得随请求 ctx 取消失效；terminalOnce memoize 会固化首次结果，兜底
// 重试无法挽救，必须在 RecordTerminal 入口脱离请求生命周期。
type ctxRecordingHotQualityStore struct {
	*mockHotQualityStore
	mu           sync.Mutex
	terminalCtxs []context.Context
}

func (s *ctxRecordingHotQualityStore) RecordTerminal(ctx context.Context, input HotQualityRecordTerminalInput) (*HotQualityTerminalMutationResult, error) {
	s.mu.Lock()
	s.terminalCtxs = append(s.terminalCtxs, ctx)
	s.mu.Unlock()
	return s.mockHotQualityStore.RecordTerminal(ctx, input)
}

func (s *ctxRecordingHotQualityStore) recordedTerminalCtxs() []context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]context.Context{}, s.terminalCtxs...)
}

func newBug0384Lifecycle(t *testing.T, store HotQualityStore) (*GatewayHotQualityAttemptLifecycle, *recordingLogger) {
	t.Helper()
	runtime, _, logger := newTestRuntime(store, nil)
	lifecycle, err := NewGatewayHotQualityAttemptLifecycle(GatewayHotQualityAttemptLifecycleInput{
		Runtime:     runtime,
		AttemptID:   "bug0384-at",
		Account:     GatewayHotQualityAccountView{ID: "acc", ProtocolCode: "openai", ProtocolVersion: "2024"},
		RequestLane: "text",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return lifecycle, logger
}

func waitForCondition(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !ready() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
}

func TestBug0384TerminalRecordSurvivesCancelledRequestContext(t *testing.T) {
	wrapped := &ctxRecordingHotQualityStore{mockHotQualityStore: &mockHotQualityStore{t: t}}
	lifecycle, _ := newBug0384Lifecycle(t, wrapped)
	waitForCondition(t, func() bool { return len(wrapped.recordedAttempts()) > 0 })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	lifecycle.RecordTerminal(cancelled, GatewayHotQualityTerminalInput{OutcomeClass: TerminalOutcomeCompletedResponse})
	waitForCondition(t, func() bool { return len(wrapped.recordedTerminals()) > 0 })
	if len(wrapped.recordedTerminals()) != 1 {
		t.Fatalf("terminal calls = %d", len(wrapped.recordedTerminals()))
	}
	ctxs := wrapped.recordedTerminalCtxs()
	if len(ctxs) != 1 {
		t.Fatalf("terminal store calls = %d", len(ctxs))
	}
	if err := ctxs[0].Err(); err != nil {
		t.Fatalf("terminal store received a cancelled ctx: %v", err)
	}
}

func TestBug0384TerminalWarnCarriesError(t *testing.T) {
	wrapped := &ctxRecordingHotQualityStore{mockHotQualityStore: &mockHotQualityStore{t: t, terminalErr: errors.New("redis down")}}
	lifecycle, logger := newBug0384Lifecycle(t, wrapped)
	waitForCondition(t, func() bool { return len(wrapped.recordedAttempts()) > 0 })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	lifecycle.RecordTerminal(cancelled, GatewayHotQualityTerminalInput{OutcomeClass: TerminalOutcomeReadInterruption})
	waitForCondition(t, func() bool { return len(logger.warnings) >= 1 })
	if len(logger.warnings) != 1 || logger.warnings[0] != "记录热质量终态失败" {
		t.Fatalf("warnings = %v", logger.warnings)
	}
	fields := logger.fields[0]
	if fields["event"] != "gateway_hot_quality_terminal_record_failed" || fields["outcomeClass"] != TerminalOutcomeReadInterruption {
		t.Fatalf("fields = %+v", fields)
	}
	if fields["error"] != "redis down" {
		t.Fatalf("WARN 缺少 error 字段: %+v", fields)
	}
}
