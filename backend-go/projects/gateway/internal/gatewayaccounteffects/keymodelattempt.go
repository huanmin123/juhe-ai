package gatewayaccounteffects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// keyModelFailureIntentLimit mirrors keyModelFailureIntentLimit.
const keyModelFailureIntentLimit = 8

// GatewayKeyModelFailureBudget mirrors GatewayKeyModelFailureBudget.
type GatewayKeyModelFailureBudget struct {
	mu        sync.Mutex
	submitted map[string]struct{}
}

// NewGatewayKeyModelFailureBudget builds an empty budget.
func NewGatewayKeyModelFailureBudget() *GatewayKeyModelFailureBudget {
	return &GatewayKeyModelFailureBudget{submitted: map[string]struct{}{}}
}

// Claim mirrors claim.
func (b *GatewayKeyModelFailureBudget) Claim(hash string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.submitted == nil {
		b.submitted = map[string]struct{}{}
	}
	if _, ok := b.submitted[hash]; ok {
		return false
	}
	if len(b.submitted) >= keyModelFailureIntentLimit {
		return false
	}
	b.submitted[hash] = struct{}{}
	return true
}

// BusinessPathAdmission is the authoritative PG decision. A retired revision
// invalidates only the previous Redis isolation, never a current failure.
type BusinessPathAdmission struct {
	Blocked                             bool
	VerifiedAtMs, RetiredConfigRevision int64
}

// GatewayKeyModelCapability mirrors GatewayKeyModelCapability minus the
// request resolution: the caller (G02/G15 model mapping) resolves the
// capability from the request and hands it in.
type GatewayKeyModelCapability struct {
	AccountID   string
	Capability  CapabilityKey
	IsMainProbe bool
	// DisableLegacyJ1 prevents the compatibility account-level probe from
	// being dispatched for active multi-model accounts. Their real business
	// path is recorded by ModelHealthObserver instead.
	DisableLegacyJ1 bool
	// ConfigRevision is the business-account configuration revision captured
	// for this request. It is kept outside CapabilityKey so the Redis hash
	// contract stays unchanged while current model-health writeback can fence
	// late terminal observations.
	ConfigRevision       int64
	SourceConfigRevision int64
	AuthorizationID      string
	// Only the trusted current-path reader can lift the first-use limit.
	VerifiedAtMs int64
	// Set only when the exact path still has an obsolete PG row. Never proof of success.
	RetiredConfigRevision int64
	// BackgroundProbeDisabled 只影响探针派生的屏蔽和恢复，不参与能力标识。
	BackgroundProbeDisabled bool
}

// AttemptPreparationStatus mirrors the preparation union tags.
type AttemptPreparationStatus string

// Preparation statuses.
const (
	AttemptPreparationDisabled AttemptPreparationStatus = "disabled"
	AttemptPreparationBusy     AttemptPreparationStatus = "busy"
	AttemptPreparationBlocked  AttemptPreparationStatus = "blocked"
	AttemptPreparationAdmitted AttemptPreparationStatus = "admitted"
)

// GatewayKeyModelAttemptPreparation mirrors GatewayKeyModelAttemptPreparation.
type GatewayKeyModelAttemptPreparation struct {
	Status         AttemptPreparationStatus
	WakeSequence   int64
	CapabilityHash string
	Attempt        *GatewayKeyModelAttempt
}

// PrepareGatewayKeyModelAttemptInput mirrors PrepareGatewayKeyModelAttemptInput.
type PrepareGatewayKeyModelAttemptInput struct {
	Route         GatewayKeyModelCapability
	RequestID     string
	AttemptID     string
	FailureBudget *GatewayKeyModelFailureBudget
	// RecoveryTarget mirrors the Node getRequestContext() read; the request
	// context lives with the dispatch slices, so the caller supplies it.
	RecoveryTarget *KeyModelRecoveryTarget
	// Clock injects time for the failure observation timestamp.
	Clock Clock
	// Scheduler injects the renewal timer source (tests use a manual one).
	Scheduler Scheduler
	// Logger injects the failure logger.
	Logger Logger
	// ModelHealthObserver receives only real gateway business terminal outcomes.
	// Diagnostic and background probe callers leave this false so they retain
	// their existing health semantics.
	ModelHealthObserver   ModelHealthObserver
	ObserveBusinessHealth bool
}

