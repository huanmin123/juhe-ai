package modelcheckprobe

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// quizMaxOutputTokens is the per-hop output budget for both quiz requests.
// Answering and grading both need far more room than the 16-token probes.
const quizMaxOutputTokens = 1024

// answerExcerptLimit bounds the durable answer excerpt. It stays below the
// storage sanitize cap so the excerpt is never truncated again downstream.
const answerExcerptLimit = 400

// quizGradingInstructions is the fixed grading prompt for the second hop. It
// is sent in a brand-new isolated context that never carries the answer hop's
// message structure.
const quizGradingInstructions = "You are grading one answer against a reference answer. Respond with ONLY a JSON object {\"verdict\":\"pass\" or \"fail\",\"reason\":\"<short reason>\"}. pass means the answer matches the reference (same conclusion/result; wording may differ)."

// QuizQuestion is one owner-resolved approved bank question. Reference
// material flows only into the grading request and never into evidence.
type QuizQuestion struct {
	ID              string
	Title           string
	Question        string
	ReferenceAnswer string
	KeyPoints       []string
}

// RunQuizFamily executes the custom quiz family: each question is answered in
// one isolated context, then graded against its reference answer in a second
// fully isolated context. Any non-200 after the retry boundary is terminal for
// the whole family (family convention), and the reference answer never reaches
// evidence.
//
// 题库是唯一质量分来源（设计 §5.7）：每题等权，探针层不携带任何分值——逐题
// 只输出判定与说明，owner 侧按 passed/judged 聚合 0–100 百分比分。题目不可用
// （QuizRequested 但无可用题目）时输出单条 skipped 项，无分。
func RunQuizFamily(ctx context.Context, input Suite, timeout time.Duration) ([]Evaluation, error) {
	if len(input.QuizQuestions) == 0 {
		return []Evaluation{quizUnavailableEvaluation()}, nil
	}
	_, stream, err := input.probeMode()
	if err != nil {
		return nil, err
	}
	upstreamProtocol := input.UpstreamProtocol
	if upstreamProtocol == "" {
		upstreamProtocol = input.Protocol
	}
	upstreamMode := strings.TrimSpace(input.UpstreamEndpointMode)
	if upstreamMode == "" {
		upstreamMode = modelcheckprotocol.EndpointModeForProtocol(upstreamProtocol, stream)
	}
	run, familyTerminal := input.familyRunner(timeout)
	items := make([]Evaluation, 0, len(input.QuizQuestions))
	for index, question := range input.QuizQuestions {
		answerRequest, answerErr := input.tunedBasic(input.Model, question.Question, upstreamMode, stream, quizMaxOutputTokens, 0)
		if answerErr != nil {
			return nil, answerErr
		}
		answerRequest.ItemKey = "custom_quiz"
		answerResult, answerExecuteErr := run(ctx, answerRequest)
		if answerExecuteErr != nil {
			return nil, answerExecuteErr
		}
		if familyTerminal() {
			return appendTerminalQuizItems(items, quizRequestFailureEvaluation(question, answerResult), input.QuizQuestions[index+1:]), nil
		}
		if !quizAnswerHopUsable(answerResult) {
			// 作答跳非终态失败（200 错误信封/空 choices/空 content）不是家族
			// 终态，但错误信封或空文本不得冒充模型作答送裁判：按既有请求失败
			// 路径留证，不入分母，家族继续后续题目。
			if strings.TrimSpace(answerResult.ErrorMessage) == "" {
				answerResult.ErrorMessage = "J3b quiz answer hop produced no usable output"
			}
			items = append(items, quizRequestFailureEvaluation(question, answerResult))
			continue
		}
		gradeRequest, gradeErr := input.quizGradingRequest(question, answerResult.Output, upstreamProtocol, upstreamMode, stream)
		if gradeErr != nil {
			return nil, gradeErr
		}
		gradeRequest.ItemKey = "custom_quiz"
		gradeResult, gradeExecuteErr := run(ctx, gradeRequest)
		if gradeExecuteErr != nil {
			return nil, gradeExecuteErr
		}
		if familyTerminal() {
			return appendTerminalQuizItems(items, quizRequestFailureEvaluation(question, gradeResult), input.QuizQuestions[index+1:]), nil
		}
		if !quizJudgeHopUsable(gradeResult) {
			// 裁判跳与作答跳同口径：完整读取的非成功响应（200 错误信封、
			// 响应体超限、读中断）是请求失败，不得把空输出当成“模型判错”。
			// 家族仍在后续题目继续执行。
			if strings.TrimSpace(gradeResult.ErrorMessage) == "" {
				gradeResult.ErrorMessage = "J3b quiz judge hop produced no usable output"
			}
			items = append(items, quizRequestFailureEvaluation(question, gradeResult))
			continue
		}
		verdict, judgeReason, valid := parseQuizVerdict(gradeResult.Output)
		items = append(items, quizEvaluation(question, answerResult.Output, verdict, judgeReason, valid))
	}
	return items, nil
}

