package main

// BUG-0377 P3-6 行为级守卫：成功分支的可注入后置结算钩子（热质量、Key
// 结算）必须在租约释放之后执行。收敛前的实现把热质量、速度优先、来源避让、
// Key 确认与亲和写回排在锁复位/释放之前，这些 IO 期间同账户并发
// AcquireRetryLease 会按剩余派发租约（≤300s）等待甚至裁定墙钟预算不足
// （P3-6 复审项）。本用例用阻塞探针确定性固定热质量/Key 的顺序；速度优先、
// 来源避让与 Key/亲和的完整先后（含两者在释放之后）由
// TestResponseRoundTerminalLockLeaseWiring 的函数体顺序断言覆盖。行为用例
// 不依赖生产自然样本：任一被探针观察到的钩子先于释放执行即失败。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
)

// settlementProbeHotQuality 是 HotQualityAttemptLifecycle 的顺序探针。
type settlementProbeHotQuality struct {
	record func(string)
}

func (p settlementProbeHotQuality) MarkFirstByte(*float64) {}

func (p settlementProbeHotQuality) RecordTerminal(context.Context, gatewaydispatch.HotQualityTerminal) {
	p.record("hot_quality")
}

// TestV1SuccessSettlementOrderKeepsLeaseWindowMinimal：锁复位确认 → 释放 →
// 热质量 → Key 结算的确定顺序；后置钩子执行时释放必须已经完成。
func TestV1SuccessSettlementOrderKeepsLeaseWindowMinimal(t *testing.T) {
	loop := newV1TestLoop(t, &recordingFailureSink{})
	releaseDone := make(chan struct{})
	var mu sync.Mutex
	var order []string
	record := func(step string) {
		mu.Lock()
		order = append(order, step)
		mu.Unlock()
	}
	// 后置结算执行时确认租约已释放；未释放则确定性失败，而不是把窗口留给
	// 生产里的并发请求。
	awaitRelease := func(step string) {
		select {
		case <-releaseDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s 在租约释放前执行（P3-6 窗口回归）", step)
		}
	}
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		ConfirmAccountLockSuccess: func() error {
			record("lock_confirm")
			return nil
		},
		HotQualityAttempt: settlementProbeHotQuality{record: func(step string) {
			record(step)
			awaitRelease(step)
		}},
		ConfirmSameAccountApiKeyFailures: func() error {
			record("key_settlement")
			awaitRelease("key_settlement")
			return nil
		},
	}
	release := func() {
		record("release")
		close(releaseDone)
	}
	loop.settleSuccessSideEffects(context.Background(), &gatewaypreauth.DispatchContext{}, dispatched,
		gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true}, release)

	want := []string{"lock_confirm", "release", "hot_quality", "key_settlement"}
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("结算顺序 = %v，要求 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("结算顺序 = %v，要求 %v", got, want)
		}
	}
}
