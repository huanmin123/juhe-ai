package modelcheckowner

// owner_lease_release_test.go 覆盖题库感知逐行租约的 claim 冻结（T2）与属主
// 围栏释放（T11/T12，2026-12-07 第二次裁决）。PG 用例走包内 pgtestkit 夹具
// （默认 SKIP，JUHE_AI_TEST_EXTERNAL=1 真实执行）。释放链的 claim 必须用
// 真实时钟：释放上界=执行开始时刻+payload 冻结租约，与 claim 写入的
// lease_until 同处真实时间轴谓词才成立——夹具 2030 冻结时刻会让 lease_until
// 永远晚于上界，谓词恒假（设计明确提示）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// leaseReleaseCompletedRunner 是结算路径用的即时完成 runner（不阻塞）。
type leaseReleaseCompletedRunner struct {
	runID string
}

func (r leaseReleaseCompletedRunner) Run(_ context.Context, _ RunRequest) (RunResult, error) {
	return RunResult{RunID: r.runID, Status: string(RunCompleted)}, nil
}

// leaseReleaseSpy 包装被测释放端口，记录调用次数（结算成功不得触发释放）。
type leaseReleaseSpy struct {
	mu    sync.Mutex
	calls int
	inner SchedulerLeaseReleaser
}

func (s *leaseReleaseSpy) ReleaseLease(ctx context.Context, task ScheduleTask, expectedLeaseUntil time.Time) error {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if s.inner != nil {
		return s.inner.ReleaseLease(ctx, task, expectedLeaseUntil)
	}
	return nil
}

func (s *leaseReleaseSpy) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// readScheduleLeaseText 读回 schedule 行的属主、租约与 next_run_at 原文。
func readScheduleLeaseText(t *testing.T, db *sql.DB, id string) (owner, leaseUntil, nextRun string) {
	t.Helper()
	if err := db.QueryRow(j3bQ(`SELECT COALESCE(lease_owner,''),COALESCE(lease_until,''),COALESCE(next_run_at,'') FROM model_quality_schedules WHERE id=?`), id).Scan(&owner, &leaseUntil, &nextRun); err != nil {
		t.Fatal(err)
	}
	return owner, leaseUntil, nextRun
}

// TestBusinessSchedulerClaimsQuizAwareLeasePerRow 钉死计划链逐行租约（T2）：
// 同批混合题库行（3 题）与无题库行，lease_until 偏移分别为
// LeaseForQuestions(3)=4074s 与默认 360s，payload LeaseSeconds 一致冻结。
func TestBusinessSchedulerClaimsQuizAwareLeasePerRow(t *testing.T) {
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL())...)
	defer db.Close()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"acct-quiz", "acct-plain"} {
		if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES (?,'gpt',4,NULL,NULL,'active',NULL)`), id); err != nil {
			t.Fatal(err)
		}
	}
	past := now.Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES ('sch-quiz',3,'sys','acct-quiz','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'','["mcq-q1","mcq-q2","mcq-q3"]')`), past); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES ('sch-plain',3,'sys','acct-plain','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'',NULL)`), past); err != nil {
		t.Fatal(err)
	}
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 10)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	bySchedule := map[string]ScheduleTask{}
	for _, task := range tasks {
		var payload ScheduledPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		bySchedule[payload.ScheduleID] = task
		var owner, leaseUntil, _ = readScheduleLeaseText(t, db, payload.ScheduleID)
		parsed, err := time.Parse(time.RFC3339Nano, leaseUntil)
		if err != nil {
			t.Fatal(err)
		}
		if payload.OwnerID != "gateway-1" || owner != "gateway-1" {
			t.Fatalf("owner=%q payload=%q", owner, payload.OwnerID)
		}
		if payload.ScheduleID == "sch-quiz" {
			want := now.Add(source.LeaseForQuestions(3))
			if len(payload.CustomQuestionIds) != 3 {
				t.Fatalf("quiz payload ids=%v, want 3", payload.CustomQuestionIds)
			}
			if payload.LeaseSeconds != 4074 {
				t.Fatalf("quiz row LeaseSeconds=%d, want 4074", payload.LeaseSeconds)
			}
			if !parsed.Equal(want) {
				t.Fatalf("quiz row lease_until=%s, want %s (LeaseForQuestions(3))", leaseUntil, want.Format(time.RFC3339Nano))
			}
			continue
		}
		if payload.ScheduleID == "sch-plain" {
			if len(payload.CustomQuestionIds) != 0 {
				t.Fatalf("plain payload ids=%v, want none", payload.CustomQuestionIds)
			}
			if payload.LeaseSeconds != 360 {
				t.Fatalf("plain row LeaseSeconds=%d, want 360", payload.LeaseSeconds)
			}
			if want := now.Add(360 * time.Second); !parsed.Equal(want) {
				t.Fatalf("plain row lease_until=%s, want %s (default 6m)", leaseUntil, want.Format(time.RFC3339Nano))
			}
			continue
		}
		t.Fatalf("unexpected claimed schedule %q", payload.ScheduleID)
	}
	if len(bySchedule) != 2 {
		t.Fatalf("claimed schedules=%v", bySchedule)
	}
}

