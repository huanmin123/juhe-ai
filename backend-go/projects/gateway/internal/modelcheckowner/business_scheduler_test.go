package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Business 面夹具按 w15b 生产对齐先例落在 juhe_business schema：
// timeout_penalty_enabled 为生产 boolean 列型（SQLite 夹具的 0 对应 FALSE）。

func businessSchedulerAccountsDDL() []string {
	return []string{
		// background_probe_enabled：J3b 两条候选 SQL 的手动模式过滤列（总开关
		// 设计 §3）；NOT NULL DEFAULT 1 对齐生产列型（maintenance 契约 v20）。
		// v27：账户健康检查模型列改 health_check_supported_model_id（指向
		// account_supported_models 支持项的复合外键），旧 health_check_model
		// 列拆除。
		`CREATE TABLE juhe_business.accounts (id TEXT PRIMARY KEY,connection_driver_code TEXT,config_revision INTEGER,deleted_at TEXT,authorization_instance_authorization_id TEXT,status TEXT,health_check_supported_model_id TEXT,background_probe_enabled INTEGER NOT NULL DEFAULT 1)`,
		`ALTER TABLE juhe_business.accounts ADD COLUMN dispatch_revision INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE juhe_business.accounts ADD COLUMN authorization_instance_source_account_id TEXT`,
		`CREATE TABLE juhe_business.account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT)`,
	}
}

// seedSchedulerHealthSupport 为账户写入 gpt-5.6-sol exact 支持项（v27 恢复
// 回落链：recovery_model 缺失时回落 accounts.health_check_supported_model_id
// 指向支持项的 upstream_model）。表名手工限定（j3bTablePattern 不含该表）。
func seedSchedulerHealthSupport(t *testing.T, db *sql.DB, accountID string) {
	t.Helper()
	if _, err := db.Exec(j3bQ(`INSERT INTO juhe_business.account_supported_models (account_id,id,upstream_model,match_mode) VALUES (?,'asm-gpt-5-6-sol','gpt-5.6-sol','exact')`), accountID); err != nil {
		t.Fatal(err)
	}
}

func businessSchedulerSchedulesDDL() string {
	return `CREATE TABLE juhe_business.model_quality_schedules (id TEXT PRIMARY KEY,revision INTEGER,system_account_id TEXT,account_id TEXT,model TEXT,interval_minutes INTEGER,profile TEXT,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,enabled INTEGER,next_run_at TEXT,lease_owner TEXT,lease_until TEXT,last_run_id TEXT,last_run_at TEXT,last_run_status TEXT,updated_at TEXT,custom_question_ids TEXT)`
}

