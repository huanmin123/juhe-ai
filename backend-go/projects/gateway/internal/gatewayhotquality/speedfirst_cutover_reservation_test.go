package gatewayhotquality

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type cutoverAcquireCall struct {
	accountID        string
	concurrencyLimit int
	request          AccountConcurrencyAcquireRequest
}

func TestReserveSpeedFirstCutoverTargetAcquiresFirstAvailable(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	ctx := context.Background()
	var mu sync.Mutex
	var calls []cutoverAcquireCall
	released := 0
	acquirer := func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, cutoverAcquireCall{accountID, concurrencyLimit, request})
		if accountID == "credential-2" {
			return AccountConcurrencySlot{Key: "target-2", Lane: AccountConcurrencyLaneText, Release: func() { mu.Lock(); released++; mu.Unlock() }}, true, nil
		}
		return AccountConcurrencySlot{}, false, nil
	}
	targets := []GatewayAccountConcurrencyLimitIdentity{
		{ID: "target-1", ConcurrencyLimit: 5},
		{ID: "target-2", CredentialSourceAccountID: "credential-2", ConcurrencyLimit: 7},
	}
	reservation, err := ReserveSpeedFirstCutoverTarget(ctx, SpeedFirstCutoverReservationInput{
		SlowAccountID: "slow",
		Targets:       targets,
		Lane:          AccountConcurrencyLaneText,
		SlotAcquirer:  acquirer,
	})
	if err != nil || reservation == nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
	// the first target is tried via its credential-source account key
	mu.Lock()
	if len(calls) != 2 || calls[0].accountID != "target-1" || calls[1].accountID != "credential-2" || calls[1].concurrencyLimit != 7 {
		mu.Unlock()
		t.Fatalf("calls = %+v", calls)
	}
	mu.Unlock()
	if reservation.TargetAccountID() != "target-2" {
		t.Fatalf("target = %s", reservation.TargetAccountID())
	}

	// one-shot slot transfer to the matching account only
	slot, ok := reservation.TakeForAccount(GatewayAccountConcurrencyLimitIdentity{ID: "other"})
	if ok {
		t.Fatalf("wrong account must not take the slot")
	}
	slot, ok = reservation.TakeForAccount(GatewayAccountConcurrencyLimitIdentity{ID: "target-2"})
	if !ok || slot.Key != "target-2" || slot.Lane != AccountConcurrencyLaneText {
		t.Fatalf("slot = %+v ok = %v", slot, ok)
	}
	if _, ok := reservation.TakeForAccount(GatewayAccountConcurrencyLimitIdentity{ID: "target-2"}); ok {
		t.Fatalf("slot must be single-use")
	}
	if !reservation.Consumed() {
		t.Fatalf("consumed flag must be set")
	}

	// reservation release is idempotent and shared with the transferred slot
	reservation.Release()
	reservation.Release()
	mu.Lock()
	defer mu.Unlock()
	if released != 1 {
		t.Fatalf("released = %d", released)
	}
}

func TestSpeedFirstCutoverReservationAbortUnconsumedRefunds(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	released, refunded := 0, 0
	SetSpeedFirstCutoverSlotAcquirerForTest(func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		return AccountConcurrencySlot{
			Key:           accountID,
			Lane:          AccountConcurrencyLaneText,
			Release:       func() { released++ },
			ReleaseUnused: func() { refunded++ },
		}, true, nil
	})
	reservation, err := ReserveSpeedFirstCutoverTarget(context.Background(), SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "t", ConcurrencyLimit: 1}},
		Lane:    AccountConcurrencyLaneText,
	})
	if err != nil || reservation == nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
	reservation.Abort()
	reservation.Abort()
	reservation.Release()
	if released != 0 || refunded != 1 {
		t.Fatalf("unconsumed abort: released=%d refunded=%d", released, refunded)
	}
}

func TestSpeedFirstCutoverReservationAbortConsumedLeavesSlotToEngine(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	released, refunded := 0, 0
	SetSpeedFirstCutoverSlotAcquirerForTest(func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		return AccountConcurrencySlot{
			Key:           accountID,
			Lane:          AccountConcurrencyLaneText,
			Release:       func() { released++ },
			ReleaseUnused: func() { refunded++ },
		}, true, nil
	})
	reservation, err := ReserveSpeedFirstCutoverTarget(context.Background(), SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "t", ConcurrencyLimit: 1}},
		Lane:    AccountConcurrencyLaneText,
	})
	if err != nil || reservation == nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
	slot, ok := reservation.TakeForAccount(GatewayAccountConcurrencyLimitIdentity{ID: "t"})
	if !ok {
		t.Fatal("take must succeed")
	}
	reservation.Abort()
	if released != 0 || refunded != 0 {
		t.Fatalf("consumed abort must not touch engine slot: released=%d refunded=%d", released, refunded)
	}
	// 引擎未出站释放：预留转交的槽幂等释放并退还 RPM。
	slot.ReleaseUnused()
	slot.ReleaseUnused()
	if released != 0 || refunded != 1 {
		t.Fatalf("consumed unused: released=%d refunded=%d", released, refunded)
	}
}

