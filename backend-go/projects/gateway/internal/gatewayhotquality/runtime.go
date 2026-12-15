package gatewayhotquality

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// Gateway hot quality runtime mirroring
// backend/src/modules/gateway/runtime/hot-quality-runtime.service.ts.
// Node module singletons (runtimeConfig, observeGatewayRouting, randomUUID)
// become an injected driver config, an observer port and crypto/rand UUID v4.

const (
	gatewayHotQualityCapacity        = 10_000
	explorationReservationLeaseMs    = int64(15_000)
	knownSampleStaleAfterMs          = int64(10 * 60_000)
	hotQualityModelFamilyBucketCount = 256
)

// RuntimeDriverConfig carries the runtimeConfig inputs the Node singleton
// reads: runtimeMode, runtimeStateDriver, redis.stateUrl and the Redis
// namespace for key layout.
type RuntimeDriverConfig struct {
	// PostgreSQL + Redis 是唯一存储形态（PLAN-20261024T051925945Z）：热质量
	// 运行态恒 redis（原 RuntimeMode/RuntimeStateDriver 双模字段随 standalone
	// + memory 形态退役删除）。
	RedisURL       string
	RedisNamespace string
}

// RoutingObservation mirrors one observeGatewayRouting event payload.
type RoutingObservation struct {
	Kind      string // 'attempt' | 'hot_quality_mutation' | 'exploration'
	Outcome   string
	Operation string // hot_quality_mutation only: 'attempt' | 'terminal'
	Status    string // hot_quality_mutation only
}

// RoutingObserver mirrors observeGatewayRouting.
type RoutingObserver interface {
	ObserveGatewayRouting(observation RoutingObservation)
}

// RoutingObserverFunc adapts a function to RoutingObserver.
type RoutingObserverFunc func(observation RoutingObservation)

// ObserveGatewayRouting implements RoutingObserver.
func (fn RoutingObserverFunc) ObserveGatewayRouting(observation RoutingObservation) {
	fn(observation)
}

// GatewayHotQualityLogger mirrors getRequestLogger().warn usage in the
// attempt lifecycle (only warn fields are consumed).
type GatewayHotQualityLogger interface {
	Warn(fields map[string]interface{}, msg string)
}

// GatewayHotQualityRuntime mirrors GatewayHotQualityRuntime. The observer and
// logger ports replace the Node module-global observability/logger singletons;
// nil implementations are no-ops.
type GatewayHotQualityRuntime struct {
	HotQualityStore  HotQualityStore
	ExplorationStore SameTierExplorationStore
	Observer         RoutingObserver
	Logger           GatewayHotQualityLogger
}

var hotQualityRuntime = struct {
	sync.Mutex
	hotQualityStore  HotQualityStore
	explorationStore SameTierExplorationStore
	identity         string
	config           *RuntimeDriverConfig
	runtime          *GatewayHotQualityRuntime
}{}

// GetGatewayHotQualityRuntime mirrors getGatewayHotQualityRuntime: one store
// pair per runtime identity ('standalone:memory' or
// 'performance:redis:<sha256(redisUrl)>').
func GetGatewayHotQualityRuntime(ctx context.Context, config RuntimeDriverConfig) (*GatewayHotQualityRuntime, error) {
	identity, err := gatewayHotQualityRuntimeIdentity(config)
	if err != nil {
		return nil, err
	}
	hotQualityRuntime.Lock()
	defer hotQualityRuntime.Unlock()
	if hotQualityRuntime.identity != identity || hotQualityRuntime.hotQualityStore == nil || hotQualityRuntime.explorationStore == nil {
		var runtime GatewayHotQualityRuntime
		if strings.TrimSpace(config.RedisURL) == "" {
			return nil, errors.New("热质量缺少 JUHE_AI_REDIS_URL")
		}
		client, err := GetRedisClient(ctx, config.RedisURL)
		if err != nil {
			return nil, err
		}
		runner := NewRedisScriptRunner(client)
		hotQualityStore, err := NewRedisHotQualityStore(runner, RedisHotQualityStoreOptions{
			Namespace:   config.RedisNamespace,
			KeyCapacity: intPtr(gatewayHotQualityCapacity),
		})
		if err != nil {
			return nil, err
		}
		explorationStore, err := NewRedisSameTierExplorationStore(runner, RedisSameTierExplorationStoreOptions{
			Namespace:    config.RedisNamespace,
			PoolCapacity: intPtr(gatewayHotQualityCapacity),
		})
		if err != nil {
			return nil, err
		}
		runtime.HotQualityStore = hotQualityStore
		runtime.ExplorationStore = explorationStore
		hotQualityRuntime.hotQualityStore = runtime.HotQualityStore
		hotQualityRuntime.explorationStore = runtime.ExplorationStore
		hotQualityRuntime.identity = identity
		hotQualityRuntime.config = &config
		hotQualityRuntime.runtime = &runtime
	}
	return hotQualityRuntime.runtime, nil
}

