package accounthealth

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

func activityScheduleInput(status string, activity *time.Time, base time.Duration) exactkeyprobe.Input {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	input := exactkeyprobe.Input{
		AccountID: "acct-activity", InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1,
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		Eligibility: exactkeyprobe.Eligibility{AccountStatus: status, Schedulable: true, BoundGroup: true, AuthorizationEligible: true, ActivityAt: activity},
		Schedule:    exactkeyprobe.Schedule{HealthIntervalMS: int64(base / time.Millisecond), FailureThreshold: 1, FailureRetryMS: int64(time.Minute / time.Millisecond), CooldownNeutralBaseMS: 30_000, CooldownNeutralMaxMS: 15 * 60_000, CooldownFailureBackoffMS: 3_000},
	}
	return input
}

func successOutcome(input exactkeyprobe.Input, now time.Time) Outcome {
	return Outcome{AccountID: input.AccountID, Outcome: exactkeyprobe.OutcomeSuccess, ObservedAt: now, InputVersion: input.InputVersion, ConfigRevision: input.ConfigRevision, DispatchRevision: input.DispatchRevision}
}

func TestApplyHealthDecisionActivityTiersAndStop(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-12 * time.Hour)
	input := activityScheduleInput("active", &fresh, time.Hour)
	outcome := successOutcome(input, now)
	applyHealthDecision(&outcome, input, CurrentState{}, "active", "scheduled_health", now)
	if outcome.ScheduleStopped || outcome.NextDueAt == nil {
		t.Fatalf("fresh success must schedule next: %#v", outcome)
	}
	if delta := outcome.NextDueAt.Sub(now.Add(time.Hour)); delta < 0 || delta > 30*time.Minute {
		t.Fatalf("1h tier offset must be [0,30m], got %s", delta)
	}
	if validation := validateProjection(outcome); validation.terminal {
		t.Fatalf("fresh success projection must validate: %#v", validation)
	}

	tiered := now.Add(-50 * time.Hour) // 2d2h -> 2h tier
	input = activityScheduleInput("active", &tiered, time.Hour)
	outcome = successOutcome(input, now)
	applyHealthDecision(&outcome, input, CurrentState{}, "active", "scheduled_health", now)
	if outcome.ScheduleStopped || outcome.NextDueAt == nil {
		t.Fatalf("tiered success must schedule next: %#v", outcome)
	}
	if delta := outcome.NextDueAt.Sub(now.Add(2 * time.Hour)); delta < 0 || delta > 30*time.Minute {
		t.Fatalf("2h tier offset must be [0,30m], got %s", delta)
	}

	old := now.Add(-90*24*time.Hour - time.Second)
	input = activityScheduleInput("active", &old, time.Hour)
	outcome = successOutcome(input, now)
	applyHealthDecision(&outcome, input, CurrentState{}, "active", "scheduled_health", now)
	if !outcome.ScheduleStopped || outcome.NextDueAt != nil {
		t.Fatalf(">90d success must stop with nil next: %#v", outcome)
	}
	if validation := validateProjection(outcome); validation.terminal {
		t.Fatalf("stopped success projection must validate: %#v", validation)
	}

	// pending_test activation success uses the same stop rule.
	input = activityScheduleInput("pending_test", &old, time.Hour)
	outcome = successOutcome(input, now)
	applyHealthDecision(&outcome, input, CurrentState{}, "pending_test", "activation", now)
	if outcome.Projection.TransitionKind != "activation_success" || !outcome.ScheduleStopped || outcome.NextDueAt != nil {
		t.Fatalf("activation success must also stop >90d: %#v", outcome)
	}
	if validation := validateProjection(outcome); validation.terminal {
		t.Fatalf("stopped activation_success must validate: %#v", validation)
	}

	// cooldown_success uses the same stop rule.
	fence := &exactkeyprobe.CooldownFence{ObservationStartedAt: now.Add(-time.Hour), Generation: "gen-1"}
	input = activityScheduleInput("temporary_unavailable", &old, time.Hour)
	input.Cooldown = fence
	outcome = successOutcome(input, now)
	applyCooldownDecision(&outcome, input, CurrentState{}, false, "temporary_unavailable", now)
	if outcome.Projection.TransitionKind != "cooldown_success" || !outcome.ScheduleStopped || outcome.NextDueAt != nil {
		t.Fatalf("cooldown success must also stop >90d: %#v", outcome)
	}
	if validation := validateProjection(outcome); validation.terminal {
		t.Fatalf("stopped cooldown_success must validate: %#v", validation)
	}
}