func TestSpeedFirstCutoverReservationTransferredReleaseOnlyConcurrency(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	released, refunded := 0, 0
	SetSpeedFirstCutoverSlotAcquirerForTest(func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		return AccountConcurrencySlot{
			Key:           accountID,
			Lane:          AccountConcurrencyLaneText,
			Release:       func() { released++ },
			ReleaseUnused: func() { refunded++ },
		}, true, nil
	})
	reservation, err := ReserveSpeedFirstCutoverTarget(context.Background(), SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "t", ConcurrencyLimit: 1}},
		Lane:    AccountConcurrencyLaneText,
	})
	if err != nil || reservation == nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
	slot, ok := reservation.TakeForAccount(GatewayAccountConcurrencyLimitIdentity{ID: "t"})
	if !ok {
		t.Fatal("take must succeed")
	}
	slot.Release()
	slot.ReleaseUnused()
	if released != 1 || refunded != 0 {
		t.Fatalf("dispatched release: released=%d refunded=%d", released, refunded)
	}
}

func TestReserveSpeedFirstCutoverTargetImageLaneLimit(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	ctx := context.Background()
	var mu sync.Mutex
	var request AccountConcurrencyAcquireRequest
	SetSpeedFirstCutoverSlotAcquirerForTest(func(ctx context.Context, accountID string, concurrencyLimit int, req AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		mu.Lock()
		request = req
		mu.Unlock()
		return AccountConcurrencySlot{Key: accountID, Lane: AccountConcurrencyLaneImage, Release: func() {}}, true, nil
	})
	reservation, err := ReserveSpeedFirstCutoverTarget(ctx, SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "t", ConcurrencyLimit: 10}},
		Lane:    AccountConcurrencyLaneImage,
	})
	if err != nil || reservation == nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if request.Lane != AccountConcurrencyLaneImage || request.ImageLaneLimit != 10 {
		t.Fatalf("request = %+v", request)
	}
}

func TestReserveSpeedFirstCutoverTargetNoAcquisition(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	ctx := context.Background()
	acquirer := func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		return AccountConcurrencySlot{}, false, nil
	}
	reservation, err := ReserveSpeedFirstCutoverTarget(ctx, SpeedFirstCutoverReservationInput{
		Targets:      []GatewayAccountConcurrencyLimitIdentity{{ID: "t", ConcurrencyLimit: 1}},
		Lane:         AccountConcurrencyLaneText,
		SlotAcquirer: acquirer,
	})
	if err != nil || reservation != nil {
		t.Fatalf("reservation = %+v, err = %v", reservation, err)
	}
}

func TestReserveSpeedFirstCutoverTargetAcquirerError(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	ctx := context.Background()
	released := 0
	SetSpeedFirstCutoverSlotAcquirerForTest(func(ctx context.Context, accountID string, concurrencyLimit int, request AccountConcurrencyAcquireRequest) (AccountConcurrencySlot, bool, error) {
		if accountID == "boom" {
			return AccountConcurrencySlot{}, false, errors.New("redis down")
		}
		return AccountConcurrencySlot{Key: accountID, Release: func() { released++ }}, true, nil
	})
	_, err := ReserveSpeedFirstCutoverTarget(ctx, SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "boom"}},
		Lane:    AccountConcurrencyLaneText,
	})
	if err == nil || err.Error() != "redis down" {
		t.Fatalf("err = %v", err)
	}
	if released != 0 {
		t.Fatalf("failed acquisition must not own a slot: released = %d", released)
	}
}

func TestReserveSpeedFirstCutoverTargetMissingAcquirer(t *testing.T) {
	t.Cleanup(ClearSpeedFirstCutoverReservationsForTest)
	if _, err := ReserveSpeedFirstCutoverTarget(context.Background(), SpeedFirstCutoverReservationInput{
		Targets: []GatewayAccountConcurrencyLimitIdentity{{ID: "t"}},
		Lane:    AccountConcurrencyLaneText,
	}); err == nil || err.Error() != "热质量切换预留缺少并发槽获取器" {
		t.Fatalf("err = %v", err)
	}
}

func TestSpeedFirstCutoverBudgetSnapshotAlwaysEmpty(t *testing.T) {
	if snapshot := SpeedFirstCutoverBudgetSnapshot(); len(snapshot) != 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestEffectiveImageLaneConcurrencyLimit(t *testing.T) {
	// 图片 lane 不再有分组级上限（普通分组可选调度策略设计 §3.4）：始终返回
	// 账户硬并发上限，策略参数只保留签名兼容。
	testCases := []struct {
		name   string
		limit  int
		policy gatewayruntimecache.GroupSchedulingPolicy
		want   int
	}{
		{"hard limit", 10, gatewayruntimecache.GroupSchedulingPolicy{}, 10},
		{"policy does not cap", 10, gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 3}, 10},
		{"invalid hard limit falls back", 0, gatewayruntimecache.GroupSchedulingPolicy{}, 1},
		{"oversized hard limit falls back", 2_000_000, gatewayruntimecache.GroupSchedulingPolicy{}, 1},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := EffectiveImageLaneConcurrencyLimit(testCase.limit, testCase.policy); got != testCase.want {
				t.Fatalf("limit = %d, want %d", got, testCase.want)
			}
		})
	}
}
