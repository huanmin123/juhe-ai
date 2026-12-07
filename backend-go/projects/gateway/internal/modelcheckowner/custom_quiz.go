package modelcheckowner

import (
	"context"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckquestionbank"
)

// QuestionBankReader 是运行时解析题库题目的最小端口：把配置里的
// customQuestionIds 过滤为仍然存在且 status='approved' 的题目。
// *modelcheckquestionbank.Store 满足该接口；测试用 fake 实现。
type QuestionBankReader interface {
	ListByIDs(ctx context.Context, ids []string, status string) ([]modelcheckquestionbank.Question, error)
}

var _ QuestionBankReader = (*modelcheckquestionbank.Store)(nil)

// resolveQuizQuestions 把配置的题目 id 解析为题库家族入参。返回的第一个
// 值是 QuizRequested：只要配置了题目 id 即为 true（解析后可能为空——全部
// 失效或端口缺失时仍置 true，让家族产出 quiz_questions_unavailable 的
// skipped 项，不进分母也不扣分，计划 §4）。题库读取失败是运行时自身依赖
// 故障，按 fail-closed 返回错误终止本次运行，不静默跳过已配置的质量门。
func resolveQuizQuestions(ctx context.Context, reader QuestionBankReader, configuredIds []string) (bool, []modelcheckprobe.QuizQuestion, error) {
	if len(configuredIds) == 0 {
		return false, nil, nil
	}
	questions := make([]modelcheckprobe.QuizQuestion, 0, len(configuredIds))
	if reader != nil {
		resolved, err := reader.ListByIDs(ctx, configuredIds, modelcheckquestionbank.StatusApproved)
		if err != nil {
			return true, nil, err
		}
		for _, question := range resolved {
			questions = append(questions, modelcheckprobe.QuizQuestion{
				ID:              question.ID,
				Title:           question.Title,
				Question:        question.QuestionText,
				ReferenceAnswer: question.ReferenceAnswer,
				KeyPoints:       question.KeyPoints,
			})
		}
	}
	return true, questions, nil
}

// customQuizItemKey 是题库项的 durable itemKey：Kind 相同的多道题必须以
// questionId 区分；空题库 skipped 项没有 questionId，落固定段 unavailable。
func customQuizItemKey(evidence map[string]any) string {
	questionID, _ := evidence["questionId"].(string)
	if strings.TrimSpace(questionID) == "" {
		return "custom_quiz:unavailable"
	}
	return "custom_quiz:" + questionID
}

// customQuizAwareItemKey 保持既有 ItemKey（=Kind）惯例不变，仅对题库项
// 改用 custom_quiz:<questionId>，避免同 Kind 多题共享同一 itemKey。
func customQuizAwareItemKey(evaluation modelcheckprobe.Evaluation) string {
	if evaluation.Kind == "custom_quiz" {
		return customQuizItemKey(evaluation.Evidence)
	}
	return evaluation.Kind
}

// quizAggregateItem 是 resultSummary.customQuiz.items[] 的元素契约
// （前端 model-checks 类型已按此实现）：verdict 取 passed/failed/
// unavailable，reason 与证据一致（中文）。reason 组装前提：纯请求失败
// 证据（quizRequestFailureEvaluation 生成）没有 reason 键，reason 由
// error/重试证据现场翻译为"请求未完成：…"，不再留空导致前端只能显示
// "-"；题库家族终止时，终止前的已判题由 incompleteQuizFamilyEvaluation
// 追加 familyTerminal/excludedFromScoring 但保留其 reason/verdict，reason
// 非空时永远优先于请求失败组装，不产生 verdict=passed 而
// reason="请求未完成" 的矛盾。
type quizAggregateItem struct {
	QuestionID string `json:"questionId"`
	Title      string `json:"title"`
	Verdict    string `json:"verdict"`
	Reason     string `json:"reason"`
	// ExcludedFromScoring 表示该题虽有判定/原因，但因请求失败、题目失效或
	// 家族终止未参与扣分。前端据此在逐题判定旁标“未计分”，避免 partial
	// 场景下把“通过”误读为已计入题库得分。
	ExcludedFromScoring bool `json:"excludedFromScoring,omitempty"`
}

