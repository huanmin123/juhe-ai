package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckactive"
)

func TestScheduleRunBudgetDerivesLeaseWindow(t *testing.T) {
	if got := ScheduleRunBudget(6 * time.Minute); got != 5*time.Minute+30*time.Second {
		t.Fatalf("budget(6m)=%s, want 5m30s", got)
	}
	if got := ScheduleRunBudget(BusinessLeaseExecutionMargin); got != BusinessLeaseExecutionMargin/2 {
		t.Fatalf("budget(=margin)=%s, want half the lease", got)
	}
	if got := ScheduleRunBudget(0); got != 0 {
		t.Fatalf("budget(0)=%s, want disabled", got)
	}
	if got := ScheduleRunBudget(-time.Minute); got != 0 {
		t.Fatalf("budget(negative)=%s, want disabled", got)
	}
}

type budgetBlockingRunner struct {
	started chan struct{}
	once    sync.Once
}

func newBudgetBlockingRunner() *budgetBlockingRunner {
	return &budgetBlockingRunner{started: make(chan struct{})}
}

func (r *budgetBlockingRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	return RunResult{}, ctx.Err()
}

func TestSchedulerRunExecutorRunBudgetEndsRunInsideBudget(t *testing.T) {
	runner := newBudgetBlockingRunner()
	var status string
	executor := &SchedulerRunExecutor{
		Runtime:   runner,
		RunBudget: 80 * time.Millisecond,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
		},
		Scheduled: func(_ context.Context, _ ScheduledPayload, result RunResult) error {
			status = result.Status
			return nil
		},
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", ScheduleID: "sch-1", OwnerID: "gateway-1", ScheduleRevision: 2, IntervalMinutes: 60})
	started := time.Now()
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err != nil {
		t.Fatalf("budget timeout must settle through the normal failure completion: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("run exceeded its budget wall clock: %s", elapsed)
	}
	if status != string(RunFailed) {
		t.Fatalf("budget timeout completion status=%q, want failed", status)
	}
}

// leaseBudgetCaptureRunner 捕获逐任务预算传给 Runtime.Run 的 ctx deadline
// 剩余量（round 到秒）。
type leaseBudgetCaptureRunner struct {
	remainder time.Duration
}

func (r *leaseBudgetCaptureRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	if deadline, ok := ctx.Deadline(); ok {
		r.remainder = time.Until(deadline).Round(time.Second)
	}
	return RunResult{RunID: "run-lease-budget", Status: string(RunCompleted)}, nil
}

// TestSchedulerRunExecutorPerTaskBudgetFromPayloadLease 钉死逐任务预算
// （2026-12-07 第二次裁决）：payload 冻结的 LeaseSeconds 优先按
// ScheduleRunBudget 纯函数推导（3 题题库行租约 4074s → 预算 4044s）；缺
// 字段（0）回退装配期 RunBudget；两者都缺则无预算（无 deadline）。
func TestSchedulerRunExecutorPerTaskBudgetFromPayloadLease(t *testing.T) {
	buildTask := func(leaseSeconds int64) ScheduleTask {
		payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", ScheduleID: "sch-1", OwnerID: "gateway-1", ScheduleRevision: 2, IntervalMinutes: 60, LeaseSeconds: leaseSeconds})
		return ScheduleTask{Kind: SchedulerScheduled, Payload: payload}
	}
	execute := func(t *testing.T, task ScheduleTask, fallback time.Duration) time.Duration {
		t.Helper()
		runner := &leaseBudgetCaptureRunner{}
		executor := &SchedulerRunExecutor{
			Runtime:   runner,
			RunBudget: fallback,
			Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
				return RunRequest{}, nil
			},
			Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
		}
		if err := executor.Execute(context.Background(), task); err != nil {
			t.Fatalf("execute: %v", err)
		}
		return runner.remainder
	}
	t.Run("LeaseSeconds优先推导", func(t *testing.T) {
		// 回退值给 1 小时以证明被测预算来自 LeaseSeconds 而非装配期字段。
		got := execute(t, buildTask(4074), time.Hour)
		if got < 4040*time.Second || got > 4044*time.Second {
			t.Fatalf("per-task budget=%v, want ~4044s (ScheduleRunBudget(4074s))", got)
		}
	})
	t.Run("缺字段回退RunBudget", func(t *testing.T) {
		got := execute(t, buildTask(0), time.Minute)
		if got < 55*time.Second || got > 60*time.Second {
			t.Fatalf("fallback budget=%v, want ~60s (assembly RunBudget)", got)
		}
	})
	t.Run("恢复任务LeaseSeconds优先推导", func(t *testing.T) {
		// 恢复臂逐任务预算（复审必补 2）：payload 冻结租约与 scheduled 同源
		// 同推导，3 题题库行 4074s → 预算 4044s。
		runner := &leaseBudgetCaptureRunner{}
		executor := &SchedulerRunExecutor{
			Runtime: runner,
			Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
				return RunRequest{}, nil
			},
			Recovery: func(context.Context, RecoveryPayload, bool) error {
				return nil
			},
		}
		payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "7", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 15, LeaseSeconds: 4074})
		if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: payload}); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if runner.remainder < 4040*time.Second || runner.remainder > 4044*time.Second {
			t.Fatalf("recovery per-task budget=%v, want ~4044s (ScheduleRunBudget(4074s))", runner.remainder)
		}
	})
	t.Run("都缺则无预算", func(t *testing.T) {
		got := execute(t, buildTask(0), 0)
		if got != 0 {
			t.Fatalf("budget=%v, want no deadline", got)
		}
	})
}

