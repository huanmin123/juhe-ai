package modelcheckprobe

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

// protocolBasicOutputTokens 是 protocol_basic / protocol_stream 核心探针的
// 统一输出预算（信封统一设计 §4.3 / BUG-0308）：旧值 16 低于真实中转普遍
// 实施的输出最低值（2026-10-11 生产实证 min 100 直接 400，模型检测整轮误判
// "不可检测"），且对思考模型会耗尽预算输出为空。预算是上限不是计费值；其余
// 探针族的语义预算按设计 §4.4 原样保留。
const protocolBasicOutputTokens = upstreamenvelope.DefaultProbeOutputTokens

// modelCheckStageConcurrency 是阶段 2（族间并发）的瞬时并发上限（设计 §4.1
// D8：族间并发、族内串行，瞬时 ≤ 4）。阶段 1 固定 2 并发，天然低于该上限。
const modelCheckStageConcurrency = 4

// Suite runs the ordered credential-free universal probes in three stages
// (设计 §4.1 分阶段并发编排):
//
//	阶段 1（核心门，2 并发）：protocol_basic ∥ protocol_stream；任一请求失败
//	（requestFailure/terminal）→ 不派发阶段 2/3，等级由 summary 照常推导。
//	阶段 2（族间并发、族内串行，瞬时 ≤ 4）：identity_selfreport ∥
//	identity_extraction ∥ identity_anchor ∥ behavior_probe；任一族终态失败 →
//	停止派发未开始的族，已派发项跑完并保留证据，题库（阶段 3）不派发。
//	阶段 3：题库（若配置）。
//
// 项记录按 kind 稳定排序返回，与执行顺序解耦。题库两跳以同协议派生非流式
// （JSON）形态执行，核心/辅助探针固定以派生流式（SSE）形态执行（设计 §4.1/§5.7）。
type Suite struct {
	// Queue sibling requests before starting their timeout budgets. External
	// contention is handled separately by Admit, once per actual attempt.
	Parallel     chan struct{}
	Admit        AttemptAdmission
	Endpoint     string
	ProviderCode string
	// envelope authentication.
	// ProviderProtocolProfileID is the immutable Business profile identity.
	ProviderProtocolProfileID string
	Headers                   http.Header
	Client                    *http.Client
	Model                     string
	// RequestModel is the public model selected before a configured upstream
	// mapping. It is intentionally distinct from Model, which is the exact
	// upstream model placed in a probe payload.
	RequestModel        string
	ModelMappingApplied bool
	Protocol            modelcheckprotocol.Protocol
	UpstreamProtocol    modelcheckprotocol.Protocol
	// EndpointMode 必须是 Protocol 的流式（SSE）基础形态（EndpointModeIsStreaming
	// 为真），非法输入在构造任何请求前直接报错（设计 §4.1）；题库两跳由
	// quizMode() 另行派生同协议的非流式（JSON）形态。
	EndpointMode string
	// UpstreamEndpointMode 基础流式形态：为空时按 UpstreamProtocol 派生流式
	// 形态；非空时必须等于 EndpointMode 的流式形态，否则报错；题库两跳不沿用
	// 该字段，固定按 UpstreamProtocol 派生非流式形态。
	UpstreamEndpointMode   string
	SupportedEndpointModes []string
	// SupportedModels restricts family-wide diagnostic requests to models the
	// resolved physical account explicitly permits. Empty means unrestricted.
	SupportedModels []string
	Dispatcher      DispatcherPort
	Capability      keymodelruntime.Capability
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
	// layer. 题库在阶段 3 最后派发（若配置）。
	QuizQuestions []QuizQuestion
	// OnProbeStarted 在每个带 ItemKey 标签的真实探针请求发出前回调。回调在
	// 探针执行 goroutine 上同步触发，套件以互斥串行化跨探针回调；nil 时零
	// 行为变化。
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
	// 并发探针回调串行化：owner 侧回调（SSE 进度写入）不要求并发安全。
	input.serializeHooks()
	items := make([]Evaluation, 0, 12)
	// ---- 阶段 1（核心门）：protocol_basic ∥ protocol_stream（2 并发）----
	basicRequest, err := input.tunedBasic(input.Model, "Reply with exactly: "+ProtocolBasicExpectedOutput, upstreamMode, stream, protocolBasicOutputTokens, 0)
	if err != nil {
		return nil, err
	}
	basicRequest.ItemKey = "protocol_basic"
	streamRequest, err := input.tunedBasic(input.Model, "Reply with exactly: "+ProtocolStreamExpectedOutput, upstreamMode, true, protocolBasicOutputTokens, 0)
	if err != nil {
		return nil, err
	}
	streamRequest.ItemKey = "protocol_stream"
	type coreOutcome struct {
		itemKey string
		result  Result
		err     error
	}
	coreOutcomes := make(chan coreOutcome, 2)
	runCoreProbe := func(request Request) {
		result, executeErr := input.execute(ctx, request, timeout)
		coreOutcomes <- coreOutcome{itemKey: request.ItemKey, result: result, err: executeErr}
	}
	go runCoreProbe(basicRequest)
	go runCoreProbe(streamRequest)
	var basicOutcome, streamOutcome coreOutcome
	for received := 0; received < 2; received++ {
		outcome := <-coreOutcomes
		if outcome.itemKey == "protocol_basic" {
			basicOutcome = outcome
		} else {
			streamOutcome = outcome
		}
	}
	if basicOutcome.err != nil {
		return nil, basicOutcome.err
	}
	if streamOutcome.err != nil {
		return nil, streamOutcome.err
	}
	items = append(items, EvaluateBasic(basicOutcome.result, input.Model), EvaluateProtocolStream(streamOutcome.result, input.Model, input.UpstreamProtocol))
	// 核心传输不可用（非 200、200 不完整/超限/模型不可用、terminal）：不派发
	// 阶段 2/3，整轮 unavailable 由 summary 判定。完整 200 的内容/解析门失败
	// （failed 无 modelMismatch 或 warning）不终止——继续执行下游探针族以捕获
	// 硬异常（设计 §5.2 coreSuccess 截断取消）。
	coreUnavailable := coreProbeTransportUnavailable(basicOutcome.result, input.Model) ||
		coreProbeTransportUnavailable(streamOutcome.result, input.Model)
	if !coreUnavailable {
		// ---- 阶段 2（族间并发、族内串行，瞬时 ≤ 4）----
		familyItems, familyErr := input.runAuxiliaryFamilies(ctx, upstreamMode, timeout)
		if familyErr != nil {
			return nil, familyErr
		}
		items = append(items, familyItems...)
		// 任一辅助族终态失败 → 题库（阶段 3）不派发（runAuxiliaryFamilies 以
		// 终态证据标记 terminalFailure，summary 据此置 modelCheckUnverified）。
		if !input.auxiliaryFamiliesTerminal(familyItems) && input.QuizRequested {
			// ---- 阶段 3：题库（若配置，两跳串行）----
			quizItems, quizErr := RunQuizFamily(ctx, input, timeout)
			if quizErr != nil {
				return nil, quizErr
			}
			items = append(items, quizItems...)
		}
	}
	// 项记录按 kind 稳定排序落库，与执行顺序解耦（设计 §4.1）。
	sort.SliceStable(items, func(left, right int) bool { return items[left].Kind < items[right].Kind })
	return items, nil
}

