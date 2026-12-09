package gatewayaccounteffects

import (
	"context"
	"sync"
	"testing"
)

// BUG-0384：keyModel 终态结算 IO（RecordFailure / ClaimJ1Confirmation / 许可
// 释放）是交付后记账，不得随请求 ctx 取消失效；terminalOnce memoize 固化首次
// 结果——主结算块裸 ctx 首败后，兜底面的脱离重试只会拿到同一错误，必须在
// settleOnce 入口脱离请求生命周期。
type ctxRecordingKeyModelStore struct {
	*mockKeyModelStore
	mu                sync.Mutex
	recordFailureCtxs []context.Context
	releaseCtxs       []context.Context
}

func (s *ctxRecordingKeyModelStore) RecordFailure(ctx context.Context, intent KeyModelFailureIntent) (KeyModelFailureResult, error) {
	s.mu.Lock()
	s.recordFailureCtxs = append(s.recordFailureCtxs, ctx)
	s.mu.Unlock()
	return s.mockKeyModelStore.RecordFailure(ctx, intent)
}

func (s *ctxRecordingKeyModelStore) ReleaseForeground(ctx context.Context, permit KeyModelForegroundPermit) (bool, error) {
	s.mu.Lock()
	s.releaseCtxs = append(s.releaseCtxs, ctx)
	s.mu.Unlock()
	return s.mockKeyModelStore.ReleaseForeground(ctx, permit)
}

func TestBug0384UpstreamNotCompleteSurvivesCancelledRequestContext(t *testing.T) {
	store := &ctxRecordingKeyModelStore{mockKeyModelStore: newMockKeyModelStore()}
	route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
	attempt, _, _ := prepareAttemptForTest(t, store, route, NewGatewayKeyModelFailureBudget())
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := attempt.ReportUpstreamNotComplete(cancelled); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	recordCtxs := append([]context.Context{}, store.recordFailureCtxs...)
	store.mu.Unlock()
	if len(recordCtxs) != 1 {
		t.Fatalf("RecordFailure calls = %d", len(recordCtxs))
	}
	if err := recordCtxs[0].Err(); err != nil {
		t.Fatalf("RecordFailure received a cancelled ctx: %v", err)
	}
}

func TestBug0384CompleteSuccessSurvivesCancelledRequestContext(t *testing.T) {
	store := &ctxRecordingKeyModelStore{mockKeyModelStore: newMockKeyModelStore()}
	route := GatewayKeyModelCapability{AccountID: "acc-1", Capability: testCapability()}
	attempt, _, _ := prepareAttemptForTest(t, store, route, NewGatewayKeyModelFailureBudget())
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := attempt.ReportCompleteSuccess(cancelled); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	releaseCtxs := append([]context.Context{}, store.releaseCtxs...)
	store.mu.Unlock()
	if len(releaseCtxs) != 1 {
		t.Fatalf("ReleaseForeground calls = %d", len(releaseCtxs))
	}
	if err := releaseCtxs[0].Err(); err != nil {
		t.Fatalf("ReleaseForeground received a cancelled ctx: %v", err)
	}
}
