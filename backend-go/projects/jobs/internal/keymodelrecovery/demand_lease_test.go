package keymodelrecovery

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func demandState(t *testing.T, now time.Time) State {
	t.Helper()
	state, err := NewOpen(key(), now)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func mustDemand(t *testing.T, store *RedisStore, state State, id string, now time.Time, opts DemandOptions) State {
	t.Helper()
	acquired, ok, err := store.AcquireDemand(context.Background(), state, id, now, opts)
	if err != nil || !ok {
		t.Fatalf("acquire %s: %v %v", id, ok, err)
	}
	return acquired
}

func TestDemandDormantStandbyAndEmergency(t *testing.T) {
	ctx := context.Background()
	store, server, client, keys := newWoRedisStore(t)
	now := time.Unix(12345, 0).UTC()
	server.SetTime(now)
	state := demandState(t, now)
	state.Phase, state.BackoffAttempt, state.RetryAt = Dormant, 4, time.Time{}
	hash := state.CapabilityHash
	seedState(t, ctx, client, keys, state)
	if err := client.ZAdd(ctx, keys.Closed(), redis.Z{Score: float64(now.UnixMilli()), Member: hash}).Err(); err != nil {
		t.Fatal(err)
	}
	opts := DemandOptions{ConfigRevision: 2, LastSuccessAt: now.Add(-time.Hour)}
	acquired := mustDemand(t, store, state, "standby", now, opts)
	if n, err := store.CleanClosed(ctx, 100); err != nil || n != 0 {
		t.Fatalf("in-flight cleanup: %d %v", n, err)
	}
	if n, err := client.ZCard(ctx, keys.Closed()).Result(); err != nil || n != 1 {
		t.Fatalf("in-flight GC index: %d %v", n, err)
	}
	if ok, err := store.LeaseCurrent(ctx, acquired, "standby"); err != nil || !ok {
		t.Fatalf("fence: %v %v", ok, err)
	}
	emergency := DemandOptions{Emergency: true, ConfigRevision: 2}
	if _, ok, err := store.AcquireDemand(ctx, state, "peer", now, emergency); ok || err != nil {
		t.Fatalf("duplicate demand: %v %v", ok, err)
	}
	if err := store.CommitDemand(ctx, acquired, "standby", UpstreamNotComplete, now); err != nil {
		t.Fatal(err)
	}
	if n, err := client.ZCard(ctx, keys.Due()).Result(); err != nil || n != 0 {
		t.Fatalf("dormant requeued: %d %v", n, err)
	}
	if _, ok, err := store.AcquireDemand(ctx, state, "peer", now, emergency); ok || err != nil {
		t.Fatalf("ignored failure backoff: %v %v", ok, err)
	}
	if n, err := store.CleanClosed(ctx, 100); err != nil || n != 1 {
		t.Fatalf("GC: %d %v", n, err)
	}
	now = now.Add(6 * time.Minute)
	server.FastForward(6 * time.Minute)
	server.SetTime(now)
	if _, ok, err := store.AcquireDemand(ctx, state, "other-group", now, opts); ok || !errors.Is(err, ErrStandbyExhausted) {
		t.Fatalf("repeated standby after GC: %v %v", ok, err)
	}
	rerouted := state
	rerouted.DispatchRevision++
	rerouted.CapabilityHash = ""
	if _, ok, err := store.AcquireDemand(ctx, rerouted, "rerouted", now, opts); ok || !errors.Is(err, ErrStandbyExhausted) {
		t.Fatalf("routing reset standby: %v %v", ok, err)
	}
	opts.LastSuccessAt = now
	acquired = mustDemand(t, store, state, "new-evidence", now, opts)
	if err := store.CommitDemand(ctx, acquired, "new-evidence", Deferred, now); err != nil {
		t.Fatal(err)
	}
	acquired = mustDemand(t, store, state, "emergency", now, emergency)
	if err := store.CommitDemand(ctx, acquired, "emergency", CompleteSuccess, now); err != nil {
		t.Fatal(err)
	}
	if got, err := client.Get(ctx, keys.sourceReady(state.CapabilityKey)).Result(); err != nil || got != "1" {
		t.Fatalf("source readiness: %s %v", got, err)
	}
	if n, err := client.Exists(ctx, keys.State(hash)).Result(); err != nil || n != 0 {
		t.Fatalf("manufactured circuit: %d %v", n, err)
	}
}

func TestDemandStandbyIdentitySurvivesNotes(t *testing.T) {
	ctx := t.Context()
	store, server, _, _ := newWoRedisStore(t)
	now := time.Unix(12345, 0).UTC()
	server.SetTime(now)
	state := demandState(t, now)
	// The path never succeeded. Its identity must distinguish an edited
	// connection from an unrelated account revision in every group.
	opts := DemandOptions{ConfigRevision: 2, PathIdentity: "origin"}
	acquired := mustDemand(t, store, state, "first", now, opts)
	if err := store.CommitDemand(ctx, acquired, "first", UpstreamNotComplete, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Minute)
	server.FastForward(6 * time.Minute)
	server.SetTime(now)
	opts.ConfigRevision++
	if _, ok, err := store.AcquireDemand(ctx, state, "notes", now, opts); ok || !errors.Is(err, ErrStandbyExhausted) {
		t.Fatalf("notes reset exhausted standby: %v %v", ok, err)
	}
	opts.PathIdentity = "different-connection"
	acquired = mustDemand(t, store, state, "changed", now, opts)
	if err := store.CommitDemand(ctx, acquired, "changed", Deferred, now); err != nil {
		t.Fatal(err)
	}
}

func TestDemandAuxiliaryFailureAndOrdinaryRecovery(t *testing.T) {
	ctx := context.Background()
	store, server, client, keys := newWoRedisStore(t)
	now := time.Unix(12345, 0).UTC()
	server.SetTime(now)
	state := demandState(t, now)
	opts := DemandOptions{Auxiliary: true, ConfigRevision: 2}
	acquired := mustDemand(t, store, state, "aux", now, opts)
	if err := store.CommitDemand(ctx, acquired, "aux", UpstreamNotComplete, now); err != nil {
		t.Fatal(err)
	}
	if n, err := client.Get(ctx, keys.Prefix+":capacity").Int(); err != nil || n != 1 {
		t.Fatalf("capacity: %d %v", n, err)
	}
	if _, ok, err := store.AcquireDemand(ctx, state, "early", now, DemandOptions{Emergency: true}); err != nil || ok {
		t.Fatalf("bypassed ordinary retry: %v %v", ok, err)
	}
	now = now.Add(5 * time.Second)
	server.SetTime(now)
	states, err := store.ListDue(ctx, now, 10)
	if err != nil || len(states) != 1 || states[0].Phase != Open || states[0].BackoffAttempt != 1 {
		t.Fatalf("ordinary queue: %#v %v", states, err)
	}
	acquired = mustDemand(t, store, state, "urgent", now, DemandOptions{Emergency: true})
	if _, status, err := store.Acquire(ctx, states[0], "regular", false, false); err != nil || status != LeaseMismatch {
		t.Fatalf("duplicate dispatch: %s %v", status, err)
	}
	if err := store.CommitDemand(ctx, acquired, "urgent", UpstreamNotComplete, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	server.SetTime(now)
	states, err = store.ListDue(ctx, now, 10)
	if err != nil || len(states) != 1 || states[0].BackoffAttempt != 2 {
		t.Fatalf("ordinary continuation: %#v %v", states, err)
	}
	regular, status, err := store.Acquire(ctx, states[0], "regular", false, false)
	if err != nil || status != Applied {
		t.Fatalf("regular: %s %v", status, err)
	}
	if _, ok, err := store.AcquireDemand(ctx, state, "peer", now, DemandOptions{Emergency: true}); err != nil || ok {
		t.Fatalf("demand against regular: %v %v", ok, err)
	}
	result, status := Settle(regular, RecoveryResult{Generation: regular.Generation, DispatchRevision: regular.DispatchRevision, LeaseID: "regular", Outcome: CompleteSuccess, ObservedAt: now})
	if status != Applied {
		t.Fatal(status)
	}
	if status, err := store.Commit(ctx, regular, result, "regular"); err != nil || status != Applied {
		t.Fatalf("regular settle: %s %v", status, err)
	}
	if got, err := client.Get(ctx, keys.sourceReady(state.CapabilityKey)).Result(); err != nil || got != "1" {
		t.Fatalf("ordinary success source readiness: %s %v", got, err)
	}
}

func TestDemandRejectsConcurrentFailureBeforeProjection(t *testing.T) {
	ctx := context.Background()
	store, server, client, keys := newWoRedisStore(t)
	now := time.Unix(12345, 0).UTC()
	server.SetTime(now)
	state := demandState(t, now)
	acquired := mustDemand(t, store, state, "aux", now, DemandOptions{Auxiliary: true})
	seedState(t, ctx, client, keys, state)
	if ok, err := store.LeaseCurrent(ctx, acquired, "aux"); err != nil || ok {
		t.Fatalf("obsolete fence: %v %v", ok, err)
	}
	if err := store.CommitDemand(ctx, acquired, "aux", CompleteSuccess, now); err == nil {
		t.Fatal("overwrote newer failure")
	}
	expected, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.Get(ctx, keys.State(state.CapabilityHash)).Result(); err != nil || got != string(expected) {
		t.Fatalf("new failure overwritten: %v", err)
	}
	if n, err := client.Exists(ctx, keys.sourceReady(state.CapabilityKey)).Result(); err != nil || n != 0 {
		t.Fatalf("false readiness: %d %v", n, err)
	}
}
