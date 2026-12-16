package modelcheckowner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
	"github.com/huanminabc/juhe-ai/backend-go-platform/idgen"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

type Target struct {
	Endpoint, ProviderCode, ConfigRevision, UpstreamModel string
	// ProviderProtocolProfileID is the immutable provider protocol profile
	// selected by Business. Trusted comparison requires this exact profile,
	// in addition to provider and protocol, to match Node's comparison gate.
	ProviderProtocolProfileID                       string
	TargetName, TargetOwnerSystemAccountID, GroupID string
	Client                                          *http.Client
	// CredentialSourceAccountID identifies the physical account whose secret
	// was used. Authorized instances keep their virtual TargetID for reporting,
	// but admission/circuit identity must remain source-account scoped.
	CredentialSourceAccountID string
	// SourceConfigRevision and SourceDispatchRevision fence the physical
	// credential source used by an authorized instance. The virtual account
	// revisions above remain the public target CAS values.
	SourceConfigRevision   string
	SourceDispatchRevision int64
	DispatchRevision       int64
	OwnPhysicalAccount     bool
	Protocol               modelcheckprofile.Protocol
	// SourceEndpointFamily and UpstreamEndpointFamily are the immutable
	// model-mapping decision. Keep them distinct from Protocol because a
	// supported bridge can change the upstream request family.
	SourceEndpointFamily   modelcheckprofile.EndpointFamily
	UpstreamEndpointFamily modelcheckprofile.EndpointFamily
	// UpstreamProtocol is the protocol selected by model mapping. It may differ
	// from Protocol for a supported bridge (for example Responses -> Chat).
	UpstreamProtocol     modelcheckprofile.Protocol
	UpstreamEndpointMode string
	// EndpointMode is the Business-selected health-check request shape. An
	// empty value preserves compatibility with older resolver fixtures and is
	// deterministically derived from protocol/stream by modelcheckprobe.
	EndpointMode           string
	SupportedEndpointModes []string
	// SupportedModels is the resolved physical account allowlist. An empty
	// slice preserves the historical unrestricted-account behavior.
	SupportedModels []string
	Headers         http.Header
	Prompt          string
}

type Resolver func(context.Context, RunRequest) (Target, error)

// TimeoutPolicySource reads the shared gateway timeout projection once per
// run after claim. A nil source or a read error is fail-closed; the owner must
// never fall back to a local timeout ladder.
type TimeoutPolicySource func(context.Context) (modelcheckprobe.TimeoutPolicy, error)

// Runtime is the Gateway-owned basic probe execution path. It deliberately
// requires an injected resolver so credential/source reads remain inside the
// Gateway owner and never become an HTTP or Node dependency.
type Runtime struct {
	Store             *Store
	Resolve           Resolver
	ResolveComparison Resolver
	Tokenizer         modelcheckprobe.Tokenizer
	ModelLimits       modelcheckprobe.ModelLimitSnapshot
	Projector         *QualityProjector
	OwnerID           string
	Now               func() time.Time
	Lease             time.Duration
	OnEvent           func(ProgressEvent)
	Dispatcher        modelcheckprobe.DispatcherPort
	TimeoutPolicy     TimeoutPolicySource
	// QuestionBank 解析题库题目（approved 过滤）。nil 且请求配置了
	// customQuestionIds 时，题库家族仍按 QuizRequested=true 执行并产出
	// quiz_questions_unavailable 的 skipped 项（不进分母、不扣分）。
	QuestionBank QuestionBankReader
	// finalizeTimeout 仅在测试中缩短 finalize 预算；零值使用生产默认
	// finalizeWriteTimeout。终态兜底写（MarkRunFailedTerminal/MarkHealthSync）
	// 不使用该预算，见 recoveryWriteContext。
	finalizeTimeout time.Duration
}

// timeoutPolicyReadTimeout bounds the one settings read per run. It is
// independent from the probe phase budgets and never extends them.
const timeoutPolicyReadTimeout = 5 * time.Second

func (s *Runtime) loadTimeoutPolicy(ctx context.Context) (modelcheckprobe.TimeoutPolicy, error) {
	if s == nil || s.TimeoutPolicy == nil {
		return modelcheckprobe.TimeoutPolicy{}, errors.New("J3b timeout policy source is not configured")
	}
	readCtx, cancel := context.WithTimeout(ctx, timeoutPolicyReadTimeout)
	defer cancel()
	policy, err := s.TimeoutPolicy(readCtx)
	if err != nil {
		return modelcheckprobe.TimeoutPolicy{}, fmt.Errorf("read J3b timeout policy: %w", err)
	}
	if err := policy.Validate(); err != nil {
		return modelcheckprobe.TimeoutPolicy{}, err
	}
	return policy, nil
}

func timeoutPolicyEvidence(policy modelcheckprobe.TimeoutPolicy) map[string]any {
	return map[string]any{
		"firstResponseSeconds": int64(policy.FirstResponse / time.Second),
		"streamIdleSeconds":    int64(policy.StreamIdle / time.Second),
		"firstSemanticSeconds": int64(policy.FirstSemantic / time.Second),
		"nonStreamSeconds":     int64(policy.NonStream / time.Second),
	}
}

func (s *Runtime) Run(ctx context.Context, request RunRequest) (RunResult, error) {
	return s.run(ctx, request, nil)
}

func (s *Runtime) RunStream(ctx context.Context, request RunRequest, onEvent func(ProgressEvent)) (RunResult, error) {
	return s.run(ctx, request, onEvent)
}

