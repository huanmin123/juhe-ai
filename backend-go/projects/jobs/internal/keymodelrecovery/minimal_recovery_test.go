package keymodelrecovery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestChatRecoverySharedSourceLimit(t *testing.T) {
	store, server, client, keys := newWoRedisStore(t)
	peer, err := OpenRedisStore(RedisConfig{Enabled: true, URL: "redis://" + server.Addr() + "/0", Namespace: "wo-space"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	ctx := context.Background()
	now := time.Unix(10000, 0).UTC()
	server.SetTime(now)
	first := woOpenState(t, "first-model")
	first.RetryAt, first.LastObservedAt = now, now.Add(-time.Minute)
	other := first
	other.CapabilityHash, other.ClientModel = "other-model", "other"
	for _, state := range []State{first, other} {
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(now.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	acquired, status, err := store.Acquire(ctx, first, "first", false, false)
	if err != nil || status != Applied {
		t.Fatalf("first: %s %v", status, err)
	}
	if _, status, err := peer.Acquire(ctx, other, "blocked", false, false); err != nil || status != NotDue {
		t.Fatalf("concurrent second: %s %v", status, err)
	}
	deferred, status := Settle(acquired, RecoveryResult{Generation: acquired.Generation, DispatchRevision: acquired.DispatchRevision, LeaseID: "first", Outcome: Deferred, ObservedAt: now})
	if status != Applied {
		t.Fatal(status)
	}
	if status, err := store.Commit(ctx, acquired, deferred, "first"); err != nil || status != Applied {
		t.Fatalf("defer: %s %v", status, err)
	}
	if _, status, err := store.Acquire(ctx, first, "too-early", false, false); err != nil || status != NotDue {
		t.Fatalf("deferred reacquire: %s %v", status, err)
	}
	if _, status, err := peer.Acquire(ctx, other, "second", false, false); err != nil || status != Applied {
		t.Fatalf("second: %s %v", status, err)
	}
}

func TestRedisLeaseRejectsSupersededEvidence(t *testing.T) {
	for name, mutate := range map[string]func(*State){
		"manual_clear":   func(s *State) { s.Phase, s.Lease = Closed, nil },
		"later_failure":  func(s *State) { s.LastObservedAt = s.LastObservedAt.Add(time.Millisecond) },
		"new_generation": func(s *State) { s.Generation++ },
		"new_revision":   func(s *State) { s.DispatchRevision++ },
	} {
		t.Run(name, func(t *testing.T) {
			store, server, client, keys := newWoRedisStore(t)
			ctx := context.Background()
			state := woOpenState(t, "superseded")
			now := state.RetryAt.Add(time.Second)
			server.SetTime(now)
			seedState(t, ctx, client, keys, state)
			acquired, status, err := store.Acquire(ctx, state, "owner", false, false)
			if err != nil || status != Applied {
				t.Fatalf("acquire: %s %v", status, err)
			}
			if ok, err := store.LeaseCurrent(ctx, acquired, "owner"); err != nil || !ok {
				t.Fatalf("ownership: %v %v", ok, err)
			}
			result, status := Settle(acquired, RecoveryResult{Generation: acquired.Generation, DispatchRevision: acquired.DispatchRevision, LeaseID: "owner", Outcome: CompleteSuccess, ObservedAt: now})
			if status != Applied {
				t.Fatal(status)
			}
			newer := acquired
			mutate(&newer)
			seedState(t, ctx, client, keys, newer)
			if ok, err := store.LeaseCurrent(ctx, acquired, "owner"); err != nil || ok {
				t.Fatalf("stale ownership: %v %v", ok, err)
			}
			if ok, err := store.Renew(ctx, acquired, "owner"); err != nil || ok {
				t.Fatalf("stale renew: %v %v", ok, err)
			}
			if status, err := store.Commit(ctx, acquired, result, "owner"); err != nil || status != Stale {
				t.Fatalf("stale commit: %s %v", status, err)
			}
			expected, err := json.Marshal(newer)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := client.Get(ctx, keys.State(state.CapabilityHash)).Result(); err != nil || got != string(expected) {
				t.Fatalf("new evidence overwritten: %v", err)
			}
		})
	}
}

func TestRedisDormantRetainedWithoutRetry(t *testing.T) {
	store, server, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	state := woOpenState(t, "dormant")
	seedState(t, ctx, client, keys, state)
	if err := client.Set(ctx, keys.Prefix+":capacity", 1, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	for attempt := 1; attempt <= 4; attempt++ {
		now = state.RetryAt.Add(time.Millisecond)
		server.SetTime(now)
		acquired, status, err := store.Acquire(ctx, state, "owner", false, false)
		if err != nil || status != Applied {
			t.Fatalf("acquire %d: %s %v", attempt, status, err)
		}
		state, status = Settle(acquired, RecoveryResult{Generation: acquired.Generation, DispatchRevision: acquired.DispatchRevision, LeaseID: "owner", Outcome: UpstreamNotComplete, ObservedAt: now})
		if status != Applied {
			t.Fatal(status)
		}
		if status, err := store.Commit(ctx, acquired, state, "owner"); err != nil || status != Applied {
			t.Fatalf("commit %d: %s %v", attempt, status, err)
		}
		if attempt < 4 {
			if got, err := client.ZScore(ctx, keys.Due(), state.CapabilityHash).Result(); err != nil || int64(got) != state.RetryAt.UnixMilli() {
				t.Fatalf("retry %d: %v %v", attempt, got, err)
			}
		}
	}
	if state.Phase != Dormant {
		t.Fatalf("phase=%s", state.Phase)
	}
	if _, err := client.ZScore(ctx, keys.Due(), state.CapabilityHash).Result(); err != redis.Nil {
		t.Fatalf("dormant due: %v", err)
	}
	server.SetTime(now.Add(5*time.Minute - time.Second))
	if n, err := store.CleanClosed(ctx, 10); err != nil || n != 0 {
		t.Fatalf("early cleanup: %d %v", n, err)
	}
	server.SetTime(now.Add(5*time.Minute + time.Second))
	if _, status, err := store.Acquire(ctx, state, "too-late", false, false); err != nil || status != NotDue {
		t.Fatalf("retry dormant: %s %v", status, err)
	}
	if n, err := store.CleanClosed(ctx, 10); err != nil || n != 1 {
		t.Fatalf("expired cleanup: %d %v", n, err)
	}
	if n, err := client.Exists(ctx, keys.State(state.CapabilityHash)).Result(); err != nil || n != 0 {
		t.Fatalf("retained state: %d %v", n, err)
	}
	if n, err := client.Get(ctx, keys.Prefix+":capacity").Int(); err != nil || n != 0 {
		t.Fatalf("capacity: %d %v", n, err)
	}
}