// ResetGatewayHotQualityRuntimeForTest mirrors resetGatewayHotQualityRuntimeForTest.
func ResetGatewayHotQualityRuntimeForTest() {
	hotQualityRuntime.Lock()
	defer hotQualityRuntime.Unlock()
	hotQualityRuntime.hotQualityStore = nil
	hotQualityRuntime.explorationStore = nil
	hotQualityRuntime.identity = ""
	hotQualityRuntime.config = nil
	hotQualityRuntime.runtime = nil
}

func gatewayHotQualityRuntimeIdentity(config RuntimeDriverConfig) (string, error) {
	redisURL := strings.TrimSpace(config.RedisURL)
	if redisURL == "" {
		return "", errors.New("热质量缺少 JUHE_AI_REDIS_URL")
	}
	digest := sha256.Sum256([]byte(redisURL))
	return "redis:" + hex.EncodeToString(digest[:]), nil
}

// OnceGatewayHotQualityExplorationSettlement mirrors
// onceGatewayHotQualityExplorationSettlement: the first call wins, later
// calls observe the memoized result (Node memoizes the promise; Go memoizes
// the error of the first invocation, which runs with the first caller's ctx).
func OnceGatewayHotQualityExplorationSettlement(
	callback func(ctx context.Context, outcome string) error,
) func(ctx context.Context, outcome string) error {
	var once sync.Once
	var err error
	return func(ctx context.Context, outcome string) error {
		once.Do(func() {
			err = callback(ctx, outcome)
		})
		return err
	}
}

// GatewayHotQualityAccountView mirrors the UpstreamAccount fields the
// ordering pipeline reads (Node projects the full account object).
type GatewayHotQualityAccountView struct {
	ID                        string
	AccessType                string // 'owner' | 'authorized' (optional)
	AccountAccessType         string // 'owner' | 'account_authorized' | 'group_authorized'
	BindingSystemAccountID    string
	BoundGroupID              string
	AccountAuthorizationID    string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	FallbackEnabled           bool
	SuperPriorityEnabled      bool
	Priority                  int
	// Family* 是族级复合键（父子账户设计 §9.2）：独立账户为零值；与
	// FallbackEnabled/SuperPriorityEnabled/Priority 的子账户键一起组成
	// 「族级键 → 子账户键」完整分层键，质量重排不得跨层。
	FamilyFallbackEnabled      bool
	FamilySuperPriorityEnabled bool
	FamilyTier                 int
	// Child* 是族内子账户键；独立账户为零值（自身键已映射到 Family*）。
	ChildFallbackEnabled      bool
	ChildSuperPriorityEnabled bool
	ChildPriority             int
}

// GatewayAccountRuntimeKey mirrors gatewayAccountRuntimeKey
// (account-runtime-keys.ts) for the account view above.
func GatewayAccountRuntimeKey(account GatewayHotQualityAccountView) (string, error) {
	if account.AccountAccessType == "account_authorized" || account.AccessType == "authorized" {
		systemAccountID := account.BindingSystemAccountID
		groupID := account.BoundGroupID
		authorizationID := account.AccountAuthorizationID
		if systemAccountID != "" && groupID != "" && authorizationID != "" {
			return fmt.Sprintf("%s:authorized:%s:%s:%s", account.ID, systemAccountID, groupID, authorizationID), nil
		}
		return "", errors.New("授权账户运行态键缺少绑定上下文")
	}
	return account.ID, nil
}

// GatewayHotQualityCandidateOrderInput mirrors
// GatewayHotQualityCandidateOrderInput; the generic payload + Base projection
// mirrors the Node account objects. The cache-rate block feeds the
// cache-rate-aware ordering: CacheRates keys physical account IDs to their
// 24h windows (nil = no snapshot data) and is injected into the candidate
// selection snapshots below; CacheRateStale is the passthrough staleness
// marker for the decision explanation; SpeedThresholdMs overrides the
// speed-qualification window W outright (0 resolves the mode-backed
// max(k × vBase, floor) window).
type GatewayHotQualityCandidateOrderInput[T any] struct {
	Accounts                       []T
	Base                           func(T) GatewayHotQualityAccountView
	ModelPriorityRankByAccountID   map[string]int
	Mode                           HotQualityRoutingMode
	SystemAccountID                string
	RouteStrategyID                string
	GroupID                        string
	RequestLane                    string
	Model                          *string
	RequestID                      string
	LatencyDegradedAccountIDs      map[string]bool
	SoftBusyAccountIDs             map[string]bool
	StableBindingOrderByRuntimeKey map[string]int
	EligibleFirstPrimaryDispatch   bool
	NowMs                          *int64
	CacheRates                     map[string]CacheRateWindow
	CacheRateStale                 bool
	SpeedThresholdMs               int64
}

// GatewayHotQualityExplorationReservation extends
// SameTierExplorationReservation with the pool key.
type GatewayHotQualityExplorationReservation struct {
	SameTierExplorationReservation
	PoolKey string
}

