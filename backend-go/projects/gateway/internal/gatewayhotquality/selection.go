package gatewayhotquality

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Hot quality candidate selection, mirroring
// backend/src/modules/gateway/routing/hot-quality-candidate-selection.ts.
// Fully deterministic: tier ordering plus cursor-based same-tier exploration
// fairness (Node has no randomness here, so no rng is injected).
//
// This file was migrated verbatim from internal/gatewayhybrid/hotquality.go
// when the hybrid_smart routing mode was removed; only the selection-view
// type names were adjusted to avoid the storage-layer names below
// (HotQualitySelectionSnapshot / HotQualitySelectionWindowSnapshot /
// SameTierExplorationDecisionState).

// HotQualityRoutingMode mirrors HotQualityRoutingMode.
type HotQualityRoutingMode = string

const (
	HotQualityModeCostFirst  = "cost_first"
	HotQualityModeSpeedFirst = "speed_first"
)

// HotQualityDispatchIntent mirrors HotQualityDispatchIntent.
type HotQualityDispatchIntent = string

const (
	DispatchIntentPrimaryService      = "primary_service"
	DispatchIntentSameTierExploration = "same_tier_exploration"
)

// Exploration credit constants (mirror the exported Node constants).
const (
	SameTierExplorationCreditPerEligibleDispatch = 0.05
	SameTierExplorationCreditCap                 = 1.0
	SameTierExplorationCreditCost                = 1.0
	SameTierExplorationTargetCooldownMs          = int64(60_000)
)

// GatewayAccountConfigurationTier mirrors GatewayAccountConfigurationTier.
type GatewayAccountConfigurationTier struct {
	ModelMatchRank       int
	FallbackEnabled      bool
	SuperPriorityEnabled bool
	Priority             int
	// 父子账户复合键（设计 §9.2）：族级键先于子账户键。独立账户把自身
	// fallback/super/priority 映射到 Family*，Child* 保持零值；族成员
	// Family* 取父表键、Child* 取子账户自身键。
	FamilyFallbackEnabled      bool
	FamilySuperPriorityEnabled bool
	FamilyTier                 int
	ChildFallbackEnabled       bool
	ChildSuperPriorityEnabled  bool
	ChildPriority              int
}

// HotQualitySelectionWindowSnapshot carries the window fields candidate
// selection reads (reduced view of HotQualityWindowSnapshot).
type HotQualitySelectionWindowSnapshot struct {
	QualityAttempts   int
	LastCompletedAtMs *int64
	LastFailureAtMs   *int64
}

// HotQualitySelectionSnapshot carries the snapshot fields candidate selection
// reads (reduced view of HotQualitySnapshot). CacheHitRate / WindowInputTokens
// hold the raw 24h cache-rate window injected at assembly time (section 8.1 of
// the cache-rate design doc); validity gating happens in the ordering-key
// materialization, not here.
type HotQualitySelectionSnapshot struct {
	Window5m               HotQualitySelectionWindowSnapshot
	Window10m              HotQualitySelectionWindowSnapshot
	Window30m              HotQualitySelectionWindowSnapshot
	EffectiveReliability   float64
	ReliabilityLevel       HotQualityReliabilityLevel
	SampleState            HotQualitySampleState
	FirstByteEwma5m        *float64
	FirstByteP95Bucket10m  *float64
	CacheHitRate           *float64
	CacheWindowInputTokens int64
}

// HotQualityCandidate mirrors HotQualityCandidate.
type HotQualityCandidate struct {
	AccountID          string
	AccountRuntimeKey  string
	RouteScopeKey      string
	ProtocolCode       string
	ConfigurationTier  GatewayAccountConfigurationTier
	StableBindingOrder int
	HotQuality         *HotQualitySelectionSnapshot
	LatencyDegraded    bool
	// SoftBusy 来自普通分组 defaultSoftConcurrency：只在本层内降权，
	// 不参与候选过滤/硬拒绝（契约 §3.1）。
	SoftBusy                   bool
	LastExplorationAttemptAtMs *int64
}

// SameTierExplorationDecisionState mirrors the decision-input view of
// SameTierExplorationState built from the stored pool state
// (same-tier-exploration-store.ts).
type SameTierExplorationDecisionState struct {
	Enabled                           bool
	EligibleFirstPrimaryDispatch      bool
	CreditAccrualAlreadyApplied       bool
	RequestAlreadyExplored            bool
	HasLeftHighestNormalTier          bool
	Credit                            float64
	Cursor                            int64
	NowMs                             int64
	KnownSampleStaleAfterMs           int64
	TargetInFlightRuntimeKeys         []string
	TargetCooldownUntilMsByRuntimeKey map[string]int64
}

