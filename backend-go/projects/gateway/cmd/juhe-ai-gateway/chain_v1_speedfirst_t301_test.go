package main

// T301：速度优先决策闭包（transport timer goroutine）与主循环轮次状态交接
// 的并发回归。-race 门禁下覆盖：
//  1. 上一轮迟到回调按 generation 丢弃，不写下一轮状态、不占并发槽；
//  2. 回调在慢采样 IO 中阻塞时主循环推进轮次，双方无数据竞争；
//  3. 轮次预留在轮次切换时释放（快照/预留不跨轮泄漏）。

import (
	"context"
	"sync"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// blockingFirstByteSlowDecisions 在 RecordFirstByteSlowAsync 内阻塞，供测试
// 精确制造「回调执行中主循环推进轮次」的窗口。
type blockingFirstByteSlowDecisions struct {
	*speedFirstTotalTimeFake
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *blockingFirstByteSlowDecisions) RecordFirstByteSlowAsync(_ context.Context, _ gatewaydispatch.AccountCandidate, _ *gatewaydispatch.LatencyScopeInput, _ *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig, _ string) (*gatewayproxyhealth.LatencySlowResult, error) {
	d.once.Do(func() { close(d.entered) })
	<-d.release
	return &gatewayproxyhealth.LatencySlowResult{SlowCount: 1, Degraded: true}, nil
}

func t301FirstByteDeadline() gatewayrouting.NormalRouteAttemptFirstByteDeadline {
	return gatewayrouting.NormalRouteAttemptFirstByteDeadline{
		ConfiguredDeadlineMs: 30_000,
		EffectiveDeadlineMs:  30_000,
		LimitingFactor:       gatewayrouting.FirstByteLimitingFactorConfigured,
	}
}

// TestT301StaleFirstByteCallbackDropped：闭包构造于第 N 轮，主循环已推进到
// 第 N+1 轮时回调才执行——必须直接 continue，不写慢观察、不 attach 预留。
func TestT301StaleFirstByteCallbackDropped(t *testing.T) {
	fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, fake)
	loop.c.engine.Concurrency = &w1FakeConcurrencyStore{}

	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteFirstByteDeadline(context.Background(), loop.current)
	// 模拟主循环在回调执行前推进下一轮（迟到回调窗口）。
	loop.beginSpeedFirstCycle()

	action := closure(gatewaydispatch.FirstByteDeadlineDecisionInput{}, gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}, t301FirstByteDeadline(), gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator())
	if action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("迟到回调必须 continue, got %v", action)
	}
	if loop.speedFirstFirstByteSlowObserved() != nil {
		t.Fatal("迟到回调不得写入新轮慢观察")
	}
	if len(loop.speedFirstAttachedViews) != 0 {
		t.Fatal("迟到回调不得把 attach 预留写入新轮")
	}
	if fake.firstSlowCalls != 0 {
		t.Fatalf("迟到回调不得再执行慢采样 firstSlowCalls=%d", fake.firstSlowCalls)
	}
}

// TestT301StaleTotalTimeCallbackDropped：总时间闭包同型；迟到时不得占槽、
// 不得把载荷槽/预留带入新轮。
func TestT301StaleTotalTimeCallbackDropped(t *testing.T) {
	fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, fake)
	store := &w1FakeConcurrencyStore{}
	loop.c.engine.Concurrency = store

	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteTotalTimeDeadline(context.Background(), loop.current)
	loop.beginSpeedFirstCycle()

	action := closure(gatewaydispatch.TotalTimeDeadlineDecisionInput{ElapsedMs: 120_500, TimeoutMs: 120_000},
		gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}, 120_000)
	if action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("迟到回调必须 continue, got %v", action)
	}
	if loop.speedFirstTotalTimeReservation != nil || loop.speedFirstTotalTimeCutoverSignal != nil {
		t.Fatal("迟到回调不得把总时间预留/载荷槽带入新轮")
	}
	if len(store.acquired) != 0 {
		t.Fatalf("迟到回调不得占目标并发槽: %v", store.acquired)
	}
}