// ModelHealthObserver projects a real business terminal outcome to the
// current model-health fact store. Unknown and local outcomes are never sent.
type ModelHealthObserver interface {
	ObserveModelHealth(ctx context.Context, route GatewayKeyModelCapability, outcome KeyModelOutcome) error
}

// ErrStaleModelHealthObservation means the owner rejected the observation
// under its revision/authorization fence. Do not publish it separately in Redis.
var ErrStaleModelHealthObservation = errors.New("model health observation no longer current")

// PrepareGatewayKeyModelAttempt mirrors prepareGatewayKeyModelAttempt. Both
// runtime modes use the same state-machine contract; the store selection is
// the caller's (SelectKeyModelRuntimeStore).
func PrepareGatewayKeyModelAttempt(ctx context.Context, store KeyModelRuntimeStore, input PrepareGatewayKeyModelAttemptInput) (GatewayKeyModelAttemptPreparation, error) {
	hash, err := CapabilityHash(input.Route.Capability)
	if err != nil {
		return GatewayKeyModelAttemptPreparation{}, err
	}
	if reader, ok := input.ModelHealthObserver.(interface {
		BusinessPathHealth(context.Context, GatewayKeyModelCapability) (BusinessPathAdmission, error)
	}); ok && input.ObserveBusinessHealth {
		health, readErr := reader.BusinessPathHealth(ctx, input.Route)
		if readErr != nil {
			return GatewayKeyModelAttemptPreparation{}, readErr
		}
		if health.Blocked {
			return GatewayKeyModelAttemptPreparation{Status: AttemptPreparationBlocked, CapabilityHash: hash}, nil
		}
		input.Route.VerifiedAtMs = health.VerifiedAtMs
		input.Route.RetiredConfigRevision = health.RetiredConfigRevision
	}
	admission, err := store.AdmitForeground(ctx, input.Route, input.AttemptID)
	if err != nil {
		return GatewayKeyModelAttemptPreparation{}, err
	}
	if admission.Status != ForegroundAdmitted {
		return GatewayKeyModelAttemptPreparation{Status: AttemptPreparationStatus(admission.Status), WakeSequence: admission.WakeSequence, CapabilityHash: hash}, nil
	}
	clock := input.Clock
	if clock == nil {
		clock = SystemClock{}
	}
	scheduler := input.Scheduler
	if scheduler == nil {
		scheduler = RealScheduler{}
	}
	logger := input.Logger
	if logger == nil {
		logger = NopLogger{}
	}
	return GatewayKeyModelAttemptPreparation{
		Status:         AttemptPreparationAdmitted,
		CapabilityHash: hash,
		Attempt:        newGatewayKeyModelAttempt(store, input.Route, hash, *admission.Permit, input.RequestID, input.AttemptID, input.FailureBudget, input.RecoveryTarget, input.ModelHealthObserver, input.ObserveBusinessHealth, clock, scheduler, logger),
	}, nil
}

// AccountHealthCheckDispatcher mirrors the dispatchAccountHealthCheck port.
type AccountHealthCheckDispatcher interface {
	DispatchAccountHealthCheck(accountID string, reason string, fence *KeyModelFenceReference)
}

// GatewayKeyModelAttempt mirrors GatewayKeyModelAttempt.
type GatewayKeyModelAttempt struct {
	store                 KeyModelRuntimeStore
	route                 GatewayKeyModelCapability
	capabilityHash        string
	requestID             string
	attemptID             string
	failureBudget         *GatewayKeyModelFailureBudget
	recoveryTarget        *KeyModelRecoveryTarget
	healthObserver        ModelHealthObserver
	observeBusinessHealth bool
	dispatcher            AccountHealthCheckDispatcher
	scheduler             Scheduler
	logger                Logger
	clock                 Clock

	mu             sync.Mutex
	permit         KeyModelForegroundPermit
	renewalTimer   SchedulerHandle
	renewalStopped bool
	released       bool
	permitLost     bool
	lostSignal     chan struct{}
	lostOnce       sync.Once
	terminal       chan struct{}
	terminalOnce   sync.Once
}

