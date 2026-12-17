package modelcheckprobe

import "strings"

// SummaryResult is the run-level quality decision.
//
// 2026-12-17 通用化契约：题库（custom_quiz）是唯一质量分来源。Score/MaxScore
// 只表达题库百分比分——有分时 MaxScore=100、ScoreBasis="custom_quiz"；无分时
// Score=0、MaxScore=0、ScoreBasis=""（持久化语义由 owner 按 ScoreAvailable
// 投影为 score=null）。辅助探针不贡献数值分，只形成硬异常门、必需家族封顶
// 与证据充分度。
type SummaryResult struct {
	Level    string
	Score    int
	MaxScore int
	Message  string
	// ScoreAvailable 表示本次运行形成了有效题库质量分（已判定题数 > 0）。
	ScoreAvailable bool
	// ScoreComplete 表示配置题库全部形成判定（无未尝试/未判定/不可用题）。
	ScoreComplete bool
	// ScoreBasis 有分时固定 "custom_quiz"，无分为空串。
	ScoreBasis string
	// HardAnomaly 表示核心传输可用前提下命中目标侧硬异常（模型冲突/上下文
	// 篡改/采样统计异常）。等级 suspicious 与阻断恢复的输入。
	HardAnomaly bool
	// HardAnomalyReasons 是硬异常命中的原因码（context_tampering /
	// mixing_detected / systematic_divergence 去重）；仅在 HardAnomaly=true
	// 时有意义，供信任报告与前端诊断消费。
	HardAnomalyReasons []string
	// ModelCheckUnverified 表示存在未豁免的 terminal 证据（超时处罚开启时豁免
	// 目标侧核心协议超时与按失败计入的题库超时题），健康/处罚/恢复统一抑制。
	ModelCheckUnverified bool
	// TimeoutCoreUnavailableException 是超时处罚不可用例外证据谓词：开关开启
	// 且存在目标侧核心协议超时终态证据。owner 侧按 level==unavailable 前提
	// 消费本字段（本包内该前提恒成立——核心超时终态本身即核心传输不可用）。
	TimeoutCoreUnavailableException bool
	// CoreTransportAvailable 是固定等级优先级①的原始事实（不论是否命中基础
	// 内容门），供 owner 计算 hardQualityFailure 的“核心可用”前提。
	CoreTransportAvailable bool
}

// SummarizeChecks 以关闭超时处罚的既有口径汇总：与
// SummarizeChecksWithTimeoutPenalty 的 timeoutPenalty=false 逐字段等价。
func SummarizeChecks(checks []Evaluation, trustedComparison bool, profile string) SummaryResult {
	return SummarizeChecksWithTimeoutPenalty(checks, trustedComparison, profile, false)
}

// SummarizeChecksWithTimeoutPenalty 按题库唯一质量分契约汇总运行等级。
//
// 判定顺序固定（设计 §6）：
//  1. 核心传输不可用（protocol_basic 为 skipped/requestFailure，或核心协议探针
//     protocol_basic / SSE protocol_stream 为 skipped/requestFailure/terminal）
//     → unavailable；
//  2. 核心传输可用且 hardAnomaly（目标侧模型冲突 / context_tampering /
//     mixing_detected / systematic_divergence）→ suspicious（优先于基础内容门
//     失败）；
//  3. 无硬异常但 protocol_basic 完整 200 内容/解析门失败（failed 无
//     modelMismatch 或 warning）→ unavailable；
//  4. 其余按题库分定级：score<50 → suspicious；score>=78 且完整且必需辅助
//     全部通过且未验证豁免 → likely（full 满足 ≥92 + 可信对比通过 →
//     high_confidence）；其余（含无题库/无分）→ uncertain。
func SummarizeChecksWithTimeoutPenalty(checks []Evaluation, trustedComparison bool, profile string, timeoutPenalty bool) SummaryResult {
	return SummarizeChecksWithQuizConfigured(checks, trustedComparison, profile, timeoutPenalty, 0)
}

