package gatewayproxyhealth

// T363 复审 B-2：内存驱动的成功清理与 Redis CAS 路径同语义——观察点之后记录
// 的新失败不能被迟到成功抹掉（生产装配 Redis；内存驱动用于开发/测试）。

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryUpstreamBucketSuccessSkipsFailuresAfterObservation(t *testing.T) {
	clock := newFakeClock(1_000_000)
	service := NewProxyHealthService(clock.Now, nil, ProxyHealthOptions{}, nil)
	account := accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	keys := GatewayUpstreamBucketKeys(account, BucketScopeUpstream)
	if len(keys) == 0 {
		t.Fatal("fixture 应产生上游桶键")
	}
	key := keys[0]

	// 失败时间晚于成功观察点（模拟并发请求在成功落地后才写入失败）。
	service.setMemoryEntry(key, upstreamBucketFailureEntry{
		Key:             key,
		Reason:          "upstream_transport_failure",
		FailureCount:    2,
		FirstFailedAtMs: clock.NowMs(),
		LastFailedAtMs:  clock.NowMs() + 1,
	}, int64(time.Hour/time.Millisecond))
	if service.RecordGatewayUpstreamBucketSuccess(account, FailureRecordOptions{BucketScope: BucketScopeUpstream}) {
		t.Fatal("观察点之后的新失败不得报告已清理")
	}
	if _, ok := service.getMemoryEntry(key); !ok {
		t.Fatal("观察点之后的新失败不得被迟到成功抹掉")
	}

	// 失败早于观察点：正常清理。
	entry, _ := service.getMemoryEntry(key)
	entry.LastFailedAtMs = clock.NowMs() - 1
	entry.LastFailureGeneration = nil
	service.setMemoryEntry(key, entry, int64(time.Hour/time.Millisecond))
	if !service.RecordGatewayUpstreamBucketSuccess(account, FailureRecordOptions{BucketScope: BucketScopeUpstream}) {
		t.Fatal("观察点之前的失败应被成功清理并报告已清理")
	}
	if _, ok := service.getMemoryEntry(key); ok {
		t.Fatal("观察点之前的失败应被成功清理")
	}
}

// TestMemoryUpstreamBucketExplicitTTLOutlivesDefaultAvoidTTL 锁定条目 TTL 计入
// ExplicitUntilMs：即使 AvoidUntilMs 缺失或短于显式策略期限，条目也保留到显式
// 期限之后；显式期限内成功清理返回 false，到期后才清理成功。
func TestMemoryUpstreamBucketExplicitTTLOutlivesDefaultAvoidTTL(t *testing.T) {
	clock := newFakeClock(1_000_000)
	service := NewProxyHealthService(clock.Now, nil, ProxyHealthOptions{}, nil)
	account := accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	keys := GatewayUpstreamBucketKeys(account, BucketScopeUpstream)
	if len(keys) == 0 {
		t.Fatal("fixture 应产生上游桶键")
	}
	key := keys[0]
	explicitUntil := clock.NowMs() + 240_000
	service.setMemoryEntry(key, upstreamBucketFailureEntry{
		Key:             key,
		Reason:          "upstream_transport_failure",
		FailureCount:    2,
		FirstFailedAtMs: clock.NowMs(),
		LastFailedAtMs:  clock.NowMs(),
		ExplicitUntilMs: int64Ptr(explicitUntil),
	}, 120_000)

	// 超过默认 AvoidTTL+FailureWindow 的最小 TTL，但仍在显式期限保留期内。
	clock.Advance(200_000)
	if _, ok := service.getMemoryEntry(key); !ok {
		t.Fatal("显式期限长于默认 TTL 时条目不得提前过期")
	}
	if service.RecordGatewayUpstreamBucketSuccess(account, FailureRecordOptions{BucketScope: BucketScopeUpstream}) {
		t.Fatal("显式期限内成功不得报告已清理")
	}
	if _, ok := service.getMemoryEntry(key); !ok {
		t.Fatal("显式期限内成功不得清理条目")
	}
	// 显式期限到期后，成功清理恢复正常。
	clock.Advance(50_000)
	if !service.RecordGatewayUpstreamBucketSuccess(account, FailureRecordOptions{BucketScope: BucketScopeUpstream}) {
		t.Fatal("显式期限到期后成功应报告已清理")
	}
	if _, ok := service.getMemoryEntry(key); ok {
		t.Fatal("显式期限到期后成功应清理条目")
	}
}

// TestMemoryUpstreamBucketSuccessCleanupAtomicWithConcurrentFailure 锁定单锁
// 比较+删除：成功观察点之后写入的并发失败任何时候都不得被迟到成功删除。
func TestMemoryUpstreamBucketSuccessCleanupAtomicWithConcurrentFailure(t *testing.T) {
	account := accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	keys := GatewayUpstreamBucketKeys(account, BucketScopeUpstream)
	if len(keys) == 0 {
		t.Fatal("fixture 应产生上游桶键")
	}
	for round := 0; round < 200; round++ {
		service := NewProxyHealthService(func() time.Time { return time.UnixMilli(1000) }, nil, ProxyHealthOptions{}, nil)
		for _, key := range keys {
			service.setMemoryEntry(key, upstreamBucketFailureEntry{
				Key:             key,
				Reason:          "upstream_transport_failure",
				FailureCount:    1,
				FirstFailedAtMs: 999,
				LastFailedAtMs:  999,
			}, int64(time.Hour/time.Millisecond))
		}
		var firstObservation atomic.Bool
		observationReady := make(chan struct{})
		service.clock = func() time.Time {
			if firstObservation.CompareAndSwap(false, true) {
				close(observationReady)
				return time.UnixMilli(1000)
			}
			return time.UnixMilli(2000)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			service.RecordGatewayUpstreamBucketSuccess(account, FailureRecordOptions{BucketScope: BucketScopeUpstream})
		}()
		go func() {
			defer wg.Done()
			<-observationReady
			service.RecordGatewayUpstreamBucketFailure(account, "err", FailureRecordOptions{BucketScope: BucketScopeUpstream})
		}()
		wg.Wait()
		for _, key := range keys {
			if _, ok := service.getMemoryEntry(key); !ok {
				t.Fatalf("第 %d 轮：并发写入的新失败被迟到成功删除（key=%s）", round, key)
			}
		}
	}
}