// GatewayHotQualityCandidateOrderResult mirrors
// GatewayHotQualityCandidateOrderResult. Node's `selectedAccountId?: string`
// and `explorationReservation?` become ” / nil. Explanation carries the first
// protocol group's ordering-decision explanation (cache-rate design doc
// section 5.6: CandidateOrderDetails / SpeedBaseEwmaMs / SpeedThresholdMs =
// the baseline tier's effective window W / CacheRateStale / CacheRateEnabled)
// so consumers can project the decision facts without re-running the ordering;
// nil only on the empty-candidates result.
type GatewayHotQualityCandidateOrderResult[T any] struct {
	Accounts                       []T
	QualityReorderedTierKeys       []string
	LatencyDegradedOverrideApplied bool
	SelectedAccountID              string
	DispatchIntent                 string
	ExplorationStatus              string
	ExplorationReservation         *GatewayHotQualityExplorationReservation
	SettleExplorationAfterDispatch func(ctx context.Context, outcome string) error
	Explanation                    *HotQualityCandidateSelectionExplanation
}

type orderedCandidatePayload[T any] struct {
	base    HotQualityCandidate
	account T
}

// OrderGatewayAccountsByHotQuality mirrors
// orderGatewayAccountsByHotQualityAsync.
func OrderGatewayAccountsByHotQuality[T any](
	ctx context.Context,
	runtime *GatewayHotQualityRuntime,
	input GatewayHotQualityCandidateOrderInput[T],
) (*GatewayHotQualityCandidateOrderResult[T], error) {
	nowMs, err := runtimeNormalizedNow(derefOrDefault(input.NowMs, defaultUnixMilli))
	if err != nil {
		return nil, err
	}
	if len(input.Accounts) == 0 {
		return &GatewayHotQualityCandidateOrderResult[T]{
			Accounts:                 []T{},
			QualityReorderedTierKeys: []string{},
			DispatchIntent:           "primary_service",
			ExplorationStatus:        "no_candidate",
		}, nil
	}
	stableOrders, err := stableBindingOrders(input.Accounts, input.Base, input.StableBindingOrderByRuntimeKey)
	if err != nil {
		return nil, err
	}
	protocolGroups, err := groupByProtocolProfile(input.Accounts, input.Base)
	if err != nil {
		return nil, err
	}
	var firstResult *gatewayHotQualityOrderResultFields
	accountsPayloads := make([]orderedCandidatePayload[T], 0, len(input.Accounts))

	for _, group := range protocolGroups {
		routeScopeKey, err := GatewayHotQualityRouteScopeKey(gatewayHotQualityRouteScopeKeyInput{
			SystemAccountID: input.SystemAccountID,
			RouteStrategyID: input.RouteStrategyID,
			GroupID:         input.GroupID,
			ProtocolProfile: group.protocolProfile,
			RequestLane:     input.RequestLane,
		})
		if err != nil {
			return nil, err
		}
		candidateScopes := make([]HotQualityScope, 0, len(group.accounts))
		payloads := make([]orderedCandidatePayload[T], 0, len(group.accounts))
		for _, account := range group.accounts {
			view := input.Base(account)
			scope, err := hotQualityScopeForAccount(view, input.RequestLane, input.Model)
			if err != nil {
				return nil, err
			}
			candidateScopes = append(candidateScopes, scope)
			payloads = append(payloads, orderedCandidatePayload[T]{account: account})
		}
		snapshots := make([]*HotQualitySnapshot, len(candidateScopes))
		if batchStore, ok := runtime.HotQualityStore.(HotQualityBatchStore); ok {
			batchSnapshots, err := batchStore.GetMany(ctx, candidateScopes, &nowMs)
			if err != nil {
				return nil, err
			}
			if len(batchSnapshots) != len(candidateScopes) {
				return nil, fmt.Errorf("热质量批量读取返回数量不一致: got %d want %d", len(batchSnapshots), len(candidateScopes))
			}
			snapshots = batchSnapshots
		} else {
			for index, scope := range candidateScopes {
				snapshot, err := runtime.HotQualityStore.Get(ctx, scope, &nowMs)
				if err != nil {
					return nil, err
				}
				snapshots[index] = snapshot
			}
		}
		candidates := make([]HotQualityCandidate, len(group.accounts))
		for index, account := range group.accounts {
			view := input.Base(account)
			runtimeKey, err := GatewayAccountRuntimeKey(view)
			if err != nil {
				return nil, err
			}
			candidates[index] = HotQualityCandidate{
				AccountID:         view.ID,
				AccountRuntimeKey: runtimeKey,
				RouteScopeKey:     routeScopeKey,
				ProtocolCode:      view.ProtocolCode,
				ConfigurationTier: GatewayAccountConfigurationTier{
					ModelMatchRank:             modelRank(view, input.ModelPriorityRankByAccountID),
					FallbackEnabled:            view.FallbackEnabled,
					SuperPriorityEnabled:       view.SuperPriorityEnabled,
					Priority:                   view.Priority,
					FamilyFallbackEnabled:      view.FamilyFallbackEnabled,
					FamilySuperPriorityEnabled: view.FamilySuperPriorityEnabled,
					FamilyTier:                 view.FamilyTier,
					ChildFallbackEnabled:       view.ChildFallbackEnabled,
					ChildSuperPriorityEnabled:  view.ChildSuperPriorityEnabled,
					ChildPriority:              view.ChildPriority,
				},
				StableBindingOrder: stableOrders[runtimeKey],
				HotQuality:         selectionViewOrNil(snapshots[index]),
				LatencyDegraded:    input.LatencyDegradedAccountIDs[view.ID],
				SoftBusy:           input.SoftBusyAccountIDs[view.ID],
			}
			// Cache-rate window injection (section 8.1): the selection view is
			// a fresh per-request value, so writing the 24h window keyed by
			// the physical account ID never mutates shared store state.
			if input.CacheRates != nil {
				if window, ok := input.CacheRates[view.ID]; ok {
					applyCacheRateWindow(candidates[index].HotQuality, window, gatewayusage.CacheAccountingForProtocolCode(view.ProtocolCode))
				}
			}
			payloads[index].base = candidates[index]
		}

		isFirstProtocolGroup := firstResult == nil
		var selection *gatewayHotQualityGroupSelection[T]
		if isFirstProtocolGroup {
			selection, err = selectFirstProtocolGroup(ctx, runtime, input, payloads, candidates, routeScopeKey, group.protocolProfile, nowMs)
			if err != nil {
				return nil, err
			}
		} else {
			decision, err := DecideHotQualityCandidate[HotQualityCandidate](DecideHotQualityCandidateInput[HotQualityCandidate]{
				Mode:             input.Mode,
				RouteScopeKey:    routeScopeKey,
				Candidates:       candidates,
				Base:             func(candidate HotQualityCandidate) HotQualityCandidate { return candidate },
				CacheRates:       input.CacheRates,
				CacheRateStale:   input.CacheRateStale,
				SpeedThresholdMs: input.SpeedThresholdMs,
			})
			if err != nil {
				return nil, err
			}
			orderedPayloads, err := orderedPayloadsFromDecision(payloads, candidates, decision.OrderedCandidates)
			if err != nil {
				return nil, err
			}
			selectedAccountID := ""
			if decision.SelectedCandidate != nil {
				selectedAccountID = decision.SelectedCandidate.AccountID
			}
			selection = &gatewayHotQualityGroupSelection[T]{
				accounts: orderedPayloads,
				result: gatewayHotQualityOrderResultFields{
					QualityReorderedTierKeys:       decision.Explanation.QualityReorderedTierKeys,
					LatencyDegradedOverrideApplied: decision.Explanation.LatencyDegradedOverrideApplied,
					SelectedAccountID:              selectedAccountID,
					DispatchIntent:                 decision.DispatchIntent,
					ExplorationStatus:              decision.Explanation.Exploration.Status,
				},
			}
		}
		accountsPayloads = append(accountsPayloads, selection.accounts...)
		if isFirstProtocolGroup {
			firstResult = &selection.result
		}
	}

	first := gatewayHotQualityOrderResultFields{
		QualityReorderedTierKeys:       []string{},
		LatencyDegradedOverrideApplied: false,
		DispatchIntent:                 "primary_service",
		ExplorationStatus:              "no_candidate",
	}
	if firstResult != nil {
		first = *firstResult
	}
	accounts := make([]T, 0, len(accountsPayloads))
	for _, payload := range accountsPayloads {
		accounts = append(accounts, payload.account)
	}
	return &GatewayHotQualityCandidateOrderResult[T]{
		Accounts:                       accounts,
		QualityReorderedTierKeys:       first.QualityReorderedTierKeys,
		LatencyDegradedOverrideApplied: first.LatencyDegradedOverrideApplied,
		SelectedAccountID:              first.SelectedAccountID,
		DispatchIntent:                 first.DispatchIntent,
		ExplorationStatus:              first.ExplorationStatus,
		ExplorationReservation:         first.ExplorationReservation,
		SettleExplorationAfterDispatch: first.SettleExplorationAfterDispatch,
		Explanation:                    first.Explanation,
	}, nil
}