// TestBusinessSchedulerClaimsQuizAwareRecoveryLeasePerRow 钉死恢复链逐行
// 租约（T2 恢复同款）：配置题库的恢复行按 LeaseForQuestions(3) 放大，无
// 题库行维持默认 360s，payload LeaseSeconds 同步冻结。
func TestBusinessSchedulerClaimsQuizAwareRecoveryLeasePerRow(t *testing.T) {
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,profile TEXT,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,custom_question_ids TEXT)`,
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT,config_source TEXT)`)...)
	defer db.Close()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute).Format(time.RFC3339Nano)
	// rq-acct：来源 policy 行配置 3 题；pl-acct：系统账户无 policy 行（无题库）。
	for _, seed := range []struct{ id, sys string }{{"rq-acct", "sys-rq"}, {"pl-acct", "sys-pl"}} {
		if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES (?,'gpt',8,NULL,NULL,'quality_isolated',NULL)`), seed.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_policies(system_account_id,revision,profile,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,timeout_penalty_enabled,custom_question_ids) VALUES ('sys-rq',7,'full',1,70,'quality_isolate',15,FALSE,'["mcq-q1","mcq-q2","mcq-q3"]')`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements VALUES ('rq-acct','sys-rq','enf-rq',2,'active','quality_isolate','gpt-5.6-sol',8,7,'','full',71,15,?,NULL,NULL,'','policy')`), past); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements VALUES ('pl-acct','sys-pl','enf-pl',2,'active','quality_isolate','gpt-5.6-sol',8,7,'','full',71,15,?,NULL,NULL,'','policy')`), past); err != nil {
		t.Fatal(err)
	}
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
	tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, now, 10)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	seen := map[string]bool{}
	for _, task := range tasks {
		var payload ScheduledPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		seen[payload.EnforcementID] = true
		var owner, leaseUntil string
		if err := db.QueryRow(j3bQ(`SELECT COALESCE(recovery_lease_owner,''),COALESCE(recovery_lease_until,'') FROM account_quality_enforcements WHERE account_id=?`), payload.TargetID).Scan(&owner, &leaseUntil); err != nil {
			t.Fatal(err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, leaseUntil)
		if err != nil {
			t.Fatal(err)
		}
		if payload.EnforcementID == "enf-rq" {
			if len(payload.CustomQuestionIds) != 3 || payload.LeaseSeconds != 4074 {
				t.Fatalf("quiz recovery ids=%v leaseSeconds=%d, want 3 ids and 4074", payload.CustomQuestionIds, payload.LeaseSeconds)
			}
			if want := now.Add(source.LeaseForQuestions(3)); !parsed.Equal(want) {
				t.Fatalf("quiz recovery lease_until=%s, want %s", leaseUntil, want.Format(time.RFC3339Nano))
			}
			continue
		}
		if payload.EnforcementID == "enf-pl" {
			if len(payload.CustomQuestionIds) != 0 || payload.LeaseSeconds != 360 {
				t.Fatalf("plain recovery ids=%v leaseSeconds=%d, want none and 360", payload.CustomQuestionIds, payload.LeaseSeconds)
			}
			if want := now.Add(360 * time.Second); !parsed.Equal(want) {
				t.Fatalf("plain recovery lease_until=%s, want %s", leaseUntil, want.Format(time.RFC3339Nano))
			}
			continue
		}
		t.Fatalf("unexpected claimed enforcement %q", payload.EnforcementID)
	}
	if !seen["enf-rq"] || !seen["enf-pl"] {
		t.Fatalf("claimed=%v", seen)
	}
}

