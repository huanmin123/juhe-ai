package modelcheckprobe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

// protocolBasicOutputTokens 是 protocol_basic 家族（基础 + 流式 + 可信对比
// 首探针）的统一输出预算（信封统一设计 §4.3 / BUG-0308）：旧值 16 低于
// 真实中转普遍实施的输出最低值（2026-10-11 生产实证 min 100 直接 400，
// 模型检测整轮误判"不可检测"），且对思考模型会耗尽预算输出为空。预算是
// 上限不是计费值；其余探针族的语义预算按设计 §4.4 原样保留。
const protocolBasicOutputTokens = upstreamenvelope.DefaultProbeOutputTokens

// Suite runs the ordered credential-free universal probes. It stops only after
// a core-protocol request failure so that partial evidence is explicit; a
// complete HTTP 200 that fails the basic content gate keeps executing the
// downstream auxiliary families and the configured question bank so hard
// anomalies (context tampering / sampling) stay observable (设计 §5.2).
type Suite struct {
	// Prefix scopes durable item keys (for example target.* or
	// trusted_comparison.*). Empty preserves the package's legacy unscoped keys.
	Prefix       string
	Endpoint     string
	ProviderCode string
	// envelope authentication.
	// ProviderProtocolProfileID is the immutable Business profile identity.
	// Trusted comparisons must use the exact same provider profile as target.
	ProviderProtocolProfileID string
	Headers                   http.Header
	Client                    *http.Client
	Model                     string
	// RequestModel is the public model selected before a configured upstream
	// mapping. It is intentionally distinct from Model, which is the exact
	// upstream model placed in a probe payload.
	RequestModel        string
	ModelMappingApplied bool
	Profile             string
	Protocol            modelcheckprotocol.Protocol
	UpstreamProtocol    modelcheckprotocol.Protocol
	Stream              bool
	// EndpointMode is preferred over Stream when supplied. Supported modes are
	// checked before any request is built, preserving Business fail-closed
	// endpoint capability semantics.
	EndpointMode           string
	UpstreamEndpointMode   string
	SupportedEndpointModes []string
	// SupportedModels restricts family-wide diagnostic requests to models the
	// resolved physical account explicitly permits. Empty means unrestricted.
	SupportedModels []string
	// Comparison is an independently resolved, in-process trusted target.
	// Quick and full profiles both support trusted comparison; callers must not
	// provide a client that proxies through another service.
	Comparison *Suite
	Dispatcher DispatcherPort
	Capability keymodelruntime.Capability
	// Retry carries the shared phase policy for every probe family, including
	// the question-bank answer and judge hops. Production owners must set a
	// valid Policy; a zero Retry keeps the legacy single-attempt behaviour for
	// direct unit tests only.
	Retry RetryOptions
	// QuizRequested marks that the owner resolved a custom quiz configuration.
	// It stays true even when every configured id was filtered out, so the
	// family still emits its "quiz_questions_unavailable" skipped item.
	QuizRequested bool
	// QuizQuestions carries the approved bank questions resolved by the owner
	// layer. Only the top-level suite (empty Prefix) may run the quiz family;
	// trusted-comparison nested suites never see quiz requests.
	QuizQuestions []QuizQuestion
	// TimeoutPenalty 是超时处罚开关（RunRequest.TimeoutPenaltyEnabled 的探针
	// 层传递字段）：true 时题库超时终态题按失败计入质量分、核心协议超时终态
	// 证据成为不可用例外资格输入（IsCoreProtocolTimeoutPenaltyEvidence）。
	// false（默认）时维持全部不处罚口径。可信对照嵌套套件无需设置：其项全部
	// 带 trusted_comparison 前缀，本就被超时口径排除。
	TimeoutPenalty bool
	// probeCapture collects this round's per-probe executed outcomes (behavior
	// probes and the identity anchor) for the sampling family's paired
	// McNemar test. It never leaves the in-memory run.
	probeCapture *probeCapture
	// anchorProbe carries this suite's executed identity anchor. The trusted
	// comparison suite reuses the target's anchor question (same parameters) so
	// the sampling family's paired McNemar test compares both accounts on the
	// same question instead of mixing in per-question difficulty noise.
	anchorProbe *IdentityAnchorProbe
	// OnProbeStarted 在每个带 ItemKey 标签的真实探针请求发出前回调。回调在
	// 探针执行 goroutine 上同步触发；nil 时零行为变化。
	OnProbeStarted func(ProbeHook)
	// OnProbeCompleted 在同一探针请求拿到最终 Result 后回调；传输层返回
	// error 时不回调（运行即将整体失败，不虚构完成事件）。nil 时零行为变化。
	OnProbeCompleted func(ProbeHook)
}