func TestBusinessSchedulerClaimsScheduleAndCompletesWithLease(t *testing.T) {
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT)`)...)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',4,NULL,NULL,'active','asm-gpt-5-6-sol')`)); err != nil {
		t.Fatal(err)
	}
	seedSchedulerHealthSupport(t, db, "acct")
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_schedules VALUES ('sch',3,'sys','acct','gpt-5.6-sol',60,'quick',70,'fallback',15,FALSE,1,?,NULL,NULL,NULL,NULL,NULL,'','["mcq-q1"]')`), now.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
	tasks, err := source.Claim(context.Background(), SchedulerScheduled, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if tasks[0].OwnerID != "gateway-1" || !strings.HasPrefix(payload.OwnerID, "gateway-1#claim-") || payload.OwnerID == "gateway-1" {
		t.Fatalf("task.OwnerID=%q payload.OwnerID=%q", tasks[0].OwnerID, payload.OwnerID)
	}
	leaseOwner, _, _ := readScheduleLeaseText(t, db, "sch")
	if leaseOwner != payload.OwnerID {
		t.Fatalf("lease_owner=%q, want claim token %q", leaseOwner, payload.OwnerID)
	}
	if payload.ScheduleID != "sch" || payload.ScheduleRevision != 3 || payload.ConfigRevision != "4" || payload.DispatchRevision != 1 || payload.SourceConfigRevision != "4" || payload.SourceDispatchRevision != 1 {
		t.Fatalf("payload=%+v", payload)
	}
	if len(payload.CustomQuestionIds) != 1 || payload.CustomQuestionIds[0] != "mcq-q1" {
		t.Fatalf("claim must freeze custom question ids from the schedule row: %+v", payload)
	}
	if err := source.CompleteScheduled(context.Background(), payload, RunResult{RunID: "run-1", Status: string(RunCompleted)}); err != nil {
		t.Fatal(err)
	}
	var owner, status, runID string
	if err := db.QueryRow(j3bQ(`SELECT COALESCE(lease_owner,''),last_run_status,last_run_id FROM model_quality_schedules WHERE id='sch'`)).Scan(&owner, &status, &runID); err != nil {
		t.Fatal(err)
	}
	if owner != "" || status != "completed" || runID != "run-1" {
		t.Fatalf("owner=%q status=%q run=%q", owner, status, runID)
	}
	if err := source.CompleteScheduled(context.Background(), payload, RunResult{RunID: "run-stale", Status: string(RunCompleted)}); err == nil {
		t.Fatal("stale schedule lease must be rejected")
	}
	if _, err := db.Exec(j3bQ(`UPDATE model_quality_schedules SET lease_owner=?,lease_until='2000-01-01T00:00:00Z' WHERE id='sch'`), payload.OwnerID); err != nil {
		t.Fatal(err)
	}
	if err := source.CompleteScheduled(context.Background(), payload, RunResult{RunID: "run-expired", Status: string(RunCompleted)}); err == nil {
		t.Fatal("expired schedule lease must be rejected")
	}
}

func TestBusinessSchedulerClaimsRecoveryWithImmutableLeasePayload(t *testing.T) {
	db := newJ3BPGDatabase(t, append(businessSchedulerAccountsDDL(), businessSchedulerSchedulesDDL(),
		`CREATE TABLE juhe_business.model_quality_policies (system_account_id TEXT PRIMARY KEY,revision INTEGER,profile TEXT,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,timeout_penalty_enabled BOOLEAN NOT NULL DEFAULT FALSE,custom_question_ids TEXT)`,
		`CREATE TABLE juhe_business.account_quality_enforcements (account_id TEXT PRIMARY KEY,system_account_id TEXT,enforcement_id TEXT,generation INTEGER,state TEXT,action TEXT,recovery_model TEXT,account_config_revision INTEGER,policy_revision INTEGER,config_source_id TEXT,profile TEXT,penalty_threshold INTEGER,recovery_interval_minutes INTEGER,recovery_due_at TEXT,recovery_lease_owner TEXT,recovery_lease_until TEXT,updated_at TEXT,config_source TEXT)`)...)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id) VALUES ('acct','gpt',8,NULL,NULL,'quality_isolated','asm-gpt-5-6-sol')`)); err != nil {
		t.Fatal(err)
	}
	seedSchedulerHealthSupport(t, db, "acct")
	if _, err := db.Exec(j3bQ(`INSERT INTO accounts (id,connection_driver_code,config_revision,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id,dispatch_revision) VALUES ('source','gpt',11,NULL,NULL,'active',NULL,13)`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`UPDATE accounts SET authorization_instance_source_account_id='source' WHERE id='acct'`)); err != nil {
		t.Fatal(err)
	}
	// 恢复来源是 schedule（config_source='schedule' 且 config_source_id='sch'）：
	// schedule 行没有配置时回落 system account 的 policy 行配置。
	if _, err := db.Exec(j3bQ(`INSERT INTO model_quality_policies(system_account_id,revision,profile,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,timeout_penalty_enabled,custom_question_ids) VALUES ('sys',7,'full',1,70,'quality_isolate',15,FALSE,'["mcq-policy"]')`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(j3bQ(`INSERT INTO account_quality_enforcements VALUES ('acct','sys','enf',2,'active','quality_isolate','',8,7,'sch','full',71,15,?,NULL,NULL,'','schedule')`), now.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	store := schedulerStoreFixture(t)
	defer store.db.Close()
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-1"}
	tasks, err := source.Claim(context.Background(), SchedulerQualityRecovery, now, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(tasks[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.EnforcementID != "enf" || payload.Generation != 2 || payload.RecoveryIntervalMinutes != 15 || payload.PolicyRevision != "7" || payload.ConfigRevision != "8" || payload.DispatchRevision != 1 || payload.SourceConfigRevision != "11" || payload.SourceDispatchRevision != 13 {
		t.Fatalf("payload=%+v", payload)
	}
	// v27：recovery_model 为空时回落 health_check_supported_model_id 指向支持
	// 项的 upstream_model 具体名。
	if payload.Model != "gpt-5.6-sol" {
		t.Fatalf("recovery model fallback=%q, want gpt-5.6-sol (hcsm.upstream_model)", payload.Model)
	}
	if len(payload.CustomQuestionIds) != 1 || payload.CustomQuestionIds[0] != "mcq-policy" {
		t.Fatalf("recovery must carry the source policy custom question ids: %+v", payload)
	}
}

func schedulerStoreFixture(t *testing.T) *Store {
	t.Helper()
	db := newJ3BPGDatabase(t, j3bSchedulerTasksProdDDL())
	return &Store{db: db, schema: j3bTestSchema}
}