// TestOwnerFencedReleaseScheduleLease 钉死计划链属主围栏释放（T11）：revision
// 漂移结算失败后清租约且 next_run_at 不变；ctx 取消后清；同属主更晚租约
// 不清（R4）；异属主不清；结算成功不触发释放。
func TestOwnerFencedReleaseScheduleLease(t *testing.T) {
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL())...)
	defer db.Close()
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
	seededNextRun := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	seedSchedule := func() {
		t.Helper()
		if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',4,NULL,NULL,'active',NULL) ON CONFLICT (id) DO NOTHING`)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES ('sch',3,'sys','acct','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'',NULL) ON CONFLICT (id) DO NOTHING`), seededNextRun); err != nil {
			t.Fatal(err)
		}
	}
	claimTask := func(t *testing.T) ScheduleTask {
		t.Helper()
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, time.Now().UTC(), 10)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("claim tasks=%+v err=%v", tasks, err)
		}
		// 与 claim 时刻拉开真实时钟余量，避免 RFC3339Nano 文本比较在亚毫秒
		// 边界上的字典序抖动影响上界谓词。
		time.Sleep(10 * time.Millisecond)
		return tasks[0]
	}
	assertReleased := func(t *testing.T) {
		t.Helper()
		owner, leaseUntil, _ := readScheduleLeaseText(t, db, "sch")
		if owner != "" || leaseUntil != "" {
			t.Fatalf("lease not released: owner=%q lease_until=%q", owner, leaseUntil)
		}
	}
	assertLeaseHeld := func(t *testing.T, wantOwner string) {
		t.Helper()
		owner, leaseUntil, _ := readScheduleLeaseText(t, db, "sch")
		if owner != wantOwner || leaseUntil == "" {
			t.Fatalf("lease unexpectedly released: owner=%q lease_until=%q", owner, leaseUntil)
		}
	}
	newExecutor := func(t *testing.T, release SchedulerLeaseReleaser) *SchedulerRunExecutor {
		t.Helper()
		return &SchedulerRunExecutor{
			Runtime:      leaseReleaseCompletedRunner{runID: "run-release"},
			LeaseRelease: release,
			Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
				return RunRequest{}, nil
			},
			Scheduled: source.CompleteScheduled,
		}
	}

	t.Run("revision漂移结算失败后清租约且next_run_at不变", func(t *testing.T) {
		seedSchedule()
		task := claimTask(t)
		// 结算前计划被编辑：revision 漂移正是要释放的场景（释放谓词不带
		// revision）。
		if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET revision=revision+1 WHERE id='sch'`)); err != nil {
			t.Fatal(err)
		}
		err := newExecutor(t, source).Execute(context.Background(), task)
		if err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("execute err=%v, want stale completion failure", err)
		}
		assertReleased(t)
		if _, _, nextRun := readScheduleLeaseText(t, db, "sch"); nextRun != seededNextRun {
			t.Fatalf("next_run_at=%q, want unchanged %q", nextRun, seededNextRun)
		}
	})

	t.Run("ctx取消结算失败后清租约", func(t *testing.T) {
		task := claimTask(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := newExecutor(t, source).Execute(ctx, task)
		if err == nil {
			t.Fatal("canceled settlement must fail")
		}
		assertReleased(t)
	})

	t.Run("同属主更晚租约不清", func(t *testing.T) {
		task := claimTask(t)
		// 模拟同属主后续重新领取：新租约到期必然晚于本任务预期到期（R4）。
		later := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339Nano)
		if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner='gateway-1',lease_until=? WHERE id='sch'`), later); err != nil {
			t.Fatal(err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		bound := time.Now().UTC().Add(time.Duration(payload.LeaseSeconds) * time.Second)
		if err := source.ReleaseLease(context.Background(), task, bound); err != nil {
			t.Fatalf("release: %v", err)
		}
		assertLeaseHeld(t, "gateway-1")
	})

	t.Run("异属主不清", func(t *testing.T) {
		// 重置上一子测试刻意留下的未来租约，恢复可领取状态。
		if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner=NULL,lease_until=NULL WHERE id='sch'`)); err != nil {
			t.Fatal(err)
		}
		task := claimTask(t)
		expired := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
		if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner='gateway-2',lease_until=? WHERE id='sch'`), expired); err != nil {
			t.Fatal(err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		bound := time.Now().UTC().Add(time.Duration(payload.LeaseSeconds) * time.Second)
		if err := source.ReleaseLease(context.Background(), task, bound); err != nil {
			t.Fatalf("release: %v", err)
		}
		assertLeaseHeld(t, "gateway-2")
	})

	t.Run("结算成功不触发释放", func(t *testing.T) {
		if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner=NULL,lease_until=NULL WHERE id='sch'`)); err != nil {
			t.Fatal(err)
		}
		task := claimTask(t)
		spy := &leaseReleaseSpy{inner: source}
		executor := newExecutor(t, spy)
		if err := executor.Execute(context.Background(), task); err != nil {
			t.Fatalf("settlement must succeed: %v", err)
		}
		if got := spy.callCount(); got != 0 {
			t.Fatalf("release calls=%d, want 0 on successful settlement", got)
		}
		// 结算成功路径由 CompleteScheduled 自身清租约并推进 next_run_at。
		assertReleased(t)
	})
}

