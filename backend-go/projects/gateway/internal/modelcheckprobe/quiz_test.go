package modelcheckprobe

// quiz_test.go 覆盖题库测试家族：每题等权计分契约（探针层不携带分值，owner
// 按 passed/judged 聚合）、quick/full 家族位置、顶层门禁、判定、两跳上下文
// 隔离与 SummarizeChecks 题库聚合扩展。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

const (
	quizTestQuestionText  = "quiz-question-求半径为-r-的圆面积"
	quizTestReferenceText = "quiz-reference-面积等于-pi-乘-r-平方"
	quizTestKeyPoint      = "quiz-keypoint-必须提到圆周率"
	quizTestAnswerText    = "quiz-answer-圆的面积是-pi-r-平方"
)

func quizTestQuestions() []QuizQuestion {
	return []QuizQuestion{
		{ID: "quiz-1", Title: "题目一", Question: quizTestQuestionText + "-one", ReferenceAnswer: quizTestReferenceText + "-one", KeyPoints: []string{quizTestKeyPoint + "-one"}},
		{ID: "quiz-2", Title: "题目二", Question: quizTestQuestionText + "-two", ReferenceAnswer: quizTestReferenceText + "-two"},
	}
}

// quizTransport 按 body 特征分发：含 "Reference answer:" 的是对比跳，含题面
// 特征的是作答跳，其余是核心探针。响应格式按请求 path 区分 chat/responses。
type quizTransport struct {
	bodies                 []string
	gradeOutput            string
	gradeStatus            int
	failAnswerWhenContains string
	// answerOutput 覆盖作答跳的输出文本（空串回退 quizTestAnswerText），
	// 供诊断回答上限用例构造超长回答。
	answerOutput   string
	answerRequests int
	gradeRequests  int
}

