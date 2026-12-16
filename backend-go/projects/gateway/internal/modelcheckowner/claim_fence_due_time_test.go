package modelcheckowner

// claim_fence_due_time_test.go 覆盖 T385（claim 级属主 token 围栏：同属主跨
// 租约过期重领后旧任务不能续租/完成/释放新租约）与 T386（到期列 TEXT 值按
// timestamptz 语义比较与排序）的 PG 回归语义。默认 SKIP，
// JUHE_AI_TEST_EXTERNAL=1 时真实执行。

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBusinessSchedulerSameOwnerReclaimFencesOldScheduleTask(t *testing.T) {
	claimAt := time.Date(2030, 1, 3, 0, 0, 0, 0, time.UTC)
	db, source, first := scheduledRenewFixture(t, claimAt)
	var firstPayload ScheduledPayload
	if err := json.Unmarshal(first.Payload, &firstPayload); err != nil {
		t.Fatal(err)
	}
	if first.OwnerID != "gateway-1" || !strings.HasPrefix(firstPayload.OwnerID, "gateway-1#claim-") || firstPayload.OwnerID == "gateway-1" {
		t.Fatalf("task.OwnerID=%q payload.OwnerID=%q", first.OwnerID, firstPayload.OwnerID)
	}

	secondClaimAt := claimAt.Add(6*time.Minute + time.Second)
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, secondClaimAt, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("second claim tasks=%+v err=%v", tasks, err)
	}
	second := tasks[0]
	var secondPayload ScheduledPayload
	if err := json.Unmarshal(second.Payload, &secondPayload); err != nil {
		t.Fatal(err)
	}
	if secondPayload.OwnerID == firstPayload.OwnerID || !strings.HasPrefix(secondPayload.OwnerID, "gateway-1#claim-") {
		t.Fatalf("first token=%q second token=%q", firstPayload.OwnerID, secondPayload.OwnerID)
	}
	rowState := func() (owner, lease, next, lastRun, lastStatus string) {
		t.Helper()
		if err := db.QueryRow(j3bQ(`SELECT COALESCE(lease_owner,''),COALESCE(lease_until,''),COALESCE(next_run_at,''),COALESCE(last_run_id,''),COALESCE(last_run_status,'') FROM model_quality_schedules WHERE id='sch'`)).Scan(&owner, &lease, &next, &lastRun, &lastStatus); err != nil {
			t.Fatal(err)
		}
		return owner, lease, next, lastRun, lastStatus
	}
	owner, lease, next, lastRun, lastStatus := rowState()
	wantLease := secondClaimAt.Add(6 * time.Minute).Format(time.RFC3339Nano)
	if owner != secondPayload.OwnerID || lease != wantLease {
		t.Fatalf("second claim row owner=%q lease=%q, want %q / %q", owner, lease, secondPayload.OwnerID, wantLease)
	}

	if _, err := source.RenewLease(context.Background(), first, 6*time.Minute, secondClaimAt.Add(time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("old task renew err=%v, want ErrLeaseLost", err)
	}
	if err := source.completeScheduledAt(context.Background(), firstPayload, RunResult{RunID: "run-old", Status: "completed"}, secondClaimAt.Add(2*time.Minute)); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("old task completion err=%v, want stale", err)
	}
	// 上界刻意晚于新租约，隔离 claim token 谓词的独立拦截效果。
	if err := source.ReleaseLease(context.Background(), first, secondClaimAt.Add(8*time.Minute)); err != nil {
		t.Fatalf("old task release: %v", err)
	}
	afterOwner, afterLease, afterNext, afterLastRun, afterLastStatus := rowState()
	if afterOwner != owner || afterLease != lease || afterNext != next || afterLastRun != lastRun || afterLastStatus != lastStatus {
		t.Fatalf("old task mutated new lease: before owner=%q lease=%q next=%q run=%q status=%q; after owner=%q lease=%q next=%q run=%q status=%q", owner, lease, next, lastRun, lastStatus, afterOwner, afterLease, afterNext, afterLastRun, afterLastStatus)
	}
	if _, ok := source.leaseTokenExpiry(second); !ok {
		t.Fatal("old task release removed the new claim's in-memory lease token")
	}

	renewed, err := source.RenewLease(context.Background(), second, 6*time.Minute, secondClaimAt.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("new task renew: %v", err)
	}
	if wantRenewed := secondClaimAt.Add(9 * time.Minute); !renewed.Equal(wantRenewed) {
		t.Fatalf("new task renewed=%s, want %s", renewed, wantRenewed)
	}
	if err := source.completeScheduledAt(context.Background(), secondPayload, RunResult{RunID: "run-new", Status: "completed"}, secondClaimAt.Add(4*time.Minute)); err != nil {
		t.Fatalf("new task completion: %v", err)
	}
	finalOwner, finalLease, finalNext, finalRun, finalStatus := rowState()
	if finalOwner != "" || finalLease != "" || finalRun != "run-new" || finalStatus != "completed" {
		t.Fatalf("new task completion owner=%q lease=%q run=%q status=%q", finalOwner, finalLease, finalRun, finalStatus)
	}
	if wantNext := secondClaimAt.Add(4*time.Minute + 60*time.Minute).Format(time.RFC3339Nano); finalNext != wantNext {
		t.Fatalf("next_run_at=%q, want %q", finalNext, wantNext)
	}
}