// recoveryReleaseFixture 建 T12 族夹具：真实时钟 claim 一个恢复行任务，
// 返回 db/source/种子 recovery_due_at/已领取任务（结算失败释放与围栏用例
// 复用；真实时钟是释放上界谓词成立的前提，见文件头注）。
func recoveryReleaseFixture(t *testing.T) (*sql.DB, *BusinessSchedulerSource, string, ScheduleTask) {
	t.Helper()
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,profile TEXT,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,custom_question_ids TEXT)`,
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT,config_source TEXT)`)...)
	t.Cleanup(func() { _ = db.Close() })
	source := &BusinessSchedulerSource{Business: db, Store: schedulerStoreFixture(t), OwnerID: "gateway-1"}
	seededDue := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('rq-acct','gpt',8,NULL,NULL,'quality_isolated',NULL)`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements VALUES ('rq-acct','sys','enf',2,'active','quality_isolate','gpt-5.6-sol',8,7,'','full',71,15,?,NULL,NULL,'','policy')`), seededDue); err != nil {
		t.Fatal(err)
	}
	tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, time.Now().UTC(), 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim tasks=%+v err=%v", tasks, err)
	}
	time.Sleep(10 * time.Millisecond)
	return db, source, seededDue, tasks[0]
}

// TestOwnerFencedReleaseRecoveryLease 钉死恢复链属主围栏释放（T12）：恢复
// 结算报错后清恢复租约，recovery_due_at 不变。
func TestOwnerFencedReleaseRecoveryLease(t *testing.T) {
	db, source, seededDue, task := recoveryReleaseFixture(t)
	executor := &SchedulerRunExecutor{
		Runtime:      leaseReleaseCompletedRunner{runID: "run-recovery-release"},
		LeaseRelease: source,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Recovery: func(context.Context, RecoveryPayload, bool) error {
			return errors.New("recovery CAS rejected by owner/fence")
		},
	}
	if err := executor.Execute(context.Background(), task); err == nil {
		t.Fatal("recovery settlement failure must surface")
	}
	var owner, leaseUntil, dueAt string
	if err := db.QueryRow(j3bQ(`SELECT COALESCE(recovery_lease_owner,''),COALESCE(recovery_lease_until,''),COALESCE(recovery_due_at,'') FROM account_quality_enforcements WHERE account_id='rq-acct'`)).Scan(&owner, &leaseUntil, &dueAt); err != nil {
		t.Fatal(err)
	}
	if owner != "" || leaseUntil != "" {
		t.Fatalf("recovery lease not released: owner=%q lease_until=%q", owner, leaseUntil)
	}
	if dueAt != seededDue {
		t.Fatalf("recovery_due_at=%q, want unchanged %q", dueAt, seededDue)
	}
}

