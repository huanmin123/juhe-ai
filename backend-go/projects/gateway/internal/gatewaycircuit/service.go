package gatewaycircuit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

const (
	gatewayAccountCircuitKnownModelLimit       = 256
	gatewayAccountCircuitUnknownModelBucket    = "unknown"
	gatewayAccountCircuitFailureEvidenceMarker = "|request_evidence_sha256="
)

// Transport failure kinds mirror GatewayAccountCircuitTransportFailureKind.
const (
	TransportFailureKindTransport      = "transport"
	TransportFailureKindTimeout        = "timeout"
	TransportFailureKindReadIncomplete = "read_incomplete"
)

// TransportFailure mirrors GatewayAccountCircuitTransportFailure.
type TransportFailure struct {
	Kind   string
	Reason string
}

// Confirmation mirrors GatewayAccountCircuitConfirmation.
type Confirmation struct {
	Scope             Scope
	ScopeKey          string
	AccountRuntimeKey string
	Generation        int64
	DispatchRevision  string
	LeaseID           string
}

// FailureDecision mirrors GatewayAccountCircuitFailureDecision.
type FailureDecision struct {
	// Outcome is 'confirmation_acquired' | 'suspected' | 'observer_neutral' | 'blocked'.
	Outcome      string
	Confirmation *Confirmation
	State        State
}

// Failure decision outcomes.
const (
	DecisionConfirmationAcquired = "confirmation_acquired"
	DecisionSuspected            = "suspected"
	DecisionObserverNeutral      = "observer_neutral"
	DecisionBlocked              = "blocked"
)

// PrepareResult mirrors GatewayAccountCircuitPrepareResult.
type PrepareResult struct {
	// Outcome is 'dispatchable' | 'blocked'.
	Outcome string
	Attempt *Attempt
	State   *State
}

// Prepare outcomes.
const (
	PrepareDispatchable = "dispatchable"
	PrepareBlocked      = "blocked"
)

// CircuitOperation mirrors GatewayRoutingCircuitOperation (the operations the
// observability stream consumes).
type CircuitOperation string

const (
	OperationSuspect              CircuitOperation = "suspect"
	OperationAcquireConfirmation  CircuitOperation = "acquire_confirmation"
	OperationCompleteConfirmation CircuitOperation = "complete_confirmation"
	OperationReplaceRevision      CircuitOperation = "replace_revision"
	OperationRecordParentEvidence CircuitOperation = "record_parent_evidence"
)

// MutationEvent mirrors the onMutation callback input.
type MutationEvent struct {
	Scope         Scope
	State         State
	Status        string
	Operation     CircuitOperation
	PreviousPhase string
}

// RoutingObservabilityEvent carries the observeGatewayRouting payloads the
// Node service emits; production wiring forwards them to the metrics sink.
type RoutingObservabilityEvent struct {
	Kind      string // 'circuit_dispatch' | 'circuit_mutation' | 'circuit_transition'
	Outcome   string
	Phase     string
	Operation string
	Status    string
	LeaseKind string
	From      string
	To        string
	Source    string
	// AccountRuntimeKey 是可选账户线索（第二批日志补齐 4）：仅用于观测日志
	// 归属，不参与 metric key 与记账聚合；零值（未填）保持既有行为。
	AccountRuntimeKey string
}

// ServiceOptions mirrors GatewayAccountCircuitServiceOptions.
type ServiceOptions struct {
	Now                              func() int64
	CreateID                         func() string
	OnMutation                       func(ctx context.Context, input MutationEvent) error
	IsRuntimeStateReady              func(accountRuntimeKey string) bool
	EnsureRuntimeStateReady          func(ctx context.Context, accountRuntimeKey string) (bool, error)
	EscalationDistinctScopeThreshold *int64
	EscalationWindowMs               *int64
	Settings                         Settings
	Random                           func() float64
	// BackgroundProbeDisabled 判定账户是否处于手动模式（后台自动探测总开关
	// background_probe_enabled=0，总开关设计 §3）：真实流量的 escalation/
	// incident 建立入口（SUSPECT 建立）对该类账户跳过——账户级不建 incident，
	// 请求级排除与既有 incident 的 PrepareAttempt 参与不受影响。查询失败失败
	// 关闭（2026-10-30 复审 Minor：读失败按手动模式跳过建立，避免给手动账户
	// 建出无恢复探针的滞留 incident）；该门只在 transport 失败结算时触发，
	// 一次读失败的代价是本轮 escalation 缺席（后续失败重试），不影响请求链路
	// 其余部分。行缺失/列 NULL 仍视为开启（查询实现侧语义，不属读取失败）。
	// nil 表示未装配（不设门，测试形态）。生产由组合根注入主键单列 SELECT
	// （对齐 W1 freshness 门成本论证）。
	BackgroundProbeDisabled func(ctx context.Context, accountRuntimeKey string) (bool, error)
	// Logger 用于非请求关键路径的留痕（如确认槽位释放补结算失败）；
	// nil 默认 NopLogger，保持静默行为。生产由组合根注入。
	Logger Logger
}

// PrepareAttemptInput mirrors PrepareGatewayAccountCircuitAttemptInput.
type PrepareAttemptInput struct {
	Account                      gatewayruntimecache.OpenAIAccountSecret
	RequestLane                  string
	Model                        *string
	ConfirmationLeaseDurationMs  int64
	ConfirmationEligible         *bool
	ConfirmationFailuresRequired *int64
	Confirmation                 *Confirmation
	FailureEvidenceKey           *string
}

type observerState struct {
	generation                 int64
	dispatchRevision           string
	expectedFailureEvidenceKey string
	observerEvidenceKey        string
	state                      State
}

type confirmationSettlementIntent struct {
	outcome                    string
	reason                     *string
	failureEvidenceKey         *string
	framingCompleteDisposition *string
}

type confirmationSettlement struct {
	outcome string
	result  MutationResult
}

// settlementDone 关闭即表示在途结算完成；结果（或错误）从
// confirmationSettled / settlementErr 读取，保证任意数量的并发结算方都能拿到
// 同一份结果（Node：所有调用方 await 同一个 promise）。
// Attempt mirrors GatewayAccountCircuitAttempt.
type Attempt struct {
	service                      *CircuitService
	Scope                        Scope
	DispatchRevision             string
	ConfirmationLeaseDurationMs  int64
	ConfirmationFailuresRequired int64
	IsObserver                   bool

	mu                                     sync.Mutex
	requestRecoveryGeneration              *int64
	requestRecoveryEvidenceKey             *string
	confirmationKeyRotationFailureObserved bool
	confirmation                           *Confirmation
	confirmationSettlementIntent           *confirmationSettlementIntent
	confirmationSettled                    *confirmationSettlement
	settlementDone                         chan struct{}
	settlementErr                          error
	failureEvidenceKey                     *string
	observer                               *observerState
}

// IsConfirmation mirrors the isConfirmation getter.
func (a *Attempt) IsConfirmation() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.confirmation != nil
}