// Same-tier exploration statuses (mirror the Node union).
const (
	ExplorationStatusNotConfigured             = "not_configured"
	ExplorationStatusDisabled                  = "disabled"
	ExplorationStatusNoPrimaryCandidate        = "no_primary_candidate"
	ExplorationStatusIneligiblePrimaryDispatch = "ineligible_primary_dispatch"
	ExplorationStatusRequestAlreadyExplored    = "request_already_explored"
	ExplorationStatusLeftHighestNormalTier     = "left_highest_normal_tier"
	ExplorationStatusFallbackTier              = "fallback_tier"
	ExplorationStatusInsufficientCredit        = "insufficient_credit"
	ExplorationStatusNoEligibleTarget          = "no_eligible_target"
	ExplorationStatusSelected                  = "selected"
)

// Selection reasons (mirror the Node union).
const (
	SelectionReasonNoCandidate         = "no_candidate"
	SelectionReasonRankedPrimary       = "ranked_primary"
	SelectionReasonSameTierExploration = "same_tier_exploration"
)

// SameTierExplorationExplanation mirrors SameTierExplorationExplanation;
// SelectedTargetAccountID stays empty when Node leaves it undefined.
type SameTierExplorationExplanation struct {
	Status                          string
	CreditBefore                    float64
	CreditAccrued                   float64
	CreditAfterAccrual              float64
	CreditSpendOnSuccessfulDispatch float64
	CreditAfterSuccessfulDispatch   float64
	CreditAfterFailedDispatch       float64
	CursorBefore                    int64
	CursorAfterSuccessfulDispatch   int64
	CursorAfterFailedDispatch       int64
	EligibleTargetAccountIDs        []string
	FairCursorPeerAccountIDs        []string
	SelectedTargetAccountID         string
}

// HotQualityCandidateOrderDetail is the per-candidate cache-rate/speed-order
// trace emitted in final sort order (section 5.6 of the cache-rate design
// doc): CacheHitRate is the window value (nil without valid data),
// CacheQuantum is the mode tier width quantum (cost_first 20pp / speed_first
// 10pp; -1 without valid data, never 0%) and SpeedQualified reports
// speed-qualified-set membership.
type HotQualityCandidateOrderDetail struct {
	AccountID      string
	CacheHitRate   *float64
	CacheQuantum   int
	SpeedQualified bool
}

// HotQualityCandidateSelectionExplanation mirrors
// HotQualityCandidateSelectionExplanation. The cache-rate block (section 5.6)
// exposes the ordering facts of the baseline primary's tier: SpeedBaseEwmaMs
// is the in-tier speed base (nil without any known EWMA), SpeedThresholdMs
// that tier's effective speed-qualification window W (0 — omitted downstream —
// when the tier has no known EWMA), CacheRateStale the passthrough
// snapshot-staleness marker and CacheRateEnabled whether the cache-rate tier
// key participated. CandidateOrderDetails lists every candidate in sort order.
type HotQualityCandidateSelectionExplanation struct {
	Mode                           HotQualityRoutingMode
	RouteScopeKey                  string
	SelectionReason                string
	BaselinePrimaryAccountID       string
	SelectedAccountID              string
	SelectedAccountRuntimeKey      string
	SelectedTierKey                string
	SelectedSampleState            HotQualitySampleState
	SelectedReliabilityLevel       HotQualityReliabilityLevel
	LatencyDegradedOverrideApplied bool
	QualityReorderedTierKeys       []string
	DuplicateRuntimeAccountIDs     []string
	SpeedBaseEwmaMs                *float64
	SpeedThresholdMs               int64
	CacheRateStale                 bool
	CacheRateEnabled               bool
	CandidateOrderDetails          []HotQualityCandidateOrderDetail
	Exploration                    SameTierExplorationExplanation
}

// HotQualityCandidateDecision mirrors HotQualityCandidateDecision; candidates
// keep their original generic payload via T.
type HotQualityCandidateDecision[T any] struct {
	SelectedCandidate        *T
	DispatchIntent           HotQualityDispatchIntent
	QualityOrderedCandidates []T
	OrderedCandidates        []T
	Explanation              HotQualityCandidateSelectionExplanation
}

// DecideHotQualityCandidateInput mirrors DecideHotQualityCandidateInput. Base
// projects each payload onto its HotQualityCandidate view (mirrors the TS
// generic constraint TCandidate extends HotQualityCandidate). The cache-rate
// block feeds the cache-rate-aware ordering: CacheRates keys physical account
// IDs to their 24h windows (nil = no snapshot data), CacheRateStale is the
// passthrough staleness marker for the explanation, and SpeedThresholdMs
// overrides the speed-qualification window W outright (0 resolves the
// mode-backed max(k × vBase, floor) window; the absolute ceiling always
// applies independently).
type DecideHotQualityCandidateInput[T any] struct {
	Mode             HotQualityRoutingMode
	RouteScopeKey    string
	Candidates       []T
	Base             func(T) HotQualityCandidate
	Exploration      *SameTierExplorationDecisionState
	CacheRates       map[string]CacheRateWindow
	CacheRateStale   bool
	SpeedThresholdMs int64
}

// indexedCandidate mirrors IndexedCandidate; identity comparisons in Node
// become original-index comparisons here. orderKey holds the scalar ordering
// keys materialized per tier before sorting (cacherate_keys.go).
type indexedCandidate[T any] struct {
	payload          T
	base             HotQualityCandidate
	originalIndex    int
	tierKey          string
	sampleState      HotQualitySampleState
	reliabilityLevel HotQualityReliabilityLevel
	orderKey         tierOrderKey
}

