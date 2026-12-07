package modelcheckowner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type schedulerSource struct{}

func (schedulerSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, _ int) ([]ScheduleTask, error) {
	return []ScheduleTask{{ID: string(kind), Kind: kind}}, nil
}

type schedulerExecutor struct {
	mu    sync.Mutex
	kinds []SchedulerKind
	done  chan struct{}
}

func (e *schedulerExecutor) Execute(_ context.Context, task ScheduleTask) error {
	e.mu.Lock()
	e.kinds = append(e.kinds, task.Kind)
	complete := len(e.kinds) == 3
	e.mu.Unlock()
	if complete {
		close(e.done)
	}
	return nil
}

func TestSchedulerRunsAllOwnerKindsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	executor := &schedulerExecutor{done: make(chan struct{})}
	scheduler := &Scheduler{Source: schedulerSource{}, Executor: executor, Interval: time.Hour, Now: func() time.Time { return time.Unix(0, 0) }}
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	select {
	case <-executor.done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not complete initial cycle")
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("err=%v", err)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	// 异步批次跨 kind 顺序不确定（2026-12-07 调度解耦）：断言从顺序语义改
	// 为集合语义——三个 owner kind 各执行一次。
	if len(executor.kinds) != 3 {
		t.Fatalf("kinds=%v", executor.kinds)
	}
	seen := map[SchedulerKind]int{}
	for _, kind := range executor.kinds {
		seen[kind]++
	}
	for _, kind := range []SchedulerKind{SchedulerScheduled, SchedulerQualityRecovery, SchedulerHealthRetry} {
		if seen[kind] != 1 {
			t.Fatalf("kinds=%v, want exactly one execution per owner kind", executor.kinds)
		}
	}
}

func TestSchedulerRejectsPartialOrUnknownKindConfiguration(t *testing.T) {
	for name, kinds := range map[string][]SchedulerKind{
		"partial":   {SchedulerScheduled},
		"duplicate": {SchedulerScheduled, SchedulerScheduled, SchedulerHealthRetry},
		"unknown":   {SchedulerScheduled, SchedulerQualityRecovery, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			scheduler := &Scheduler{Source: schedulerSource{}, Executor: &schedulerExecutor{done: make(chan struct{})}, Kinds: kinds}
			if err := scheduler.Run(context.Background()); err == nil {
				t.Fatal("partial/unknown scheduler configuration must fail closed")
			}
		})
	}
}

type concurrentBatchSource struct {
	mu sync.Mutex
}

func (s *concurrentBatchSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, _ int) ([]ScheduleTask, error) {
	// Two tasks per kind make it possible to observe concurrent execution while
	// Scheduler still visits the three owner kinds in deterministic order.
	return []ScheduleTask{{ID: string(kind) + "-1", Kind: kind}, {ID: string(kind) + "-2", Kind: kind}}, nil
}

type concurrentBatchExecutor struct {
	mu      sync.Mutex
	active  int
	maxSeen int
	done    chan struct{}
}

func (e *concurrentBatchExecutor) Execute(_ context.Context, _ ScheduleTask) error {
	e.mu.Lock()
	e.active++
	if e.active > e.maxSeen {
		e.maxSeen = e.active
	}
	e.mu.Unlock()
	// Keep each task inside Execute briefly so sibling tasks overlap.
	time.Sleep(10 * time.Millisecond)
	e.mu.Lock()
	e.active--
	if e.active == 0 && e.maxSeen >= 2 {
		select {
		case <-e.done:
		default:
			close(e.done)
		}
	}
	e.mu.Unlock()
	return nil
}

func TestSchedulerExecutesClaimedBatchConcurrently(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	executor := &concurrentBatchExecutor{done: make(chan struct{})}
	scheduler := &Scheduler{Source: &concurrentBatchSource{}, Executor: executor, Interval: time.Hour}
	completed := make(chan error, 1)
	go func() { completed <- scheduler.Run(ctx) }()
	select {
	case <-executor.done:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("scheduler batch did not execute concurrently")
	}
	if err := <-completed; err != context.Canceled {
		t.Fatalf("scheduler err=%v", err)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if executor.maxSeen < 2 {
		t.Fatalf("max concurrent executions=%d, want at least 2", executor.maxSeen)
	}
}

type isolatedFailureSource struct {
	mu sync.Mutex
}

func (s *isolatedFailureSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, _ int) ([]ScheduleTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case SchedulerScheduled:
		return nil, errors.New("scheduled claim unavailable")
	case SchedulerQualityRecovery:
		return []ScheduleTask{{ID: "execute-fails", Kind: kind}, {ID: "complete-stale", Kind: kind}}, nil
	case SchedulerHealthRetry:
		return []ScheduleTask{{ID: "healthy-task", Kind: kind}}, nil
	default:
		return nil, nil
	}
}

