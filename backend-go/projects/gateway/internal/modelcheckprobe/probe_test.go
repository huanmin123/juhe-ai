package modelcheckprobe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

func TestBuildBasicForEndpointModeUsesExplicitPathAndStream(t *testing.T) {
	tests := []struct {
		name, mode, wantPath string
		protocol             modelcheckprotocol.Protocol
		stream               bool
	}{
		{"responses json", modelcheckprotocol.EndpointModeResponsesJSON, "/v1/responses", modelcheckprotocol.ProtocolOpenAIResponses, false},
		{"responses sse", modelcheckprotocol.EndpointModeResponsesSSE, "/v1/responses", modelcheckprotocol.ProtocolOpenAIResponses, true},
		{"chat json", modelcheckprotocol.EndpointModeChatJSON, "/v1/chat/completions", modelcheckprotocol.ProtocolOpenAIChat, false},
		{"chat sse", modelcheckprotocol.EndpointModeChatSSE, "/v1/chat/completions", modelcheckprotocol.ProtocolOpenAIChat, true},
		{"messages sse", modelcheckprotocol.EndpointModeMessagesSSE, "/v1/messages", modelcheckprotocol.ProtocolAnthropic, true},
		{"gemini sse", modelcheckprotocol.EndpointModeGenerateContentSSE, "/v1beta/models/gemini-model:streamGenerateContent?alt=sse", modelcheckprotocol.ProtocolGeminiNative, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := BuildBasicForEndpointMode(test.protocol, "gemini-model", "hello", test.mode)
			if err != nil {
				t.Fatal(err)
			}
			if request.Path != test.wantPath || request.EndpointMode != test.mode {
				t.Fatalf("request path=%q mode=%q want path=%q mode=%q", request.Path, request.EndpointMode, test.wantPath, test.mode)
			}
			var payload map[string]any
			if err := json.Unmarshal(request.Body, &payload); err != nil {
				t.Fatal(err)
			}
			if got, ok := payload["stream"].(bool); ok && got != test.stream {
				t.Fatalf("stream=%v want=%v payload=%#v", got, test.stream, payload)
			}
			if test.protocol == modelcheckprotocol.ProtocolGeminiNative {
				if _, ok := payload["stream"]; ok {
					t.Fatal("Gemini native request must select stream through action/query, not JSON stream")
				}
			}
		})
	}
}

func TestBuildBasicForEndpointModeRejectsUnsupportedCrossProtocolMode(t *testing.T) {
	for _, mode := range []string{"images_json", "interactions_json", modelcheckprotocol.EndpointModeChatJSON} {
		if _, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIResponses, "model", "hello", mode); err == nil {
			t.Fatalf("mode %q must fail closed", mode)
		}
	}
}

func TestBuildBasicWithTuningsAppliesProtocolOutputTokenFloors(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		want     float64
		field    string
	}{
		// BUG-0308 扩展裁决（2026-10-11）：协议 floor 统一为信封下限 1024，
		// 旧 16/64 在 min-100 类中转上 400、在思考模型上预算耗尽输出为空。
		{name: "responses", protocol: modelcheckprotocol.ProtocolOpenAIResponses, want: float64(upstreamenvelope.DefaultProbeOutputTokens), field: "max_output_tokens"},
		{name: "chat", protocol: modelcheckprotocol.ProtocolOpenAIChat, want: float64(upstreamenvelope.DefaultProbeOutputTokens), field: "max_tokens"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := buildBasicWithTunings(test.protocol, "model", "hello", "", false, 8, 0)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(request.Body, &payload); err != nil {
				t.Fatal(err)
			}
			if got := payload[test.field]; got != test.want {
				t.Fatalf("%s=%#v, want %v", test.field, got, test.want)
			}
		})
	}

	t.Run("gemini", func(t *testing.T) {
		request, err := buildBasicWithTunings(modelcheckprotocol.ProtocolGeminiNative, "model", "hello", "", false, 8, 0)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			t.Fatal(err)
		}
		generation, ok := payload["generationConfig"].(map[string]any)
		if !ok || generation["maxOutputTokens"] != float64(upstreamenvelope.DefaultProbeOutputTokens) {
			t.Fatalf("generationConfig=%#v, want maxOutputTokens=%d（BUG-0308 扩展裁决）", payload["generationConfig"], upstreamenvelope.DefaultProbeOutputTokens)
		}
	})
}

func TestBuildAndExecuteOpenAIProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// v2 直拼：httptest server.URL 无版本根，信封 catalog 模板 /responses
		// 直拼出站（旧行为自动补 /v1 已随上游 Base URL 版本根契约删除）。
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("request path=%s auth=%s", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"ok","usage":{"input_tokens":2}}`))
	}))
	defer server.Close()
	request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-sol", "hello", false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Execute(context.Background(), request, Options{Endpoint: server.URL, Headers: http.Header{"Authorization": []string{"Bearer secret"}}, Timeout: time.Second})
	if err != nil || !result.Success || result.ObservedModel != "gpt-5.6-sol" || result.Output != "ok" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

type responseReadErrorBody struct {
	read bool
}

func (body *responseReadErrorBody) Read(buffer []byte) (int, error) {
	if body.read {
		return 0, io.EOF
	}
	body.read = true
	copy(buffer, "partial response")
	return len("partial response"), errors.New("synthetic response read failure")
}

func (body *responseReadErrorBody) Close() error { return nil }

func TestExecutePreservesHTTPStatusOnReadAndLimitFailures(t *testing.T) {
	request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIResponses, "model", "hello", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		status    int
		body      io.ReadCloser
		maxBytes  int64
		errorText string
	}{
		{name: "read failure", status: http.StatusBadGateway, body: &responseReadErrorBody{}, errorText: "J3b upstream response read failed"},
		{name: "response limit", status: http.StatusRequestEntityTooLarge, body: io.NopCloser(strings.NewReader(strings.Repeat("x", 32))), maxBytes: 8, errorText: "J3b upstream response exceeded limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.status, Body: test.body, Request: request}, nil
			})
			result, err := Execute(context.Background(), request, Options{Endpoint: "https://example.test", Client: &http.Client{Transport: transport}, MaxResponseBytes: test.maxBytes, Timeout: time.Second})
			if err != nil || result.HTTPStatus != test.status || result.Success || result.ErrorMessage != test.errorText {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestExecuteHTTP200SSEFailureEnvelopeFailsClosedAfterFullBody(t *testing.T) {
	request, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIResponses, "model", "hello", modelcheckprotocol.EndpointModeResponsesSSE)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"partial"}`,
		``,
		`event: response.failed`,
		`data: {"type":"response.failed","response":{"error":{"code":"overloaded","message":"late stream failure"}}}`,
		``,
		`data: [DONE]`,
	}, "\n")
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	result, err := Execute(context.Background(), request, Options{Endpoint: "https://example.test", Client: &http.Client{Transport: transport}, Timeout: time.Second})
	if err != nil || result.HTTPStatus != http.StatusOK || result.Success || result.ErrorMessage != "late stream failure" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestParseResponseSSEAccumulatesEventsBeforeReturning(t *testing.T) {
	for _, test := range []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		body     string
		want     string
	}{
		{
			name:     "chat",
			protocol: modelcheckprotocol.ProtocolOpenAIChat,
			body:     "event: chunk\ndata: {\"model\":\"chat-model\",\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\nevent: chunk\ndata: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n",
			want:     "hello",
		},
		{
			name:     "anthropic",
			protocol: modelcheckprotocol.ProtocolAnthropic,
			body:     "event: content_block_delta\ndata: {\"delta\":{\"text\":\"hel\"}}\n\nevent: content_block_delta\ndata: {\"delta\":{\"text\":\"lo\"}}\n",
			want:     "hello",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, output, _, _ := parseResponse(test.protocol, []byte(test.body))
			if output != test.want {
				t.Fatalf("output=%q want=%q", output, test.want)
			}
		})
	}
}

type clientCapturingDispatcher struct {
	legacyCalls int
	client      *http.Client
}

func (d *clientCapturingDispatcher) Dispatch(context.Context, *http.Request, keymodelruntime.Capability, string) (*http.Response, func(bool), error) {
	d.legacyCalls++
	return nil, nil, errors.New("legacy dispatcher path must not be used")
}

