package gatewaydispatch

import (
	"context"
	"testing"
)

type participantStore struct {
	fixedPollConcurrencyStore
	ids  []string
	left int
}

func (s *participantStore) TryAcquireAsync(ctx context.Context, id string, limit int, opts AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	s.ids = append(s.ids, opts.WaiterID)
	slot, err := s.fixedPollConcurrencyStore.TryAcquireAsync(ctx, id, limit, opts)
	if !slot.Acquired && opts.WaiterID != "" {
		slot.LeaveWait = func() { s.left++ }
	}
	return slot, err
}

func TestAcquireAccountConcurrencyWaiterLifecycle(t *testing.T) {
	for _, tt := range []struct {
		name              string
		budget            int64
		succeedAt, leaves int
	}{
		{"no-wait", 0, 2, 0},
		{"acquired", 10, 2, 0},
		{"expired", 10, 99, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newTestEngine(t)
			store := &participantStore{fixedPollConcurrencyStore: fixedPollConcurrencyStore{succeedAt: tt.succeedAt}}
			e.Concurrency = store
			_, _, _, err := e.acquireAccountConcurrencyWithShortRetryCore(context.Background(), context.Background(), "src", 1, 0, tt.budget, gatewayprotoLane("text"), nil, newTestCoordination(t).ServerRetryBudget, 5)
			if err != nil || store.left != tt.leaves || len(store.ids) == 0 || (tt.budget > 0 && len(store.ids) < 2) {
				t.Fatalf("calls=%d leaves=%d err=%v", len(store.ids), store.left, err)
			}
			for _, id := range store.ids {
				if (id != "") != (tt.budget > 0) || id != store.ids[0] {
					t.Fatalf("unstable waiter ID: %v", store.ids)
				}
			}
		})
	}
}