func (t *quizTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	t.bodies = append(t.bodies, text)
	var payload struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &payload)
	output, status := "OK-MODEL-CHECK", http.StatusOK
	switch {
	case strings.Contains(text, "Reference answer:"):
		t.gradeRequests++
		output, status = t.gradeOutput, t.gradeStatus
	case strings.Contains(text, quizTestQuestionText):
		t.answerRequests++
		output = quizTestAnswerText
		if t.answerOutput != "" {
			output = t.answerOutput
		}
		if t.failAnswerWhenContains != "" && strings.Contains(text, t.failAnswerWhenContains) {
			status = http.StatusServiceUnavailable
			output = ""
		}
	case strings.Contains(text, "CROSS-MODEL-OK"):
		output = "CROSS-MODEL-OK"
	}
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK {
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"stage failure"}}`)), Request: request}, nil
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	if strings.Contains(request.URL.Path, "/responses") {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"` + payload.Model + `","output_text":` + string(encoded) + `,"usage":{"total_tokens":2}}`)), Request: request}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"` + payload.Model + `","choices":[{"message":{"content":` + string(encoded) + `}}],"usage":{"total_tokens":2}}`)), Request: request}, nil
}

func quizTestSuite(profile string, transport *quizTransport) Suite {
	return Suite{
		Endpoint: "https://quiz.example",
		Client:   &http.Client{Transport: transport},
		Model:    "quiz-test-model",
		Profile:  profile,
		Protocol: modelcheckprotocol.ProtocolOpenAIChat,
		Retry:    RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
	}
}

func findQuizItems(items []Evaluation) []Evaluation {
	result := make([]Evaluation, 0, 3)
	for _, item := range items {
		if unscopedKind(item.Kind) == "custom_quiz" {
			result = append(result, item)
		}
	}
	return result
}

func TestRunSuiteQuizFamilyRunsLastInQuick(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	quizItems := findQuizItems(items)
	if len(quizItems) != 2 {
		t.Fatalf("quiz items=%+v all=%+v", quizItems, items)
	}
	if items[len(items)-1].Kind != "custom_quiz" || items[len(items)-2].Kind != "custom_quiz" || unscopedKind(items[len(items)-3].Kind) != "usage_shape" {
		t.Fatalf("quiz family must run last: kinds=%v", evaluationKinds(items))
	}
	for _, item := range quizItems {
		if item.Status != "passed" || item.Evidence["verdict"] != "pass" {
			t.Fatalf("expected passed quiz item without any score fields: %+v", item)
		}
		for _, key := range []string{"score", "maxScore"} {
			if _, exists := item.Evidence[key]; exists {
				t.Fatalf("quiz evidence must not carry numeric score key %q: %+v", key, item.Evidence)
			}
		}
	}
}

func TestRunSuiteQuizFamilyRunsLastInFull(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("full", transport)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	quizItems := findQuizItems(items)
	if len(quizItems) != 2 {
		t.Fatalf("quiz items=%+v all=%+v", quizItems, items)
	}
	if items[len(items)-1].Kind != "custom_quiz" || items[len(items)-2].Kind != "custom_quiz" || unscopedKind(items[len(items)-3].Kind) != "usage_shape" {
		t.Fatalf("quiz family must run last in full: kinds=%v", evaluationKinds(items))
	}
}

func evaluationKinds(items []Evaluation) []string {
	kinds := make([]string, 0, len(items))
	for _, item := range items {
		kinds = append(kinds, item.Kind)
	}
	return kinds
}

func TestRunSuiteQuizNotRunForNestedTrustedComparison(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	// 模拟可信对比递归调用的嵌套套件形态：Prefix 非空且带着题目配置。
	suite.Prefix = "trusted_comparison"
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if quizItems := findQuizItems(items); len(quizItems) != 0 {
		t.Fatalf("nested suite must not run quiz family: %+v", quizItems)
	}
	if transport.answerRequests != 0 || transport.gradeRequests != 0 {
		t.Fatalf("nested suite must not issue quiz requests: answer=%d grade=%d", transport.answerRequests, transport.gradeRequests)
	}
}

func TestRunSuiteQuizNotRunWhenNotRequested(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	// 题目已解析但配置未启用题库环节：不得产生任何题库项或请求。
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if quizItems := findQuizItems(items); len(quizItems) != 0 {
		t.Fatalf("unrequested quiz family must stay silent: %+v", quizItems)
	}
	if transport.answerRequests != 0 || transport.gradeRequests != 0 {
		t.Fatalf("unrequested quiz family must not issue requests: answer=%d grade=%d", transport.answerRequests, transport.gradeRequests)
	}
}

func TestRunSuiteQuizSkipsWhenQuestionsUnavailable(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	suite.QuizRequested = true
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	quizItems := findQuizItems(items)
	if len(quizItems) != 1 {
		t.Fatalf("expected one unavailable quiz item: %+v", quizItems)
	}
	item := quizItems[0]
	if item.Status != "skipped" {
		t.Fatalf("unavailable quiz item=%+v", item)
	}
	if item.Evidence["excludedFromScoring"] != true || item.Evidence["evidenceInsufficient"] != true || item.Evidence["reason"] != "quiz_questions_unavailable" {
		t.Fatalf("unavailable quiz evidence=%+v", item.Evidence)
	}
	if transport.answerRequests != 0 || transport.gradeRequests != 0 {
		t.Fatalf("unavailable quiz family must not issue requests")
	}
}

func TestRunQuizFamilyGradesVerdicts(t *testing.T) {
	transport := &quizTransport{
		gradeOutput: `{"verdict":"fail","reason":"答案不符"}`,
	}
	// 单题家族：分别验证 pass / fail / invalid 三种判定。pass 题先跑。
	passTransport := &quizTransport{gradeOutput: `前置说明 {"verdict":"PASS","reason":"结论一致"}`}
	questions := []QuizQuestion{{ID: "quiz-1", Title: "题目一", Question: quizTestQuestionText, ReferenceAnswer: quizTestReferenceText}}
	passItems, err := RunQuizFamily(context.Background(), func() Suite {
		suite := quizTestSuite("quick", passTransport)
		suite.QuizQuestions = questions
		return suite
	}(), time.Second)
	if err != nil || len(passItems) != 1 {
		t.Fatalf("items=%+v err=%v", passItems, err)
	}
	if passItems[0].Status != "passed" {
		t.Fatalf("pass item=%+v", passItems[0])
	}
	if passItems[0].Evidence["verdict"] != "pass" || passItems[0].Evidence["reason"] != "结论一致" {
		t.Fatalf("pass evidence=%+v", passItems[0].Evidence)
	}

	failItems, err := RunQuizFamily(context.Background(), func() Suite {
		suite := quizTestSuite("quick", transport)
		suite.QuizQuestions = questions
		return suite
	}(), time.Second)
	if err != nil || len(failItems) != 1 {
		t.Fatalf("items=%+v err=%v", failItems, err)
	}
	if failItems[0].Status != "failed" {
		t.Fatalf("fail item=%+v", failItems[0])
	}
	if failItems[0].Evidence["verdict"] != "fail" || failItems[0].Evidence["reason"] != "答案不符" {
		t.Fatalf("fail evidence=%+v", failItems[0].Evidence)
	}

	invalidTransport := &quizTransport{gradeOutput: `模型拒绝输出结构化判定`}
	invalidItems, err := RunQuizFamily(context.Background(), func() Suite {
		suite := quizTestSuite("quick", invalidTransport)
		suite.QuizQuestions = questions
		return suite
	}(), time.Second)
	if err != nil || len(invalidItems) != 1 {
		t.Fatalf("items=%+v err=%v", invalidItems, err)
	}
	if invalidItems[0].Status != "failed" {
		t.Fatalf("invalid item=%+v", invalidItems[0])
	}
	if invalidItems[0].Evidence["verdict"] != "invalid" || invalidItems[0].Evidence["reason"] != "模型未能输出有效对比判定" {
		t.Fatalf("invalid evidence=%+v", invalidItems[0].Evidence)
	}
}

func TestRunQuizFamilyTerminalStopsFamily(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`, failAnswerWhenContains: "-two"}
	suite := quizTestSuite("quick", transport)
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("terminal family must stop after the failing question: %+v", items)
	}
	first := items[0]
	if first.Status != "warning" {
		t.Fatalf("completed pass item must degrade to warning: %+v", first)
	}
	// 前序题只标记家族未完整（familyTerminal + evidenceInsufficient），保留
	// 计分资格——不得追加 excludedFromScoring 把已判定题踢出分母，也不能
	// 冒充真正的终止题：terminalFailure / requestFailure 都会让详情和终端
	// 把 Q1 说成“在此终止/请求失败”。
	if first.Evidence["familyTerminal"] != true || first.Evidence["evidenceInsufficient"] != true {
		t.Fatalf("incomplete family item evidence=%+v", first.Evidence)
	}
	if first.Evidence["excludedFromScoring"] == true || first.Evidence["terminalFailure"] == true || first.Evidence["requestFailure"] == true {
		t.Fatalf("completed item must keep scoring eligibility and carry no terminal/request failure: %+v", first.Evidence)
	}
	if first.Evidence["verdict"] != "pass" || first.Evidence["reason"] != "对" {
		t.Fatalf("completed item must keep its verdict/reason: %+v", first.Evidence)
	}
	second := items[1]
	if second.Status != "skipped" {
		t.Fatalf("failing question must stay skipped: %+v", second)
	}
	if second.Evidence["familyTerminal"] != true || second.Evidence["requestFailure"] != true || second.Evidence["excludedFromScoring"] != true || second.Evidence["terminalFailure"] != true || second.Evidence["httpStatus"] != http.StatusServiceUnavailable {
		t.Fatalf("failing question evidence=%+v", second.Evidence)
	}
	// 第 1 题两跳 + 第 2 题作答跳 3 次重试；第 2 题不得再有对比跳。
	if transport.gradeRequests != 1 {
		t.Fatalf("grade requests=%d want=1", transport.gradeRequests)
	}
}

