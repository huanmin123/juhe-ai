package gatewayhotquality

import (
	"context"
	"errors"
	"sync"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// Speed-first cutover reservation mirroring
// backend/src/modules/gateway/runtime/speed-first-cutover-reservation.service.ts.
// The Node account-concurrency slot acquirer (shared infra, not yet migrated)
// is a port here; effectiveImageLaneConcurrencyLimit is mirrored locally off
// gatewayruntimecache.GroupSchedulingPolicy (same map shape as
// domain/types.ts GroupSchedulingPolicy).

// AccountConcurrencyLane mirrors AccountConcurrencyLane.
type AccountConcurrencyLane = string

// Lanes (mirror the Node union).
const (
	AccountConcurrencyLaneText  AccountConcurrencyLane = "text"
	AccountConcurrencyLaneImage AccountConcurrencyLane = "image"
)

// GatewayAccountConcurrencyLimitIdentity mirrors
// GatewayAccountConcurrencyLimitIdentity (dispatch/account-concurrency-identity).
type GatewayAccountConcurrencyLimitIdentity struct {
	ID                        string
	CredentialSourceAccountID string
	ConcurrencyLimit          int
}

// AccountConcurrencySlot is the port view of a held concurrency slot (Node
// AccountConcurrencySlot: acquired + release + lane metadata).
type AccountConcurrencySlot struct {
	Key     string
	Lane    AccountConcurrencyLane
	Release func()
	// ReleaseUnused 释放「本槽从未真实出站即释放」的槽位，并在同一窗口退还
	// 占槽时预记的 1 次 RPM（T303②/T301，AI 账户每分钟请求上限设计
	// §4.1/§4.4）。nil 表示驱动未接退还语义（测试装配），退回只释放并发。
	ReleaseUnused func()
	// ReleaseUnusedRetryRPM 释放槽并按本次续次消费的窗口退还 RPM。
	ReleaseUnusedRetryRPM func(resetAtMs int64)
}

// AccountConcurrencyAcquireRequest carries the lane request (Node passes the
// lane object as third argument).
type AccountConcurrencyAcquireRequest struct {
	Lane           AccountConcurrencyLane
	ImageLaneLimit int // only meaningful when Lane == image
}

// SpeedFirstCutoverSlotAcquirer mirrors tryAcquireAccountConcurrencyAsync.
// Acquired=false means the target is at capacity; the returned slot is only
// meaningful when acquired.
type SpeedFirstCutoverSlotAcquirer func(
	ctx context.Context,
	accountConcurrencyAccountID string,
	concurrencyLimit int,
	request AccountConcurrencyAcquireRequest,
) (AccountConcurrencySlot, bool, error)

var cutoverSlotAcquirerForTest SpeedFirstCutoverSlotAcquirer

// SetSpeedFirstCutoverSlotAcquirerForTest mirrors
// setSpeedFirstCutoverSlotAcquirerForTest (overrides the input acquirer).
func SetSpeedFirstCutoverSlotAcquirerForTest(acquirer SpeedFirstCutoverSlotAcquirer) {
	cutoverSlotAcquirerForTest = acquirer
}

// SpeedFirstCutoverReservationInput mirrors the
// reserveSpeedFirstCutoverTarget argument object. SlotAcquirer replaces the
// Node default import of tryAcquireAccountConcurrencyAsync (composition-root
// wiring).
type SpeedFirstCutoverReservationInput struct {
	SystemAccountID       string
	RouteStrategyID       string
	GroupID               string
	SlowAccountID         string
	Targets               []GatewayAccountConcurrencyLimitIdentity
	Lane                  AccountConcurrencyLane
	GroupSchedulingPolicy gatewayruntimecache.GroupSchedulingPolicy
	SlotAcquirer          SpeedFirstCutoverSlotAcquirer
}

// SpeedFirstCutoverReservation mirrors SpeedFirstCutoverReservation.
type SpeedFirstCutoverReservation struct {
	targetAccountID string

	mu             sync.Mutex
	consumed       bool
	released       bool
	underlyingSlot AccountConcurrencySlot
	reservedSlot   AccountConcurrencySlot
}

// TargetAccountID mirrors the readonly targetAccountId field.
func (reservation *SpeedFirstCutoverReservation) TargetAccountID() string {
	return reservation.targetAccountID
}

// Consumed mirrors the `consumed` getter.
func (reservation *SpeedFirstCutoverReservation) Consumed() bool {
	reservation.mu.Lock()
	defer reservation.mu.Unlock()
	return reservation.consumed
}

// TakeForAccount mirrors takeForAccount: one-shot slot transfer to the target
// account only.
func (reservation *SpeedFirstCutoverReservation) TakeForAccount(account GatewayAccountConcurrencyLimitIdentity) (AccountConcurrencySlot, bool) {
	reservation.mu.Lock()
	defer reservation.mu.Unlock()
	if reservation.consumed || reservation.released || account.ID != reservation.targetAccountID {
		return AccountConcurrencySlot{}, false
	}
	reservation.consumed = true
	return reservation.reservedSlot, true
}

// cutoverReservationReleaseMode 区分预留释放的两阶段语义（T301）：
//   - release：已派发/已交给引擎的槽只释放并发，不退还 RPM；
//   - abort：换代/收尾中止未消费的预留，释放槽并在同一窗口退还预记 RPM；
//     已被引擎 take 时槽所有权不在预留方，本模式必须不动该槽；
//   - unused：引擎包装在「已 take 但未真实出站」释放时调用，释放并退还。
type cutoverReservationReleaseMode int

const (
	cutoverReservationRelease cutoverReservationReleaseMode = iota
	cutoverReservationAbort
	cutoverReservationUnused
	cutoverReservationUnusedRetryRPM
)

// Release mirrors release (idempotent): it releases the underlying acquired
// slot exactly once, no matter whether the caller uses the reservation or the
// transferred slot handle. 已派发/已转移的槽按设计只退并发，RPM 视为消耗。
func (reservation *SpeedFirstCutoverReservation) Release() {
	reservation.finish(cutoverReservationRelease, 0)
}

// Abort 中止一个尚未被引擎 TakeForAccount 的预留（T301）：释放槽位并在同一
// 窗口退还占槽预记的 1 次 RPM，避免换代/收尾丢弃的预留永久占用频次额度。
// 已消费（TakeForAccount 成功）时槽所有权属于引擎，本方法不动槽也不退还，
// 由引擎按真实出站与否选择 Release/ReleaseUnused。幂等。
func (reservation *SpeedFirstCutoverReservation) Abort() {
	reservation.finish(cutoverReservationAbort, 0)
}

// ReleaseUnused 释放一个已被引擎 take、但尚未发生真实出站的槽（T301/T303②）：
// 释放槽位并退还占槽预记的 1 次 RPM。由引擎的未出站释放包装调用；幂等。
func (reservation *SpeedFirstCutoverReservation) ReleaseUnused() {
	reservation.finish(cutoverReservationUnused, 0)
}

// ReleaseUnusedRetryRPM 释放已 take 的槽并退还未出站的续次消费。
func (reservation *SpeedFirstCutoverReservation) ReleaseUnusedRetryRPM(resetAtMs int64) {
	reservation.finish(cutoverReservationUnusedRetryRPM, resetAtMs)
}

func (reservation *SpeedFirstCutoverReservation) finish(mode cutoverReservationReleaseMode, resetAtMs int64) {
	reservation.mu.Lock()
	if reservation.released {
		reservation.mu.Unlock()
		return
	}
	if mode == cutoverReservationAbort && reservation.consumed {
		// 已 take：槽所有权已转移，abort 方不得释放或退还。
		reservation.mu.Unlock()
		return
	}
	reservation.released = true
	slot := reservation.underlyingSlot
	reservation.mu.Unlock()
	if mode == cutoverReservationUnusedRetryRPM && slot.ReleaseUnusedRetryRPM != nil {
		slot.ReleaseUnusedRetryRPM(resetAtMs)
		return
	}
	if (mode == cutoverReservationAbort || mode == cutoverReservationUnused) && slot.ReleaseUnused != nil {
		slot.ReleaseUnused()
		return
	}
	if slot.Release != nil {
		slot.Release()
	}
}

// ReserveSpeedFirstCutoverTarget mirrors reserveSpeedFirstCutoverTarget.
func ReserveSpeedFirstCutoverTarget(ctx context.Context, input SpeedFirstCutoverReservationInput) (*SpeedFirstCutoverReservation, error) {
	slotAcquirer := cutoverSlotAcquirerForTest
	if slotAcquirer == nil {
		slotAcquirer = input.SlotAcquirer
	}
	if slotAcquirer == nil {
		return nil, errors.New("热质量切换预留缺少并发槽获取器")
	}
	var acquiredSlot *AccountConcurrencySlot
	ownershipTransferred := false
	defer func() {
		if !ownershipTransferred && acquiredSlot != nil && acquiredSlot.Release != nil {
			acquiredSlot.Release()
		}
	}()
	for _, target := range input.Targets {
		request := AccountConcurrencyAcquireRequest{Lane: input.Lane}
		if input.Lane == AccountConcurrencyLaneImage {
			request.ImageLaneLimit = EffectiveImageLaneConcurrencyLimit(target.ConcurrencyLimit, input.GroupSchedulingPolicy)
		}
		slot, acquired, err := slotAcquirer(ctx, gatewayAccountConcurrencyAccountID(target), target.ConcurrencyLimit, request)
		if err != nil {
			return nil, err
		}
		if !acquired {
			continue
		}
		acquiredSlot = &slot
		reservation := createCutoverReservation(target, slot)
		ownershipTransferred = true
		return reservation, nil
	}
	return nil, nil
}

// ClearSpeedFirstCutoverReservationsForTest mirrors
// clearSpeedFirstCutoverReservationsForTest.
func ClearSpeedFirstCutoverReservationsForTest() {
	cutoverSlotAcquirerForTest = nil
}

// SpeedFirstCutoverBudgetSnapshot mirrors speedFirstCutoverBudgetSnapshot
// (kept for regression consumers that assert no process-local cutover gate
// remains).
func SpeedFirstCutoverBudgetSnapshot() []struct {
	Key    string
	Active int
} {
	return nil
}

func createCutoverReservation(
	target GatewayAccountConcurrencyLimitIdentity,
	slot AccountConcurrencySlot,
) *SpeedFirstCutoverReservation {
	reservation := &SpeedFirstCutoverReservation{targetAccountID: target.ID}
	reservation.underlyingSlot = slot
	reservation.reservedSlot = AccountConcurrencySlot{
		Key:                   slot.Key,
		Lane:                  slot.Lane,
		Release:               reservation.Release,
		ReleaseUnused:         reservation.ReleaseUnused,
		ReleaseUnusedRetryRPM: reservation.ReleaseUnusedRetryRPM,
	}
	return reservation
}

// gatewayAccountConcurrencyAccountID mirrors gatewayAccountConcurrencyAccountId
// (dispatch/account-concurrency-identity): the credential source account wins
// over the account id (normalized).
func gatewayAccountConcurrencyAccountID(target GatewayAccountConcurrencyLimitIdentity) string {
	normalized := trimSpace(target.CredentialSourceAccountID)
	if normalized != "" {
		return normalized
	}
	return target.ID
}

// EffectiveImageLaneConcurrencyLimit returns the account hard limit. The
// retired high_concurrency imageLaneMaxConcurrency override is gone; ordinary
// groups have no group-level image lane cap.
func EffectiveImageLaneConcurrencyLimit(accountConcurrencyLimit int, policy gatewayruntimecache.GroupSchedulingPolicy) int {
	return boundedPositiveInteger(accountConcurrencyLimit, 1, 1_000_000)
}

func boundedPositiveInteger(value int, fallback int, maximum int) int {
	if value < 1 || value > maximum {
		return fallback
	}
	return value
}
