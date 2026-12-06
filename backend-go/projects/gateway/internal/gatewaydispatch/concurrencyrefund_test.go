package gatewaydispatch

// T303②/T301（AI 账户每分钟请求上限设计 §4.1/§4.2/§4.4）引擎层退还语义测试：
// wrapConcurrencySlotRPMRefund 保证「未出站释放走 ReleaseUnused 恰一次、已
// 出站释放走原 Release 恰一次、并发释放只生效一次」；speed-first 预留槽与
// 普通占槽同口径——引擎 take 后未真实出站即放弃同样退还（T301 取消 §4.4
// 预留槽例外）。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

// TestWrapConcurrencySlotRPMRefundUndispatchedRelease：未出站释放走
// ReleaseUnused 恰一次，原 Release 不计数；重复释放幂等。
func TestWrapConcurrencySlotRPMRefundUndispatchedRelease(t *testing.T) {
	var plainRelease, unusedRelease atomic.Int64
	slot := ConcurrencySlot{
		Release:       func() { plainRelease.Add(1) },
		ReleaseUnused: func() { unusedRelease.Add(1) },
	}
	wrapConcurrencySlotRPMRefund(&slot)
	slot.Release()
	slot.Release()
	slot.Release()
	if plainRelease.Load() != 0 {
		t.Fatalf("未出站释放不得走原 Release, releases = %d", plainRelease.Load())
	}
	if unusedRelease.Load() != 1 {
		t.Fatalf("未出站释放必须走 ReleaseUnused 恰一次, releaseUnused = %d", unusedRelease.Load())
	}
}

// TestWrapConcurrencySlotRPMRefundDispatchedRelease：MarkFirstDispatch 后释放
// 走原 Release 恰一次，ReleaseUnused 不计数。
func TestWrapConcurrencySlotRPMRefundDispatchedRelease(t *testing.T) {
	var plainRelease, unusedRelease atomic.Int64
	slot := ConcurrencySlot{
		Release:       func() { plainRelease.Add(1) },
		ReleaseUnused: func() { unusedRelease.Add(1) },
	}
	wrapConcurrencySlotRPMRefund(&slot)
	if slot.MarkFirstDispatch == nil {
		t.Fatal("包装后必须装配 MarkFirstDispatch")
	}
	slot.MarkFirstDispatch()
	slot.Release()
	slot.Release()
	if plainRelease.Load() != 1 {
		t.Fatalf("已出站释放必须走原 Release 恰一次, releases = %d", plainRelease.Load())
	}
	if unusedRelease.Load() != 0 {
		t.Fatalf("已出站释放不得退还, releaseUnused = %d", unusedRelease.Load())
	}
}

// TestWrapConcurrencySlotRPMRefundConcurrentRelease：并发释放（未标记/已标记）
// 都只生效一次。
func TestWrapConcurrencySlotRPMRefundConcurrentRelease(t *testing.T) {
	var plainRelease, unusedRelease atomic.Int64
	newSlot := func() ConcurrencySlot {
		return ConcurrencySlot{
			Release:       func() { plainRelease.Add(1) },
			ReleaseUnused: func() { unusedRelease.Add(1) },
		}
	}
	runConcurrent := func(mark bool) {
		slot := newSlot()
		wrapConcurrencySlotRPMRefund(&slot)
		if mark && slot.MarkFirstDispatch != nil {
			slot.MarkFirstDispatch()
		}
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slot.Release()
			}()
		}
		wg.Wait()
	}
	runConcurrent(false)
	if unusedRelease.Load() != 1 || plainRelease.Load() != 0 {
		t.Fatalf("并发未出站释放: releases = %d releaseUnused = %d, want 0/1", plainRelease.Load(), unusedRelease.Load())
	}
	runConcurrent(true)
	if plainRelease.Load() != 1 || unusedRelease.Load() != 1 {
		t.Fatalf("并发已出站释放: releases = %d releaseUnused = %d, want 1/1", plainRelease.Load(), unusedRelease.Load())
	}
}

