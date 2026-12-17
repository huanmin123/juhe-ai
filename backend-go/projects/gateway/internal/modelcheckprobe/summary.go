package modelcheckprobe

import (
	"sort"
	"strings"
)

// SummaryResult is the run-level quality decision.
//
// 2026-12-18 综合计分契约（设计 §4.2）：score = max(0, 题库分 − 关键辅助项
// 扣分)。有分时 MaxScore=100、ScoreBasis="composite"、QuizScore 为题库分、
// AuxDeduction 为扣分合计（≤20）、AuxiliaryItems 为逐项扣分明细；无分时
// Score=0、MaxScore=0、ScoreBasis=""（持久化语义由 owner 按 ScoreAvailable
// 投影为 score=null）。计分项 evidence 注入 deductionWeight/deducted。
type SummaryResult struct {
	Level    string
	Score    int
	MaxScore int
	Message  string
	// ScoreAvailable 表示本次运行形成了有效质量分（已判定题数 > 0）。
	ScoreAvailable bool
	// ScoreComplete 表示配置题库全部形成判定（无未尝试/未判定/不可用题）。
	ScoreComplete bool
	// QuizScore 是题库分（round(100×passed/judged)）；无有效题库分时为 0。
	QuizScore int
	// AuxDeduction 是关键辅助项扣分合计（≤ 20；无扣分为 0）。
	AuxDeduction int
	// AuxiliaryItems 是计分辅助项逐项扣分明细（kind 稳定排序），供
	// resultSummary.auxiliaryScore.items 投影。
	AuxiliaryItems []AuxiliaryItem
	// ScoreBasis 有分时固定 "composite"，无分为空串。
	ScoreBasis string
	// HardAnomaly 表示核心传输可用前提下命中目标侧硬异常（模型冲突/上下文
	// 篡改）。等级 suspicious 与阻断恢复的输入。
	HardAnomaly bool
	// HardAnomalyReasons 是硬异常命中的原因码（context_tampering 去重）；
	// 仅在 HardAnomaly=true 时有意义，供信任报告与前端诊断消费。modelMismatch
	// 本身不产生原因码（映射冲突由 mappingStatus 单独表达）。
	HardAnomalyReasons []string
	// ModelCheckUnverified 表示存在任一 terminal 证据（超时一律不处罚后不再
	// 有豁免分支），健康/处罚/恢复统一抑制。
	ModelCheckUnverified bool
	// CoreTransportAvailable 是固定等级优先级①的原始事实（不论是否命中基础
	// 内容门），供 owner 计算 hardQualityFailure 的“核心可用”前提。
	CoreTransportAvailable bool
}

// AuxiliaryItem 是单个计分辅助项的扣分明细（设计 §4.2/§5.2）。
type AuxiliaryItem struct {
	Kind     string
	Status   string
	Weight   int
	Deducted int
}

// 扣分权重表（设计 §4.2，2026-12-18 裁决）：计分项统一权重 4，failed 扣满、
// warning 扣半；合计上限 20。
const (
	auxiliaryScoringWeight = 4
	auxiliaryWarningDeduct = 2
	auxiliaryDeductionCap  = 20
	compositeScoreBasis    = "composite"
)

// auxiliaryScoringKind 判定 kind 是否为综合计分辅助项。protocol_stream 与其
// Responses 协议历史别名 responses_stream 同权（AC-05R）。
func auxiliaryScoringKind(kind string) bool {
	switch kind {
	case "protocol_stream", "responses_stream", "identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe":
		return true
	}
	return false
}

// auxiliaryEvidenceFormed 判定计分项证据是否已形成：status 为 failed/warning
// 且 evidence 不含 partial/evidenceInsufficient/requestFailure/terminalFailure/
// excludedFromScoring（与既有 requiredFamilyFormedPassed 的排除键一致，设计
// §4.2）。「其余」状态不扣分并把等级封顶 uncertain。
func auxiliaryEvidenceFormed(item *Evaluation) bool {
	if item.Status != "failed" && item.Status != "warning" {
		return false
	}
	for _, key := range []string{"partial", "evidenceInsufficient", "requestFailure", "terminalFailure", "excludedFromScoring"} {
		if evidenceBool(item.Evidence, key) {
			return false
		}
	}
	return true
}