func (s *Runtime) run(ctx context.Context, request RunRequest, onEvent func(ProgressEvent)) (RunResult, error) {
	if s == nil || s.Store == nil || s.Resolve == nil {
		return RunResult{}, errors.New("J3b Gateway runtime is not initialized")
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	if request.SystemAccountID == "" || request.ActorSystemAccountID == "" {
		return RunResult{}, errors.New("J3b runtime scope is incomplete")
	}
	if request.TargetType != "account" || request.TargetID == "" || request.Model == "" {
		return RunResult{}, errors.New("J3b runtime request is incomplete")
	}
	if request.Profile != "quick" && request.Profile != "full" {
		return RunResult{}, errors.New("J3b runtime profile is invalid")
	}
	target, err := s.Resolve(ctx, request)
	if err != nil {
		return RunResult{}, fmt.Errorf("resolve J3b target: %w", err)
	}
	if target.Endpoint == "" || target.Prompt == "" {
		return RunResult{}, errors.New("resolved J3b target is incomplete")
	}
	if target.DispatchRevision < 1 {
		return RunResult{}, errors.New("resolved J3b target dispatch revision is invalid")
	}
	if request.DispatchRevision > 0 && request.DispatchRevision != target.DispatchRevision {
		return RunResult{}, errors.New("resolved J3b target dispatch revision is stale")
	}
	if request.SourceConfigRevision != "" && request.SourceConfigRevision != target.SourceConfigRevision {
		return RunResult{}, errors.New("resolved J3b source account config revision is stale")
	}
	if request.SourceDispatchRevision > 0 && request.SourceDispatchRevision != target.SourceDispatchRevision {
		return RunResult{}, errors.New("resolved J3b source account dispatch revision is stale")
	}
	if request.SourceEndpointFamily != "" && request.SourceEndpointFamily != string(target.SourceEndpointFamily) {
		return RunResult{}, errors.New("resolved J3b source endpoint family is stale")
	}
	if request.UpstreamEndpointFamily != "" && request.UpstreamEndpointFamily != string(target.UpstreamEndpointFamily) {
		return RunResult{}, errors.New("resolved J3b upstream endpoint family is stale")
	}
	if request.UpstreamProtocol != "" && request.UpstreamProtocol != string(target.UpstreamProtocol) {
		return RunResult{}, errors.New("resolved J3b upstream protocol is stale")
	}
	if request.UpstreamEndpointMode != "" && request.UpstreamEndpointMode != target.UpstreamEndpointMode {
		return RunResult{}, errors.New("resolved J3b upstream endpoint mode is stale")
	}
	var comparisonTarget Target
	if request.TrustedComparison {
		if (request.Profile != "quick" && request.Profile != "full") || strings.TrimSpace(request.TrustedComparisonAccountID) == "" || strings.TrimSpace(request.TrustedComparisonSystemAccountID) == "" || s.ResolveComparison == nil {
			return RunResult{}, errors.New("resolved J3b trusted comparison contract is incomplete")
		}
		if strings.TrimSpace(request.TrustedComparisonConfigRevision) == "" || request.TrustedComparisonDispatchRevision < 1 || strings.TrimSpace(request.TrustedComparisonSourceConfigRevision) == "" || request.TrustedComparisonSourceDispatchRevision < 1 {
			return RunResult{}, errors.New("resolved J3b trusted comparison revisions are incomplete")
		}
		comparisonTarget, err = s.ResolveComparison(ctx, request)
		if err != nil {
			return RunResult{}, fmt.Errorf("resolve J3b trusted comparison: %w", err)
		}
		if comparisonTarget.Endpoint == "" || comparisonTarget.Prompt == "" || comparisonTarget.UpstreamModel == "" || comparisonTarget.DispatchRevision < 1 {
			return RunResult{}, errors.New("resolved J3b trusted comparison target is incomplete")
		}
		comparisonProvider := modelcheckprofile.NormalizeToken(comparisonTarget.ProviderCode)
		targetProvider := modelcheckprofile.NormalizeToken(target.ProviderCode)
		if comparisonProvider == "" || targetProvider == "" || comparisonProvider != targetProvider {
			return RunResult{}, errors.New("resolved J3b trusted comparison provider is incompatible")
		}
		comparisonProtocol := modelcheckprofile.NormalizeToken(string(comparisonTarget.Protocol))
		targetProtocol := modelcheckprofile.NormalizeToken(string(target.Protocol))
		if comparisonProtocol == "" || targetProtocol == "" || comparisonProtocol != targetProtocol {
			return RunResult{}, errors.New("resolved J3b trusted comparison protocol is incompatible")
		}
		comparisonProfile := modelcheckprofile.NormalizeToken(comparisonTarget.ProviderProtocolProfileID)
		targetProfile := modelcheckprofile.NormalizeToken(target.ProviderProtocolProfileID)
		if comparisonProfile == "" || targetProfile == "" || comparisonProfile != targetProfile {
			return RunResult{}, errors.New("resolved J3b trusted comparison provider protocol profile is incompatible")
		}
		if comparisonTarget.ConfigRevision != request.TrustedComparisonConfigRevision {
			return RunResult{}, errors.New("resolved J3b trusted comparison config revision is stale")
		}
		if comparisonTarget.DispatchRevision != request.TrustedComparisonDispatchRevision {
			return RunResult{}, errors.New("resolved J3b trusted comparison dispatch revision is stale")
		}
		if comparisonTarget.SourceConfigRevision != request.TrustedComparisonSourceConfigRevision {
			return RunResult{}, errors.New("resolved J3b trusted comparison source account config revision is stale")
		}
		if comparisonTarget.SourceDispatchRevision != request.TrustedComparisonSourceDispatchRevision {
			return RunResult{}, errors.New("resolved J3b trusted comparison source account dispatch revision is stale")
		}
	}
	inputID, runID, outcomeID, traceID := newID("input"), newID("run"), newID("outcome"), newID("trace")
	probeSet := request.ProbeSetVersion
	if probeSet == "" {
		probeSet = modelcheckprofile.QuickProbeSetVersion
	}
	identity := request.IdentityKey
	if identity == "" {
		identity = request.SystemAccountID + ":" + request.TargetID + ":" + request.Model
	}
	// Keep the frozen revisions in the durable request summary. Health retry
	// must reuse the original CAS inputs instead of consulting mutable state.
	// Freeze both the requested identity and the resolved upstream identity.
	// Mapping rules are mutable configuration; retries and audit reads must never
	// silently substitute a later mapping for the model actually probed.
	upstreamModel := target.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = request.Model
	}
	penaltyAction := request.PenaltyAction
	if penaltyAction == "" {
		penaltyAction = "quality_isolate"
	}
	if penaltyAction != "disable" && penaltyAction != "fallback" && penaltyAction != "quality_isolate" {
		return RunResult{}, errors.New("J3b runtime penalty action is invalid")
	}
	recoveryInterval := request.RecoveryIntervalMinutes
	if recoveryInterval == 0 {
		recoveryInterval = 10
	}
	if recoveryInterval < 10 || recoveryInterval > 10080 {
		return RunResult{}, errors.New("J3b runtime recovery interval is invalid")
	}
	providerCode := request.ProviderCode
	if providerCode == "" {
		providerCode = "unknown"
	}
	triggerKind := request.TriggerKind
	if triggerKind == "" {
		triggerKind = "manual"
	}
	if triggerKind != "manual" && triggerKind != "scheduled" && triggerKind != "quality_recovery" && triggerKind != TriggerKindScheduleNow {
		return RunResult{}, errors.New("J3b runtime trigger is invalid")
	}
	manualEnforcementEligible := runtimeEnforcementAllowed(triggerKind, request)
	upstreamProtocol := target.UpstreamProtocol
	if upstreamProtocol == "" {
		upstreamProtocol = target.Protocol
	}
	upstreamEndpointMode := target.UpstreamEndpointMode
	if upstreamEndpointMode == "" {
		upstreamEndpointMode = modelcheckprofile.EndpointModeForProtocol(upstreamProtocol, false)
	}
	payloadSnapshot := map[string]any{"targetType": request.TargetType, "targetId": request.TargetID, "targetName": target.TargetName, "targetOwnerSystemAccountId": target.TargetOwnerSystemAccountID, "groupId": target.GroupID, "model": request.Model, "upstreamModel": upstreamModel, "profile": request.Profile, "protocol": target.Protocol, "providerProtocolProfileId": target.ProviderProtocolProfileID, "sourceEndpointFamily": target.SourceEndpointFamily, "upstreamProtocol": upstreamProtocol, "upstreamEndpointFamily": target.UpstreamEndpointFamily, "endpointMode": target.EndpointMode, "upstreamEndpointMode": upstreamEndpointMode, "endpointFingerprint": endpointFingerprint(target.Endpoint), "probeSetVersion": probeSet, "traceId": traceID, "configRevision": request.ConfigRevision, "sourceConfigRevision": request.SourceConfigRevision, "sourceDispatchRevision": request.SourceDispatchRevision, "policyRevision": request.PolicyRevision, "manualEnforcementEnabled": request.ManualEnforcementEnabled, "ownPhysicalAccount": request.OwnPhysicalAccount, "manualEnforcementEligible": manualEnforcementEligible}
	if request.TrustedComparison {
		payloadSnapshot["trustedComparison"] = map[string]any{"accountId": request.TrustedComparisonAccountID, "systemAccountId": request.TrustedComparisonSystemAccountID, "configRevision": request.TrustedComparisonConfigRevision, "dispatchRevision": request.TrustedComparisonDispatchRevision, "sourceConfigRevision": request.TrustedComparisonSourceConfigRevision, "sourceDispatchRevision": request.TrustedComparisonSourceDispatchRevision, "upstreamModel": comparisonTarget.UpstreamModel, "protocol": comparisonTarget.Protocol, "providerProtocolProfileId": comparisonTarget.ProviderProtocolProfileID, "sourceEndpointFamily": comparisonTarget.SourceEndpointFamily, "upstreamProtocol": comparisonTarget.UpstreamProtocol, "upstreamEndpointFamily": comparisonTarget.UpstreamEndpointFamily, "endpointFingerprint": endpointFingerprint(comparisonTarget.Endpoint)}
	}
	// Catalog-external targets (account-supported models) run the
	// protocol-consistency probe subset only: the cross-account comparison
	// evidence and the GPT-tokenizer token-integrity baseline skip them with
	// excludedFromScoring evidence inside modelcheckprobe. The durable request
	// snapshot and report carry an explicit detectionScope so the report source
	// stays honest; catalog models never gain the key and keep their byte shape.
	detectionScope := ""
	if _, modelInCatalog := modelcheckprofile.FindForModel(target.ProviderCode, target.ProviderProtocolProfileID, request.Model); !modelInCatalog {
		detectionScope = "protocol_consistency"
	}
	if detectionScope != "" {
		payloadSnapshot["detectionScope"] = detectionScope
	}
	payload, _ := json.Marshal(payloadSnapshot)
	policySnapshotMap := map[string]any{"revision": request.PolicyRevision, "threshold": request.Threshold, "action": penaltyAction, "recoveryIntervalMinutes": recoveryInterval, "manualEnforcementEnabled": request.ManualEnforcementEnabled, "timeoutPenaltyEnabled": request.TimeoutPenaltyEnabled, "ownPhysicalAccount": request.OwnPhysicalAccount, "manualEnforcementEligible": manualEnforcementEligible}
	// 题库配置随 policy_snapshot_json 自然快照：历史记录可读出当次实际引用
	// 的题目 id（题目删除不回写历史，标题/判定从 items 证据读取）。
	if len(request.CustomQuestionIds) > 0 {
		policySnapshotMap["customQuestionIds"] = request.CustomQuestionIds
	}
	policySnapshot, _ := json.Marshal(policySnapshotMap)
	input, err := s.Store.IssueInput(ctx, InputRecord{InputID: inputID, IdentityKey: identity, TargetID: request.TargetID, ConfigRevision: request.ConfigRevision, PolicyRevision: request.PolicyRevision, Trigger: triggerKind, IssuedAt: now, ExpiresAt: now.Add(time.Minute), Payload: payload})
	if err != nil {
		return RunResult{}, err
	}
	accountID := ""
	if request.TargetType == "account" {
		accountID = request.TargetID
	}
	if err := s.Store.CreateRun(ctx, RunRecord{ID: runID, SystemAccountID: request.SystemAccountID, ActorSystemAccountID: request.ActorSystemAccountID, ProviderCode: providerCode, TargetType: request.TargetType, TargetID: request.TargetID, TargetName: target.TargetName, TargetOwnerSystemAccountID: targetOwnerOrDefault(target.TargetOwnerSystemAccountID, request.SystemAccountID), AccountID: accountID, GroupID: target.GroupID, Model: request.Model, Profile: request.Profile, TriggerKind: triggerKind, ScheduleID: request.ScheduleID, TrustedComparison: request.TrustedComparison, TrustedComparisonAvailable: request.TrustedComparison && comparisonTarget.Endpoint != "", ProbeSetVersion: probeSet, TraceID: traceID, StartedAt: now, RequestSummary: payload, PolicySnapshot: policySnapshot}); err != nil {
		return RunResult{}, err
	}
	// OnStarted 让受理方（run-now handler）在异步执行早期拿到 runId；
	// 仅在 CreateRun 成功后回调一次，回调方自行保证非阻塞。
	if request.OnStarted != nil {
		request.OnStarted(runID)
	}
	lease := s.Lease
	if lease <= 0 {
		lease = time.Minute
	}
	claim, err := s.Store.ClaimInput(ctx, input.InputID, newID("claim"), outcomeID, ownerOrDefault(s.OwnerID), lease, now)
	if err != nil {
		// S-H1：run 行已落库且停留 running。认领失败后本进程不持有租约，
		// finishFailure 依赖有效 claim 无法使用——按 running CAS 就地补终态；
		// 否则唯一收口是周期 sweep，期间该 run 以僵尸 running 形态存活。
		markErr := s.Store.markRunFailedTerminalRecovery(runID, "model_check_claim_failed", err.Error(), now)
		if markErr != nil {
			err = fmt.Errorf("%w; mark J3b run failed: %v", err, markErr)
		}
		return RunResult{}, err
	}
	// Full probes can outlive the default one-minute claim. Keep the lease
	// alive while the request is in flight, and cancel probing if ownership is
	// lost so stale workers cannot publish a result after a takeover.
	heartbeatCtx, heartbeatCancel := context.WithCancel(ctx)
	heartbeatErrCh := make(chan error, 1)
	heartbeatDone := make(chan struct{})
	go func() {
		// Recover registers after close(heartbeatDone), so LIFO unwinding
		// still signals the probing flow before the goroutine exits.
		defer close(heartbeatDone)
		defer safego.Recover("modelcheckowner.run.heartbeat")
		// lease > 0 已由 ClaimInput 入参校验保证，interval 恒为正；小于 3ns 的
		// lease 会让探针先行超时，秒级兜底分支不可达（w14m 甄别：不可达防御臂）。
		interval := lease / 3
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				// Renewal must advance even when Runtime.Now is a frozen test clock.
				if err := s.Store.RenewClaim(heartbeatCtx, claim, lease, time.Now().UTC()); err != nil {
					select {
					case heartbeatErrCh <- err:
					default:
					}
					heartbeatCancel()
					return
				}
				// RenewClaim only advances the claim row. The stale-run sweep
				// thresholds on model_check_runs.updated_at, so a live long run
				// must also touch its run row or the sweep would reap it while the
				// probe is still executing (manual SSE runs have no wall-clock
				// budget). Best-effort: a transient touch failure is logged and the
				// sweep threshold keeps headroom for a missed tick.
				s.touchRunHeartbeat(runID)
			}
		}
	}()
	// Re-read both targets after claiming the immutable input. Business may
	// revoke an account, rotate credentials, or change routing between the
	// initial admission read and the first upstream request.
	recheckedTarget, resolveErr := s.Resolve(heartbeatCtx, request)
	if resolveErr != nil {
		heartbeatCancel()
		<-heartbeatDone
		return s.finishFailure(ctx, runID, input, claim, now, fmt.Errorf("resolve J3b target after claim: %w", resolveErr))
	}
	if !sameTargetFence(recheckedTarget, target) {
		heartbeatCancel()
		<-heartbeatDone
		return s.finishFailure(ctx, runID, input, claim, now, errors.New("resolved J3b target changed after claim"))
	}
	target = recheckedTarget
	if request.TrustedComparison {
		recheckedComparison, comparisonResolveErr := s.ResolveComparison(heartbeatCtx, request)
		if comparisonResolveErr != nil {
			heartbeatCancel()
			<-heartbeatDone
			return s.finishFailure(ctx, runID, input, claim, now, fmt.Errorf("resolve J3b trusted comparison after claim: %w", comparisonResolveErr))
		}
		if !sameTargetFence(recheckedComparison, comparisonTarget) {
			heartbeatCancel()
			<-heartbeatDone
			return s.finishFailure(ctx, runID, input, claim, now, errors.New("resolved J3b trusted comparison changed after claim"))
		}
		comparisonTarget = recheckedComparison
	}
	emit := func(event ProgressEvent) {
		if onEvent != nil {
			onEvent(event)
		}
		if s.OnEvent != nil {
			s.OnEvent(event)
		}
	}
	emit(ProgressEvent{Kind: "run_started", Data: map[string]any{"runId": runID}})
	// 题库解析（计划阶段 4）：配置的 customQuestionIds 过滤为 approved 题目。
	// 解析放在 claim 之后、RunSuite 之前，随心跳上下文可取消；题库读取失败
	// 按运行失败收尾（fail-closed），不得把配置了题库的检测静默降级为无题库。
	quizRequested, quizQuestions, quizErr := resolveQuizQuestions(heartbeatCtx, s.QuestionBank, request.CustomQuestionIds)
	if quizErr != nil {
		heartbeatCancel()
		<-heartbeatDone
		return s.finishFailure(ctx, runID, input, claim, now, fmt.Errorf("resolve J3b custom quiz questions: %w", quizErr))
	}
	probeModel := upstreamModel
	// One settings projection per run, read after claim and before any probe.
	// A read failure is fail-closed and never falls back to a local timeout.
	timeoutPolicy, policyErr := s.loadTimeoutPolicy(heartbeatCtx)
	if policyErr != nil {
		heartbeatCancel()
		<-heartbeatDone
		return s.finishFailure(ctx, runID, input, claim, now, policyErr)
	}
	probeSuite := modelcheckprobe.Suite{Endpoint: target.Endpoint, ProviderCode: target.ProviderCode, ProviderProtocolProfileID: target.ProviderProtocolProfileID, Headers: target.Headers, Model: probeModel, RequestModel: request.Model, ModelMappingApplied: probeModel != request.Model, Profile: request.Profile, Protocol: target.Protocol, UpstreamProtocol: target.UpstreamProtocol, EndpointMode: target.EndpointMode, UpstreamEndpointMode: target.UpstreamEndpointMode, SupportedEndpointModes: append([]string(nil), target.SupportedEndpointModes...), SupportedModels: append([]string(nil), target.SupportedModels...), Tokenizer: s.Tokenizer, ModelLimits: s.ModelLimits, Retry: modelcheckprobe.RetryOptions{Policy: timeoutPolicy, MaxAttempts: modelcheckprobe.DefaultRetryAttempts}, QuizRequested: quizRequested, QuizQuestions: quizQuestions, TimeoutPenalty: request.TimeoutPenaltyEnabled}
	probeSuite.Dispatcher = s.Dispatcher
	probeSuite.Client = target.Client
	// 逐探针进度事件：只转发 modelcheckprobe 的真实 hook（每个带标签探针
	// 请求一条 started / completed），不合成探针事件，也不新增 quality_* 类型。
	probeStartedHook := func(hook modelcheckprobe.ProbeHook) {
		emit(ProgressEvent{Kind: "probe_started", Data: map[string]any{"itemKey": hook.ItemKey, "method": hook.Method, "path": hook.Path}})
	}
	probeCompletedHook := func(hook modelcheckprobe.ProbeHook) {
		emit(ProgressEvent{Kind: "probe_completed", Data: probeCompletedEventData(hook, traceID, request.Model, target.SourceEndpointFamily, target.UpstreamEndpointFamily)})
	}
	probeSuite.OnProbeStarted = probeStartedHook
	probeSuite.OnProbeCompleted = probeCompletedHook
	credentialSourceID := target.CredentialSourceAccountID
	if credentialSourceID == "" {
		credentialSourceID = request.TargetID
	}
	clientEndpointFamily := string(target.SourceEndpointFamily)
	if clientEndpointFamily == "" {
		clientEndpointFamily = string(target.Protocol)
	}
	probeSuite.Capability = keymodelruntime.Capability{CredentialSourceAccountID: credentialSourceID, KeyFingerprint: credentialSourceID, ClientModel: request.Model, ClientEndpointFamily: clientEndpointFamily, FinalUpstreamModel: probeModel, UpstreamEndpointMode: upstreamEndpointMode, DispatchRevision: target.DispatchRevision}
	if request.TrustedComparison {
		comparisonSuite := &modelcheckprobe.Suite{Endpoint: comparisonTarget.Endpoint, ProviderCode: comparisonTarget.ProviderCode, ProviderProtocolProfileID: comparisonTarget.ProviderProtocolProfileID, Headers: comparisonTarget.Headers, Model: comparisonTarget.UpstreamModel, RequestModel: request.Model, ModelMappingApplied: comparisonTarget.UpstreamModel != request.Model, Profile: request.Profile, Protocol: comparisonTarget.Protocol, UpstreamProtocol: comparisonTarget.UpstreamProtocol, EndpointMode: comparisonTarget.EndpointMode, UpstreamEndpointMode: comparisonTarget.UpstreamEndpointMode, SupportedEndpointModes: append([]string(nil), comparisonTarget.SupportedEndpointModes...), SupportedModels: append([]string(nil), comparisonTarget.SupportedModels...), Dispatcher: s.Dispatcher, Tokenizer: s.Tokenizer, ModelLimits: s.ModelLimits, Retry: modelcheckprobe.RetryOptions{Policy: timeoutPolicy, MaxAttempts: modelcheckprobe.DefaultRetryAttempts}}
		comparisonSuite.Client = comparisonTarget.Client
		comparisonSourceID := comparisonTarget.CredentialSourceAccountID
		if comparisonSourceID == "" {
			comparisonSourceID = request.TrustedComparisonAccountID
		}
		comparisonEndpointMode := comparisonTarget.EndpointMode
		if comparisonEndpointMode == "" {
			comparisonEndpointMode = modelcheckprofile.EndpointModeForProtocol(comparisonTarget.Protocol, false)
		}
		comparisonClientEndpointFamily := string(comparisonTarget.SourceEndpointFamily)
		if comparisonClientEndpointFamily == "" {
			comparisonClientEndpointFamily = string(comparisonTarget.Protocol)
		}
		comparisonSuite.Capability = keymodelruntime.Capability{CredentialSourceAccountID: comparisonSourceID, KeyFingerprint: comparisonSourceID, ClientModel: request.Model, ClientEndpointFamily: comparisonClientEndpointFamily, FinalUpstreamModel: comparisonTarget.UpstreamModel, UpstreamEndpointMode: comparisonEndpointMode, DispatchRevision: comparisonTarget.DispatchRevision}
		comparisonSuite.OnProbeStarted = probeStartedHook
		comparisonSuite.OnProbeCompleted = func(hook modelcheckprobe.ProbeHook) {
			emit(ProgressEvent{Kind: "probe_completed", Data: probeCompletedEventData(hook, traceID, request.Model, comparisonTarget.SourceEndpointFamily, comparisonTarget.UpstreamEndpointFamily)})
		}
		probeSuite.Comparison = comparisonSuite
	}
	items, probeErr := modelcheckprobe.RunSuite(heartbeatCtx, probeSuite, 0)
	heartbeatCancel()
	<-heartbeatDone
	var heartbeatErr error
	select {
	case heartbeatErr = <-heartbeatErrCh:
	default:
	}
	if probeErr == nil && heartbeatErr != nil {
		probeErr = fmt.Errorf("J3b claim lease renewal failed: %w", heartbeatErr)
	}
	if probeErr != nil {
		return s.finishFailure(ctx, runID, input, claim, now, probeErr)
	}
	if err := ctx.Err(); err != nil {
		return s.finishFailure(ctx, runID, input, claim, now, err)
	}
	evidenceItems := make([]map[string]any, 0, len(items))
	for _, evaluation := range items {
		// Keep the evaluator's bounded, credential-free evidence available to
		// the trust projector. Dropping it here would make token or comparison
		// anomalies indistinguishable from a successful receipt and would force
		// downstream code to infer trust from score alone.
		evidenceItems = append(evidenceItems, map[string]any{
			"kind": evaluation.Kind, "status": evaluation.Status,
			"score": evaluation.Score, "maxScore": evaluation.MaxScore,
			"evidence": evaluation.Evidence,
		})
	}
	// 超时处罚开关与超时证据存在性（质量判定、健康投影、审计 payload 共用）。
	// 开关关闭时 timeoutPenaltyTriggered 恒为 false，除 payload 常写键外所有
	// 路径与既有实现逐字节等价。移到逐项事件之前，使 item_completed 与
	// run_completed 能带上同一份完整性口径（BUG-0381）。
	timeoutPenaltyEnabled := request.TimeoutPenaltyEnabled
	timeoutPenaltyTriggered := timeoutPenaltyEnabled && hasTimeoutPenaltyEvidence(evidenceItems)
	modelCheckUnverified := hasTerminalEvidence(evidenceItems)
	if timeoutPenaltyEnabled {
		// 超时处罚开启：超时证据不再计入“未形成质量判定证据”抑制口径，
		// 非超时传输失败终端证据仍抑制。
		modelCheckUnverified = hasTerminalEvidenceExcludingTimeout(evidenceItems)
	}
	itemRecords := make([]ItemRecord, 0, len(items))
	levelSummary := modelcheckprobe.SummarizeChecksWithTimeoutPenalty(items, request.TrustedComparison, request.Profile, probeSuite.TimeoutPenalty)
	level, message := levelSummary.Level, levelSummary.Message
	for index, evaluation := range items {
		status := ItemStatus(evaluation.Status)
		if status == "" {
			status = ItemSkipped
		}
		evidence, _ := json.Marshal(evaluation.Evidence)
		itemKey := customQuizAwareItemKey(evaluation)
		itemRecords = append(itemRecords, ItemRecord{ID: fmt.Sprintf("%s-item-%04d", runID, index+1), RunID: runID, ItemKey: itemKey, ItemType: evaluation.Kind, Status: status, Score: evaluation.Score, MaxScore: evaluation.MaxScore, EvidenceSummary: string(evidence)})
		// 逐项评分事件：数据全部来自真实 Evaluation，在 run_completed 前按
		// 既有项顺序发出，不合成、不重复计数。失败证据通常把原因放在
		// error 而不是 message，必须回退，否则终端出现空尾巴（BUG-0381）。
		data := map[string]any{"itemKey": itemKey, "itemType": evaluation.Kind, "status": string(status), "score": evaluation.Score, "maxScore": evaluation.MaxScore, "message": progressEvaluationMessage(evaluation.Evidence)}
		// 题库逐题事件带题目标题：itemKey 里的 questionId 对用户不可读，
		// 终端需要直接说明终止/未判定的是哪道题。
		if title, _ := evaluation.Evidence["questionTitle"].(string); evaluation.Kind == "custom_quiz" && strings.TrimSpace(title) != "" {
			data["questionTitle"] = title
		}
		// familyTerminal 是题库家族不完整的家族级标志：之前已判定的题目
		// 不再带 terminalFailure（避免把终止归错题），但终端仍需说明这些
		// 题因家族终止而未参与评分。
		if familyTerminal, _ := evaluation.Evidence["familyTerminal"].(bool); familyTerminal {
			data["familyTerminal"] = true
		}
		if terminal, _ := evaluation.Evidence["terminalFailure"].(bool); terminal {
			data["terminalFailure"] = true
			data["terminalStopsRun"] = progressTerminalStopsRun(evaluation)
		}
		if attempts := progressAttemptCount(evaluation.Evidence); attempts > 0 {
			data["attemptCount"] = attempts
		}
		if modelCheckUnverified {
			data["modelCheckUnverified"] = true
		}
		emit(ProgressEvent{Kind: "item_completed", Data: data})
	}
	score := levelSummary.Score
	status := RunCompleted
	// A completed HTTP 200 probe with negative quality evidence is still a
	// durable quality result. Transport/execute failures are returned by
	// RunSuite as probeErr and are finalized through finishFailure above;
	// promoting ItemFailed here would bypass the quality/health decision path.
	mappingApplied := probeModel != request.Model
	mappingStatus := "unknown"
	if mappingApplied {
		// A configured mapping may legitimately return either the frozen
		// upstream model or the original request model. It remains configured
		// even if another quality item reports a mismatch; Node never promotes
		// configured mappings to the hard undeclared-mismatch gate.
		mappingStatus = "configured_mapping"
	} else if hasUndeclaredResponseModelMismatch(evidenceItems) {
		mappingStatus = "undeclared_mismatch"
	} else if hasResponseModelEvidence(evidenceItems) {
		mappingStatus = "direct"
	}
	aggregate := AggregateEvidence(evidenceItems)
	trustReport := BuildTrustReport(aggregate, evidenceItems)
	trustReport.MappingStatus = mappingStatus
	trustReport.RequestedModel = request.Model
	trustReport.MappedUpstreamModel = probeModel
	trustReport.MappingApplied = mappingApplied
	trustReport.ProbeSetVersion = probeSet
	if mappingStatus == "configured_mapping" {
		trustReport.ReasonCodes = appendReason(trustReport.ReasonCodes, "configured_model_mapping")
	} else if mappingStatus == "undeclared_mismatch" {
		trustReport.ReasonCodes = appendReason(trustReport.ReasonCodes, "undeclared_response_model_mismatch")
	}
	resultSummary := map[string]any{"evaluations": items, "score": score, "maxScore": 100, "level": level, "trustReport": trustReport, "modelCheckUnverified": modelCheckUnverified, "timeoutPolicy": timeoutPolicyEvidence(timeoutPolicy)}
	if detectionScope != "" {
		resultSummary["detectionScope"] = detectionScope
	}
	// 题库环节小计（前端 resultSummary.customQuiz 契约）：仅在配置了题库
	// （QuizRequested=true）时出现；未配置不写键，与前端容错一致。
	quizSummary, quizPresent := buildCustomQuizSummaryWithTimeoutPenalty(items, quizRequested, request.TimeoutPenaltyEnabled)
	if quizPresent {
		resultSummary["customQuiz"] = quizSummary
	}
	if modelCheckUnverified {
		resultSummary["qualityDecisionSuppressedReason"] = "未形成质量判定证据"
	}
	resultPayload, _ := json.Marshal(resultSummary)
	if request.Profile != "quick" {
		if err := appendEvaluationObservations(ctx, s.Store, runID, request.SystemAccountID, request.TargetID, providerCode, request.Model, probeModel, mappingStatus, trustReport.ProtocolStatus, trustReport.IdentityStatus, trustReport.EvidenceCoverage, items, now); err != nil {
			return s.finishFailure(ctx, runID, input, claim, now, err)
		}
	}
	qualityUnavailable := level == "unavailable"
	// Node's hard gate is narrower than the run-level suspicious label: a
	// quality anomaly (for example a long-context failure) remains score-driven
	// until it is independently confirmed. Only an explicit, non-empty response
	// model conflict bypasses the threshold here.
	hardQualityFailure := mappingStatus == "undeclared_mismatch"
	qualityFailed := status == RunCompleted && !qualityUnavailable && (score < request.Threshold || hardQualityFailure)
	// 超时处罚：开关开启且存在超时证据时，unavailable 不再一律免罚，视为
	// 质量不达标；关闭时保持 unavailable 不处罚的既有语义。
	if timeoutPenaltyTriggered && qualityUnavailable {
		qualityFailed = true
	}
	// Recovery validates whether an existing isolation can be cleared; it must
	// not create a second enforcement generation when the recovery probe fails.
	enforcementAllowed := manualEnforcementEligible && qualityFailed && triggerKind != "quality_recovery"
	triggered := qualityFailed && !modelCheckUnverified
	if err := ctx.Err(); err != nil {
		return s.finishFailure(ctx, runID, input, claim, now, err)
	}
	finalizeCtx, finalizeCancel := context.WithTimeout(context.Background(), s.finalizeWriteBudget())
	defer finalizeCancel()
	finishedAt := time.Now().UTC()
	if s.Now != nil {
		finishedAt = s.Now().UTC()
	}
	// quality_decision_json v2：finalize 先写判定基础字段（triggerKind/
	// triggered/hardFailure/score/threshold/configuredAction/reasonCodes/
	// decidedAt 与 result 初值），健康投影完成后由 MergeRunQualityDecision
	// 增补 result/beforeStatus/afterStatus/recoveryDueAt/enforcementId/
	// generation/healthSyncResult/healthStatHour/message。旧历史不回填。
	decisionReasonCodes := trustReport.ReasonCodes
	if decisionReasonCodes == nil {
		decisionReasonCodes = []string{}
	}
	decisionThreshold := any(nil)
	if request.Threshold > 0 {
		decisionThreshold = request.Threshold
	}
	qualityDecisionPayload := map[string]any{"triggerKind": triggerKind, "triggered": triggered, "hardFailure": hardQualityFailure, "score": score, "threshold": decisionThreshold, "configuredAction": penaltyAction, "reasonCodes": decisionReasonCodes, "result": "not_triggered", "decidedAt": finishedAt.Format(time.RFC3339), "evidenceFormed": aggregate.Formed, "trustFormed": aggregate.TrustFormed, "missingFamilies": aggregate.Missing, "partialFamilies": aggregate.Partial, "invalidFamilies": aggregate.Invalid, "manualEnforcementEnabled": request.ManualEnforcementEnabled, "ownPhysicalAccount": request.OwnPhysicalAccount, "hardQualityFailure": hardQualityFailure, "enforcementAllowed": enforcementAllowed, "trustReport": trustReport, "modelCheckUnverified": modelCheckUnverified, "timeoutPenaltyEnabled": timeoutPenaltyEnabled, "timeoutPenaltyTriggered": timeoutPenaltyTriggered}
	if modelCheckUnverified {
		qualityDecisionPayload["result"] = "not_triggered"
		qualityDecisionPayload["qualityDecisionSuppressedReason"] = "未形成质量判定证据"
		enforcementAllowed = false
		qualityDecisionPayload["enforcementAllowed"] = false
	}
	qualityDecision, _ := json.Marshal(qualityDecisionPayload)
	if err := s.Store.CommitOutcome(finalizeCtx, Outcome{OutcomeID: outcomeID, InputID: input.InputID, InputDigest: input.InputDigest, Payload: resultPayload}, claim, finishedAt); err != nil {
		// S-H1：outcome 提交失败时 run 仍停留 running。租约仍有效时
		// finishFailure 以失败 payload 就地重试收口（同 outcomeID 幂等）；
		// ErrStaleFence 由 finishFailure 记录后原样返回，不强写终态。
		return s.finishFailure(ctx, runID, input, claim, now, fmt.Errorf("commit J3b outcome: %w", err))
	}
	durationMS := finishedAt.Sub(now).Milliseconds()
	if durationMS < 0 {
		durationMS = 0
	}
	if err := s.Store.ProjectOutcome(finalizeCtx, OutcomeProjection{RunID: runID, Status: status, Level: level, Score: score, MaxScore: 100, Message: message, FinishedAt: finishedAt, DurationMS: &durationMS, Items: itemRecords, ResultSummary: resultPayload, QualityDecision: qualityDecision}); err != nil {
		// S-H1：outcome 已提交、run 投影失败——finishFailure 的 CommitOutcome
		// 会与已提交 outcome 冲突（同 outcomeID 不同 payload），按 running CAS
		// 就地补终态，不让 run 停留 running 等待 sweep。兜底写不复用 finalizeCtx：
		// ProjectOutcome 失败可能正是 finalize 预算耗尽所致，复用已过期上下文
		// 会让兜底写必然失败。
		if markErr := s.Store.markRunFailedTerminalRecovery(runID, "model_check_projection_failed", err.Error(), finishedAt); markErr != nil {
			err = fmt.Errorf("%w; mark J3b run failed: %v", err, markErr)
		}
		return RunResult{}, err
	}
	// Quick checks are diagnostic-only. They retain their run-local report but
	// must not overwrite durable observations, baselines, or the full-profile
	// latest projection.
	if request.Profile != "quick" {
		// Trust must be receipt-backed before the health/enforcement projector can
		// observe a formed result. A storage failure is returned to the caller and
		// deliberately prevents any downstream effect; the durable terminal run
		// remains available for an idempotent recovery projection.
		if err := s.Store.ProjectTrust(finalizeCtx, TrustProjection{RunID: runID, SystemAccountID: request.SystemAccountID, AccountID: request.TargetID, RequestedModel: request.Model, Report: trustReport}); err != nil {
			// S-H5：run 已终态而健康发布尚未开始。quality_health_sync_status
			// 留空不在重试扫描口径内（只认 'failed'），必须先落入重试链再
			// 返回，否则该健康样本被永久静默丢弃。兜底写使用新的后台超时
			// 上下文：ProjectTrust 失败可能源于 finalize 预算耗尽。
			if markErr := s.Store.markHealthSyncRecovery(runID, "failed"); markErr != nil {
				err = fmt.Errorf("%w; mark J3b health sync failed: %v", err, markErr)
			}
			return RunResult{}, fmt.Errorf("project J3b trust: %w", err)
		}
	}
	// Node publishes a health failure only for a completed quality failure or
	// unavailable result. Publishing successful probes would make the existing
	// health reader treat a healthy account as failed.
	qualityHealthEligible := !modelCheckUnverified && (qualityUnavailable || request.Profile == "quick" || (aggregate.Formed && aggregate.TrustFormed))
	if status == RunCompleted && (qualityFailed || qualityUnavailable) && qualityHealthEligible && s.Projector != nil && request.Threshold > 0 && request.ProviderCode != "" {
		statHour, err := s.Store.formatHealthStatHour(finishedAt)
		if err != nil {
			// 兜底写使用新的后台超时上下文，不复用可能已耗尽的 finalizeCtx。
			if markErr := s.Store.markHealthSyncRecovery(runID, "failed"); markErr != nil {
				err = fmt.Errorf("%w; mark J3b health sync failed: %v", err, markErr)
			}
			emit(ProgressEvent{Kind: "health_sync_failed", Data: map[string]any{"runId": runID, "message": err.Error()}})
		} else if err := s.Projector.Project(finalizeCtx, runID, aggregate, HealthFact{AccountID: request.TargetID, SystemAccountID: request.SystemAccountID, StatHour: statHour, RunID: runID, ProviderCode: request.ProviderCode, Model: request.Model, Profile: request.Profile, ScheduleID: request.ScheduleID, PolicyRevision: request.PolicyRevision, AccountConfigRevision: request.ConfigRevision, PenaltyAction: penaltyAction, RecoveryIntervalMinutes: recoveryInterval, EnforcementAllowed: enforcementAllowed, ObservedAt: finishedAt, Score: score, Threshold: request.Threshold, Level: level, HardQualityFailure: hardQualityFailure, TimeoutPenaltyTriggered: timeoutPenaltyTriggered}); err != nil {
			// The run/outcome is already durable. Keep the health publication
			// retryable instead of reporting a false applied state.
			emit(ProgressEvent{Kind: "health_sync_failed", Data: map[string]any{"runId": runID, "message": err.Error()}})
		}
	}
	runCompletedData := map[string]any{
		"runId": runID, "status": status, "level": level, "score": score,
		"maxScore": 100, "message": message,
		"modelCheckUnverified": modelCheckUnverified,
	}
	if quizPresent {
		runCompletedData["customQuizEnabled"] = quizSummary.Enabled
		runCompletedData["customQuizExecuted"] = quizSummary.Executed
		if quizSummary.UnjudgedCount > 0 {
			runCompletedData["customQuizUnjudgedCount"] = quizSummary.UnjudgedCount
		}
		if quizSummary.TimeoutPenalizedUnjudgedCount > 0 {
			runCompletedData["customQuizPenalizedUnjudgedCount"] = quizSummary.TimeoutPenalizedUnjudgedCount
		}
		if quizSummary.SkipReason != "" {
			// 未到达题库时把原因带到终端结束行；题库已到达但没有判定时
			// SkipReason 为空，前端据此区分“未执行”与“请求失败/无法判定”。
			runCompletedData["customQuizSkipReason"] = quizSummary.SkipReason
		}
	}
	emit(ProgressEvent{Kind: "run_completed", Data: runCompletedData})
	return RunResult{RunID: runID, Status: string(status), Data: map[string]any{
		"level":   level,
		"score":   score,
		"message": message,
		// Scheduler quality recovery consumes these explicit durable quality
		// gates. Omitting either flag must remain fail-closed in the executor.
		"evidenceFormed":       aggregate.Formed,
		"trustFormed":          aggregate.TrustFormed,
		"missingFamilies":      aggregate.Missing,
		"partialFamilies":      aggregate.Partial,
		"invalidFamilies":      aggregate.Invalid,
		"modelCheckUnverified": modelCheckUnverified,
		// 恢复门槛输入：quick 与 full 的证据要求不同，hardFailure 独立于
		// 分数阻止恢复（hardFailure 缺键按无硬失败处理）。
		"profile":       request.Profile,
		"hardFailure":   hardQualityFailure,
		"timeoutPolicy": timeoutPolicyEvidence(timeoutPolicy),
		"qualityDecisionSuppressedReason": func() string {
			if modelCheckUnverified {
				return "未形成质量判定证据"
			}
			return ""
		}(),
	}}, nil
}