type explorationRankedCandidate[T any] struct {
	indexed                          *indexedCandidate[T]
	sampleRank                       int
	sampleGap                        int
	lastValidBusinessObservationAtMs int64
	lastExplorationAttemptAtMs       int64
}

// GatewayAccountConfigurationTierKey mirrors
// gatewayAccountConfigurationTierKey; invalid tier numbers raise the
// byte-identical RangeError messages.
func GatewayAccountConfigurationTierKey(tier GatewayAccountConfigurationTier) (string, error) {
	modelMatchRank, err := normalizedNonNegativeInteger(int64(tier.ModelMatchRank), "modelMatchRank")
	if err != nil {
		return "", err
	}
	familyTier, err := normalizedSafeInteger(int64(tier.FamilyTier), "familyTier")
	if err != nil {
		return "", err
	}
	childPriority, err := normalizedSafeInteger(int64(tier.ChildPriority), "childPriority")
	if err != nil {
		return "", err
	}
	familyFallback := 0
	if tier.FamilyFallbackEnabled {
		familyFallback = 1
	}
	familySuper := 0
	if tier.FamilySuperPriorityEnabled {
		familySuper = 1
	}
	childFallback := 0
	if tier.ChildFallbackEnabled {
		childFallback = 1
	}
	childSuper := 0
	if tier.ChildSuperPriorityEnabled {
		childSuper = 1
	}
	return "model=" + strconv.Itoa(int(modelMatchRank)) +
		"|familyFallback=" + strconv.Itoa(familyFallback) +
		"|familySuper=" + strconv.Itoa(familySuper) +
		"|familyTier=" + strconv.Itoa(int(familyTier)) +
		"|fallback=" + strconv.Itoa(childFallback) +
		"|super=" + strconv.Itoa(childSuper) +
		"|priority=" + strconv.Itoa(int(childPriority)), nil
}

// DecideHotQualityCandidate mirrors decideHotQualityCandidate.
func DecideHotQualityCandidate[T any](input DecideHotQualityCandidateInput[T]) (*HotQualityCandidateDecision[T], error) {
	routeScopeKey, err := requiredKey(input.RouteScopeKey, "路由范围")
	if err != nil {
		return nil, err
	}
	mode, err := normalizedMode(input.Mode)
	if err != nil {
		return nil, err
	}
	// The window/ceiling parameters resolve once per dispatch decision and
	// feed the whole tier-wide key materialization (section 5.4); they are
	// never read from global state or switched per candidate pair inside the
	// comparator. SpeedThresholdMs is the explicit window-W override (0 = the
	// mode-backed max(k × vBase, floor) window).
	params := speedQualificationParamsForMode(mode)
	normalized, duplicateRuntimeAccountIDs, err := normalizeCandidates(input.Candidates, input.Base, routeScopeKey)
	if err != nil {
		return nil, err
	}

	baseTierOrder := distinctTierKeys(normalized)
	qualityReorderedTierKeys := []string{}
	qualityByTier := map[string][]*indexedCandidate[T]{}
	tierOrderInfo := map[string]tierOrderMaterialization{}

	for _, tierKey := range baseTierOrder {
		originalTier := candidatesOfTier(normalized, tierKey)
		tierOrderInfo[tierKey] = materializeTierOrderKeys(originalTier, input.CacheRates, params, input.SpeedThresholdMs)
		qualityTier := sortedWithinTier(originalTier)
		qualityByTier[tierKey] = qualityTier
		if !sameCandidateOrder(originalTier, qualityTier) {
			qualityReorderedTierKeys = append(qualityReorderedTierKeys, tierKey)
		}
	}

	costOrdered := flattenTiers(baseTierOrder, qualityByTier)
	qualityOrdered := costOrdered
	if mode == HotQualityModeSpeedFirst {
		qualityOrdered = nil
		for _, latencyDegraded := range []bool{false, true} {
			for _, tierKey := range baseTierOrder {
				for _, candidate := range qualityByTier[tierKey] {
					if candidate.base.LatencyDegraded == latencyDegraded {
						qualityOrdered = append(qualityOrdered, candidate)
					}
				}
			}
		}
	}
	latencyDegradedOverrideApplied := mode == HotQualityModeSpeedFirst && !sameCandidateOrder(costOrdered, qualityOrdered)

	var baselinePrimary *indexedCandidate[T]
	if len(qualityOrdered) > 0 {
		baselinePrimary = qualityOrdered[0]
	}
	exploration, err := decideExploration(mode, normalized, qualityOrdered, baseTierOrder, input.Exploration)
	if err != nil {
		return nil, err
	}
	selected := exploration.selected
	if selected == nil {
		selected = baselinePrimary
	}
	finalOrdered := qualityOrdered
	if exploration.selected != nil {
		finalOrdered = moveBefore(qualityOrdered, exploration.selected)
	}
	selectionReason := SelectionReasonNoCandidate
	if selected != nil {
		if exploration.selected != nil {
			selectionReason = SelectionReasonSameTierExploration
		} else {
			selectionReason = SelectionReasonRankedPrimary
		}
	}

	decision := &HotQualityCandidateDecision[T]{
		DispatchIntent:           DispatchIntentPrimaryService,
		QualityOrderedCandidates: payloadsOf(qualityOrdered),
		OrderedCandidates:        payloadsOf(finalOrdered),
		Explanation: HotQualityCandidateSelectionExplanation{
			Mode:                           mode,
			RouteScopeKey:                  routeScopeKey,
			SelectionReason:                selectionReason,
			LatencyDegradedOverrideApplied: latencyDegradedOverrideApplied,
			QualityReorderedTierKeys:       qualityReorderedTierKeys,
			DuplicateRuntimeAccountIDs:     duplicateRuntimeAccountIDs,
			CacheRateStale:                 input.CacheRateStale,
			CandidateOrderDetails:          []HotQualityCandidateOrderDetail{},
			Exploration:                    exploration.explanation,
		},
	}
	if baselinePrimary != nil {
		decision.Explanation.BaselinePrimaryAccountID = baselinePrimary.base.AccountID
		// Decision-level cache-rate/speed-base facts describe the tier that
		// produced the baseline primary (the tier deciding the first choice).
		// SpeedThresholdMs carries that tier's effective window W (section
		// 5.4); it stays 0 — and downstream omits the field — when the tier
		// has no known EWMA at all.
		info := tierOrderInfo[baselinePrimary.tierKey]
		decision.Explanation.SpeedBaseEwmaMs = info.BaseEwmaMs
		decision.Explanation.SpeedThresholdMs = info.SpeedWindowMs
		decision.Explanation.CacheRateEnabled = info.CacheRateEnabled
	}
	for _, candidate := range qualityOrdered {
		decision.Explanation.CandidateOrderDetails = append(decision.Explanation.CandidateOrderDetails, HotQualityCandidateOrderDetail{
			AccountID:      candidate.base.AccountID,
			CacheHitRate:   candidate.orderKey.cacheRate,
			CacheQuantum:   candidate.orderKey.cacheQuantum,
			SpeedQualified: candidate.orderKey.speedQualified,
		})
	}
	if exploration.selected != nil {
		decision.DispatchIntent = DispatchIntentSameTierExploration
	}
	if selected != nil {
		decision.SelectedCandidate = &selected.payload
		decision.Explanation.SelectedAccountID = selected.base.AccountID
		decision.Explanation.SelectedAccountRuntimeKey = selected.base.AccountRuntimeKey
		decision.Explanation.SelectedTierKey = selected.tierKey
		decision.Explanation.SelectedSampleState = selected.sampleState
		decision.Explanation.SelectedReliabilityLevel = selected.reliabilityLevel
	}
	return decision, nil
}