type gatewayHotQualityOrderResultFields struct {
	QualityReorderedTierKeys       []string
	LatencyDegradedOverrideApplied bool
	SelectedAccountID              string
	DispatchIntent                 string
	ExplorationStatus              string
	ExplorationReservation         *GatewayHotQualityExplorationReservation
	SettleExplorationAfterDispatch func(ctx context.Context, outcome string) error
	// Explanation 是首协议组排序决策的解释（缓存率设计 5.6），与上面的
	// 窗口级字段同一决策产出，随结果带出避免消费方重排序重建。
	Explanation *HotQualityCandidateSelectionExplanation
}

type gatewayHotQualityGroupSelection[T any] struct {
	accounts []orderedCandidatePayload[T]
	result   gatewayHotQualityOrderResultFields
}

type protocolAccountGroup[T any] struct {
	protocolProfile string
	accounts        []T
}

func selectFirstProtocolGroup[T any](
	ctx context.Context,
	runtime *GatewayHotQualityRuntime,
	input GatewayHotQualityCandidateOrderInput[T],
	payloads []orderedCandidatePayload[T],
	candidates []HotQualityCandidate,
	routeScopeKey string,
	protocolProfile string,
	nowMs int64,
) (*gatewayHotQualityGroupSelection[T], error) {
	if len(candidates) == 0 {
		return nil, errors.New("热质量首协议候选为空")
	}
	topCandidate := candidates[0]
	tierKey, err := GatewayAccountConfigurationTierKey(topCandidate.ConfigurationTier)
	if err != nil {
		return nil, err
	}
	poolKey, err := SameTierExplorationPoolKey(routeScopeKey, tierKey)
	if err != nil {
		return nil, err
	}
	requestID, err := runtimeRequiredKey(input.RequestID, "requestId")
	if err != nil {
		return nil, err
	}
	accrualToken := requestID + ":" + protocolProfile
	sharedState, err := runtime.ExplorationStore.Accrue(ctx, SameTierExplorationAccrueInput{
		PoolKey:      poolKey,
		AccrualToken: accrualToken,
		Eligible:     input.EligibleFirstPrimaryDispatch,
		NowMs:        &nowMs,
	})
	if err != nil {
		return nil, err
	}
	decisionState, err := sameTierExplorationDecisionState(sharedState, nowMs, input.EligibleFirstPrimaryDispatch)
	if err != nil {
		return nil, err
	}
	decision, err := DecideHotQualityCandidate(orderedDecisionInput(payloads, candidates, input.Mode, routeScopeKey, decisionState, input.CacheRates, input.CacheRateStale, input.SpeedThresholdMs))
	if err != nil {
		return nil, err
	}
	selectedAccountID := ""
	if decision.SelectedCandidate != nil {
		selectedAccountID = decision.SelectedCandidate.AccountID
	}
	if decision.DispatchIntent != DispatchIntentSameTierExploration || decision.SelectedCandidate == nil {
		orderedPayloads, err := orderedPayloadsFromDecision(payloads, candidates, decision.OrderedCandidates)
		if err != nil {
			return nil, err
		}
		return &gatewayHotQualityGroupSelection[T]{
			accounts: orderedPayloads,
			result: gatewayHotQualityOrderResultFields{
				QualityReorderedTierKeys:       decision.Explanation.QualityReorderedTierKeys,
				LatencyDegradedOverrideApplied: decision.Explanation.LatencyDegradedOverrideApplied,
				SelectedAccountID:              selectedAccountID,
				DispatchIntent:                 decision.DispatchIntent,
				ExplorationStatus:              decision.Explanation.Exploration.Status,
				Explanation:                    &decision.Explanation,
			},
		}, nil
	}

	reservationId, err := newUUIDv4()
	if err != nil {
		return nil, err
	}
	leaseUntilMs := nowMs + explorationReservationLeaseMs
	reservation, err := runtime.ExplorationStore.Reserve(ctx, SameTierExplorationReserveInput{
		PoolKey:           poolKey,
		ReservationID:     reservationId,
		AccountRuntimeKey: decision.SelectedCandidate.AccountRuntimeKey,
		LeaseUntilMs:      leaseUntilMs,
		NowMs:             &nowMs,
	})
	if err != nil {
		return nil, err
	}
	if reservation.Status != ExplorationReservationReserved || reservation.Reservation == nil {
		observeRouting(runtime, RoutingObservation{Kind: "exploration", Outcome: "contended"})
		qualityOrderedPayloads, err := orderedPayloadsFromDecision(payloads, candidates, decision.QualityOrderedCandidates)
		if err != nil {
			return nil, err
		}
		return &gatewayHotQualityGroupSelection[T]{
			accounts: qualityOrderedPayloads,
			result: gatewayHotQualityOrderResultFields{
				QualityReorderedTierKeys:       decision.Explanation.QualityReorderedTierKeys,
				LatencyDegradedOverrideApplied: decision.Explanation.LatencyDegradedOverrideApplied,
				SelectedAccountID:              firstAccountID(decision.QualityOrderedCandidates),
				DispatchIntent:                 "primary_service",
				ExplorationStatus:              "reservation_" + reservation.Status,
				Explanation:                    &decision.Explanation,
			},
		}, nil
	}
	observeRouting(runtime, RoutingObservation{Kind: "exploration", Outcome: "reserved"})
	selectedReservation := &GatewayHotQualityExplorationReservation{
		SameTierExplorationReservation: *reservation.Reservation,
		PoolKey:                        poolKey,
	}
	orderedPayloads, err := orderedPayloadsFromDecision(payloads, candidates, decision.OrderedCandidates)
	if err != nil {
		return nil, err
	}
	settleExplorationAfterDispatch := func(ctx context.Context, outcome string) error {
		if _, err := runtime.ExplorationStore.Settle(ctx, SameTierExplorationSettleInput{
			PoolKey:           poolKey,
			ReservationID:     selectedReservation.ReservationID,
			AccountRuntimeKey: selectedReservation.AccountRuntimeKey,
			Outcome:           outcome,
		}); err != nil {
			return err
		}
		settlementOutcome := "restored"
		if outcome == "dispatched" {
			settlementOutcome = "dispatched"
		}
		observeRouting(runtime, RoutingObservation{Kind: "exploration", Outcome: settlementOutcome})
		return nil
	}
	return &gatewayHotQualityGroupSelection[T]{
		accounts: orderedPayloads,
		result: gatewayHotQualityOrderResultFields{
			QualityReorderedTierKeys:       decision.Explanation.QualityReorderedTierKeys,
			LatencyDegradedOverrideApplied: decision.Explanation.LatencyDegradedOverrideApplied,
			SelectedAccountID:              decision.SelectedCandidate.AccountID,
			DispatchIntent:                 decision.DispatchIntent,
			ExplorationStatus:              "reserved",
			ExplorationReservation:         selectedReservation,
			SettleExplorationAfterDispatch: settleExplorationAfterDispatch,
			Explanation:                    &decision.Explanation,
		},
	}, nil
}