func TestRunQuizFamilyKeepsHopsIsolated(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	suite.QuizQuestions = quizTestQuestions()[:1]
	if _, err := RunQuizFamily(context.Background(), suite, time.Second); err != nil {
		t.Fatal(err)
	}
	if len(transport.bodies) != 2 {
		t.Fatalf("expected exactly two hop requests: %d", len(transport.bodies))
	}
	answerBody, gradeBody := transport.bodies[0], transport.bodies[1]
	if !strings.Contains(answerBody, quizTestQuestionText) {
		t.Fatalf("answer hop must carry the raw question: %s", answerBody)
	}
	for _, forbidden := range []string{quizTestReferenceText, quizTestKeyPoint, "Reference answer:", "Grading key points:", quizGradingInstructions, "verdict"} {
		if strings.Contains(answerBody, forbidden) {
			t.Fatalf("answer hop must not carry reference material %q: %s", forbidden, answerBody)
		}
	}
	for _, required := range []string{quizTestQuestionText, quizTestAnswerText, quizTestReferenceText, quizTestKeyPoint, "Reference answer:", "Grading key points:"} {
		if !strings.Contains(gradeBody, required) {
			t.Fatalf("grade hop must carry %q: %s", required, gradeBody)
		}
	}
	var gradePayload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(gradeBody), &gradePayload); err != nil {
		t.Fatal(err)
	}
	// 全新独立上下文：仅 system + user 两条消息，无作答跳的消息结构。
	if len(gradePayload.Messages) != 2 || gradePayload.Messages[0].Role != "system" || gradePayload.Messages[1].Role != "user" {
		t.Fatalf("grade hop messages=%+v", gradePayload.Messages)
	}
	if gradePayload.Messages[0].Content != quizGradingInstructions {
		t.Fatalf("grade hop system instructions=%q", gradePayload.Messages[0].Content)
	}
}

