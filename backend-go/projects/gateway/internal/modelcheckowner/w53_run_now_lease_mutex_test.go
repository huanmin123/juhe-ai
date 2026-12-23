package modelcheckowner

// w53_run_now_lease_mutex_test.go 覆盖计划立即执行（run-now）与定时检查共用
// 计划行租约的互斥契约（设计 §7.1「计划立即执行的租约互斥」，待办 T427）：
// 受理固定顺序（预读分类 -> 进程内互斥 -> 原子领取 -> TryStart）、领取之后
// 三种归宿的清理义务、执行期续租三臂、完成回写 token+租约围栏与同语句清锁、
// 已暂停/已启用计划的 executionState 与幂等。默认 SKIP，JUHE_AI_TEST_EXTERNAL=1
// 时真实执行（pgtestkit 夹具统一走 wbRunNowBusinessFixture）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckactive"
)

// w53NewRunNowService 构造指定 OwnerID / 租约与独立 Registry 的 run-now 服务
// （跨实例用例需要两个互不共享进程内状态的实例）。
func w53NewRunNowService(t *testing.T, db *sql.DB, ownerID string, lease time.Duration, runner SchedulerRunner, registry *modelcheckactive.Registry) *ScheduleRunNowService {
	t.Helper()
	sourceStore := schedulerStoreFixture(t)
	t.Cleanup(func() { _ = sourceStore.db.Close() })
	return &ScheduleRunNowService{
		Source:  &BusinessSchedulerSource{Business: db, Store: sourceStore, OwnerID: ownerID, Lease: lease},
		Store:   wbRunNowJ3bFixture(t),
		Runtime: runner,
		Active:  registry,
		Build: func(_ context.Context, snapshot ScheduleRunNowSnapshot) (RunRequest, error) {
			return RunRequest{SystemAccountID: snapshot.SystemAccountID, ActorSystemAccountID: snapshot.SystemAccountID, TargetType: "account", TargetID: snapshot.AccountID, Model: snapshot.Model, ProviderCode: snapshot.ProviderCode, ConfigRevision: strconv.Itoa(snapshot.ConfigRevision), DispatchRevision: int64(snapshot.DispatchRevision)}, nil
		},
		RunIDWait: 50 * time.Millisecond,
	}
}

// w53InflightHas 报告同计划是否仍在途登记（受理内部的清理断言用）。
func w53InflightHas(service *ScheduleRunNowService, scheduleID string) bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	_, exists := service.inflight[scheduleID]
	return exists
}

// w53ScheduleLease 读回计划行租约文本（owner / until）。
func w53ScheduleLease(t *testing.T, db *sql.DB, scheduleID string) (string, string) {
	t.Helper()
	var owner, until sql.NullString
	if err := db.QueryRow(`SELECT lease_owner,lease_until FROM model_quality_schedules WHERE id=?`, scheduleID).Scan(&owner, &until); err != nil {
		t.Fatal(err)
	}
	return owner.String, until.String
}

// w53WaitLeaseOwner 等待计划行出现带前缀的 run-now 租约并返回到期文本。
func w53WaitLeaseOwner(t *testing.T, db *sql.DB, scheduleID, ownerInfix string) string {
	t.Helper()
	var until string
	wbWaitUntil(t, 2*time.Second, func() bool {
		owner, leaseUntil := w53ScheduleLease(t, db, scheduleID)
		until = leaseUntil
		return strings.Contains(owner, ownerInfix)
	}, "run-now claim must write the schedule lease")
	return until
}

// w53WaitSettled 等待 run-now 完成结算（registry 槽释放即 settle 已走完）。
func w53WaitSettled(t *testing.T, service *ScheduleRunNowService, accountID string) {
	t.Helper()
	wbWaitUntil(t, 3*time.Second, func() bool {
		_, running := service.Active.Get(scheduleRunNowTargetKey(accountID))
		return !running
	}, "run-now must settle and release the active slot")
}