func newGatewayKeyModelAttempt(store KeyModelRuntimeStore, route GatewayKeyModelCapability, capabilityHash string, admission KeyModelForegroundPermit, requestID string, attemptID string, failureBudget *GatewayKeyModelFailureBudget, recoveryTarget *KeyModelRecoveryTarget, healthObserver ModelHealthObserver, observeBusinessHealth bool, clock Clock, scheduler Scheduler, logger Logger) *GatewayKeyModelAttempt {
	attempt := &GatewayKeyModelAttempt{
		store:                 store,
		route:                 route,
		capabilityHash:        capabilityHash,
		requestID:             requestID,
		attemptID:             attemptID,
		failureBudget:         failureBudget,
		recoveryTarget:        recoveryTarget,
		healthObserver:        healthObserver,
		observeBusinessHealth: observeBusinessHealth,
		permit:                admission,
		lostSignal:            make(chan struct{}),
		terminal:              make(chan struct{}),
		logger:                logger,
		scheduler:             scheduler,
		clock:                 clock,
	}
	attempt.scheduleRenewal()
	return attempt
}

// SetDispatcher wires the health check dispatcher (optional).
func (a *GatewayKeyModelAttempt) SetDispatcher(dispatcher AccountHealthCheckDispatcher) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dispatcher = dispatcher
}

// SetObservability wires scheduler/logger for tests.
func (a *GatewayKeyModelAttempt) SetObservability(scheduler Scheduler, logger Logger) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.scheduler = scheduler
	a.logger = logger
}

// CapabilityHash mirrors the capabilityHash getter.
func (a *GatewayKeyModelAttempt) CapabilityHash() string { return a.capabilityHash }

// PermitLost returns a channel closed when the foreground permit is lost
// (renewal failure); transport code merges it into the request context.
func (a *GatewayKeyModelAttempt) PermitLost() <-chan struct{} { return a.lostSignal }

func (a *GatewayKeyModelAttempt) scheduleRenewal() {
	a.mu.Lock()
	a.renewalTimer = a.scheduler.After(KeyModelForegroundLeaseRenewMs, a.renew)
	a.mu.Unlock()
}

func (a *GatewayKeyModelAttempt) renew() {
	a.mu.Lock()
	if a.renewalStopped || a.released || a.terminalClosed() {
		a.mu.Unlock()
		return
	}
	permit := a.permit
	a.mu.Unlock()
	renewed, err := a.store.RenewForeground(context.Background(), permit)
	a.mu.Lock()
	defer a.mu.Unlock()
	// 停止与续租结果处理共享锁，忽略停止之前发出、之后才返回的结果。
	if a.renewalStopped {
		return
	}
	if err != nil || renewed == nil {
		stage, event := "renew_lost", "foreground_permit_renew_lost"
		if err != nil {
			stage, event = "renew_failed", "foreground_permit_renew_failed"
		}
		gatewayusage.RecordGatewayKeyModelPermitFailureMetric(stage)
		a.logger.Warn(a.failureLogFields(event, err, ""), "Key-model state 操作失败")
		a.permitLost = true
		a.stopRenewalLocked()
		a.lostOnce.Do(func() { close(a.lostSignal) })
		return
	}
	a.permit = *renewed
	a.renewalTimer = a.scheduler.After(KeyModelForegroundLeaseRenewMs, a.renew)
}

func (a *GatewayKeyModelAttempt) terminalClosed() bool {
	select {
	case <-a.terminal:
		return true
	default:
		return false
	}
}

func (a *GatewayKeyModelAttempt) stopRenewalLocked() {
	a.renewalStopped = true
	if a.renewalTimer != nil {
		a.renewalTimer.Cancel()
		a.renewalTimer = nil
	}
}

func (a *GatewayKeyModelAttempt) stopRenewal() {
	a.mu.Lock()
	a.stopRenewalLocked()
	a.mu.Unlock()
}

