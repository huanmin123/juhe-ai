package modelcheckowner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

type SchedulerKind string

const (
	SchedulerScheduled       SchedulerKind = "scheduled"
	SchedulerQualityRecovery SchedulerKind = "quality_recovery"
	SchedulerHealthRetry     SchedulerKind = "health_sync_retry"
)

type ScheduleTask struct {
	ID         string
	Kind       SchedulerKind
	OwnerID    string
	FenceToken int64
	Payload    []byte
}

type SchedulerSource interface {
	Claim(context.Context, SchedulerKind, time.Time, int) ([]ScheduleTask, error)
}

type SchedulerExecutor interface {
	Execute(context.Context, ScheduleTask) error
}

// SchedulerLifecycle makes execution durable. Implementations must fence the
// task by owner and fence token; stale workers therefore cannot acknowledge a
// task after lease takeover.
type SchedulerLifecycle interface {
	Complete(context.Context, ScheduleTask) error
	Fail(context.Context, ScheduleTask, error) error
}

// SchedulerLeaseReleaser 是属主围栏的租约释放端口（可选能力，未实现保持
// 旧行为）：仅在本任务结算未落库（完成回写返回错误或任务 panic）时调用，
// 尽力清掉本任务的租约，避免崩溃场景之外的锁窗拖到自然到期（2026-12-07
// 第二次裁决）。实现必须以 claim 级属主 token + 预期到期上界围栏：
// expectedLeaseUntil=执行开始时刻+payload 冻结租约
// （ScheduledPayload.LeaseSeconds），即 claim 时刻的预期到期时刻；同属主
// 后续重新领取的新任务持有不同 claim token，旧任务释放不会误清，异属主
// 租约也不会被误清；上界是防御性附加约束。
type SchedulerLeaseReleaser interface {
	ReleaseLease(ctx context.Context, task ScheduleTask, expectedLeaseUntil time.Time) error
}

// ErrLeaseLost marks a renewal whose row is no longer owned by this worker
// (taken over, expired, or otherwise fenced out). Database failures wrap their
// original error instead of this sentinel.
var ErrLeaseLost = errors.New("J3b scheduler lease lost")

// LeaseRenewalError keeps the original database error while marking the run's
// failure as a renewal-system failure (status failed, not canceled).
type LeaseRenewalError struct{ Err error }

func (e *LeaseRenewalError) Error() string {
	if e == nil || e.Err == nil {
		return "J3b model check lease renewal failed"
	}
	return "J3b model check lease renewal failed: " + e.Err.Error()
}

func (e *LeaseRenewalError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// SchedulerLeaseRenewer is the optional execution-time renewal port. The
// executor starts the renewal loop before Build and stops+waits before any
// terminal write; RenewLease must bound itself so stop cannot hang.
type SchedulerLeaseRenewer interface {
	RenewLease(ctx context.Context, task ScheduleTask, lease time.Duration, now time.Time) (time.Time, error)
	ForgetLease(task ScheduleTask)
}

// schedulerLeaseReleaseTimeout 是结算未落库后尽力释放租约的独立后台超时
// 窗口：不随任务 ctx 取消（任务 ctx 恰是常见的失败原因），失败只记日志。
const schedulerLeaseReleaseTimeout = 15 * time.Second

// releaseLeaseBestEffort 用独立后台超时上下文尽力释放本次领取的租约（按
// payload 中的 claim 级属主 token 围栏）。到期上界优先取 payload 冻结租约
// （执行开始+LeaseSeconds）；旧 payload 未冻结租约时传零值，由 source 的
// 内存 lease token（claim/renew 最新到期值）提供上界。
// 健康重试任务不持有 Business 租约，直接跳过。失败只记日志不上抛——释放是
// 缓解措施，失败路径的语义仍是租约到期后自然重试。
func releaseLeaseBestEffort(releaser SchedulerLeaseReleaser, task ScheduleTask, executionStartedAt time.Time) {
	if releaser == nil || task.Kind == SchedulerHealthRetry {
		return
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), schedulerLeaseReleaseTimeout)
	defer cancel()
	expectedLeaseUntil := time.Time{}
	if payload.LeaseSeconds > 0 {
		expectedLeaseUntil = executionStartedAt.Add(time.Duration(payload.LeaseSeconds) * time.Second)
	}
	if err := releaser.ReleaseLease(ctx, task, expectedLeaseUntil); err != nil {
		slog.Error("J3b 属主围栏租约释放失败（等待租约自然到期）", "kind", task.Kind, "task_id", task.ID, "err", err.Error())
	}
}