// ReportFramingComplete mirrors reportFramingComplete. A nil result mirrors
// the Node undefined return.
func (a *Attempt) ReportFramingComplete(ctx context.Context) (*MutationResult, error) {
	// BUG-0384：帧完成是成功侧治愈信号（SUSPECT→RECOVERING、失败证据清零），
	// 属交付后记账——客户端在响应交付后断开时请求 ctx 已 canceled，主结算块
	// （chain_v1_loop settlePostVerdictUpstreamAttempts）以必败 WARN 收场（生产
	// 2026-12-09 gateway_account_circuit_framing_complete_report_failed）；
	// observer 臂（completeObserverFraming）与普通 CLOSED 臂（清升级证据）没有
	// 链面兜底重放，首败即丢失。结算 IO 用 WithoutCancel 脱离请求生命周期
	// （保留 context 值供 trace；进程退出仍是终止边界）。失败侧
	// ReportTransportFailure 的 aborted 跳过语义不受影响（该语义在调用面条件，
	// 不依赖 ctx）。
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	keyRotationFailureObserved := a.confirmationKeyRotationFailureObserved
	settled := a.confirmationSettled
	hasConfirmation := a.confirmation != nil
	scope := a.Scope
	a.mu.Unlock()

	if hasConfirmation || settled != nil {
		var disposition *string
		if keyRotationFailureObserved {
			closed := "closed"
			disposition = &closed
		}
		settlement, err := a.settleConfirmation(ctx, confirmationSettlementIntent{
			outcome:                    OutcomeFramingComplete,
			framingCompleteDisposition: disposition,
		})
		if err != nil {
			return nil, err
		}
		result := settlement.result
		return &result, nil
	}

	a.mu.Lock()
	observer := a.observer
	requestRecoveryGeneration := a.requestRecoveryGeneration
	requestRecoveryEvidenceKey := a.requestRecoveryEvidenceKey
	a.mu.Unlock()

	if observer != nil {
		result, err := a.service.completeObserverFraming(ctx, completeObserverFramingInput{
			scope:                      scope,
			generation:                 observer.generation,
			dispatchRevision:           observer.dispatchRevision,
			expectedFailureEvidenceKey: observer.expectedFailureEvidenceKey,
			observerEvidenceKey:        observer.observerEvidenceKey,
		})
		if err != nil {
			return nil, err
		}
		return &result, nil
	}
	if requestRecoveryGeneration != nil {
		result, err := a.service.completeRequestFramingAfterKeyRotation(ctx, keyRotationFramingInput{
			scope:              scope,
			generation:         *requestRecoveryGeneration,
			dispatchRevision:   a.DispatchRevision,
			failureEvidenceKey: requestRecoveryEvidenceKey,
		})
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.requestRecoveryGeneration = nil
		a.requestRecoveryEvidenceKey = nil
		a.mu.Unlock()
		return &result, nil
	}
	if a.IsConfirmation() {
		return nil, nil
	}
	if err := a.service.clearAccountEscalationEvidenceAfterFramingComplete(ctx, scope, a.DispatchRevision); err != nil {
		return nil, err
	}
	return nil, nil
}

// ReportTransportFailure mirrors reportTransportFailure.
func (a *Attempt) ReportTransportFailure(ctx context.Context, failure TransportFailure) (FailureDecision, error) {
	failureReason, err := requiredText(failure.Reason, "failure.reason")
	if err != nil {
		return FailureDecision{}, err
	}
	a.mu.Lock()
	hasConfirmation := a.confirmation != nil
	settled := a.confirmationSettled
	failureEvidenceKey := a.failureEvidenceKey
	confirmationFailuresRequired := a.ConfirmationFailuresRequired
	scope := a.Scope
	dispatchRevision := a.DispatchRevision
	observer := a.observer
	a.mu.Unlock()

	if hasConfirmation || settled != nil {
		settlement, err := a.settleConfirmation(ctx, confirmationSettlementIntent{
			outcome:            OutcomeTransportFailure,
			reason:             strPtr(failureReason),
			failureEvidenceKey: failureEvidenceKey,
		})
		if err != nil {
			return FailureDecision{}, err
		}
		if settlement.outcome == OutcomeTransportFailure && settlement.result.State.Phase == PhaseSuspect {
			generation := settlement.result.State.Generation
			a.mu.Lock()
			a.requestRecoveryGeneration = &generation
			if len(settlement.result.State.FailureEvidenceKeys) > 0 {
				last := settlement.result.State.FailureEvidenceKeys[len(settlement.result.State.FailureEvidenceKeys)-1]
				a.requestRecoveryEvidenceKey = &last
			} else {
				a.requestRecoveryEvidenceKey = nil
			}
			a.mu.Unlock()
		}
		outcome := DecisionObserverNeutral
		if settlement.outcome == OutcomeTransportFailure {
			outcome = DecisionBlocked
		}
		return FailureDecision{Outcome: outcome, State: settlement.result.State}, nil
	}
	if observer != nil {
		return FailureDecision{Outcome: DecisionObserverNeutral, State: observer.state}, nil
	}
	decision, err := a.service.SuspectForegroundFailure(ctx, suspectForegroundInput{
		scope:                        scope,
		dispatchRevision:             dispatchRevision,
		confirmationFailuresRequired: &confirmationFailuresRequired,
		reason:                       fmt.Sprintf("%s:%s", failure.Kind, failureReason),
		failureEvidenceKey:           failureEvidenceKey,
	})
	if err != nil {
		return FailureDecision{}, err
	}
	if decision.Outcome == DecisionSuspected {
		a.mu.Lock()
		generation := decision.State.Generation
		a.requestRecoveryGeneration = &generation
		if last, ok, err := LastFailureEvidenceKey(decision.State); err == nil && ok {
			key := last
			a.requestRecoveryEvidenceKey = &key
		} else if err != nil {
			a.mu.Unlock()
			return FailureDecision{}, err
		} else {
			a.requestRecoveryEvidenceKey = nil
		}
		a.mu.Unlock()
	}
	return decision, nil
}

// DeferConfirmationTransportFailureForKeyRotation mirrors
// deferConfirmationTransportFailureForKeyRotation.
func (a *Attempt) DeferConfirmationTransportFailureForKeyRotation() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.confirmation == nil || a.confirmationSettlementIntent != nil {
		return false
	}
	a.confirmationKeyRotationFailureObserved = true
	return true
}

// ReportUnknown mirrors reportUnknown.
func (a *Attempt) ReportUnknown(ctx context.Context) (*MutationResult, error) {
	// BUG-0384：中性结算（保持 SUSPECT、立即释放确认租约）无归因副作用，同样
	// 属交付后记账——纯客户端断连在链面归 GatewayLocalFailure 中性臂
	// （chain_v1.go），结算必须可靠落地。入口脱离同时覆盖无兜底重放的
	// observer 臂与普通 CLOSED 臂，消除主结算块裸 ctx 的必败 WARN。aborted
	// 不调用中性臂的归因语义由调用面条件承担；confirmation 租约的失败重放
	// 语义不变（settleConfirmation 失败可重入）。
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	hasConfirmation := a.confirmation != nil
	settled := a.confirmationSettled
	a.mu.Unlock()
	if hasConfirmation || settled != nil {
		settlement, err := a.settleConfirmation(ctx, confirmationSettlementIntent{outcome: OutcomeUnknown})
		if err != nil {
			return nil, err
		}
		result := settlement.result
		return &result, nil
	}
	return nil, nil
}

// settleConfirmation mirrors the private settleConfirmation: the first
// observed terminal outcome owns the lease.
func (a *Attempt) settleConfirmation(ctx context.Context, requested confirmationSettlementIntent) (confirmationSettlement, error) {
	a.mu.Lock()
	if a.confirmationSettled != nil {
		settled := *a.confirmationSettled
		a.mu.Unlock()
		return settled, nil
	}
	confirmation := a.confirmation
	if confirmation == nil {
		a.mu.Unlock()
		return confirmationSettlement{}, errors.New("settleConfirmation called without a confirmation")
	}
	if a.confirmationSettlementIntent == nil {
		intentCopy := requested
		a.confirmationSettlementIntent = &intentCopy
	}
	intent := *a.confirmationSettlementIntent
	if a.settlementDone != nil {
		done := a.settlementDone
		a.mu.Unlock()
		<-done
		a.mu.Lock()
		settled := a.confirmationSettled
		settleErr := a.settlementErr
		a.mu.Unlock()
		if settleErr != nil {
			return confirmationSettlement{}, settleErr
		}
		if settled != nil {
			return *settled, nil
		}
		return confirmationSettlement{}, errors.New("settlement finished without a result")
	}
	done := make(chan struct{})
	a.settlementDone = done
	a.mu.Unlock()

	result, err := a.service.CompleteConfirmation(ctx, *confirmation, intent.outcome, intent.reason, intent.failureEvidenceKey, intent.framingCompleteDisposition)
	if err != nil {
		a.mu.Lock()
		a.settlementDone = nil
		a.settlementErr = err
		a.mu.Unlock()
		close(done)
		return confirmationSettlement{}, err
	}
	completed := confirmationSettlement{outcome: intent.outcome, result: result}
	a.mu.Lock()
	a.confirmationSettled = &completed
	a.confirmation = nil
	a.confirmationKeyRotationFailureObserved = false
	a.settlementErr = nil
	a.mu.Unlock()
	close(done)
	return completed, nil
}