// MarkPrecommit mirrors markPrecommit.
func (a *GatewayKeyModelAttempt) MarkPrecommit() {
	a.stopRenewal()
	go func() {
		defer safego.Recover("gatewayaccounteffects.keymodelattempt.precommit_release")
		if err := a.release(); err != nil {
			gatewayusage.RecordGatewayKeyModelPermitFailureMetric("precommit_release_failed")
			a.mu.Lock()
			a.logger.Warn(a.failureLogFields("foreground_precommit_release_failed", err, ""), "Key-model state 操作失败")
			a.mu.Unlock()
		}
	}()
}

// ReportCompleteSuccess mirrors reportCompleteSuccess.
func (a *GatewayKeyModelAttempt) ReportCompleteSuccess(ctx context.Context) error {
	return a.settle(ctx, KeyModelOutcomeCompleteSuccess)
}

// ReportUpstreamNotComplete mirrors reportUpstreamNotComplete.
func (a *GatewayKeyModelAttempt) ReportUpstreamNotComplete(ctx context.Context) error {
	return a.settle(ctx, KeyModelOutcomeUpstreamNotComplete)
}

// ReportUnknown mirrors reportUnknown.
func (a *GatewayKeyModelAttempt) ReportUnknown(ctx context.Context) error {
	return a.settle(ctx, KeyModelOutcomeUnknown)
}

// WaitTerminal exposes the settle-once signal for tests.
func (a *GatewayKeyModelAttempt) WaitTerminal() <-chan struct{} { return a.terminal }

func (a *GatewayKeyModelAttempt) settle(ctx context.Context, outcome KeyModelOutcome) error {
	var settleErr error
	a.terminalOnce.Do(func() {
		a.mu.Lock()
		a.stopRenewalLocked()
		effective := outcome
		if a.permitLost {
			effective = KeyModelOutcomeUnknown
		}
		a.mu.Unlock()
		settleErr = a.settleOnce(ctx, effective)
		gatewayusage.RecordGatewayKeyModelPermitSettlementMetric(string(effective))
		close(a.terminal)
	})
	// Node memoizes the terminal promise: every reporter observes the same
	// settled outcome.
	<-a.terminal
	return settleErr
}

