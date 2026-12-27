package keymodelrecovery

import (
	"testing"
	"time"
)

func key() CapabilityKey {
	return CapabilityKey{CredentialSourceAccountID: "source-a", ClientModel: "B", ClientEndpointFamily: "chat", FinalUpstreamModel: "b-upstream", UpstreamEndpointMode: "chat_json", DispatchRevision: 9}
}

func TestStateRecoveryEndsOnFirstSuccessOrFourFailures(t *testing.T) {
	now := time.Unix(1_000, 0).UTC()
	state, err := NewOpen(key(), now)
	if err != nil {
		t.Fatal(err)
	}
	for i, backoff := range []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute} {
		if state.Phase != Open || state.BackoffAttempt != i+1 || !state.RetryAt.Equal(now.Add(backoff)) {
			t.Fatalf("attempt %d: %#v", i+1, state)
		}
		now = state.RetryAt
		acquired, status := Acquire(state, 1, 9, "lease", now)
		if status != Applied {
			t.Fatal(status)
		}
		result := RecoveryResult{Generation: 1, DispatchRevision: 9, LeaseID: "lease", Outcome: CompleteSuccess, ObservedAt: now}
		closed, status := Settle(acquired, result)
		if status != Applied || closed.Phase != Closed || closed.LastOutcome != CompleteSuccess || closed.Lease != nil || !closed.RetryAt.IsZero() {
			t.Fatalf("success %d: %#v", i+1, closed)
		}
		result.Outcome = UpstreamNotComplete
		state, status = Settle(acquired, result)
		if status != Applied {
			t.Fatal(status)
		}
	}
	if state.Phase != Dormant || !state.RetryAt.IsZero() || state.Lease != nil || state.LastOutcome != UpstreamNotComplete {
		t.Fatalf("exhausted: %#v", state)
	}
	if _, status := Acquire(state, 1, 9, "other", now.Add(24*time.Hour)); status != NotDue {
		t.Fatal(status)
	}
	if _, status := Settle(state, RecoveryResult{Generation: 0, DispatchRevision: 9, LeaseID: "old", Outcome: UpstreamNotComplete, ObservedAt: now}); status != Stale {
		t.Fatalf("late result status=%s", status)
	}
}

func TestUnsentRecoveryPreservesEvidence(t *testing.T) {
	now := time.Unix(1_000, 0).UTC()
	state, err := NewOpen(key(), now)
	if err != nil {
		t.Fatal(err)
	}
	state.BackoffAttempt, state.ConsecutiveUnknownCount, state.LastOutcome = 4, 11, Unknown
	acquired, status := Acquire(state, 1, 9, "lease", state.RetryAt)
	if status != Applied {
		t.Fatal(status)
	}
	result := RecoveryResult{Generation: 1, DispatchRevision: 9, LeaseID: "lease", Outcome: Deferred, ObservedAt: state.RetryAt}
	next, status := Settle(acquired, result)
	if status != Applied || next.Lease != nil || next.Phase != Open || next.BackoffAttempt != 4 || next.ConsecutiveUnknownCount != 11 || next.LastOutcome != Unknown || !next.LastObservedAt.Equal(now) || !next.RetryAt.Equal(result.ObservedAt.Add(ScanInterval)) {
		t.Fatalf("deferred: %#v", next)
	}
	result.Outcome = Obsolete
	next, status = Settle(acquired, result)
	if status != Applied || next.Lease != nil || next.Phase != Closed || next.ClosedReason != string(Obsolete) || next.LastOutcome != Unknown || !next.LastObservedAt.Equal(now) || !next.RetryAt.IsZero() {
		t.Fatalf("obsolete: %#v", next)
	}
}