// orderedDecisionInput pairs the decision candidates with payload ordering.
func orderedDecisionInput[T any](
	payloads []orderedCandidatePayload[T],
	candidates []HotQualityCandidate,
	mode HotQualityRoutingMode,
	routeScopeKey string,
	exploration *SameTierExplorationDecisionState,
	cacheRates map[string]CacheRateWindow,
	cacheRateStale bool,
	speedThresholdMs int64,
) DecideHotQualityCandidateInput[HotQualityCandidate] {
	return DecideHotQualityCandidateInput[HotQualityCandidate]{
		Mode:             mode,
		RouteScopeKey:    routeScopeKey,
		Candidates:       candidates,
		Base:             func(candidate HotQualityCandidate) HotQualityCandidate { return candidate },
		Exploration:      exploration,
		CacheRates:       cacheRates,
		CacheRateStale:   cacheRateStale,
		SpeedThresholdMs: speedThresholdMs,
	}
}

func orderedPayloadsFromDecision[T any](
	payloads []orderedCandidatePayload[T],
	candidates []HotQualityCandidate,
	ordered []HotQualityCandidate,
) ([]orderedCandidatePayload[T], error) {
	// 候选规模与决策输出同阶：先建 runtime key→首个下标索引，避免对每个
	// 有序候选重复全量扫描（T365）。重复 runtime key 保留首个下标，与旧
	// 线性查找的命中语义一致。
	indexByRuntimeKey := make(map[string]int, len(candidates))
	for index, candidate := range candidates {
		if _, exists := indexByRuntimeKey[candidate.AccountRuntimeKey]; exists {
			continue
		}
		indexByRuntimeKey[candidate.AccountRuntimeKey] = index
	}
	result := make([]orderedCandidatePayload[T], 0, len(ordered))
	for _, orderedCandidate := range ordered {
		matchIndex, ok := indexByRuntimeKey[orderedCandidate.AccountRuntimeKey]
		if !ok {
			return nil, fmt.Errorf("热质量候选缺少账号 %s", orderedCandidate.AccountRuntimeKey)
		}
		// payloads 与 candidates 由调用方保证平行同长（旧线性查找同样按
		// candidates 下标直接索引 payloads）。
		result = append(result, payloads[matchIndex])
	}
	return result, nil
}