// w53EligibleResultData 是达标完成结果（threshold=70，计数 reset 口径）。
func w53EligibleResultData() map[string]any {
	return map[string]any{"score": 90, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": false, "thresholdFailure": false, "confirmationPending": false}
}

// ---------------------------------------------------------------------------
// 1. 跨实例并发受理：库内租约保证恰一条 started。
// ---------------------------------------------------------------------------

func TestW53RunNowCrossInstanceConcurrentAcceptance(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	runner := &fakeRunNowRunner{runID: "run-w53", onStarted: true, block: make(chan struct{})}
	serviceA := w53NewRunNowService(t, db, "gateway-a", 0, runner, modelcheckactive.NewRegistry())
	serviceB := w53NewRunNowService(t, db, "gateway-b", 0, runner, modelcheckactive.NewRegistry())
	start := make(chan struct{})
	results := make(chan ScheduleRunNowOutcome, 2)
	for _, entry := range []struct {
		service   *ScheduleRunNowService
		requestID string
	}{{serviceA, "req-a"}, {serviceB, "req-b"}} {
		go func(service *ScheduleRunNowService, requestID string) {
			<-start
			outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, requestID)
			if err != nil {
				t.Errorf("RunNow err=%v", err)
				outcome = ScheduleRunNowOutcome{ScheduleID: "sch", Status: "err"}
			}
			results <- outcome
		}(entry.service, entry.requestID)
	}
	close(start)
	started := 0
	var loser ScheduleRunNowOutcome
	for i := 0; i < 2; i++ {
		outcome := <-results
		if outcome.Accepted && outcome.Status == ScheduleRunNowStarted {
			started++
			continue
		}
		loser = outcome
	}
	if started != 1 {
		t.Fatalf("started=%d, want exactly one winner", started)
	}
	if loser.Status != ScheduleRunNowAlreadyRunning || loser.Message != "该计划立即执行正在运行中" {
		t.Fatalf("loser outcome=%+v, want already_running with run-now busy message", loser)
	}
	owner, _ := w53ScheduleLease(t, db, "sch")
	if !strings.Contains(owner, "#runnow-") {
		t.Fatalf("winner must hold the run-now lease, owner=%q", owner)
	}
	// 放行阻塞的胜者 run，等待结算清锁。
	close(runner.block)
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		if err := db.QueryRow(`SELECT last_run_status FROM model_quality_schedules WHERE id='sch'`).Scan(&status); err != nil {
			return false
		}
		return status == "completed"
	}, "winner run must settle")
	if owner, _ = w53ScheduleLease(t, db, "sch"); owner != "" {
		t.Fatalf("completion must clear the lease, owner=%q", owner)
	}
}

// ---------------------------------------------------------------------------
// 2. 互斥两向：调度 claim 在期则 run-now 拒绝；run-now 在期则调度领取 0 条。
// ---------------------------------------------------------------------------

func TestW53RunNowMutexBidirectional(t *testing.T) {
	t.Run("scheduler claim first rejects run-now", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		store := schedulerStoreFixture(t)
		defer store.db.Close()
		source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC(), 4)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("scheduler claim tasks=%d err=%v", len(tasks), err)
		}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), &fakeRunNowRunner{runID: "run-x", onStarted: true})
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || outcome.Accepted || outcome.Status != ScheduleRunNowAlreadyRunning || outcome.Message != "该计划的定时检查正在执行" {
			t.Fatalf("outcome=%+v err=%v, want scheduled-check busy message", outcome, err)
		}
	})
	t.Run("run-now first blocks scheduler claim", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		block := make(chan struct{})
		runner := &fakeRunNowRunner{runID: "run-x", onStarted: true, block: block}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		w53WaitLeaseOwner(t, db, "sch", "#runnow-")
		store := schedulerStoreFixture(t)
		defer store.db.Close()
		source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC(), 4)
		if err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 0 {
			t.Fatalf("scheduler must not claim a run-now leased schedule: tasks=%d", len(tasks))
		}
		close(block)
		w53WaitSettled(t, service, "acct")
		if owner, _ := w53ScheduleLease(t, db, "sch"); owner != "" {
			t.Fatalf("completion must clear the lease, owner=%q", owner)
		}
	})
}

// ---------------------------------------------------------------------------
// 3. 领取即快照：进入前计数与 revision 取自同一行版本，双向顺序语义。
// ---------------------------------------------------------------------------