func TestBusinessSchedulerSameOwnerReclaimFencesOldRecoveryTask(t *testing.T) {
	claimAt := time.Date(2030, 1, 4, 0, 0, 0, 0, time.UTC)
	db, source, first := recoveryRenewFixture(t, claimAt)
	var firstPayload ScheduledPayload
	if err := json.Unmarshal(first.Payload, &firstPayload); err != nil {
		t.Fatal(err)
	}
	if first.OwnerID != "gateway-1" || !strings.HasPrefix(firstPayload.OwnerID, "gateway-1#claim-") || firstPayload.OwnerID == "gateway-1" {
		t.Fatalf("task.OwnerID=%q payload.OwnerID=%q", first.OwnerID, firstPayload.OwnerID)
	}
	firstPolicyRevision, err := strconv.Atoi(firstPayload.PolicyRevision)
	if err != nil {
		t.Fatal(err)
	}

	secondClaimAt := claimAt.Add(6*time.Minute + time.Second)
	tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, secondClaimAt, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("second claim tasks=%+v err=%v", tasks, err)
	}
	second := tasks[0]
	var secondPayload ScheduledPayload
	if err := json.Unmarshal(second.Payload, &secondPayload); err != nil {
		t.Fatal(err)
	}
	if secondPayload.OwnerID == firstPayload.OwnerID || !strings.HasPrefix(secondPayload.OwnerID, "gateway-1#claim-") {
		t.Fatalf("first token=%q second token=%q", firstPayload.OwnerID, secondPayload.OwnerID)
	}
	secondPolicyRevision, err := strconv.Atoi(secondPayload.PolicyRevision)
	if err != nil {
		t.Fatal(err)
	}
	rowState := func() (owner, lease, due, lastRun string) {
		t.Helper()
		if err := db.QueryRow(j3bQ(`SELECT COALESCE(recovery_lease_owner,''),COALESCE(recovery_lease_until,''),COALESCE(recovery_due_at,''),COALESCE(last_recovery_run_id,'') FROM account_quality_enforcements WHERE account_id='acct'`)).Scan(&owner, &lease, &due, &lastRun); err != nil {
			t.Fatal(err)
		}
		return owner, lease, due, lastRun
	}
	owner, lease, due, lastRun := rowState()
	wantLease := secondClaimAt.Add(6 * time.Minute).Format(time.RFC3339Nano)
	if owner != secondPayload.OwnerID || lease != wantLease {
		t.Fatalf("second claim row owner=%q lease=%q, want %q / %q", owner, lease, secondPayload.OwnerID, wantLease)
	}

	if _, err := source.RenewLease(context.Background(), first, 6*time.Minute, secondClaimAt.Add(time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("old task renew err=%v, want ErrLeaseLost", err)
	}
	applier, err := NewBusinessRecoveryApplier(db)
	if err != nil {
		t.Fatal(err)
	}
	oldInput := RecoveryPayload{OwnerID: firstPayload.OwnerID, AccountID: firstPayload.TargetID, EnforcementID: firstPayload.EnforcementID, RunID: "run-old", Generation: firstPayload.Generation, PolicyRevision: firstPolicyRevision, RecoveryIntervalMinutes: 15, CompletedAt: secondClaimAt.Add(2 * time.Minute)}
	if err := applier.Complete(context.Background(), oldInput, false); err != nil {
		t.Fatalf("old task recovery completion must be a no-op, got %v", err)
	}
	// 上界刻意晚于新租约，隔离 claim token 谓词的独立拦截效果。
	if err := source.ReleaseLease(context.Background(), first, secondClaimAt.Add(8*time.Minute)); err != nil {
		t.Fatalf("old task release: %v", err)
	}
	afterOwner, afterLease, afterDue, afterLastRun := rowState()
	if afterOwner != owner || afterLease != lease || afterDue != due || afterLastRun != lastRun {
		t.Fatalf("old task mutated new recovery lease: before owner=%q lease=%q due=%q run=%q; after owner=%q lease=%q due=%q run=%q", owner, lease, due, lastRun, afterOwner, afterLease, afterDue, afterLastRun)
	}
	if _, ok := source.leaseTokenExpiry(second); !ok {
		t.Fatal("old task release removed the new claim's in-memory lease token")
	}

	if _, err := source.RenewLease(context.Background(), second, 6*time.Minute, secondClaimAt.Add(3*time.Minute)); err != nil {
		t.Fatalf("new task renew: %v", err)
	}
	if err := applier.Complete(context.Background(), RecoveryPayload{OwnerID: secondPayload.OwnerID, AccountID: secondPayload.TargetID, EnforcementID: secondPayload.EnforcementID, RunID: "run-new", Generation: secondPayload.Generation, PolicyRevision: secondPolicyRevision, RecoveryIntervalMinutes: 15, CompletedAt: secondClaimAt.Add(4 * time.Minute)}, false); err != nil {
		t.Fatalf("new task recovery completion: %v", err)
	}
	finalOwner, finalLease, finalDue, finalRun := rowState()
	if finalOwner != "" || finalLease != "" || finalRun != "run-new" {
		t.Fatalf("new task completion owner=%q lease=%q run=%q", finalOwner, finalLease, finalRun)
	}
	if wantDue := secondClaimAt.Add(4*time.Minute + 15*time.Minute).Format(time.RFC3339Nano); finalDue != wantDue {
		t.Fatalf("recovery_due_at=%q, want %q", finalDue, wantDue)
	}
}

