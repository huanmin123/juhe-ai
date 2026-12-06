package gatewayrouting

// T301：请求级 attempt tracker 的并发安全回归。tracker 同时被派发引擎主
// goroutine 与 transport timer 的 speed-first 剩余候选评估访问；公开方法必须
// 在内部互斥锁下操作 map/计数，-race 下无竞争、预算不超限。

import (
	"sync"
	"testing"
)

func TestGatewayRequestAttemptTrackerConcurrentAccess(t *testing.T) {
	tracker, err := NewGatewayRequestAttemptTracker(nil)
	if err != nil {
		t.Fatalf("tracker: %v", err)
	}
	const workers = 8
	const iterations = 200
	const limit = 1000

	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				key := "acc-" + intToString(worker) + "-" + intToString(i)
				identity := GatewayDispatchAttemptIdentity{
					AccountRuntimeKey:     key,
					PhysicalCredentialKey: key,
					ProtocolModelKey:      key,
				}
				_, _ = tracker.CanAttemptAccount(CanAttemptAccountInput{
					AccountRuntimeKey:     key,
					PhysicalCredentialKey: key,
				})
				_, _ = tracker.TryRecordDispatchAttempt(GatewayDispatchAttemptRecordInput{
					GatewayDispatchAttemptIdentity: identity,
				})
				_, _ = tracker.TryRecordRealOutboundAttempt(limit)
				_ = tracker.RealOutboundAttempts()
				_ = tracker.Snapshot()
			}
		}(worker)
	}
	wg.Wait()

	if got := tracker.RealOutboundAttempts(); got > limit {
		t.Fatalf("真实出站计数越过上限: %d > %d", got, limit)
	}
	snapshot := tracker.Snapshot()
	if snapshot.RealOutboundAttempts > limit {
		t.Fatalf("快照越上限: %d", snapshot.RealOutboundAttempts)
	}
}

func intToString(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