func firstAccountID(candidates []HotQualityCandidate) string {
	if len(candidates) == 0 {
		return ""
	}
	return candidates[0].AccountID
}

func observeRouting(runtime *GatewayHotQualityRuntime, observation RoutingObservation) {
	if runtime != nil && runtime.Observer != nil {
		runtime.Observer.ObserveGatewayRouting(observation)
	}
}

func sameTierExplorationDecisionState(
	state *SameTierExplorationState,
	nowMs int64,
	eligibleFirstPrimaryDispatch bool,
) (*SameTierExplorationDecisionState, error) {
	if state == nil {
		return nil, errors.New("同层探索状态缺失")
	}
	inFlight := make([]string, 0, len(state.Reservations))
	for _, reservation := range state.Reservations {
		inFlight = append(inFlight, reservation.AccountRuntimeKey)
	}
	cooldown := make(map[string]int64, len(state.CooldownUntilMsByRuntimeKey))
	for key, value := range state.CooldownUntilMsByRuntimeKey {
		cooldown[key] = value
	}
	return &SameTierExplorationDecisionState{
		Enabled:                           true,
		EligibleFirstPrimaryDispatch:      eligibleFirstPrimaryDispatch,
		CreditAccrualAlreadyApplied:       true,
		RequestAlreadyExplored:            false,
		HasLeftHighestNormalTier:          false,
		Credit:                            state.Credit,
		Cursor:                            state.Cursor,
		NowMs:                             nowMs,
		KnownSampleStaleAfterMs:           knownSampleStaleAfterMs,
		TargetInFlightRuntimeKeys:         inFlight,
		TargetCooldownUntilMsByRuntimeKey: cooldown,
	}, nil
}