// errorLeaseReleaser 是释放必失败的桩（释放失败不得影响原结算错误）。
type errorLeaseReleaser struct{}

func (errorLeaseReleaser) ReleaseLease(context.Context, ScheduleTask, time.Time) error {
	return errors.New("lease release boom")
}

// TestSchedulerExecutorSettlementErrorSurvivesReleaseFailure 钉死释放韧性
// （复审必补 3）：释放端口返回错误时，Execute 仍返回原结算错误（不吞并、
// 不替换、不 panic）——scheduled 与 recovery 两臂。
func TestSchedulerExecutorSettlementErrorSurvivesReleaseFailure(t *testing.T) {
	build := func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
		return RunRequest{}, nil
	}
	t.Run("scheduled臂", func(t *testing.T) {
		executor := &SchedulerRunExecutor{
			Runtime:      leaseReleaseCompletedRunner{runID: "run-release-fail"},
			LeaseRelease: errorLeaseReleaser{},
			Build:        build,
			Scheduled: func(context.Context, ScheduledPayload, RunResult) error {
				return errors.New("complete boom")
			},
		}
		payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", ScheduleID: "sch-1", OwnerID: "gateway-1", ScheduleRevision: 2, IntervalMinutes: 60, LeaseSeconds: 360})
		err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload})
		if err == nil || !strings.Contains(err.Error(), "complete boom") || strings.Contains(err.Error(), "lease release boom") {
			t.Fatalf("err=%v, want original settlement error without release error", err)
		}
	})
	t.Run("recovery臂", func(t *testing.T) {
		executor := &SchedulerRunExecutor{
			Runtime:      leaseReleaseCompletedRunner{runID: "run-release-fail"},
			LeaseRelease: errorLeaseReleaser{},
			Build:        build,
			Recovery: func(context.Context, RecoveryPayload, bool) error {
				return errors.New("recovery CAS rejected")
			},
		}
		payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "7", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 15, LeaseSeconds: 360})
		err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: payload})
		if err == nil || err.Error() != "recovery CAS rejected" {
			t.Fatalf("err=%v, want original recovery settlement error verbatim", err)
		}
	})
}