// ProbeHook 是逐探针回调载荷，字段与前端 probe_started / probe_completed
// 进度事件契约（frontend/src/types/domain/model-checks.ts）对齐。started 只
// 填请求侧字段（ItemKey/Method/Path/ExpectedModel/RequestModel/UpstreamModel/
// ModelMappingApplied）；completed 在此之上追加结果侧字段。事件只来自真实
// 请求，执行路径不合成探针事件。
type ProbeHook struct {
	ItemKey             string
	Method              string
	Path                string
	ExpectedModel       string
	RequestModel        string
	UpstreamModel       string
	ModelMappingApplied bool
	StatusCode          int
	Success             bool
	DurationMS          int64
	ResponseModel       string
	OutputPreview       string
}

func RunSuite(ctx context.Context, input Suite, timeout time.Duration) ([]Evaluation, error) {
	_, stream, err := input.probeMode()
	if err != nil {
		return nil, err
	}
	if input.UpstreamProtocol == "" {
		input.UpstreamProtocol = input.Protocol
	}
	upstreamMode := strings.TrimSpace(input.UpstreamEndpointMode)
	if upstreamMode == "" {
		upstreamMode = modelcheckprotocol.EndpointModeForProtocol(input.UpstreamProtocol, stream)
	}
	results := make([]Result, 0, 4)
	basic, err := input.tunedBasic(input.Model, "Reply with exactly: "+ProtocolBasicExpectedOutput, upstreamMode, stream, protocolBasicOutputTokens, 0)
	if err != nil {
		return nil, err
	}
	basic.ItemKey = "protocol_basic"
	basicResult, executeErr := input.execute(ctx, basic, timeout)
	if executeErr != nil {
		return nil, executeErr
	}
	results = append(results, basicResult)
	items := make([]Evaluation, 0, 10)
	items = append(items, scopeEvaluation(input.Prefix, EvaluateBasic(basicResult, input.Model)))
	// 核心协议请求失败（非 200、200 不完整/超限/模型不可用、terminal 等）：
	// 终止后续探针并补 usage 证据，整轮 unavailable 由 summary 判定。完整 200
	// 的内容/解析门失败（failed 无 modelMismatch 或 warning）不终止——继续
	// 执行下游通用探针与已配置题库以捕获硬异常（设计 §5.2：coreSuccess 截断
	// 取消）。
	if coreProbeTransportUnavailable(basicResult, input.Model) {
		return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
	}
	if stream {
		streamRequest, streamErr := input.tunedBasic(input.Model, "Reply with exactly: "+ProtocolStreamExpectedOutput, upstreamMode, true, protocolBasicOutputTokens, 0)
		if streamErr != nil {
			return nil, streamErr
		}
		streamRequest.ItemKey = "protocol_stream"
		streamResult, streamExecuteErr := input.execute(ctx, streamRequest, timeout)
		if streamExecuteErr != nil {
			return nil, streamExecuteErr
		}
		results = append(results, streamResult)
		items = append(items, scopeEvaluation(input.Prefix, EvaluateProtocolStream(streamResult, input.Model, input.UpstreamProtocol)))
		if coreProbeTransportUnavailable(streamResult, input.Model) {
			return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
		}
	}
	// §16 身份与篡改探针组：quick 与 full 都在核心协议门之后执行（核心请求
	// 失败截断语义不变；空 Profile 不执行）。终局请求失败按家族约定截断整轮。
	var identityAnchor IdentityAnchorProbe
	if input.Profile == "quick" || input.Profile == "full" {
		if input.probeCapture == nil {
			input.probeCapture = newProbeCapture()
		}
		identityItems, anchor, identityTerminal, identityErr := RunIdentityFamily(ctx, input, timeout)
		if identityErr != nil {
			return nil, identityErr
		}
		for _, item := range identityItems {
			items = append(items, scopeEvaluation(input.Prefix, item))
		}
		if identityTerminal {
			return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
		}
		identityAnchor = anchor
		// 记录本轮锚点题：可信对照套件复用它（同题同参数），供 §17 配对检验。
		input.anchorProbe = &anchor
	}
	if input.Profile == "quick" {
		if input.Comparison != nil {
			comparison, comparisonErr := runQuickTrustedComparison(ctx, input, items, timeout)
			if comparisonErr != nil {
				return nil, comparisonErr
			}
			items = append(items, comparison...)
		}
		items = append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results)))
		if input.Prefix == "" && input.QuizRequested {
			quizItems, quizErr := RunQuizFamily(ctx, input, timeout)
			if quizErr != nil {
				return nil, quizErr
			}
			items = append(items, quizItems...)
		}
		return items, nil
	}
	if input.Profile == "full" {
		behaviorRun, behaviorTerminal := input.familyRunner(timeout)
		if capture := input.probeCapture; capture != nil {
			// §17 paired_divergence 需要本轮行为题的逐题对错格局；包装家族
			// runner 记录每次行为题请求的 executed 结果（不改判分）。
			innerRun := behaviorRun
			behaviorRun = func(runCtx context.Context, request Request) (Result, error) {
				result, runErr := innerRun(runCtx, request)
				if runErr == nil {
					capture.recordBehaviorSample(input.Prefix, request, result)
				}
				return result, runErr
			}
		}
		behavior, behaviorErr := RunBehavior(ctx, input.UpstreamProtocol, input.Model, behaviorRun, upstreamMode)
		if behaviorErr != nil {
			return nil, behaviorErr
		}
		if behaviorTerminal() {
			behavior = terminalFamilyEvaluation(behavior)
		}
		items = append(items, scopeEvaluation(input.Prefix, behavior))
		if behaviorTerminal() {
			return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
		}
		stabilityResults := make([]Result, 0, 3)
		for round := 0; round < 3; round++ {
			stability, stabilityErr := input.tunedBasic(input.Model, "Reply with exactly one uppercase word: VECTOR", upstreamMode, stream, 16, 0)
			if stabilityErr != nil {
				return nil, stabilityErr
			}
			stability.ItemKey = "stability"
			result, executeErr := input.execute(ctx, stability, timeout)
			if executeErr != nil {
				return nil, executeErr
			}
			stabilityResults = append(stabilityResults, result)
			if isTerminalProbeFailure(result) {
				break
			}
		}
		stabilityEvaluation := EvaluateStability(stabilityResults, input.Model)
		stabilityTerminal := len(stabilityResults) > 0 && isTerminalProbeFailure(stabilityResults[len(stabilityResults)-1])
		if stabilityTerminal {
			stabilityEvaluation = terminalFamilyEvaluation(stabilityEvaluation)
		}
		items = append(items, scopeEvaluation(input.Prefix, stabilityEvaluation))
		if stabilityTerminal {
			return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
		}
		if input.Comparison == nil {
			items = append(items, scopeEvaluation(input.Prefix, Evaluation{Kind: "distribution", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "reason": "trusted_comparison_not_attached"}}))
		} else {
			comparison, comparisonErr := RunTrustedComparison(ctx, input, *input.Comparison, timeout)
			if comparisonErr != nil {
				return nil, comparisonErr
			}
			for _, item := range comparison {
				items = append(items, scopeEvaluation(input.Prefix, item))
			}
		}
		// §17 采样统计族：full 在既有家族之后追加。嵌套可信对照套件自身
		// 不执行本族（预算契约：有对照翻倍而非四倍），由构造性 scope 跳过；
		// 对照模型不可用时不再消耗采样请求，直接落跳过证据。
		if strings.TrimSpace(input.Prefix) == "trusted_comparison" {
			items = append(items, scopeEvaluation(input.Prefix, Evaluation{Kind: "sampling_statistics", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "notApplicable": true, "reason": "trusted_comparison_not_attached"}}))
		} else if comparisonSamplingBlocked(items) {
			items = append(items, scopeEvaluation(input.Prefix, SamplingComparisonUnavailableSkip(input.Comparison.Model)))
		} else {
			sampling, samplingTerminal, samplingErr := RunSamplingStatistics(ctx, input, timeout, identityAnchor)
			if samplingErr != nil {
				return nil, samplingErr
			}
			items = append(items, scopeEvaluation(input.Prefix, sampling))
			if samplingTerminal {
				return append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results))), nil
			}
		}
	}
	items = append(items, scopeEvaluation(input.Prefix, EvaluateUsage(results)))
	if input.Prefix == "" && input.QuizRequested {
		quizItems, quizErr := RunQuizFamily(ctx, input, timeout)
		if quizErr != nil {
			return nil, quizErr
		}
		items = append(items, quizItems...)
	}
	return items, nil
}