type dueScheduleSeed struct {
	id, accountID, nextRunAt string
}

func newDueSchedulesSource(t *testing.T, rows []dueScheduleSeed) *BusinessSchedulerSource {
	t.Helper()
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL())...)
	t.Cleanup(func() { _ = db.Close() })
	for _, row := range rows {
		if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES (?,'gpt',4,NULL,NULL,'active',NULL) ON CONFLICT (id) DO NOTHING`), row.accountID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES (?,3,'sys',?,'gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'',NULL)`), row.id, row.accountID, row.nextRunAt); err != nil {
			t.Fatal(err)
		}
	}
	return &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "gateway-1", Lease: 6 * time.Minute}
}

type dueRecoverySeed struct {
	accountID, dueAt string
}

func newDueRecoveriesSource(t *testing.T, rows []dueRecoverySeed) *BusinessSchedulerSource {
	t.Helper()
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,profile TEXT,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,custom_question_ids TEXT)`,
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT,config_source TEXT)`)...)
	t.Cleanup(func() { _ = db.Close() })
	for _, row := range rows {
		if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES (?,'gpt',8,NULL,NULL,'quality_isolated',NULL)`), row.accountID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements VALUES (?,'sys','enf',2,'active','quality_isolate','gpt-5.6-sol',8,7,'','full',71,15,?,NULL,NULL,'','policy')`), row.accountID, row.dueAt); err != nil {
			t.Fatal(err)
		}
	}
	return &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "gateway-1", Lease: 6 * time.Minute}
}

func TestBusinessSchedulerClaimDuePredicateUsesTimestampSemantics(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 500_000_000, time.UTC)
	cases := []struct {
		name  string
		dueAt string
		want  int
	}{
		{name: "整秒到期早于小数秒当前时间", dueAt: "2030-01-01T00:00:00Z", want: 1},
		{name: "带时区偏移的等价时刻", dueAt: "2030-01-01T08:00:00+08:00", want: 1},
		{name: "差一微秒尚未到期", dueAt: "2030-01-01T00:00:00.500001Z", want: 0},
	}
	for _, tt := range cases {
		t.Run("schedule_"+tt.name, func(t *testing.T) {
			source := newDueSchedulesSource(t, []dueScheduleSeed{{id: "sch", accountID: "acct", nextRunAt: tt.dueAt}})
			tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != tt.want {
				t.Fatalf("claimed=%d, want %d", len(tasks), tt.want)
			}
		})
		t.Run("recovery_"+tt.name, func(t *testing.T) {
			source := newDueRecoveriesSource(t, []dueRecoverySeed{{accountID: "acct", dueAt: tt.dueAt}})
			tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, now, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != tt.want {
				t.Fatalf("claimed=%d, want %d", len(tasks), tt.want)
			}
		})
	}
}

func TestBusinessSchedulerClaimOrdersDueRowsByTimestamp(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 1, 0, 0, time.UTC)
	t.Run("schedule", func(t *testing.T) {
		// 文本序会把 ".123Z" 排在 ".12Z" 前（'3' < 'Z'），时间语义必须选
		// 更早的 ".12Z"。
		source := newDueSchedulesSource(t, []dueScheduleSeed{
			{id: "sch-later", accountID: "acct-later", nextRunAt: "2030-01-01T00:00:00.123Z"},
			{id: "sch-earlier", accountID: "acct-earlier", nextRunAt: "2030-01-01T00:00:00.12Z"},
			{id: "sch-third", accountID: "acct-third", nextRunAt: "2030-01-01T00:00:01Z"},
		})
		tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 1)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("tasks=%+v err=%v", tasks, err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ScheduleID != "sch-earlier" {
			t.Fatalf("claimed schedule=%q, want earliest due sch-earlier", payload.ScheduleID)
		}
	})
	t.Run("recovery", func(t *testing.T) {
		source := newDueRecoveriesSource(t, []dueRecoverySeed{
			{accountID: "acct-later", dueAt: "2030-01-01T00:00:00.123Z"},
			{accountID: "acct-earlier", dueAt: "2030-01-01T00:00:00.12Z"},
			{accountID: "acct-third", dueAt: "2030-01-01T00:00:01Z"},
		})
		tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, now, 1)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("tasks=%+v err=%v", tasks, err)
		}
		var payload ScheduledPayload
		if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.TargetID != "acct-earlier" {
			t.Fatalf("claimed recovery=%q, want earliest due acct-earlier", payload.TargetID)
		}
	})
}
