package modelcheckowner

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// Mirrors revision 55 without the cascading references because test fixtures
// intentionally create partial account tables after initializing the schema.
const qualityTargetsFixtureDDL = `CREATE TABLE juhe_business.model_quality_targets (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      account_id text NOT NULL,
      model text NOT NULL,
      protocol text NOT NULL CHECK (protocol IN ('chat_completions','responses','messages','generate_content')),
      active_interval_minutes integer NOT NULL CHECK (active_interval_minutes BETWEEN 5 AND 10080),
      idle_interval_minutes integer NOT NULL CHECK (idle_interval_minutes BETWEEN active_interval_minutes AND 10080),
      penalty_failure_threshold integer NOT NULL CHECK (penalty_failure_threshold BETWEEN 1 AND 5),
      consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
      penalty_threshold integer NOT NULL CHECK (penalty_threshold BETWEEN 40 AND 100),
      penalty_action text NOT NULL DEFAULT 'quality_isolate' CHECK (penalty_action='quality_isolate'),
      recovery_interval_minutes integer NOT NULL CHECK (recovery_interval_minutes BETWEEN 10 AND 10080),
      enabled integer NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
      revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
      custom_question_ids text,
      next_run_at text NOT NULL,
      last_run_id text,
      last_run_at text,
      last_run_status text,
      lease_owner text,
      lease_until text,
      enforced integer NOT NULL DEFAULT 0 CHECK (enforced IN (0,1)),
      enforcement_generation bigint NOT NULL DEFAULT 0,
      enforcement_revision integer,
      enforcement_threshold integer,
      enforcement_question_ids text,
      enforcement_interval integer,
      recovery_due_at text,
      last_recovery_run_id text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      deleted_at text,
      UNIQUE (account_id, model, protocol),
      CHECK (enforced=0 OR (enforcement_revision IS NOT NULL AND enforcement_threshold IS NOT NULL
        AND enforcement_interval IS NOT NULL AND recovery_due_at IS NOT NULL))
    )`

func targetFixture(t *testing.T) (*BusinessQualityManager, *sql.DB, QualityScheduleInput) {
	t.Helper()
	manager, db, _ := qbQualityFixture(t)
	for _, stmt := range []string{
		`ALTER TABLE accounts ADD COLUMN authorization_instance_source_account_id text, ADD COLUMN config_revision bigint DEFAULT 1, ADD COLUMN dispatch_revision bigint DEFAULT 1, ADD COLUMN background_probe_enabled integer DEFAULT 1`,
		`CREATE TABLE account_endpoint_modes(connection_id text,endpoint_mode text)`,
		`INSERT INTO account_endpoint_modes VALUES ('conn-acct','responses_sse'),('conn-acct','responses_json')`,
		`CREATE SCHEMA juhe_usage`,
		`CREATE TABLE juhe_usage.usage_records(traffic_source text,account_id text,model text,created_at text)`,
	} {
		w11eExec(t, db, stmt)
	}
	return manager, db, QualityScheduleInput{Scope: "model", Protocol: "responses", AccountID: "acct", Model: "gpt-5.6-sol", ActiveIntervalMinutes: 5, IdleIntervalMinutes: 60, PenaltyFailureThreshold: 2, PenaltyThreshold: 70, PenaltyAction: "quality_isolate", RecoveryIntervalMinutes: 10, CustomQuestionIds: []string{"q1"}}
}

func TestModelQualityTargetsManageAndSelectUsage(t *testing.T) {
	m, db, input := targetFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	w11eExec(t, db, `INSERT INTO accounts(id,authorization_instance_source_account_id) VALUES ('instance','acct')`)
	w11eExec(t, db, `INSERT INTO juhe_usage.usage_records VALUES ('gateway','instance','gpt-5.6-sol',?),('account_health_check','acct','gpt-5.6-terra',?)`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	a, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	if a.Scope != "model" || a.Protocol != "responses" || a.Enforced {
		t.Fatalf("wrong scope %+v", a)
	}
	if _, err = m.CreateSchedule(ctx, "sys", input); err == nil {
		t.Fatal("duplicate accepted")
	}
	bad := input
	bad.Scope, bad.Protocol = "", ""
	if _, err = m.CreateSchedule(ctx, "sys", bad); err == nil {
		t.Fatal("shadow account schedule accepted")
	}
	bad = input
	bad.Protocol = "chat_completions"
	if _, err = m.CreateSchedule(ctx, "sys", bad); err == nil {
		t.Fatal("undeclared protocol accepted")
	}
	bad = input
	bad.PenaltyAction = "disable"
	if _, err = m.CreateSchedule(ctx, "sys", bad); err == nil {
		t.Fatal("account penalty accepted")
	}
	input.Model = "gpt-5.6-terra"
	b, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	hot, _ := time.Parse(time.RFC3339Nano, a.NextRunAt)
	idle, _ := time.Parse(time.RFC3339Nano, b.NextRunAt)
	if hot.Sub(now) > 6*time.Minute || idle.Sub(now) < 59*time.Minute {
		t.Fatalf("usage leaked: %v %v", hot, idle)
	}
	page, err := m.ListTargetSchedules(ctx, "sys", 1, 50, "acct")
	if err != nil || page.Total != 2 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	disabled := false
	a, err = m.PatchSchedule(ctx, "sys", a.ID, QualitySchedulePatch{ExpectedRevision: 1, Enabled: &disabled})
	if err != nil || a.Enabled || a.Protocol != "responses" {
		t.Fatalf("patch=%+v err=%v", a, err)
	}
	if ok, err := m.DeleteSchedule(ctx, "sys", a.ID); err != nil || !ok {
		t.Fatalf("delete=%v err=%v", ok, err)
	}
	legacy := input
	legacy.Scope, legacy.Protocol, legacy.Model = "", "", "gpt-5.6-sol"
	if _, err = m.CreateSchedule(ctx, "sys", legacy); err != nil {
		t.Fatal(err)
	}
	input.Model = legacy.Model
	if _, err = m.CreateSchedule(ctx, "sys", input); err == nil {
		t.Fatal("shadow model target accepted")
	}
	page, err = m.ListTargetSchedules(ctx, "sys", 1, 50, "acct")
	if err != nil || page.Total != 2 || page.Items[0].Scope != "account" || page.Items[0].Protocol != "responses" {
		t.Fatalf("legacy scope lost: %+v, %v", page, err)
	}
}