func TestApplyQuizGradingInstructionsPerProtocol(t *testing.T) {
	cases := []struct {
		protocol modelcheckprotocol.Protocol
		check    func(payload map[string]any) bool
	}{
		{modelcheckprotocol.ProtocolOpenAIResponses, func(payload map[string]any) bool { return payload["instructions"] == quizGradingInstructions }},
		{modelcheckprotocol.ProtocolOpenAIChat, func(payload map[string]any) bool {
			messages, _ := payload["messages"].([]any)
			if len(messages) != 2 {
				return false
			}
			system, _ := messages[0].(map[string]any)
			return system["role"] == "system" && system["content"] == quizGradingInstructions
		}},
		{modelcheckprotocol.ProtocolAnthropic, func(payload map[string]any) bool { return payload["system"] == quizGradingInstructions }},
		{modelcheckprotocol.ProtocolGeminiNative, func(payload map[string]any) bool {
			instruction, _ := payload["systemInstruction"].(map[string]any)
			parts, _ := instruction["parts"].([]any)
			if len(parts) != 1 {
				return false
			}
			part, _ := parts[0].(map[string]any)
			return part["text"] == quizGradingInstructions
		}},
	}
	for _, testCase := range cases {
		request, err := tunedBasicTestRequest(testCase.protocol)
		if err != nil {
			t.Fatal(err)
		}
		request, err = applyQuizGradingInstructions(request, testCase.protocol, quizGradingInstructions)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			t.Fatal(err)
		}
		if !testCase.check(payload) {
			t.Fatalf("protocol %q payload=%+v", testCase.protocol, payload)
		}
	}
}

func tunedBasicTestRequest(protocol modelcheckprotocol.Protocol) (Request, error) {
	suite := Suite{Model: "quiz-test-model", Protocol: protocol}
	return suite.tunedBasic("quiz-test-model", "quiz prompt", modelcheckprotocol.EndpointModeForProtocol(protocol, false), false, quizMaxOutputTokens, 0)
}

func TestRunQuizFamilyUsesBoundedOutputBudget(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	suite.QuizQuestions = quizTestQuestions()[:1]
	if _, err := RunQuizFamily(context.Background(), suite, time.Second); err != nil {
		t.Fatal(err)
	}
	for _, body := range transport.bodies {
		if !strings.Contains(body, `"max_tokens":1024`) {
			t.Fatalf("quiz hop must request %d output tokens: %s", quizMaxOutputTokens, body)
		}
	}
}

func TestRunQuizFamilyEvidenceNeverCarriesReferenceMaterial(t *testing.T) {
	transport := &quizTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizTestSuite("quick", transport)
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		encoded, err := json.Marshal(item.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		text := string(encoded)
		if strings.Contains(text, quizTestReferenceText) || strings.Contains(text, quizTestKeyPoint) {
			t.Fatalf("quiz evidence leaked reference material: %s", text)
		}
		excerpt, _ := item.Evidence["answerExcerpt"].(string)
		if len([]rune(excerpt)) > answerExcerptLimit {
			t.Fatalf("answer excerpt too long: %d", len([]rune(excerpt)))
		}
		if item.Evidence["questionId"] == "" || item.Evidence["questionTitle"] == "" {
			t.Fatalf("quiz evidence missing question identity: %+v", item.Evidence)
		}
	}
}