// coreProbeTransportUnavailable 判定核心协议探针结果是否属于请求失败（设计
// §5.2：非 200、200 不完整/超限/模型不可用、terminal 等请求未成功）。与
// requestFailureEvaluation 的 skipped 分支同口径；完整读取的 HTTP 200 质量
// 失败（内容/解析门失败）不在此列，不终止后续探针。
func coreProbeTransportUnavailable(result Result, expectedModel string) bool {
	if result.Success {
		return false
	}
	return result.Terminal || result.Incomplete || result.HTTPStatus != http.StatusOK ||
		isResponseLimitFailure(result) || IsModelUnavailable(result, expectedModel)
}

// runQuickTrustedComparison mirrors the quick trusted path: the trusted
// account forms its own quick core suite, then the two independently resolved
// suites are reduced to one bounded comparison item. Quick does not run the
// full distribution family, so the aggregate is deliberately based on the
// quick core evidence only.
func runQuickTrustedComparison(ctx context.Context, target Suite, targetItems []Evaluation, timeout time.Duration) ([]Evaluation, error) {
	if target.Comparison == nil {
		return nil, errors.New("J3b quick trusted comparison is missing comparison suite")
	}
	comparison := *target.Comparison
	comparison.Profile = "quick"
	comparison.Comparison = nil
	comparison.Prefix = "trusted_comparison"
	comparisonItems, err := RunSuite(ctx, comparison, timeout)
	if err != nil {
		return nil, err
	}
	aggregate := buildQuickTrustedComparison(targetItems, comparisonItems)
	return append(comparisonItems, aggregate), nil
}