// SummarizeChecksWithQuizConfigured 是运行级汇总的唯一实现。explicitConfigured
// 是冻结的配置题数（owner 传请求的 customQuestionIds 数量）；0 表示由题项推导
// （兼容未配置题库与既有调用方）。运行级分数/完整性必须与 owner 展示小计同源，
// 避免“按题项推导”和“按冻结配置数”两套分母。
func SummarizeChecksWithQuizConfigured(checks []Evaluation, trustedComparison bool, profile string, timeoutPenalty bool, explicitConfigured int) SummaryResult {
	coreUnavailable := coreTransportUnavailable(checks)
	rawHardAnomaly, hardAnomalyReasons := detectHardAnomaly(checks)
	hardAnomaly := !coreUnavailable && rawHardAnomaly
	if !hardAnomaly {
		hardAnomalyReasons = nil
	}
	basic := findTargetEvaluation(checks, "protocol_basic")
	basicGateFailed := !coreUnavailable && !hardAnomaly && basic != nil && (basic.Status == "failed" || basic.Status == "warning")

	score, scoreAvailable, scoreComplete := aggregateQuizScore(checks, timeoutPenalty, explicitConfigured)

	modelCheckUnverified := deriveModelCheckUnverified(checks, timeoutPenalty)
	auxiliaryCap := requiredAuxiliaryFailed(checks, trustedComparison, profile)

	level, message := summarizeLevel(summarizeLevelInput{
		coreUnavailable:      coreUnavailable,
		hardAnomaly:          hardAnomaly,
		basicGateFailed:      basicGateFailed,
		score:                score,
		scoreAvailable:       scoreAvailable,
		scoreComplete:        scoreComplete,
		auxiliaryCap:         auxiliaryCap,
		modelCheckUnverified: modelCheckUnverified,
		trustedComparison:    trustedComparison,
		profile:              profile,
	})

	timeoutCoreUnavailableException := timeoutPenalty && level == "unavailable" && hasCoreProtocolTimeoutPenaltyEvidence(checks)

	summary := SummaryResult{
		Level:                           level,
		Message:                         message,
		ScoreAvailable:                  scoreAvailable,
		ScoreComplete:                   scoreComplete,
		HardAnomaly:                     hardAnomaly,
		HardAnomalyReasons:              hardAnomalyReasons,
		ModelCheckUnverified:            modelCheckUnverified,
		TimeoutCoreUnavailableException: timeoutCoreUnavailableException,
		CoreTransportAvailable:          !coreUnavailable,
	}
	if scoreAvailable {
		summary.Score, summary.MaxScore, summary.ScoreBasis = score, 100, "custom_quiz"
	}
	return summary
}

type summarizeLevelInput struct {
	coreUnavailable      bool
	hardAnomaly          bool
	basicGateFailed      bool
	score                int
	scoreAvailable       bool
	scoreComplete        bool
	auxiliaryCap         bool
	modelCheckUnverified bool
	trustedComparison    bool
	profile              string
}

func summarizeLevel(input summarizeLevelInput) (level, message string) {
	switch {
	case input.coreUnavailable:
		return "unavailable", "目标模型链路不可检测或上游不可用"
	case input.hardAnomaly:
		return "suspicious", "命中硬异常证据（模型冲突/上下文篡改/采样统计异常），目标链路疑似被替换或降级"
	case input.basicGateFailed:
		return "unavailable", "基础协议门失败，目标链路无法形成有效模型证据"
	case !input.scoreAvailable:
		// 无题库/题库不可用/全部未判定（非硬异常、非不可用）固定 uncertain。
		return "uncertain", "未形成题库质量分（未配置题库、题库不可用或全部未判定），仅有辅助证据"
	case input.score < 50:
		return "suspicious", "题库判定得分过低，目标模型链路疑似不符"
	case input.score < 78 || !input.scoreComplete || input.auxiliaryCap || input.modelCheckUnverified:
		return "uncertain", "题库质量分存在不确定项或辅助证据不完整，建议复查上游配置并补充检测"
	}
	if input.profile == "full" && input.score >= 92 && input.trustedComparison {
		// cross_model/distribution 在启用可信对比时属于必需家族，已由
		// auxiliaryCap 覆盖；此处 full+≥92+完整+全部必需通过即最高置信。
		return "high_confidence", "题库完整达标，强诊断协议、行为、稳定性、采样统计与可信对照证据均通过"
	}
	return "likely", "题库完整判定达标且未发现明显异常"
}

// QuizItemDecision 是题库单题的计分判定（题库聚合的唯一事实源）。
// QuestionID 为空表示无 ID 的题库不可用占位项。
type QuizItemDecision struct {
	QuestionID       string
	Unavailable      bool
	Judged           bool
	Passed           bool
	Failed           bool
	TimeoutPenalized bool
	Excluded         bool
}