// probeCompletedEventData 组织 probe_completed 进度事件数据。必填字段来自
// 真实探针 hook；可选字段只在有真实值时写入，不虚构映射来源或端点家族。
func probeCompletedEventData(hook modelcheckprobe.ProbeHook, traceID, requestModel string, sourceEndpointFamily, upstreamEndpointFamily modelcheckprofile.EndpointFamily) map[string]any {
	data := map[string]any{"itemKey": hook.ItemKey, "traceId": traceID, "statusCode": hook.StatusCode, "success": hook.Success, "durationMs": hook.DurationMS, "requestModel": requestModel, "upstreamModel": hook.UpstreamModel, "modelMappingApplied": hook.ModelMappingApplied}
	if hook.ExpectedModel != "" {
		data["expectedModel"] = hook.ExpectedModel
	}
	if hook.ResponseModel != "" {
		data["responseModel"] = hook.ResponseModel
	}
	if hook.OutputPreview != "" {
		data["outputPreview"] = hook.OutputPreview
	}
	if strings.TrimSpace(string(sourceEndpointFamily)) != "" {
		data["sourceEndpointFamily"] = string(sourceEndpointFamily)
	}
	if strings.TrimSpace(string(upstreamEndpointFamily)) != "" {
		data["upstreamEndpointFamily"] = string(upstreamEndpointFamily)
	}
	return data
}