func TestFailureUnknownAndContinuationPriority(t *testing.T) {
	now := time.Unix(2_000, 0).UTC()
	state, _ := NewOpen(key(), now)
	now = state.RetryAt
	state, _ = Acquire(state, 1, 9, "lease", now)
	state, _ = Settle(state, RecoveryResult{Generation: 1, DispatchRevision: 9, LeaseID: "lease", Outcome: UpstreamNotComplete, ObservedAt: now})
	if state.Phase != Open || state.RetryAt.Sub(now) != 15*time.Second {
		t.Fatalf("second backoff=%#v", state)
	}
	state, _ = Acquire(state, 1, 9, "wrong-time", now)
	if state.Phase == HalfOpen {
		t.Fatal("not-due state acquired lease")
	}
	continuation := state
	continuation.Phase, continuation.RetryAt, continuation.RecoverySuccessCount = Recovering, now, 1
	open := state
	open.RetryAt = now
	ordered := PrioritizeDue([]Due{{State: open, SourceID: "s"}, {State: continuation, SourceID: "s"}}, now)
	if len(ordered) != 2 || ordered[0].State.Phase != Recovering {
		t.Fatalf("continuation starved: %#v", ordered)
	}
	// At 24 running probes, a due continuation consumes the reserved capacity;
	// an OPEN probe cannot take it before the continuation starts.
	running := make([]Running, 24)
	for i := range running {
		running[i] = Running{SourceID: "other"}
	}
	selected := SelectDue([]Due{{State: open, SourceID: "new"}, {State: continuation, SourceID: "continuation"}}, running, now)
	if len(selected) != 1 || selected[0].State.Phase != Recovering {
		t.Fatalf("continuation reserve violated: %#v", selected)
	}
	otherSourceOpen := open
	otherSourceOpen.Phase = Open
	otherSourceOpen.RetryAt = now
	selected = SelectDue([]Due{{State: continuation, SourceID: "continuation"}, {State: otherSourceOpen, SourceID: "new-other"}}, running[:22], now)
	if len(selected) != 2 || selected[1].SourceID != "new-other" {
		t.Fatalf("continuation source reserve leaked to unrelated source: %#v", selected)
	}
	// Unknown after a valid lease preserves the recovery sequence.
	continuation.Lease = &Lease{ID: "unknown", Until: now.Add(ProbeLease)}
	continuation.Phase = HalfOpen
	preserved, status := Settle(continuation, RecoveryResult{Generation: continuation.Generation, DispatchRevision: continuation.DispatchRevision, LeaseID: "unknown", Outcome: Unknown, ObservedAt: now})
	if status != Applied || preserved.Phase != Recovering || preserved.RecoverySuccessCount != 1 {
		t.Fatalf("unknown changed recovery evidence: %#v", preserved)
	}
}

func TestCapabilityIsolation(t *testing.T) {
	a, err := Hash(key())
	if err != nil {
		t.Fatal(err)
	}
	// 账户多 key 退役（2026-12-10）：原以 KeyFingerprint 区分的变体改由
	// CredentialSourceAccountID 承载（hash payload 已无 key 维度）。
	b, _ := Hash(CapabilityKey{CredentialSourceAccountID: "source-b", ClientModel: "B", ClientEndpointFamily: "chat", FinalUpstreamModel: "b-upstream", UpstreamEndpointMode: "chat_json", DispatchRevision: 9})
	c, _ := Hash(CapabilityKey{CredentialSourceAccountID: "source-a", ClientModel: "C", ClientEndpointFamily: "chat", FinalUpstreamModel: "c-upstream", UpstreamEndpointMode: "chat_json", DispatchRevision: 9})
	if a == b || a == c {
		t.Fatalf("capability keys collided: %s %s %s", a, b, c)
	}
}

func TestImageRecoveryKeepsLegacyThresholdAndSourceSlots(t *testing.T) {
	input := key()
	input.UpstreamEndpointMode, input.ClientEndpointFamily = "images_json", "images"
	state, err := NewOpen(input, time.Unix(1000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	item := Due{State: state, SourceID: input.CredentialSourceAccountID}
	if got := SelectDue([]Due{item, item, item}, nil, state.RetryAt); len(got) != 2 {
		t.Fatalf("image source limit: %d", len(got))
	}
	for i := 1; i <= 3; i++ {
		now := state.RetryAt
		acquired, status := Acquire(state, 1, 9, "image", now)
		if status != Applied {
			t.Fatal(status)
		}
		state, status = Settle(acquired, RecoveryResult{Generation: 1, DispatchRevision: 9, LeaseID: "image", Outcome: CompleteSuccess, ObservedAt: now})
		if status != Applied {
			t.Fatal(status)
		}
		if i < 3 && (state.Phase != Recovering || state.RecoverySuccessCount != i || !state.RetryAt.Equal(now.Add(10*time.Second))) {
			t.Fatalf("image recovery %d: %#v", i, state)
		}
	}
	if state.Phase != Closed {
		t.Fatalf("third image confirmation: %#v", state)
	}
}
