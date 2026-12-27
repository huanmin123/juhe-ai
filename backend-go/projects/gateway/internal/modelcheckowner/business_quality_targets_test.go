package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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

func TestModelQualityTargetLeaseIsolationAndFrozenRecovery(t *testing.T) {
	m, db, input := targetFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	a, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Model = "gpt-5.6-terra"
	b, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	source := &BusinessSchedulerSource{Business: db, OwnerID: "gateway-1", Store: &Store{}}
	claim := func() ScheduledPayload {
		t.Helper()
		w11eExec(t, db, `UPDATE model_quality_targets SET next_run_at=?,recovery_due_at=CASE WHEN enforced=1 THEN ? END WHERE id=?`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), a.ID)
		tasks, err := source.Claim(ctx, SchedulerScheduled, now, 2)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("claim tasks=%d err=%v", len(tasks), err)
		}
		var p ScheduledPayload
		if err = json.Unmarshal(tasks[0].Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.ScheduleID != a.ID || p.QualityProtocol != "responses" {
			t.Fatalf("wrong target: %+v", p)
		}
		return p
	}
	finish := func(p ScheduledPayload, data map[string]any) {
		t.Helper()
		if err := source.completeScheduledAt(ctx, p, RunResult{RunID: "target-test", Status: "completed", Data: data}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	p := claim()
	if _, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", a.ID, a.Revision, "other", now); err != nil || ok {
		t.Fatalf("overlapping lease %v: %v", ok, err)
	}
	finish(p, map[string]any{"thresholdFailure": true, "confirmationPending": true})
	p = claim()
	if p.ConsecutiveFailuresBefore != 1 {
		t.Fatalf("confirmation=%d", p.ConsecutiveFailuresBefore)
	}
	finish(p, map[string]any{"thresholdFailure": true, "triggered": true})
	for _, id := range []string{a.ID, b.ID} {
		v, err := m.scheduleByID(ctx, "sys", id)
		if err != nil || v.Enforced != (id == a.ID) {
			t.Fatalf("wrong target %+v, %v", v, err)
		}
	}
	disabled := false
	threshold := 50
	q := []string{"q2"}
	a, err = m.PatchSchedule(ctx, "sys", a.ID, QualitySchedulePatch{ExpectedRevision: 1, PenaltyThreshold: &threshold, Enabled: &disabled, CustomQuestionIds: &q})
	if err != nil {
		t.Fatal(err)
	}
	snap, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", a.ID, a.Revision, "manual", now)
	if err != nil || !ok || !snap.TargetRecovery || snap.Threshold != 70 || snap.CustomQuestionIds[0] != "q1" {
		t.Fatalf("frozen recovery %+v: %v", snap, err)
	}
	good := map[string]any{"score": 80, "scoreAvailable": true, "scoreComplete": true, "level": "normal", "hardFailure": false, "modelCheckUnverified": false}
	stale := snap.targetPayload()
	stale.Generation++
	err = source.completeTarget(ctx, stale, RunResult{RunID: "stale", Status: "completed", Data: good}, now.Add(time.Second))
	if !errors.Is(err, ErrRunNowCompletionFenced) {
		t.Fatalf("generation fence: %v", err)
	}
	finish(snap.targetPayload(), map[string]any{"score": 100})
	if ok, err := m.DeleteSchedule(ctx, "sys", a.ID); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if _, found, err := source.ScheduleForRunNow(ctx, "sys", a.ID); err != nil || found {
		t.Fatalf("deleted row exposed: %v %v", found, err)
	}
	p = claim()
	if !p.TargetRecovery || p.Generation != 1 || p.PolicyRevision != "1" || p.Threshold != 70 {
		t.Fatalf("lost enforcement policy %+v", p)
	}
	finish(p, good)
	var left int
	if err := db.QueryRow("SELECT count(*) FROM model_quality_targets WHERE id=?", a.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("retired row left=%d err=%v", left, err)
	}
}