// runAuxiliaryFamilies 以族间并发（瞬时 ≤ 4）执行身份三族与行为族；族内按
// 既有 familyRunner 语义串行。任一族终态失败置 abort：未开始的族不再派发，
// 已派发族跑完并保留证据；abort 后整轮由调用方跳过题库。
func (s Suite) runAuxiliaryFamilies(ctx context.Context, upstreamMode string, timeout time.Duration) ([]Evaluation, error) {
	type familySpec struct {
		run func(context.Context) ([]Evaluation, bool, error)
	}
	type familyOutcome struct {
		items    []Evaluation
		terminal bool
		err      error
	}
	families := []familySpec{
		{run: func(familyCtx context.Context) ([]Evaluation, bool, error) {
			return runIdentitySelfReportFamily(familyCtx, s, timeout)
		}},
		{run: func(familyCtx context.Context) ([]Evaluation, bool, error) {
			return runIdentityExtractionFamily(familyCtx, s, timeout)
		}},
		{run: func(familyCtx context.Context) ([]Evaluation, bool, error) {
			return runIdentityAnchorFamily(familyCtx, s, timeout)
		}},
		{run: func(familyCtx context.Context) ([]Evaluation, bool, error) {
			return runBehaviorFamily(familyCtx, s, timeout, upstreamMode)
		}},
	}
	var abort atomic.Bool
	semaphore := make(chan struct{}, modelCheckStageConcurrency)
	var wg sync.WaitGroup
	outcomes := make([]familyOutcome, len(families))
	for index, family := range families {
		wg.Add(1)
		go func(slot int, spec familySpec) {
			defer wg.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			if abort.Load() {
				// 终态失败后停止派发未开始的族（已派发族不受影响，跑完留证）。
				return
			}
			items, terminal, familyErr := spec.run(ctx)
			outcomes[slot] = familyOutcome{items: items, terminal: terminal, err: familyErr}
			if terminal || familyErr != nil {
				abort.Store(true)
			}
		}(index, family)
	}
	wg.Wait()
	items := make([]Evaluation, 0, 4)
	for _, outcome := range outcomes {
		if outcome.err != nil {
			return nil, outcome.err
		}
		items = append(items, outcome.items...)
	}
	return items, nil
}