type explorationOutcome[T any] struct {
	selected    *indexedCandidate[T]
	explanation SameTierExplorationExplanation
}

// decideExploration mirrors decideExploration including its validation order:
// credit/cursor normalization happens before the status short-circuits once a
// state exists.
func decideExploration[T any](
	mode HotQualityRoutingMode,
	candidates []*indexedCandidate[T],
	qualityOrdered []*indexedCandidate[T],
	baseTierOrder []string,
	state *SameTierExplorationDecisionState,
) (explorationOutcome[T], error) {
	var primary *indexedCandidate[T]
	if len(qualityOrdered) > 0 {
		primary = qualityOrdered[0]
	}
	highestNormalTierKey := ""
	for _, tierKey := range baseTierOrder {
		for _, candidate := range candidates {
			if candidate.tierKey == tierKey {
				if !candidate.base.ConfigurationTier.FallbackEnabled {
					highestNormalTierKey = tierKey
				}
				break
			}
		}
		if highestNormalTierKey != "" {
			break
		}
	}
	eligibleCreditAccrual := state != nil &&
		state.EligibleFirstPrimaryDispatch &&
		!state.CreditAccrualAlreadyApplied &&
		!state.RequestAlreadyExplored &&
		!state.HasLeftHighestNormalTier &&
		primary != nil &&
		!primary.base.ConfigurationTier.FallbackEnabled &&
		primary.tierKey == highestNormalTierKey

	creditBefore := 0.0
	cursorBefore := int64(0)
	if state != nil {
		var err error
		creditBefore, err = normalizedCredit(state.Credit)
		if err != nil {
			return explorationOutcome[T]{}, err
		}
		cursorBefore, err = normalizedCursor(state.Cursor)
		if err != nil {
			return explorationOutcome[T]{}, err
		}
	}
	creditAccrued := 0.0
	if eligibleCreditAccrual {
		creditAccrued = SameTierExplorationCreditPerEligibleDispatch
	}
	creditAfterAccrual := roundedCredit(math.Min(SameTierExplorationCreditCap, creditBefore+creditAccrued))

	baseExplanation := func(status string) SameTierExplorationExplanation {
		return SameTierExplorationExplanation{
			Status:                          status,
			CreditBefore:                    creditBefore,
			CreditAccrued:                   creditAccrued,
			CreditAfterAccrual:              creditAfterAccrual,
			CreditSpendOnSuccessfulDispatch: 0,
			CreditAfterSuccessfulDispatch:   creditAfterAccrual,
			CreditAfterFailedDispatch:       creditAfterAccrual,
			CursorBefore:                    cursorBefore,
			CursorAfterSuccessfulDispatch:   cursorBefore,
			CursorAfterFailedDispatch:       cursorBefore,
			EligibleTargetAccountIDs:        []string{},
			FairCursorPeerAccountIDs:        []string{},
		}
	}
	if state == nil {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusNotConfigured)}, nil
	}
	if primary == nil {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusNoPrimaryCandidate)}, nil
	}
	if !state.Enabled {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusDisabled)}, nil
	}
	if !state.EligibleFirstPrimaryDispatch {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusIneligiblePrimaryDispatch)}, nil
	}
	if state.RequestAlreadyExplored {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusRequestAlreadyExplored)}, nil
	}
	if primary.base.ConfigurationTier.FallbackEnabled {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusFallbackTier)}, nil
	}
	if state.HasLeftHighestNormalTier || highestNormalTierKey == "" || primary.tierKey != highestNormalTierKey {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusLeftHighestNormalTier)}, nil
	}
	if creditAfterAccrual < SameTierExplorationCreditCost {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusInsufficientCredit)}, nil
	}

	inFlightKeys := map[string]bool{}
	for _, key := range state.TargetInFlightRuntimeKeys {
		normalized, err := requiredKey(key, "探索在途账号键")
		if err != nil {
			return explorationOutcome[T]{}, err
		}
		inFlightKeys[normalized] = true
	}
	nowMs, err := normalizedTimestamp(state.NowMs, "探索当前时间")
	if err != nil {
		return explorationOutcome[T]{}, err
	}
	knownSampleStaleAfterMs, err := normalizedNonNegativeInteger(state.KnownSampleStaleAfterMs, "known 样本过旧阈值")
	if err != nil {
		return explorationOutcome[T]{}, err
	}

	eligible := []*explorationRankedCandidate[T]{}
	for _, candidate := range candidates {
		if candidate.tierKey != primary.tierKey {
			continue
		}
		if candidate.base.AccountRuntimeKey == primary.base.AccountRuntimeKey {
			continue
		}
		// 软阈值是层内第一顺位键（普通分组可选调度策略设计 §3.1）；探索
		// 置顶也不得把 softBusy 目标提回同层健康 peer 之前。
		if candidate.base.SoftBusy {
			continue
		}
		if mode == HotQualityModeSpeedFirst && candidate.base.LatencyDegraded {
			continue
		}
		if inFlightKeys[candidate.base.AccountRuntimeKey] {
			continue
		}
		cooldownUntil := int64(0)
		if value, ok := state.TargetCooldownUntilMsByRuntimeKey[candidate.base.AccountRuntimeKey]; ok {
			cooldownUntil, err = normalizedCooldownUntil(value)
			if err != nil {
				return explorationOutcome[T]{}, err
			}
		}
		lastAttempt := int64(0)
		if candidate.base.LastExplorationAttemptAtMs != nil {
			lastAttempt = normalizedPastTimestamp(*candidate.base.LastExplorationAttemptAtMs, nowMs)
		}
		attemptCooldown := int64(0)
		if candidate.base.LastExplorationAttemptAtMs != nil {
			attemptCooldown = lastAttempt + SameTierExplorationTargetCooldownMs
		}
		if int64(math.Max(float64(cooldownUntil), float64(attemptCooldown))) > nowMs {
			continue
		}
		ranked := explorationRank(candidate, nowMs)
		if ranked.sampleRank >= 2 && nowMs-ranked.lastValidBusinessObservationAtMs < knownSampleStaleAfterMs {
			continue
		}
		eligible = append(eligible, ranked)
	}
	sort.SliceStable(eligible, func(left, right int) bool {
		return compareExplorationRank(eligible[left], eligible[right]) < 0
	})
	if len(eligible) == 0 {
		return explorationOutcome[T]{explanation: baseExplanation(ExplorationStatusNoEligibleTarget)}, nil
	}
	best := eligible[0]
	equallyPreferred := []*explorationRankedCandidate[T]{}
	for _, candidate := range eligible {
		if sameExplorationPriority(candidate, best) {
			equallyPreferred = append(equallyPreferred, candidate)
		}
	}
	selectedRanked := equallyPreferred[cursorBefore%int64(len(equallyPreferred))]
	selected := selectedRanked.indexed
	eligibleTargetAccountIDs := make([]string, 0, len(eligible))
	for _, candidate := range eligible {
		eligibleTargetAccountIDs = append(eligibleTargetAccountIDs, candidate.indexed.base.AccountID)
	}
	fairCursorPeerAccountIDs := make([]string, 0, len(equallyPreferred))
	for _, candidate := range equallyPreferred {
		fairCursorPeerAccountIDs = append(fairCursorPeerAccountIDs, candidate.indexed.base.AccountID)
	}
	cursorAfter := cursorBefore + 1
	if cursorBefore == maxSafeInteger {
		cursorAfter = 0
	}
	return explorationOutcome[T]{
		selected: selected,
		explanation: SameTierExplorationExplanation{
			Status:                          ExplorationStatusSelected,
			CreditBefore:                    creditBefore,
			CreditAccrued:                   creditAccrued,
			CreditAfterAccrual:              creditAfterAccrual,
			CreditSpendOnSuccessfulDispatch: SameTierExplorationCreditCost,
			CreditAfterSuccessfulDispatch:   roundedCredit(creditAfterAccrual - SameTierExplorationCreditCost),
			CreditAfterFailedDispatch:       creditAfterAccrual,
			CursorBefore:                    cursorBefore,
			CursorAfterSuccessfulDispatch:   cursorAfter,
			CursorAfterFailedDispatch:       cursorBefore,
			EligibleTargetAccountIDs:        eligibleTargetAccountIDs,
			FairCursorPeerAccountIDs:        fairCursorPeerAccountIDs,
			SelectedTargetAccountID:         selected.base.AccountID,
		},
	}, nil
}