// runtimeEnforcementAllowed freezes the Node manual-diagnostics rule before
// any probe runs. Scheduled, schedule-now, and recovery checks are
// policy-owned automation; only a manual run additionally requires both the
// explicit policy flag and a physical account, never an authorization
// instance.
func runtimeEnforcementAllowed(triggerKind string, request RunRequest) bool {
	if triggerKind == "" {
		triggerKind = "manual"
	}
	if triggerKind != "manual" {
		return triggerKind == "scheduled" || triggerKind == "quality_recovery" || triggerKind == TriggerKindScheduleNow
	}
	return request.ManualEnforcementEnabled && request.OwnPhysicalAccount
}

// appendEvaluationObservations writes one bounded, durable receipt for every
// evaluation emitted by modelcheckprobe. The receipt intentionally contains
// no evaluation evidence payload: item evidence remains in the run projection
// after its own sanitizer, while observations carry only scope, mapping,
// protocol and formed/partial facts needed by downstream aggregation.
//
// IDs are derived from the run and stable evaluation position. A retry of the
// same projection therefore addresses the same primary keys; the idempotent
// append below treats an exact existing row as success and rejects drift.
func appendEvaluationObservations(ctx context.Context, store *Store, runID, systemAccountID, accountID, providerCode, requestedModel, mappedModel, mappingStatus, protocolStatus, identityStatus string, evidenceCoverage int, evaluations []modelcheckprobe.Evaluation, now time.Time) error {
	if len(evaluations) == 0 {
		return errors.New("J3b evaluation observations are empty")
	}
	observationIndex := 0
	for index, evaluation := range evaluations {
		family := strings.TrimSpace(evaluation.Kind)
		if family == "" {
			return fmt.Errorf("J3b evaluation %d family is empty", index)
		}
		// Trusted comparison checks are durable run items, but they are not
		// observations for the comparison tenant. Long-lived observation and
		// trust projections remain scoped to the primary target, matching Node.
		if strings.HasPrefix(family, "trusted_comparison.") {
			continue
		}
		observationIndex++
		if err := appendObservationIdempotent(ctx, store, ObservationRecord{
			ID:                  fmt.Sprintf("%s-observation-family-%04d", runID, observationIndex),
			RunID:               runID,
			SystemAccountID:     systemAccountID,
			AccountID:           accountID,
			ProviderCode:        providerCode,
			RequestedModel:      requestedModel,
			MappedUpstreamModel: mappedModel,
			ProbeFamily:         family,
			ObservationStatus:   evaluationObservationStatus(evaluation.Status),
			IdentityStatus:      identityStatus,
			MappingStatus:       mappingStatus,
			ProtocolStatus:      protocolStatus,
			EvidenceCoverage:    evidenceCoverage,
			CreatedAt:           now,
		}); err != nil {
			return fmt.Errorf("append J3b %s observation: %w", family, err)
		}
	}
	return nil
}