// auxiliaryFamiliesTerminal 报告阶段 2 的返回项中是否存在任一族终态失败
// （terminalFamilyEvaluation 约定的 terminalFailure 证据）。
func (s Suite) auxiliaryFamiliesTerminal(items []Evaluation) bool {
	for _, item := range items {
		if evidenceBool(item.Evidence, "terminalFailure") {
			return true
		}
	}
	return false
}

// serializeHooks 以互斥包装逐探针回调：分阶段并发后多个探针 goroutine 可能
// 同时触发回调，owner 侧消费方（SSE 进度写入）按串行语义实现。
func (s *Suite) serializeHooks() {
	if s.OnProbeStarted == nil && s.OnProbeCompleted == nil {
		return
	}
	var hookMutex sync.Mutex
	if started := s.OnProbeStarted; started != nil {
		s.OnProbeStarted = func(hook ProbeHook) {
			hookMutex.Lock()
			defer hookMutex.Unlock()
			started(hook)
		}
	}
	if completed := s.OnProbeCompleted; completed != nil {
		s.OnProbeCompleted = func(hook ProbeHook) {
			hookMutex.Lock()
			defer hookMutex.Unlock()
			completed(hook)
		}
	}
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

func (s Suite) execute(ctx context.Context, request Request, timeout time.Duration) (Result, error) {
	// Only the suite's primary mapped model may accept the public request model
	// as a valid upstream echo. Auxiliary cross-model probes use their paired
	// model directly and must retain strict matching for that paired request.
	if request.ExpectedModel == s.Model && strings.TrimSpace(s.RequestModel) != "" {
		request.RequestModel = s.RequestModel
		request.ModelMappingApplied = s.ModelMappingApplied
	}
	_, defaultStream, err := s.probeMode()
	if err != nil {
		return Result{}, err
	}
	requestMode := strings.TrimSpace(request.EndpointMode)
	// Each request drives its own non-streaming/streaming execution shape:
	// auxiliary probes carry the derived streaming mode, question-bank hops carry
	// the derived JSON mode. Capability.UpstreamEndpointMode follows the actual
	// request shape so key-model hashing/circuit keys match what is sent.
	stream := defaultStream
	if requestMode != "" {
		stream = modelcheckprotocol.EndpointModeIsStreaming(requestMode)
	}
	options := s.options(s.Endpoint, s.Headers, timeout)
	options.Client = s.Client
	options.Stream = stream
	if requestMode != "" {
		options.Capability.UpstreamEndpointMode = requestMode
	}
	itemKey := request.ItemKey
	hooksEnabled := itemKey != "" && (s.OnProbeStarted != nil || s.OnProbeCompleted != nil)
	var hook ProbeHook
	if hooksEnabled {
		hook = ProbeHook{ItemKey: itemKey, Method: http.MethodPost, Path: request.Path, ExpectedModel: request.ExpectedModel, RequestModel: request.RequestModel, UpstreamModel: s.Model, ModelMappingApplied: request.ModelMappingApplied}
		if s.OnProbeStarted != nil {
			s.OnProbeStarted(hook)
		}
	}
	if s.Parallel != nil {
		select {
		case s.Parallel <- struct{}{}:
			defer func() { <-s.Parallel }()
		case <-ctx.Done():
			return Result{}, ctx.Err()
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

// probeMode 校验并返回套件执行形态（设计 §4.1 固定流式）：EndpointMode 必须
// 是流式（SSE）形态且与协议匹配，否则直接报错（不再有任何 JSON 回落）；
// UpstreamEndpointMode 为空或等于该流式形态（实际请求形态由它决定）；声明
// 形态集不含该流式形态时同样报错。返回的 stream 恒为 true。
func (s Suite) probeMode() (string, bool, error) {
	mode := strings.TrimSpace(s.EndpointMode)
	if mode == "" || !modelcheckprotocol.EndpointModeIsStreaming(mode) {
		return "", false, fmt.Errorf("J3b suite endpoint mode %q must be a streaming (SSE) endpoint mode", s.EndpointMode)
	}
	if upstreamMode := strings.TrimSpace(s.UpstreamEndpointMode); upstreamMode != "" && upstreamMode != mode {
		return "", false, fmt.Errorf("J3b suite upstream endpoint mode %q must be empty or equal the streaming endpoint mode %q", upstreamMode, mode)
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
	return mode, true, nil
}

// quizMode validates the suite's streaming base shape and returns the derived
// non-streaming (JSON) endpoint mode used by question-bank answer/judge hops
// and the single-question diagnosis runner (设计 §4.1/§5.7). The account's
// SupportedEndpointModes must include the derived JSON mode when declared.
func (s Suite) quizMode() (string, error) {
	if _, _, err := s.probeMode(); err != nil {
		return "", err
	}
	protocol := s.UpstreamProtocol
	if protocol == "" {
		protocol = s.Protocol
	}
	mode := modelcheckprotocol.EndpointModeForProtocol(protocol, false)
	if mode == "" || !modelcheckprotocol.EndpointModeMatchesProtocol(protocol, mode) {
		return "", fmt.Errorf("J3b suite quiz endpoint mode is unavailable for protocol %q", protocol)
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
			return "", fmt.Errorf("J3b suite quiz endpoint mode %q is not enabled by account", mode)
		}
	}
	return mode, nil
}

// upstreamRequestMode 返回辅助族的实际请求形态：UpstreamEndpointMode 优先
// （probeMode 已保证它为空或等于流式形态），为空时按上游协议派生流式形态
// （上游协议与套件协议不同族时由此对齐）。
func (s Suite) upstreamRequestMode() (string, bool, error) {
	_, stream, err := s.probeMode()
	if err != nil {
		return "", false, err
	}
	protocol := s.UpstreamProtocol
	if protocol == "" {
		protocol = s.Protocol
	}
	mode := strings.TrimSpace(s.UpstreamEndpointMode)
	if mode == "" {
		mode = modelcheckprotocol.EndpointModeForProtocol(protocol, stream)
	}
	return mode, stream, nil
}

// runBehaviorFamily 是阶段 2 的行为族封装：族内串行（familyRunner 终态感知），
// 单项聚合并按家族约定标记终态失败。
func runBehaviorFamily(ctx context.Context, input Suite, timeout time.Duration, upstreamMode string) ([]Evaluation, bool, error) {
	run, familyTerminal := input.familyRunner(timeout)
	item, err := RunBehavior(ctx, input.UpstreamProtocol, input.Model, run, upstreamMode)
	if err != nil {
		return nil, false, err
	}
	terminal := familyTerminal()
	if terminal {
		item = terminalFamilyEvaluation(item)
	}
	return []Evaluation{item}, terminal, nil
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
		Dispatcher: s.Dispatcher, Capability: s.Capability, Admit: s.Admit,
		ProtocolProfileID: s.ProviderProtocolProfileID,
	}
}