func explorationRank[T any](candidate *indexedCandidate[T], nowMs int64) *explorationRankedCandidate[T] {
	sampleRank := 2
	if candidate.sampleState == HotQualitySampleCold {
		sampleRank = 0
	} else if candidate.sampleState == HotQualitySampleWarming {
		sampleRank = 1
	}
	qualityAttempts10m := 0
	if candidate.base.HotQuality != nil {
		qualityAttempts10m = candidate.base.HotQuality.Window10m.QualityAttempts
	}
	sampleGap := 3 - qualityAttempts10m
	if sampleGap < 0 {
		sampleGap = 0
	}
	return &explorationRankedCandidate[T]{
		indexed:                          candidate,
		sampleRank:                       sampleRank,
		sampleGap:                        sampleGap,
		lastValidBusinessObservationAtMs: lastValidBusinessObservationAtMs(candidate.base.HotQuality, nowMs),
		lastExplorationAttemptAtMs:       normalizedPastTimestamp(pointerInt64OrZero(candidate.base.LastExplorationAttemptAtMs), nowMs),
	}
}

func compareExplorationRank[T any](left, right *explorationRankedCandidate[T]) int {
	if left.sampleRank != right.sampleRank {
		return left.sampleRank - right.sampleRank
	}
	if left.sampleGap != right.sampleGap {
		return right.sampleGap - left.sampleGap
	}
	if left.lastValidBusinessObservationAtMs != right.lastValidBusinessObservationAtMs {
		if left.lastValidBusinessObservationAtMs < right.lastValidBusinessObservationAtMs {
			return -1
		}
		return 1
	}
	if left.lastExplorationAttemptAtMs != right.lastExplorationAttemptAtMs {
		if left.lastExplorationAttemptAtMs < right.lastExplorationAttemptAtMs {
			return -1
		}
		return 1
	}
	return strings.Compare(left.indexed.base.AccountID, right.indexed.base.AccountID)
}