// TestOwnerFencedReleaseRecoveryLeaseFences 钉死恢复行围栏谓词（复审必补 4）：
// 同属主后续重新领取的更晚租约不清（R4）；generation 漂移（新代次已重领）
// 不清——两个谓词各自独立拦截。
func TestOwnerFencedReleaseRecoveryLeaseFences(t *testing.T) {
	db, source, _, task := recoveryReleaseFixture(t)
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	bound := time.Now().UTC().Add(time.Duration(payload.LeaseSeconds) * time.Second)
	readLease := func() (owner, leaseUntil string) {
		t.Helper()
		if err := db.QueryRow(j3bQ(`SELECT COALESCE(recovery_lease_owner,''),COALESCE(recovery_lease_until,'') FROM account_quality_enforcements WHERE account_id='rq-acct'`)).Scan(&owner, &leaseUntil); err != nil {
			t.Fatal(err)
		}
		return owner, leaseUntil
	}
	t.Run("同属主更晚租约不清", func(t *testing.T) {
		later := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339Nano)
		if _, err := db.Exec(j3bQ(`UPDATE account_quality_enforcements SET recovery_lease_until=? WHERE account_id='rq-acct'`), later); err != nil {
			t.Fatal(err)
		}
		if err := source.ReleaseLease(context.Background(), task, bound); err != nil {
			t.Fatalf("release: %v", err)
		}
		owner, leaseUntil := readLease()
		if owner != "gateway-1" || leaseUntil != later {
			t.Fatalf("later same-owner lease was cleared: owner=%q lease_until=%q", owner, leaseUntil)
		}
	})
	t.Run("generation漂移不清", func(t *testing.T) {
		// 新代次已重领：行 generation 推进后本任务 payload 的 generation
		// 谓词不再匹配；租约重置为过去（≤上界）以隔离出 generation 谓词
		// 的独立拦截效果。
		expired := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
		if _, err := db.Exec(j3bQ(`UPDATE account_quality_enforcements SET generation=generation+1,recovery_lease_until=? WHERE account_id='rq-acct'`), expired); err != nil {
			t.Fatal(err)
		}
		if err := source.ReleaseLease(context.Background(), task, bound); err != nil {
			t.Fatalf("release: %v", err)
		}
		owner, leaseUntil := readLease()
		if owner != "gateway-1" || leaseUntil != expired {
			t.Fatalf("drifted-generation lease was cleared: owner=%q lease_until=%q", owner, leaseUntil)
		}
	})
}

// releasePanicSource 实现 SchedulerLifecycle + SchedulerLeaseReleaser：Fail
// 记录 durable 失败 fence，ReleaseLease 记录属主围栏释放（同步发信号，
// 证明批次返回前释放已完成）。
type releasePanicSource struct {
	mu             sync.Mutex
	fails          []string
	releases       int
	releaseStarted chan struct{}
}

func (s *releasePanicSource) Claim(context.Context, SchedulerKind, time.Time, int) ([]ScheduleTask, error) {
	return nil, nil
}

func (s *releasePanicSource) Fail(_ context.Context, task ScheduleTask, _ error) error {
	s.mu.Lock()
	s.fails = append(s.fails, task.ID)
	s.mu.Unlock()
	return nil
}