// quizAggregate 是 resultSummary.customQuiz 的形状：
// { enabled, executed, score, maxScore:31, deduction, items[] }。
type quizAggregate struct {
	Enabled bool `json:"enabled"`
	// Executed 表示至少一题实际拿到判定；部分题未判定时仍可能为 true，
	// 需结合 UnjudgedCount 判断题库是否完整执行。
	Executed  bool                `json:"executed"`
	Score     int                 `json:"score"`
	MaxScore  int                 `json:"maxScore"`
	Deduction int                 `json:"deduction"`
	Items     []quizAggregateItem `json:"items"`
	// UnjudgedCount 是本题库环节中 verdict=unavailable 的题数（请求失败、
	// 题目失效或家族终止）。它解释“已执行但不完整”的中间态，不能由
	// Executed 单独表达。
	UnjudgedCount int `json:"unjudgedCount,omitempty"`
	// TimeoutPenalizedUnjudgedCount 是未获得判定、但因超时处罚开关打开而
	// 仍按 MaxScore-Score 扣分的题数。前端据此避免在超时处罚开启时错误
	// 宣称“未判定题目不扣分”。
	TimeoutPenalizedUnjudgedCount int `json:"timeoutPenalizedUnjudgedCount,omitempty"`
	// SkipReason explains why a configured quiz produced no item at all
	// (BUG-0381): the suite returns before the quiz family when an earlier
	// probe is terminal, so there is no item to carry a per-question reason.
	SkipReason string `json:"skipReason,omitempty"`
}

// buildCustomQuizSummary 从扫描终态的 evaluations 中聚合题库环节小计。
// 扣分口径与 SummarizeChecks 一致：仅 failed 且非 excludedFromScoring、
// 非 requestFailure 的项按 MaxScore-Score 扣减；第二返回值为 false 表示
// 本次运行未配置题库（家族未执行），调用方不得写入 customQuiz 键。
// 未执行任何作答题（无 verdict）时 Score 固定为 0，有执行题时 Score=
// QuizMaxPool-Deduction（下限 0）。
func buildCustomQuizSummary(evaluations []modelcheckprobe.Evaluation, quizRequested bool) (quizAggregate, bool) {
	return buildCustomQuizSummaryWithTimeoutPenalty(evaluations, quizRequested, false)
}

func buildCustomQuizSummaryWithTimeoutPenalty(evaluations []modelcheckprobe.Evaluation, quizRequested bool, timeoutPenalty bool) (quizAggregate, bool) {
	if !quizRequested {
		return quizAggregate{}, false
	}
	aggregate := quizAggregate{Enabled: true, MaxScore: modelcheckprobe.QuizMaxPool, Items: []quizAggregateItem{}}
	for _, evaluation := range evaluations {
		if evaluation.Kind != "custom_quiz" {
			continue
		}
		item := quizAggregateItem{Verdict: "unavailable"}
		if evaluation.Evidence != nil {
			item.QuestionID, _ = evaluation.Evidence["questionId"].(string)
			item.Title, _ = evaluation.Evidence["questionTitle"].(string)
			reason, _ := evaluation.Evidence["reason"].(string)
			if requestFailure, _ := evaluation.Evidence["requestFailure"].(bool); requestFailure && strings.TrimSpace(reason) == "" {
				// 纯请求失败形态（quizRequestFailureEvaluation）没有 reason 键，
				// 由 error/重试证据翻译中文 reason；verdict 键在该形态下不
				// 存在，下方映射保持 unavailable，不影响扣分豁免口径。
				item.Reason = quizRequestFailureReason(evaluation.Evidence)
			} else {
				// reason 非空（trim 后）永远优先：家族终止时终止前的已判题
				// （incompleteQuizFamilyEvaluation）只追加 familyTerminal/
				// excludedFromScoring，保留原 reason/verdict；套用
				// "请求未完成"组装会与 verdict 仍为 passed/failed 自相矛盾。
				item.Reason = reason
			}
			if verdict, ok := evaluation.Evidence["verdict"].(string); ok {
				switch verdict {
				case "pass":
					item.Verdict = "passed"
				case "fail", "invalid":
					item.Verdict = "failed"
				}
			}
			item.ExcludedFromScoring, _ = evaluation.Evidence["excludedFromScoring"].(bool)
		}
		// 拿到 pass/fail/invalid 判定的项即实际执行（作答且完成对比判定）；
		// skipped（题目不可用、请求失败）与异常 verdict 不算执行。
		itemGraded := item.Verdict == "passed" || item.Verdict == "failed"
		if itemGraded {
			aggregate.Executed = true
		} else {
			aggregate.UnjudgedCount++
		}
		aggregate.Items = append(aggregate.Items, item)
		timeoutEvidence := timeoutPenalty && modelcheckprobe.IsTimeoutPenaltyEvidence(evaluation.Kind, evaluation.Evidence)
		if (evaluation.Status == "failed" || timeoutEvidence) && evaluation.MaxScore > 0 &&
			(!quizEvidenceExcludesScoring(evaluation.Evidence) || timeoutEvidence) {
			aggregate.Deduction += evaluation.MaxScore - evaluation.Score
			if timeoutEvidence && !itemGraded {
				aggregate.TimeoutPenalizedUnjudgedCount++
			}
		}
	}
	if len(aggregate.Items) == 0 && !aggregate.Executed {
		aggregate.SkipReason = "not_reached"
		if hasTerminalEvaluation(evaluations) {
			aggregate.SkipReason = "prior_terminal_failure"
		}
	}
	if aggregate.Executed {
		aggregate.Score = modelcheckprobe.QuizMaxPool - aggregate.Deduction
		if aggregate.Score < 0 {
			aggregate.Score = 0
		}
	}
	return aggregate, true
}

