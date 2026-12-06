package gatewayclientip

// T303②（AI 账户每分钟请求上限设计 §4.1/§4.2/§4.3）退还契约测试：占槽预记
// 的 RPM 只属于该槽的首次真实出站；「未真实出站即释放」的槽位在同一把锁
// （memory）/ 单次 EVAL（Redis）内退还 1 次，且仅当退款窗口仍是当前窗口时
// 生效；普通 Release 不回退 RPM 的既有语义不变。

import (
	"context"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// TestMemoryAccountConcurrencyReleaseUnusedRPMWindow 覆盖 memory 驱动
// ReleaseUnusedRPM 的窗口校验与下限：同窗口减 1、窗口滚动后按旧窗口退款跳过
// （绝不在新窗口减 1）、rpmResetAtMs<=0 无操作；退款与释放同锁完成。
func TestMemoryAccountConcurrencyReleaseUnusedRPMWindow(t *testing.T) {
	clock := newManualClock(time.UnixMilli(1_800_000)) // bucket = 30, reset = 1_860_000
	tracker := NewMemoryAccountConcurrency(clock)

	// 契约：同窗口退还减 1（释放并发与退还同锁完成）。
	first := tracker.TryAcquire("acc-refund", 5, AccountConcurrencyLaneText, 5, 5)
	if !first.Acquired || first.RPMCurrent != 1 || first.RPMResetAtMs != 1_860_000 {
		t.Fatalf("占槽 = %+v, want 成功且 RPM 1 / 窗口 1_860_000", first)
	}
	tracker.ReleaseUnusedRPM("acc-refund", AccountConcurrencyLaneText, first.RPMResetAtMs)
	if got := tracker.CurrentAccountConcurrency("acc-refund", ""); got != 0 {
		t.Fatalf("同窗口退还后并发 = %d, want 0", got)
	}
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 0 {
		t.Fatalf("同窗口退还后 RPM = %d, want 0", state.Used)
	}

	// 契约：rpmResetAtMs <= 0（RPM 未配置槽位）只释放并发，不触碰 RPM。
	second := tracker.TryAcquire("acc-refund", 5, AccountConcurrencyLaneText, 5, 5)
	if !second.Acquired || second.RPMCurrent != 1 {
		t.Fatalf("重占槽 = %+v, want 成功且 RPM 1", second)
	}
	tracker.ReleaseUnusedRPM("acc-refund", AccountConcurrencyLaneText, 0)
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 1 {
		t.Fatalf("零退款窗口后 RPM = %d, want 1（无操作）", state.Used)
	}
	negative := tracker.TryAcquire("acc-negative", 5, AccountConcurrencyLaneText, 5, 5)
	if !negative.Acquired || negative.RPMCurrent != 1 {
		t.Fatalf("负数窗口占槽 = %+v, want 成功且 RPM 1", negative)
	}
	tracker.ReleaseUnusedRPM("acc-negative", AccountConcurrencyLaneText, -1)
	if state := tracker.CurrentAccountRPM("acc-negative"); state.Used != 1 {
		t.Fatalf("负数退款窗口后 RPM = %d, want 1（无操作）", state.Used)
	}

	// 契约：窗口滚动后按旧窗口退还跳过——新窗口计数绝不被减 1。
	clock.advance(2 * time.Minute)
	rolled := tracker.TryAcquire("acc-refund", 5, AccountConcurrencyLaneText, 5, 5)
	if !rolled.Acquired || rolled.RPMCurrent != 1 || rolled.RPMResetAtMs != 1_980_000 {
		t.Fatalf("滚动后占槽 = %+v, want 新窗口计数 1", rolled)
	}
	tracker.ReleaseUnusedRPM("acc-refund", AccountConcurrencyLaneText, first.RPMResetAtMs) // 旧窗口 1_860_000
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 1 {
		t.Fatalf("旧窗口退款后 RPM = %d, want 1（新窗口不受影响）", state.Used)
	}
	// 当前窗口自身的退款仍生效：再占一槽后按当前窗口释放，计数 2 → 1。
	again := tracker.TryAcquire("acc-refund", 5, AccountConcurrencyLaneText, 5, 5)
	if !again.Acquired || again.RPMCurrent != 2 {
		t.Fatalf("当前窗口再占槽 = %+v, want 成功且 RPM 2", again)
	}
	tracker.ReleaseUnusedRPM("acc-refund", AccountConcurrencyLaneText, rolled.RPMResetAtMs)
	if state := tracker.CurrentAccountRPM("acc-refund"); state.Used != 1 {
		t.Fatalf("当前窗口退款后 RPM = %d, want 1", state.Used)
	}
}

// TestMemoryAccountConcurrencyReleaseUnusedRPM 覆盖「释放 + 退还」同一把锁的
// 组合语义：并发回退、RPM 同窗口退还、释放监听器照常通知。
func TestMemoryAccountConcurrencyReleaseUnusedRPM(t *testing.T) {
	clock := newManualClock(time.UnixMilli(1_800_000))
	tracker := NewMemoryAccountConcurrency(clock)
	releases := make(chan AccountConcurrencyReleaseEvent, 1)
	unsubscribe := tracker.SubscribeAccountConcurrencyRelease(func(event AccountConcurrencyReleaseEvent) {
		releases <- event
	})
	defer unsubscribe()

	outcome := tracker.TryAcquire("acc-unused", 5, AccountConcurrencyLaneText, 5, 5)
	if !outcome.Acquired || outcome.RPMCurrent != 1 {
		t.Fatalf("占槽 = %+v, want 成功且 RPM 1", outcome)
	}
	tracker.ReleaseUnusedRPM("acc-unused", AccountConcurrencyLaneText, outcome.RPMResetAtMs)
	if got := tracker.CurrentAccountConcurrency("acc-unused", ""); got != 0 {
		t.Fatalf("未出站释放后并发 = %d, want 0", got)
	}
	if state := tracker.CurrentAccountRPM("acc-unused"); state.Used != 0 {
		t.Fatalf("未出站释放后 RPM = %d, want 0（同锁退还）", state.Used)
	}
	select {
	case event := <-releases:
		if event.AccountID != "acc-unused" {
			t.Fatalf("释放事件 = %+v, want acc-unused", event)
		}
	default:
		t.Fatal("未出站释放必须照常通知释放监听器")
	}
	// rpmResetAtMs = 0（RPM 未配置）：只释放并发，不触碰 RPM。
	acquired := tracker.TryAcquire("acc-unused", 5, AccountConcurrencyLaneText, 5, 0)
	if !acquired.Acquired {
		t.Fatalf("未配置 RPM 占槽 = %+v, want 成功", acquired)
	}
	tracker.ReleaseUnusedRPM("acc-unused", AccountConcurrencyLaneText, 0)
	if got := tracker.CurrentAccountConcurrency("acc-unused", ""); got != 0 {
		t.Fatalf("未配置 RPM 释放后并发 = %d, want 0", got)
	}
}

// TestRedisAccountConcurrencyReleaseUnusedRPM 覆盖 Redis 驱动（miniredis）：
// 未出站释放同窗口退还 1 次；普通 Release 不退；窗口滚动后旧窗口退款跳过且
// 不污染新窗口；重复释放（removed=0）不重复退还；acquire 上限拒绝语义不变。
func TestRedisAccountConcurrencyReleaseUnusedRPM(t *testing.T) {
	server := miniredis.RunT(t)
	nowMs := int64(1_800_000) // bucket = 30, reset = 1_860_000
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	instance, err := NewRedisAccountConcurrency(RedisAccountConcurrencyOptions{
		Client:    client,
		Namespace: "dev",
		Clock:     func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 契约：acquire 上限拒绝语义不变（第 3 次因 rpmLimit=2 拒绝且计数不变）。
	var token string
	for index := 0; index < 2; index++ {
		outcome, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr", AccountConcurrencyLaneText, 120_000, 5, 5, 2)
		if acquireErr != nil || !outcome.Acquired || outcome.RPMCurrent != index+1 {
			t.Fatalf("第 %d 次 acquire = %+v err %v, want 成功", index+1, outcome, acquireErr)
		}
		if index == 0 {
			token = outcome.Token
		}
	}
	blocked, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr", AccountConcurrencyLaneText, 120_000, 5, 5, 2)
	if acquireErr != nil || blocked.Acquired || blocked.RPMCurrent != 2 {
		t.Fatalf("RPM 满拒绝 = %+v err %v, want 拒绝且计数不变", blocked, acquireErr)
	}

	// 契约：普通 Release 只退并发，rpm_count 保留。
	if releaseErr := instance.ReleaseAccountConcurrency(ctx, "acc-rr", AccountConcurrencyLaneText, token); releaseErr != nil {
		t.Fatalf("普通 release 失败: %v", releaseErr)
	}
	if got := instance.CurrentAccountConcurrency("acc-rr", ""); got != 1 {
		t.Fatalf("普通 release 后并发 = %d, want 1（仅释放首个槽）", got)
	}
	states, err := instance.LoadAccountRPMByID(ctx, []string{"acc-rr"})
	if err != nil || states["acc-rr"].Used != 2 {
		t.Fatalf("普通 release 后 RPM = %+v err %v, want 2（不回退）", states, err)
	}

	// 契约：未出站释放在同一 EVAL 内退还 1 次；重复释放（removed=0）不重复退。
	// 同账户同窗口先占两个槽（计数 2）：释放槽 A 两次后计数必须为 1（若
	// removed>0 守卫缺失，第二次 ZREM 的 removed=0 仍会再减到 0）；再释放槽 B
	// 得 0。用独立账户承载（acc-rr 的 RPM 上限已在前段用满）。
	slotA, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr2", AccountConcurrencyLaneText, 120_000, 5, 5, 5)
	if acquireErr != nil || !slotA.Acquired || slotA.RPMCurrent != 1 || slotA.RPMResetAtMs != 1_860_000 {
		t.Fatalf("未出站槽 A acquire = %+v err %v, want 成功且 RPM 1", slotA, acquireErr)
	}
	slotB, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr2", AccountConcurrencyLaneText, 120_000, 5, 5, 5)
	if acquireErr != nil || !slotB.Acquired || slotB.RPMCurrent != 2 {
		t.Fatalf("未出站槽 B acquire = %+v err %v, want 成功且 RPM 2", slotB, acquireErr)
	}
	if err := instance.ReleaseAccountConcurrencyUnusedRPM(ctx, "acc-rr2", AccountConcurrencyLaneText, slotA.Token, slotA.RPMResetAtMs); err != nil {
		t.Fatalf("槽 A 未出站释放失败: %v", err)
	}
	// 槽 A 已被移除（removed=0）：再次未出站释放不得再退（计数保持 1）。
	if err := instance.ReleaseAccountConcurrencyUnusedRPM(ctx, "acc-rr2", AccountConcurrencyLaneText, slotA.Token, slotA.RPMResetAtMs); err != nil {
		t.Fatalf("槽 A 重复未出站释放失败: %v", err)
	}
	raw, err := client.HGet(ctx, instance.accountConcurrencyKey("acc-rr2"), "rpm_count").Result()
	if err != nil || raw != "1" {
		t.Fatalf("槽 A 重复释放后 rpm_count = %q err %v, want 1（removed=0 不重复退）", raw, err)
	}
	if err := instance.ReleaseAccountConcurrencyUnusedRPM(ctx, "acc-rr2", AccountConcurrencyLaneText, slotB.Token, slotB.RPMResetAtMs); err != nil {
		t.Fatalf("槽 B 未出站释放失败: %v", err)
	}
	if got := instance.CurrentAccountConcurrency("acc-rr2", ""); got != 0 {
		t.Fatalf("两槽释放后并发 = %d, want 0", got)
	}
	raw, err = client.HGet(ctx, instance.accountConcurrencyKey("acc-rr2"), "rpm_count").Result()
	if err != nil || raw != "0" {
		t.Fatalf("两槽逐个退还后 rpm_count = %q err %v, want 0", raw, err)
	}

	// 契约：窗口滚动后旧窗口退款跳过——旧存储计数不被减，也不影响新窗口。
	nowMs = 2_400_000 // bucket = 40, reset = 2_460_000
	rolledAcquire, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr3", AccountConcurrencyLaneText, 120_000, 5, 5, 5)
	if acquireErr != nil || !rolledAcquire.Acquired {
		t.Fatalf("滚动前 acquire = %+v err %v, want 成功", rolledAcquire, acquireErr)
	}
	nowMs = 2_460_000 // bucket = 41, reset = 2_520_000
	if err := instance.ReleaseAccountConcurrencyUnusedRPM(ctx, "acc-rr3", AccountConcurrencyLaneText, rolledAcquire.Token, rolledAcquire.RPMResetAtMs); err != nil {
		t.Fatalf("滚动后未出站释放失败: %v", err)
	}
	raw, err = client.HGet(ctx, instance.accountConcurrencyKey("acc-rr3"), "rpm_count").Result()
	if err != nil || raw != "1" {
		t.Fatalf("滚动后旧窗口退款 rpm_count = %q err %v, want 1（跳过，不在新区间减 1）", raw, err)
	}
	rolled, acquireErr := instance.AcquireAccountConcurrency(ctx, "acc-rr2", AccountConcurrencyLaneText, 120_000, 5, 5, 2)
	if acquireErr != nil || !rolled.Acquired || rolled.RPMCurrent != 1 {
		t.Fatalf("新窗口 acquire = %+v err %v, want 成功且新窗口计数 1", rolled, acquireErr)
	}
	// refund_reset = 0（RPM 未配置槽位）：只释放不退还。
	if err := instance.ReleaseAccountConcurrencyUnusedRPM(ctx, "acc-rr2", AccountConcurrencyLaneText, rolled.Token, 0); err != nil {
		t.Fatalf("零退款窗口释放失败: %v", err)
	}
	raw, err = client.HGet(ctx, instance.accountConcurrencyKey("acc-rr2"), "rpm_count").Result()
	if err != nil || raw != "1" {
		t.Fatalf("零退款窗口释放后 rpm_count = %q err %v, want 1", raw, err)
	}
}