func TestW53RunNowClaimSnapshotFreezeAndOrder(t *testing.T) {
	captureBuild := func(t *testing.T, service *ScheduleRunNowService, captured *ScheduleRunNowSnapshot) {
		t.Helper()
		inner := service.Build
		service.Build = func(ctx context.Context, snapshot ScheduleRunNowSnapshot) (RunRequest, error) {
			*captured = snapshot
			return inner(ctx, snapshot)
		}
	}
	t.Run("run-now first resets count then scheduler reads zero", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=1 WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunNowRunner{runID: "run-ok", onStarted: true, resultData: w53EligibleResultData()}
		service := w53NewRunNowService(t, db, "gateway-1", 0, runner, modelcheckactive.NewRegistry())
		var captured ScheduleRunNowSnapshot
		captureBuild(t, service, &captured)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		wbWaitUntil(t, 3*time.Second, func() bool {
			var count int
			return db.QueryRow(`SELECT consecutive_failures FROM model_quality_schedules WHERE id='sch'`).Scan(&count) == nil && count == 0
		}, "eligible run-now must reset the consecutive count to 0")
		if captured.ConsecutiveFailuresBefore != 1 {
			t.Fatalf("snapshot ConsecutiveFailuresBefore=%d, want the frozen pre-run value 1", captured.ConsecutiveFailuresBefore)
		}
		if !strings.Contains(captured.ClaimOwner, "#runnow-") || captured.LeaseSeconds != int64(businessLeaseDefault/time.Second) {
			t.Fatalf("snapshot lease fields=%+v", captured)
		}
		// 模拟时间流逝到下一周期：调度领取到的 payload 必须携带归零后的计数。
		if _, err := db.Exec(`UPDATE model_quality_schedules SET next_run_at=? WHERE id='sch'`, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		store := schedulerStoreFixture(t)
		defer store.db.Close()
		source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC(), 4)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("scheduler claim tasks=%d err=%v", len(tasks), err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ConsecutiveFailuresBefore != 0 {
			t.Fatalf("scheduler payload ConsecutiveFailuresBefore=%d, want 0 after run-now reset", payload.ConsecutiveFailuresBefore)
		}
	})
	t.Run("scheduler confirmation first then run-now reads zero", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=1 WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		store := schedulerStoreFixture(t)
		defer store.db.Close()
		source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC(), 4)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("scheduler claim tasks=%d err=%v", len(tasks), err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		// 阈值已凑够（thresholdFailure 且不再待确认）→ 确认处罚并归零。
		if err := source.CompleteScheduled(context.Background(), payload, w52ScheduledResult(string(RunCompleted), true, false, false, false, 40)); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.QueryRow(`SELECT consecutive_failures FROM model_quality_schedules WHERE id='sch'`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("confirmed penalty must reset count to 0: count=%d err=%v", count, err)
		}
		runner := &fakeRunNowRunner{runID: "run-ok", onStarted: true, resultData: w53EligibleResultData()}
		service := w53NewRunNowService(t, db, "gateway-1", 0, runner, modelcheckactive.NewRegistry())
		var captured ScheduleRunNowSnapshot
		captureBuild(t, service, &captured)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		if captured.ConsecutiveFailuresBefore != 0 {
			t.Fatalf("snapshot ConsecutiveFailuresBefore=%d, want 0 after scheduler reset", captured.ConsecutiveFailuresBefore)
		}
		wbWaitUntil(t, 3*time.Second, func() bool {
			var status string
			return db.QueryRow(`SELECT last_run_status FROM model_quality_schedules WHERE id='sch'`).Scan(&status) == nil && status == "completed"
		}, "run-now must settle before test end")
	})
}

// ---------------------------------------------------------------------------
// 4. 完成回写清锁与租约属主围栏。
// ---------------------------------------------------------------------------

func TestW53RunNowCompletionClearsLeaseAndFencesForeignOwner(t *testing.T) {
	t.Run("completion clears lease", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		block := make(chan struct{})
		runner := &fakeRunNowRunner{runID: "run-clr", onStarted: true, block: block}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		w53WaitLeaseOwner(t, db, "sch", "#runnow-")
		close(block)
		wbWaitUntil(t, 3*time.Second, func() bool {
			var status string
			return db.QueryRow(`SELECT last_run_status FROM model_quality_schedules WHERE id='sch'`).Scan(&status) == nil && status == "completed"
		}, "run-now must settle")
		owner, until := w53ScheduleLease(t, db, "sch")
		if owner != "" || until != "" {
			t.Fatalf("completion must clear lease_owner/lease_until, got owner=%q until=%q", owner, until)
		}
	})
	t.Run("foreign owner fence keeps takeover lease", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		block := make(chan struct{})
		runner := &fakeRunNowRunner{runID: "run-fence", onStarted: true, block: block}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		w53WaitLeaseOwner(t, db, "sch", "#runnow-")
		_, claimUntil := w53ScheduleLease(t, db, "sch")
		// 运行期间租约被他人接管：回写与属主释放都必须 0 行。
		if _, err := db.Exec(`UPDATE model_quality_schedules SET lease_owner='gateway-2#claim-x' WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		close(block)
		w53WaitSettled(t, service, "acct")
		owner, until := w53ScheduleLease(t, db, "sch")
		if owner != "gateway-2#claim-x" || until != claimUntil {
			t.Fatalf("foreign lease must stay untouched, owner=%q until=%q (claim %q)", owner, until, claimUntil)
		}
		var runID, status string
		if err := db.QueryRow(`SELECT COALESCE(last_run_id,''),COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&runID, &status); err != nil || runID != "" || status != "" {
			t.Fatalf("fenced completion must not write back, runID=%q status=%q err=%v", runID, status, err)
		}
	})
}