// quizUnavailableEvaluation 输出题库不可用的单条 skipped 项（QuizRequested
// 且配置题目无法解析/为空）：无分、不计入分母，owner 据此把 customQuiz 记为
// 题库不可用（skipReason=quiz_questions_unavailable）。
func quizUnavailableEvaluation() Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "reason": "quiz_questions_unavailable"}}
}

// appendTerminalQuizItems marks the produced items as part of an incomplete
// quiz family and appends the item that actually hit the retry boundary, plus
// one placeholder per configured question that was never attempted. Counting
// only produced items would under-report unjudged questions (3-question bank
// stopping at Q1 would claim 1 unjudged instead of 3); the placeholders also
// make every skipped question visible in the detail list.
//
// terminalFailure is reserved for the real failing item: it is the item that
// stopped the family and the only one whose attempts explain the termination.
// Earlier graded questions keep their verdict/reason and their scoring
// eligibility (only familyTerminal + evidenceInsufficient are appended), so a
// later audit can still see that the family was cut short without excluding
// the already-judged question from the denominator. Unattempted placeholders
// carry excludedFromScoring and never count as request failures.
func appendTerminalQuizItems(items []Evaluation, failing Evaluation, unattempted []QuizQuestion) []Evaluation {
	for index := range items {
		items[index] = incompleteQuizFamilyEvaluation(items[index])
	}
	failing = terminalFamilyEvaluation(failing)
	failing.Evidence["familyTerminal"] = true
	items = append(items, failing)
	for _, question := range unattempted {
		items = append(items, quizUnattemptedEvaluation(question))
	}
	return items
}

// quizUnattemptedEvaluation records a configured question that was never sent
// because an earlier question terminated the family. It is not a request
// failure (no request was made) and is excluded from the denominator, so it
// can never be counted by the timeout-penalty path.
func quizUnattemptedEvaluation(question QuizQuestion) Evaluation {
	return Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{
		"questionId":           question.ID,
		"questionTitle":        question.Title,
		"reason":               "题库家族已在前序题目终止，本题未执行",
		"unattempted":          true,
		"familyTerminal":       true,
		"evidenceInsufficient": true,
		"excludedFromScoring":  true,
	}}
}

// incompleteQuizFamilyEvaluation marks a question that completed before a
// later question terminated the family. It must not carry terminalFailure or a
// synthetic requestFailure: both would make the UI/terminal point at the wrong
// question. Existing genuine request-failure flags are preserved. 判定完成的
// 题保留计分资格（不追加 excludedFromScoring）：只标记家族未完整，owner 分母
// 仍计入该题（设计 §5.7 部分终止的逐题归属）。
func incompleteQuizFamilyEvaluation(item Evaluation) Evaluation {
	evidence := make(map[string]any, len(item.Evidence)+2)
	for key, value := range item.Evidence {
		evidence[key] = value
	}
	evidence["familyTerminal"] = true
	evidence["evidenceInsufficient"] = true
	if item.Status == "passed" {
		// A partial family must never look complete merely because the
		// questions before the terminal failure happened to pass.
		item.Status = "warning"
	}
	item.Evidence = evidence
	return item
}

// quizGradingRequest builds the second hop: a brand-new request that carries
// the question, the model's own answer text, and the reference answer, with
// the fixed grading instructions mapped to the protocol's system slot.
func (s Suite) quizGradingRequest(question QuizQuestion, answer string, protocol modelcheckprotocol.Protocol, mode string, stream bool) (Request, error) {
	request, err := s.tunedBasic(s.Model, quizGradingPrompt(question, answer), mode, stream, quizMaxOutputTokens, 0)
	if err != nil {
		return Request{}, err
	}
	return applyQuizGradingInstructions(request, protocol, quizGradingInstructions)
}

// quizGradingPrompt 拼装裁判跳的题面+回答+参考答案+要点正文。题库裁判与
// 提交门禁诊断（quizdiagnosis.go）共用同一正文结构，指令由调用方按用途
// 经 applyQuizGradingInstructions 注入协议槽位。
func quizGradingPrompt(question QuizQuestion, answer string) string {
	var builder strings.Builder
	builder.WriteString("Question:\n")
	builder.WriteString(question.Question)
	builder.WriteString("\n\nAnswer to grade:\n")
	builder.WriteString(answer)
	builder.WriteString("\n\nReference answer:\n")
	builder.WriteString(question.ReferenceAnswer)
	if len(question.KeyPoints) > 0 {
		builder.WriteString("\n\nGrading key points:\n")
		for _, point := range question.KeyPoints {
			builder.WriteString("- ")
			builder.WriteString(point)
			builder.WriteString("\n")
		}
	}
	return builder.String()
}