// TestT301FirstByteCallbackConcurrentWithCycleAdvance：回调卡在慢采样 IO 时
// 主循环推进轮次；释放后回调按 generation 丢弃，-race 下无竞争报告。
func TestT301FirstByteCallbackConcurrentWithCycleAdvance(t *testing.T) {
	base := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	blocking := &blockingFirstByteSlowDecisions{
		speedFirstTotalTimeFake: base,
		entered:                 make(chan struct{}),
		release:                 make(chan struct{}),
	}
	loop := totalDeadlineLoop(t, base)
	loop.c.engine.Latency = blocking
	loop.c.engine.Concurrency = &w1FakeConcurrencyStore{}

	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteFirstByteDeadline(context.Background(), loop.current)

	done := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
	go func() {
		done <- closure(gatewaydispatch.FirstByteDeadlineDecisionInput{}, gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}, t301FirstByteDeadline(), gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator())
	}()
	<-blocking.entered
	// 回调在慢采样 IO 中；主循环推进轮次（与回调写状态并发）。
	loop.speedFirstResponseEndedAtMs = 123
	next := loop.beginSpeedFirstCycle()
	sample, err := loop.recordFirstByteSlowSample(context.Background(), base, loop.speedFirstLatencyScopeOf(loop.current),
		loop.current.NormalRouteSpeedFirstConfig, loop.current.Accounts[1], next, "新轮慢样本")
	close(blocking.release)
	if action := <-done; action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("迟到回调必须 continue, got %v", action)
	}
	if err != nil || sample == nil || loop.speedFirstResponseEndedAtMs != 0 {
		t.Fatalf("新轮必须独立采样并重置结束时间，样本 %v，错误 %v，结束时间 %d", sample, err, loop.speedFirstResponseEndedAtMs)
	}
	if loop.speedFirstFirstByteSlowObserved() != sample || len(loop.speedFirstAttachedViews) != 0 {
		t.Fatal("迟到回调不得写入新轮状态")
	}
}

// t301BlockingConcurrencyStore 在 TryAcquireAsync 内阻塞，精确制造「回调已
// 通过 generation 入口门、正在预占目标并发槽」的收尾窗口；计数受互斥锁保护
// 以便 -race 下断言。
type t301BlockingConcurrencyStore struct {
	mu       sync.Mutex
	acquired int
	released int
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
}

func newT301BlockingConcurrencyStore() *t301BlockingConcurrencyStore {
	return &t301BlockingConcurrencyStore{entered: make(chan struct{}), release: make(chan struct{})}
}

func (f *t301BlockingConcurrencyStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (f *t301BlockingConcurrencyStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (f *t301BlockingConcurrencyStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]gatewaydispatch.AccountRPMState, error) {
	return map[string]gatewaydispatch.AccountRPMState{}, nil
}

func (f *t301BlockingConcurrencyStore) TryAcquireAsync(context.Context, string, int, gatewaydispatch.AccountConcurrencyAcquireOptions) (gatewaydispatch.ConcurrencySlot, error) {
	f.once.Do(func() { close(f.entered) })
	<-f.release
	f.mu.Lock()
	f.acquired++
	f.mu.Unlock()
	return gatewaydispatch.ConcurrencySlot{Acquired: true, Release: func() {
		f.mu.Lock()
		f.released++
		f.mu.Unlock()
	}}, nil
}

func (f *t301BlockingConcurrencyStore) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.acquired, f.released
}