func hasUndeclaredResponseModelMismatch(items []map[string]any) bool {
	for _, item := range items {
		kind, _ := item["kind"].(string)
		if strings.HasPrefix(kind, "trusted_comparison.") {
			continue
		}
		switch modelcheckprobe.UnscopedKindForOwner(kind) {
		case "comparison", "distribution", "distribution_similarity":
			// Node's hard mapping gate uses target response evidence only. A
			// trusted comparison is supporting diagnostic evidence, never a
			// configured-model mapping decision.
			continue
		}
		evidence, _ := item["evidence"].(map[string]any)
		success, _ := evidence["success"].(bool)
		if !success {
			continue
		}
		mismatch, _ := evidence["modelMismatch"].(bool)
		if mismatch {
			responseModel, _ := evidence["responseModel"].(string)
			if strings.TrimSpace(responseModel) != "" {
				return true
			}
		}
	}
	return false
}

func hasResponseModelEvidence(items []map[string]any) bool {
	for _, item := range items {
		kind, _ := item["kind"].(string)
		if strings.HasPrefix(kind, "trusted_comparison.") {
			continue
		}
		evidence, _ := item["evidence"].(map[string]any)
		success, _ := evidence["success"].(bool)
		if !success {
			continue
		}
		responseModel, _ := evidence["responseModel"].(string)
		if strings.TrimSpace(responseModel) != "" {
			return true
		}
	}
	return false
}