// ---------------------------------------------------------------------------
// 5. 领取之后三种归宿的清理义务：0 行 / 语句出错 / TryStart 失败。
// ---------------------------------------------------------------------------

// w53LockScheduleRow 在独立事务里锁住计划行（SELECT ... FOR UPDATE），返回
// 提交/回滚入口，用于在受理的预读与原子领取之间精确插窗。
func w53LockScheduleRow(t *testing.T, db *sql.DB, scheduleID string) (*sql.Tx, func()) {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := tx.QueryRow(`SELECT id FROM model_quality_schedules WHERE id=? FOR UPDATE`, scheduleID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return tx, func() { _ = tx.Commit() }
}

// w53RunNowAsync 异步发起一次受理并收集结果。
func w53RunNowAsync(service *ScheduleRunNowService, systemID, scheduleID, requestID string) (*ScheduleRunNowOutcome, *error, chan struct{}) {
	done := make(chan struct{})
	var outcome ScheduleRunNowOutcome
	var runErr error
	go func() {
		defer close(done)
		result, err := service.RunNow(context.Background(), systemID, scheduleID, nil, requestID)
		outcome, runErr = result, err
	}()
	return &outcome, &runErr, done
}

func TestW53RunNowClaimRacedToZeroRowsClearsInflight(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-x", onStarted: true, block: block}
	service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
	tx, commit := w53LockScheduleRow(t, db, "sch")
	outcomePtr, errPtr, done := w53RunNowAsync(service, "sys", "sch", "")
	wbWaitUntil(t, 2*time.Second, func() bool { return w53InflightHas(service, "sch") }, "acceptance must mark inflight before the fenced claim")
	// 领取被行锁挡住期间，另一执行方在同一事务内取走租约并提交：领取谓词
	// （租约空闲）失效 → 0 行。
	future := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE model_quality_schedules SET lease_owner='gateway-2#claim-x',lease_until=? WHERE id='sch'`, future); err != nil {
		t.Fatal(err)
	}
	commit()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("run-now did not return after the fenced claim")
	}
	if *errPtr != nil {
		t.Fatalf("zero-row claim must not error: %v", *errPtr)
	}
	outcome := *outcomePtr
	if outcome.Accepted || outcome.Status != ScheduleRunNowAlreadyRunning || outcome.Message != "该计划的定时检查正在执行" {
		t.Fatalf("outcome=%+v, want scheduled-check busy message after 0-row claim", outcome)
	}
	if w53InflightHas(service, "sch") {
		t.Fatal("inflight must be cleared after the 0-row claim")
	}
	// 他人租约让位后可再次受理（不被残留在途拦截）。
	if _, err := db.Exec(`UPDATE model_quality_schedules SET lease_owner=NULL,lease_until=NULL WHERE id='sch'`); err != nil {
		t.Fatal(err)
	}
	retry, err := service.RunNow(context.Background(), "sys", "sch", nil, "req-retry")
	if err != nil || !retry.Accepted {
		t.Fatalf("retry outcome=%+v err=%v", retry, err)
	}
	close(block)
	w53WaitSettled(t, service, "acct")
}

func TestW53RunNowClaimStatementErrorClearsInflight(t *testing.T) {
	db, fp := w14mFailDB(t, wbRunNowBusinessDDL())
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	runner := &fakeRunNowRunner{runID: "run-x", onStarted: true}
	service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
	fp.arm("UPDATE model_quality_schedules mqs SET lease_owner")
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	fp.disarm()
	if err == nil {
		t.Fatalf("acquire statement error must propagate, outcome=%+v", outcome)
	}
	if outcome.Accepted {
		t.Fatalf("failed claim must not accept: %+v", outcome)
	}
	if w53InflightHas(service, "sch") {
		t.Fatal("inflight must be cleared after the claim statement error")
	}
	// 失败释放按本次 token 围栏，不落任何租约；恢复后可再次受理。
	retry, err := service.RunNow(context.Background(), "sys", "sch", nil, "req-retry")
	if err != nil || !retry.Accepted {
		t.Fatalf("retry outcome=%+v err=%v", retry, err)
	}
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		return db.QueryRow(`SELECT last_run_status FROM model_quality_schedules WHERE id='sch'`).Scan(&status) == nil && status == "completed"
	}, "retry run must settle")
	if owner, until := w53ScheduleLease(t, db, "sch"); owner != "" || until != "" {
		t.Fatalf("settled retry must clear the lease, owner=%q until=%q", owner, until)
	}
}

func TestW53RunNowTryStartFailureReleasesLease(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-x", onStarted: true, block: block}
	service, registry := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
	_, commit := w53LockScheduleRow(t, db, "sch")
	outcomePtr, errPtr, done := w53RunNowAsync(service, "sys", "sch", "")
	wbWaitUntil(t, 2*time.Second, func() bool { return w53InflightHas(service, "sch") }, "acceptance must mark inflight before the fenced claim")
	// 领取被行锁挡住期间，手动执行占住 Active 槽：领取成功后 TryStart 失败。
	targetKey := scheduleRunNowTargetKey("acct")
	manualHandle, acquired, _ := registry.TryStart(context.Background(), targetKey, modelcheckactive.Summary{TargetID: "acct"})
	if !acquired {
		t.Fatal("manual target slot must be acquirable while the claim is blocked")
	}
	commit()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("run-now did not return after the fenced claim")
	}
	if *errPtr != nil {
		t.Fatalf("trystart failure must not error: %v", *errPtr)
	}
	outcome := *outcomePtr
	if outcome.Accepted || outcome.Status != ScheduleRunNowAlreadyRunning || outcome.Message != "该账户正在执行模型检测" || outcome.Active == nil {
		t.Fatalf("outcome=%+v, want already_running with the active summary", outcome)
	}
	if w53InflightHas(service, "sch") {
		t.Fatal("inflight must be cleared after the trystart failure")
	}
	owner, until := w53ScheduleLease(t, db, "sch")
	if owner != "" || until != "" {
		t.Fatalf("trystart failure must release the lease, owner=%q until=%q", owner, until)
	}
	// 手动执行退出（Finish 释放槽位；Stop 只发取消信号不释放）后可再次受理。
	manualHandle.Finish()
	retry, err := service.RunNow(context.Background(), "sys", "sch", nil, "req-retry")
	if err != nil || !retry.Accepted {
		t.Fatalf("retry outcome=%+v err=%v", retry, err)
	}
	close(block)
	w53WaitSettled(t, service, "acct")
}

// ---------------------------------------------------------------------------
// 6. revision 漂移与执行期删除：回写跳过、租约按属主围栏释放。
// ---------------------------------------------------------------------------

func TestW53RunNowRevisionDriftAndRowDeleted(t *testing.T) {
	t.Run("revision drift skips completion and releases lease", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		block := make(chan struct{})
		runner := &fakeRunNowRunner{runID: "run-drift", onStarted: true, block: block}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		w53WaitLeaseOwner(t, db, "sch", "#runnow-")
		if _, err := db.Exec(`UPDATE model_quality_schedules SET revision=revision+1 WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		close(block)
		w53WaitSettled(t, service, "acct")
		var runID, status string
		if err := db.QueryRow(`SELECT COALESCE(last_run_id,''),COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&runID, &status); err != nil || runID != "" || status != "" {
			t.Fatalf("drifted completion must be skipped, runID=%q status=%q err=%v", runID, status, err)
		}
		// 漂移不阻断属主围栏释放（释放不带 revision 谓词）。
		if owner, until := w53ScheduleLease(t, db, "sch"); owner != "" || until != "" {
			t.Fatalf("drift must still release the lease, owner=%q until=%q", owner, until)
		}
	})
	t.Run("row deletion skips completion", func(t *testing.T) {
		db := wbRunNowBusinessFixture(t)
		wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
		wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
		block := make(chan struct{})
		runner := &fakeRunNowRunner{runID: "run-del", onStarted: true, block: block}
		service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
		outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
		if err != nil || !outcome.Accepted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
		w53WaitLeaseOwner(t, db, "sch", "#runnow-")
		if _, err := db.Exec(`DELETE FROM model_quality_schedules WHERE id='sch'`); err != nil {
			t.Fatal(err)
		}
		close(block)
		w53WaitSettled(t, service, "acct")
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM model_quality_schedules WHERE id='sch'`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("deleted row must stay deleted, count=%d err=%v", count, err)
		}
	})
}