// TestT301ReleasePendingInvalidatesInflightFirstByteReservation：回调已通过
// generation 入口门并停在预占目标槽的 IO 中，主循环执行请求收尾
// releasePendingSpeedFirstReservation；放行后回调必须因 generation 失效释放
// 预留，不把槽泄漏到收尾之后（T301 复审 P1-1）。
func TestT301ReleasePendingInvalidatesInflightFirstByteReservation(t *testing.T) {
	fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, fake)
	store := newT301BlockingConcurrencyStore()
	loop.c.engine.Concurrency = store

	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteFirstByteDeadline(context.Background(), loop.current)
	done := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
	go func() {
		done <- closure(gatewaydispatch.FirstByteDeadlineDecisionInput{}, gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}, t301FirstByteDeadline(), gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator())
	}()
	<-store.entered
	loop.releasePendingSpeedFirstReservation()
	close(store.release)
	if action := <-done; action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("收尾后的回调必须 continue, got %v", action)
	}
	acquired, released := store.counts()
	if acquired != 1 || released != acquired {
		t.Fatalf("预占/释放 = %d/%d，收尾后不得残留并发槽", acquired, released)
	}
	if loop.speedFirstAttachedViews != nil || loop.speedFirstCutoverReservation != nil {
		t.Fatal("收尾后不得残留 attached/携带预留")
	}
}

// TestT301ReleasePendingInvalidatesInflightTotalTimeReservation：总时间回调
// 同型；收尾后载荷槽与预留都必须为空，并发槽全部释放。
func TestT301ReleasePendingInvalidatesInflightTotalTimeReservation(t *testing.T) {
	fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, fake)
	store := newT301BlockingConcurrencyStore()
	loop.c.engine.Concurrency = store

	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteTotalTimeDeadline(context.Background(), loop.current)
	done := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
	go func() {
		done <- closure(gatewaydispatch.TotalTimeDeadlineDecisionInput{ElapsedMs: 120_500, TimeoutMs: 120_000},
			gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}, 120_000)
	}()
	<-store.entered
	loop.releasePendingSpeedFirstReservation()
	close(store.release)
	if action := <-done; action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("收尾后的回调必须 continue, got %v", action)
	}
	acquired, released := store.counts()
	if acquired != 1 || released != acquired {
		t.Fatalf("预占/释放 = %d/%d，收尾后不得残留并发槽", acquired, released)
	}
	if loop.speedFirstTotalTimeReservation != nil || loop.speedFirstTotalTimeCutoverSignal != nil {
		t.Fatal("收尾后不得残留总时间载荷槽/预留")
	}
}

// TestT301TotalTimeInRoundKeepaliveDoesNotBlockCutover：总时间写出条件取轮次
// 开始快照；轮内保活/心跳写出不携带上游内容，不阻断本次切号（设计 §6.6）。
func TestT301TotalTimeInRoundKeepaliveDoesNotBlockCutover(t *testing.T) {
	fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, fake)
	store := &w1FakeConcurrencyStore{}
	loop.c.engine.Concurrency = store
	loop.waitCommitState = &gatewayresponse.DownstreamCommitState{}

	generation := loop.beginSpeedFirstCycle()
	// 轮次开始后才写出的保活字节。
	loop.waitCommitState.MarkTransportCommitted(5)
	action, err := loop.speedFirstTotalTimeDeadlineDecision(context.Background(), loop.current,
		gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"},
		120_000, gatewaydispatch.TotalTimeDeadlineDecisionInput{ElapsedMs: 120_500}, loop.speedFirstDecisionsOf(),
		loop.speedFirstLatencyScopeOf(loop.current), loop.current.NormalRouteSpeedFirstConfig, generation)
	if err != nil {
		t.Fatalf("决策错误 = %v", err)
	}
	if action != gatewaydispatch.FirstByteDeadlineActionAbort {
		t.Fatalf("轮内保活不得阻断切号, action=%v", action)
	}
	if loop.speedFirstTotalTimeReservation == nil {
		t.Fatal("切号确认后必须写入总时间预留")
	}
}