// CircuitService mirrors GatewayAccountCircuitService.
type CircuitService struct {
	store                            Store
	now                              func() int64
	createID                         func() string
	onMutation                       func(ctx context.Context, input MutationEvent) error
	isRuntimeStateReady              func(accountRuntimeKey string) bool
	ensureRuntimeStateReady          func(ctx context.Context, accountRuntimeKey string) (bool, error)
	backgroundProbeDisabled          func(ctx context.Context, accountRuntimeKey string) (bool, error)
	escalationDistinctScopeThreshold int64
	escalationWindowMs               int64
	settings                         Settings
	random                           func() float64
	observability                    func(event RoutingObservabilityEvent)
	logger                           Logger
}

// NewCircuitService mirrors new GatewayAccountCircuitService.
func NewCircuitService(store Store, options ServiceOptions) (*CircuitService, error) {
	settings := options.Settings
	if len(settings.AccountCircuitBackoffMs) == 0 {
		settings = DefaultSettings()
	}
	threshold, err := NormalizeEscalationDistinctScopeThreshold(options.EscalationDistinctScopeThreshold, settings.AccountCircuitEscalationDistinctScopeThreshold)
	if err != nil {
		return nil, err
	}
	windowMs, err := NormalizeEscalationWindowMs(options.EscalationWindowMs, settings.AccountCircuitEscalationWindowMs)
	if err != nil {
		return nil, err
	}
	now := options.Now
	if now == nil {
		now = defaultNowMs
	}
	createID := options.CreateID
	if createID == nil {
		createID = defaultCreateID
	}
	isReady := options.IsRuntimeStateReady
	if isReady == nil {
		isReady = func(string) bool { return true }
	}
	random := options.Random
	if random == nil {
		random = defaultRandom
	}
	logger := options.Logger
	if logger == nil {
		logger = NopLogger
	}
	return &CircuitService{
		store:                            store,
		now:                              now,
		createID:                         createID,
		onMutation:                       options.OnMutation,
		isRuntimeStateReady:              isReady,
		ensureRuntimeStateReady:          options.EnsureRuntimeStateReady,
		backgroundProbeDisabled:          options.BackgroundProbeDisabled,
		escalationDistinctScopeThreshold: threshold,
		escalationWindowMs:               windowMs,
		settings:                         settings,
		random:                           random,
		observability:                    nil,
		logger:                           logger,
	}, nil
}

// SetObservabilitySink wires the routing observability sink (Node observes
// through the singleton service; Go takes an explicit hook).
func (s *CircuitService) SetObservabilitySink(sink func(event RoutingObservabilityEvent)) {
	s.observability = sink
}

func (s *CircuitService) observe(event RoutingObservabilityEvent) {
	if s.observability != nil {
		s.observability(event)
	}
}

func (s *CircuitService) observeBlockedDispatch(state State) {
	if state.Phase == PhaseClosed {
		return
	}
	s.observe(RoutingObservabilityEvent{
		Kind:              "circuit_dispatch",
		Outcome:           "blocked",
		Phase:             state.Phase,
		AccountRuntimeKey: state.Scope.AccountRuntimeKey,
	})
}

func (s *CircuitService) notifyMutation(
	ctx context.Context,
	operation CircuitOperation,
	scope Scope,
	result MutationResult,
	previousPhase string,
) error {
	if s.onMutation == nil || result.Status == MutationNotFound {
		return nil
	}
	for _, relatedState := range result.RelatedStates.Slice() {
		if err := s.onMutation(ctx, MutationEvent{
			Scope:     relatedState.Scope,
			State:     relatedState,
			Status:    MutationApplied,
			Operation: operation,
		}); err != nil {
			return err
		}
	}
	return s.onMutation(ctx, MutationEvent{
		Scope:         scope,
		State:         result.State,
		Status:        result.Status,
		Operation:     operation,
		PreviousPhase: previousPhase,
	})
}

// nowPtr returns a fresh clock sample as a pointer (Node passes this.now()
// per call).
func (s *CircuitService) nowPtr() *int64 {
	now := s.now()
	return &now
}

