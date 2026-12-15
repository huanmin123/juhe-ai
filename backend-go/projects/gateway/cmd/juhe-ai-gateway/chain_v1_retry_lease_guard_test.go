package main

// BUG-0247 项 1 回归：v1DispatchLoop 在响应终态消费引擎随结果带出的重试租约
// 释放回调（chain_v1_loop.go run() 响应闭包的 defer，Node routes.ts:2498-2501
// finally 的 releaseAccountLockRetryLease(accountLockLeaseScheduleNextRetry)）。
// 修复前 chain 面零消费——同账户重试链路里引擎摘走的派发租约（5 分钟
// lease_until）悬挂至过期，同账户后续请求 AcquireRetryLease 返回 WaitMs 空耗
// 墙钟预算。
//
// 构造路径：真实链 + 瞬态上游（首请求 500、次请求 200）触发引擎内同账户重试；
// recordingLocks 顶替 engine.Locks 让 reserveSameAccountRetry 获取并消费一个
// 重试租约，重试成功的结果携带 ReleaseAccountLockRetryLease 回调。w1vServeV1
// 返回 200 即 run() 已退出：此刻 releases 恰好一条且 ScheduleNextRetry=false，
// 即「响应处理返回后租约被链面释放、不排下次重试」；同时协议验证成功的
// CompleteSuccessAsync 亦经 ConfirmAccountLockSuccess 结算一次。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

// recordingLocks 记录账户锁端口操作（同账户重试链路：Acquire/Consume 走
// 引擎内路径，Release 由 chain 响应终态触发，CompleteSuccess 由协议成功
// 结算触发）。events 记录 Release/CompleteSuccess 的先后（T300/BUG-0377：
// 成功路径必须 Confirm 先于 Release——Release 先清 lease_id 会使带租约
// observation 的 CompleteSuccessAsync 围栏恒不匹配，锁复位静默 no-op）。
type recordingLocks struct {
	mu           sync.Mutex
	acquires     int
	consumes     int
	releases     []gatewaydispatch.ReleaseRetryLeaseInput
	completeOK   int
	events       []string
	acquireCalls atomic.Int64
}

func (l *recordingLocks) FindStateAsync(context.Context, string) (*gatewaydispatch.AccountLockStateView, error) {
	return nil, nil // 无锁态观测：不阻断跨账户派发
}

func (l *recordingLocks) ListStatesAsync(context.Context, []string) (map[string]gatewaydispatch.AccountLockStateView, error) {
	return nil, nil
}

func (l *recordingLocks) AcquireRetryLeaseAsync(context.Context, string, int64) (gatewaydispatch.LockLeaseAcquire, error) {
	l.acquireCalls.Add(1)
	l.mu.Lock()
	l.acquires++
	l.mu.Unlock()
	return gatewaydispatch.LockLeaseAcquire{Allowed: true, LeaseID: "lease-v1-guard", WaitMs: 0}, nil
}

func (l *recordingLocks) ConsumeRetryLeaseAsync(context.Context, string, string) (bool, error) {
	l.mu.Lock()
	l.consumes++
	l.mu.Unlock()
	return true, nil
}

func (l *recordingLocks) ReleaseRetryLeaseAsync(_ context.Context, input gatewaydispatch.ReleaseRetryLeaseInput) (bool, error) {
	l.mu.Lock()
	l.releases = append(l.releases, input)
	l.events = append(l.events, "release")
	l.mu.Unlock()
	return true, nil
}

func (l *recordingLocks) AbandonRetryReservationAsync(context.Context, gatewaydispatch.AccountLockRetryLease) error {
	return nil
}

func (l *recordingLocks) RecordFailureAsync(context.Context, string, string, *gatewaydispatch.AccountLockObservation) error {
	return nil
}

func (l *recordingLocks) SettleDeadlineAsync(context.Context, string, int64, *gatewaydispatch.AccountLockObservation) error {
	return nil
}

func (l *recordingLocks) CompleteSuccessAsync(context.Context, string, string, *gatewaydispatch.AccountLockObservation) error {
	l.mu.Lock()
	l.completeOK++
	l.events = append(l.events, "confirm")
	l.mu.Unlock()
	return nil
}