// quizBaseChecks 提供最小合法背景（核心协议门通过），供题库聚合用例复用；
// 缺失的必需辅助项按“不适用不算缺失”处理，不影响题库分聚合断言。
func quizBaseChecks() []Evaluation {
	return []Evaluation{passedBasicItem()}
}

// ---- SummarizeChecks 题库唯一质量分聚合 ----

func TestSummarizeChecksQuizSingleFailedQuestionDropsScoreToZero(t *testing.T) {
	checks := append(quizBaseChecks(), quizFailedItem("q1"))
	got := SummarizeChecks(checks, false, "full")
	if got.Score != 0 || got.MaxScore != 100 || got.ScoreBasis != "custom_quiz" || !got.ScoreAvailable || !got.ScoreComplete || got.Level != "suspicious" {
		t.Fatalf("single failed question must zero the quiz score: %+v", got)
	}
}

func TestSummarizeChecksQuizEqualWeightAcrossQuestionCount(t *testing.T) {
	// 3 题对 2：66.67 → 67（整数半入），uncertain（<78）。
	checks := append(quizBaseChecks(), quizPassedItem("q1"), quizPassedItem("q2"), quizFailedItem("q3"))
	got := SummarizeChecks(checks, false, "full")
	if got.Score != 67 || got.Level != "uncertain" || !got.ScoreComplete {
		t.Fatalf("two-of-three must round half-up to 67: %+v", got)
	}
}

func TestSummarizeChecksQuizTerminalFamilyNotJudged(t *testing.T) {
	checks := append(quizBaseChecks(), quizRequestFailureItem("q1"))
	got := SummarizeChecks(checks, false, "full")
	if got.ScoreAvailable || got.Score != 0 || got.Level != "uncertain" {
		t.Fatalf("terminal quiz family must stay out of the denominator: %+v", got)
	}
	// 非超时请求失败即使开启超时处罚也不得按失败计入。
	penalized := SummarizeChecksWithTimeoutPenalty(checks, false, "full", true)
	if penalized.ScoreAvailable || penalized.Level != "uncertain" {
		t.Fatalf("non-timeout request failure must stay unjudged with penalty on: %+v", penalized)
	}
}

func TestSummarizeChecksQuizUnavailableKeepsScoreEmpty(t *testing.T) {
	checks := append(quizBaseChecks(), quizUnavailableItem())
	got := SummarizeChecks(checks, true, "full")
	if got.ScoreAvailable || got.Score != 0 || got.MaxScore != 0 || got.ScoreBasis != "" || got.ScoreComplete || got.Level != "uncertain" {
		t.Fatalf("unavailable quiz must leave the score empty: %+v", got)
	}
}

func TestSummarizeChecksQuizPartialFamilyCountsJudgedQuestions(t *testing.T) {
	// 家族不完整：Q1 判定通过（降级 warning 但保留判定方向），Q2 终止、Q3
	// 未尝试——分母只含已判定题（judged=1），ScoreComplete=false 封顶 uncertain。
	checks := append(quizBaseChecks(),
		Evaluation{Kind: "custom_quiz", Status: "warning", Evidence: map[string]any{"questionId": "q1", "verdict": "pass", "familyTerminal": true, "evidenceInsufficient": true}},
		quizRequestFailureItem("q2"),
		quizUnattemptedItem("q3"),
	)
	checks = append([]Evaluation{passedBasicItem()}, checks...)
	got := SummarizeChecks(checks, false, "full")
	if got.Score != 100 || got.MaxScore != 100 || !got.ScoreAvailable || got.ScoreComplete || got.Level != "uncertain" {
		t.Fatalf("partial family must count only judged questions: %+v", got)
	}
}