// ---------------------------------------------------------------------------
// 7. 执行期续租三臂（短租约 9s：节拍 3s，单次调用超时 min(5s, 1.5s)=1.5s）。
// ---------------------------------------------------------------------------

const w53ShortLease = 9 * time.Second

func TestW53RunNowRenewalExtendsLeaseUntil(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-renew", onStarted: true, block: block}
	service := w53NewRunNowService(t, db, "gateway-1", w53ShortLease, runner, modelcheckactive.NewRegistry())
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	claimUntil := w53WaitLeaseOwner(t, db, "sch", "#runnow-")
	claimAt, err := time.Parse(time.RFC3339Nano, claimUntil)
	if err != nil {
		t.Fatal(err)
	}
	// 下一拍续租（lease/3=3s）把到期值推进到续租时刻+9s。
	wbWaitUntil(t, 8*time.Second, func() bool {
		_, until := w53ScheduleLease(t, db, "sch")
		parsed, parseErr := time.Parse(time.RFC3339Nano, until)
		return parseErr == nil && parsed.After(claimAt.Add(time.Second))
	}, "renewal must advance lease_until beyond the claim window")
	close(block)
	w53WaitSettled(t, service, "acct")
	if owner, _ := w53ScheduleLease(t, db, "sch"); owner != "" {
		t.Fatalf("completion must clear the renewed lease, owner=%q", owner)
	}
}