// t301ReserveCutover 构造带释放计数的切号预留，用于断言轮次切换/覆盖时的
// 确定性释放（T301 复审 R-4）。
func t301ReserveCutover(t *testing.T, targetID string, onRelease func()) *gatewayhotquality.SpeedFirstCutoverReservation {
	t.Helper()
	reservation, err := gatewayhotquality.ReserveSpeedFirstCutoverTarget(context.Background(),
		gatewayhotquality.SpeedFirstCutoverReservationInput{
			SystemAccountID: "sys_t301",
			RouteStrategyID: "rs_t301",
			GroupID:         "group_t301",
			SlowAccountID:   "acc_slow",
			Targets: []gatewayhotquality.GatewayAccountConcurrencyLimitIdentity{
				{ID: targetID, ConcurrencyLimit: 4},
			},
			Lane: gatewayhotquality.AccountConcurrencyLaneText,
			SlotAcquirer: func(context.Context, string, int, gatewayhotquality.AccountConcurrencyAcquireRequest) (gatewayhotquality.AccountConcurrencySlot, bool, error) {
				return gatewayhotquality.AccountConcurrencySlot{Key: targetID, Release: onRelease}, true, nil
			},
		})
	if err != nil {
		t.Fatalf("预留切号目标: %v", err)
	}
	if reservation == nil {
		t.Fatal("切号预留不能为空")
	}
	return reservation
}

// TestT301BeginCycleReleasesPreviousUnconsumedReservations：新轮开始必须释放
// 上一轮未消费的 attach 预留与总时间预留（R-4：begin 释放路径直接断言）。
func TestT301BeginCycleReleasesPreviousUnconsumedReservations(t *testing.T) {
	loop := totalDeadlineLoop(t, &speedFirstTotalTimeFake{})
	released := 0
	attachedReservation := t301ReserveCutover(t, "acc_attach", func() { released++ })
	totalTimeReservation := t301ReserveCutover(t, "acc_total", func() { released++ })
	view := &gatewaydispatch.SpeedFirstCutoverReservationView{}
	loop.speedFirstAttachedViews = map[*gatewaydispatch.SpeedFirstCutoverReservationView]*gatewayhotquality.SpeedFirstCutoverReservation{
		view: attachedReservation,
	}
	loop.speedFirstTotalTimeReservation = totalTimeReservation

	loop.beginSpeedFirstCycle()

	if released != 2 {
		t.Fatalf("轮次切换应释放两个未消费预留，released=%d", released)
	}
	if loop.speedFirstAttachedViews != nil || loop.speedFirstTotalTimeReservation != nil {
		t.Fatalf("attach=%v totalTime=%v，轮次切换后必须清空",
			loop.speedFirstAttachedViews, loop.speedFirstTotalTimeReservation)
	}
}

// TestT301TotalTimeOverwriteReleasesPreviousReservation：同一轮内覆盖总时间
// 载荷槽时必须释放旧预留（R-4：P2-3 覆盖释放路径）。
func TestT301TotalTimeOverwriteReleasesPreviousReservation(t *testing.T) {
	loop := totalDeadlineLoop(t, &speedFirstTotalTimeFake{})
	loop.beginSpeedFirstCycle()
	generation := loop.currentSpeedFirstGeneration()
	releasedPrevious := 0
	previous := t301ReserveCutover(t, "acc_prev", func() { releasedPrevious++ })
	current := t301ReserveCutover(t, "acc_cur", func() {})

	if !loop.recordSpeedFirstTotalTimeCutover(generation, &speedFirstTotalTimeCutoverSignal{}, previous) {
		t.Fatal("首次记录必须成功")
	}
	if !loop.recordSpeedFirstTotalTimeCutover(generation, &speedFirstTotalTimeCutoverSignal{}, current) {
		t.Fatal("覆盖记录必须成功")
	}
	if releasedPrevious != 1 {
		t.Fatalf("覆盖后旧预留必须释放一次，released=%d", releasedPrevious)
	}
	if loop.speedFirstTotalTimeReservation != current {
		t.Fatal("覆盖后应保留新预留")
	}
}

// blockingTotalTimeSlowDecisions 在 RecordTotalTimeSlowAsync 内阻塞，用于验证
// 异步采样不持锁、同轮去重与跨轮写回丢弃（R-4：P2-5）。
type blockingTotalTimeSlowDecisions struct {
	*speedFirstTotalTimeFake
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *blockingTotalTimeSlowDecisions) RecordTotalTimeSlowAsync(_ context.Context, _ gatewaydispatch.AccountCandidate, _ *gatewaydispatch.LatencyScopeInput, _ *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig, _ string) (*gatewayproxyhealth.LatencySlowResult, error) {
	d.once.Do(func() { close(d.entered) })
	<-d.release
	return &gatewayproxyhealth.LatencySlowResult{SlowCount: 1}, nil
}