// SummarizeChecksWithQuizConfigured 是运行级汇总的唯一实现（综合计分口径）。
// explicitConfigured 是冻结的配置题数（owner 传请求的 customQuestionIds 数量）；
// 0 表示由题项推导（兼容未配置题库与既有调用方）。运行级分数/完整性必须与
// owner 展示小计同源，避免“按题项推导”和“按冻结配置数”两套分母。
//
// 等级按序判定、命中即止（设计 §4.3）：
//  1. 核心传输不可用（protocol_basic / protocol_stream / responses_stream 为
//     skipped/requestFailure/terminal）→ unavailable；
//  2. 核心可用且硬异常（目标侧模型冲突 / context_tampering）→ suspicious；
//  3. 无硬异常但 protocol_basic 完整 200 内容/解析门失败 → unavailable；
//  4. 无有效质量分 → uncertain；
//  5. score<50 → suspicious；
//  6. score<78、或 !scoreComplete、或任一计分项处于「其余」状态、或
//     modelCheckUnverified → uncertain；
//  7. 其余 → likely（high_confidence 不再由新运行产生）。
func SummarizeChecksWithQuizConfigured(checks []Evaluation, explicitConfigured int) SummaryResult {
	coreUnavailable := coreTransportUnavailable(checks)
	rawHardAnomaly, hardAnomalyReasons := detectHardAnomaly(checks)
	hardAnomaly := !coreUnavailable && rawHardAnomaly
	if !hardAnomaly {
		hardAnomalyReasons = nil
	}
	basic := findTargetEvaluation(checks, "protocol_basic")
	basicGateFailed := !coreUnavailable && !hardAnomaly && basic != nil && (basic.Status == "failed" || basic.Status == "warning")

	quiz := AggregateQuizWithConfigured(checks, explicitConfigured)
	auxDeduction, auxiliaryCapped, auxiliaryItems := auxiliaryDeduction(checks)
	score := 0
	if quiz.ScoreAvailable {
		score = quiz.Score - auxDeduction
		if score < 0 {
			score = 0
		}
	}

	modelCheckUnverified := deriveModelCheckUnverified(checks)
	level, message := summarizeLevel(summarizeLevelInput{
		coreUnavailable:      coreUnavailable,
		hardAnomaly:          hardAnomaly,
		basicGateFailed:      basicGateFailed,
		score:                score,
		scoreAvailable:       quiz.ScoreAvailable,
		scoreComplete:        quiz.ScoreComplete,
		auxiliaryCapped:      auxiliaryCapped,
		modelCheckUnverified: modelCheckUnverified,
	})

	summary := SummaryResult{
		Level:                  level,
		Message:                message,
		ScoreAvailable:         quiz.ScoreAvailable,
		ScoreComplete:          quiz.ScoreComplete,
		QuizScore:              quiz.Score,
		AuxDeduction:           auxDeduction,
		AuxiliaryItems:         auxiliaryItems,
		HardAnomaly:            hardAnomaly,
		HardAnomalyReasons:     hardAnomalyReasons,
		ModelCheckUnverified:   modelCheckUnverified,
		CoreTransportAvailable: !coreUnavailable,
	}
	if quiz.ScoreAvailable {
		summary.Score, summary.MaxScore, summary.ScoreBasis = score, 100, compositeScoreBasis
	}
	return summary
}

// auxiliaryDeduction 汇总计分辅助项扣分（设计 §4.2 权重表）：证据已形成的
// failed 扣满权重 4、warning 扣半 2；passed 不扣分也不封顶；其余状态
// （skipped/partial/evidenceInsufficient/requestFailure/terminalFailure/
// excludedFromScoring）不扣分并置封顶标志。deductionWeight/deducted 同步注入
// 项 evidence（score/max_score 维持 0/0，扣分只以 evidence 字段表达）。合计
// 恒 ≤ 20（不变量）。
func auxiliaryDeduction(items []Evaluation) (deduction int, capped bool, details []AuxiliaryItem) {
	for index := range items {
		item := &items[index]
		kind := unscopedKind(item.Kind)
		if !auxiliaryScoringKind(kind) {
			continue
		}
		formed := auxiliaryEvidenceFormed(item)
		deducted := 0
		switch {
		case formed && item.Status == "failed":
			deducted = auxiliaryScoringWeight
		case formed && item.Status == "warning":
			deducted = auxiliaryWarningDeduct
		case item.Status == "passed":
			// 通过项：满分证据，不扣分也不封顶。
		default:
			// 其余状态：0 扣分，等级封顶 uncertain（AC-03）。
			capped = true
		}
		if item.Evidence == nil {
			item.Evidence = map[string]any{}
		}
		item.Evidence["deductionWeight"] = auxiliaryScoringWeight
		item.Evidence["deducted"] = deducted
		deduction += deducted
		details = append(details, AuxiliaryItem{Kind: kind, Status: item.Status, Weight: auxiliaryScoringWeight, Deducted: deducted})
	}
	if deduction > auxiliaryDeductionCap {
		deduction = auxiliaryDeductionCap
	}
	// 明细按 kind 稳定排序输出（与套件项排序口径一致，owner 投影直接使用）。
	sort.SliceStable(details, func(left, right int) bool { return details[left].Kind < details[right].Kind })
	return deduction, capped, details
}

type summarizeLevelInput struct {
	coreUnavailable      bool
	hardAnomaly          bool
	basicGateFailed      bool
	score                int
	scoreAvailable       bool
	scoreComplete        bool
	auxiliaryCapped      bool
	modelCheckUnverified bool
}