func (s *isolatedFailureSource) Complete(_ context.Context, task ScheduleTask) error {
	if task.ID == "complete-stale" {
		return errors.New("complete rejected by owner/fence")
	}
	return nil
}

func (s *isolatedFailureSource) Fail(_ context.Context, task ScheduleTask, _ error) error {
	if task.ID == "execute-fails" {
		return errors.New("fail rejected by owner/fence")
	}
	return nil
}

type isolatedFailureExecutor struct {
	mu       sync.Mutex
	executed map[string]struct{}
	done     chan struct{}
}

func (e *isolatedFailureExecutor) Execute(_ context.Context, task ScheduleTask) error {
	e.mu.Lock()
	e.executed[task.ID] = struct{}{}
	completed := len(e.executed) == 3
	e.mu.Unlock()
	if completed {
		close(e.done)
	}
	if task.ID == "execute-fails" {
		return errors.New("probe failed")
	}
	return nil
}

func TestSchedulerIsolatesClaimAndTaskLifecycleFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	executor := &isolatedFailureExecutor{executed: make(map[string]struct{}), done: make(chan struct{})}
	errorsSeen := make(chan SchedulerError, 4)
	scheduler := &Scheduler{
		Source:    &isolatedFailureSource{},
		Executor:  executor,
		Interval:  time.Hour,
		ErrorSink: func(event SchedulerError) { errorsSeen <- event },
	}
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	select {
	case <-executor.done:
	case <-time.After(time.Second):
		t.Fatal("scheduler stopped before unaffected tasks completed")
	}
	seen := make(map[SchedulerErrorOperation]map[string]SchedulerError)
	for want := 4; want > 0; want-- {
		select {
		case event := <-errorsSeen:
			if seen[event.Operation] == nil {
				seen[event.Operation] = make(map[string]SchedulerError)
			}
			seen[event.Operation][event.Task.ID] = event
		case <-time.After(time.Second):
			t.Fatal("scheduler did not report all isolated failures")
		}
	}
	if event, ok := seen[SchedulerErrorClaim][""]; !ok || event.Kind != SchedulerScheduled || event.Err == nil || event.Err.Error() != "scheduled claim unavailable" {
		t.Fatalf("claim error=%+v, want scheduled claim failure", event)
	}
	if event, ok := seen[SchedulerErrorExecute]["execute-fails"]; !ok || event.Kind != SchedulerQualityRecovery || event.Err == nil || event.Err.Error() != "probe failed" {
		t.Fatalf("execute error=%+v, want recovery probe failure", event)
	}
	if event, ok := seen[SchedulerErrorFail]["execute-fails"]; !ok || event.Kind != SchedulerQualityRecovery || event.Err == nil || !strings.Contains(event.Err.Error(), "fail rejected by owner/fence") {
		t.Fatalf("fail error=%+v, want recovery failure CAS error", event)
	}
	if event, ok := seen[SchedulerErrorComplete]["complete-stale"]; !ok || event.Kind != SchedulerQualityRecovery || event.Err == nil || event.Err.Error() != "complete rejected by owner/fence" {
		t.Fatalf("complete error=%+v, want recovery completion CAS error", event)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("scheduler err=%v, want context canceled", err)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	for _, id := range []string{"execute-fails", "complete-stale", "healthy-task"} {
		if _, ok := executor.executed[id]; !ok {
			t.Fatalf("unaffected task %q was not executed", id)
		}
	}
}

// ---------------------------------------------------------------------------
// 调度循环解耦（2026-12-07 第二次裁决）：异步批次 + 逐 kind 在途记账
// ---------------------------------------------------------------------------

// crossKindSource 记录每 kind 的每次 Claim（含 limit），scheduled 只在首轮
// 发放两个长任务，其余 kind 只在首轮发放一个即时任务。
type crossKindSource struct {
	mu              sync.Mutex
	scheduledClaims int
	limits          map[SchedulerKind][]int
}

func (s *crossKindSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, limit int) ([]ScheduleTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits == nil {
		s.limits = map[SchedulerKind][]int{}
	}
	s.limits[kind] = append(s.limits[kind], limit)
	if kind == SchedulerScheduled {
		s.scheduledClaims++
		if s.scheduledClaims == 1 {
			return []ScheduleTask{{ID: "ck-s1", Kind: kind}, {ID: "ck-s2", Kind: kind}}, nil
		}
		return nil, nil
	}
	if len(s.limits[kind]) == 1 {
		return []ScheduleTask{{ID: "ck-" + string(kind), Kind: kind}}, nil
	}
	return nil, nil
}

func (s *crossKindSource) scheduledClaimCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scheduledClaims
}