func TestT301TotalTimeSlowSampleInFlightDedupeAndGenerationGate(t *testing.T) {
	base := &speedFirstTotalTimeFake{}
	loop := totalDeadlineLoop(t, base)
	blocking := &blockingTotalTimeSlowDecisions{
		speedFirstTotalTimeFake: base,
		entered:                 make(chan struct{}),
		release:                 make(chan struct{}),
	}
	loop.beginSpeedFirstCycle()
	generation := loop.currentSpeedFirstGeneration()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = loop.recordTotalTimeSlowSample(context.Background(), blocking, nil, nil,
			gatewaydispatch.AccountCandidate{ID: "acc_1"}, generation, "total_time_deadline")
	}()
	<-blocking.entered

	// 同轮同 attempt 的并发采样必须立即返回 nil，不重复进入决策端口 IO。
	result, err := loop.recordTotalTimeSlowSample(context.Background(), blocking, nil, nil,
		gatewaydispatch.AccountCandidate{ID: "acc_1"}, generation, "response_observe")
	if err != nil || result != nil {
		t.Fatalf("in-flight 去重 result=%v err=%v, want nil/nil", result, err)
	}

	// 轮次推进后再释放 IO：迟到写回必须被 generation 丢弃。
	loop.beginSpeedFirstCycle()
	close(blocking.release)
	<-done
	if loop.speedFirstTotalTimeSlowObservedForAttempt != nil {
		t.Fatal("跨轮迟到的总时间慢样本不得写入新轮")
	}
	if loop.speedFirstTotalTimeSlowInFlight {
		t.Fatal("轮次切换后 in-flight 标记必须清零")
	}
}

// blockingDegradedDecisions 在候选降级查询内阻塞，用于制造「候选评估中主
// 循环推进轮次」的窗口（R-4：P2-2 预占前 generation 复检）。
type blockingDegradedDecisions struct {
	*speedFirstTotalTimeFake
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *blockingDegradedDecisions) IsAccountLatencyDegradedAsync(context.Context, gatewaydispatch.AccountCandidate, *gatewaydispatch.LatencyScopeInput, *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig) (bool, error) {
	d.once.Do(func() { close(d.entered) })
	<-d.release
	return false, nil
}

func TestT301PreReserveGenerationRecheckAfterCandidateEvaluation(t *testing.T) {
	base := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}}
	loop := totalDeadlineLoop(t, base)
	store := &w1FakeConcurrencyStore{}
	loop.c.engine.Concurrency = store
	blocking := &blockingDegradedDecisions{
		speedFirstTotalTimeFake: base,
		entered:                 make(chan struct{}),
		release:                 make(chan struct{}),
	}
	// 决策闭包从 engine.Latency 取链面决策端口；必须换成阻塞包装才会命中
	// 候选评估窗口。
	loop.c.engine.Latency = blocking
	loop.beginSpeedFirstCycle()
	closure := loop.onNormalRouteFirstByteDeadline(context.Background(), loop.current)
	done := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
	go func() {
		done <- closure(gatewaydispatch.FirstByteDeadlineDecisionInput{},
			gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"},
			t301FirstByteDeadline(), gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator())
	}()
	<-blocking.entered

	// 候选评估期间主循环推进轮次；预占前复检必须拒绝本轮继续。
	loop.beginSpeedFirstCycle()
	close(blocking.release)
	if action := <-done; action != gatewaydispatch.FirstByteDeadlineActionContinue {
		t.Fatalf("候选评估期间换代后必须 continue, got %v", action)
	}
	if len(store.acquired) != 0 {
		t.Fatalf("换代后不得占用目标并发槽: %v", store.acquired)
	}
	if loop.speedFirstTotalTimeReservation != nil || len(loop.speedFirstAttachedViews) != 0 {
		t.Fatal("换代后不得写入预留")
	}
}