// progressEvaluationMessage returns the most useful human-facing text for an
// item event. Probe failures put the cause in "error" rather than "message";
// without this fallback the terminal line ends with an empty tail (BUG-0381).
func progressEvaluationMessage(evidence map[string]any) string {
	for _, key := range []string{"message", "error", "reason"} {
		if value, _ := evidence[key].(string); strings.TrimSpace(value) != "" {
			// SSE 与持久化必须同口径：错误文本可能带代理凭据或超长上游
			// 回显，事件侧同样走 summary sanitizer。
			return sanitizeSummaryString(progressReasonText(value))
		}
	}
	return "无附加说明"
}

// progressReasonText translates the bounded skip/scope reason codes that may
// reach the terminal as a fallback message. Evidence keeps the machine-readable
// code; only the human-facing event text is translated.
func progressReasonText(value string) string {
	switch strings.TrimSpace(value) {
	case "protocol_scope_not_applicable":
		return "当前协议不适用该检测项"
	case "provider_scope_not_applicable":
		return "当前供应商不适用该检测项"
	case "model_catalog_scope_not_applicable":
		return "模型不在当前目录，该项不适用"
	case "tokenizer_snapshot_not_attached":
		return "缺少 Tokenizer 快照，Token 用量诊断未执行"
	case "model_limit_snapshot_not_attached":
		return "缺少模型限额快照，长上下文检测未执行"
	case "model_limit_snapshot_invalid":
		return "模型限额快照无效，长上下文检测未执行"
	case "trusted_comparison_not_attached":
		return "未配置可信对比账户"
	case "comparison_model_unavailable":
		return "可信对比模型不可用"
	case "quiz_questions_unavailable":
		return "配置的题目在运行时全部失效"
	default:
		return value
	}
}