func TestW53RunNowRenewalLosesTakeoverLease(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-lost", onStarted: true, block: block}
	service := w53NewRunNowService(t, db, "gateway-1", w53ShortLease, runner, modelcheckactive.NewRegistry())
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	claimUntil := w53WaitLeaseOwner(t, db, "sch", "#runnow-")
	if _, err := db.Exec(`UPDATE model_quality_schedules SET lease_owner='gateway-2#claim-x' WHERE id='sch'`); err != nil {
		t.Fatal(err)
	}
	// 等待下一拍续租（+3s 节拍）以 ErrLeaseLost 取消 run，留裕量后再放行。
	time.Sleep(5 * time.Second)
	close(block)
	w53WaitSettled(t, service, "acct")
	owner, until := w53ScheduleLease(t, db, "sch")
	if owner != "gateway-2#claim-x" {
		t.Fatalf("takeover lease must survive, owner=%q", owner)
	}
	if until != claimUntil {
		t.Fatalf("lease_until=%s must stay at the claim window %s (lost lease must not extend)", until, claimUntil)
	}
	var runID, status string
	if err := db.QueryRow(`SELECT COALESCE(last_run_id,''),COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&runID, &status); err != nil || runID != "" || status != "" {
		t.Fatalf("lost-lease completion must be fenced, runID=%q status=%q err=%v", runID, status, err)
	}
}

func TestW53RunNowRenewalDatabaseFailureStillSettles(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-db", onStarted: true, block: block}
	service := w53NewRunNowService(t, db, "gateway-1", w53ShortLease, runner, modelcheckactive.NewRegistry())
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	w53WaitLeaseOwner(t, db, "sch", "#runnow-")
	// 另一事务锁住计划行：下一拍续租 UPDATE 等到调用超时（1.5s）后以
	// LeaseRenewalError 取消 run；随后回滚事务并放行 run 结算。
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := tx.QueryRow(`SELECT id FROM model_quality_schedules WHERE id='sch' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	close(block)
	w53WaitSettled(t, service, "acct")
	// 租约仍在期（续租失败但未易主）：回写应为 1 行并清锁。
	owner, until := w53ScheduleLease(t, db, "sch")
	if owner != "" || until != "" {
		t.Fatalf("completion must settle and clear the lease, owner=%q until=%q", owner, until)
	}
	var status string
	if err := db.QueryRow(`SELECT COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&status); err != nil || status == "" {
		t.Fatalf("completion must write back after renewal failure, status=%q err=%v", status, err)
	}
}

// ---------------------------------------------------------------------------
// 8. 构建失败与 panic：都按 failed + unchanged 结算（计数保持进入前值）并清空租约。
// ---------------------------------------------------------------------------

type w53PanicRunner struct{}

func (w53PanicRunner) Run(context.Context, RunRequest) (RunResult, error) {
	panic("w53 runner boom")
}

func TestW53RunNowBuildFailureSettlesUnchangedAndClearsLease(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	// 进入前计数预置为 1：构建失败按 unchanged 结算，计数必须保持原值而不是
	// 归零或累加。
	if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=1 WHERE id='sch'`); err != nil {
		t.Fatal(err)
	}
	store := wbRunNowJ3bFixture(t)
	runner := &fakeRunNowRunner{runID: "run-never", onStarted: true}
	service, _ := wbNewRunNowService(t, db, store, runner)
	service.Build = func(context.Context, ScheduleRunNowSnapshot) (RunRequest, error) {
		return RunRequest{}, errors.New("目标解析失败")
	}
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		return db.QueryRow(`SELECT COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&status) == nil && status == "failed"
	}, "build failure must settle as failed")
	var runID string
	if err := db.QueryRow(`SELECT COALESCE(last_run_id,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&runID); err != nil || runID == "" {
		t.Fatalf("build failure must point last_run_id at a queryable record: %q err=%v", runID, err)
	}
	if owner, until := w53ScheduleLease(t, db, "sch"); owner != "" || until != "" {
		t.Fatalf("build failure settlement must clear the lease, owner=%q until=%q", owner, until)
	}
	var count int
	if err := db.QueryRow(`SELECT consecutive_failures FROM model_quality_schedules WHERE id='sch'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("build failure must keep the frozen count unchanged: count=%d err=%v", count, err)
	}
}

func TestW53RunNowPanicRunnerSettlesFailedAndClearsLease(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	if _, err := db.Exec(`UPDATE model_quality_schedules SET consecutive_failures=1 WHERE id='sch'`); err != nil {
		t.Fatal(err)
	}
	service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), w53PanicRunner{})
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	// panic 由 safego 恢复后仍走 settle（设计 §7.1「异常归宿」）：按 failed 结算、
	// 计数保持进入前值、不写 run 终态（last_run_id 为空）、已启用计划推进
	// next_run_at，租约由完成回写清空。
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		if err := db.QueryRow(`SELECT COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&status); err != nil {
			return false
		}
		owner, _ := w53ScheduleLease(t, db, "sch")
		return status == "failed" && owner == ""
	}, "panic path must settle as failed and clear the lease")
	var runID, nextRunAt string
	var count int
	if err := db.QueryRow(`SELECT COALESCE(last_run_id,''),consecutive_failures,next_run_at FROM model_quality_schedules WHERE id='sch'`).Scan(&runID, &count, &nextRunAt); err != nil {
		t.Fatal(err)
	}
	if runID != "" {
		t.Fatalf("panic path must not write a run terminal state: last_run_id=%q", runID)
	}
	if count != 1 {
		t.Fatalf("panic path must keep the frozen count unchanged: count=%d", count)
	}
	if next, err := time.Parse(time.RFC3339Nano, nextRunAt); err != nil || !next.After(time.Now().UTC().Add(29*time.Minute)) {
		t.Fatalf("panic settlement must advance next_run_at on an enabled schedule: next_run_at=%s err=%v", nextRunAt, err)
	}
	if w53InflightHas(service, "sch") {
		t.Fatal("panic path must clear the inflight registration")
	}
}

