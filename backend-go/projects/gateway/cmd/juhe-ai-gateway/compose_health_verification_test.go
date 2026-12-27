package main

import (
	"context"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	redis "github.com/redis/go-redis/v9"
)

func TestHealthVerificationSharesBusinessCapacity(t *testing.T) {
	now := int64(1_800_000)
	t.Run("memory", func(t *testing.T) {
		tracker := gatewayclientip.NewMemoryAccountConcurrency(t382Clock{&now})
		checkVerificationCapacity(t, tracker, tracker)
	})
	t.Run("redis-independent-clients", func(t *testing.T) {
		server := miniredis.RunT(t)
		newTracker := func() accountConcurrencyTracker {
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			tracker, err := gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{
				Client: client, Namespace: "verification-capacity", Clock: func() int64 { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			return tracker
		}
		checkVerificationCapacity(t, newTracker(), newTracker())
	})
}

func checkVerificationCapacity(t *testing.T, dispatch, verification accountConcurrencyTracker) {
	t.Helper()
	businessStore := newChainConcurrencyStore(dispatch)
	defer businessStore.stopHeartbeats()
	capacity := newChainConcurrencyStore(verification)
	defer capacity.stopHeartbeats()
	const id = "source"
	ctx := context.Background()
	business := func() gatewaydispatch.ConcurrencySlot {
		t.Helper()
		slot, err := businessStore.TryAcquireAsync(ctx, id, 1, gatewaydispatch.AccountConcurrencyAcquireOptions{Lane: "text", RPMLimit: 2})
		if err != nil {
			t.Fatal(err)
		}
		return slot
	}
	slot := business()
	if !slot.Acquired {
		t.Fatal("expected business slot")
	}
	if _, err := acquireVerificationSlot(ctx, capacity, id, 1, 2, time.Second); err == nil {
		t.Fatal("verification took occupied business slot")
	}
	slot.Release()
	release, err := acquireVerificationSlot(ctx, capacity, id, 1, 2, time.Second)
	if err != nil || business().Acquired {
		t.Fatalf("verification failed to block business: %v", err)
	}
	release(nil)
	// No actual outbound request, refund the reserved RPM.
	release, err = acquireVerificationSlot(ctx, capacity, id, 1, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	release(&accountquality.ProbeObservation{Evidence: accountquality.ProbeEvidence{HasRealUpstreamAttempt: true, UpstreamCompleted: true}})
	currents, err := businessStore.LoadCurrentAsync(ctx, []string{id})
	if err != nil || business().Acquired || currents[id] != 0 {
		t.Fatal("verification must consume RPM and free concurrency after completion")
	}
	if _, err := acquireVerificationSlot(ctx, capacity, id, 1, 2, time.Second); err == nil {
		t.Fatal("verification bypassed shared RPM")
	}
}

func TestHealthVerificationUncertainTerminationHoldsSlot(t *testing.T) {
	tracker := gatewayclientip.NewMemoryAccountConcurrency(nil)
	capacity := newChainConcurrencyStore(tracker)
	defer capacity.stopHeartbeats()
	release, err := acquireVerificationSlot(context.Background(), capacity, "source", 1, 0, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	release(&accountquality.ProbeObservation{Evidence: accountquality.ProbeEvidence{HasRealUpstreamAttempt: true, Canceled: true}})
	if tracker.CurrentAccountConcurrency("source", "") != 1 {
		t.Fatal("local cancellation released an uncertain remote slot immediately")
	}
	deadline := time.Now().Add(2 * time.Second)
	for tracker.CurrentAccountConcurrency("source", "") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("slot not released after hold")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