// fullRequiredPassedChecks 构造 full + 可信对比全部必需辅助家族通过的背景，
// 供题库分定级断言复用（与 summary_test.go 的 quickRequiredPassed 同思路）。
func fullRequiredPassedChecks() []Evaluation {
	return []Evaluation{
		passedBasicItem(),
		Evaluation{Kind: "usage_shape", Status: "passed", Evidence: map[string]any{"success": true}},
		Evaluation{Kind: "identity_selfreport", Status: "passed", Evidence: map[string]any{"consistent": true}},
		Evaluation{Kind: "identity_extraction", Status: "passed", Evidence: map[string]any{"clean": true}},
		Evaluation{Kind: "identity_anchor", Status: "passed", Evidence: map[string]any{"answerMatches": true}},
		Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"successCount": 8, "passedCount": 8}},
		Evaluation{Kind: "stability", Status: "passed", Evidence: map[string]any{"probeCount": 3}},
		Evaluation{Kind: "sampling_statistics", Status: "passed", Evidence: map[string]any{"reasonCodes": []string{}}},
		Evaluation{Kind: "comparison", Status: "passed", Evidence: map[string]any{"matchedModel": true}},
		Evaluation{Kind: "distribution_similarity", Status: "passed", Evidence: map[string]any{"pairCount": 5}},
	}
}