// QuizAggregate 是题库唯一质量分的聚合结果。owner 的 resultSummary.customQuiz
// 与运行级 score 均从这里派生，不得另行重算。
type QuizAggregate struct {
	Present          bool
	Unavailable      bool
	Configured       int
	Judged           int
	Passed           int
	Failed           int
	Unjudged         int
	TimeoutPenalized int
	ScoreAvailable   bool
	ScoreComplete    bool
	Score            int
	Items            []QuizItemDecision
}

// AggregateQuiz 按目标侧 custom_quiz 项推导题库聚合；configured 由题项推导。
func AggregateQuiz(items []Evaluation, timeoutPenalty bool) QuizAggregate {
	return AggregateQuizWithConfigured(items, timeoutPenalty, 0)
}

// AggregateQuizWithConfigured 是题库聚合唯一实现。explicitConfigured > 0 时
// 作为冻结配置题数（运行时按请求的 customQuestionIds 数量传入）；否则由题项
// 推导。每题等权：judged = passed + failed（超时处罚开启且该题为超时终态时
// 按失败计入）；score = round(100*passed/judged)（整数半入取整，避免浮点
// 偏差）。未判定（requestFailure/未尝试/排除/失效）不计入分母。题库不可用
// （quiz_questions_unavailable 单条 skipped）视为无题库可判。trusted_comparison.
// 前缀对照项一律排除。
func AggregateQuizWithConfigured(items []Evaluation, timeoutPenalty bool, explicitConfigured int) QuizAggregate {
	if explicitConfigured < 0 {
		explicitConfigured = 0
	}
	aggregate := QuizAggregate{}
	configured := 0
	hasUnjudged := false
	for _, item := range items {
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			continue
		}
		if unscopedKind(item.Kind) != "custom_quiz" {
			continue
		}
		aggregate.Present = true
		decision := QuizItemDecision{QuestionID: evidenceText(item.Evidence, "questionId")}
		if reason, _ := item.Evidence["reason"].(string); reason == "quiz_questions_unavailable" {
			aggregate.Unavailable = true
			decision.Unavailable = true
			decision.Excluded = true
			aggregate.Items = append(aggregate.Items, decision)
			continue
		}
		configured++
		// 超时处罚开启时题库超时终态题按失败计入已判定题（等效答错），
		// 排除标志不再豁免；timeoutPenalized 是 owner 汇总派生布尔，探针层
		// 不写 evidence["timeoutPenalized"]。
		if timeoutPenalty && IsTimeoutPenaltyEvidence(item.Kind, item.Evidence) {
			decision.Judged, decision.Failed, decision.TimeoutPenalized = true, true, true
			aggregate.Judged, aggregate.Failed, aggregate.TimeoutPenalized = aggregate.Judged+1, aggregate.Failed+1, aggregate.TimeoutPenalized+1
		} else if evidenceBool(item.Evidence, "unattempted") || evidenceBool(item.Evidence, "excludedFromScoring") {
			decision.Excluded = true
			hasUnjudged = true
		} else {
			switch item.Status {
			case "passed":
				decision.Judged, decision.Passed = true, true
				aggregate.Judged, aggregate.Passed = aggregate.Judged+1, aggregate.Passed+1
			case "failed":
				decision.Judged, decision.Failed = true, true
				aggregate.Judged, aggregate.Failed = aggregate.Judged+1, aggregate.Failed+1
			case "warning":
				// 家族不完整时通过题被降级为 warning（quiz.go
				// incompleteQuizFamilyEvaluation）：已判定题保留计分资格，
				// 按 verdict 恢复判定方向。
				switch evidenceText(item.Evidence, "verdict") {
				case "pass":
					decision.Judged, decision.Passed = true, true
					aggregate.Judged, aggregate.Passed = aggregate.Judged+1, aggregate.Passed+1
				case "fail", "invalid":
					decision.Judged, decision.Failed = true, true
					aggregate.Judged, aggregate.Failed = aggregate.Judged+1, aggregate.Failed+1
				default:
					decision.Excluded = true
					hasUnjudged = true
				}
			default:
				decision.Excluded = true
				hasUnjudged = true
			}
		}
		aggregate.Items = append(aggregate.Items, decision)
	}
	if configured < explicitConfigured {
		configured = explicitConfigured
	}
	if configured < aggregate.Judged {
		configured = aggregate.Judged
	}
	aggregate.Configured = configured
	aggregate.Unjudged = configured - aggregate.Judged
	aggregate.ScoreAvailable = aggregate.Judged > 0
	aggregate.ScoreComplete = aggregate.ScoreAvailable && aggregate.Judged == configured && !hasUnjudged && !aggregate.Unavailable
	if aggregate.ScoreAvailable {
		aggregate.Score = (200*aggregate.Passed + aggregate.Judged) / (2 * aggregate.Judged)
	}
	return aggregate
}