// PrepareAttempt mirrors prepareAttempt.
func (s *CircuitService) PrepareAttempt(ctx context.Context, input PrepareAttemptInput) (PrepareResult, error) {
	scope, err := GatewayAccountProtocolModelScope(input.Account, input.RequestLane, input.Model)
	if err != nil {
		return PrepareResult{}, err
	}
	dispatchRevision, err := AccountCircuitDispatchRevision(input.Account)
	if err != nil {
		return PrepareResult{}, err
	}
	leaseDurationMs, err := positiveDuration(input.ConfirmationLeaseDurationMs)
	if err != nil {
		return PrepareResult{}, err
	}
	confirmationFailuresRequiredValue := DefaultConfirmationFailuresRequired
	if input.ConfirmationFailuresRequired != nil {
		confirmationFailuresRequiredValue = *input.ConfirmationFailuresRequired
	}
	confirmationFailuresRequired, err := boundedConfirmationFailuresRequired(confirmationFailuresRequiredValue)
	if err != nil {
		return PrepareResult{}, err
	}
	expectedScopeKey, err := ScopeKey(scope)
	if err != nil {
		return PrepareResult{}, err
	}

	runtimeStateReady := s.isRuntimeStateReady(scope.AccountRuntimeKey)
	if !runtimeStateReady && s.ensureRuntimeStateReady != nil {
		ready, err := s.ensureRuntimeStateReady(ctx, scope.AccountRuntimeKey)
		if err != nil {
			return PrepareResult{}, err
		}
		runtimeStateReady = ready
	}
	if !runtimeStateReady {
		s.observe(RoutingObservabilityEvent{
			Kind:              "circuit_dispatch",
			Outcome:           "rebuild_blocked",
			Phase:             PhaseSuspect,
			AccountRuntimeKey: scope.AccountRuntimeKey,
		})
		blocked := ClosedState(scope, dispatchRevision, 0, "runtime-state-rebuilding", s.now())
		blocked.Phase = PhaseSuspect
		blocked.FailureReason = strPtr("runtime_state_rebuilding")
		return PrepareResult{Outcome: PrepareBlocked, State: &blocked}, nil
	}

	accountScope := Scope{Kind: ScopeKindAccount, AccountRuntimeKey: scope.AccountRuntimeKey}
	accountState, err := s.store.Get(ctx, accountScope, s.nowPtr())
	if err != nil {
		return PrepareResult{}, err
	}
	if accountState.DispatchRevision != "" && accountState.DispatchRevision != dispatchRevision {
		replaced, err := s.store.ReplaceDispatchRevision(ctx, ReplaceDispatchRevisionInput{
			Scope:            accountScope,
			DispatchRevision: dispatchRevision,
			TransitionID:     s.createID(),
			NowMs:            s.nowPtr(),
		})
		if err != nil {
			return PrepareResult{}, err
		}
		if err := s.notifyMutation(ctx, OperationReplaceRevision, accountScope, replaced, accountState.Phase); err != nil {
			return PrepareResult{}, err
		}
		accountState = replaced.State
		if replaced.Status == MutationStaleDispatchRevision {
			s.observeBlockedDispatch(accountState)
			state := accountState
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
	}
	if accountState.Phase != PhaseClosed {
		s.observeBlockedDispatch(accountState)
		state := accountState
		return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
	}

	if input.Confirmation != nil {
		if input.ConfirmationEligible != nil && !*input.ConfirmationEligible {
			if _, err := s.CompleteConfirmation(ctx, *input.Confirmation, OutcomeUnknown, nil, nil, nil); err != nil {
				return PrepareResult{}, err
			}
			state, err := s.store.Get(ctx, scope, s.nowPtr())
			if err != nil {
				return PrepareResult{}, err
			}
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		if input.Confirmation.ScopeKey != expectedScopeKey ||
			input.Confirmation.AccountRuntimeKey != scope.AccountRuntimeKey ||
			input.Confirmation.DispatchRevision != dispatchRevision {
			state, err := s.store.Get(ctx, scope, s.nowPtr())
			if err != nil {
				return PrepareResult{}, err
			}
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		state, err := s.store.Get(ctx, scope, s.nowPtr())
		if err != nil {
			return PrepareResult{}, err
		}
		if sameRequestFailureEvidence(state, input.FailureEvidenceKey) {
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		leaseMatches := state.Lease != nil && state.Lease.Kind == LeaseKindConfirmation &&
			state.Lease.LeaseID == input.Confirmation.LeaseID
		if state.Phase != PhaseSuspect ||
			state.Generation != input.Confirmation.Generation ||
			state.DispatchRevision != input.Confirmation.DispatchRevision ||
			!leaseMatches {
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		return PrepareResult{
			Outcome: PrepareDispatchable,
			Attempt: newAttempt(s, scope, dispatchRevision, leaseDurationMs, confirmationFailuresRequired, cloneConfirmation(input.Confirmation), normalizedFailureEvidenceKey(input.FailureEvidenceKey), nil),
		}, nil
	}

	state, err := s.store.Get(ctx, scope, s.nowPtr())
	if err != nil {
		return PrepareResult{}, err
	}
	if state.DispatchRevision != "" && state.DispatchRevision != dispatchRevision {
		replaced, err := s.store.ReplaceDispatchRevision(ctx, ReplaceDispatchRevisionInput{
			Scope:            scope,
			DispatchRevision: dispatchRevision,
			TransitionID:     s.createID(),
			NowMs:            s.nowPtr(),
		})
		if err != nil {
			return PrepareResult{}, err
		}
		if err := s.notifyMutation(ctx, OperationReplaceRevision, scope, replaced, state.Phase); err != nil {
			return PrepareResult{}, err
		}
		state = replaced.State
		if replaced.Status == MutationStaleDispatchRevision {
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
	}
	if state.Phase == PhaseClosed {
		return PrepareResult{
			Outcome: PrepareDispatchable,
			Attempt: newAttempt(s, scope, dispatchRevision, leaseDurationMs, confirmationFailuresRequired, nil, normalizedFailureEvidenceKey(input.FailureEvidenceKey), nil),
		}, nil
	}
	if state.Phase == PhaseSuspect && state.DispatchRevision == dispatchRevision {
		if input.ConfirmationEligible != nil && !*input.ConfirmationEligible {
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		confirmationEvidenceKey := normalizedFailureEvidenceKey(input.FailureEvidenceKey)
		if confirmationEvidenceKey == nil || sameRequestFailureEvidence(state, confirmationEvidenceKey) {
			s.observeBlockedDispatch(state)
			return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
		}
		decision, err := s.acquireConfirmation(ctx, scope, state, leaseDurationMs, *confirmationEvidenceKey)
		if err != nil {
			return PrepareResult{}, err
		}
		if decision.Outcome == DecisionConfirmationAcquired {
			// Mirror releaseAcquiredConfirmation: best-effort release of the
			// lease with one replayed attempt when the release fails.
			currentParent, err := s.store.Get(ctx, accountScope, s.nowPtr())
			if err != nil {
				s.releaseAcquiredConfirmation(ctx, decision.Confirmation)
				return PrepareResult{}, err
			}
			parentMismatch := currentParent.Phase != PhaseClosed ||
				(currentParent.DispatchRevision != "" && currentParent.DispatchRevision != dispatchRevision)
			if parentMismatch {
				s.releaseAcquiredConfirmation(ctx, decision.Confirmation)
				s.observeBlockedDispatch(currentParent)
				return PrepareResult{Outcome: PrepareBlocked, State: &currentParent}, nil
			}
			return PrepareResult{
				Outcome: PrepareDispatchable,
				Attempt: newAttempt(s, scope, dispatchRevision, leaseDurationMs, confirmationFailuresRequired, decision.Confirmation, normalizedFailureEvidenceKey(input.FailureEvidenceKey), nil),
			}, nil
		}
		candidateState := decision.State
		expectedFailureEvidenceKey, ok, err := LastFailureEvidenceKey(candidateState)
		if err != nil {
			return PrepareResult{}, err
		}
		observerKeys, err := FailureEvidenceKeysOf(candidateState)
		if err != nil {
			return PrepareResult{}, err
		}
		if candidateState.Phase == PhaseSuspect &&
			candidateState.DispatchRevision == dispatchRevision &&
			candidateState.ShadowedByIncidentID == nil &&
			ok && expectedFailureEvidenceKey != "" &&
			!containsString(observerKeys, *confirmationEvidenceKey) {
			return PrepareResult{
				Outcome: PrepareDispatchable,
				Attempt: newAttempt(s, scope, dispatchRevision, leaseDurationMs, confirmationFailuresRequired, nil, confirmationEvidenceKey, &observerState{
					generation:                 candidateState.Generation,
					dispatchRevision:           candidateState.DispatchRevision,
					expectedFailureEvidenceKey: expectedFailureEvidenceKey,
					observerEvidenceKey:        *confirmationEvidenceKey,
					state:                      candidateState,
				}),
			}, nil
		}
		s.observeBlockedDispatch(candidateState)
		return PrepareResult{Outcome: PrepareBlocked, State: &candidateState}, nil
	}
	s.observeBlockedDispatch(state)
	return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
}

// CheckDispatchAdmission 是 PrepareAttempt 的只读准入判定（T91-6 / B2-M5）：
// 同账户安全重试（coordination.SameAccountRetry 钉住单账户）在真正发送前必须
// 经过与常规候选相同的电路阻断判定，但不产生 Attempt——不申请/完成
// confirmation、不写失败计数，因此不会重复计数或重复写 confirmation。
//
// 阻断口径与 PrepareAttempt 的准入段一致：运行态未就绪 → 阻断（fail-closed，
// 与 prepare 的 retirement 判定同源）；账户 scope 或协议模型 scope 处于非
// CLOSED 相位（OPEN/SUSPECT/HALF_OPEN/…) 且 dispatchRevision 与本次派发一致 →
// 阻断。dispatchRevision 不匹配（或空）的旧状态属于新配置代：常规
// PrepareAttempt 会先 ReplaceDispatchRevision 得到全新 CLOSED 状态再放行，
// 只读判定等值放行且不写状态。
func (s *CircuitService) CheckDispatchAdmission(ctx context.Context, input PrepareAttemptInput) (PrepareResult, error) {
	scope, err := GatewayAccountProtocolModelScope(input.Account, input.RequestLane, input.Model)
	if err != nil {
		return PrepareResult{}, err
	}
	dispatchRevision, err := AccountCircuitDispatchRevision(input.Account)
	if err != nil {
		return PrepareResult{}, err
	}
	runtimeStateReady := s.isRuntimeStateReady(scope.AccountRuntimeKey)
	if !runtimeStateReady && s.ensureRuntimeStateReady != nil {
		ready, err := s.ensureRuntimeStateReady(ctx, scope.AccountRuntimeKey)
		if err != nil {
			return PrepareResult{}, err
		}
		runtimeStateReady = ready
	}
	if !runtimeStateReady {
		s.observe(RoutingObservabilityEvent{
			Kind:              "circuit_dispatch",
			Outcome:           "rebuild_blocked",
			Phase:             PhaseSuspect,
			AccountRuntimeKey: scope.AccountRuntimeKey,
		})
		blocked := ClosedState(scope, dispatchRevision, 0, "runtime-state-rebuilding", s.now())
		blocked.Phase = PhaseSuspect
		blocked.FailureReason = strPtr("runtime_state_rebuilding")
		return PrepareResult{Outcome: PrepareBlocked, State: &blocked}, nil
	}

	accountScope := Scope{Kind: ScopeKindAccount, AccountRuntimeKey: scope.AccountRuntimeKey}
	accountState, err := s.store.Get(ctx, accountScope, s.nowPtr())
	if err != nil {
		return PrepareResult{}, err
	}
	if blocked, state := circuitAdmissionBlocked(accountState, dispatchRevision); blocked {
		s.observeBlockedDispatch(state)
		return PrepareResult{Outcome: PrepareBlocked, State: &state}, nil
	}
	state, err := s.store.Get(ctx, scope, s.nowPtr())
	if err != nil {
		return PrepareResult{}, err
	}
	if blocked, blockedState := circuitAdmissionBlocked(state, dispatchRevision); blocked {
		s.observeBlockedDispatch(blockedState)
		return PrepareResult{Outcome: PrepareBlocked, State: &blockedState}, nil
	}
	return PrepareResult{Outcome: PrepareDispatchable}, nil
}

// circuitAdmissionBlocked 报告当前配置代的非 CLOSED 电路状态：只有
// dispatchRevision 与本次派发一致且 phase != CLOSED 才阻断；空 revision（尚无
// 状态）或 revision 漂移（旧配置代）等价于全新 CLOSED，不阻断。
func circuitAdmissionBlocked(state State, dispatchRevision string) (bool, State) {
	if state.DispatchRevision == "" || state.DispatchRevision != dispatchRevision {
		return false, state
	}
	if state.Phase == PhaseClosed {
		return false, state
	}
	return true, state
}

// releaseAcquiredConfirmation mirrors releaseAcquiredConfirmation: complete
// as unknown; on failure replay the exact same completion once.
func (s *CircuitService) releaseAcquiredConfirmation(ctx context.Context, confirmation *Confirmation) {
	if confirmation == nil {
		return
	}
	_, err := s.CompleteConfirmation(ctx, *confirmation, OutcomeUnknown, nil, nil, nil)
	if err == nil {
		return
	}
	if _, retryErr := s.CompleteConfirmation(ctx, *confirmation, OutcomeUnknown, nil, nil, nil); retryErr != nil {
		// BUG-0222：补结算重放仍失败时确认槽位只能等租约超时回收，此处
		// 必须留痕，否则槽位悬挂无线索可查。重放失败不改变调用方
		// best-effort 语义，错误不向请求路径传播。
		s.logger.Warn(map[string]any{
			"event":             "gateway_circuit_confirmation_release_failed",
			"accountRuntimeKey": confirmation.AccountRuntimeKey,
			"scopeKey":          confirmation.ScopeKey,
			"generation":        confirmation.Generation,
			"dispatchRevision":  confirmation.DispatchRevision,
			"leaseID":           confirmation.LeaseID,
			"error":             retryErr.Error(),
		}, "确认槽位释放补结算重放失败，槽位悬挂待租约超时回收")
	}
}

type suspectForegroundInput struct {
	scope                        Scope
	dispatchRevision             string
	confirmationFailuresRequired *int64
	reason                       string
	failureEvidenceKey           *string
}

// SuspectForegroundFailure mirrors suspectForegroundFailure.
func (s *CircuitService) SuspectForegroundFailure(ctx context.Context, input suspectForegroundInput) (FailureDecision, error) {
	// 手动模式（后台自动探测总开关关闭）账户不在 escalation/incident 建立面
	// 建立 SUSPECT（总开关设计 §3：账户级不建 incident）；真实请求级排除与
	// 抑制逻辑不在此列。开关读取失败失败关闭（2026-10-30 复审 Minor：读失败
	// 按手动模式跳过建立）——该门只在 transport 失败结算时触发，一次 DB 读错
	// 期间跳过建立只损失本轮 escalation（后续失败重试），而 fail-open 会给
	// 手动模式账户建出无恢复探针的 incident 并滞留挡流量。行缺失/列 NULL 仍
	// 视为开启（查询实现侧语义，不属读取失败）。
	if s.backgroundProbeDisabled != nil {
		disabled, err := s.backgroundProbeDisabled(ctx, input.scope.AccountRuntimeKey)
		if err != nil || disabled {
			return FailureDecision{Outcome: DecisionObserverNeutral}, nil
		}
	}
	nowMs := s.now()
	suspectTransitionID := s.createID()
	dispatchRevision, err := requiredText(input.dispatchRevision, "dispatchRevision")
	if err != nil {
		return FailureDecision{}, err
	}
	confirmationFailuresRequiredValue := DefaultConfirmationFailuresRequired
	if input.confirmationFailuresRequired != nil {
		confirmationFailuresRequiredValue = *input.confirmationFailuresRequired
	}
	confirmationFailuresRequired, err := boundedConfirmationFailuresRequired(confirmationFailuresRequiredValue)
	if err != nil {
		return FailureDecision{}, err
	}
	// fallbackSeed 前缀 "suspect:" 恒非空，NormalizeFailureEvidenceKey 不会报错（w14m 甄别：不可达防御臂）。
	failureEvidenceKey, _ := NormalizeFailureEvidenceKey(input.failureEvidenceKey, "suspect:"+suspectTransitionID)
	suspect, err := s.store.Suspect(ctx, SuspectInput{
		Scope:                        input.scope,
		DispatchRevision:             dispatchRevision,
		TransitionID:                 suspectTransitionID,
		Reason:                       failureReasonWithEvidence(input.reason, input.failureEvidenceKey),
		ConfirmationFailuresRequired: &confirmationFailuresRequired,
		FailureEvidenceKey:           &failureEvidenceKey,
		NowMs:                        &nowMs,
	})
	if err != nil {
		return FailureDecision{}, err
	}
	if err := s.notifyMutation(ctx, OperationSuspect, input.scope, suspect, PhaseClosed); err != nil {
		return FailureDecision{}, err
	}
	if suspect.Status == MutationCapacityExhausted ||
		suspect.State.Phase != PhaseSuspect ||
		suspect.State.DispatchRevision != input.dispatchRevision {
		return FailureDecision{Outcome: DecisionBlocked, State: suspect.State}, nil
	}
	if suspect.Status == MutationApplied {
		return FailureDecision{Outcome: DecisionSuspected, State: suspect.State}, nil
	}
	return FailureDecision{Outcome: DecisionBlocked, State: suspect.State}, nil
}

// CompleteConfirmation mirrors completeConfirmation.
func (s *CircuitService) CompleteConfirmation(
	ctx context.Context,
	confirmation Confirmation,
	outcome string,
	reason *string,
	failureEvidenceKey *string,
	framingCompleteDisposition *string,
) (MutationResult, error) {
	completionIdentity := sha256Hex(stableSerialize(map[string]any{
		"scopeKey":         confirmation.ScopeKey,
		"generation":       confirmation.Generation,
		"dispatchRevision": confirmation.DispatchRevision,
		"leaseId":          confirmation.LeaseID,
		"outcome":          outcome,
	}))
	now := s.now()
	input := CompleteConfirmationInput{
		Scope:                      confirmation.Scope,
		Generation:                 confirmation.Generation,
		DispatchRevision:           confirmation.DispatchRevision,
		TransitionID:               fmt.Sprintf("confirmation:%s", completionIdentity),
		LeaseID:                    confirmation.LeaseID,
		Outcome:                    outcome,
		Reason:                     reason,
		FramingCompleteDisposition: framingCompleteDisposition,
		NowMs:                      &now,
	}
	if outcome == OutcomeTransportFailure {
		// fallbackSeed 前缀 "confirmation:" 恒非空，不会报错（w14m 甄别：不可达防御臂）。
		normalized, _ := NormalizeFailureEvidenceKey(failureEvidenceKey, "confirmation:"+confirmation.LeaseID)
		input.FailureEvidenceKey = &normalized
	}
	result, err := s.completeAndNotify(ctx, OperationCompleteConfirmation, confirmation.Scope, PhaseSuspect, func() (MutationResult, error) {
		return s.store.CompleteConfirmation(ctx, input)
	})
	if err != nil {
		return MutationResult{}, err
	}
	appliedOrReplayed := result.Status == MutationApplied || result.Status == MutationIdempotent
	if outcome == OutcomeFramingComplete && appliedOrReplayed && result.State.Phase == PhaseClosed {
		if err := s.clearAccountEscalationEvidenceAfterFramingComplete(ctx, confirmation.Scope, confirmation.DispatchRevision); err != nil {
			return MutationResult{}, err
		}
	}
	if outcome == OutcomeTransportFailure && appliedOrReplayed && result.State.Phase == PhaseOpen {
		reasonValue := "protocol_model_transport_failure"
		if reason != nil {
			reasonValue = *reason
		}
		reasonValue, err = requiredText(reasonValue, "reason")
		if err != nil {
			return MutationResult{}, err
		}
		maxProtocolScopes := s.escalationDistinctScopeThreshold
		if maxProtocolScopes < 8 {
			maxProtocolScopes = 8
		}
		escalation, err := s.store.RecordProtocolModelOpenEvidence(ctx, ProtocolModelOpenEvidenceInput{
			Scope:                  confirmation.Scope,
			Generation:             result.State.Generation,
			DispatchRevision:       confirmation.DispatchRevision,
			EvidenceID:             fmt.Sprintf("%s:%d:%s", confirmation.ScopeKey, confirmation.Generation, confirmation.LeaseID),
			AccountTransitionID:    fmt.Sprintf("confirmation-parent:%s", completionIdentity),
			Reason:                 reasonValue,
			ConfirmedFailureCount:  1,
			DistinctScopeThreshold: s.escalationDistinctScopeThreshold,
			WindowMs:               s.escalationWindowMs,
			MaxProtocolScopes:      maxProtocolScopes,
			NowMs:                  &now,
		})
		if err != nil {
			return MutationResult{}, err
		}
		for _, relatedState := range escalation.RelatedStates.Slice() {
			if s.onMutation != nil {
				if err := s.onMutation(ctx, MutationEvent{
					Scope:     relatedState.Scope,
					State:     relatedState,
					Status:    MutationApplied,
					Operation: OperationRecordParentEvidence,
				}); err != nil {
					return MutationResult{}, err
				}
			}
		}
		// W36（2026-10-28 生产取证定案）：升级记录在账户态缺席的各返回臂
		// （not_found/stale_*/state_mismatch/recorded）会把 store 层的
		// closedAccountState 占位（transitionId 与 incidentId 均空）当
		// AccountState 返回，此处不得把它交给持久化桥——真实 store 的 CAS
		// 输入校验恒拒「incident id is required」，该确定性失败会被桥的重试
		// 循环空转至耗尽（2026-10-28 上游失败风暴中单日 1324 条「持久化重试
		// 耗尽」告警即此形态；桥层 W14E 的 rebuild 回退契约只服务真实状态，
		// 不得作为占位状态的入账通道）。账户态真实存在（含升级新开）时
		// AccountState 恒带 transitionId，照常同步。
		if s.onMutation != nil && durableIncidentID(escalation.AccountState) != "" {
			event := MutationEvent{
				Scope:     Scope{Kind: ScopeKindAccount, AccountRuntimeKey: confirmation.AccountRuntimeKey},
				State:     escalation.AccountState,
				Status:    escalationMutationStatus(escalation.Status),
				Operation: OperationRecordParentEvidence,
			}
			if escalation.Status == EscalationEscalated {
				event.PreviousPhase = PhaseClosed
			}
			if err := s.onMutation(ctx, event); err != nil {
				return MutationResult{}, err
			}
		}
	}
	return result, nil
}

// ClearAccountEscalationEvidenceAfterFramingComplete mirrors
// clearAccountEscalationEvidenceAfterFramingComplete.
func (s *CircuitService) ClearAccountEscalationEvidenceAfterFramingComplete(ctx context.Context, scope Scope, dispatchRevision string) error {
	return s.clearAccountEscalationEvidenceAfterFramingComplete(ctx, scope, dispatchRevision)
}

func (s *CircuitService) clearAccountEscalationEvidenceAfterFramingComplete(ctx context.Context, scope Scope, dispatchRevision string) error {
	normalizedDispatchRevision, err := requiredText(dispatchRevision, "dispatchRevision")
	if err != nil {
		return err
	}
	_, err = s.store.ClearAccountEscalationEvidence(ctx, ClearAccountEscalationEvidenceInput{
		AccountRuntimeKey: scope.AccountRuntimeKey,
		DispatchRevision:  normalizedDispatchRevision,
		EvidenceID:        s.createID(),
		NowMs:             int64Ptr(s.now()),
	})
	return err
}

type completeObserverFramingInput struct {
	scope                      Scope
	generation                 int64
	dispatchRevision           string
	expectedFailureEvidenceKey string
	observerEvidenceKey        string
}

func (s *CircuitService) completeObserverFraming(ctx context.Context, input completeObserverFramingInput) (MutationResult, error) {
	dispatchRevision, err := requiredText(input.dispatchRevision, "dispatchRevision")
	if err != nil {
		return MutationResult{}, err
	}
	now := s.now()
	completed, err := s.completeAndNotify(ctx, OperationCompleteConfirmation, input.scope, PhaseSuspect, func() (MutationResult, error) {
		return s.store.CloseSuspectFromObserver(ctx, CloseSuspectFromObserverInput{
			Scope:                      input.scope,
			Generation:                 input.generation,
			DispatchRevision:           dispatchRevision,
			TransitionID:               s.createID(),
			ExpectedFailureEvidenceKey: input.expectedFailureEvidenceKey,
			ObserverEvidenceKey:        input.observerEvidenceKey,
			NowMs:                      &now,
		})
	})
	if err != nil {
		return MutationResult{}, err
	}
	if completed.Status == MutationApplied && completed.State.Phase == PhaseClosed {
		if err := s.clearAccountEscalationEvidenceAfterFramingComplete(ctx, input.scope, input.dispatchRevision); err != nil {
			return MutationResult{}, err
		}
	}
	return completed, nil
}

type keyRotationFramingInput struct {
	scope              Scope
	generation         int64
	dispatchRevision   string
	failureEvidenceKey *string
}

// CompleteRequestFramingAfterKeyRotation mirrors
// completeRequestFramingAfterKeyRotation.
func (s *CircuitService) CompleteRequestFramingAfterKeyRotation(ctx context.Context, input keyRotationFramingInput) (MutationResult, error) {
	return s.completeRequestFramingAfterKeyRotation(ctx, input)
}

func (s *CircuitService) completeRequestFramingAfterKeyRotation(ctx context.Context, input keyRotationFramingInput) (MutationResult, error) {
	var expectedEvidence *string
	if input.failureEvidenceKey != nil {
		// fallbackSeed "request-key-rotation" 恒非空，不会报错（w14m 甄别：不可达防御臂）。
		normalized, _ := NormalizeFailureEvidenceKey(input.failureEvidenceKey, "request-key-rotation")
		expectedEvidence = &normalized
	}
	if expectedEvidence == nil {
		now := s.now()
		state, err := s.store.Get(ctx, input.scope, &now)
		if err != nil {
			return MutationResult{}, err
		}
		return MutationResult{Status: MutationStateMismatch, State: state}, nil
	}
	dispatchRevision, err := requiredText(input.dispatchRevision, "dispatchRevision")
	if err != nil {
		return MutationResult{}, err
	}
	now := s.now()
	completed, err := s.completeAndNotify(ctx, OperationCompleteConfirmation, input.scope, PhaseSuspect, func() (MutationResult, error) {
		return s.store.CloseSuspectFromKeyRotation(ctx, CloseSuspectFromKeyRotationInput{
			Scope:                      input.scope,
			Generation:                 input.generation,
			DispatchRevision:           dispatchRevision,
			TransitionID:               s.createID(),
			ExpectedFailureEvidenceKey: *expectedEvidence,
			NowMs:                      &now,
		})
	})
	if err != nil {
		return MutationResult{}, err
	}
	if completed.Status == MutationApplied && completed.State.Phase == PhaseClosed {
		if err := s.clearAccountEscalationEvidenceAfterFramingComplete(ctx, input.scope, input.dispatchRevision); err != nil {
			return MutationResult{}, err
		}
	}
	return completed, nil
}

func (s *CircuitService) completeAndNotify(
	ctx context.Context,
	operation CircuitOperation,
	scope Scope,
	previousPhase string,
	mutation func() (MutationResult, error),
) (MutationResult, error) {
	result, err := mutation()
	if err != nil {
		return MutationResult{}, err
	}
	if err := s.notifyMutation(ctx, operation, scope, result, previousPhase); err != nil {
		return MutationResult{}, err
	}
	return result, nil
}

func (s *CircuitService) acquireConfirmation(
	ctx context.Context,
	scope Scope,
	state State,
	leaseDurationMs int64,
	confirmationEvidenceKey string,
) (FailureDecision, error) {
	leaseID := s.createID()
	nowMs := s.now()
	expectedFailureEvidenceKey, ok, err := LastFailureEvidenceKey(state)
	if err != nil {
		return FailureDecision{}, err
	}
	acquireInput := AcquireConfirmationLeaseInput{
		Scope:            scope,
		Generation:       state.Generation,
		DispatchRevision: state.DispatchRevision,
		TransitionID:     s.createID(),
		LeaseID:          leaseID,
		LeaseUntilMs:     nowMs + leaseDurationMs,
		NowMs:            &nowMs,
	}
	if ok {
		acquireInput.ExpectedFailureEvidenceKey = &expectedFailureEvidenceKey
	}
	acquireInput.ConfirmationEvidenceKey = &confirmationEvidenceKey

	var result MutationResult
	result, err = s.store.AcquireConfirmationLease(ctx, acquireInput)
	if err != nil {
		// A Redis reply can be lost after EVAL committed. Replaying the exact
		// transition is safe and lets the caller recover ownership of its lease.
		result, err = s.store.AcquireConfirmationLease(ctx, acquireInput)
		if err != nil {
			now := s.now()
			observed, getErr := s.store.Get(ctx, scope, &now)
			if getErr != nil {
				return FailureDecision{}, err
			}
			replayCommitted := observed.Phase == PhaseSuspect &&
				observed.Generation == state.Generation &&
				observed.DispatchRevision == state.DispatchRevision &&
				observed.Lease != nil && observed.Lease.Kind == LeaseKindConfirmation &&
				observed.Lease.LeaseID == leaseID
			if !replayCommitted {
				return FailureDecision{}, err
			}
			result = MutationResult{Status: MutationIdempotent, State: observed}
		}
	}
	if err := s.notifyMutation(ctx, OperationAcquireConfirmation, scope, result, PhaseSuspect); err != nil {
		return FailureDecision{}, err
	}
	ownsLease := result.State.Phase == PhaseSuspect &&
		result.State.Generation == state.Generation &&
		result.State.DispatchRevision == state.DispatchRevision &&
		result.State.Lease != nil && result.State.Lease.Kind == LeaseKindConfirmation &&
		result.State.Lease.LeaseID == leaseID
	if (result.Status != MutationApplied && result.Status != MutationIdempotent) || !ownsLease {
		return FailureDecision{Outcome: DecisionBlocked, State: result.State}, nil
	}
	scopeKey, err := ScopeKey(scope)
	if err != nil {
		return FailureDecision{}, err
	}
	confirmation := &Confirmation{
		Scope:             scope,
		ScopeKey:          scopeKey,
		AccountRuntimeKey: scope.AccountRuntimeKey,
		Generation:        result.State.Generation,
		DispatchRevision:  result.State.DispatchRevision,
		LeaseID:           leaseID,
	}
	return FailureDecision{Outcome: DecisionConfirmationAcquired, Confirmation: confirmation, State: result.State}, nil
}

// GatewayAccountProtocolModelScope mirrors gatewayAccountProtocolModelScope
// (account-circuit.service.ts:904-919): the account runtime key goes through
// gatewayAccountRuntimeKey, so authorized-account scopes isolate per binding
// (`id:authorized:sys:group:authz`) instead of the bare account id. D-131
// BUG-0175: the previous bare-ID scope merged every authorized binding of one
// account into a single circuit.
func GatewayAccountProtocolModelScope(
	account gatewayruntimecache.OpenAIAccountSecret,
	requestLane string,
	model *string,
) (Scope, error) {
	protocolProfile := account.ProviderProtocolProfileID
	if strings.TrimSpace(protocolProfile) == "" {
		protocolProfile = fmt.Sprintf("%s:%s", account.ProtocolCode, account.ProtocolVersion)
	}
	runtimeKey, err := GatewayAccountRuntimeKey(SuppressibleGatewayAccount{
		ID:                     account.ID,
		AccountAccessType:      account.AccountAccessType,
		BindingSystemAccountID: derefString(account.BindingSystemAccountID),
		BoundGroupID:           derefString(account.BoundGroupID),
		AccountAuthorizationID: derefString(account.AccountAuthorizationID),
	})
	if err != nil {
		return Scope{}, err
	}
	return Scope{
		Kind:              ScopeKindProtocolModel,
		AccountRuntimeKey: runtimeKey,
		ProtocolProfile:   protocolProfile,
		RequestLane:       requestLane,
		ModelBucket:       gatewayAccountCircuitModelBucket(account, model),
	}, nil
}

// AccountCircuitDispatchRevision mirrors accountCircuitDispatchRevision.
// proxyProfileId 在修订载荷中为账户当前有效代理成员档案 id（池绑定账户；
// 无绑定直连为空），proxyUrl 为对应成员出口 URL。
func AccountCircuitDispatchRevision(account gatewayruntimecache.OpenAIAccountSecret) (string, error) {
	if account.DispatchRevision != nil && *account.DispatchRevision > 0 {
		return fmt.Sprintf("%d", *account.DispatchRevision), nil
	}
	// 多 key 退役（2026-12-10）后凭据材料只有单 api_key：digest 不再并入
	// apiKeys 池（无池字段），fallback 派发修订指纹随之收敛为单 key 身份。
	credentialMaterialDigest := sha256Hex(stableSerialize(map[string]any{
		"apiKey":      account.APIKey,
		"credentials": accountCircuitCredentialOwnerIdentity(account.Credentials),
	}))
	revisionPayload := map[string]any{
		"accountRuntimeKey":         account.ID,
		"credentialSourceAccountId": nilOrString(account.CredentialSourceAccountID),
		"providerCode":              account.VendorCode,
		"providerProtocolProfileId": account.ProviderProtocolProfileID,
		"protocolCode":              account.ProtocolCode,
		"protocolVersion":           account.ProtocolVersion,
		"baseUrl":                   account.BaseURL,
		"proxyProfileId":            nilOrString(account.ProxyProfileID),
		"proxyUrl":                  nilOrString(account.ProxyURL),
		"clientCompatibility":       account.ClientCompatibility,
		"supportedEndpointModes":    anySlice(account.SupportedEndpointModes),
		"credentialMaterialDigest":  credentialMaterialDigest,
	}
	return fmt.Sprintf("v1:%s", sha256Hex(stableSerialize(revisionPayload))), nil
}

func gatewayAccountCircuitModelBucket(account gatewayruntimecache.OpenAIAccountSecret, model *string) string {
	candidate := normalizeModelBucket(model)
	if candidate == nil {
		return gatewayAccountCircuitUnknownModelBucket
	}
	known := map[string]struct{}{}
	for _, configured := range account.SupportedModels {
		normalized := normalizeModelBucket(&configured)
		if normalized != nil {
			known[*normalized] = struct{}{}
		}
	}
	for _, mapping := range account.ModelMappings {
		if !mapping.Enabled {
			continue
		}
		source := normalizeModelBucket(&mapping.SourceModel)
		upstream := normalizeModelBucket(&mapping.UpstreamModel)
		if source != nil {
			known[*source] = struct{}{}
		}
		if upstream != nil {
			known[*upstream] = struct{}{}
		}
	}
	boundedKnown := make([]string, 0, len(known))
	for value := range known {
		boundedKnown = append(boundedKnown, value)
	}
	sort.Strings(boundedKnown)
	if len(boundedKnown) > gatewayAccountCircuitKnownModelLimit {
		boundedKnown = boundedKnown[:gatewayAccountCircuitKnownModelLimit]
	}
	for _, value := range boundedKnown {
		if value == *candidate {
			return *candidate
		}
	}
	return gatewayAccountCircuitUnknownModelBucket
}

var modelBucketControlChars = regexp.MustCompile(`[\x{0000}-\x{001f}\x{007f}]`)

func normalizeModelBucket(value *string) *string {
	if value == nil {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(*value))
	if normalized == "" || len(normalized) > 128 || modelBucketControlChars.MatchString(normalized) {
		return nil
	}
	return &normalized
}

func cloneConfirmation(value *Confirmation) *Confirmation {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}

func newAttempt(
	service *CircuitService,
	scope Scope,
	dispatchRevision string,
	confirmationLeaseDurationMs int64,
	confirmationFailuresRequired int64,
	confirmation *Confirmation,
	failureEvidenceKey *string,
	observer *observerState,
) *Attempt {
	return &Attempt{
		service:                      service,
		Scope:                        scope,
		DispatchRevision:             dispatchRevision,
		ConfirmationLeaseDurationMs:  confirmationLeaseDurationMs,
		ConfirmationFailuresRequired: confirmationFailuresRequired,
		IsObserver:                   observer != nil,
		confirmation:                 confirmation,
		failureEvidenceKey:           failureEvidenceKey,
		observer:                     observer,
	}
}

func positiveDuration(value int64) (int64, error) {
	if value <= 0 {
		return 0, errors.New("confirmationLeaseDurationMs 必须是正有限数值")
	}
	return value, nil
}

func escalationMutationStatus(status string) string {
	if status == EscalationEscalated || status == EscalationAlreadyActive {
		return MutationApplied
	}
	if status == EscalationRecorded {
		return MutationIdempotent
	}
	return status
}

func requiredText(value, name string) (string, error) {
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return "", fmt.Errorf("账户电路缺少 %s", name)
	}
	return normalized, nil
}

func failureReasonWithEvidence(reason string, evidenceKey *string) string {
	normalizedReason := strings.TrimSpace(reason)
	normalizedEvidence := normalizedFailureEvidenceKey(evidenceKey)
	if normalizedEvidence != nil {
		return fmt.Sprintf("%s%s%s", normalizedReason, gatewayAccountCircuitFailureEvidenceMarker, *normalizedEvidence)
	}
	return normalizedReason
}

func sameRequestFailureEvidence(state State, evidenceKey *string) bool {
	normalizedEvidence := normalizedFailureEvidenceKey(evidenceKey)
	if normalizedEvidence == nil {
		return false
	}
	keys, err := FailureEvidenceKeysOf(state)
	if err == nil && containsString(keys, *normalizedEvidence) {
		return true
	}
	failureReason := state.FailureReason
	if failureReason == nil {
		return false
	}
	markerIndex := strings.LastIndex(*failureReason, gatewayAccountCircuitFailureEvidenceMarker)
	if markerIndex < 0 {
		return false
	}
	return (*failureReason)[markerIndex+len(gatewayAccountCircuitFailureEvidenceMarker):] == *normalizedEvidence
}

func boundedConfirmationFailuresRequired(value int64) (int64, error) {
	return NormalizeConfirmationFailuresRequired(&value, LegacyConfirmationFailuresRequired)
}

func normalizedFailureEvidenceKey(value *string) *string {
	if value == nil {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(*value))
	if normalized == "" || !isSHA256Hex(normalized) {
		return nil
	}
	return &normalized
}

// stableSerialize mirrors the Node stableSerialize: deterministic JSON with
// sorted object keys, Node-compatible string escaping and '[Circular]'
// cycle markers. Object identity for the cycle guard uses the reflect
// pointer of map/slice values (Node uses a WeakSet).
func stableSerialize(value any, seen ...map[string]struct{}) string {
	var visited map[string]struct{}
	if len(seen) == 1 {
		visited = seen[0]
	} else {
		visited = map[string]struct{}{}
	}
	if value == nil {
		return "null"
	}
	identity, hasIdentity := cycleIdentity(value)
	if hasIdentity {
		if _, ok := visited[identity]; ok {
			return jsonString("[Circular]")
		}
		visited[identity] = struct{}{}
		defer delete(visited, identity)
	}
	switch typed := value.(type) {
	case string:
		return jsonString(typed)
	case bool:
		return jsonString(typed)
	case int:
		return jsonString(typed)
	case int64:
		return jsonString(typed)
	case float64:
		return jsonString(typed)
	case []any:
		parts := make([]string, len(typed))
		for index, item := range typed {
			parts[index] = stableSerialize(item, visited)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case []string:
		return stableSerialize(anySlice(typed), visited)
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, jsonString(key)+":"+stableSerialize(typed[key], visited))
		}
		return "{" + strings.Join(parts, ",") + "}"
	default:
		return jsonString(fmt.Sprintf("%v", value))
	}
}

func cycleIdentity(value any) (string, bool) {
	switch reflect.ValueOf(value).Kind() {
	case reflect.Map:
		return fmt.Sprintf("map:%d", reflect.ValueOf(value).Pointer()), true
	case reflect.Slice:
		return fmt.Sprintf("slice:%d", reflect.ValueOf(value).Pointer()), true
	}
	return "", false
}

// jsonString mirrors JSON.stringify for a scalar (Go encoding/json with HTML
// escaping disabled matches Node's escaping).
func jsonString(value any) string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	// 入参均为标量/纯数据，编码到内存 Builder 不会失败（w14m 甄别：不可达防御臂）。
	_ = encoder.Encode(value)
	return strings.TrimRight(out.String(), "\n")
}

func nilOrString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func anySlice(values []string) any {
	if values == nil {
		return nil
	}
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

// accountCircuitCredentialOwnerIdentity 取上游连接身份键（多 key 退役
// 2026-12-10 后凭据唯一键为 api_key，api_keys 池键不再是身份键）。
func accountCircuitCredentialOwnerIdentity(credentials map[string]any) map[string]any {
	identityKeys := []string{
		"api_key",
		"base_url",
		"supported_endpoint_modes",
	}
	if credentials == nil {
		return map[string]any{}
	}
	identity := map[string]any{}
	for _, key := range identityKeys {
		if value, ok := credentials[key]; ok {
			identity[key] = value
		}
	}
	return identity
}