// quickTrustedComparisonAggregateKind 是 quick 可信对比唯一聚合项 kind。它是
// 目标侧 comparison 家族结果（summary 的必需辅助判定按此 exact kind 识别），
// 但前缀使它不进入硬异常/题库聚合等目标侧扫描。
const quickTrustedComparisonAggregateKind = "trusted_comparison.comparison"

// buildQuickTrustedComparison reduces the target and trusted comparison quick
// suites to one aggregate item (kind trusted_comparison.comparison). It is
// auxiliary evidence only: no scores, no contribution to the quiz-based
// quality score, and never a target-side hard-anomaly input.
func buildQuickTrustedComparison(targetItems, comparisonItems []Evaluation) Evaluation {
	targetBasic := findSuiteEvaluation(targetItems, "protocol_basic")
	comparisonBasic := findSuiteEvaluation(comparisonItems, "protocol_basic")
	targetBasicMismatch := evaluationBool(targetBasic, "modelMismatch")
	comparisonBasicMismatch := evaluationBool(comparisonBasic, "modelMismatch")
	targetBasicSuccess := evaluationSuccess(targetBasic)
	comparisonBasicSuccess := evaluationSuccess(comparisonBasic)
	requestFailure := targetBasic == nil || comparisonBasic == nil ||
		evaluationBool(targetBasic, "requestFailure") || evaluationBool(comparisonBasic, "requestFailure")
	evidence := map[string]any{
		"targetBasicModelMismatch": targetBasicMismatch, "comparisonBasicModelMismatch": comparisonBasicMismatch,
		"targetBasicSuccess": targetBasicSuccess, "comparisonBasicSuccess": comparisonBasicSuccess,
	}
	if targetBasic != nil {
		evidence["targetBasicStatus"] = targetBasic.Status
	}
	if comparisonBasic != nil {
		evidence["comparisonBasicStatus"] = comparisonBasic.Status
	}
	if requestFailure {
		evidence["message"] = "可信对比核心探针请求失败，未形成可比模型证据"
		evidence["requestFailure"] = true
		evidence["excludedFromScoring"] = true
		return Evaluation{Kind: quickTrustedComparisonAggregateKind, Status: "skipped", Evidence: evidence}
	}
	targetOK := targetBasicSuccess && targetBasic.Status == "passed" && !targetBasicMismatch
	comparisonOK := comparisonBasicSuccess && comparisonBasic.Status == "passed" && !comparisonBasicMismatch
	status := "failed"
	if targetBasicMismatch || comparisonBasicMismatch {
		status = "failed"
	} else if targetOK && comparisonOK {
		status = "passed"
	} else if comparisonOK {
		status = "warning"
	}
	switch {
	case comparisonBasicMismatch:
		evidence["message"] = "可信对比账户基础探针返回模型不匹配，不能作为可信对比基准"
	case targetBasicMismatch:
		evidence["message"] = "目标账户基础探针返回模型不匹配，可信对比未形成完整可比结果"
	case targetOK && comparisonOK:
		evidence["message"] = "目标链路和可信对比链路均完成核心探针"
	default:
		evidence["message"] = "可信对比未形成完整可比结果"
	}
	return Evaluation{Kind: quickTrustedComparisonAggregateKind, Status: status, Evidence: evidence}
}

func findSuiteEvaluation(items []Evaluation, kind string) *Evaluation {
	for index := range items {
		if unscopedKind(items[index].Kind) == kind {
			return &items[index]
		}
	}
	return nil
}

func evaluationSuccess(item *Evaluation) bool {
	return item != nil && evidenceBool(item.Evidence, "success")
}

func evaluationBool(item *Evaluation, key string) bool {
	return item != nil && evidenceBool(item.Evidence, key)
}

