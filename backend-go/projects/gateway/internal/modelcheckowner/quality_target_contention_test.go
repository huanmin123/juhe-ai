package modelcheckowner

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// The legacy plan follows the account's current health-check protocol. A
// later account edit must not turn two previously disjoint plans into two
// paid checks against the same model and protocol.
func TestModelQualityTargetProtocolDrift(t *testing.T) {
	manager, db, input := targetFixture(t)
	ctx := t.Context()
	w11eExec(t, db, "INSERT INTO account_endpoint_modes VALUES ('conn-acct','chat_sse'),('conn-acct','chat_json')")
	credentials := testCredentialEnvelope(t, "secret", `{"api_key":"key","supported_endpoint_modes":["responses_sse","responses_json","chat_sse","chat_json"]}`)
	w11eExec(t, db, "UPDATE accounts SET credentials_encrypted=? WHERE id='acct'", credentials)
	legacy := input
	legacy.Scope, legacy.Protocol, legacy.PenaltyAction = "", "", "fallback"
	accountPlan, err := manager.CreateSchedule(ctx, "sys", legacy)
	if err != nil {
		t.Fatal(err)
	}
	input.Protocol = "chat_completions"
	target, err := manager.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Model = "gpt-5.6-terra"
	other, err := manager.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	w11eExec(t, db, "UPDATE accounts SET health_check_endpoint_mode='chat_sse', config_revision=config_revision+1 WHERE id='acct'")
	w11eExec(t, db, "UPDATE model_quality_schedules SET next_run_at=?", now.Format(time.RFC3339Nano))
	w11eExec(t, db, "UPDATE model_quality_targets SET next_run_at=?", now.Format(time.RFC3339Nano))
	source := &BusinessSchedulerSource{Business: db, OwnerID: "gateway", Store: &Store{}}
	tasks, err := source.Claim(ctx, SchedulerScheduled, now, 4)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("overlapping plans claimed=%d err=%v", len(tasks), err)
	}
	claimed := make(map[string]bool)
	for _, task := range tasks {
		var p ScheduledPayload
		if err = json.Unmarshal(task.Payload, &p); err != nil {
			t.Fatal(err)
		}
		claimed[p.ScheduleID] = true
	}
	if !claimed[accountPlan.ID] || !claimed[other.ID] {
		t.Fatalf("legacy or independent schedule lost: %v", claimed)
	}
	service, _ := wbNewRunNowService(t, db, &Store{}, &fakeRunNowRunner{})
	outcomes, err := service.RunNowBatch(ctx, "sys", []ScheduleRunNowBatchCommand{{ScheduleID: target.ID}, {ScheduleID: other.ID}})
	if err != nil || len(outcomes) != 2 || outcomes[0].Status != ScheduleRunNowInvalid || outcomes[1].Status != ScheduleRunNowAlreadyRunning {
		t.Fatalf("overlap must not abort batch: %+v err=%v", outcomes, err)
	}
	if _, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", target.ID, target.Revision, "manual", now); err != nil || ok {
		t.Fatalf("shadow plan accepted for run-now: %v err=%v", ok, err)
	}
	disabled := false
	if _, err = manager.PatchSchedule(ctx, "sys", accountPlan.ID, QualitySchedulePatch{ExpectedRevision: accountPlan.Revision, Enabled: &disabled}); err != nil {
		t.Fatalf("legacy plan cannot be paused: %v", err)
	}
	if _, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", target.ID, target.Revision, "manual", now); err != nil || ok {
		t.Fatalf("paused legacy plan lost ownership: %v err=%v", ok, err)
	}
	// Reproduce an enforcement already active when the two scopes overlap.
	w11eExec(t, db, `UPDATE model_quality_targets SET enforced=1,enforcement_generation=1,enforcement_revision=revision,
 enforcement_interval=recovery_interval_minutes,enforcement_threshold=penalty_threshold,recovery_due_at=? WHERE id=?`, now.Format(time.RFC3339Nano), target.ID)
	tasks, err = source.Claim(ctx, SchedulerScheduled, now, 4)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("recovery under shadow: tasks=%d err=%v", len(tasks), err)
	}
	var recovery ScheduledPayload
	if err = json.Unmarshal(tasks[0].Payload, &recovery); err != nil || recovery.ScheduleID != target.ID || !recovery.TargetRecovery {
		t.Fatalf("missing recovery: %s err=%v", recovery.ScheduleID, err)
	}
	good := map[string]any{"score": 80, "scoreAvailable": true, "scoreComplete": true, "level": "normal", "hardFailure": false, "modelCheckUnverified": false}
	if err = source.completeTarget(ctx, recovery, RunResult{Status: "completed", RunID: "recovered", Data: good}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", target.ID, target.Revision, "manual", now); err != nil || ok {
		t.Fatalf("ordinary check resumed despite overlap: %v err=%v", ok, err)
	}
	w11eExec(t, db, "UPDATE accounts SET health_check_endpoint_mode='responses_sse',config_revision=config_revision+1 WHERE id='acct'")
	if _, ok, err := source.AcquireScheduleForRunNow(ctx, "sys", target.ID, target.Revision, "manual", now); err != nil || !ok {
		t.Fatalf("distinct plan blocked after protocol restored: %v err=%v", ok, err)
	}
}