func TestBusinessSchedulerRunBudgetCompletesInsideLeaseWindow(t *testing.T) {
	db := wbOpenPGDB(t, []string{
		`CREATE TABLE accounts (id TEXT PRIMARY KEY,connection_driver_code TEXT,config_revision INTEGER,deleted_at TEXT,authorization_instance_authorization_id TEXT,status TEXT,health_check_supported_model_id TEXT,background_probe_enabled INTEGER NOT NULL DEFAULT 1,dispatch_revision INTEGER NOT NULL DEFAULT 1,authorization_instance_source_account_id TEXT)`,
		`CREATE TABLE model_quality_schedules (id TEXT PRIMARY KEY,revision INTEGER,system_account_id TEXT,account_id TEXT,model TEXT,interval_minutes INTEGER,profile TEXT,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,enabled INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,updated_at TEXT,custom_question_ids TEXT)`,
	})
	defer db.Close()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',4,NULL,NULL,'active',NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO model_quality_schedules VALUES ('sch',3,'sys','acct','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'','')`, now.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	// Lease 2s => budget 1s (ScheduleRunBudget). The blocking runner only
	// returns when the budget context expires, so the whole run is bounded by
	// the budget and CompleteScheduled must still land before lease expiry.
	// 逐任务预算（2026-12-07 第二次裁决）后本用例断言不变：无题库行的
	// claim 冻结 LeaseSeconds=2 → ScheduleRunBudget(2s)=1s，与装配期
	// RunBudget=ScheduleRunBudget(EffectiveLease()) 同值（2s 租约 ≤ 30s
	// 余量取半，两者仍一致），无题库行的租约/预算口径不因逐行化漂移。
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1", Lease: 2 * time.Second}
	if source.EffectiveLease() != 2*time.Second {
		t.Fatalf("EffectiveLease=%s", source.EffectiveLease())
	}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	var leaseUntil string
	if err := db.QueryRow(`SELECT lease_until FROM model_quality_schedules WHERE id='sch'`).Scan(&leaseUntil); err != nil {
		t.Fatal(err)
	}
	parsedLeaseUntil, err := time.Parse(time.RFC3339Nano, leaseUntil)
	if err != nil {
		t.Fatal(err)
	}
	runner := newBudgetBlockingRunner()
	executor := &SchedulerRunExecutor{
		Runtime:   runner,
		RunBudget: ScheduleRunBudget(source.EffectiveLease()),
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: source.CompleteScheduled,
	}
	// Execute 必须并发进行：runner.started 只能由 Execute → Runtime.Run 进入
	// 时关闭（budget 包裹在 Run 之前），同步先等 started 再调 Execute 是等一个
	// 只有后续调用才能产生的信号，结构性超时（"run never started"，批次 B
	// 3dd1bb310 落地即红）。Execute 在 goroutine 内运行，错误经 channel 回收。
	done := make(chan error, 1)
	go func() { done <- executor.Execute(context.Background(), tasks[0]) }()
	select {
	case <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("run never started")
	}
	if err := <-done; err != nil {
		t.Fatalf("budget-bounded run must complete inside the lease window: %v", err)
	}
	failedAt := time.Now().UTC()
	if !time.Now().UTC().Before(parsedLeaseUntil) {
		t.Fatalf("completion landed after lease_until=%s, second claim window opened", parsedLeaseUntil)
	}
	var owner, status, nextRun string
	if err := db.QueryRow(`SELECT COALESCE(lease_owner,''),last_run_status,next_run_at FROM model_quality_schedules WHERE id='sch'`).Scan(&owner, &status, &nextRun); err != nil {
		t.Fatal(err)
	}
	if owner != "" || status != "failed" {
		t.Fatalf("owner=%q status=%q, want cleared lease and failed terminal state", owner, status)
	}
	parsedNext, err := time.Parse(time.RFC3339Nano, nextRun)
	if err != nil {
		t.Fatal(err)
	}
	// CompleteScheduled 以真实完成时刻推进 next_run（now+interval=60m），
	// 断言锚点取真实时钟（fixture 的 2030 锚点上永假）。
	if !parsedNext.After(failedAt.Add(30 * time.Minute)) {
		t.Fatalf("next_run_at=%s was not advanced by the failed completion", nextRun)
	}
	// The second-claim window stayed closed: an immediate re-claim finds
	// nothing because the lease was released by the in-window completion.
	again, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC().Add(-time.Minute), 10)
	if err != nil || len(again) != 0 {
		t.Fatalf("reclaim=%+v err=%v, want no second claim window", again, err)
	}
}

type panickingExecutor struct{}

func (panickingExecutor) Execute(context.Context, ScheduleTask) error {
	panic("boom")
}

type lifecycleRecorder struct {
	mu        sync.Mutex
	failed    []string
	completed []string
	failCause string
}

// Claim makes the recorder usable as a SchedulerSource, which is where
// executeSchedulerBatch discovers the SchedulerLifecycle.
func (l *lifecycleRecorder) Claim(context.Context, SchedulerKind, time.Time, int) ([]ScheduleTask, error) {
	return nil, nil
}

func (l *lifecycleRecorder) Fail(_ context.Context, task ScheduleTask, cause error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = append(l.failed, task.ID)
	l.failCause = cause.Error()
	return nil
}

func (l *lifecycleRecorder) Complete(_ context.Context, task ScheduleTask) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.completed = append(l.completed, task.ID)
	return nil
}

func TestSchedulerPanicWritesFailureFence(t *testing.T) {
	recorder := &lifecycleRecorder{}
	reports := make(chan SchedulerError, 4)
	executeSchedulerBatch(context.Background(), panickingExecutor{}, recorder, SchedulerScheduled, []ScheduleTask{{ID: "panic-task", Kind: SchedulerScheduled}}, func(event SchedulerError) {
		reports <- event
	}, 4, nil)
	recorder.mu.Lock()
	failed := append([]string(nil), recorder.failed...)
	completed := append([]string(nil), recorder.completed...)
	cause := recorder.failCause
	recorder.mu.Unlock()
	if len(failed) != 1 || failed[0] != "panic-task" {
		t.Fatalf("failed=%v, want exactly the panicking task", failed)
	}
	if len(completed) != 0 {
		t.Fatalf("completed=%v, panic must not complete", completed)
	}
	if !strings.Contains(cause, "任务执行异常终止") || !strings.Contains(cause, "boom") {
		t.Fatalf("fail cause=%q, want recovered panic detail", cause)
	}
	select {
	case event := <-reports:
		if event.Operation != SchedulerErrorExecute || event.Task.ID != "panic-task" {
			t.Fatalf("report=%+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("panic was not reported")
	}
}

type cappedBatchExecutor struct {
	mu               sync.Mutex
	active           int
	maxSeen          int
	executed         int
	allExecuted      chan struct{}
	targetExecutions int
}

func (e *cappedBatchExecutor) Execute(_ context.Context, _ ScheduleTask) error {
	e.mu.Lock()
	e.active++
	if e.active > e.maxSeen {
		e.maxSeen = e.active
	}
	e.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	e.mu.Lock()
	e.active--
	e.executed++
	done := e.executed == e.targetExecutions
	e.mu.Unlock()
	if done {
		close(e.allExecuted)
	}
	return nil
}

func TestSchedulerCapsConcurrentBatchExecution(t *testing.T) {
	executor := &cappedBatchExecutor{allExecuted: make(chan struct{}), targetExecutions: 8}
	tasks := make([]ScheduleTask, 0, 8)
	for i := 0; i < 8; i++ {
		tasks = append(tasks, ScheduleTask{ID: fmt.Sprintf("task-%d", i), Kind: SchedulerScheduled})
	}
	executeSchedulerBatch(context.Background(), executor, schedulerSource{}, SchedulerScheduled, tasks, nil, 2, nil)
	executor.mu.Lock()
	maxSeen, executed := executor.maxSeen, executor.executed
	executor.mu.Unlock()
	if executed != 8 {
		t.Fatalf("executed=%d, every claimed task must still run", executed)
	}
	if maxSeen > 2 {
		t.Fatalf("max concurrent executions=%d, want capped at 2", maxSeen)
	}
	if maxSeen < 2 {
		t.Fatalf("max concurrent executions=%d, cap must still allow parallel work", maxSeen)
	}
}

func schedulerTasksFixture(t *testing.T) (*sql.DB, *SQLSchedulerSource, time.Time) {
	t.Helper()
	db := wbOpenPGDB(t, []string{`CREATE TABLE model_check_scheduler_tasks (id TEXT PRIMARY KEY,kind TEXT NOT NULL,due_at TEXT NOT NULL,claim_owner TEXT,claim_until TEXT,fence_token INTEGER NOT NULL DEFAULT 0,state TEXT NOT NULL DEFAULT 'pending',last_error TEXT,completed_at TEXT,payload TEXT NOT NULL,updated_at TEXT NOT NULL)`})
	t.Cleanup(func() { db.Close() })
	store := &Store{schema: j3bTestSchema, db: db}
	source := &SQLSchedulerSource{Store: store, OwnerID: "gateway-1", Lease: time.Minute}
	return db, source, time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
}

func TestSQLSchedulerSourceCountsHealthRetryAttempts(t *testing.T) {
	db, source, now := schedulerTasksFixture(t)
	if _, err := db.Exec(`INSERT INTO model_check_scheduler_tasks(id,kind,due_at,payload,updated_at) VALUES ('health:run-1','health_sync_retry','2026-09-25T11:00:00Z','{"runId":"run-1"}','2026-09-25T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	tasks, err := source.Claim(context.Background(), SchedulerHealthRetry, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	// Fail 以真实时钟写 due_at=now+1m：窗口对真实 Fail 时刻取，不与固定
	// fixture 时刻耦合（否则只在 fixture 当天的特定两分钟内可绿）。
	failStartedAt := time.Now().UTC()
	if err := source.Fail(context.Background(), tasks[0], errors.New("probe still failing")); err != nil {
		t.Fatal(err)
	}
	failEndedAt := time.Now().UTC()
	var state, payload, lastError, dueAtText string
	if err := db.QueryRow(`SELECT state,payload,due_at,COALESCE(last_error,'') FROM model_check_scheduler_tasks WHERE id='health:run-1'`).Scan(&state, &payload, &dueAtText, &lastError); err != nil {
		t.Fatal(err)
	}
	dueAt, err := time.Parse(time.RFC3339Nano, dueAtText)
	if err != nil {
		t.Fatal(err)
	}
	if state != "failed" {
		t.Fatalf("state=%q", state)
	}
	if payload != `{"runId":"run-1","attempts":1}` {
		t.Fatalf("payload=%s, want attempt counter", payload)
	}
	if !strings.Contains(lastError, "probe still failing") {
		t.Fatalf("last_error=%q", lastError)
	}
	if dueAt.Before(failStartedAt.Add(time.Minute)) || dueAt.After(failEndedAt.Add(2*time.Minute)) {
		t.Fatalf("due_at=%s, want about one minute retry delay", dueAt)
	}
	// Still claimable after the retry delay: attempts are only exhausted at
	// the cap.
	retried, err := source.Claim(context.Background(), SchedulerHealthRetry, failEndedAt.Add(2*time.Minute), 10)
	if err != nil || len(retried) != 1 {
		t.Fatalf("reclaim=%+v err=%v", retried, err)
	}
	if string(retried[0].Payload) != `{"runId":"run-1","attempts":1}` {
		t.Fatalf("claimed payload=%s, attempt counter must survive the round trip", retried[0].Payload)
	}
}