// progressTerminalStopsRun distinguishes a terminal item that truncated the
// target suite from a family/diagnostic terminal that did not stop the run.
// token_integrity is diagnostic evidence and trusted comparison items belong to
// the comparison account; both may carry terminalFailure while the target suite
// continues, so the terminal must not claim "检测在此终止" for them.
func progressTerminalStopsRun(evaluation modelcheckprobe.Evaluation) bool {
	kind := modelcheckprobe.UnscopedKindForOwner(evaluation.Kind)
	if kind == "token_integrity" {
		return false
	}
	if strings.HasPrefix(evaluation.Kind, "trusted_comparison.") {
		return false
	}
	switch kind {
	case "comparison", "distribution", "distribution_similarity":
		return false
	default:
		return true
	}
}

// progressAttemptCount reports how many transport attempts produced this
// item. Structured attempts are authoritative; older evidence only carries
// retryAttemptCount (retries after the first attempt).
func progressAttemptCount(evidence map[string]any) int {
	switch attempts := evidence["attempts"].(type) {
	case []map[string]any:
		if len(attempts) > 0 {
			return len(attempts)
		}
	case []any:
		if len(attempts) > 0 {
			return len(attempts)
		}
	}
	if retries := quizEvidenceNumber(evidence, "retryAttemptCount"); retries > 0 {
		return retries + 1
	}
	return 0
}

func hasTerminalEvidence(items []map[string]any) bool {
	return hasTerminalEvidenceScoped(items, false)
}

// hasTerminalEvidenceExcludingTimeout 是超时处罚口径的终端证据判定：超时项
// （IsTimeoutPenaltyEvidence）不再计入“未形成质量判定证据”抑制；非超时
// 传输失败终端证据仍抑制。trusted_comparison. 前缀项被超时口径排除，保持
// 其既有终端证据语义。
func hasTerminalEvidenceExcludingTimeout(items []map[string]any) bool {
	return hasTerminalEvidenceScoped(items, true)
}

func hasTerminalEvidenceScoped(items []map[string]any, excludeTimeout bool) bool {
	for _, item := range items {
		// Token-integrity probes are diagnostic quality evidence, not transport
		// evidence. Node's owner deliberately excludes this family from the
		// terminal non-200 gate so a token probe failure cannot suppress an
		// otherwise formed quality decision.
		kind, _ := item["kind"].(string)
		if modelcheckprobe.UnscopedKindForOwner(kind) == "token_integrity" {
			continue
		}
		evidence, _ := item["evidence"].(map[string]any)
		if terminal, _ := evidence["terminalFailure"].(bool); !terminal {
			continue
		}
		if excludeTimeout && modelcheckprobe.IsTimeoutPenaltyEvidence(kind, evidence) {
			continue
		}
		return true
	}
	return false
}

// hasTimeoutPenaltyEvidence reports whether any target-scoped detection item
// carries the timeout penalty evidence shape (terminalFailure plus the exact
// probe timeout classification, trusted_comparison items excluded).
func hasTimeoutPenaltyEvidence(items []map[string]any) bool {
	for _, item := range items {
		kind, _ := item["kind"].(string)
		evidence, _ := item["evidence"].(map[string]any)
		if modelcheckprobe.IsTimeoutPenaltyEvidence(kind, evidence) {
			return true
		}
	}
	return false
}

func appendObservationIdempotent(ctx context.Context, store *Store, observation ObservationRecord) error {
	if store == nil || store.db == nil {
		return errors.New("J3b store is not open")
	}
	if err := validateObservation(observation); err != nil {
		return err
	}
	if found, err := observationMatches(ctx, store, observation); err != nil {
		return err
	} else if found {
		return nil
	}
	if err := store.AppendObservation(ctx, observation); err == nil {
		return nil
	} else if found, lookupErr := observationMatches(ctx, store, observation); lookupErr == nil && found {
		// Another owner of the same durable run may have won the insert race.
		// Exact row equality makes this a safe replay; any drift remains the
		// original append error and is never silently accepted.
		return nil
	} else {
		return err
	}
}