func sameExplorationPriority[T any](left, right *explorationRankedCandidate[T]) bool {
	return left.sampleRank == right.sampleRank &&
		left.sampleGap == right.sampleGap &&
		left.lastValidBusinessObservationAtMs == right.lastValidBusinessObservationAtMs &&
		left.lastExplorationAttemptAtMs == right.lastExplorationAttemptAtMs
}

// compareWithinTier orders one tier by the section 5.2 key sequence:
// reliabilityRank → effectiveReliability → speed-qualified set (qualified
// first) → cache-rate quantum between qualified peers (descending, disabled
// layers skip; any unqualified side goes straight to the speed key) →
// materialized speed key (ascending) → StableBindingOrder → AccountID →
// original index. Keys 3/4a/4b are read from the per-candidate keys
// materialized by materializeTierOrderKeys before sorting — the comparator
// never reads the opposite candidate's snapshot and never applies relative
// threshold judgments, which keeps it a strict weak ordering independent of
// candidate input order. SoftBusy（普通分组 defaultSoftConcurrency）是层内
// 第一顺位键：软忙候选排在同层非软忙之后，但仍在同层内按质量/稳定序收敛，
// 不跨层、不过滤、不拒绝（普通分组可选调度策略设计 §3.1）。
func compareWithinTier[T any](left, right *indexedCandidate[T]) int {
	if left.base.SoftBusy != right.base.SoftBusy {
		if left.base.SoftBusy {
			return 1
		}
		return -1
	}
	reliability := reliabilityRank(left.reliabilityLevel) - reliabilityRank(right.reliabilityLevel)
	if reliability != 0 {
		return reliability
	}
	effective := effectiveReliabilityForOrdering(right) - effectiveReliabilityForOrdering(left)
	if effective != 0 {
		if effective > 0 {
			return 1
		}
		return -1
	}
	if left.orderKey.speedQualified != right.orderKey.speedQualified {
		if left.orderKey.speedQualified {
			return -1
		}
		return 1
	}
	// Key 4a: cache-rate quantum descending, applied only when both sides are
	// members of the speed-qualified set (section 5.2 table annotation: the
	// tier key lives inside the qualified set; any unqualified side skips
	// straight to the materialized speed key, so a candidate beyond the speed
	// threshold can never outrank a faster peer by cache tier). The -1
	// sentinel sorts after valid quanta without meaning 0%; a layer without
	// any valid cache data disables the dimension for every candidate.
	if left.orderKey.speedQualified && right.orderKey.speedQualified &&
		left.orderKey.cacheQuantumEnabled && left.orderKey.cacheQuantum != right.orderKey.cacheQuantum {
		return right.orderKey.cacheQuantum - left.orderKey.cacheQuantum
	}
	if speed := compareMaterializedSpeed(left.orderKey, right.orderKey); speed != 0 {
		return speed
	}
	if left.base.StableBindingOrder != right.base.StableBindingOrder {
		return left.base.StableBindingOrder - right.base.StableBindingOrder
	}
	if cmp := strings.Compare(left.base.AccountID, right.base.AccountID); cmp != 0 {
		return cmp
	}
	return left.originalIndex - right.originalIndex
}

