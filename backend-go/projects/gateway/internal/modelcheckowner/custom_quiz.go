package modelcheckowner

import (
	"context"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckquestionbank"
)

// QuestionBankReader 是运行时解析题库题目的最小端口：把配置里的
// customQuestionIds 解析为完整题目集合。
// *modelcheckquestionbank.Store 满足该接口；测试用 fake 实现。
type QuestionBankReader interface {
	ListByIDs(ctx context.Context, ids []string, status string) ([]modelcheckquestionbank.Question, error)
}

var _ QuestionBankReader = (*modelcheckquestionbank.Store)(nil)

// resolveQuizQuestions 把配置的题目 id 解析为题库家族入参。返回的第一个
// 值是 QuizRequested：只要配置了题目 id 即为 true（解析后可能为空——全部
// 失效或端口缺失时仍置 true，让家族产出 quiz_questions_unavailable 的
// skipped 项）。配置完整性：只要任一配置 ID 未解析为 approved 题目（已删除、
// 被驳回或缺失），整轮题库不可用，返回空题集，不按剩余可用题悄悄缩小分母；
// 题库读取失败是运行时自身依赖故障，按 fail-closed 返回错误终止本次运行。
func resolveQuizQuestions(ctx context.Context, reader QuestionBankReader, configuredIds []string) (bool, []modelcheckprobe.QuizQuestion, error) {
	if len(configuredIds) == 0 {
		return false, nil, nil
	}
	questions := make([]modelcheckprobe.QuizQuestion, 0, len(configuredIds))
	if reader == nil {
		return true, nil, nil
	}
	resolved, err := reader.ListByIDs(ctx, configuredIds, modelcheckquestionbank.StatusApproved)
	if err != nil {
		return true, nil, err
	}
	byID := make(map[string]modelcheckquestionbank.Question, len(resolved))
	for _, question := range resolved {
		if question.ID != "" {
			byID[question.ID] = question
		}
	}
	for _, id := range configuredIds {
		question, ok := byID[id]
		if !ok {
			// 任一配置 ID 缺失/失效：整轮题库不可用，不缩小分母。
			return true, nil, nil
		}
		questions = append(questions, modelcheckprobe.QuizQuestion{
			ID:              question.ID,
			Title:           question.Title,
			Question:        question.QuestionText,
			ReferenceAnswer: question.ReferenceAnswer,
			KeyPoints:       question.KeyPoints,
		})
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
	if modelcheckprobe.UnscopedKindForOwner(evaluation.Kind) == "custom_quiz" {
		return customQuizItemKey(evaluation.Evidence)
	}
	return evaluation.Kind
}

// quizAggregateItem 是 resultSummary.customQuiz.items[] 的元素契约：
// verdict 取 passed/failed/unavailable，reason 与证据一致（中文）。reason
// 组装前提：纯请求失败证据（quizRequestFailureEvaluation 生成）没有 reason
// 键，reason 由 error/重试证据现场翻译为"请求未完成：…"；reason 非空时永远
// 优先。超时按失败计入的题 timeoutPenalized=true 且不再排除计分；家族终止前
// 已判题保留 verdict/reason，只追加 familyTerminal/evidenceInsufficient；
// 终止后的未尝试题 unattempted=true 且 excludedFromScoring=true。
type quizAggregateItem struct {
	QuestionID          string `json:"questionId"`
	Title               string `json:"title"`
	Verdict             string `json:"verdict"`
	Reason              string `json:"reason"`
	ExcludedFromScoring bool   `json:"excludedFromScoring"`
	TimeoutPenalized    bool   `json:"timeoutPenalized,omitempty"`
	FamilyTerminal      bool   `json:"familyTerminal,omitempty"`
	Unattempted         bool   `json:"unattempted,omitempty"`
}

// quizAggregate 是 resultSummary.customQuiz 的形状：
// { enabled, executed, scoreAvailable, scoreComplete, configuredCount,
//
//	judgedCount, passedCount, failedCount, unjudgedCount,
//	timeoutPenalizedUnjudgedCount, score:number|null, skipReason?, items[] }。
//
// 题库是唯一质量分来源：每题等权，score=round(100*passed/judged)，无分时
// score 为 JSON null（不省略）。
type quizAggregate struct {
	Enabled                       bool                `json:"enabled"`
	Executed                      bool                `json:"executed"`
	ScoreAvailable                bool                `json:"scoreAvailable"`
	ScoreComplete                 bool                `json:"scoreComplete"`
	ConfiguredCount               int                 `json:"configuredCount"`
	JudgedCount                   int                 `json:"judgedCount"`
	PassedCount                   int                 `json:"passedCount"`
	FailedCount                   int                 `json:"failedCount"`
	UnjudgedCount                 int                 `json:"unjudgedCount"`
	TimeoutPenalizedUnjudgedCount int                 `json:"timeoutPenalizedUnjudgedCount"`
	Score                         *int                `json:"score"`
	SkipReason                    string              `json:"skipReason,omitempty"`
	Items                         []quizAggregateItem `json:"items"`
}

// buildCustomQuizSummary 兼容既有调用：配置题数由题项去重推导（同 questionId
// 只算一题；无 questionId 的单项按一题计）。运行时必须使用显式
// buildCustomQuizSummaryWithConfig，把冻结的配置题数传进来。
func buildCustomQuizSummary(evaluations []modelcheckprobe.Evaluation, quizRequested bool) (quizAggregate, bool) {
	return buildCustomQuizSummaryWithTimeoutPenalty(evaluations, quizRequested, false)
}

func buildCustomQuizSummaryWithTimeoutPenalty(evaluations []modelcheckprobe.Evaluation, quizRequested bool, timeoutPenalty bool) (quizAggregate, bool) {
	return buildCustomQuizSummaryWithConfig(evaluations, quizRequested, inferConfiguredQuizCount(evaluations), timeoutPenalty)
}

func inferConfiguredQuizCount(evaluations []modelcheckprobe.Evaluation) int {
	seen := map[string]bool{}
	itemCount := 0
	for _, evaluation := range evaluations {
		if modelcheckprobe.UnscopedKindForOwner(evaluation.Kind) != "custom_quiz" {
			continue
		}
		itemCount++
		if evaluation.Evidence != nil {
			if questionID, _ := evaluation.Evidence["questionId"].(string); strings.TrimSpace(questionID) != "" {
				seen[questionID] = true
			}
		}
	}
	if len(seen) > 0 {
		return len(seen)
	}
	return itemCount
}

// buildCustomQuizSummaryWithConfig 聚合题库环节小计。configuredCount 是本次
// 运行冻结的配置题数（必须等于请求的 customQuestionIds 数量）。
// 第二返回值为 false 表示本次运行未配置题库（家族未执行），调用方不得写
// customQuiz 键。
//
// 计分口径（judged/passed/failed/score/scoreComplete/timeoutPenalized）唯一
// 事实源是 modelcheckprobe.AggregateQuizWithConfigured；本函数只做展示字段
// （verdict/reason/title）与 skipReason 组装，不再自行重算分数。
func buildCustomQuizSummaryWithConfig(evaluations []modelcheckprobe.Evaluation, quizRequested bool, configuredCount int, timeoutPenalty bool) (quizAggregate, bool) {
	if !quizRequested {
		return quizAggregate{}, false
	}
	if configuredCount < 0 {
		configuredCount = 0
	}
	scoring := modelcheckprobe.AggregateQuizWithConfigured(evaluations, timeoutPenalty, configuredCount)
	aggregate := quizAggregate{
		Enabled:                       true,
		Executed:                      scoring.Judged > 0,
		ScoreAvailable:                scoring.ScoreAvailable,
		ScoreComplete:                 scoring.ScoreComplete,
		ConfiguredCount:               scoring.Configured,
		JudgedCount:                   scoring.Judged,
		PassedCount:                   scoring.Passed,
		FailedCount:                   scoring.Failed,
		UnjudgedCount:                 scoring.Unjudged,
		TimeoutPenalizedUnjudgedCount: scoring.TimeoutPenalized,
		Items:                         []quizAggregateItem{},
	}
	if scoring.ScoreAvailable {
		score := scoring.Score
		aggregate.Score = &score
	}
	decisionIndex := 0
	for _, evaluation := range evaluations {
		if strings.HasPrefix(strings.TrimSpace(evaluation.Kind), "trusted_comparison.") {
			continue
		}
		if modelcheckprobe.UnscopedKindForOwner(evaluation.Kind) != "custom_quiz" {
			continue
		}
		if decisionIndex >= len(scoring.Items) {
			break
		}
		decision := scoring.Items[decisionIndex]
		decisionIndex++
		item := quizAggregateItem{QuestionID: decision.QuestionID, Verdict: "unavailable"}
		requestFailure := false
		if evaluation.Evidence != nil {
			item.Title, _ = evaluation.Evidence["questionTitle"].(string)
			reason, _ := evaluation.Evidence["reason"].(string)
			requestFailure, _ = evaluation.Evidence["requestFailure"].(bool)
			if requestFailure && strings.TrimSpace(reason) == "" {
				item.Reason = quizRequestFailureReason(evaluation.Evidence)
			} else {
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
			item.FamilyTerminal, _ = evaluation.Evidence["familyTerminal"].(bool)
			item.Unattempted, _ = evaluation.Evidence["unattempted"].(bool)
		}
		// 计分态（排除/超时按失败计入）由聚合唯一事实源给出；展示 verdict
		// 保留证据原文，便于历史与诊断阅读。
		if decision.TimeoutPenalized {
			item.Verdict = "failed"
			item.ExcludedFromScoring = false
			item.TimeoutPenalized = true
		} else {
			item.ExcludedFromScoring = decision.Excluded
		}
		aggregate.Items = append(aggregate.Items, item)
	}
	if scoring.Unavailable {
		aggregate.SkipReason = "quiz_questions_unavailable"
	} else if len(aggregate.Items) == 0 && scoring.Judged == 0 {
		aggregate.SkipReason = "not_reached"
		if hasTerminalEvaluation(evaluations) {
			aggregate.SkipReason = "prior_terminal_failure"
		}
	}
	return aggregate, true
}

// hasTerminalEvaluation reports whether any evaluation belongs to a terminal
// that actually truncated the target suite. Trusted-comparison and comparison-
// family failures are diagnostic evidence and never stop the run, so they
// cannot explain why the quiz was skipped (same predicate as the progress
// terminal contract).
func hasTerminalEvaluation(evaluations []modelcheckprobe.Evaluation) bool {
	for _, evaluation := range evaluations {
		if terminal, _ := evaluation.Evidence["terminalFailure"].(bool); terminal && progressTerminalStopsRun(evaluation) {
			return true
		}
	}
	return false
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
	if rest, ok := strings.CutPrefix(message, "J3b returned HTTP "); ok {
		return "上游返回 HTTP " + rest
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