func TestSummarizeChecksQuizFullLadderHighConfidence(t *testing.T) {
	checks := append(fullRequiredPassedChecks(),
		quizPassedItem("q1"), quizPassedItem("q2"),
	)
	got := SummarizeChecks(checks, true, "full")
	if got.Level != "high_confidence" || got.Score != 100 || !got.ScoreComplete {
		t.Fatalf("full profile with a perfect quiz must reach high_confidence: %+v", got)
	}
	// 1/3 = 33 分 → suspicious（<50）；2/4=50 分落在 uncertain（≥50 不含 50）。
	third := append(fullRequiredPassedChecks(), quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3"))
	if got := SummarizeChecks(third, true, "full"); got.Score != 33 || got.Level != "suspicious" {
		t.Fatalf("score 33 must be suspicious: %+v", got)
	}
	half := append(fullRequiredPassedChecks(), quizPassedItem("q1"), quizFailedItem("q2"))
	if got := SummarizeChecks(half, true, "full"); got.Score != 50 || got.Level != "uncertain" {
		t.Fatalf("score 50 must stay uncertain (threshold is <50): %+v", got)
	}
}

func TestSummarizeChecksIgnoresNestedPrefixQuizItems(t *testing.T) {
	checks := append(quizBaseChecks(), Evaluation{Kind: "trusted_comparison.custom_quiz", Status: "failed", Evidence: map[string]any{"verdict": "fail"}})
	got := SummarizeChecks(checks, true, "full")
	if got.ScoreAvailable || got.Level != "uncertain" {
		t.Fatalf("nested quiz items must not touch the main score: %+v", got)
	}
}

// 超时处罚端到端：题库跳真实超时（本级预算到点，error=TimeoutPenaltyProbeError）
// 触发家族终态后，SummarizeChecksWithTimeoutPenalty 开启时该题按失败计入
// （0/1 → suspicious）；关闭时不计入分母（ScoreAvailable=false）。
func TestRunQuizFamilyTimeoutPenaltyCountsAsFailed(t *testing.T) {
	t.Run("单题超时开启处罚计入失败", func(t *testing.T) {
		transport := &bug0292QuizTransport{answerTruncations: 99}
		suite := bug0292QuizSuite(transport)
		suite.QuizQuestions = quizTestQuestions()[:1]
		items, err := RunQuizFamily(context.Background(), suite, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || items[0].Status != "skipped" {
			t.Fatalf("超时终止项必须保持 skipped: %+v", items)
		}
		if items[0].Evidence["error"] != TimeoutPenaltyProbeError || items[0].Evidence["terminalFailure"] != true {
			t.Fatalf("必须是超时口径证据: %+v", items[0].Evidence)
		}
		if _, exists := items[0].Evidence["timeoutPenalized"]; exists {
			t.Fatalf("探针层不得写 timeoutPenalized 键: %+v", items[0].Evidence)
		}
		checks := append(quizBaseChecks(), items...)
		if got := SummarizeChecksWithTimeoutPenalty(checks, false, "full", true); got.Score != 0 || !got.ScoreAvailable || got.Level != "suspicious" {
			t.Fatalf("开启超时处罚必须把题库超时终态按失败计入: %+v", got)
		}
		if got := SummarizeChecksWithTimeoutPenalty(checks, false, "full", false); got.ScoreAvailable || got.Level != "uncertain" {
			t.Fatalf("关闭超时处罚保持不入分母: %+v", got)
		}
	})
	t.Run("两题首题裁判超时第二题未尝试", func(t *testing.T) {
		transport := &bug0292QuizTransport{gradeTruncations: 99, gradeOutput: `{"verdict":"pass","reason":"结论一致"}`}
		suite := bug0292QuizSuite(transport)
		suite.QuizQuestions = quizTestQuestions()
		items, err := RunQuizFamily(context.Background(), suite, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		// 首题裁判跳超时即家族终态：失败项为 quiz-1；第二题未执行，
		// 必须产出 unattempted 占位项，否则 unjudgedCount 会少报。
		if len(items) != 2 || items[0].Status != "skipped" || items[0].Evidence["questionId"] != "quiz-1" {
			t.Fatalf("两题家族首题超时项必须归属 quiz-1: %+v", items)
		}
		if items[1].Evidence["unattempted"] != true || items[1].Evidence["questionId"] != "quiz-2" {
			t.Fatalf("第二题未尝试占位项=%+v", items[1].Evidence)
		}
		checks := append(quizBaseChecks(), items...)
		if got := SummarizeChecksWithTimeoutPenalty(checks, false, "full", true); got.Score != 0 || got.Level != "suspicious" {
			t.Fatalf("开启超时处罚必须按失败计入首题: %+v", got)
		}
	})
}

// TestQuizJudgeHopUsableRequestFailureShapes 钉死裁判跳的判定语义：响应超限、
// 未成功响应与读中断都属于请求失败；只有完整成功响应才进入 parseQuizVerdict
// （空输出仍按 invalid 计分失败，属于模型未给出有效判定）。
func TestQuizJudgeHopUsableRequestFailureShapes(t *testing.T) {
	cases := []struct {
		name   string
		result Result
		want   bool
	}{
		{name: "response limit", result: Result{HTTPStatus: http.StatusOK, ErrorMessage: "J3b upstream response exceeded limit"}, want: false},
		{name: "error envelope", result: Result{HTTPStatus: http.StatusOK}, want: false},
		{name: "incomplete", result: Result{HTTPStatus: http.StatusOK, Success: true, Incomplete: true}, want: false},
		{name: "complete empty judge output", result: Result{HTTPStatus: http.StatusOK, Success: true}, want: true},
	}
	for _, testCase := range cases {
		if got := quizJudgeHopUsable(testCase.result); got != testCase.want {
			t.Fatalf("%s usable=%v, want %v", testCase.name, got, testCase.want)
		}
	}
}

// TestRunQuizFamilyJudgeResponseLimitIsRequestFailure 覆盖 P2：200 响应体超限
// 发生在裁判跳时不得按 invalid 计分失败，必须和作答跳一样按请求失败留证、
// 不入分母。
func TestRunQuizFamilyJudgeResponseLimitIsRequestFailure(t *testing.T) {
	oversized := strings.Repeat("x", DefaultMaxResponse+1)
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		if strings.Contains(string(body), "Reference answer:") {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(oversized)), Request: request}, nil
		}
		return bug0292ChatResponse(request, quizTestAnswerText)
	})
	suite := bug0292QuizSuite(transport)
	// 2MB 响应读取必须落在非流式总预算内；本用例只验证“完整读取的 200
	// 超限”分支，因此放宽总预算。
	suite.Retry = RetryOptions{Policy: TimeoutPolicy{FirstResponse: time.Second, StreamIdle: 100 * time.Millisecond, FirstSemantic: time.Second, NonStream: 5 * time.Second}, Delay: func(context.Context) error { return nil }}
	suite.QuizQuestions = quizTestQuestions()[:1]
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("单题裁判超限必须只产出该题请求失败项: %+v", items)
	}
	item := items[0]
	if item.Status != "skipped" || item.Evidence["requestFailure"] != true || item.Evidence["excludedFromScoring"] != true {
		t.Fatalf("judge response limit must be request failure: %+v", item)
	}
	if item.Evidence["error"] != "J3b upstream response exceeded limit" {
		t.Fatalf("error evidence=%v", item.Evidence["error"])
	}
	if excerpt, _ := item.Evidence["answerExcerpt"].(string); strings.TrimSpace(excerpt) != "" {
		t.Fatalf("response limit must not keep answer excerpt: %+v", item.Evidence)
	}
	if got := SummarizeChecks(append(quizBaseChecks(), item), false, "full"); got.ScoreAvailable || got.Level != "uncertain" {
		t.Fatalf("judge response limit must not enter the denominator: %+v", got)
	}
}