// normalizeCandidates mirrors normalizeCandidates (duplicate runtime keys are
// reported, scope mismatches raise the RangeError).
func normalizeCandidates[T any](
	candidates []T,
	base func(T) HotQualityCandidate,
	routeScopeKey string,
) ([]*indexedCandidate[T], []string, error) {
	seenRuntimeKeys := map[string]bool{}
	normalized := []*indexedCandidate[T]{}
	duplicateRuntimeAccountIDs := []string{}
	for originalIndex, payload := range candidates {
		candidate := base(payload)
		accountID, err := requiredKey(candidate.AccountID, "账号 ID")
		if err != nil {
			return nil, nil, err
		}
		accountRuntimeKey, err := requiredKey(candidate.AccountRuntimeKey, "账号运行态键")
		if err != nil {
			return nil, nil, err
		}
		candidateRouteScopeKey, err := requiredKey(candidate.RouteScopeKey, "候选路由范围")
		if err != nil {
			return nil, nil, err
		}
		if candidateRouteScopeKey != routeScopeKey {
			return nil, nil, selectionRangeError("候选账号 %s 不属于当前路由范围", accountID)
		}
		if _, err := normalizedNonNegativeInteger(int64(candidate.StableBindingOrder), "稳定绑定顺序"); err != nil {
			return nil, nil, err
		}
		tierKey, err := GatewayAccountConfigurationTierKey(candidate.ConfigurationTier)
		if err != nil {
			return nil, nil, err
		}
		if seenRuntimeKeys[accountRuntimeKey] {
			duplicateRuntimeAccountIDs = append(duplicateRuntimeAccountIDs, accountID)
			continue
		}
		seenRuntimeKeys[accountRuntimeKey] = true
		sampleState := HotQualitySampleCold
		if candidate.HotQuality != nil && candidate.HotQuality.SampleState != "" {
			sampleState = candidate.HotQuality.SampleState
		}
		reliabilityLevel := HotQualityReliabilityUnknown
		if sampleState != HotQualitySampleCold && candidate.HotQuality != nil && candidate.HotQuality.ReliabilityLevel != "" {
			reliabilityLevel = candidate.HotQuality.ReliabilityLevel
		}
		normalized = append(normalized, &indexedCandidate[T]{
			payload:          payload,
			base:             candidate,
			originalIndex:    originalIndex,
			tierKey:          tierKey,
			sampleState:      sampleState,
			reliabilityLevel: reliabilityLevel,
		})
	}
	return normalized, duplicateRuntimeAccountIDs, nil
}

func reliabilityRank(level HotQualityReliabilityLevel) int {
	if level == HotQualityReliabilityHealthy {
		return 0
	}
	if level == HotQualityReliabilityUncertain {
		return 1
	}
	if level == HotQualityReliabilityUnknown {
		return 2
	}
	return 3
}

func lastValidBusinessObservationAtMs(snapshot *HotQualitySelectionSnapshot, nowMs int64) int64 {
	if snapshot == nil {
		return 0
	}
	maxMs := int64(0)
	for _, window := range []HotQualitySelectionWindowSnapshot{snapshot.Window30m, snapshot.Window10m, snapshot.Window5m} {
		maxMs = int64(math.Max(float64(maxMs), float64(normalizedPastTimestamp(pointerInt64OrZero(window.LastCompletedAtMs), nowMs))))
		maxMs = int64(math.Max(float64(maxMs), float64(normalizedPastTimestamp(pointerInt64OrZero(window.LastFailureAtMs), nowMs))))
	}
	return maxMs
}

func moveBefore[T any](candidates []*indexedCandidate[T], selected *indexedCandidate[T]) []*indexedCandidate[T] {
	ordered := []*indexedCandidate[T]{selected}
	for _, candidate := range candidates {
		if candidate.originalIndex != selected.originalIndex {
			ordered = append(ordered, candidate)
		}
	}
	return ordered
}