func (s *releasePanicSource) Complete(context.Context, ScheduleTask) error { return nil }

func (s *releasePanicSource) ReleaseLease(context.Context, ScheduleTask, time.Time) error {
	s.mu.Lock()
	s.releases++
	s.mu.Unlock()
	s.releaseStarted <- struct{}{}
	return nil
}

// TestSchedulerPanicArmReleasesLeaseBeforeBatchReturns 钉死 panic 臂的属主
// 围栏释放（复审必补 1）：任务 panic → durable 失败 fence 与租约释放都在
// 批次返回前完成，释放恰好一次（panic 后正常结算路径不会运行）。
func TestSchedulerPanicArmReleasesLeaseBeforeBatchReturns(t *testing.T) {
	source := &releasePanicSource{releaseStarted: make(chan struct{}, 1)}
	// releaseLeaseBestEffort 只要求 payload 可解析且 LeaseSeconds>0。
	payload, _ := json.Marshal(ScheduledPayload{ScheduleID: "sch-panic", OwnerID: "gateway-1", LeaseSeconds: 360})
	reports := make(chan SchedulerError, 4)
	executeSchedulerBatch(context.Background(), panickingExecutor{}, source, SchedulerScheduled, []ScheduleTask{{ID: "panic-release", Kind: SchedulerScheduled, Payload: payload}}, func(event SchedulerError) {
		reports <- event
	}, 4, nil)
	source.mu.Lock()
	fails, releases := append([]string(nil), source.fails...), source.releases
	source.mu.Unlock()
	if len(fails) != 1 || fails[0] != "panic-release" {
		t.Fatalf("fails=%v, want durable failure fence for the panicking task", fails)
	}
	if releases != 1 {
		t.Fatalf("release calls=%d, want exactly 1 on the panic arm", releases)
	}
	select {
	case <-source.releaseStarted:
	default:
		t.Fatal("lease release had not completed when the batch returned")
	}
	select {
	case event := <-reports:
		if event.Operation != SchedulerErrorExecute || event.Task.ID != "panic-release" {
			t.Fatalf("report=%+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("panic was not reported")
	}
}

// emptyRunFailureRunner 模拟 run 未产生有效运行结果的失败臂（RunID 为空）：
// 构建/领取前失败直接以空结果+错误返回；ClaimInput 失败等路径 run 行已建
// 并标失败但结果仍为空。
type emptyRunFailureRunner struct{}

func (emptyRunFailureRunner) Run(context.Context, RunRequest) (RunResult, error) {
	return RunResult{}, errors.New("claim J3b input failed before any probe")
}

// TestSchedulerExecutorEmptyRunIDKeepsLeaseForNaturalExpiry 钉死 R-2 守卫的
// 回归：run 未产生有效运行结果（RunID 为空）时恢复结算报错（Complete 入参
// 校验拒绝），属主围栏释放不得触发——提前释放会让下一节拍立即重领同一行，
// 形成每秒重试循环；语义是等待租约自然到期重试。
func TestSchedulerExecutorEmptyRunIDKeepsLeaseForNaturalExpiry(t *testing.T) {
	spy := &leaseReleaseSpy{}
	executor := &SchedulerRunExecutor{
		Runtime:      emptyRunFailureRunner{},
		LeaseRelease: spy,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Recovery: func(_ context.Context, input RecoveryPayload, _ bool) error {
			// 模拟 BusinessRecoveryApplier.Complete 的入参校验拒绝（RunID
			// 必填，空 RunID 判输入非法）。
			if input.RunID == "" {
				return errors.New("J3b Business recovery input is invalid")
			}
			return nil
		},
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "7", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 15, LeaseSeconds: 4074})
	err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: payload})
	if err == nil {
		t.Fatal("recovery settlement rejection must surface")
	}
	if got := spy.callCount(); got != 0 {
		t.Fatalf("release calls=%d, want 0 when the run produced no valid result (empty RunID)", got)
	}
}