// aggregateQuizScore 是运行级汇总对题库聚合的薄封装。
func aggregateQuizScore(checks []Evaluation, timeoutPenalty bool, explicitConfigured int) (score int, available, complete bool) {
	aggregate := AggregateQuizWithConfigured(checks, timeoutPenalty, explicitConfigured)
	return aggregate.Score, aggregate.ScoreAvailable, aggregate.ScoreComplete
}

// detectHardAnomaly 判定核心传输可用前提下的目标侧硬异常（设计 §6）：
//   - 任一目标侧证据 modelMismatch=true 且 responseModel 非空且 success=true
//     （带 responseModel 的 mismatch 证据 success 恒为 true；mappingStatus 可
//     为 undeclared_mismatch 或 configured_mapping；protocol_stream 的 mismatch
//     同属目标侧 modelMismatch，同样成立）；
//   - identity_extraction 命中 context_tampering；
//   - sampling_statistics 命中 mixing_detected / systematic_divergence。
//
// trusted_comparison. 前缀对照证据一律排除（对照账户异常走对比聚合路径）。
// 返回去重后的原因码；modelMismatch 本身不产生原因码（与既有信任报告口径
// 一致，映射冲突由 mappingStatus 单独表达）。
func detectHardAnomaly(items []Evaluation) (bool, []string) {
	hard := false
	reasons := make([]string, 0, 2)
	for _, item := range items {
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			continue
		}
		if evidenceBool(item.Evidence, "modelMismatch") {
			responseModel, _ := item.Evidence["responseModel"].(string)
			if strings.TrimSpace(responseModel) != "" && evidenceBool(item.Evidence, "success") {
				hard = true
			}
		}
		switch unscopedKind(item.Kind) {
		case "identity_extraction":
			if evidenceBool(item.Evidence, "contextTampering") || evidenceText(item.Evidence, "reasonCode") == "context_tampering" {
				hard = true
				reasons = appendUniqueString(reasons, "context_tampering")
			}
		case "sampling_statistics":
			for _, code := range []string{"mixing_detected", "systematic_divergence"} {
				if samplingReasonCodesContain(item.Evidence, code) {
					hard = true
					reasons = appendUniqueString(reasons, code)
				}
			}
		}
	}
	return hard, reasons
}

func appendUniqueString(values []string, value string) []string {
	for _, current := range values {
		if current == value {
			return values
		}
	}
	return append(values, value)
}

// coreTransportUnavailable 判定核心传输不可用（设计 §6 判定顺序①）：
// protocol_basic 为 skipped/requestFailure，或核心协议探针
// protocol_basic / SSE protocol_stream / responses_stream 为
// skipped/requestFailure/terminal。终端证据谓词见 hasTerminalCoreProbeFailure。
func coreTransportUnavailable(items []Evaluation) bool {
	for _, item := range items {
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			continue
		}
		switch unscopedKind(item.Kind) {
		case "protocol_basic", "protocol_stream", "responses_stream":
			if item.Status == "skipped" || evidenceBool(item.Evidence, "requestFailure") {
				return true
			}
		}
	}
	return hasTerminalCoreProbeFailure(items)
}

// hasTerminalCoreProbeFailure reports whether any of the target's required
// core protocol probes carries terminal request-failure evidence (the
// requestFailureEvaluation convention: requestFailure plus terminalFailure).
// It must inspect the raw, still-scoped items so a trusted-comparison
// account's own terminal failure stays on the comparison-aggregate uncertain
// path instead of marking the target unavailable. Custom-quiz items are not
// core protocol probes and cannot enter this gate; a quiz family terminal
// failure does carry terminalFailure and is handled by the runtime's
// any-family suppression (§5.7: the whole run fails without penalty).
func hasTerminalCoreProbeFailure(items []Evaluation) bool {
	for _, item := range items {
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			continue
		}
		switch unscopedKind(item.Kind) {
		case "protocol_basic", "protocol_stream", "responses_stream":
			if evidenceBool(item.Evidence, "requestFailure") && evidenceBool(item.Evidence, "terminalFailure") {
				return true
			}
		}
	}
	return false
}