func (a *GatewayKeyModelAttempt) settleOnce(ctx context.Context, outcome KeyModelOutcome) error {
	// BUG-0384：upstream_not_complete 臂的失败意图 IO（RecordFailure /
	// RecordMainProbeFailure / ClaimJ1Confirmation）是交付后记账，不随请求
	// 取消失效。terminalOnce 使首次结算后的任何重试都成为空操作（settleOnce
	// 恒返回 nil，失败不重放）——主结算块裸 ctx 首败即终局丢失，必须在入口
	// 脱离请求生命周期。许可释放（releaseSafely → release）本就跑在
	// Background 不受影响；aborted 跳过失败记账的归因语义由调用面条件承担
	//（signal.Err() 等），不依赖 ctx 取消。
	ctx = context.WithoutCancel(ctx)
	// The Redis key-model state and the SQL model-health fact are two projections
	// of the same real business terminal outcome. Keep the SQL write best-effort
	// so a read-side health-store failure cannot change the already determined
	// dispatch result or strand the foreground permit.
	if a.observeBusinessHealth && a.healthObserver != nil &&
		(outcome == KeyModelOutcomeCompleteSuccess || outcome == KeyModelOutcomeUpstreamNotComplete) {
		if err := a.healthObserver.ObserveModelHealth(ctx, a.route, outcome); err != nil {
			if errors.Is(err, ErrStaleModelHealthObservation) {
				a.releaseSafely(ctx, KeyModelOutcomeUnknown)
				return nil
			}
			a.mu.Lock()
			a.logger.Warn(a.failureLogFields("business_model_health_write_failed", err, outcome), "真实业务模型健康写回失败")
			a.mu.Unlock()
			if a.route.AccountID != a.route.Capability.CredentialSourceAccountID {
				// An unavailable authority cannot vouch for the grant.
				a.releaseSafely(ctx, KeyModelOutcomeUnknown)
				return nil
			}
		}
	}
	// D-149: a complete success establishes source-level first-use evidence.
	// The optional interface keeps older test doubles and diagnostic-only stores
	// compatible while the Redis and memory owners persist the marker.
	if outcome == KeyModelOutcomeCompleteSuccess {
		if recorder, ok := a.store.(interface {
			RecordCompleteSuccess(context.Context, GatewayKeyModelCapability) error
		}); ok {
			if err := recorder.RecordCompleteSuccess(ctx, a.route); err != nil {
				a.mu.Lock()
				a.logger.Warn(a.failureLogFields("first_use_success_marker_failed", err, outcome), "Key-model 首次成功标记写入失败")
				a.mu.Unlock()
			}
		}
	}
	// 手动模式保留前台容量约束，但没有可接手共享屏蔽或栅栏的恢复探针。
	if outcome != KeyModelOutcomeUpstreamNotComplete || (a.route.BackgroundProbeDisabled && !a.observeBusinessHealth) {
		a.releaseSafely(ctx, outcome)
		return nil
	}
	// A real gateway business failure is scoped to the exact model path even
	// when that path is the legacy health-check model. Only diagnostic or
	// background probe traffic may arm the account-level main-probe fence.
	if a.route.IsMainProbe && !a.route.DisableLegacyJ1 && !a.observeBusinessHealth {
		if err := a.store.RecordMainProbeFailure(ctx, a.route.Capability, a.snapshotPermit()); err != nil {
			a.releaseSafely(ctx, KeyModelOutcomeUnknown)
			gatewayusage.RecordGatewayKeyModelPermitFailureMetric("main_probe_fence_write_failed")
			a.mu.Lock()
			a.logger.Warn(a.failureLogFields("main_probe_fence_write_failed", err, ""), "Key-model state 操作失败")
			a.mu.Unlock()
			return nil
		}
		a.markReleased()
		a.dispatchHealthCheck(a.route.AccountID, "request_failure", &KeyModelFenceReference{
			CapabilityHash:   a.capabilityHash,
			DispatchRevision: a.route.Capability.DispatchRevision,
			OwnerID:          a.attemptID,
		})
		return nil
	}
	if !a.failureBudget.Claim(a.capabilityHash) {
		a.releaseSafely(ctx, KeyModelOutcomeUnknown)
		return nil
	}
	sourceRevision := a.route.SourceConfigRevision
	if a.route.AccountID == a.route.Capability.CredentialSourceAccountID {
		sourceRevision = a.route.ConfigRevision
	}
	result, err := a.store.RecordFailure(ctx, KeyModelFailureIntent{
		SourceConfigRevision: sourceRevision,
		IntentID:             a.requestID + ":" + a.attemptID,
		RequestID:            a.requestID,
		AttemptID:            a.attemptID,
		Capability:           a.route.Capability,
		ObservedAtMs:         a.nowMs(),
		Outcome:              KeyModelOutcomeUpstreamNotComplete,
		SourceFence:          sourceFence(a.route),
		Permit:               a.snapshotPermitPtr(),
		RecoveryTarget:       a.recoveryTarget,
	})
	if err != nil {
		a.releaseSafely(ctx, KeyModelOutcomeUnknown)
		gatewayusage.RecordGatewayKeyModelPermitFailureMetric("failure_intent_write_failed")
		a.mu.Lock()
		a.logger.Warn(a.failureLogFields("key_model_failure_intent_write_failed", err, ""), "Key-model state 操作失败")
		a.mu.Unlock()
		return nil
	}
	if result.Status == KeyModelMutationApplied && !a.route.DisableLegacyJ1 && !a.observeBusinessHealth {
		claimed, claimErr := a.store.ClaimJ1Confirmation(ctx, a.route.Capability.CredentialSourceAccountID, a.route.Capability.DispatchRevision)
		if claimErr == nil && claimed {
			a.dispatchHealthCheck(a.route.Capability.CredentialSourceAccountID, "request_failure", nil)
		}
	}
	a.markReleased()
	return nil
}

func (a *GatewayKeyModelAttempt) nowMs() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return NowMs(a.clock)
}

func (a *GatewayKeyModelAttempt) snapshotPermit() KeyModelForegroundPermit {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.permit
}