// applyQuizGradingInstructions places the grading instructions into the
// protocol's system slot so every provider receives the same JSON contract
// without relying on protocol-specific structured output modes.
func applyQuizGradingInstructions(request Request, protocol modelcheckprotocol.Protocol, instructions string) (Request, error) {
	var payload map[string]any
	if err := json.Unmarshal(request.Body, &payload); err != nil {
		return Request{}, err
	}
	switch protocol {
	case modelcheckprotocol.ProtocolOpenAIResponses:
		payload["instructions"] = instructions
	case modelcheckprotocol.ProtocolOpenAIChat:
		messages, _ := payload["messages"].([]any)
		payload["messages"] = append([]any{map[string]any{"role": "system", "content": instructions}}, messages...)
	case modelcheckprotocol.ProtocolAnthropic:
		payload["system"] = instructions
	case modelcheckprotocol.ProtocolGeminiNative:
		payload["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": instructions}}}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Request{}, err
	}
	request.Body = body
	return request, nil
}

// parseQuizVerdict extracts the deterministic verdict from a 200 grading
// response. Malformed JSON or a non pass/fail verdict is reported invalid; per
// the structured-output convention a 200 is never retried.
func parseQuizVerdict(output string) (verdict, judgeReason string, valid bool) {
	value := parseJSONObject(output)
	if value == nil {
		return "invalid", "", false
	}
	text, _ := value["verdict"].(string)
	reason, _ := value["reason"].(string)
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "pass":
		return "pass", reason, true
	case "fail":
		return "fail", reason, true
	default:
		return "invalid", reason, false
	}
}

// quizEvaluation projects one graded question. The reference answer and key
// points are deliberately excluded from evidence. 逐题等权：不携带分值，owner
// 按 verdict 聚合（passed=1 / failed=1）。
func quizEvaluation(question QuizQuestion, answer, verdict, judgeReason string, valid bool) Evaluation {
	evidence := map[string]any{
		"questionId":    question.ID,
		"questionTitle": question.Title,
		"verdict":       verdict,
		"answerExcerpt": answerExcerpt(answer),
	}
	status := "failed"
	reason := "模型未能输出有效对比判定"
	if valid && verdict == "pass" {
		status = "passed"
		reason = "模型自对比判定通过"
	} else if valid && verdict == "fail" {
		reason = "模型自对比判定不符"
	}
	if valid && strings.TrimSpace(judgeReason) != "" {
		reason = strings.TrimSpace(judgeReason)
	}
	evidence["reason"] = reason
	return Evaluation{Kind: "custom_quiz", Status: status, Evidence: evidence}
}

// quizAnswerHopUsable 判断作答跳结果可否送裁判：要求完整（非 Incomplete）
// 的成功响应且产出非空作答文本。200 错误信封（Success=false）、传输截断
// （Incomplete）与空 choices/空 content（Output 为空）均按非终态请求失败
// 处理，不得把错误信封或空文本冒充模型作答进入裁判（家族终态由调用方的
// familyTerminal 门先行拦截，此处只收窄非终态失败）。
func quizAnswerHopUsable(result Result) bool {
	return result.Success && !result.Incomplete && strings.TrimSpace(result.Output) != ""
}

// quizJudgeHopUsable 判断裁判跳结果是否具备判定语义：完整读取的成功响应，
// 且不是响应体超限。空 Output 仍是“模型未输出有效判定”，由
// parseQuizVerdict 归为 invalid 判定失败；而响应超限/错误信封/读中断属于
// 请求失败，不能按答错计入（设计 §1.2、§5.7）。
func quizJudgeHopUsable(result Result) bool {
	return result.Success && !result.Incomplete && !isResponseLimitFailure(result)
}

// quizRequestFailureEvaluation keeps the request-failure convention for a hop
// that exhausted the retry boundary: skipped, request-failure evidence, never
// a judged failure. 未判定题不进分母；超时处罚开启且本项为超时终态
// （IsTimeoutPenaltyEvidence）时由 owner/summary 按失败计入已判定题。
func quizRequestFailureEvaluation(question QuizQuestion, result Result) Evaluation {
	evidence := map[string]any{
		"questionId":           question.ID,
		"questionTitle":        question.Title,
		"success":              false,
		"requestFailure":       true,
		"excludedFromScoring":  true,
		"evidenceInsufficient": true,
		"httpStatus":           result.HTTPStatus,
	}
	if result.ErrorMessage != "" {
		evidence["error"] = result.ErrorMessage
	}
	// BUG-0292：截断已读的部分作答文本只作证据留存（对齐 BUG-0287 部分体
	// 保留精神），不参与判分，也绝不冒充完整答案进入裁判。本函数两跳共用：
	// 裁判跳截断时摘录的是裁判输出的 JSON 碎片，并非模型作答文本。
	if strings.TrimSpace(result.Output) != "" {
		evidence["answerExcerpt"] = answerExcerpt(result.Output)
	}
	return withRetryEvidence(Evaluation{Kind: "custom_quiz", Status: "skipped", Evidence: evidence}, result)
}

func answerExcerpt(answer string) string {
	runes := []rune(strings.TrimSpace(answer))
	if len(runes) > answerExcerptLimit {
		return string(runes[:answerExcerptLimit])
	}
	return string(runes)
}
