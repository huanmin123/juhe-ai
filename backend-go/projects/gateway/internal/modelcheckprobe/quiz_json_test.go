package modelcheckprobe

// quiz_json_test.go 覆盖题库两跳的派生非流式 JSON 执行契约（docs/functions/
// 模型检测设计.md §4.1/§5.7）：四协议作答/裁判及提交门禁诊断均以
// EndpointModeForProtocol(upstreamProtocol, false) 构造请求、stream=false，
// SupportedEndpointModes 缺 JSON 形态时请求前失败；不可见作答不送裁判、
// 不写 answerExcerpt。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

type quizJSONRecord struct {
	Path     string
	RawQuery string
	RawBody  string
	Payload  map[string]any
}

type quizJSONTransport struct {
	mu              sync.Mutex
	records         []quizJSONRecord
	answerOutput    string
	gradeOutput     string
	incompleteGrade bool
	answerRequests  int
	gradeRequests   int
}

func (t *quizJSONTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	raw := string(body)
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	t.mu.Lock()
	t.records = append(t.records, quizJSONRecord{Path: request.URL.Path, RawQuery: request.URL.RawQuery, RawBody: raw, Payload: payload})
	output := "OK-MODEL-CHECK"
	switch {
	case strings.Contains(raw, "Reference answer:"):
		t.gradeRequests++
		output = t.gradeOutput
		if output == "" {
			output = `{"verdict":"pass","reason":"对"}`
		}
	case strings.Contains(raw, quizTestQuestionText):
		t.answerRequests++
		output = quizTestAnswerText
		if t.answerOutput != "" {
			output = t.answerOutput
		}
	}
	t.mu.Unlock()
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	model, err := json.Marshal("quiz-test-model")
	if err != nil {
		return nil, err
	}
	var responseBody string
	path := request.URL.Path
	switch {
	case strings.HasSuffix(path, "/responses"):
		responseBody = `{"model":` + string(model) + `,"output_text":` + string(encoded) + `,"status":"completed","usage":{"total_tokens":2}}`
		if t.incompleteGrade && strings.Contains(raw, "Reference answer:") {
			responseBody = strings.Replace(responseBody, `"status":"completed"`, `"status":"incomplete"`, 1)
		}
	case strings.HasSuffix(path, "/chat/completions"):
		responseBody = `{"model":` + string(model) + `,"choices":[{"message":{"role":"assistant","content":` + string(encoded) + `},"finish_reason":"stop"}],"usage":{"total_tokens":2}}`
	case strings.HasSuffix(path, "/messages"):
		responseBody = `{"model":` + string(model) + `,"content":[{"type":"text","text":` + string(encoded) + `}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	case strings.Contains(path, ":generateContent"):
		responseBody = `{"modelVersion":` + string(model) + `,"candidates":[{"content":{"parts":[{"text":` + string(encoded) + `}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":2}}`
	default:
		return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"unexpected quiz request path"}`)), Request: request}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
}

func (t *quizJSONTransport) recorded() []quizJSONRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]quizJSONRecord(nil), t.records...)
}

func (t *quizJSONTransport) counts() (answer, grade int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.answerRequests, t.gradeRequests
}

func quizJSONSuite(protocol modelcheckprotocol.Protocol, transport *quizJSONTransport, questions []QuizQuestion) Suite {
	return Suite{
		Endpoint:      "https://quiz.example",
		Client:        &http.Client{Transport: transport},
		Model:         "quiz-test-model",
		Protocol:      protocol,
		EndpointMode:  modelcheckprotocol.EndpointModeForProtocol(protocol, true),
		Retry:         RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
		QuizRequested: true,
		QuizQuestions: questions,
	}
}

func TestRunQuizFamilyUsesDerivedJSONForAllProtocols(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		wantPath string
	}{
		{"responses", modelcheckprotocol.ProtocolOpenAIResponses, "/responses"},
		{"chat", modelcheckprotocol.ProtocolOpenAIChat, "/chat/completions"},
		{"anthropic", modelcheckprotocol.ProtocolAnthropic, "/messages"},
		{"gemini", modelcheckprotocol.ProtocolGeminiNative, "/models/quiz-test-model:generateContent"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := &quizJSONTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
			suite := quizJSONSuite(test.protocol, transport, quizTestQuestions()[:1])
			items, err := RunQuizFamily(context.Background(), suite, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || items[0].Status != "passed" || items[0].Evidence["verdict"] != "pass" {
				t.Fatalf("items=%+v", items)
			}
			records := transport.recorded()
			if len(records) != 2 {
				t.Fatalf("expected answer+grade requests, got %d", len(records))
			}
			for index, record := range records {
				if record.Path != test.wantPath || record.RawQuery != "" {
					t.Fatalf("request #%d path/query=%q/%q, want %q/empty", index, record.Path, record.RawQuery, test.wantPath)
				}
				if test.protocol == modelcheckprotocol.ProtocolGeminiNative {
					if _, present := record.Payload["stream"]; present {
						t.Fatalf("Gemini JSON request must not carry stream field: %s", record.RawBody)
					}
				} else if stream, ok := record.Payload["stream"].(bool); !ok || stream {
					t.Fatalf("request #%d must carry stream=false: %s", index, record.RawBody)
				}
			}
			answer, grade := transport.counts()
			if answer != 1 || grade != 1 {
				t.Fatalf("answer=%d grade=%d", answer, grade)
			}
			if strings.Contains(records[0].RawBody, "Reference answer:") || !strings.Contains(records[1].RawBody, "Reference answer:") {
				t.Fatalf("hop order must be answer then grade")
			}
		})
	}
}

func TestRunQuizDiagnosisRejectsIncompleteJudgeWithPass(t *testing.T) {
	transport := &quizJSONTransport{gradeOutput: `{"verdict":"pass"}`, incompleteGrade: true}
	suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIResponses, transport, quizTestQuestions()[:1])
	diagnosis, err := RunQuizDiagnosis(context.Background(), suite, 0)
	if err != nil {
		t.Fatal(err)
	}
	if diagnosis.Verdict != "request_failed" || diagnosis.HTTPStatus != 200 || diagnosis.ErrorMessage == "" {
		t.Fatalf("incomplete judge response must not pass: %+v", diagnosis)
	}
	if answer, grade := transport.counts(); answer != 1 || grade != 1 {
		t.Fatalf("answer=%d grade=%d", answer, grade)
	}
}

func TestRunQuizDiagnosisUsesDerivedJSONForAllProtocols(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		wantPath string
	}{
		{"responses", modelcheckprotocol.ProtocolOpenAIResponses, "/responses"},
		{"chat", modelcheckprotocol.ProtocolOpenAIChat, "/chat/completions"},
		{"anthropic", modelcheckprotocol.ProtocolAnthropic, "/messages"},
		{"gemini", modelcheckprotocol.ProtocolGeminiNative, "/models/quiz-test-model:generateContent"},
	}
	gradeOutput := `{"verdict":"pass","questionAlignment":"aligned","keyPointResults":[{"point":"quiz-keypoint-必须提到圆周率-one","met":true,"note":"覆盖"}],"reason":"结论一致"}`
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := &quizJSONTransport{gradeOutput: gradeOutput}
			suite := quizJSONSuite(test.protocol, transport, quizTestQuestions()[:1])
			suite.UpstreamProtocol = test.protocol
			diagnosis, err := RunQuizDiagnosis(context.Background(), suite, 0)
			if err != nil {
				t.Fatal(err)
			}
			if diagnosis.Verdict != "pass" || diagnosis.Alignment != "aligned" || diagnosis.AnswerExcerpt != quizTestAnswerText {
				t.Fatalf("diagnosis=%+v", diagnosis)
			}
			records := transport.recorded()
			if len(records) != 2 {
				t.Fatalf("expected answer+grade requests, got %d", len(records))
			}
			for index, record := range records {
				if record.Path != test.wantPath || record.RawQuery != "" {
					t.Fatalf("request #%d path/query=%q/%q, want %q/empty", index, record.Path, record.RawQuery, test.wantPath)
				}
				if test.protocol == modelcheckprotocol.ProtocolGeminiNative {
					if _, present := record.Payload["stream"]; present {
						t.Fatalf("Gemini JSON request must not carry stream field: %s", record.RawBody)
					}
				} else if stream, ok := record.Payload["stream"].(bool); !ok || stream {
					t.Fatalf("request #%d must carry stream=false: %s", index, record.RawBody)
				}
			}
		})
	}
}

func TestSuiteQuizModeRequiresDerivedJSONInSupportedModes(t *testing.T) {
	transport := &quizJSONTransport{gradeOutput: `{"verdict":"pass","reason":"对"}`}
	suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIChat, transport, quizTestQuestions()[:1])
	suite.SupportedEndpointModes = []string{modelcheckprotocol.EndpointModeChatSSE}

	if _, err := RunQuizFamily(context.Background(), suite, 0); err == nil || !strings.Contains(err.Error(), `J3b suite quiz endpoint mode "chat_json" is not enabled by account`) {
		t.Fatalf("RunQuizFamily err=%v", err)
	}
	if len(transport.recorded()) != 0 {
		t.Fatalf("missing JSON mode must fail before issuing requests: %+v", transport.recorded())
	}
	if _, err := RunQuizDiagnosis(context.Background(), suite, 0); err == nil || !strings.Contains(err.Error(), `J3b suite quiz endpoint mode "chat_json" is not enabled by account`) {
		t.Fatalf("RunQuizDiagnosis err=%v", err)
	}
	if len(transport.recorded()) != 0 {
		t.Fatalf("missing JSON mode must fail before issuing diagnosis requests: %+v", transport.recorded())
	}

	suite.SupportedEndpointModes = []string{modelcheckprotocol.EndpointModeChatSSE, modelcheckprotocol.EndpointModeChatJSON}
	items, err := RunQuizFamily(context.Background(), suite, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != "passed" {
		t.Fatalf("dual-mode account must pass: %+v", items)
	}
	if records := transport.recorded(); len(records) != 2 {
		t.Fatalf("dual-mode account requests=%d, want 2", len(records))
	}
}

func TestSuiteQuizModeDerivation(t *testing.T) {
	suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIResponses, &quizJSONTransport{}, nil)
	if mode, err := suite.quizMode(); err != nil || mode != modelcheckprotocol.EndpointModeResponsesJSON {
		t.Fatalf("mode=%q err=%v", mode, err)
	}
	suite.UpstreamProtocol = modelcheckprotocol.ProtocolOpenAIChat
	if mode, err := suite.quizMode(); err != nil || mode != modelcheckprotocol.EndpointModeChatJSON {
		t.Fatalf("upstream override mode=%q err=%v", mode, err)
	}
	suite.SupportedEndpointModes = []string{modelcheckprotocol.EndpointModeResponsesSSE, modelcheckprotocol.EndpointModeChatJSON}
	if mode, err := suite.quizMode(); err != nil || mode != modelcheckprotocol.EndpointModeChatJSON {
		t.Fatalf("declared dual mode=%q err=%v", mode, err)
	}
	suite.SupportedEndpointModes = []string{modelcheckprotocol.EndpointModeResponsesSSE, modelcheckprotocol.EndpointModeResponsesJSON}
	if _, err := suite.quizMode(); err == nil || !strings.Contains(err.Error(), `J3b suite quiz endpoint mode "chat_json" is not enabled by account`) {
		t.Fatalf("err=%v", err)
	}
	suite.SupportedEndpointModes = nil
	suite.UpstreamProtocol = modelcheckprotocol.Protocol("unsupported_protocol")
	if _, err := suite.quizMode(); err == nil || !strings.Contains(err.Error(), "J3b suite quiz endpoint mode is unavailable for protocol") {
		t.Fatalf("unavailable protocol err=%v", err)
	}
}

func TestQuizInvisibleAnswerIsRequestFailureWithoutExcerpt(t *testing.T) {
	invisible := "\u200b\u200c\u200d\u2060\ufeff\u00ad \t\n"

	t.Run("family", func(t *testing.T) {
		transport := &quizJSONTransport{answerOutput: invisible, gradeOutput: `{"verdict":"pass","reason":"对"}`}
		suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIChat, transport, quizTestQuestions()[:1])
		items, err := RunQuizFamily(context.Background(), suite, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 {
			t.Fatalf("items=%+v", items)
		}
		item := items[0]
		if item.Status != "skipped" {
			t.Fatalf("invisible answer must not be judged: %+v", item)
		}
		for _, key := range []string{"requestFailure", "excludedFromScoring", "evidenceInsufficient"} {
			if item.Evidence[key] != true {
				t.Fatalf("evidence %s=%v, want true: %+v", key, item.Evidence[key], item.Evidence)
			}
		}
		if item.Evidence["terminalFailure"] == true {
			t.Fatalf("invisible 200 answer is a non-terminal request failure: %+v", item.Evidence)
		}
		if item.Evidence["error"] != "J3b quiz answer hop produced no usable output" {
			t.Fatalf("error=%v", item.Evidence["error"])
		}
		if _, present := item.Evidence["answerExcerpt"]; present {
			t.Fatalf("invisible answer must not enter answerExcerpt: %+v", item.Evidence)
		}
		answer, grade := transport.counts()
		if answer != 1 || grade != 0 {
			t.Fatalf("invisible answer must not reach grading: answer=%d grade=%d", answer, grade)
		}
	})

	t.Run("diagnosis", func(t *testing.T) {
		transport := &quizJSONTransport{answerOutput: invisible, gradeOutput: `{"verdict":"pass"}`}
		suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIChat, transport, quizTestQuestions()[:1])
		diagnosis, err := RunQuizDiagnosis(context.Background(), suite, 0)
		if err != nil {
			t.Fatal(err)
		}
		if diagnosis.Verdict != "request_failed" || diagnosis.Alignment != "unknown" {
			t.Fatalf("diagnosis=%+v", diagnosis)
		}
		if diagnosis.AnswerExcerpt != "" || diagnosis.GraderNote != "" {
			t.Fatalf("invisible answer must not produce excerpt/grader note: %+v", diagnosis)
		}
		if diagnosis.ErrorMessage != "J3b quiz answer hop produced no usable output" || diagnosis.HTTPStatus != http.StatusOK {
			t.Fatalf("diagnosis failure evidence=%+v", diagnosis)
		}
		answer, grade := transport.counts()
		if answer != 1 || grade != 0 {
			t.Fatalf("invisible answer must not reach grading: answer=%d grade=%d", answer, grade)
		}
	})
}

// quizCapabilityDispatcher 捕获派发边界收到的 Capability，并按请求体中的
// stream 字段返回兼容的流式/非流式响应（不访问网络）。
type quizCapabilityDispatcher struct {
	mu           sync.Mutex
	capabilities []keymodelruntime.Capability
}

func (d *quizCapabilityDispatcher) Dispatch(_ context.Context, request *http.Request, capability keymodelruntime.Capability, _ string) (*http.Response, func(bool), error) {
	body, _ := io.ReadAll(request.Body)
	d.mu.Lock()
	d.capabilities = append(d.capabilities, capability)
	d.mu.Unlock()
	if strings.Contains(string(body), `"stream":true`) {
		stream := `data: {"choices":[{"delta":{"content":"OK-MODEL-CHECK"}}]}

data: [DONE]

`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream)), Request: request}, func(bool) {}, nil
	}
	output := "OK-MODEL-CHECK"
	if strings.Contains(string(body), "Reference answer:") {
		output = `{"verdict":"pass","reason":"对"}`
	}
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"quiz-test-model","choices":[{"message":{"content":` + string(encoded) + `}}]}`)), Request: request}, func(bool) {}, nil
}

// TestSuiteExecuteCapabilityMatchesActualRequestMode 锁定 AC-06：题库两跳到
// 派发边界的 Capability.UpstreamEndpointMode 为实际派生 JSON 形态，辅助探针
// 保持派生流式形态；套件基 Capability 不因题库请求被永久改写。
func TestSuiteExecuteCapabilityMatchesActualRequestMode(t *testing.T) {
	dispatcher := &quizCapabilityDispatcher{}
	suite := quizJSONSuite(modelcheckprotocol.ProtocolOpenAIChat, &quizJSONTransport{}, quizTestQuestions()[:1])
	suite.Dispatcher = dispatcher
	suite.Capability = keymodelruntime.Capability{CredentialSourceAccountID: "acct-1", KeyFingerprint: "acct-1", ClientModel: "public", ClientEndpointFamily: "openai_chat", FinalUpstreamModel: suite.Model, UpstreamEndpointMode: modelcheckprotocol.EndpointModeChatSSE, DispatchRevision: 1}
	items, err := RunQuizFamily(context.Background(), suite, 0)
	if err != nil || len(items) != 1 || items[0].Status != "passed" {
		t.Fatalf("quiz suite items=%+v err=%v", items, err)
	}
	dispatcher.mu.Lock()
	if len(dispatcher.capabilities) != 2 {
		dispatcher.mu.Unlock()
		t.Fatalf("quiz hops capabilities=%d, want 2", len(dispatcher.capabilities))
	}
	for index, capability := range dispatcher.capabilities {
		if capability.UpstreamEndpointMode != modelcheckprotocol.EndpointModeChatJSON {
			dispatcher.mu.Unlock()
			t.Fatalf("quiz hop %d capability mode=%q, want chat_json", index, capability.UpstreamEndpointMode)
		}
	}
	dispatcher.mu.Unlock()

	basicRequest, err := suite.tunedBasic(suite.Model, "Reply with exactly: OK-MODEL-CHECK", modelcheckprotocol.EndpointModeChatSSE, true, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	basicResult, err := suite.execute(context.Background(), basicRequest, 0)
	if err != nil || !basicResult.Success {
		t.Fatalf("auxiliary probe result=%+v err=%v", basicResult, err)
	}
	dispatcher.mu.Lock()
	defer dispatcher.mu.Unlock()
	if len(dispatcher.capabilities) != 3 {
		t.Fatalf("total capabilities=%d, want 3", len(dispatcher.capabilities))
	}
	if got := dispatcher.capabilities[2].UpstreamEndpointMode; got != modelcheckprotocol.EndpointModeChatSSE {
		t.Fatalf("auxiliary probe capability mode=%q, want chat_sse", got)
	}
}