func (a *GatewayKeyModelAttempt) snapshotPermitPtr() *KeyModelForegroundPermit {
	a.mu.Lock()
	defer a.mu.Unlock()
	permit := a.permit
	return &permit
}

func (a *GatewayKeyModelAttempt) markReleased() {
	a.mu.Lock()
	a.released = true
	a.mu.Unlock()
}

func (a *GatewayKeyModelAttempt) dispatchHealthCheck(accountID, reason string, fence *KeyModelFenceReference) {
	a.mu.Lock()
	dispatcher := a.dispatcher
	a.mu.Unlock()
	if dispatcher != nil {
		dispatcher.DispatchAccountHealthCheck(accountID, reason, fence)
	}
}

func (a *GatewayKeyModelAttempt) release() error {
	a.mu.Lock()
	if a.released {
		a.mu.Unlock()
		return nil
	}
	permit := a.permit
	a.mu.Unlock()
	if _, err := a.store.ReleaseForeground(context.Background(), permit); err != nil {
		return err
	}
	a.markReleased()
	return nil
}

func (a *GatewayKeyModelAttempt) releaseSafely(ctx context.Context, outcome KeyModelOutcome) {
	if err := a.release(); err != nil {
		gatewayusage.RecordGatewayKeyModelPermitFailureMetric("release_failed")
		a.mu.Lock()
		a.logger.Warn(a.failureLogFields("foreground_permit_release_failed", err, outcome), "Key-model state 操作失败")
		a.mu.Unlock()
	}
}

func (a *GatewayKeyModelAttempt) failureLogFields(event string, err error, outcome KeyModelOutcome) map[string]any {
	fields := map[string]any{
		"event":            event,
		"requestId":        a.requestID,
		"attemptId":        a.attemptID,
		"capabilityHash":   a.capabilityHash,
		"dispatchRevision": a.route.Capability.DispatchRevision,
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	if outcome != "" {
		fields["outcome"] = string(outcome)
	}
	return fields
}

// sourceFence mirrors sourceFence(route).
func sourceFence(route GatewayKeyModelCapability) string {
	digest := sha256.Sum256([]byte(route.Capability.CredentialSourceAccountID + ":" + strconv.FormatInt(route.Capability.DispatchRevision, 10)))
	return hex.EncodeToString(digest[:])
}

// KeyModelRuntimeStoreSelector mirrors getKeyModelRuntimeStore: one store per
// runtime state driver, rebuilt when the driver changes.
type KeyModelRuntimeStoreSelector struct {
	mu           sync.Mutex
	driver       string
	memoryStore  *InMemoryKeyModelRuntimeStore
	redisFactory func() (*RedisKeyModelRuntimeStore, error)
	redisStore   *RedisKeyModelRuntimeStore
}

// NewKeyModelRuntimeStoreSelector builds the selector; redisFactory is
// invoked lazily on the first redis request.
func NewKeyModelRuntimeStoreSelector(memoryStore *InMemoryKeyModelRuntimeStore, redisFactory func() (*RedisKeyModelRuntimeStore, error)) *KeyModelRuntimeStoreSelector {
	if memoryStore == nil {
		memoryStore = NewInMemoryKeyModelRuntimeStore(nil)
	}
	return &KeyModelRuntimeStoreSelector{memoryStore: memoryStore, redisFactory: redisFactory}
}

// Select mirrors getKeyModelRuntimeStore.
func (s *KeyModelRuntimeStoreSelector) Select(driver string) (KeyModelRuntimeStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.driver == driver {
		if driver == "redis" {
			if s.redisStore != nil {
				return s.redisStore, nil
			}
		} else {
			return s.memoryStore, nil
		}
	}
	s.driver = driver
	if driver == "redis" {
		if s.redisFactory == nil {
			return nil, fmt.Errorf("启用 Key-model Redis state 必须配置 JUHE_AI_REDIS_URL")
		}
		store, err := s.redisFactory()
		if err != nil {
			s.driver = ""
			return nil, err
		}
		s.redisStore = store
		return store, nil
	}
	return s.memoryStore, nil
}
