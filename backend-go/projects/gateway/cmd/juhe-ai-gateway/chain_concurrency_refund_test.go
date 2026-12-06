package main

// T303②（AI 账户每分钟请求上限设计 §4.1/§4.3）适配器级退还测试：所有 Acquired
// 槽必须携带 ReleaseUnused；未出站释放（memory 同锁 / Redis 单次 EVAL）退还
// 占槽预记的 1 次 RPM 且幂等；普通 Release 保持「不回退 RPM」语义。

import (
	"context"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
)

// TestChainConcurrencyStoreRedisReleaseUnusedRefundsRPM：Redis 适配器闭包
// （miniredis）——ReleaseUnused 退还且幂等，Release 不退。
func TestChainConcurrencyStoreRedisReleaseUnusedRefundsRPM(t *testing.T) {
	server := miniredis.RunT(t)
	nowMs := int64(1_800_000) // bucket = 30, reset = 1_860_000
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	tracker, err := gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{
		Client:    client,
		Namespace: "chain-concurrency-refund-test",
		Clock:     func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewRedisAccountConcurrency: %v", err)
	}
	store := newChainConcurrencyStore(tracker)
	ctx := context.Background()

	slot, err := store.TryAcquireAsync(ctx, "acc-refund", 1, gatewaydispatchAcquireOptions())
	if err != nil || !slot.Acquired {
		t.Fatalf("占槽失败: slot=%+v err=%v", slot, err)
	}
	if slot.ReleaseUnused == nil {
		t.Fatal("所有 Acquired 槽必须携带 ReleaseUnused（T303②）")
	}
	if slot.RPMLimit != 2 || slot.RPMResetAtMs != 1_860_000 {
		t.Fatalf("槽 RPM 观测 = current %d / limit %d reset %d, want current 1 / limit 2 reset 1_860_000",
			slot.RPMCurrent, slot.RPMLimit, slot.RPMResetAtMs)
	}

	// 未出站释放：同窗口退还 1 次；重复调用（重试路径）不得重复退。
	slot.ReleaseUnused()
	slot.ReleaseUnused() // idempotent
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 0 {
		t.Fatalf("未出站释放后 RPM = %d, want 0（退还 1 次且幂等）", state.Used)
	}
	if got := tracker.CurrentAccountConcurrency("acc-refund", ""); got != 0 {
		t.Fatalf("未出站释放后并发 = %d, want 0", got)
	}

	// 普通 Release 不退：重新占槽后 RPM 保持 1。
	again, err := store.TryAcquireAsync(ctx, "acc-refund", 1, gatewaydispatchAcquireOptions())
	if err != nil || !again.Acquired || again.RPMCurrent != 1 {
		t.Fatalf("重新占槽 = %+v err %v, want 成功且 RPM 1", again, err)
	}
	again.Release()
	again.Release() // idempotent
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 1 {
		t.Fatalf("普通 Release 后 RPM = %d, want 1（不回退）", state.Used)
	}
	if got := tracker.CurrentAccountConcurrency("acc-refund", ""); got != 0 {
		t.Fatalf("普通 Release 后并发 = %d, want 0", got)
	}
}

// TestChainConcurrencyStoreMemoryReleaseUnusedRefundsRPM：memory 适配器闭包
// 同契约——ReleaseUnused 同锁退还，Release 不退。
func TestChainConcurrencyStoreMemoryReleaseUnusedRefundsRPM(t *testing.T) {
	tracker := gatewayclientip.NewMemoryAccountConcurrency(nil)
	store := newChainConcurrencyStore(tracker)
	ctx := context.Background()

	slot, err := store.TryAcquireAsync(ctx, "acc-mem-refund", 1, gatewaydispatchAcquireOptions())
	if err != nil || !slot.Acquired {
		t.Fatalf("占槽失败: slot=%+v err=%v", slot, err)
	}
	if slot.ReleaseUnused == nil {
		t.Fatal("所有 Acquired 槽必须携带 ReleaseUnused（T303②）")
	}
	slot.ReleaseUnused()
	if got := tracker.CurrentAccountConcurrency("acc-mem-refund", ""); got != 0 {
		t.Fatalf("未出站释放后并发 = %d, want 0", got)
	}
	if state := tracker.CurrentAccountRPM("acc-mem-refund"); state.Used != 0 {
		t.Fatalf("未出站释放后 RPM = %d, want 0（同锁退还）", state.Used)
	}

	again, err := store.TryAcquireAsync(ctx, "acc-mem-refund", 1, gatewaydispatchAcquireOptions())
	if err != nil || !again.Acquired || again.RPMCurrent != 1 {
		t.Fatalf("重新占槽 = %+v err %v, want 成功且 RPM 1", again, err)
	}
	again.Release()
	if state := tracker.CurrentAccountRPM("acc-mem-refund"); state.Used != 1 {
		t.Fatalf("普通 Release 后 RPM = %d, want 1（不回退）", state.Used)
	}
}