func observationMatches(ctx context.Context, store *Store, observation ObservationRecord) (bool, error) {
	var existing ObservationRecord
	var created string
	err := store.db.QueryRowContext(ctx, store.bind(`SELECT id,run_id,system_account_id,account_id,provider_code,requested_model,mapped_upstream_model,probe_family,observation_status,identity_status,mapping_status,protocol_status,evidence_coverage,created_at FROM `+store.table("model_check_observations")+` WHERE id=?`), observation.ID).Scan(
		&existing.ID, &existing.RunID, &existing.SystemAccountID, &existing.AccountID, &existing.ProviderCode,
		&existing.RequestedModel, &existing.MappedUpstreamModel, &existing.ProbeFamily, &existing.ObservationStatus,
		&existing.IdentityStatus, &existing.MappingStatus, &existing.ProtocolStatus, &existing.EvidenceCoverage, &created,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read J3b observation idempotency key: %w", err)
	}
	existing.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return false, fmt.Errorf("parse J3b observation created_at: %w", err)
	}
	if existing.RunID != observation.RunID || existing.SystemAccountID != observation.SystemAccountID || existing.AccountID != observation.AccountID || existing.ProviderCode != observation.ProviderCode || existing.RequestedModel != observation.RequestedModel || existing.MappedUpstreamModel != observation.MappedUpstreamModel || existing.ProbeFamily != observation.ProbeFamily || existing.ObservationStatus != observation.ObservationStatus || existing.IdentityStatus != observation.IdentityStatus || existing.MappingStatus != observation.MappingStatus || existing.ProtocolStatus != observation.ProtocolStatus || existing.EvidenceCoverage != observation.EvidenceCoverage || !existing.CreatedAt.UTC().Equal(observation.CreatedAt.UTC()) {
		return false, fmt.Errorf("J3b observation %s conflicts with existing row", observation.ID)
	}
	return true, nil
}

func evaluationObservationStatus(status string) string {
	switch strings.TrimSpace(status) {
	case "passed", "failed", "warning":
		return "complete"
	default:
		// skipped and unknown statuses are retained as partial evidence. They
		// must never be promoted to a formed quality fact by persistence.
		return "partial"
	}
}

func (s *Runtime) finishFailure(ctx context.Context, runID string, input InputRecord, claim Claim, now time.Time, cause error) (RunResult, error) {
	finishNow := time.Now().UTC()
	if s.Now != nil {
		finishNow = s.Now().UTC()
	}
	message := cause.Error()
	status := RunFailed
	if errors.Is(ctx.Err(), context.Canceled) {
		causeErr := context.Cause(ctx)
		var renewalErr *LeaseRenewalError
		switch {
		case errors.Is(causeErr, ErrLeaseLost):
			status = RunFailed
			message = "J3b model check lease lost"
		case errors.As(causeErr, &renewalErr):
			status = RunFailed
			message = renewalErr.Error()
		default:
			status = RunCanceled
			message = "J3b model check canceled without quality evidence"
		}
	}
	payload, _ := json.Marshal(map[string]any{"success": false, "error": message})
	item := ItemRecord{ID: runID + "-item-0001", RunID: runID, ItemKey: "target.execution", ItemType: "execution", Status: ItemFailed, Score: 0, MaxScore: 100, EvidenceSummary: fmt.Sprintf(`{"message":%q}`, message), ErrorMessage: message}
	finalizeCtx, cancel := context.WithTimeout(context.Background(), s.finalizeWriteBudget())
	defer cancel()
	if err := s.Store.CommitOutcome(finalizeCtx, Outcome{OutcomeID: claim.OutcomeID, InputID: input.InputID, InputDigest: input.InputDigest, ObservedAt: finishNow, StoredAt: finishNow, Payload: payload}, claim, finishNow); err != nil {
		if errors.Is(err, ErrStaleFence) {
			// S-H1：租约已失效或被接管方重写——该 run 的终态归接管方负责，
			// 本进程不强写（强写会与接管方的终态 CAS 竞争），记录后原样返回；
			// 若无人接管，run 留待周期 sweep 回收。
			slog.Warn("J3b run finish aborted: claim fence is stale, ownership moved on", "runId", runID, "err", err)
			return RunResult{}, err
		}
		// 提交失败时 run 仍停留 running：按 running CAS 就地补终态；补写
		// 失败保留原始提交错误（周期 sweep 兜底）。兜底写使用新的后台超时
		// 上下文：CommitOutcome 失败可能正是 finalize 预算耗尽所致。
		if markErr := s.Store.markRunFailedTerminalRecovery(runID, "model_check_execution_failed", message, finishNow); markErr != nil {
			return RunResult{}, fmt.Errorf("%w; mark J3b run failed: %v", err, markErr)
		}
		// 终态已就地落库：错误同时保留根因与落盘错误，不丢任一侧诊断信息；
		// RunResult 保持错误臂空值约定。根因只以文本拼入（不参与 error 链）：
		// 若根因是 *RequestError，HTTP 层 errors.As 会把这里真实发生的存储
		// 故障渲染成 4xx/503，掩盖 500。
		return RunResult{}, terminalFailureError(cause, err)
	}
	zeroDuration := int64(0)
	if err := s.Store.ProjectOutcome(finalizeCtx, OutcomeProjection{RunID: runID, Status: status, Level: "unavailable", Score: 0, MaxScore: 100, Message: message, FinishedAt: finishNow, DurationMS: &zeroDuration, ErrorCode: "model_check_execution_failed", ErrorMessage: message, Items: []ItemRecord{item}, ResultSummary: payload, QualityDecision: []byte(`{}`)}); err != nil {
		// S-H1：失败 outcome 已提交、run 投影失败——按 running CAS 就地补
		// 终态，避免 run 与已落库 outcome 状态分叉为永久僵尸；错误处理同上。
		if markErr := s.Store.markRunFailedTerminalRecovery(runID, "model_check_execution_failed", message, finishNow); markErr != nil {
			return RunResult{}, fmt.Errorf("%w; mark J3b run failed: %v", err, markErr)
		}
		return RunResult{}, terminalFailureError(cause, err)
	}
	_ = s.Store.ReleaseClaim(finalizeCtx, claim, finishNow)
	return RunResult{RunID: runID, Status: string(status), Data: map[string]any{"message": message}}, cause
}

// finalizeWriteTimeout bounds the normal finalize writes (CommitOutcome,
// ProjectOutcome, ProjectTrust, Project). A deadline here is expected to be
// retried through the terminal fallbacks below rather than reported as a
// persistent running run.
const finalizeWriteTimeout = 10 * time.Second

// recoveryWriteTimeout bounds terminal fallback writes. It is deliberately
// independent from finalizeWriteTimeout: the fallback runs precisely when the
// finalize budget may already be exhausted.
const recoveryWriteTimeout = 10 * time.Second

// heartbeatTouchTimeout bounds the run-row touch issued alongside a successful
// lease renewal.
const heartbeatTouchTimeout = 5 * time.Second

// recoveryWriteContext returns a fresh background context for terminal
// fallback writes (MarkRunFailedTerminal / MarkHealthSync). These writes must
// never reuse the finalize context: ProjectOutcome/ProjectTrust may have
// consumed its whole budget, and an expired context would make the fallback
// fail and leave the run running until the periodic sweep.
func recoveryWriteContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), recoveryWriteTimeout)
}

// finalizeWriteBudget returns the finalize-phase wall-clock budget. Production
// always uses finalizeWriteTimeout; tests may shorten it through the private
// finalizeTimeout field to make the exhausted-deadline arms deterministic.
func (s *Runtime) finalizeWriteBudget() time.Duration {
	if s != nil && s.finalizeTimeout > 0 {
		return s.finalizeTimeout
	}
	return finalizeWriteTimeout
}

// touchRunHeartbeat advances the run row's updated_at after a successful lease
// renewal. RenewClaim only moves model_check_execution_claims.updated_at while
// the stale-run sweep thresholds on model_check_runs.updated_at; without this
// write a legitimate long manual run (no wall-clock budget) would be reaped
// even though its lease is alive. Failure is best-effort: the sweep threshold
// keeps headroom for a missed tick and a lost claim still aborts the probe.
func (s *Runtime) touchRunHeartbeat(runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), heartbeatTouchTimeout)
	defer cancel()
	if err := s.Store.TouchRun(ctx, runID, time.Now().UTC()); err != nil {
		slog.Warn("J3b run heartbeat touch failed", "runId", runID, "err", err)
	}
}

// terminalFailureError combines the original run cause with the durable
// terminal-write failure without exposing the cause's typed identity. The
// write that actually failed here is a storage failure and must reach the HTTP
// layer as 500; wrapping the cause would let errors.As match its
// *RequestError and render a 4xx/503 instead.
func terminalFailureError(cause, failure error) error {
	if cause == nil {
		return failure
	}
	return fmt.Errorf("%v; %w", cause, failure)
}

func ownerOrDefault(owner string) string {
	if strings.TrimSpace(owner) == "" {
		return "gateway"
	}
	return owner
}

func targetOwnerOrDefault(owner, fallback string) string {
	if strings.TrimSpace(owner) != "" {
		return strings.TrimSpace(owner)
	}
	return strings.TrimSpace(fallback)
}

func newID(prefix string) string {
	// 随机段收敛到 shared/platform/idgen（格式不变：<prefix>-<24hex>）。
	return prefix + "-" + idgen.RandomHex(12)
}

func endpointFingerprint(endpoint string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(endpoint)))
	return hex.EncodeToString(sum[:])
}