// MM-AC-40. An old account plan owns A. Concurrent attempts to configure
// both A and B must leave one plan for B, and its immediate and automatic
// executions race for exactly the same lease.
func TestModelQualityTargetConcurrentCreationAndExecution(t *testing.T) {
	m, db, input := targetFixture(t)
	ctx := context.Background()
	// The mutable quiz verifier is tested separately; this race exercises
	// the PG scope lock and unique constraint only.
	input.CustomQuestionIds = nil
	old := input
	old.Scope, old.Protocol, old.PenaltyAction = "", "", "fallback"
	if _, err := m.CreateSchedule(ctx, "sys", old); err != nil {
		t.Fatal(err)
	}
	type creation struct {
		model, id string
		err       error
	}
	ready := make(chan struct{})
	results := make(chan creation, 12)
	for i := 0; i < 12; i++ {
		req := input
		if i%2 != 0 {
			req.Model = "gpt-5.6-terra"
		}
		go func() {
			<-ready
			v, err := m.CreateSchedule(ctx, "sys", req)
			results <- creation{req.Model, v.ID, err}
		}()
	}
	close(ready)
	var id string
	for i := 0; i < 12; i++ {
		r := <-results
		if r.err != nil {
			if !strings.Contains(r.err.Error(), "已有") {
				t.Fatalf("unexpected conflict: %v", r.err)
			}
			continue
		}
		if id != "" || r.model == old.Model {
			t.Fatalf("duplicate or shadow target: %+v", r)
		}
		id = r.id
	}
	if id == "" {
		t.Fatal("no plan created")
	}
	now := time.Now().UTC()
	w11eExec(t, db, `UPDATE model_quality_targets SET next_run_at=? WHERE id=?`, now.Format(time.RFC3339Nano), id)
	source := &BusinessSchedulerSource{Business: db, Store: &Store{}, OwnerID: "owner"}
	type claim struct {
		won bool
		err error
	}
	ch := make(chan claim, 2)
	go func() { tasks, err := source.Claim(ctx, SchedulerScheduled, now, 2); ch <- claim{len(tasks) == 1, err} }()
	go func() {
		_, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", id, 1, "owner#manual", now)
		ch <- claim{ok, err}
	}()
	a, b := <-ch, <-ch
	if a.err != nil || b.err != nil || a.won == b.won {
		t.Fatalf("claim collision: %+v %+v", a, b)
	}
}

func TestModelQualityTargetProtocolSelectionAndCredentialFence(t *testing.T) {
	db := w11eOpenBusinessDB(t)
	w11eSeedAccount(t, db, "acct")
	source := w11eNewSource(t, db)
	ctx := context.Background()
	w11eExec(t, db, `CREATE TABLE account_endpoint_modes(connection_id text,endpoint_mode text)`)
	w11eExec(t, db, `INSERT INTO account_endpoint_modes VALUES ('conn-acct','responses_sse'),('conn-acct','responses_json'),('conn-acct','chat_sse'),('conn-acct','chat_json')`)
	req := RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", TriggerKind: "scheduled", QualityProtocol: "chat_completions"}
	if _, err := source.Resolve(ctx, req); err == nil {
		t.Fatal("credential does not declare chat")
	}
	credential := testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_sse","responses_json","chat_sse","chat_json"]}`)
	w11eExec(t, db, `UPDATE accounts SET credentials_encrypted=? WHERE id='acct'`, credential)
	options, err := source.ListAccountOptions(ctx, AccountOptionsQuery{SystemAccountID: "sys-1", AccountID: "acct", Purpose: "schedule", Limit: 1})
	if err != nil || len(options) != 1 || strings.Join(options[0].ModelCheckProtocols, ",") != "chat_completions,responses" {
		t.Fatalf("protocol choices: %+v err=%v", options, err)
	}
	target, err := source.Resolve(ctx, req)
	if err != nil || target.UpstreamEndpointMode != "chat_sse" || target.SourceEndpointFamily != "chat_completions" {
		t.Fatalf("target mode=%s family=%s err=%v", target.UpstreamEndpointMode, target.SourceEndpointFamily, err)
	}
	req.QualityProtocol = ""
	legacy, err := source.Resolve(ctx, req)
	if err != nil || legacy.UpstreamEndpointMode != "responses_sse" {
		t.Fatalf("legacy mode=%s err=%v", legacy.UpstreamEndpointMode, err)
	}
	local := testCredentialEnvelope(t, "secret", `{"api_key":"key","base_url":"http://127.0.0.1:3390","supported_endpoint_modes":["responses_sse","responses_json"]}`)
	w11eExec(t, db, `UPDATE accounts SET credentials_encrypted=? WHERE id='acct'`, local)
	_, err = source.ListAccountOptions(ctx, AccountOptionsQuery{SystemAccountID: "sys-1", AccountID: "acct", Purpose: "schedule", Limit: 1})
	var invalid *RequestError
	if !errors.As(err, &invalid) || invalid.StatusCode != 400 || !strings.Contains(invalid.Message, "内网") || strings.Contains(invalid.Message, "127.0.0.1") {
		t.Fatalf("unexpected local target error: %v", err)
	}
}