func (s Suite) execute(ctx context.Context, request Request, timeout time.Duration) (Result, error) {
	// Only the suite's primary mapped model may accept the public request model
	// as a valid upstream echo. Auxiliary cross-model probes use their paired
	// model directly and must retain strict matching for that paired request.
	if request.ExpectedModel == s.Model && strings.TrimSpace(s.RequestModel) != "" {
		request.RequestModel = s.RequestModel
		request.ModelMappingApplied = s.ModelMappingApplied
	}
	_, stream, err := s.probeMode()
	if err != nil {
		return Result{}, err
	}
	options := s.options(s.Endpoint, s.Headers, timeout)
	options.Client = s.Client
	options.Stream = stream
	itemKey := scopedItemKey(s.Prefix, request.ItemKey)
	hooksEnabled := itemKey != "" && (s.OnProbeStarted != nil || s.OnProbeCompleted != nil)
	var hook ProbeHook
	if hooksEnabled {
		hook = ProbeHook{ItemKey: itemKey, Method: http.MethodPost, Path: request.Path, ExpectedModel: request.ExpectedModel, RequestModel: request.RequestModel, UpstreamModel: s.Model, ModelMappingApplied: request.ModelMappingApplied}
		if s.OnProbeStarted != nil {
			s.OnProbeStarted(hook)
		}
	}
	result, err := ExecuteWithRetry(ctx, request, options, s.Retry)
	if hooksEnabled && s.OnProbeCompleted != nil && err == nil {
		hook.StatusCode = result.HTTPStatus
		hook.Success = result.Success
		hook.DurationMS = result.Duration.Milliseconds()
		hook.ResponseModel = result.ObservedModel
		hook.OutputPreview = probeOutputPreview(result.Output)
		s.OnProbeCompleted(hook)
	}
	return result, err
}

// scopedItemKey mirrors scopeEvaluation for probe labels: a non-empty suite
// prefix scopes the tag so trusted-comparison probes stay attributable, and an
// already-scoped tag is kept verbatim.
func scopedItemKey(prefix, itemKey string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || strings.Contains(itemKey, ".") {
		return itemKey
	}
	return prefix + "." + itemKey
}

// probeOutputPreview bounds the observed completion to a terminal-friendly
// prefix. The output is provider completion text only; probe evidence never
// carries credentials or raw headers.
func probeOutputPreview(output string) string {
	trimmed := strings.TrimSpace(output)
	runes := []rune(trimmed)
	if len(runes) > 120 {
		return string(runes[:120])
	}
	return trimmed
}

// familyRunner prevents a family helper that has no terminal-aware callback
// of its own from issuing requests after the retry boundary. The helper may
// still finish its in-memory aggregation with the terminal result, but the
// upstream is never contacted again.
func (s Suite) familyRunner(timeout time.Duration) (func(context.Context, Request) (Result, error), func() bool) {
	return s.familyRunnerWith(timeout, s.execute)
}

// familyRunnerWith is the terminal-aware runner shared by the core probe
// families and the question-bank hops. isTerminalProbeFailure reads the
// Terminal flag first, so a single phase-budget timeout also stops the family.
func (s Suite) familyRunnerWith(timeout time.Duration, execute func(context.Context, Request, time.Duration) (Result, error)) (func(context.Context, Request) (Result, error), func() bool) {
	var terminal *Result
	run := func(ctx context.Context, request Request) (Result, error) {
		if terminal != nil {
			return *terminal, nil
		}
		result, err := execute(ctx, request, timeout)
		if err == nil && isTerminalProbeFailure(result) {
			copy := result
			terminal = &copy
		}
		return result, err
	}
	return run, func() bool { return terminal != nil }
}

func terminalFamilyEvaluation(item Evaluation) Evaluation {
	evidence := make(map[string]any, len(item.Evidence)+3)
	for key, value := range item.Evidence {
		evidence[key] = value
	}
	evidence["requestFailure"] = true
	evidence["evidenceInsufficient"] = true
	evidence["excludedFromScoring"] = true
	evidence["terminalFailure"] = true
	if item.Status == "passed" {
		// A partial family must never look complete merely because the probes
		// that preceded the terminal failure happened to pass.
		item.Status = "warning"
	}
	item.Evidence = evidence
	return item
}