// SchedulerErrorOperation identifies the durable scheduler step that failed.
// It is intentionally stable so a Gateway host can turn the events into
// structured logs and alerts without parsing error strings.
type SchedulerErrorOperation string

const (
	SchedulerErrorClaim    SchedulerErrorOperation = "claim"
	SchedulerErrorExecute  SchedulerErrorOperation = "execute"
	SchedulerErrorComplete SchedulerErrorOperation = "complete"
	SchedulerErrorFail     SchedulerErrorOperation = "fail"
)

// SchedulerError preserves the scheduler kind and, when one has been leased,
// the exact task whose durable lifecycle operation failed. A claim failure has
// no task because no lease was acquired.
type SchedulerError struct {
	Operation SchedulerErrorOperation
	Kind      SchedulerKind
	Task      ScheduleTask
	Err       error
}

type Scheduler struct {
	Source   SchedulerSource
	Executor SchedulerExecutor
	Interval time.Duration
	Batch    int
	// MaxConcurrency bounds how many tasks one owner cycle claims (and
	// therefore executes) per kind (default 4). The claim limit is the
	// execution capacity: a claimed task receives its slot immediately, so a
	// task never sits queued past its lease while siblings hold the slots.
	// Since the 2026-12-07 second ruling the per-kind cap also excludes that
	// kind's in-flight tasks (per-kind in-flight accounting), and kinds
	// execute concurrently in asynchronous batches: the global in-flight
	// bound is 3 kinds × MaxConcurrency (default 12 tasks, of which at most
	// the two probe kinds contribute 8 concurrent probe runs; health retries
	// are pure durable projections). The claim/settlement CAS (owner + lease
	// + fence) remains the zombie write barrier; Batch only lowers the
	// per-kind claim limit below the concurrency cap when explicitly
	// configured.
	MaxConcurrency int
	Kinds          []SchedulerKind
	Now            func() time.Time
	ErrorSink      func(SchedulerError)
	// StaleRuns 是运行期僵尸 run 的周期收尾端口（SweepStaleRuns，见
	// stale_runs.go）。Host 装配传入共享 Store；nil 时跳过收尾（纯内存
	// 调度测试桩没有可收尾的持久 run）。
	StaleRuns StaleRunSweeper
	// StaleSweepInterval 控制运行期收尾频率，<=0 取默认 10 分钟。收尾阈值
	// 与启动期一致（staleRunSweepThreshold=30 分钟），sweep 幂等可重复执行。
	StaleSweepInterval time.Duration
}

// StaleRunSweeper 是运行期周期收尾的存储端口；*Store 天然满足。
type StaleRunSweeper interface {
	SweepStaleRuns(ctx context.Context, now time.Time) (int64, error)
}

// schedulerMaxConcurrencyDefault is the process-wide default bound for one
// owner's concurrent probe executions per kind. Four concurrent full-profile
// probes stay well inside a personal deployment's upstream and connection
// budget while still letting unrelated accounts progress in parallel. After
// the 2026-12-07 decoupling the bound applies per kind with asynchronous
// cross-kind batches: at most 2 probe kinds run concurrently, so the process
// probe bound is 8 (2×4) and the global task bound is 12 (3×4, including
// health sync retries which are pure durable projections).
const schedulerMaxConcurrencyDefault = 4

// schedulerStaleSweepInterval 是运行期僵尸 run 收尾的默认频率。阈值
// （30 分钟）只决定一个 run 被判僵尸的最小时长，本频率决定遗留 run 的
// 额外等待；10 分钟使长驻进程的收尾延迟上界约等于阈值+一个周期。
const schedulerStaleSweepInterval = 10 * time.Minute