func TestSQLSchedulerSourceDeadLettersExhaustedHealthTask(t *testing.T) {
	db, source, now := schedulerTasksFixture(t)
	if _, err := db.Exec(`INSERT INTO model_check_scheduler_tasks(id,kind,due_at,payload,updated_at) VALUES ('health:run-1','health_sync_retry','2026-09-25T11:00:00Z','{"runId":"run-1","attempts":9}','2026-09-25T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	tasks, err := source.Claim(context.Background(), SchedulerHealthRetry, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	if err := source.Fail(context.Background(), tasks[0], errors.New("permanent failure")); err != nil {
		t.Fatal(err)
	}
	var state, payload, lastError, dueAtText string
	if err := db.QueryRow(`SELECT state,payload,due_at,COALESCE(last_error,'') FROM model_check_scheduler_tasks WHERE id='health:run-1'`).Scan(&state, &payload, &dueAtText, &lastError); err != nil {
		t.Fatal(err)
	}
	dueAt, err := time.Parse(time.RFC3339Nano, dueAtText)
	if err != nil {
		t.Fatal(err)
	}
	if state != "failed" {
		t.Fatalf("state=%q, schema has no dead state; exhaustion is a never-due failed task", state)
	}
	if payload != `{"runId":"run-1","attempts":10}` {
		t.Fatalf("payload=%s", payload)
	}
	if !strings.HasPrefix(lastError, "health retry attempts exhausted after 10") || !strings.Contains(lastError, "permanent failure") {
		t.Fatalf("last_error=%q, want terminal exhaustion cause", lastError)
	}
	if deadline := now.Add(90 * 365 * 24 * time.Hour); !dueAt.After(deadline) {
		t.Fatalf("due_at=%s, want dead-letter horizon beyond %s", dueAt, deadline)
	}
	// Dead letters are never claimed again by any scan, including takeovers.
	dead, err := source.Claim(context.Background(), SchedulerHealthRetry, now.Add(2*time.Minute), 10)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead letter reclaimed=%+v err=%v", dead, err)
	}
}

// TestSQLSchedulerSourceDeadLettersCorruptPayloadHealthTask: 手工损坏的
// payload（截断 JSON）按首次失败处理，连续 Fail 达到 MaxAttempts 后同样进
// 死信，不再每分钟无限重认领。
func TestSQLSchedulerSourceDeadLettersCorruptPayloadHealthTask(t *testing.T) {
	db, source, now := schedulerTasksFixture(t)
	if _, err := db.Exec(`INSERT INTO model_check_scheduler_tasks(id,kind,due_at,payload,updated_at) VALUES ('health:run-broken','health_sync_retry','2026-09-25T11:00:00Z','{"runId":"run-broken","att','2026-09-25T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	current := now
	for attempt := 1; attempt <= HealthRetryMaxAttempts; attempt++ {
		tasks, err := source.Claim(context.Background(), SchedulerHealthRetry, current, 10)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("attempt %d claim=%+v err=%v, corrupt task must stay claimable until exhaustion", attempt, tasks, err)
		}
		if err := source.Fail(context.Background(), tasks[0], errors.New("payload unreadable")); err != nil {
			t.Fatal(err)
		}
		// Fail 以真实时钟推进 due_at，重认领时刻同步按真实时钟走。
		current = time.Now().UTC().Add(2 * time.Minute)
	}
	var state, payload, lastError, dueAtText string
	if err := db.QueryRow(`SELECT state,payload,due_at,COALESCE(last_error,'') FROM model_check_scheduler_tasks WHERE id='health:run-broken'`).Scan(&state, &payload, &dueAtText, &lastError); err != nil {
		t.Fatal(err)
	}
	dueAt, err := time.Parse(time.RFC3339Nano, dueAtText)
	if err != nil {
		t.Fatal(err)
	}
	if state != "failed" {
		t.Fatalf("state=%q", state)
	}
	if payload != `{"runId":"","attempts":10}` {
		t.Fatalf("payload=%s, corrupt payload must count from zero with a rebuilt payload", payload)
	}
	if !strings.HasPrefix(lastError, "health retry attempts exhausted after 10") || !strings.Contains(lastError, "payload unreadable") {
		t.Fatalf("last_error=%q, want terminal exhaustion cause", lastError)
	}
	if deadline := now.Add(90 * 365 * 24 * time.Hour); !dueAt.After(deadline) {
		t.Fatalf("due_at=%s, want dead-letter horizon beyond %s", dueAt, deadline)
	}
	dead, err := source.Claim(context.Background(), SchedulerHealthRetry, time.Now().UTC().Add(2*time.Minute), 10)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead letter reclaimed=%+v err=%v", dead, err)
	}
}