// deriveModelCheckUnverified 由输入证据推导 modelCheckUnverified 封顶口径
// （与 owner 独立判断同源）：任一 terminal 证据置 true；超时处罚开启时仅豁免
// 目标侧核心协议超时终态证据（IsCoreProtocolTimeoutPenaltyEvidence）与按失败
// 计入的题库超时终态题（custom_quiz + IsTimeoutPenaltyEvidence）；辅助/可信
// 对比（含 trusted_comparison.*）超时 terminal 或其他非豁免 terminal 仍置
// unverified。
func deriveModelCheckUnverified(items []Evaluation, timeoutPenalty bool) bool {
	for _, item := range items {
		if !evidenceBool(item.Evidence, "terminalFailure") {
			continue
		}
		if timeoutPenalty {
			if IsCoreProtocolTimeoutPenaltyEvidence(item.Kind, item.Evidence) {
				continue
			}
			if unscopedKind(item.Kind) == "custom_quiz" && IsTimeoutPenaltyEvidence(item.Kind, item.Evidence) {
				continue
			}
		}
		return true
	}
	return false
}

// requiredAuxiliaryFailed 判定当前 profile/模式/可信对比启用项下的必需辅助
// 家族是否存在非 passed/未形成项（设计 §6 辅助封顶）。缺失（未产生）的项不
// 算缺失（不适用项不算缺失）；启用可信对比时 quick 需 comparison、full 需
// comparison + distribution，未启用时不要求两者。trusted_comparison. 前缀
// 对照项一律排除：对照侧的构造性跳过（trusted_comparison_not_attached）不
// 得封顶目标等级。唯一例外是 quick 聚合项
// trusted_comparison.comparison——它由目标与对照两侧 quick 套件归约而来，
// 是目标侧 comparison 家族结果；识别由 findTargetEvaluation 统一处理。
func requiredAuxiliaryFailed(items []Evaluation, trustedComparison bool, profile string) bool {
	required := []string{"protocol_basic", "usage_shape", "identity_selfreport", "identity_extraction", "identity_anchor"}
	if profile == "full" {
		required = append(required, "behavior_probe", "stability", "sampling_statistics")
	}
	// SSE 模式的 protocol_stream：仅当目标侧确实执行（项存在）才必需。
	if findTargetEvaluation(items, "protocol_stream") != nil || findTargetEvaluation(items, "responses_stream") != nil {
		required = append(required, "protocol_stream", "responses_stream")
	}
	if trustedComparison {
		required = append(required, "comparison")
		if profile == "full" {
			required = append(required, "distribution_similarity", "distribution")
		}
	}
	for _, kind := range required {
		item := findTargetEvaluation(items, kind)
		if item == nil {
			continue
		}
		if !requiredFamilyFormedPassed(item) {
			return true
		}
	}
	return false
}

// findTargetEvaluation 在原始（仍带 scope 前缀）项列表里查找目标侧指定家族
// 项：trusted_comparison. 前缀对照项一律跳过，唯一例外是 quick 可信对比聚合
// 项 trusted_comparison.comparison。该聚合项是目标/对照两侧 quick 套件归约
// 出的目标侧 comparison 家族结果，对照账户自己的嵌套项不会产生此 exact kind
// （对照套件 Comparison=nil 且为 quick 时不执行对比族）；full 的目标侧
// comparison 仍是无前缀项。其余按 unscoped kind 匹配。
func findTargetEvaluation(items []Evaluation, kind string) *Evaluation {
	for i := range items {
		if strings.HasPrefix(items[i].Kind, "trusted_comparison.") && items[i].Kind != quickTrustedComparisonAggregateKind {
			continue
		}
		if unscopedKind(items[i].Kind) == kind {
			return &items[i]
		}
	}
	return nil
}

// requiredFamilyFormedPassed 判定单个必需家族项是否形成完整通过证据：
// status=passed 且无 partial/未形成/请求失败标记。
func requiredFamilyFormedPassed(item *Evaluation) bool {
	if item.Status != "passed" {
		return false
	}
	for _, key := range []string{"partial", "evidenceInsufficient", "requestFailure", "terminalFailure", "excludedFromScoring"} {
		if evidenceBool(item.Evidence, key) {
			return false
		}
	}
	return true
}