func sameCandidateOrder[T any](left, right []*indexedCandidate[T]) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].originalIndex != right[index].originalIndex {
			return false
		}
	}
	return true
}

func distinctTierKeys[T any](candidates []*indexedCandidate[T]) []string {
	seen := map[string]bool{}
	keys := []string{}
	for _, candidate := range candidates {
		if !seen[candidate.tierKey] {
			seen[candidate.tierKey] = true
			keys = append(keys, candidate.tierKey)
		}
	}
	return keys
}

func candidatesOfTier[T any](candidates []*indexedCandidate[T], tierKey string) []*indexedCandidate[T] {
	members := []*indexedCandidate[T]{}
	for _, candidate := range candidates {
		if candidate.tierKey == tierKey {
			members = append(members, candidate)
		}
	}
	return members
}

func flattenTiers[T any](tierOrder []string, qualityByTier map[string][]*indexedCandidate[T]) []*indexedCandidate[T] {
	flattened := []*indexedCandidate[T]{}
	for _, tierKey := range tierOrder {
		flattened = append(flattened, qualityByTier[tierKey]...)
	}
	return flattened
}

func payloadsOf[T any](candidates []*indexedCandidate[T]) []T {
	payloads := make([]T, 0, len(candidates))
	for _, candidate := range candidates {
		payloads = append(payloads, candidate.payload)
	}
	return payloads
}

// sortedWithinTier sorts one tier with sort.SliceStable. The per-candidate
// ordering keys must have been materialized by materializeTierOrderKeys on
// exactly this tier slice beforehand; the comparator reads only those keys.
func sortedWithinTier[T any](tier []*indexedCandidate[T]) []*indexedCandidate[T] {
	sorted := append([]*indexedCandidate[T]{}, tier...)
	sort.SliceStable(sorted, func(left, right int) bool {
		return compareWithinTier(sorted[left], sorted[right]) < 0
	})
	return sorted
}

func normalizedMode(value HotQualityRoutingMode) (HotQualityRoutingMode, error) {
	if value != HotQualityModeCostFirst && value != HotQualityModeSpeedFirst {
		return "", selectionTypeError("热质量路由模式无效")
	}
	return value, nil
}

func requiredKey(value string, name string) (string, error) {
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return "", selectionTypeError("%s不能为空", name)
	}
	return normalized, nil
}

func normalizedCredit(value float64) (float64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > SameTierExplorationCreditCap {
		return 0, selectionRangeError("同层探索 credit 必须位于 0..1")
	}
	return roundedCredit(value), nil
}

func roundedCredit(value float64) float64 {
	return math.Round(value*1_000_000) / 1_000_000
}

func normalizedCursor(value int64) (int64, error) {
	return normalizedNonNegativeInteger(value, "同层探索 cursor")
}

func normalizedSafeInteger(value int64, name string) (int64, error) {
	if value > maxSafeInteger || value < -maxSafeInteger {
		return 0, selectionRangeError("%s 必须是安全整数", name)
	}
	return value, nil
}

func normalizedNonNegativeInteger(value int64, name string) (int64, error) {
	normalized, err := normalizedSafeInteger(value, name)
	if err != nil {
		return 0, err
	}
	if normalized < 0 {
		return 0, selectionRangeError("%s 不能为负数", name)
	}
	return normalized, nil
}

func normalizedTimestamp(value int64, name string) (int64, error) {
	if value > maxSafeInteger || value < -maxSafeInteger {
		return 0, selectionRangeError("%s 必须是有限数值", name)
	}
	return value, nil
}

func normalizedPastTimestamp(value int64, nowMs int64) int64 {
	if value > nowMs {
		return nowMs
	}
	if value < 0 {
		return 0
	}
	return value
}

func normalizedCooldownUntil(value int64) (int64, error) {
	if value > maxSafeInteger || value < -maxSafeInteger {
		return 0, selectionRangeError("探索冷却截止时间必须是有限数值")
	}
	return value, nil
}

func normalizedReliability(value float64, present bool) float64 {
	if !present || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0.5
	}
	return math.Max(0, math.Min(1, value))
}

func effectiveReliabilityForOrdering[T any](candidate *indexedCandidate[T]) float64 {
	if candidate.sampleState == HotQualitySampleCold {
		return 0.5
	}
	if candidate.base.HotQuality == nil {
		return normalizedReliability(0, false)
	}
	return normalizedReliability(candidate.base.HotQuality.EffectiveReliability, true)
}

func normalizedOptionalDuration(snapshot *HotQualitySelectionSnapshot, selector func(*HotQualitySelectionSnapshot) *float64) (float64, bool) {
	if snapshot == nil {
		return 0, false
	}
	value := selector(snapshot)
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 {
		return 0, false
	}
	return *value, true
}

func pointerInt64OrZero(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

// selectionTypeError / selectionRangeError carry the byte-identical Chinese
// error messages the Node selection layer throws (TypeError / RangeError with
// `message`). No consumer inspects the concrete Go type, so plain errors keep
// the messages intact.
func selectionTypeError(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

func selectionRangeError(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