func summarizeLevel(input summarizeLevelInput) (level, message string) {
	switch {
	case input.coreUnavailable:
		return "unavailable", "目标模型链路不可检测或上游不可用"
	case input.hardAnomaly:
		return "suspicious", "命中硬异常证据（模型冲突/上下文篡改），目标链路疑似被替换或降级"
	case input.basicGateFailed:
		return "unavailable", "基础协议门失败，目标链路无法形成有效模型证据"
	case !input.scoreAvailable:
		// 无题库/题库不可用/全部未判定（非硬异常、非不可用）固定 uncertain。
		return "uncertain", "未形成质量分（未配置题库、题库不可用或全部未判定），仅有辅助证据"
	case input.score < 50:
		return "suspicious", "综合质量分过低，目标模型链路疑似不符"
	case input.score < 78 || !input.scoreComplete || input.auxiliaryCapped || input.modelCheckUnverified:
		return "uncertain", "综合质量分存在不确定项或辅助证据不完整，建议复查上游配置并补充检测"
	}
	return "likely", "综合质量分完整达标且未发现明显异常"
}

// QuizItemDecision 是题库单题的计分判定（题库聚合的唯一事实源）。
// QuestionID 为空表示无 ID 的题库不可用占位项。
type QuizItemDecision struct {
	QuestionID  string
	Unavailable bool
	Judged      bool
	Passed      bool
	Failed      bool
	Excluded    bool
}

// QuizAggregate 是题库分的聚合结果。owner 的 resultSummary.customQuiz 与
// 运行级 quizScore 均从这里派生，不得另行重算。
type QuizAggregate struct {
	Present        bool
	Unavailable    bool
	Configured     int
	Judged         int
	Passed         int
	Failed         int
	Unjudged       int
	ScoreAvailable bool
	ScoreComplete  bool
	Score          int
	Items          []QuizItemDecision
}

// AggregateQuiz 按目标侧 custom_quiz 项推导题库聚合；configured 由题项推导。
func AggregateQuiz(items []Evaluation) QuizAggregate {
	return AggregateQuizWithConfigured(items, 0)
}

// AggregateQuizWithConfigured 是题库聚合唯一实现。explicitConfigured > 0 时
// 作为冻结配置题数（运行时按请求的 customQuestionIds 数量传入）；否则由题项
// 推导。每题等权：judged = passed + failed；score = round(100*passed/judged)
// （整数半入取整，避免浮点偏差）。未判定（requestFailure/未尝试/排除/失效/
// 超时终态）不计入分母——超时固定口径为不处罚（设计 §4.4）。题库不可用
// （quiz_questions_unavailable 单条 skipped）视为无题库可判。
func AggregateQuizWithConfigured(items []Evaluation, explicitConfigured int) QuizAggregate {
	if explicitConfigured < 0 {
		explicitConfigured = 0
	}
	aggregate := QuizAggregate{}
	configured := 0
	hasUnjudged := false
	for _, item := range items {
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
		if evidenceBool(item.Evidence, "unattempted") || evidenceBool(item.Evidence, "excludedFromScoring") {
			// 未尝试/请求失败/超时终态题一律不计入分母（超时题 evidence 恒带
			// excludedFromScoring，skipped + excludedFromScoring 即超时固定口径）。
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

// detectHardAnomaly 判定核心传输可用前提下的目标侧硬异常（设计 §4.5）：
//   - 任一目标侧证据 modelMismatch=true 且 responseModel 非空且 success=true
//     （带 responseModel 的 mismatch 证据 success 恒为 true；mappingStatus 可
//     为 undeclared_mismatch 或 configured_mapping；protocol_stream 的 mismatch
//     同属目标侧 modelMismatch，同样成立）；
//   - identity_extraction 命中 context_tampering。
//
// sampling_statistics 两枚原因码（mixing_detected/systematic_divergence）随
// 采样统计族退役不再产生；历史运行既有原因码由持久化等级原样保留。
// trusted_comparison. 前缀对照证据一律排除（历史运行防御，新运行不产生）。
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
		if unscopedKind(item.Kind) == "identity_extraction" {
			if evidenceBool(item.Evidence, "contextTampering") || evidenceText(item.Evidence, "reasonCode") == "context_tampering" {
				hard = true
				reasons = appendUniqueString(reasons, "context_tampering")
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

// coreTransportUnavailable 判定核心传输不可用（设计 §4.3 判定顺序①）：
// 核心协议探针 protocol_basic / protocol_stream / responses_stream 为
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
// Custom-quiz items are not core protocol probes and cannot enter this gate;
// a quiz family terminal failure does carry terminalFailure and is handled by
// the runtime's any-family suppression (§5.7: the whole run fails without
// penalty).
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
// （与 owner 独立判断同源）：任一 terminal 证据置 true。超时固定口径下不再
// 有任何豁免分支（设计 §4.4：核心/辅助/题库超时终态均抑制处罚与恢复）。
func deriveModelCheckUnverified(items []Evaluation) bool {
	for _, item := range items {
		if evidenceBool(item.Evidence, "terminalFailure") {
			return true
		}
	}
	return false
}

// findTargetEvaluation 在项列表里按 unscoped kind 查找指定家族项。
func findTargetEvaluation(items []Evaluation, kind string) *Evaluation {
	for i := range items {
		if unscopedKind(items[i].Kind) == kind {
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

func evidenceBool(e map[string]any, key string) bool { v, _ := e[key].(bool); return v }

func evidenceText(e map[string]any, key string) string { v, _ := e[key].(string); return v }