// ---------------------------------------------------------------------------
// 9. 已暂停计划：领取、清锁、executionState=paused、next_run_at 不变。
// ---------------------------------------------------------------------------

func w53QualityManagerFixture(t *testing.T, db *sql.DB) *BusinessQualityManager {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,created_at TEXT,updated_at TEXT,custom_question_ids TEXT)`); err != nil {
		t.Fatal(err)
	}
	manager, err := NewBusinessQualityManager(db)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func w53ExecutionState(t *testing.T, manager *BusinessQualityManager, scheduleID string) string {
	t.Helper()
	list, err := manager.ListSchedules(context.Background(), "sys", 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range list.Items {
		if item.ID == scheduleID {
			return item.ExecutionState
		}
	}
	t.Fatalf("schedule %s missing from the list", scheduleID)
	return ""
}

func TestW53RunNowPausedScheduleLeaseAndState(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	manager := w53QualityManagerFixture(t, db)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	frozen := time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339Nano)
	wbInsertRunNowSchedule(t, db, "sch-paused", "sys", "acct", 0, 45, frozen, "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-p", onStarted: true, block: block}
	service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
	outcome, err := service.RunNow(context.Background(), "sys", "sch-paused", nil, "")
	if err != nil || !outcome.Accepted {
		t.Fatalf("paused schedule run-now outcome=%+v err=%v", outcome, err)
	}
	w53WaitLeaseOwner(t, db, "sch-paused", "#runnow-")
	if state := w53ExecutionState(t, manager, "sch-paused"); state != "paused" {
		t.Fatalf("paused schedule in-flight state=%q, want paused", state)
	}
	dup, err := service.RunNow(context.Background(), "sys", "sch-paused", nil, "req-dup")
	if err != nil || dup.Accepted || dup.Status != ScheduleRunNowAlreadyRunning || dup.Message != "该计划立即执行正在运行中" {
		t.Fatalf("duplicate outcome=%+v err=%v, want run-now busy message", dup, err)
	}
	close(block)
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		return db.QueryRow(`SELECT COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch-paused'`).Scan(&status) == nil && status == "completed"
	}, "paused schedule completion must be written")
	if owner, until := w53ScheduleLease(t, db, "sch-paused"); owner != "" || until != "" {
		t.Fatalf("paused completion must clear the lease, owner=%q until=%q", owner, until)
	}
	var nextRunAt string
	if err := db.QueryRow(`SELECT next_run_at FROM model_quality_schedules WHERE id='sch-paused'`).Scan(&nextRunAt); err != nil || nextRunAt != frozen {
		t.Fatalf("paused schedule next_run_at=%s must stay %s", nextRunAt, frozen)
	}
	if state := w53ExecutionState(t, manager, "sch-paused"); state != "paused" {
		t.Fatalf("paused schedule post-settlement state=%q, want paused", state)
	}
}