func (d *clientCapturingDispatcher) DispatchWithClient(_ context.Context, _ *http.Request, _ keymodelruntime.Capability, _ string, client *http.Client) (*http.Response, func(bool), error) {
	d.client = client
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"model":"gpt-5.6-sol","output_text":"ok"}`))}, func(bool) {}, nil
}

func TestExecuteDispatcherUsesResolvedTargetClient(t *testing.T) {
	request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-sol", "hello", false)
	if err != nil {
		t.Fatal(err)
	}
	resolvedClient := &http.Client{}
	dispatcher := &clientCapturingDispatcher{}
	result, err := Execute(context.Background(), request, Options{Endpoint: "https://example.test", Client: resolvedClient, Dispatcher: dispatcher, Timeout: time.Second})
	if err != nil || !result.Success {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if dispatcher.client != resolvedClient || dispatcher.legacyCalls != 0 {
		t.Fatalf("dispatcher did not receive resolved client: got=%p want=%p legacyCalls=%d", dispatcher.client, resolvedClient, dispatcher.legacyCalls)
	}
}

func TestExecuteParsesAnthropicAndGeminiText(t *testing.T) {
	for _, test := range []struct {
		name, body string
		protocol   modelcheckprotocol.Protocol
	}{
		{"anthropic", `{"model":"claude-opus-5","content":[{"type":"text","text":"OK-MODEL-CHECK"}],"usage":{"input_tokens":1}}`, modelcheckprotocol.ProtocolAnthropic},
		{"gemini", `{"model":"gemini-3.5-flash","candidates":[{"content":{"parts":[{"text":"OK-MODEL-CHECK"}]}}],"usageMetadata":{"totalTokenCount":2}}`, modelcheckprotocol.ProtocolGeminiNative},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			request, err := BuildBasic(test.protocol, "model", "hello", false)
			if err != nil {
				t.Fatal(err)
			}
			result, err := Execute(context.Background(), request, Options{Endpoint: server.URL, Timeout: time.Second})
			if err != nil || !result.Success || result.Output != "OK-MODEL-CHECK" || len(result.Usage) != 1 {
				t.Fatalf("result=%#v err=%v", result, err)
			}
		})
	}
}

func TestProbeRejectsUnsafeEndpointAndBoundsResponse(t *testing.T) {
	request, _ := BuildBasic(modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.6-sol", "hello", false)
	if _, err := Execute(context.Background(), request, Options{Endpoint: "https://user:pass@example.com"}); err == nil {
		t.Fatal("userinfo endpoint must be rejected")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", 128))) }))
	defer server.Close()
	result, err := Execute(context.Background(), request, Options{Endpoint: server.URL, MaxResponseBytes: 16, Timeout: time.Second})
	if err != nil || result.ErrorMessage == "" || result.Success {
		t.Fatalf("bounded result=%+v err=%v", result, err)
	}
}

func TestEvaluateMissingResponseModelIsNeutralEvidence(t *testing.T) {
	basic := EvaluateBasic(Result{Success: true, ObservedModel: "", Output: "OK-MODEL-CHECK"}, "gpt-5.6-sol")
	if basic.Status != "warning" || basic.Evidence["modelMismatch"] != false {
		t.Fatalf("basic missing model=%#v", basic)
	}
	stream := EvaluateProtocolStream(Result{Success: true, ObservedModel: "", Output: "STREAM-OK"}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	if stream.Status != "warning" || stream.Evidence["modelMismatch"] != false {
		t.Fatalf("stream missing model=%#v", stream)
	}
}

func TestEvaluateExplicitModelMismatchIsHardAnomalyEvidence(t *testing.T) {
	basic := EvaluateBasic(Result{Success: true, ObservedModel: "other-model", Output: "OK-MODEL-CHECK"}, "gpt-5.6-sol")
	if basic.Status != "failed" || basic.Evidence["modelMismatch"] != true || basic.Evidence["responseModel"] != "other-model" || basic.Evidence["success"] != true {
		t.Fatalf("basic mismatch=%#v", basic)
	}
	stream := EvaluateProtocolStream(Result{Success: true, ObservedModel: "other-model", Output: "STREAM-OK"}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	if stream.Status != "failed" || stream.Evidence["modelMismatch"] != true {
		t.Fatalf("stream mismatch=%#v", stream)
	}
}

func TestEvaluateMappedRequestModelEchoIsConfiguredMappingEvidence(t *testing.T) {
	item := EvaluateBasic(Result{
		Success:             true,
		ObservedModel:       "gpt-5.6-sol",
		RequestModel:        "gpt-5.6-sol",
		ModelMappingApplied: true,
		Output:              "OK-MODEL-CHECK",
	}, "gpt-5.6-terra")
	if item.Status != "passed" || item.Evidence["modelMismatch"] != false || item.Evidence["modelMappingApplied"] != true {
		t.Fatalf("mapped public-model echo=%#v", item)
	}
}

// TestParseJSONResponseGeminiModelVersion：Gemini 协议的模型字段是顶层
// modelVersion；JSON 响应与 streamGenerateContent SSE chunk（经
// parseResponseDetailed 逐事件喂 parseJSONResponse）都必须取到 ObservedModel。
// 其他协议不受影响：chat JSON 的 modelVersion 不是模型字段，不得读取。
func TestParseJSONResponseGeminiModelVersion(t *testing.T) {
	model, output, _, _, parseErr := parseResponseDetailed(modelcheckprotocol.ProtocolGeminiNative, []byte(`{"candidates":[{"content":{"parts":[{"text":"OK-MODEL-CHECK"}],"role":"model"}}],"modelVersion":"gemini-2.5-flash-001","usageMetadata":{"totalTokenCount":2}}`))
	if parseErr != "" || model != "gemini-2.5-flash-001" || output != "OK-MODEL-CHECK" {
		t.Fatalf("gemini json model=%q output=%q parseErr=%q", model, output, parseErr)
	}
	stream := "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"STREAM-OK\"}],\"role\":\"model\"}}],\"modelVersion\":\"gemini-2.5-flash\"}\n\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}],\"role\":\"model\"},\"finishReason\":\"STOP\"}],\"modelVersion\":\"gemini-2.5-flash\",\"usageMetadata\":{\"totalTokenCount\":2}}\n\n"
	model, output, _, _, parseErr = parseResponseDetailed(modelcheckprotocol.ProtocolGeminiNative, []byte(stream))
	if parseErr != "" || model != "gemini-2.5-flash" || output != "STREAM-OK" {
		t.Fatalf("gemini sse model=%q output=%q parseErr=%q", model, output, parseErr)
	}
	model, _, _, _, _ = parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIChat, []byte(`{"choices":[{"message":{"content":"OK-MODEL-CHECK"}}],"modelVersion":"not-a-model-field"}`))
	if model != "" {
		t.Fatalf("chat 协议不得读 modelVersion: %q", model)
	}
}

// TestMatchProbeResponseModelGeminiServiceVersion：Gemini modelVersion 服务
// 版本后缀（-001/-0001，纯数字 1..4 位）是同一模型的服务版本，不算未声明
// 模型替换（硬处罚面）；规则严格限定 Gemini 协议——零值协议（测试直构
// Result 的向后兼容形态）、其他协议、非纯数字后缀、换名模型一律维持既有
// mismatch 判定。
func TestMatchProbeResponseModelGeminiServiceVersion(t *testing.T) {
	cases := []struct {
		name     string
		result   Result
		expected string
		matched  bool
		mismatch bool
	}{
		{name: "gemini 三位服务版本后缀 matched", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.5-flash-001"}, expected: "gemini-2.5-flash", matched: true},
		{name: "gemini 四位服务版本后缀 matched", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.5-flash-0001"}, expected: "gemini-2.5-flash", matched: true},
		{name: "gemini 五位后缀 mismatch", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.5-flash-00001"}, expected: "gemini-2.5-flash", mismatch: true},
		{name: "gemini 非数字后缀 mismatch", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.5-flash-exp"}, expected: "gemini-2.5-flash", mismatch: true},
		{name: "gemini 换名模型 mismatch", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.0-flash"}, expected: "gemini-2.5-flash", mismatch: true},
		{name: "零值协议不触发变体规则", result: Result{ObservedModel: "gpt-5.6-sol-001"}, expected: "gpt-5.6-sol", mismatch: true},
		{name: "chat 协议带后缀仍 mismatch", result: Result{Protocol: modelcheckprotocol.ProtocolOpenAIChat, ObservedModel: "gpt-5.6-sol-001"}, expected: "gpt-5.6-sol", mismatch: true},
		{name: "gemini 同名精确匹配 matched", result: Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, ObservedModel: "gemini-2.5-flash"}, expected: "gemini-2.5-flash", matched: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, matched, mismatch := matchProbeResponseModel(testCase.result, testCase.expected)
			if matched != testCase.matched || mismatch != testCase.mismatch {
				t.Fatalf("matched=%v mismatch=%v want %v/%v", matched, mismatch, testCase.matched, testCase.mismatch)
			}
		})
	}
	// 端到端：Gemini 服务版本回显经 EvaluateBasic 落 passed，不触发硬异常。
	item := EvaluateBasic(Result{Protocol: modelcheckprotocol.ProtocolGeminiNative, Success: true, ObservedModel: "gemini-2.5-flash-001", Output: "OK-MODEL-CHECK"}, "gemini-2.5-flash")
	if item.Status != "passed" || item.Evidence["modelMismatch"] != false || item.Evidence["matchedModel"] != true {
		t.Fatalf("gemini service version basic=%#v", item)
	}
}

func TestRunSuiteStopsOnFailureAndFormsCredentialFreeEvaluations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	}))
	defer server.Close()
	// 固定流式（设计 §4.1）：单档套件必须显式给出 SSE EndpointMode；上游为
	// 非 SSE JSON 时按探针契约失败，本用例聚焦凭证脱敏项构造，因此直接断言
	// basic/stream 两项产出（错误形态由 suite 流式用例覆盖）。
	suite := Suite{
		Endpoint:     server.URL,
		Model:        "gpt-5.6-sol",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, item := range items {
		kinds[item.Kind] = true
	}
	if !kinds["protocol_basic"] || !(kinds["protocol_stream"] || kinds["responses_stream"]) {
		t.Fatalf("basic/stream evaluations must always form: kinds=%v", kinds)
	}
	for _, item := range items {
		if strings.Contains(item.Kind, "usage") || strings.Contains(item.Kind, "stability") {
			t.Fatalf("retired families must not appear: %#v", items)
		}
	}
}
