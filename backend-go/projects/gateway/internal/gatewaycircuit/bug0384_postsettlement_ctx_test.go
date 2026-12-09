package gatewaycircuit

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// BUG-0384：帧完成（成功侧治愈）与中性结算都是交付后记账，不得随请求 ctx
// 取消失效——客户端交付后断开时请求 ctx 已 canceled，结算 IO 必败（生产
// 2026-12-09 WARN，BUG-0376 成功侧结算漏网点）。本文件锁定「结算 IO 收到的
// ctx 不随请求取消」契约：MemoryStore 本身不感知 ctx，由记录 store 直接断言
// 传给存储层的 ctx 生命周期（生产对应 go-redis 每命令的 ctx 检查）。
type ctxRecordingCircuitStore struct {
	Store
	mu   sync.Mutex
	ctxs []context.Context
}

func (s *ctxRecordingCircuitStore) CompleteConfirmation(ctx context.Context, input CompleteConfirmationInput) (MutationResult, error) {
	s.mu.Lock()
	s.ctxs = append(s.ctxs, ctx)
	s.mu.Unlock()
	return s.Store.CompleteConfirmation(ctx, input)
}

func (s *ctxRecordingCircuitStore) recordedCompletionCtxs() []context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]context.Context{}, s.ctxs...)
}

func newBug0384ConfirmationAttempt(t *testing.T) (*Attempt, *ctxRecordingCircuitStore, Scope) {
	t.Helper()
	// suspect 在 clock=0 进入 SUSPECT（retryAt=3000），推进到 3000 后才能认领
	// confirmation 租约（对齐 TestConfirmationSettlementDeduplicates）。
	clock := int64(0)
	memory, err := NewMemoryStore(MemoryStoreOptions{Capacity: 100, Now: func() int64 { return clock }, Random: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatalf("NewMemoryStore: %v", err)
	}
	wrapped := &ctxRecordingCircuitStore{Store: memory}
	service, _ := newTestService(t, wrapped, ServiceOptions{Now: func() int64 { return clock }})
	if _, err := service.SuspectForegroundFailure(context.Background(), suspectForegroundInput{
		scope:                        protocolModelScope(testAccount(), LaneText, strPtr("gpt-4o")),
		dispatchRevision:             revisionOf(t, testAccount()),
		confirmationFailuresRequired: int64Ptr(2),
		reason:                       "bug0384: connect failed",
	}); err != nil {
		t.Fatalf("suspect: %v", err)
	}
	clock = 3_000
	prepare, err := service.PrepareAttempt(context.Background(), PrepareAttemptInput{
		Account: testAccount(), RequestLane: LaneText, Model: strPtr("gpt-4o"),
		ConfirmationLeaseDurationMs: 30_000, FailureEvidenceKey: strPtr(strings.Repeat("b", 64)),
	})
	if err != nil || prepare.Outcome != PrepareDispatchable || prepare.Attempt == nil || !prepare.Attempt.IsConfirmation() {
		t.Fatalf("prepare = (%s, %v)", prepare.Outcome, err)
	}
	scope := protocolModelScope(testAccount(), LaneText, strPtr("gpt-4o"))
	return prepare.Attempt, wrapped, scope
}

func assertSettlementCtxAlive(t *testing.T, ctxs []context.Context) {
	t.Helper()
	if len(ctxs) == 0 {
		t.Fatal("settlement never reached the store")
	}
	for i, ctx := range ctxs {
		if err := ctx.Err(); err != nil {
			t.Fatalf("settlement ctx %d is already dead: %v", i, err)
		}
	}
}

func TestBug0384FramingCompleteSurvivesCancelledRequestContext(t *testing.T) {
	attempt, wrapped, _ := newBug0384ConfirmationAttempt(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	framing, err := attempt.ReportFramingComplete(cancelled)
	if err != nil || framing == nil {
		t.Fatalf("ReportFramingComplete under cancelled ctx = (%v, %v)", framing, err)
	}
	assertSettlementCtxAlive(t, wrapped.recordedCompletionCtxs())
}

func TestBug0384UnknownSettlementSurvivesCancelledRequestContext(t *testing.T) {
	attempt, wrapped, _ := newBug0384ConfirmationAttempt(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	neutral, err := attempt.ReportUnknown(cancelled)
	if err != nil || neutral == nil {
		t.Fatalf("ReportUnknown under cancelled ctx = (%v, %v)", neutral, err)
	}
	assertSettlementCtxAlive(t, wrapped.recordedCompletionCtxs())
}