func stableBindingOrders[T any](
	accounts []T,
	base func(T) GatewayHotQualityAccountView,
	provided map[string]int,
) (map[string]int, error) {
	result := make(map[string]int, len(accounts))
	for index, account := range accounts {
		runtimeKey, err := GatewayAccountRuntimeKey(base(account))
		if err != nil {
			return nil, err
		}
		order := index
		if providedOrder, ok := provided[runtimeKey]; ok && providedOrder >= 0 && int64(providedOrder) <= maxSafeInteger {
			order = providedOrder
		}
		result[runtimeKey] = order
	}
	return result, nil
}

func groupByProtocolProfile[T any](accounts []T, base func(T) GatewayHotQualityAccountView) ([]protocolAccountGroup[T], error) {
	var groups []protocolAccountGroup[T]
	indexByProfile := make(map[string]int)
	for _, account := range accounts {
		view := base(account)
		profile, err := runtimeRequiredKey(
			orDefaultString(view.ProviderProtocolProfileID, view.ProtocolCode+":"+view.ProtocolVersion),
			"protocolProfile",
		)
		if err != nil {
			return nil, err
		}
		if index, ok := indexByProfile[profile]; ok {
			groups[index].accounts = append(groups[index].accounts, account)
			continue
		}
		indexByProfile[profile] = len(groups)
		groups = append(groups, protocolAccountGroup[T]{protocolProfile: profile, accounts: []T{account}})
	}
	return groups, nil
}

func hotQualityScopeForAccount(
	account GatewayHotQualityAccountView,
	requestLane string,
	model *string,
) (HotQualityScope, error) {
	runtimeKey, err := GatewayAccountRuntimeKey(account)
	if err != nil {
		return HotQualityScope{}, err
	}
	protocolProfile, err := runtimeRequiredKey(
		orDefaultString(account.ProviderProtocolProfileID, account.ProtocolCode+":"+account.ProtocolVersion),
		"protocolProfile",
	)
	if err != nil {
		return HotQualityScope{}, err
	}
	return HotQualityScope{
		AccountRuntimeKey: runtimeKey,
		ProtocolProfile:   protocolProfile,
		RequestLane:       requestLane,
		ModelFamily:       GatewayHotQualityModelFamily(model),
	}, nil
}

var gatewayModelFamilyCatalog *HotQualityModelFamilyCatalog
var gatewayModelFamilyCatalogOnce sync.Once

// GatewayHotQualityModelFamily mirrors gatewayHotQualityModelFamily.
func GatewayHotQualityModelFamily(model *string) HotQualityModelFamily {
	gatewayModelFamilyCatalogOnce.Do(func() {
		families := make([]string, 0, hotQualityModelFamilyBucketCount)
		for index := 0; index < hotQualityModelFamilyBucketCount; index++ {
			families = append(families, fmt.Sprintf("model-bucket-%02x", index))
		}
		catalog, err := NewHotQualityModelFamilyCatalog(families, HotQualityModelFamilyCatalogLimit)
		if err != nil {
			panic(err)
		}
		gatewayModelFamilyCatalog = catalog
	})
	if model == nil {
		return HotQualityUnknownModelFamily
	}
	normalized := strings.ToLower(strings.TrimSpace(*model))
	if normalized == "" || len(normalized) > 256 {
		return HotQualityUnknownModelFamily
	}
	for i := 0; i < len(normalized); i++ {
		c := normalized[i]
		if c <= 0x1f || c == 0x7f {
			return HotQualityUnknownModelFamily
		}
	}
	digest := sha256.Sum256([]byte(normalized))
	return gatewayModelFamilyCatalog.Resolve(fmt.Sprintf("model-bucket-%02x", digest[0]))
}

func modelRank(account GatewayHotQualityAccountView, rankByAccountID map[string]int) int {
	value, ok := rankByAccountID[account.ID]
	if !ok {
		return 3
	}
	if value < 0 || int64(value) > maxSafeInteger {
		return 3
	}
	return value
}

type gatewayHotQualityRouteScopeKeyInput struct {
	SystemAccountID string
	RouteStrategyID string
	GroupID         string
	ProtocolProfile string
	RequestLane     string
}