// Run executes all configured scheduler kinds in one Gateway owner process.
// Since the 2026-12-07 second ruling each cycle claims per kind only up to
// that kind's remaining in-flight capacity (min(Batch, MaxConcurrency) minus
// the kind's in-flight tasks; a kind at capacity is not scanned this tick)
// and executes claimed batches asynchronously, one goroutine per kind: a
// kind's long probes can no longer block the other kinds' scans, while the
// global in-flight bound stays at 3 kinds × MaxConcurrency (default 12, of
// which the two probe kinds contribute at most 8 concurrent probe runs).
// In-flight capacity returns per task as each task settles, so a backfill
// claim can start one tick after a single slow task finishes without waiting
// for its whole batch. A claimed task still receives its execution slot
// immediately, so the lease clock starts exactly when capacity is available
// (D1). A failed task remains claimable for the next retry scan. Cancellation
// drains: Run waits for all in-flight batches (including every task's durable
// terminal fence) to settle before returning ctx.Err().
func (s *Scheduler) Run(ctx context.Context) error {
	if s == nil || s.Source == nil || s.Executor == nil {
		return errors.New("J3b scheduler is not initialized")
	}
	interval := s.Interval
	if interval <= 0 {
		interval = time.Second
	}
	batch := s.Batch
	if batch <= 0 {
		batch = 1000
	}
	maxConcurrency := s.MaxConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = schedulerMaxConcurrencyDefault
	}
	// 领取上限即执行容量：每轮每 kind 最多领取可立即并发执行的任务数，
	// 避免租约在排队等待中烧完（D1）。解耦后该上限按 kind 独立生效并扣除
	// 该 kind 的在途数（逐 kind 在途记账，按任务粒度归还），三类 kind
	// 异步并行互不阻塞。
	claimLimit := batch
	if claimLimit > maxConcurrency {
		claimLimit = maxConcurrency
	}
	kinds := s.Kinds
	if len(kinds) == 0 {
		kinds = []SchedulerKind{SchedulerScheduled, SchedulerQualityRecovery, SchedulerHealthRetry}
	}
	if err := validateSchedulerKinds(kinds); err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	staleSweepInterval := s.StaleSweepInterval
	if staleSweepInterval <= 0 {
		staleSweepInterval = schedulerStaleSweepInterval
	}
	lastStaleSweep := now().UTC()
	report := func(event SchedulerError) {
		slog.Error("J3b scheduler task operation failed",
			"operation", event.Operation,
			"kind", event.Kind,
			"task_id", event.Task.ID,
			"owner_id", event.Task.OwnerID,
			"fence_token", event.Task.FenceToken,
			"err", event.Err,
		)
		if s.ErrorSink != nil {
			s.ErrorSink(event)
		}
	}
	// 逐 kind 在途记账（任务粒度归还）：批次领取前算剩余容量，领取后同一
	// 节拍内同步累加；每个任务到达终态（完成/失败/panic 收口）时由
	// executeSchedulerBatch 内的 per-task defer 归还 1 个容量，慢任务不再
	// 拖住同批其余槽位的补位。归还被任务 panic 路径的 per-task fence 覆盖
	// （defer 注册早于 safego，LIFO 晚于其执行），不会被跳过；批次包装层
	// 只保留 inFlightWG 用于取消排空。
	inFlight := make(map[SchedulerKind]int, len(kinds))
	var flightMu sync.Mutex
	var inFlightWG sync.WaitGroup
	remainingCapacity := func(kind SchedulerKind) int {
		flightMu.Lock()
		defer flightMu.Unlock()
		return claimLimit - inFlight[kind]
	}
	addInFlight := func(kind SchedulerKind, delta int) {
		flightMu.Lock()
		defer flightMu.Unlock()
		inFlight[kind] += delta
	}
	runCycle := func() {
		for _, kind := range kinds {
			capacity := remainingCapacity(kind)
			if capacity <= 0 {
				// 该 kind 在途已满：本节拍不扫描（不 Claim），到期行留给
				// 任务收尾后的下一节拍补位，避免领取后排队的租约空烧（D1）。
				continue
			}
			tasks, err := s.Source.Claim(ctx, kind, now().UTC(), capacity)
			if err != nil {
				report(SchedulerError{Operation: SchedulerErrorClaim, Kind: kind, Err: err})
				continue
			}
			if len(tasks) == 0 {
				continue
			}
			addInFlight(kind, len(tasks))
			inFlightWG.Add(1)
			go func(kind SchedulerKind, tasks []ScheduleTask) {
				// 批次屏障注册在最前（LIFO 最后执行）：即便包装层自身异常
				// panic，也先放行排空等待，再兜底记录日志。容量归还不在这
				// 一层——已下沉到 executeSchedulerBatch 的任务粒度归还。
				defer safego.Handle("modelcheckowner.scheduler.batch", func(recovered any) {
					slog.Error("J3b scheduler batch terminated unexpectedly", "kind", kind, "panic", fmt.Sprint(recovered))
				})
				defer inFlightWG.Done()
				executeSchedulerBatch(ctx, s.Executor, s.Source, kind, tasks, report, maxConcurrency, func() {
					addInFlight(kind, -1)
				})
			}(kind, tasks)
		}
	}
	runCycle()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// 取消排空：等待全部在途批次（含每任务的终态 fence 与结算失败
			// 释放）收尾后再返回，进程退出不留未结算的租约/run。
			inFlightWG.Wait()
			return ctx.Err()
		case <-ticker.C:
			current := now().UTC()
			// S-H1 运行期收尾：长驻进程不重启就没有第二次启动期 sweep，错误
			// 链路遗留的 running run（心跳失租、终态写失败等）只能靠这里的
			// 周期 sweep 回收。sweep 幂等；失败只记录，不中断调度循环。
			if s.StaleRuns != nil && current.Sub(lastStaleSweep) >= staleSweepInterval {
				lastStaleSweep = current
				if _, err := s.StaleRuns.SweepStaleRuns(ctx, current); err != nil {
					slog.Error("J3b scheduler stale run sweep failed", "err", err)
				}
			}
			runCycle()
		}
	}
}