func (s Suite) probeMode() (string, bool, error) {
	mode := strings.TrimSpace(s.EndpointMode)
	if mode == "" {
		mode = modelcheckprotocol.EndpointModeForProtocol(s.Protocol, s.Stream)
		if mode == "" {
			return "", false, nil
		}
	}
	if !modelcheckprotocol.EndpointModeMatchesProtocol(s.Protocol, mode) {
		return "", false, fmt.Errorf("J3b suite endpoint mode %q does not match protocol %q", mode, s.Protocol)
	}
	if len(s.SupportedEndpointModes) > 0 {
		found := false
		for _, candidate := range s.SupportedEndpointModes {
			if strings.TrimSpace(candidate) == mode {
				found = true
				break
			}
		}
		if !found {
			return "", false, fmt.Errorf("J3b suite endpoint mode %q is not enabled by account", mode)
		}
	}
	return mode, modelcheckprotocol.EndpointModeIsStreaming(mode), nil
}

func (s Suite) buildBasic(model, prompt, mode string, stream bool) (Request, error) {
	protocol := s.UpstreamProtocol
	if protocol == "" {
		protocol = s.Protocol
	}
	if mode != "" {
		return BuildBasicForEndpointMode(protocol, model, prompt, mode)
	}
	return BuildBasic(protocol, model, prompt, stream)
}

// tunedBasic builds the basic request shape with the shared per-probe output
// budget and optional sampling temperature.
func (s Suite) tunedBasic(model, prompt, mode string, stream bool, maxOutputTokens int, temperature float64) (Request, error) {
	protocol := s.UpstreamProtocol
	if protocol == "" {
		protocol = s.Protocol
	}
	return buildBasicWithTunings(protocol, model, prompt, mode, stream, maxOutputTokens, temperature)
}

func (s Suite) options(endpoint string, headers http.Header, timeout time.Duration) Options {
	return Options{
		Endpoint: endpoint, Headers: headers, Client: s.Client, Timeout: timeout,
		Dispatcher: s.Dispatcher, Capability: s.Capability,
		ProtocolProfileID: s.ProviderProtocolProfileID,
	}
}

func scopeEvaluation(prefix string, item Evaluation) Evaluation {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || strings.Contains(item.Kind, ".") {
		return item
	}
	item.Kind = prefix + "." + item.Kind
	return item
}