// GatewayHotQualityRouteScopeKey mirrors gatewayHotQualityRouteScopeKey.
func GatewayHotQualityRouteScopeKey(input gatewayHotQualityRouteScopeKeyInput) (string, error) {
	systemAccountID, err := runtimeRequiredKey(input.SystemAccountID, "systemAccountId")
	if err != nil {
		return "", err
	}
	groupID, err := runtimeRequiredKey(input.GroupID, "groupId")
	if err != nil {
		return "", err
	}
	protocolProfile, err := runtimeRequiredKey(input.ProtocolProfile, "protocolProfile")
	if err != nil {
		return "", err
	}
	routeStrategyID := strings.TrimSpace(input.RouteStrategyID)
	if routeStrategyID == "" {
		routeStrategyID = "direct"
	}
	return encodedScopeKey([]string{systemAccountID, routeStrategyID, groupID, protocolProfile, input.RequestLane}), nil
}

// SameTierExplorationPoolKey mirrors sameTierExplorationPoolKey.
func SameTierExplorationPoolKey(routeScopeKey string, configurationTierKey string) (string, error) {
	normalizedRouteScopeKey, err := runtimeRequiredKey(routeScopeKey, "routeScopeKey")
	if err != nil {
		return "", err
	}
	normalizedTierKey, err := runtimeRequiredKey(configurationTierKey, "configurationTierKey")
	if err != nil {
		return "", err
	}
	return encodedScopeKey([]string{normalizedRouteScopeKey, normalizedTierKey}), nil
}

// runtimeRequiredKey is the error-returning form of requiredRuntimeKey.
func runtimeRequiredKey(value string, name string) (string, error) {
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return "", fmt.Errorf("%s不能为空", name)
	}
	return normalized, nil
}

func runtimeNormalizedNow(value int64) (int64, error) {
	if value < 0 || value > maxSafeInteger {
		return 0, errors.New("当前时间必须是非负安全整数")
	}
	return value, nil
}

func orDefaultString(value string, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// derefOrDefault 解引用可选 int64（原 memory_store.go 的共享小工具，
// redis store 继续消费）。
func derefOrDefault(value *int64, fallback func() int64) int64 {
	if value != nil {
		return *value
	}
	return fallback()
}

// assertOutcomeClass / boundedIdentity / normalizedNowMs 是 redis store 共用
// 的输入校验小工具（原 memory_store.go 共享面，随 memory store 退役上移）。
func assertFailureScope(value string) error {
	switch value {
	case FailureScopeNone, FailureScopeKey, FailureScopeProtocolModel, FailureScopeAccount, FailureScopeUpstreamBucket:
		return nil
	}
	return errors.New("热质量 failureScope 非法")
}

func assertTerminalSource(value string) error {
	switch value {
	case TerminalSourceGatewayTransport, TerminalSourceUpstreamResponse, TerminalSourceExplicitPolicy, TerminalSourceRequestLifecycle:
		return nil
	}
	return errors.New("热质量 terminal source 非法")
}

func assertOutcomeClass(value string) error {
	switch value {
	case TerminalOutcomeCompletedResponse,
		TerminalOutcomeUpstreamResponseFailure,
		TerminalOutcomeExplicitPolicyFailure,
		TerminalOutcomeTransportFailure,
		TerminalOutcomeTimeout,
		TerminalOutcomeReadInterruption,
		TerminalOutcomeIncompleteResponse,
		TerminalOutcomeUnknown,
		TerminalOutcomeClientCancellation:
		return nil
	}
	return errors.New("热质量 outcomeClass 非法")
}

func boundedIdentity(value string, name string) (string, error) {
	normalized := trimSpace(value)
	if normalized == "" || len(normalized) > 256 {
		return "", fmt.Errorf("%s 必须是 1 到 256 字符", name)
	}
	return normalized, nil
}

func normalizedNowMs(value int64) (int64, error) {
	if value < 0 || value > maxSafeInteger {
		return 0, errors.New("nowMs 必须是非负安全整数")
	}
	return value, nil
}

func incrementInt64(value int64) int64 {
	if value >= maxSafeInteger {
		return maxSafeInteger
	}
	return value + 1
}

func expirationAt(now int64, ttlMs int64) int64 {
	expires := now + ttlMs
	if expires > maxSafeInteger {
		return maxSafeInteger
	}
	return expires
}

func maximumInt64(left *int64, right int64) *int64 {
	if left == nil {
		value := right
		return &value
	}
	if *left < right {
		value := right
		return &value
	}
	return left
}

// trimSpace mirrors the JS String.prototype.trim.
func trimSpace(value string) string {
	return strings.TrimSpace(value)
}

func intPtr(value int) *int { return &value }

func defaultUnixMilli() int64 { return time.Now().UnixMilli() }

// newUUIDv4 mirrors Node randomUUID().
func newUUIDv4() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16]), nil
}

func selectionViewOrNil(snapshot *HotQualitySnapshot) *HotQualitySelectionSnapshot {
	if snapshot == nil {
		return nil
	}
	view := snapshot.SelectionView()
	return &view
}