// TestV1DispatchLoopConsumesAccountLockRetryLeaseAfterResponseHandling：
// 同账户重试成功后，重试租约在响应终态被 chain 释放（scheduleNextRetry=false，
// 不排下次重试），协议成功结算走 CompleteSuccessAsync。
func TestV1DispatchLoopConsumesAccountLockRetryLeaseAfterResponseHandling(t *testing.T) {
	var upstreamCalls atomic.Int64
	transientUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upstreamCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"transient boom","type":"server_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-lease-guard","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"租约守护"},"finish_reason":"stop"}]}`))
	}))
	defer transientUpstream.Close()

	fixture := newChainFixture(t)
	// 同账户重试的 configuredDelayMs = temporaryUnschedulableRetryIntervalSeconds
	// （引擎内真实 sleep），归零避免测试空等；重试次数默认 ≥1 即可。
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE system_settings SET value_json = '0' WHERE key = ?`), "temporaryUnschedulableRetryIntervalSeconds"); err != nil {
		t.Fatalf("shorten retry interval: %v", err)
	}
	secret := w1vSeedMultiGroupKey(t, fixture, []string{"w1v_group_retry_lease_guard"},
		map[int]bool{0: true}, map[int]string{0: transientUpstream.URL})
	chain, shutdown := w1vComposeChain(t, fixture)
	defer shutdown()

	locks := &recordingLocks{}
	chain.engine.Locks = locks

	status, body := w1vServeV1(t, chain, secret, `{"model":"gpt-test","messages":[]}`, nil)
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s（同账户重试后成功派发是本守护的前提）", status, body)
	}
	if !strings.Contains(body, "租约守护") {
		t.Fatalf("下游必须收到重试成功的完整响应: %s", body)
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("上游调用次数=%d，期望 2（首次瞬态失败 + 同账户重试成功）", upstreamCalls.Load())
	}

	// 同账户重试链路确实发生：引擎内获取并消费了一个租约。
	if locks.consumes == 0 {
		t.Fatal("前置失败：同账户重试未消费租约（测试构造失效，检查重试触发条件）")
	}

	// 核心断言：响应终态恰好一次释放，scheduleNextRetry=false（修复前 0 次，
	// 租约悬挂至 5 分钟 lease_until 过期）。
	locks.mu.Lock()
	releases := append([]gatewaydispatch.ReleaseRetryLeaseInput(nil), locks.releases...)
	completeOK := locks.completeOK
	events := append([]string(nil), locks.events...)
	locks.mu.Unlock()
	if len(releases) != 1 {
		t.Fatalf("重试租约释放次数=%d，要求恰好 1（响应终态消费 ReleaseAccountLockRetryLease(false)；修复前为 0）", len(releases))
	}
	if releases[0].LeaseID != "lease-v1-guard" {
		t.Fatalf("释放的租约 = %+v（应为同账户重试获取的 lease-v1-guard）", releases[0])
	}
	if releases[0].ScheduleNextRetry {
		t.Fatalf("释放不得排下次重试（Go 链面无 Node 的 same-account 携带路径，Node 对应分支同样以 false 释放）: %+v", releases[0])
	}
	if completeOK != 1 {
		t.Fatalf("协议成功结算 CompleteSuccessAsync 次数=%d，要求恰好 1", completeOK)
	}
	// T300/BUG-0377 顺序断言：成功路径 Confirm（锁复位）必须先于 Release（清
	// lease_id）——Release 先行会清掉行上租约，带租约 observation 的
	// CompleteSuccessAsync 围栏（lease_id = ? AND lease_until_ms > ?）恒不
	// 匹配，锁复位静默 no-op（Node 同构顺序：锁复位 confirm routes.ts:2482
	// 在重试租约 finally release :2501 前）。本用例证明链面调用先后；围栏
	// 失配的 no-op 语义由 port 级 TestChainAccountLocksCompleteSuccessLeaseFenceOrdering
	// 固定（recordingLocks 不实现围栏）。
	if len(events) != 2 || events[0] != "confirm" || events[1] != "release" {
		t.Fatalf("结算顺序 = %v，要求 [confirm release]（Confirm 先行；Release 先行时锁复位被围栏静默跳过）", events)
	}
}

// TestResponseRoundTerminalLockLeaseWiring 锁定 BUG-0377 的链面接线：两个
// 租约释放只在响应轮出口闭包内消费（各恰一次），成功路径经 settleSuccessSideEffects
// 最先执行租约相关确认（锁复位 + 半开确认）并立即释放——热质量、速度优先、
// 来源避让、Key 确认与亲和写回全部排在释放之后，租约在持窗口只剩协议判定
// 到锁复位 UPDATE 本身。半开租约释放没有行为级断言覆盖（其 store 状态机
// 幂等由 gatewaycircuit suppression 测试守护），本用例防止误删或误挪释放点；
// 结算先后另有 TestV1SuccessSettlementOrderKeepsLeaseWindowMinimal 行为级锁定。
func TestResponseRoundTerminalLockLeaseWiring(t *testing.T) {
	source, err := os.ReadFile("chain_v1_loop.go")
	if err != nil {
		t.Fatalf("读取 chain_v1_loop.go: %v", err)
	}
	text := string(source)
	for pattern, want := range map[string]int{
		"releaseTerminalLockLeases := func()": 1,
		"defer releaseTerminalLockLeases()":   1,
		"ReleaseAccountLockRetryLease(false)": 1,
		"ReleaseHalfOpenLease()":              1,
		"l.settleSuccessSideEffects(ctx, current, dispatched, handling, releaseTerminalLockLeases)": 1,
	} {
		if got := strings.Count(text, pattern); got != want {
			t.Fatalf("%q 出现 %d 次，要求恰 %d 次（BUG-0377 响应轮出口接线）", pattern, got, want)
		}
	}
	// 成功路径的显式释放收敛到唯一入口：defer 兜底 1 次 + 成功分支经
	// settleSuccessSideEffects 传入的 release 回调 1 次。
	if got := strings.Count(text, "releaseTerminalLockLeases()"); got != 1 {
		t.Fatalf("releaseTerminalLockLeases() 调用 %d 次，要求恰 1（出口 defer；成功路径以回调传入）", got)
	}
	if got := strings.Count(text, "releaseLeases()"); got != 1 {
		t.Fatalf("releaseLeases() 调用 %d 次，要求恰 1（settleSuccessSideEffects 内释放回调）", got)
	}
	// 在 settleSuccessSideEffects 函数体内按出现顺序锁定顶层命中调用：
	// 租约确认 → 释放 → 热质量 → 速度优先 → 完整交付清理（内部再分来源避让 →
	// 上游桶）→ Key/亲和。按函数体切片定位，避免全局 Index/LastIndex 被
	// RetryUpstream 分支的同名调用干扰（P3-6 复审：释放之后不允许再有任何
	// 后置结算）。
	helperStart := strings.Index(text, "func (l *v1DispatchLoop) settleSuccessSideEffects(")
	if helperStart < 0 {
		t.Fatal("未找到 settleSuccessSideEffects 定义")
	}
	helperRest := text[helperStart:]
	helperEnd := strings.Index(helperRest, "func (l *v1DispatchLoop) settleSuccessDeliverySideEffects(")
	if helperEnd < 0 {
		t.Fatal("未找到 settleSuccessDeliverySideEffects 定义（函数体边界）")
	}
	body := helperRest[:helperEnd]
	orderedCalls := []string{
		"l.confirmLeaseBoundSuccessSideEffects(dispatched, handling)",
		"releaseLeases()",
		"l.settleHotQualityTerminal(ctx, dispatched, handling)",
		"l.observeSpeedFirstResponseOutcome(ctx, current, dispatched, handling)",
		"l.settleSuccessDeliverySideEffects(ctx, current, dispatched, handling)",
		"l.confirmProtocolSuccessSideEffects(ctx, dispatched, handling)",
	}
	prev := -1
	for _, call := range orderedCalls {
		idx := strings.Index(body, call)
		if idx < 0 || idx < prev {
			t.Fatalf("settleSuccessSideEffects 顺序必须是 %v（%q 位置=%d prev=%d）", orderedCalls, call, idx, prev)
		}
		prev = idx
	}
	// 完整交付清理内部：先来源避让确认，再上游桶恢复。
	deliveryStart := strings.Index(text, "func (l *v1DispatchLoop) settleSuccessDeliverySideEffects(")
	if deliveryStart < 0 {
		t.Fatal("未找到 settleSuccessDeliverySideEffects 定义")
	}
	deliveryRest := text[deliveryStart:]
	deliveryEnd := strings.Index(deliveryRest, "func responseHandlingDeliveredComplete(")
	if deliveryEnd < 0 {
		t.Fatal("未找到 responseHandlingDeliveredComplete 定义（函数体边界）")
	}
	deliveryBody := deliveryRest[:deliveryEnd]
	avoidanceIdx := strings.Index(deliveryBody, "l.confirmClientIPAccountAvoidanceAfterSuccess(successCtx")
	healthIdx := strings.Index(deliveryBody, "l.recordProxyHealthUpstreamSuccess(successCtx")
	if avoidanceIdx < 0 || healthIdx < 0 || healthIdx < avoidanceIdx {
		t.Fatalf("完整交付清理顺序必须是来源避让 → 上游桶（avoidance=%d health=%d）", avoidanceIdx, healthIdx)
	}
}