// RunTrustedComparison directly executes the bounded distribution and model
// identity probes against the target and its independently resolved trusted
// comparison account. Only evaluated summaries are returned; provider output
// is not retained. The returned items are auxiliary evidence: they never enter
// the quiz-based quality score and never form a target-side hard anomaly.
func RunTrustedComparison(ctx context.Context, target, comparison Suite, timeout time.Duration) ([]Evaluation, error) {
	if target.Endpoint == "" || target.Model == "" || target.Protocol == "" || comparison.Endpoint == "" || comparison.Model == "" || comparison.Protocol == "" {
		return nil, fmt.Errorf("J3b trusted comparison target is incomplete")
	}
	// 可比约束（设计 §4.1）：同连接 driver、同连接 preset 身份
	// （provider_protocol_profile_id）、同检测协议、同目标模型。无任何
	// 供应商目录/模型清单校验；端点 URL 不作为身份。
	targetDriver := modelcheckprotocol.NormalizeToken(target.ProviderCode)
	comparisonDriver := modelcheckprotocol.NormalizeToken(comparison.ProviderCode)
	if targetDriver == "" || comparisonDriver == "" || targetDriver != comparisonDriver {
		return nil, fmt.Errorf("J3b trusted comparison connection driver is incompatible")
	}
	targetProtocol := modelcheckprotocol.NormalizeToken(string(target.Protocol))
	comparisonProtocol := modelcheckprotocol.NormalizeToken(string(comparison.Protocol))
	if targetProtocol == "" || comparisonProtocol == "" || targetProtocol != comparisonProtocol {
		return nil, fmt.Errorf("J3b trusted comparison protocol is incompatible")
	}
	targetProfile := modelcheckprotocol.NormalizeToken(target.ProviderProtocolProfileID)
	comparisonProfile := modelcheckprotocol.NormalizeToken(comparison.ProviderProtocolProfileID)
	if targetProfile == "" || comparisonProfile == "" || targetProfile != comparisonProfile {
		return nil, fmt.Errorf("J3b trusted comparison provider protocol profile is incompatible")
	}
	if modelcheckprotocol.NormalizeToken(target.Model) != modelcheckprotocol.NormalizeToken(comparison.Model) {
		return nil, fmt.Errorf("J3b trusted comparison target model is incompatible")
	}
	targetMode, targetStream, err := target.probeMode()
	if err != nil {
		return nil, err
	}
	comparisonMode, comparisonStream, err := comparison.probeMode()
	if err != nil {
		return nil, err
	}
	comparisonItems := []Evaluation(nil)
	if target.Profile == "full" {
		// The trusted account must form its own full evidence families before
		// cross-account summaries are evaluated. Clear Comparison on the copy so
		// a nested trusted account cannot recurse back into this function.
		comparisonSuite := comparison
		comparisonSuite.Profile = "full"
		comparisonSuite.Comparison = nil
		comparisonSuite.Prefix = "trusted_comparison"
		// The sampling family's paired McNemar test needs the comparison
		// account's own per-probe executed outcomes, so the capture buffer is
		// shared with the target suite for the duration of this run.
		comparisonSuite.probeCapture = target.probeCapture
		// The comparison suite reuses the target's anchor question (same
		// parameters): the paired anchor must be the same question on both
		// sides, or per-question difficulty noise enters the McNemar
		// discordant pairs.
		comparisonSuite.anchorProbe = target.anchorProbe
		var err error
		comparisonItems, err = RunSuite(ctx, comparisonSuite, timeout)
		if err != nil {
			return nil, err
		}
		formed, incomplete, negative := comparisonEvidenceState(comparisonItems)
		if !formed {
			if comparisonCoreModelUnavailable(comparisonItems) {
				return appendComparisonUnavailable(comparisonItems, comparison.Model), nil
			}
			return nil, fmt.Errorf("J3b trusted comparison full suite core evidence is incomplete")
		}
		if incomplete || negative {
			comparisonEvidence := Evaluation{Kind: "comparison_evidence", Status: "warning", Evidence: map[string]any{"evidenceInsufficient": incomplete, "negativeEvidence": negative, "excludedFromScoring": true}}
			comparisonItems = append(comparisonItems, comparisonEvidence)
		}
	}
	targetModel := target.Model
	comparisonModel := comparison.Model
	// Keep ownership explicit. Endpoint URLs are not identities: two resolved
	// accounts may intentionally share an endpoint while using different
	// credentials, proxy clients, or dispatch capabilities.
	execute := func(owner Suite, request Request) (Result, error) {
		return owner.execute(ctx, request, timeout)
	}
	targetBasic, err := target.tunedBasic(targetModel, "Reply with exactly: "+ProtocolBasicExpectedOutput, targetMode, targetStream, protocolBasicOutputTokens, 0)
	if err != nil {
		return nil, err
	}
	targetBasic.ItemKey = "comparison"
	// The paired request is the independent cross-model contract. The
	// comparison suite above already ran its own ordinary basic probe; this
	// request must use the CROSS-MODEL-OK output contract so the comparison item
	// does not silently pass as a generic basic response.
	comparisonBasic, err := comparison.tunedBasic(comparisonModel, "Reply with exactly: CROSS-MODEL-OK", comparisonMode, comparisonStream, protocolBasicOutputTokens, 0)
	if err != nil {
		return nil, err
	}
	// These direct comparison probes run on suites whose Prefix is empty, so
	// they carry the trusted_comparison scope explicitly and stay attributable
	// in the per-probe progress hooks.
	comparisonBasic.ItemKey = "trusted_comparison.comparison"
	targetBasicResult, err := execute(target, targetBasic)
	if err != nil {
		return nil, err
	}
	comparisonBasicResult, err := execute(comparison, comparisonBasic)
	if err != nil {
		return nil, err
	}
	if IsModelUnavailable(comparisonBasicResult, comparisonModel) {
		return appendComparisonUnavailable(comparisonItems, comparisonModel), nil
	}
	pairs := make([]DistributionPair, 0, len(distributionDefinitions))
	for _, definition := range distributionDefinitions {
		// Distribution probes pin temperature 0.2 and a 96-token budget so both
		// accounts sample the same mildly-greedy distribution.
		targetRequest, err := target.tunedBasic(targetModel, definition.Prompt, targetMode, targetStream, 96, 0.2)
		if err != nil {
			return nil, err
		}
		targetRequest.ItemKey = "distribution_similarity"
		comparisonRequest, err := comparison.tunedBasic(comparisonModel, definition.Prompt, comparisonMode, comparisonStream, 96, 0.2)
		if err != nil {
			return nil, err
		}
		comparisonRequest.ItemKey = "trusted_comparison.distribution_similarity"
		targetResult, err := execute(target, targetRequest)
		if err != nil {
			return nil, err
		}
		comparisonResult, err := execute(comparison, comparisonRequest)
		if err != nil {
			return nil, err
		}
		if IsModelUnavailable(comparisonResult, comparisonModel) {
			return appendComparisonUnavailable(comparisonItems, comparisonModel), nil
		}
		pairs = append(pairs, DistributionPair{Definition: definition, Target: targetResult, Comparison: comparisonResult})
	}
	distribution := EvaluateDistribution(pairs)
	crossModel := EvaluateCrossModelPair(targetBasicResult, comparisonBasicResult, targetModel, comparisonModel)
	if evidence := findEvaluation(unscopedEvaluations(comparisonItems), "comparison_evidence"); evidence != nil {
		crossModel.Evidence = mergeEvidence(crossModel.Evidence, evidence.Evidence)
		crossModel.Status = "warning"
	}
	distribution.Kind = "distribution_similarity"
	crossModel.Kind = "comparison"
	comparisonItems = append(comparisonItems, distribution, crossModel)
	return comparisonItems, nil
}