// crossKindExecutor：scheduled 任务阻塞在闸上（模拟长探针在途），其余 kind
// 即时完成并在两类都完成后关闭 done。
type crossKindExecutor struct {
	mu       sync.Mutex
	executed map[SchedulerKind]int
	gate     chan struct{}
	done     chan struct{}
}

func (e *crossKindExecutor) Execute(_ context.Context, task ScheduleTask) error {
	if task.Kind == SchedulerScheduled {
		<-e.gate
	}
	e.mu.Lock()
	e.executed[task.Kind]++
	nonScheduled := e.executed[SchedulerQualityRecovery] + e.executed[SchedulerHealthRetry]
	e.mu.Unlock()
	if nonScheduled >= 2 {
		select {
		case <-e.done:
		default:
			close(e.done)
		}
	}
	return nil
}

// TestSchedulerCrossKindBatchesDoNotBlock 钉死跨 kind 非阻塞（解耦核心）：
// scheduled 长任务在途时 recovery/health_retry 仍被领取并执行完；scheduled
// 在途满（=并发上限）后该 kind 不再 Claim（容量 0 跳过），直到批次收尾。
func TestSchedulerCrossKindBatchesDoNotBlock(t *testing.T) {
	source := &crossKindSource{}
	executor := &crossKindExecutor{executed: map[SchedulerKind]int{}, gate: make(chan struct{}), done: make(chan struct{})}
	scheduler := &Scheduler{Source: source, Executor: executor, Interval: 5 * time.Millisecond, MaxConcurrency: 2}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- scheduler.Run(ctx) }()
	// scheduled 两个任务阻塞在途时，recovery/health_retry 必须已完成。
	select {
	case <-executor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery/health retry tasks were not executed while scheduled tasks are in flight")
	}
	// 多等几个节拍：scheduled 在途满，必须持续跳过 Claim。
	time.Sleep(30 * time.Millisecond)
	if got := source.scheduledClaimCount(); got != 1 {
		t.Fatalf("scheduled claim cycles=%d, want 1 (in-flight full kind must not be claimed again)", got)
	}
	close(executor.gate)
	// 取消后 Run 排空在途批次（闸已开，批次立即收尾）再返回。
	cancel()
	if err := <-runDone; err != context.Canceled {
		t.Fatalf("scheduler err=%v, want context canceled", err)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if executor.executed[SchedulerScheduled] != 2 {
		t.Fatalf("scheduled executed=%d, want 2", executor.executed[SchedulerScheduled])
	}
}

// backfillSource 维护 3 个任务的 scheduled 队列，按 limit 发放并记录每次
// Claim 的 limit 序列与实际领取数序列。
type backfillSource struct {
	mu      sync.Mutex
	next    int
	total   int
	limits  []int
	claimed []int
}

func (s *backfillSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, limit int) ([]ScheduleTask, error) {
	if kind != SchedulerScheduled {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = append(s.limits, limit)
	tasks := make([]ScheduleTask, 0, limit)
	for limit > 0 && s.next < s.total {
		s.next++
		tasks = append(tasks, ScheduleTask{ID: fmt.Sprintf("bf-%d", s.next), Kind: kind})
		limit--
	}
	s.claimed = append(s.claimed, len(tasks))
	return tasks, nil
}

func (s *backfillSource) claimRecords() (limits, claimed []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.limits...), append([]int(nil), s.claimed...)
}

// backfillExecutor 阻塞在每任务各自的放行闸上，并跟踪同时在途峰值。
type backfillExecutor struct {
	mu       sync.Mutex
	inFlight int
	maxSeen  int
	gates    map[string]chan struct{}
}

func (e *backfillExecutor) Execute(_ context.Context, task ScheduleTask) error {
	e.mu.Lock()
	gate := e.gates[task.ID]
	e.inFlight++
	if e.inFlight > e.maxSeen {
		e.maxSeen = e.inFlight
	}
	e.mu.Unlock()
	<-gate
	e.mu.Lock()
	e.inFlight--
	e.mu.Unlock()
	return nil
}

func (e *backfillExecutor) release(id string) {
	e.mu.Lock()
	gate := e.gates[id]
	e.mu.Unlock()
	close(gate)
}