// executeSchedulerBatch runs independently leased tasks concurrently, bounded
// by maxConcurrency. Since the 2026-12-07 decoupling Run launches one batch
// goroutine per kind with the kind's remaining capacity as the claim limit,
// so every claimed task receives its slot immediately; the bound is kept here
// as a defensive cap for direct executeSchedulerBatch callers. Per-kind
// in-flight capacity is returned per task through onTaskSettled (invoked as
// each task reaches its durable terminal state, after its lifecycle.Fail /
// lease-release arms in LIFO order) — a slow task no longer pins its whole
// batch's slots; nil keeps the legacy no-op behavior for direct callers. The
// call still blocks until every task in the batch has reached its durable
// terminal state: batch callers rely on that for cancellation draining, not
// for capacity accounting. Each task owns its own completion/failure fence;
// one slow or failed probe does not serialize unrelated work until the cap is
// reached (scheduled/recovery runs are bounded by the shared probe phase
// budgets, while the lease renewal loop keeps their Business lease alive;
// health retries are pure durable projections).
// Execution errors are persisted through lifecycle.Fail for retry. When a
// task panics, the fence also best-effort releases the owner-fenced lease
// (SchedulerLeaseReleaser) because the settlement never landed. Every error
// is emitted to report, but no single leased task is allowed to terminate the
// owner loop. report may be called concurrently because sibling tasks run
// concurrently.
func executeSchedulerBatch(ctx context.Context, executor SchedulerExecutor, source SchedulerSource, kind SchedulerKind, tasks []ScheduleTask, report func(SchedulerError), maxConcurrency int, onTaskSettled func()) {
	if len(tasks) == 0 {
		return
	}
	if maxConcurrency <= 0 {
		maxConcurrency = schedulerMaxConcurrencyDefault
	}
	lifecycle, hasLifecycle := source.(SchedulerLifecycle)
	leaseReleaser, _ := source.(SchedulerLeaseReleaser)
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxConcurrency)
	recordErr := func(operation SchedulerErrorOperation, task ScheduleTask, err error) {
		if err == nil {
			return
		}
		if report != nil {
			report(SchedulerError{Operation: operation, Kind: kind, Task: task, Err: err})
		}
	}
	for _, original := range tasks {
		task := original
		if task.Kind == "" {
			task.Kind = kind
		}
		wg.Add(1)
		go func() {
			// 执行开始时刻是 panic 臂属主围栏释放的到期上界锚点（领取先于
			// 执行，开始+冻结租约不早于行上真实到期时刻）。
			startedAt := time.Now().UTC()
			slots <- struct{}{}
			defer func() { <-slots }()
			// 任务粒度容量归还：注册在 wg.Done 之前（LIFO 晚于其执行），
			// panic 臂的 lifecycle.Fail 与租约释放先于容量归还完成。
			if onTaskSettled != nil {
				defer onTaskSettled()
			}
			defer wg.Done()
			// Registered last so LIFO unwinding recovers (and writes the
			// durable failure fence below) before the batch WaitGroup and
			// slot are released: callers of wg.Wait never observe a task
			// whose terminal state is still pending.
			defer safego.Handle("modelcheckowner.executeSchedulerBatch.task", func(recovered any) {
				panicErr := fmt.Errorf("任务执行异常终止: %v", recovered)
				recordErr(SchedulerErrorExecute, task, panicErr)
				// The panic unwound before the normal settlement below could
				// run, so the durable failure fence is written here.
				// lifecycle.Fail is fenced by owner and fence token and the
				// normal path never runs after a panic, so the terminal state
				// cannot be written twice.
				if hasLifecycle {
					if releaseErr := lifecycle.Fail(ctx, task, panicErr); releaseErr != nil {
						recordErr(SchedulerErrorFail, task, errors.Join(panicErr, releaseErr))
					}
				}
				// panic 即结算未落库：按属主围栏尽力释放本任务租约（只记
				// 日志，不上抛），避免锁窗拖到自然到期。
				releaseLeaseBestEffort(leaseReleaser, task, startedAt)
			})
			execErr := executor.Execute(ctx, task)
			if hasLifecycle {
				if execErr != nil {
					recordErr(SchedulerErrorExecute, task, execErr)
					if releaseErr := lifecycle.Fail(ctx, task, execErr); releaseErr != nil {
						recordErr(SchedulerErrorFail, task, errors.Join(execErr, releaseErr))
					}
					return
				}
				if completeErr := lifecycle.Complete(ctx, task); completeErr != nil {
					recordErr(SchedulerErrorComplete, task, completeErr)
				}
				return
			}
			recordErr(SchedulerErrorExecute, task, execErr)
		}()
	}
	wg.Wait()
}