// TestRunQuizFamilyTerminalCountsUnattemptedQuestions 覆盖 P2-2：3 题题库在
// Q1 终止时必须为 Q2/Q3 产出 unattempted 占位项，供 owner 聚合出真实的
// unjudgedCount=3，而不是只数已产出的失败项。
func TestRunQuizFamilyTerminalCountsUnattemptedQuestions(t *testing.T) {
	transport := &bug0292QuizTransport{answerTruncations: 99}
	suite := bug0292QuizSuite(transport)
	suite.QuizQuestions = append(quizTestQuestions(), QuizQuestion{
		ID: "quiz-3", Title: "题三", Question: quizTestQuestionText + "-three", ReferenceAnswer: quizTestReferenceText + "-three",
	})
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("3 题题库 Q1 终止必须产出 3 个项: %+v", items)
	}
	if items[0].Evidence["terminalFailure"] != true || items[0].Evidence["questionId"] != "quiz-1" {
		t.Fatalf("Q1 必须是终止项: %+v", items[0].Evidence)
	}
	for index, questionID := range []string{"quiz-2", "quiz-3"} {
		item := items[index+1]
		if item.Status != "skipped" || item.Evidence["unattempted"] != true || item.Evidence["questionId"] != questionID {
			t.Fatalf("%s 必须标记未尝试: %+v", questionID, item)
		}
		if item.Evidence["terminalFailure"] == true || item.Evidence["requestFailure"] == true {
			t.Fatalf("%s 未尝试不得冒充请求失败: %+v", questionID, item.Evidence)
		}
		if item.Evidence["excludedFromScoring"] != true || item.Evidence["familyTerminal"] != true {
			t.Fatalf("%s 未尝试必须排除计分: %+v", questionID, item.Evidence)
		}
	}
}

// TestRunQuizFamilySecondQuestionTerminalCountsOneUnattempted 覆盖 3 题题库
// Q2 终止：Q1 已判定但整族不完整，Q2 终止，Q3 未尝试；三项顺序与真实执行
// 顺序一致。
func TestRunQuizFamilySecondQuestionTerminalCountsOneUnattempted(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		text := string(body)
		switch {
		case strings.Contains(text, "Reference answer:") && strings.Contains(text, "QUESTION-ONE"):
			return bug0292ChatResponse(request, `{"verdict":"pass","reason":"结论一致"}`)
		case strings.Contains(text, "QUESTION-ONE"):
			return bug0292ChatResponse(request, "ANSWER-ONE")
		case strings.Contains(text, "QUESTION-TWO"):
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"boom"}`)), Request: request}, nil
		default:
			return bug0292ChatResponse(request, "OK-MODEL-CHECK")
		}
	})
	suite := bug0292QuizSuite(transport)
	suite.QuizQuestions = []QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
		{ID: "q3", Title: "题三", Question: "QUESTION-THREE：水的沸点", ReferenceAnswer: "100 摄氏度"},
	}
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("3 题题库 Q2 终止必须产出 3 个项: %+v", items)
	}
	if items[0].Status != "warning" || items[0].Evidence["familyTerminal"] != true || items[0].Evidence["evidenceInsufficient"] != true {
		t.Fatalf("Q1 已判定必须降 warning 且标记家族未完整: %+v", items[0])
	}
	if items[0].Evidence["terminalFailure"] == true || items[0].Evidence["requestFailure"] == true || items[0].Evidence["excludedFromScoring"] == true {
		t.Fatalf("Q1 已判定不得冒充终止/请求失败/排除计分: %+v", items[0].Evidence)
	}
	if items[1].Evidence["terminalFailure"] != true || items[1].Evidence["questionId"] != "q2" {
		t.Fatalf("Q2 必须是终止项: %+v", items[1].Evidence)
	}
	if items[2].Evidence["unattempted"] != true || items[2].Evidence["questionId"] != "q3" {
		t.Fatalf("Q3 必须标记未尝试: %+v", items[2].Evidence)
	}
}