// TestSchedulerBackfillsReleasedCapacity 钉死补位语义（任务粒度容量归还，
// 2026-12-07 复审 B1 定案）：并发上限 2、队列 3 个任务——首批领取 2；批内
// 释放 1 个后容量立即归还 1，下一节拍以 limit=1 恰好补位领取剩余 1 个，
// 慢任务不拖住同批其余槽位；全程同时在途 ≤2。
func TestSchedulerBackfillsReleasedCapacity(t *testing.T) {
	source := &backfillSource{total: 3}
	executor := &backfillExecutor{gates: map[string]chan struct{}{"bf-1": make(chan struct{}), "bf-2": make(chan struct{}), "bf-3": make(chan struct{})}}
	scheduler := &Scheduler{Source: source, Executor: executor, Interval: 5 * time.Millisecond, MaxConcurrency: 2, Kinds: []SchedulerKind{SchedulerScheduled, SchedulerQualityRecovery, SchedulerHealthRetry}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- scheduler.Run(ctx) }()
	// 等首批两个任务都进入执行（在途=2）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		executor.mu.Lock()
		inFlight := executor.inFlight
		executor.mu.Unlock()
		if inFlight == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	executor.mu.Lock()
	if executor.inFlight != 2 {
		executor.mu.Unlock()
		t.Fatal("first batch never reached full in-flight")
	}
	executor.mu.Unlock()
	// 释放 1 个：任务收尾即归还容量 1，下一节拍以 limit=1 恰好补位领取
	// 剩余 1 个（bf-2 仍在途，不整批等待）。
	executor.release("bf-1")
	deadline = time.Now().Add(2 * time.Second)
	var limits, claimed []int
	for time.Now().Before(deadline) {
		if limits, claimed = source.claimRecords(); len(limits) >= 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if len(limits) != 2 || limits[1] != 1 || len(claimed) != 2 || claimed[1] != 1 {
		t.Fatalf("claim limits=%v claimed=%v, want backfill claim of exactly 1 (limit=1) after one task settled", limits, claimed)
	}
	// 补位任务进入执行后，同时在途不得超过并发上限 2。
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		executor.mu.Lock()
		inFlight := executor.inFlight
		executor.mu.Unlock()
		if inFlight == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	executor.mu.Lock()
	inFlight, maxSeen := executor.inFlight, executor.maxSeen
	executor.mu.Unlock()
	if inFlight != 2 {
		t.Fatalf("backfill task not in flight alongside bf-2, in-flight=%d", inFlight)
	}
	if maxSeen > 2 {
		t.Fatalf("max concurrent executions=%d, want capped at 2", maxSeen)
	}
	executor.release("bf-2")
	executor.release("bf-3")
	cancel()
	if err := <-runDone; err != context.Canceled {
		t.Fatalf("scheduler err=%v, want context canceled", err)
	}
}

// drainExecutor 记录进入 Execute 的任务数，观察到 ctx 取消后挂在测试控制
// 的闸门上（排空等待必须先于 Run 返回的鉴别点），开闸后才收尾返回。
type drainExecutor struct {
	mu       sync.Mutex
	entered  int
	allIn    chan struct{}
	observed chan struct{}
	gate     chan struct{}
}

func (e *drainExecutor) Execute(ctx context.Context, task ScheduleTask) error {
	e.mu.Lock()
	e.entered++
	done := e.entered == 3
	e.mu.Unlock()
	if done {
		close(e.allIn)
	}
	<-ctx.Done()
	e.observed <- struct{}{}
	<-e.gate
	return nil
}

// TestSchedulerCancelDrainsInFlightBatches 钉死取消排空（有鉴别力形态）：
// 在途任务观察到取消后仍挂在闸上未收尾时，Run 不得返回（证明排空等待
// 真实存在）；开闸后任务收尾，Run 才返回 context.Canceled。
func TestSchedulerCancelDrainsInFlightBatches(t *testing.T) {
	executor := &drainExecutor{allIn: make(chan struct{}), observed: make(chan struct{}, 3), gate: make(chan struct{})}
	scheduler := &Scheduler{Source: schedulerSource{}, Executor: executor, Interval: time.Hour, Now: func() time.Time { return time.Unix(0, 0) }}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- scheduler.Run(ctx) }()
	select {
	case <-executor.allIn:
	case <-time.After(2 * time.Second):
		t.Fatal("initial cycle tasks never started")
	}
	cancel()
	// 闸未开：任务已观察到取消但尚未收尾，Run 必须仍在排空等待、不得返回。
	deadline := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case err := <-runDone:
			t.Fatalf("scheduler returned before in-flight tasks settled: err=%v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case err := <-runDone:
		t.Fatalf("scheduler returned before the gate opened: err=%v", err)
	default:
	}
	// 开闸：任务收尾后 Run 排空完成并返回。
	close(executor.gate)
	select {
	case err := <-runDone:
		if err != context.Canceled {
			t.Fatalf("scheduler err=%v, want context canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not return after the gate opened")
	}
	// Run 返回即排空完成：三个在途任务必然都已观察到取消并收尾。带超时的
	// 阻塞接收保证断言确定性（信号在 Execute 返回前写入缓冲，Wait 返回后
	// 必然可读；超时兜底防止测试悬挂）。
	for i := 0; i < 3; i++ {
		select {
		case <-executor.observed:
		case <-time.After(2 * time.Second):
			t.Fatalf("task %d did not observe cancellation before Run returned", i+1)
		}
	}
}