func findEvaluation(items []Evaluation, kind string) *Evaluation {
	for i := range items {
		if strings.TrimSpace(items[i].Kind) == kind {
			return &items[i]
		}
	}
	return nil
}

func unscopedKind(kind string) string {
	if index := strings.LastIndex(kind, "."); index >= 0 {
		return kind[index+1:]
	}
	return kind
}

// UnscopedKindForOwner exposes the stable family name to the owner package
// without coupling it to the summary implementation details.
func UnscopedKindForOwner(kind string) string { return unscopedKind(kind) }

func unscopedEvaluations(items []Evaluation) []Evaluation {
	result := make([]Evaluation, len(items))
	copy(result, items)
	for i := range result {
		result[i].Kind = unscopedKind(result[i].Kind)
	}
	return result
}

func hasStatus(items []Evaluation, kind, status string) bool {
	item := findEvaluation(items, kind)
	return item != nil && item.Status == status
}

func hasStatusAny(items []Evaluation, status string, kinds ...string) bool {
	for _, kind := range kinds {
		if hasStatus(items, kind, status) {
			return true
		}
	}
	return false
}

func evidenceBool(e map[string]any, key string) bool { v, _ := e[key].(bool); return v }

func evidenceText(e map[string]any, key string) string { v, _ := e[key].(string); return v }

// TimeoutPenaltyProbeError 是 probe.go 传输与读取两级超时分类写入证据 error
// 键的原文；超时处罚口径以它判定超时项，避免多处字面量漂移。
const TimeoutPenaltyProbeError = "J3b probe timed out"

// IsTimeoutPenaltyEvidence 判断检测项证据是否属于超时处罚口径：同时满足
// terminalFailure=true 且 error==TimeoutPenaltyProbeError；trusted_comparison.
// 前缀环节（未去 scope 前的 Kind）一律排除——对照账户证据不属于目标处罚，
// 也保持其既有终端证据语义。本谓词仅保留给题库超时题按失败计入与审计：
// 不得用于不可用例外/健康/处罚资格（那些路径必须使用窄谓词
// IsCoreProtocolTimeoutPenaltyEvidence）。
func IsTimeoutPenaltyEvidence(kind string, evidence map[string]any) bool {
	if strings.HasPrefix(kind, "trusted_comparison.") {
		return false
	}
	if !evidenceBool(evidence, "terminalFailure") {
		return false
	}
	errText, _ := evidence["error"].(string)
	return errText == TimeoutPenaltyProbeError
}

// IsCoreProtocolTimeoutPenaltyEvidence 是超时处罚不可用例外的窄谓词（设计
// §1.2/§5.7/§6）：先排除 trusted_comparison. 前缀（含 scoped 形式），unscoped
// kind 仅 protocol_basic / protocol_stream（Responses SSE 历史别名
// responses_stream 保留），且 evidence 同时满足 terminalFailure=true 与
// error==TimeoutPenaltyProbeError。题库与辅助家族超时不得命中本谓词。
func IsCoreProtocolTimeoutPenaltyEvidence(kind string, evidence map[string]any) bool {
	if strings.HasPrefix(kind, "trusted_comparison.") {
		return false
	}
	switch unscopedKind(kind) {
	case "protocol_basic", "protocol_stream", "responses_stream":
	default:
		return false
	}
	if !evidenceBool(evidence, "terminalFailure") {
		return false
	}
	errText, _ := evidence["error"].(string)
	return errText == TimeoutPenaltyProbeError
}

// hasCoreProtocolTimeoutPenaltyEvidence 报告是否存在任一命中窄谓词的目标侧
// 核心协议超时终态证据。
func hasCoreProtocolTimeoutPenaltyEvidence(items []Evaluation) bool {
	for _, item := range items {
		if IsCoreProtocolTimeoutPenaltyEvidence(item.Kind, item.Evidence) {
			return true
		}
	}
	return false
}

func samplingReasonCodesContain(evidence map[string]any, reason string) bool {
	codes, ok := evidence["reasonCodes"].([]string)
	if ok {
		for _, code := range codes {
			if code == reason {
				return true
			}
		}
	}
	values, ok := evidence["reasonCodes"].([]any)
	if ok {
		for _, value := range values {
			if text, _ := value.(string); text == reason {
				return true
			}
		}
	}
	return false
}