func TestSQLSchedulerSourceLeavesNonHealthPayloadUntouchedOnFail(t *testing.T) {
	db, source, now := schedulerTasksFixture(t)
	if _, err := db.Exec(`INSERT INTO model_check_scheduler_tasks(id,kind,due_at,payload,updated_at) VALUES ('task-1','scheduled','2026-09-25T11:00:00Z','{"frozen":true}','2026-09-25T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	if err := source.Fail(context.Background(), tasks[0], errors.New("failed")); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := db.QueryRow(`SELECT payload FROM model_check_scheduler_tasks WHERE id='task-1'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload != `{"frozen":true}` {
		t.Fatalf("payload=%s, non-health payloads must keep their frozen shape", payload)
	}
}

func TestListHealthSyncRetriesScanWindowTruncates(t *testing.T) {
	// S-H6：扫描的 NOT EXISTS 死信排除引用任务表，夹具补入生产同型表。
	db := wbOpenPGDB(t, []string{`CREATE TABLE model_check_runs (id TEXT PRIMARY KEY,status TEXT,account_id TEXT,system_account_id TEXT,provider_code TEXT,model TEXT,profile TEXT,level TEXT,score INTEGER,schedule_id TEXT,policy_snapshot_json TEXT,quality_decision_json TEXT,request_summary_json TEXT,finished_at TEXT,quality_health_sync_status TEXT,updated_at TEXT)`, j3bSchedulerTasksProdDDL()})
	defer db.Close()
	// 40 invalid head rows sort before the single valid row. They pass the
	// SQL filters (durable completed failed-sync facts) but are skipped by the
	// Go-side projector parse: with limit=10 the scan window (4*limit) covers
	// exactly these rows, so the valid row is truncated by the documented
	// window semantics.
	for i := 0; i < 40; i++ {
		if _, err := db.Exec(`INSERT INTO model_check_runs VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			fmt.Sprintf("invalid-%02d", i), "completed", "acct-bad", "sys-bad", "openai", "gpt-5.6", "quick", "failure", 20, nil, "not-json", "{}", "{}", "2030-01-01T00:00:00Z", "failed", "2030-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO model_check_runs VALUES ('run-valid','completed','acct-1','sys-1','gpt','gpt-5.6','quick','failure',20,NULL,` +
		`'{"revision":"policy-1","threshold":70,"action":"quality_isolate","recoveryIntervalMinutes":10}',` +
		`'{"evidenceFormed":true,"trustFormed":true}','{"configRevision":"3"}','2030-01-02T00:00:00Z','failed','2030-01-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	store := &Store{schema: j3bTestSchema, db: db, HealthStatHour: mustHealthStatHourFunc(t, "Asia/Shanghai")}
	truncated, err := store.ListHealthSyncRetries(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(truncated) != 0 {
		t.Fatalf("truncated=%+v, window must cap the scan", truncated)
	}
	// limit=11 widens the window to 44 rows, so the valid row is discovered.
	discovered, err := store.ListHealthSyncRetries(context.Background(), 11)
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 1 || discovered[0].RunID != "run-valid" {
		t.Fatalf("discovered=%+v, valid row must be discoverable within the window", discovered)
	}
}

func TestTryStartManualRunExcludesDifferentActorsOnSameTarget(t *testing.T) {
	registry := modelcheckactive.NewRegistry()
	actorA := ManagementScope{ActorSystemAccountID: "sys-a"}
	actorB := ManagementScope{ActorSystemAccountID: "sys-b"}
	request := RunRequest{TargetType: "account", TargetID: "acct-1"}
	summary := modelcheckactive.Summary{TargetID: "acct-1", StartedAt: time.Now().UTC()}
	_, releaseA, acquiredA, _ := tryStartManualRun(context.Background(), registry, actorA, request, summary)
	if !acquiredA {
		t.Fatal("first manual run must acquire both slots")
	}
	// A different actor on the same target must be rejected by the target
	// slot, and its own actor slot must be rolled back so it stays reusable.
	_, releaseB, acquiredB, current := tryStartManualRun(context.Background(), registry, actorB, request, summary)
	if acquiredB {
		releaseB()
		t.Fatal("different actor on the same target must conflict")
	}
	if current.TargetID != "acct-1" {
		t.Fatalf("conflict summary=%+v", current)
	}
	if _, ok := registry.Get("system-account:sys-b"); ok {
		t.Fatal("failed attempt must release the conflicting actor slot")
	}
	// The actor slot keeps the existing /run/active and /run/stop contract.
	if _, ok := registry.Get("system-account:sys-a"); !ok {
		t.Fatal("actor slot must stay visible for the active/stop contract")
	}
	// Same actor on a different target still serializes on the actor slot:
	// unchanged historical behavior.
	if _, _, acquiredC, _ := tryStartManualRun(context.Background(), registry, actorA, RunRequest{TargetType: "account", TargetID: "acct-2"}, summary); acquiredC {
		t.Fatal("same actor second target must conflict on the actor slot")
	}
	// The target slot is global: it exists under the target identity only.
	if _, ok := registry.Get(manualRunActiveKey(actorA, request)); !ok {
		t.Fatal("target slot must be registered under the global target identity")
	}
	releaseA()
	if _, ok := registry.Get("system-account:sys-a"); ok {
		t.Fatal("release must free the actor slot")
	}
	if _, ok := registry.Get(manualRunActiveKey(actorA, request)); ok {
		t.Fatal("release must free the target slot")
	}
	// After release the same actor/target combination is runnable again.
	if _, releaseA2, acquiredA2, _ := tryStartManualRun(context.Background(), registry, actorA, request, summary); !acquiredA2 {
		t.Fatal("slots must be reusable after release")
	} else {
		releaseA2()
	}
}