// validateSchedulerKinds prevents a partially wired Gateway owner from
// silently running only one scheduler family. Production J3b ownership is
// complete only when scheduled, quality recovery, and health-sync retry are
// all present exactly once; unknown/duplicate kinds fail closed.
func validateSchedulerKinds(kinds []SchedulerKind) error {
	if len(kinds) != 3 {
		return errors.New("J3b scheduler must configure all owner kinds")
	}
	seen := make(map[SchedulerKind]struct{}, len(kinds))
	for _, kind := range kinds {
		switch kind {
		case SchedulerScheduled, SchedulerQualityRecovery, SchedulerHealthRetry:
			if _, exists := seen[kind]; exists {
				return fmt.Errorf("J3b scheduler kind %q is configured more than once", kind)
			}
			seen[kind] = struct{}{}
		default:
			return fmt.Errorf("unsupported J3b scheduler kind %q", kind)
		}
	}
	if len(seen) != 3 {
		return errors.New("J3b scheduler must configure scheduled, quality recovery, and health retry")
	}
	return nil
}

type memorySchedulerSource struct {
	mu    sync.Mutex
	tasks []ScheduleTask
}

func (s *memorySchedulerSource) Claim(_ context.Context, kind SchedulerKind, _ time.Time, limit int) ([]ScheduleTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]ScheduleTask, 0, limit)
	remaining := s.tasks[:0]
	for _, task := range s.tasks {
		if task.Kind == kind && len(result) < limit {
			result = append(result, task)
		} else {
			remaining = append(remaining, task)
		}
	}
	s.tasks = remaining
	return result, nil
}