func TestValidateProjectionScheduleStoppedRules(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)
	projection := &Projection{TargetAccountID: "acct", TransitionKind: "health_success", InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, ExpectedAccountStatus: "active"}
	outcome := Outcome{AccountID: "acct", InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, Outcome: exactkeyprobe.OutcomeSuccess, NextDueAt: &next, Projection: projection}
	if validation := validateProjection(outcome); validation.terminal {
		t.Fatalf("normal success must validate: %#v", validation)
	}
	stopped := outcome
	stopped.NextDueAt = nil
	stopped.ScheduleStopped = true
	if validation := validateProjection(stopped); validation.terminal {
		t.Fatalf("stopped success must validate: %#v", validation)
	}
	withNext := stopped
	withNext.NextDueAt = &next
	if validation := validateProjection(withNext); !validation.terminal || validation.reason != "projection_schedule_stopped_with_next_due" {
		t.Fatalf("stopped success with next must reject: %#v", validation)
	}
	failureStopped := outcome
	failureStopped.Outcome = exactkeyprobe.OutcomeUpstreamFailed
	failureStopped.ScheduleStopped = true
	failureStopped.Projection = &Projection{TargetAccountID: "acct", TransitionKind: "health_failure", InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, ExpectedAccountStatus: "active"}
	if validation := validateProjection(failureStopped); !validation.terminal || validation.reason != "projection_schedule_stopped_not_success" {
		t.Fatalf("non-success stopped must reject: %#v", validation)
	}
}

func TestNewerHealthSuccessGuard(t *testing.T) {
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	account := func(value string) *projectionAccountFence {
		return &projectionAccountFence{lastHealthSuccessAt: sql.NullString{String: value, Valid: true}}
	}
	if !newerHealthSuccessAfter(account("2026-12-24T12:00:00.001Z"), start) {
		t.Fatal("success after probe start must be detected")
	}
	if !newerHealthSuccessAfter(account("2026-12-24T12:00:00.000500Z"), start) {
		t.Fatal("sub-millisecond success after probe start must be detected")
	}
	if newerHealthSuccessAfter(account("2026-12-24T12:00:00.000Z"), start) {
		t.Fatal("success equal to probe start must not fail the guard")
	}
	if newerHealthSuccessAfter(account("2026-12-24T19:59:59+08:00"), start) {
		t.Fatal("offset timestamp equal to probe start must not fail the guard")
	}
	if newerHealthSuccessAfter(account("not-a-time"), start) {
		t.Fatal("malformed success timestamp must not fail the guard")
	}
	if newerHealthSuccessAfter(account(""), start) {
		t.Fatal("blank success timestamp must not fail the guard")
	}
	if newerHealthSuccessAfter(nil, start) {
		t.Fatal("missing account must not fail the guard")
	}
	if newerHealthSuccessAfter(account("2026-12-24T12:00:00.001Z"), time.Time{}) {
		t.Fatal("legacy outcome without probe_started_at must skip the guard")
	}
	var legacy Outcome
	if !legacy.ProbeStartedAt.IsZero() {
		t.Fatal("zero-value legacy outcome must leave probe_started_at zero")
	}
}

func TestDirectInputCandidateSQLActivityFilters(t *testing.T) {
	for _, want := range []string{
		"AS activity_at",
		"pg_input_is_valid",
		"interval '1 hour'",
		"interval '90 days'",
		"$3::boolean OR a.status <> 'active' OR COALESCE(",
		"$3::boolean OR a.status <> 'active' OR NOT ",
	} {
		if !strings.Contains(directInputCandidatesSQL, want) {
			t.Fatalf("J1 candidate SQL missing %q", want)
		}
	}
}