// ---------------------------------------------------------------------------
// 10. 已启用计划 executionState 与幂等重放。
// ---------------------------------------------------------------------------

func TestW53RunNowExecutionStateRunningAndIdempotentReplay(t *testing.T) {
	db := wbRunNowBusinessFixture(t)
	manager := w53QualityManagerFixture(t, db)
	wbInsertRunNowAccount(t, db, "acct", "sys", "active", 4)
	wbInsertRunNowSchedule(t, db, "sch", "sys", "acct", 1, 30, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "")
	block := make(chan struct{})
	runner := &fakeRunNowRunner{runID: "run-state", onStarted: false, block: block}
	service, _ := wbNewRunNowService(t, db, wbRunNowJ3bFixture(t), runner)
	outcome, err := service.RunNow(context.Background(), "sys", "sch", nil, "req-idem")
	if err != nil || !outcome.Accepted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	w53WaitLeaseOwner(t, db, "sch", "#runnow-")
	if state := w53ExecutionState(t, manager, "sch"); state != "running" {
		t.Fatalf("enabled schedule in-flight state=%q, want running", state)
	}
	claimOwner, claimUntil := w53ScheduleLease(t, db, "sch")
	// 同 (scheduleId, requestId) 幂等重放：返回缓存结果，不二次领取。
	replay, err := service.RunNow(context.Background(), "sys", "sch", nil, "req-idem")
	if err != nil || !replay.Accepted || replay.Status != ScheduleRunNowStarted {
		t.Fatalf("replay outcome=%+v err=%v", replay, err)
	}
	if runner.Len() != 0 {
		t.Fatalf("blocked runner must not have been invoked twice: %d", runner.Len())
	}
	if owner, until := w53ScheduleLease(t, db, "sch"); owner != claimOwner || until != claimUntil {
		t.Fatalf("replay must not re-claim the lease, owner=%q until=%q (claim %q/%q)", owner, until, claimOwner, claimUntil)
	}
	close(block)
	wbWaitUntil(t, 3*time.Second, func() bool {
		var status string
		return db.QueryRow(`SELECT COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`).Scan(&status) == nil && status == "completed"
	}, "run-now must settle before assertions")
	if owner, _ := w53ScheduleLease(t, db, "sch"); owner != "" {
		t.Fatalf("settlement must clear the lease, owner=%q", owner)
	}
	if state := w53ExecutionState(t, manager, "sch"); state != "enabled" {
		t.Fatalf("enabled schedule post-settlement state=%q, want enabled", state)
	}
}
