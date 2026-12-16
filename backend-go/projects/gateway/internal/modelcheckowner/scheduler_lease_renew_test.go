package modelcheckowner

// scheduler_lease_renew_test.go 覆盖执行期租约续租的 PG 语义（2026-12-16
// 裁决）：成功续租推进到期值并更新 token、过期/易主/代次漂移返回
// ErrLeaseLost、数据库错误保留原始错误、释放上界取续租 token 最大值。
// 默认 SKIP，JUHE_AI_TEST_EXTERNAL=1 时真实执行。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func scheduledRenewFixture(t *testing.T, claimAt time.Time) (*sql.DB, *BusinessSchedulerSource, ScheduleTask) {
	t.Helper()
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL())...)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',4,NULL,NULL,'active',NULL)`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES ('sch',3,'sys','acct','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'',NULL)`), claimAt.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	source := &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "gateway-1", Lease: 6 * time.Minute}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, claimAt, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim tasks=%+v err=%v", tasks, err)
	}
	return db, source, tasks[0]
}

func TestBusinessSchedulerRenewLeaseExtendsScheduledWindow(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 123456789, time.UTC)
	db, source, task := scheduledRenewFixture(t, claimAt)
	renewAt := claimAt.Add(2 * time.Minute)
	expiresAt, err := source.RenewLease(context.Background(), task, 6*time.Minute, renewAt)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	want := renewAt.Add(6 * time.Minute)
	if !expiresAt.Equal(want) {
		t.Fatalf("expiresAt=%s, want %s", expiresAt, want)
	}
	_, leaseUntil, _ := readScheduleLeaseText(t, db, "sch")
	parsed, err := time.Parse(time.RFC3339Nano, leaseUntil)
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Equal(want) {
		t.Fatalf("lease_until=%s, want %s", leaseUntil, want.Format(time.RFC3339Nano))
	}
	// 释放上界由续租 token 抬到最新到期值：用 claim 时的旧上界也必须清掉
	// 本次执行自己的续租租约。
	if err := source.ReleaseLease(context.Background(), task, claimAt.Add(6*time.Minute)); err != nil {
		t.Fatalf("release: %v", err)
	}
	owner, leaseUntil, _ := readScheduleLeaseText(t, db, "sch")
	if owner != "" || leaseUntil != "" {
		t.Fatalf("renewed lease not released: owner=%q lease_until=%q", owner, leaseUntil)
	}
}

func TestBusinessSchedulerRenewLeaseLosesExpiredWindow(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_, source, task := scheduledRenewFixture(t, claimAt)
	// 到期时刻本身不再满足 lease_until>now 的严格窗口。
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(6*time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want ErrLeaseLost at the exact lease boundary", err)
	}
}

// TestBusinessSchedulerRenewLeaseComparesTimestampsNotText pins the
// ::timestamptz cast: the lease is stored as a whole-second RFC3339 string
// ("...00Z") while now carries a fraction ("...00.5Z"). A text comparison
// orders 'Z' after '.' and would wrongly keep the expired lease valid; the
// timestamp comparison must report ErrLeaseLost.
func TestBusinessSchedulerRenewLeaseComparesTimestampsNotText(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_, source, task := scheduledRenewFixture(t, claimAt)
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(6*time.Minute+500*time.Millisecond)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want ErrLeaseLost 500ms after the whole-second expiry", err)
	}
}

// TestBusinessSchedulerCompleteScheduledRejectsExpiredLeaseWithFractionalNow
// pins the same ::timestamptz cast on the completion fence. claimAt is a whole
// second, so the claimed lease ends at "...00Z"; completion is evaluated at
// claimAt+6m+500ms ("...00.5Z"). The old text predicate sorted 'Z' after '.'
// and would accept the expired completion; the timestamp comparison must
// return stale without touching the row.
func TestBusinessSchedulerCompleteScheduledRejectsExpiredLeaseWithFractionalNow(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	db, source, task := scheduledRenewFixture(t, claimAt)
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	beforeOwner, _, beforeNext := readScheduleLeaseText(t, db, "sch")
	completedAt := claimAt.Add(6*time.Minute + 500*time.Millisecond)
	err := source.completeScheduledAt(context.Background(), payload, RunResult{RunID: "run-new", Status: "completed"}, completedAt)
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("err=%v, want stale completion after the whole-second lease expired", err)
	}
	afterOwner, _, afterNext := readScheduleLeaseText(t, db, "sch")
	if afterOwner != beforeOwner || afterNext != beforeNext {
		t.Fatalf("stale completion mutated the schedule: owner %q -> %q, next_run_at %q -> %q", beforeOwner, afterOwner, beforeNext, afterNext)
	}
}

func TestBusinessSchedulerRenewLeaseLosesChangedOwner(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 250000000, time.UTC)
	db, source, task := scheduledRenewFixture(t, claimAt)
	if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner='gateway-2' WHERE id='sch'`)); err != nil {
		t.Fatal(err)
	}
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want ErrLeaseLost after owner takeover", err)
	}
}