// Each wave races independent owners for one due plan. The winner of the
// first wave stalls past lease expiry. Once the second claim wins, neither
// older outcomes nor concurrent replays may count or isolate a second time.
func TestModelQualityTargetClaimAndCompletionPressure(t *testing.T) {
	m, db, input := targetFixture(t)
	ctx := t.Context()
	plan, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	w11eExec(t, db, "UPDATE model_quality_targets SET next_run_at=?", now.Format(time.RFC3339Nano))
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)
	const contenders = 64
	claim := func(at time.Time) ScheduledPayload {
		t.Helper()
		type outcome struct {
			payload ScheduledPayload
			err     error
		}
		start := make(chan struct{})
		out := make(chan outcome, contenders)
		for i := range contenders {
			go func() {
				owner := fmt.Sprintf("worker-%d", i)
				s := &BusinessSchedulerSource{Business: db, OwnerID: owner, Store: &Store{}}
				<-start
				var o outcome
				if i%2 == 0 {
					tasks, err := s.Claim(ctx, SchedulerScheduled, at, 1)
					o.err = err
					if len(tasks) == 1 {
						o.err = json.Unmarshal(tasks[0].Payload, &o.payload)
					}
				} else {
					snap, ok, err := s.AcquireScheduleForRunNow(ctx, "sys", plan.ID, plan.Revision, s.newRunNowOwner(), at)
					o.err = err
					if ok {
						o.payload = snap.targetPayload()
					}
				}
				out <- o
			}()
		}
		close(start)
		var won []ScheduledPayload
		for range contenders {
			o := <-out
			if o.err != nil {
				t.Errorf("claim: %v", o.err)
			}
			if o.payload.ScheduleID != "" {
				won = append(won, o.payload)
			}
		}
		if len(won) != 1 || won[0].ScheduleID != plan.ID {
			t.Fatalf("winners=%d", len(won))
		}
		return won[0]
	}
	expired := claim(now)
	now = now.Add(time.Duration(expired.LeaseSeconds+1) * time.Second)
	current := claim(now)
	source := &BusinessSchedulerSource{Business: db, Store: &Store{}}
	results := make(chan error, contenders)
	start := make(chan struct{})
	for i := range contenders {
		go func() {
			<-start
			p := current
			result := RunResult{Status: "completed", RunID: "current", Data: map[string]any{"thresholdFailure": true, "confirmationPending": true}}
			if i%2 == 0 {
				p = expired
				result.RunID, result.Data = "expired", map[string]any{"triggered": true}
			}
			results <- source.completeTarget(ctx, p, result, now.Add(time.Second))
		}()
	}
	close(start)
	winners := 0
	for range contenders {
		err := <-results
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrRunNowCompletionFenced) {
			t.Errorf("complete: %v", err)
		}
	}
	v, err := m.scheduleByID(ctx, "sys", plan.ID)
	if err != nil || winners != 1 || v.Enforced || v.ConsecutiveFailures != 1 || v.LastRunID == nil || *v.LastRunID != "current" {
		t.Fatalf("winners=%d, final=%+v, err=%v", winners, v, err)
	}
	t.Logf("claims=%d grants=2 settlement attempts=%d committed=%d fenced=%d", 2*contenders, contenders, winners, contenders-winners)
}
