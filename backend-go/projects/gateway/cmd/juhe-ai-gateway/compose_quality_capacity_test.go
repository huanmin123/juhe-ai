package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckowner"
)

func TestModelQualitySharesCapacityAndAccountsForEveryRequest(t *testing.T) {
	now := int64(1_800_000)
	capacity := newChainConcurrencyStore(gatewayclientip.NewMemoryAccountConcurrency(t382Clock{&now}))
	defer capacity.stopHeartbeats()
	ctx := context.Background()
	slot, err := capacity.TryAcquireAsync(ctx, "source", 1, gatewaydispatch.AccountConcurrencyAcquireOptions{Lane: "text", RPMLimit: 3})
	if err != nil || !slot.Acquired {
		t.Fatalf("business slot %v", err)
	}
	take := func() (func(bool), error) {
		return acquireModelQualityAttempt(ctx, capacity, "source", 1, 3, 50*time.Millisecond)
	}
	if _, err = take(); !errors.Is(err, modelcheckowner.ErrQualityCapacity) {
		t.Fatalf("busy account: %v", err)
	}
	slot.Release()
	done, err := take()
	if err != nil {
		t.Fatal(err)
	}
	done(false)
	if _, err = take(); !errors.Is(err, modelcheckowner.ErrQualityCapacity) {
		t.Fatalf("uncertain completion released early: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		done, err = take()
		if err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	done(true)
	if _, err = take(); !errors.Is(err, modelcheckowner.ErrQualityCapacity) {
		t.Fatalf("RPM not charged: %v", err)
	}
}