// TestWrapConcurrencySlotRPMRefundNilReleaseUnused：ReleaseUnused == nil 的槽
// （未接退还语义的测试装配）不包装，原 Release 原样生效。
func TestWrapConcurrencySlotRPMRefundNilReleaseUnused(t *testing.T) {
	var plainRelease atomic.Int64
	slot := ConcurrencySlot{Release: func() { plainRelease.Add(1) }}
	wrapConcurrencySlotRPMRefund(&slot)
	if slot.Release == nil {
		t.Fatal("ReleaseUnused == nil 时必须保持原 Release")
	}
	slot.Release()
	if plainRelease.Load() != 1 {
		t.Fatalf("原 Release 未生效, releases = %d", plainRelease.Load())
	}
	if slot.MarkFirstDispatch != nil {
		t.Fatal("未包装槽不得装配 MarkFirstDispatch")
	}
	// nil 槽与空槽安全。
	wrapConcurrencySlotRPMRefund(nil)
	wrapConcurrencySlotRPMRefund(&ConcurrencySlot{})
}

// TestReservedSlotUnusedReleaseRefunds：预留槽在从未出站的情况下被释放
// （上游 URL 为空 → 候选跳过 → releaseTransientState 释放）时走 ReleaseUnused
// 恰一次并退还预记 RPM；原 Release 不计数（T301 起预留槽与普通占槽同口径）。
func TestReservedSlotUnusedReleaseRefunds(t *testing.T) {
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {}} // 显式空 URL：候选在出站前跳过
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	var reservedRelease, reservedUnused atomic.Int64
	args := dispatchArgs(t, req, testAccounts("a-1"))
	args.PreAcquiredConcurrency = &SpeedFirstCutoverReservationHandle{
		TakeForAccount: func(account AccountCandidate) (ConcurrencySlot, bool) {
			return ConcurrencySlot{
				Acquired:      true,
				Current:       1,
				Limit:         account.ConcurrencyLimit,
				Release:       func() { reservedRelease.Add(1) },
				ReleaseUnused: func() { reservedUnused.Add(1) },
			}, true
		},
	}
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatal("无上游 URL 的池应耗尽失败")
	}
	if reservedRelease.Load() != 0 {
		t.Fatalf("预留槽未出站释放不得走原 Release, releases = %d", reservedRelease.Load())
	}
	if reservedUnused.Load() != 1 {
		t.Fatalf("预留槽未出站释放必须退还恰一次, releaseUnused = %d", reservedUnused.Load())
	}
}

// TestReservedSlotDispatchedReleaseOnlyConcurrency：speed-first 预留槽成功出站
// 后经 ReleaseConcurrency 走原 Release 恰一次，退还闭包零调用（已出站只退
// 并发）。
func TestReservedSlotDispatchedReleaseOnlyConcurrency(t *testing.T) {
	okServer := sequentialServer(t, 0, 500)
	defer okServer.Close()

	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{
		"a-1": {okServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	var reservedRelease, reservedUnused atomic.Int64
	args := dispatchArgs(t, req, testAccounts("a-1"))
	args.PreAcquiredConcurrency = &SpeedFirstCutoverReservationHandle{
		TakeForAccount: func(account AccountCandidate) (ConcurrencySlot, bool) {
			return ConcurrencySlot{
				Acquired: true,
				Current:  1,
				Limit:    account.ConcurrencyLimit,
				Release:  func() { reservedRelease.Add(1) },
				ReleaseUnused: func() {
					reservedUnused.Add(1)
					t.Error("已出站预留槽不得进入退还路径")
				},
			}, true
		},
	}
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("reserved slot dispatch: %v", err)
	}
	if result.Account.ID != "a-1" {
		t.Fatalf("account = %s", result.Account.ID)
	}
	if reservedUnused.Load() != 0 {
		t.Fatalf("预留槽未出站出口不得退还, releaseUnused = %d", reservedUnused.Load())
	}
	result.ReleaseConcurrency()
	if reservedRelease.Load() != 1 {
		t.Fatalf("预留槽释放必须走原 Release 恰一次, releases = %d", reservedRelease.Load())
	}
	if reservedUnused.Load() != 0 {
		t.Fatalf("预留槽已出站释放也不得退还, releaseUnused = %d", reservedUnused.Load())
	}
}