func TestBusinessSchedulerRenewLeasePreservesDatabaseError(t *testing.T) {
	claimAt := time.Date(2030, 1, 1, 0, 0, 0, 750000000, time.UTC)
	db, source, task := scheduledRenewFixture(t, claimAt)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(time.Minute))
	if err == nil || errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want the raw database error rather than ErrLeaseLost", err)
	}
}

func recoveryRenewFixture(t *testing.T, claimAt time.Time) (*sql.DB, *BusinessSchedulerSource, ScheduleTask) {
	t.Helper()
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,profile TEXT,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,custom_question_ids TEXT)`,
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT,config_source TEXT,last_recovery_run_id TEXT,cleared_at TEXT)`)...)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',8,NULL,NULL,'quality_isolated',NULL)`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements (account_id,system_account_id,enforcement_id,generation,state,action,recovery_model,account_config_revision,policy_revision,config_source_id,profile,penalty_threshold,recovery_interval_minutes,recovery_due_at,recovery_lease_owner,recovery_lease_until,updated_at,config_source) VALUES ('acct','sys','enf',2,'active','quality_isolate','gpt-5.6-sol',8,7,'','full',71,15,?,NULL,NULL,'','policy')`), claimAt.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	source := &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "gateway-1", Lease: 6 * time.Minute}
	tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, claimAt, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim tasks=%+v err=%v", tasks, err)
	}
	return db, source, tasks[0]
}

func TestBusinessSchedulerRenewRecoveryLeaseAndFences(t *testing.T) {
	claimAt := time.Date(2030, 2, 1, 0, 0, 0, 125000000, time.UTC)
	db, source, task := recoveryRenewFixture(t, claimAt)
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(payload.OwnerID, "gateway-1#claim-") {
		t.Fatalf("recovery claim token=%q", payload.OwnerID)
	}
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(time.Minute)); err != nil {
		t.Fatalf("renew recovery: %v", err)
	}
	var leaseUntil string
	if err := db.QueryRow(j3bQ(`SELECT recovery_lease_until FROM account_quality_enforcements WHERE account_id='acct'`)).Scan(&leaseUntil); err != nil {
		t.Fatal(err)
	}
	parsed, err := time.Parse(time.RFC3339Nano, leaseUntil)
	if err != nil {
		t.Fatal(err)
	}
	if want := claimAt.Add(7 * time.Minute); !parsed.Equal(want) {
		t.Fatalf("recovery lease_until=%s, want %s", leaseUntil, want.Format(time.RFC3339Nano))
	}
	// owner 漂移：续租不得跨属主。
	if _, err := db.Exec(j3bQ(`UPDATE account_quality_enforcements SET recovery_lease_owner='gateway-2' WHERE account_id='acct'`)); err != nil {
		t.Fatal(err)
	}
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(2*time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want ErrLeaseLost after recovery owner takeover", err)
	}
	// generation 漂移：新代次已重领，旧代次续租必须失败（恢复 claim token
	// 使属主匹配，隔离出 generation 谓词的独立拦截）。
	if _, err := db.Exec(j3bQ(`UPDATE account_quality_enforcements SET recovery_lease_owner=?,generation=generation+1 WHERE account_id='acct'`), payload.OwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.RenewLease(context.Background(), task, 6*time.Minute, claimAt.Add(2*time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("err=%v, want ErrLeaseLost after generation drift", err)
	}
}