// hasTerminalEvaluation reports whether any evaluation belongs to a terminal
// that actually truncated the target suite. Token-integrity, trusted-
// comparison and comparison-family failures are diagnostic evidence and never
// stop the run, so they cannot explain why the quiz was skipped (same predicate
// as the progress terminal contract).
func hasTerminalEvaluation(evaluations []modelcheckprobe.Evaluation) bool {
	for _, evaluation := range evaluations {
		if terminal, _ := evaluation.Evidence["terminalFailure"].(bool); terminal && progressTerminalStopsRun(evaluation) {
			return true
		}
	}
	return false
}

// quizEvidenceExcludesScoring 与 summary.go 的请求失败豁免同口径：请求失败
// 或显式 excludedFromScoring 的项不参与扣分。
func quizEvidenceExcludesScoring(evidence map[string]any) bool {
	if evidence == nil {
		return false
	}
	excluded, _ := evidence["excludedFromScoring"].(bool)
	requestFailure, _ := evidence["requestFailure"].(bool)
	return excluded || requestFailure
}

// quizRequestFailureReason 把请求失败形态的证据组装为中文 reason：error 先
// 经 quizRequestFailurePhrase 翻译为短语，无短语时固定"请求未完成"；有重试
// 证据（retryMaxAttempts>0）时追加"（尝试 N/M 次）"，N=已试次数+1（最后一次
// 失败也计入），M=配置的最大尝试次数。
func quizRequestFailureReason(evidence map[string]any) string {
	reason := "请求未完成"
	if phrase := quizRequestFailurePhrase(evidence); phrase != "" {
		reason = "请求未完成：" + phrase
	}
	if maxAttempts := quizEvidenceNumber(evidence, "retryMaxAttempts"); maxAttempts > 0 {
		attempts := quizEvidenceNumber(evidence, "retryAttemptCount") + 1
		reason += fmt.Sprintf("（尝试 %d/%d 次）", attempts, maxAttempts)
	}
	return reason
}

// quizRequestFailurePhrase 把 modelcheckprobe 生成的 error 原文（probe.go 的
// "J3b ..." 分类）翻译为用户可读中文短语；error 缺失或为空返回空短语，未知
// 非空 error 保留原文，不吞掉上游信息。
func quizRequestFailurePhrase(evidence map[string]any) string {
	message, _ := evidence["error"].(string)
	switch message {
	case "":
		return ""
	case "J3b probe timed out":
		return "上游超时"
	case "J3b probe canceled":
		return "探针已取消"
	case "J3b upstream response read failed":
		return "上游响应读取失败"
	case "J3b upstream response exceeded limit":
		return "上游响应超限"
	case "J3b OAuth Codex response stream incomplete":
		return "OAuth Codex 响应流未完成"
	}
	if rest, ok := strings.CutPrefix(message, "J3b upstream request failed: "); ok {
		switch {
		case strings.Contains(rest, "gateway dispatch key-model admission busy"):
			return "上游请求失败：Key 模型并发槽已满（同账户同模型）"
		case strings.Contains(rest, "gateway dispatch key-model admission blocked"):
			return "上游请求失败：Key 模型运行态禁止前台请求（屏蔽或冷却中）"
		case strings.Contains(rest, "gateway dispatch account circuit admission blocked"):
			return "上游请求失败：账户电路短屏蔽中（同账户近期失败退避）"
		}
		return "上游请求失败：" + rest
	}
	if rest, ok := strings.CutPrefix(message, "J3b upstream returned HTTP "); ok {
		return "上游返回 HTTP " + rest
	}
	return message
}

// quizEvidenceNumber 安全读取证据中的数字：withRetryEvidence 运行时直写 int，
// JSON 还原后为 float64，两者都覆盖；缺失或非数字返回 0。
func quizEvidenceNumber(evidence map[string]any, key string) int {
	switch value := evidence[key].(type) {
	case int:
		return value
	case float64:
		return int(value)
	default:
		return 0
	}
}