// comparisonSamplingBlocked reports whether the trusted comparison account was
// rejected as model-unavailable by the earlier comparison run; the sampling
// family must not spend interleaved requests on an unavailable comparison.
func comparisonSamplingBlocked(items []Evaluation) bool {
	item := findEvaluation(unscopedEvaluations(items), "comparison")
	return item != nil && evidenceBool(item.Evidence, "modelUnavailable")
}

func comparisonCoreModelUnavailable(items []Evaluation) bool {
	found := false
	for _, item := range items {
		switch unscopedKind(item.Kind) {
		case "protocol_basic", "protocol_stream", "responses_stream":
			found = true
			if !evidenceBool(item.Evidence, "modelUnavailable") {
				return false
			}
		}
	}
	return found
}

func appendComparisonUnavailable(items []Evaluation, model string) []Evaluation {
	evidence := map[string]any{"modelUnavailable": true, "reason": "comparison_model_unavailable", "model": model, "excludedFromScoring": true, "evidenceInsufficient": true}
	return append(items,
		Evaluation{Kind: "comparison_evidence", Status: "skipped", Evidence: mergeEvidence(evidence, map[string]any{"comparisonSkipped": true})},
		Evaluation{Kind: "distribution_similarity", Status: "skipped", Evidence: mergeEvidence(evidence, map[string]any{"requestFailure": true})},
		Evaluation{Kind: "comparison", Status: "skipped", Evidence: evidence},
	)
}

func comparisonEvidenceState(items []Evaluation) (formed, incomplete, negative bool) {
	// 核心可比证据 = protocol_basic + SSE 模式下的流式基础探针（嵌套对照套件
	// 按自身模式执行）。目录时代核心家族已退役，不再要求。
	required := map[string]bool{"protocol_basic": false}
	for _, item := range items {
		switch unscopedKind(item.Kind) {
		case "protocol_stream", "responses_stream":
			// 嵌套对照套件按自身模式执行流式基础探针：实际出现的流式 kind
			// 才是必需项（JSON 模式不产生该项）。
			required[unscopedKind(item.Kind)] = false
		}
	}
	for _, item := range items {
		kind := unscopedKind(item.Kind)
		if _, ok := required[kind]; ok {
			required[kind] = true
			if !evidenceBool(item.Evidence, "success") {
				// A failed core request cannot form a trustworthy comparison. This
				// is deliberately separate from a valid 200 response that fails a
				// semantic constraint; the latter remains durable negative evidence.
				return false, false, false
			}
			if item.Status == "failed" {
				negative = true
			}
			continue
		}
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			// A trusted family that stopped at its retry boundary is incomplete
			// even when earlier requests gave it a warning/partial status. Do not
			// let that partial account form a comparable aggregate.
			//
			// Exception: the nested comparison suite structurally cannot attach
			// its own comparison, so its distribution and sampling families are
			// scope-neutral skips (trusted_comparison_not_attached). Treating
			// those as incomplete would permanently cap the comparison aggregate
			// at warning and make high_confidence unreachable for every trusted
			// full run.
			if kind == "distribution" || kind == "sampling_statistics" {
				reason, _ := item.Evidence["reason"].(string)
				if reason == "trusted_comparison_not_attached" && evidenceBool(item.Evidence, "excludedFromScoring") {
					continue
				}
			}
			if item.Status == "failed" {
				negative = true
			}
			if item.Status == "skipped" || evidenceBool(item.Evidence, "evidenceInsufficient") || evidenceBool(item.Evidence, "requestFailure") || evidenceBool(item.Evidence, "terminalFailure") {
				incomplete = true
			}
		}
	}
	for _, present := range required {
		if !present {
			return false, false, false
		}
	}
	return true, incomplete, negative
}

// comparisonEvidenceFormed is retained as a small fail-closed predicate for
// package tests and callers that only need the core admission decision.
func comparisonEvidenceFormed(items []Evaluation) bool {
	formed, _, _ := comparisonEvidenceState(items)
	return formed
}

func mergeEvidence(left, right map[string]any) map[string]any {
	merged := make(map[string]any, len(left)+len(right))
	for key, value := range left {
		merged[key] = value
	}
	for key, value := range right {
		merged[key] = value
	}
	return merged
}
