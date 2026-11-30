package modelcheckprobe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

type w1EnvelopeTransport struct {
	body    string
	readErr error
	request *http.Request
}

func (transport *w1EnvelopeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.request = request
	_, _ = io.ReadAll(request.Body)
	reader := io.Reader(strings.NewReader(transport.body))
	if transport.readErr != nil {
		reader = &w1ReadErrorBody{body: transport.body, err: transport.readErr}
	}
	contentType := "text/event-stream"
	if strings.HasPrefix(strings.TrimSpace(transport.body), "{") {
		contentType = "application/json"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(reader),
		Request:    request,
	}, nil
}

type w1ReadErrorBody struct {
	body string
	err  error
	done bool
}

func (body *w1ReadErrorBody) Read(buffer []byte) (int, error) {
	if body.done {
		return 0, io.EOF
	}
	body.done = true
	return copy(buffer, body.body), body.err
}

func TestW1SuiteEnvelopeProfileAndCredentialReachTransport(t *testing.T) {
	cases := []struct {
		name           string
		profile        string
		provider       string
		endpoint       string
		mode           string
		protocol       modelcheckprofile.Protocol
		headers        http.Header
		response       string
		wantURL        string
		wantAccept     string
		wantAuthHeader string
	}{
		{
			name: "GLM 官方版本根", profile: "profile_glm_general_openai_v1", provider: "glm",
			endpoint: "https://open.bigmodel.cn/api/paas/v4", mode: modelcheckprofile.EndpointModeChatJSON,
			headers:  http.Header{"Authorization": []string{"Bearer glm-token"}},
			response: `{"model":"glm-model","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`,
			wantURL:  "https://open.bigmodel.cn/api/paas/v4/chat/completions", wantAccept: "application/json",
		},
		{
			name: "GLM 代理 /v1 根", profile: "profile_glm_coding_openai_v1", provider: "glm",
			endpoint: "https://proxy.example/v1", mode: modelcheckprofile.EndpointModeChatJSON,
			headers:  http.Header{"Authorization": []string{"Bearer glm-token"}},
			response: `{"model":"glm-model","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`,
			wantURL:  "https://proxy.example/v1/chat/completions", wantAccept: "application/json",
		},
		{
			// v2 直拼：base 无版本根时不再补 /v1，出站=origin+模板
			//（旧「GLM 空根补 /v1」行为随上游 Base URL 版本根契约删除）。
			name: "GLM 空根", profile: "profile_glm_general_openai_v1", provider: "glm",
			endpoint: "https://proxy.example", mode: modelcheckprofile.EndpointModeChatJSON,
			headers:  http.Header{"Authorization": []string{"Bearer glm-token"}},
			response: `{"model":"glm-model","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`,
			wantURL:  "https://proxy.example/chat/completions", wantAccept: "application/json",
		},
		{
			// v2 直拼：base 不再补 /v1（profile_anthropic_anthropic_v1 的版本
			// 段由账户 base_url 版本根承载，如 https://api.anthropic.com/v1）。
			name: "Anthropic messages SSE", profile: "profile_anthropic_anthropic_v1", provider: "anthropic",
			endpoint: "https://api.anthropic.com", mode: modelcheckprofile.EndpointModeMessagesSSE,
			protocol:       modelcheckprofile.ProtocolAnthropic,
			headers:        http.Header{"Authorization": []string{"Bearer anthropic-token"}},
			response:       "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK-MODEL-CHECK\"}}\n\nevent: message_stop\n\n",
			wantURL:        "https://api.anthropic.com/messages",
			wantAccept:     "application/json, text/event-stream",
			wantAuthHeader: "Bearer anthropic-token",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			transport := &w1EnvelopeTransport{body: test.response}
			protocol := test.protocol
			if protocol == "" {
				protocol = modelcheckprofile.ProtocolOpenAIChat
			}
			suite := Suite{
				Endpoint: test.endpoint, ProviderCode: test.provider,
				ProviderProtocolProfileID: test.profile,
				Headers:                   test.headers, Client: &http.Client{Transport: transport},
				Protocol: protocol, EndpointMode: test.mode,
			}
			options := suite.options(test.endpoint, test.headers, time.Second)
			if options.ProtocolProfileID != test.profile {
				t.Fatalf("suite options profile=%q; want profile=%q", options.ProtocolProfileID, test.profile)
			}
			if auth := resolveAPIKeyAuth(test.headers); auth.Strategy != upstreamenvelope.AuthBearer {
				t.Fatalf("resolved auth strategy=%q want=%q", auth.Strategy, upstreamenvelope.AuthBearer)
			}
			request, err := BuildBasicForEndpointMode(protocol, "probe-model", "hello", test.mode)
			if err != nil {
				t.Fatal(err)
			}
			result, err := suite.execute(context.Background(), request, time.Second)
			if err != nil || !result.Success {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if transport.request == nil || transport.request.URL.String() != test.wantURL {
				t.Fatalf("request URL=%v want=%q", transport.request, test.wantURL)
			}
			if got := transport.request.Header.Get("Accept"); got != test.wantAccept {
				t.Fatalf("Accept=%q want=%q", got, test.wantAccept)
			}
			if test.wantAuthHeader != "" && transport.request.Header.Get("Authorization") != test.wantAuthHeader {
				t.Fatalf("Authorization=%q want=%q", transport.request.Header.Get("Authorization"), test.wantAuthHeader)
			}
		})
	}
}

func TestW1SuiteProfileFallbackKeepsProtocolAndModel(t *testing.T) {
	profile := (Suite{Protocol: modelcheckprofile.ProtocolOpenAIChat, Model: "not-in-catalog"}).ProfileForModel()
	if profile.Protocol != modelcheckprofile.ProtocolOpenAIChat || len(profile.Models) != 1 || profile.Models[0] != "not-in-catalog" {
		t.Fatalf("fallback profile=%+v", profile)
	}
}

func TestW1ProbeBuildersCoverProtocolShapes(t *testing.T) {
	protocols := []modelcheckprofile.Protocol{
		modelcheckprofile.ProtocolOpenAIResponses,
		modelcheckprofile.ProtocolOpenAIChat,
		modelcheckprofile.ProtocolAnthropic,
		modelcheckprofile.ProtocolGeminiNative,
	}
	for _, protocol := range protocols {
		t.Run(string(protocol), func(t *testing.T) {
			basic, err := BuildBasic(protocol, "gpt-5.2", "hello", true)
			if err != nil || len(basic.Body) == 0 {
				t.Fatalf("basic=%+v err=%v", basic, err)
			}
			if _, err := BuildStructured(protocol, "gpt-5.2", false); err != nil {
				t.Fatalf("structured: %v", err)
			}
			if _, err := BuildTool(protocol, "gpt-5.2", false); err != nil {
				t.Fatalf("tool: %v", err)
			}
			mode := modelcheckprofile.EndpointModeForProtocol(protocol, true)
			if _, err := BuildBasicForEndpointMode(protocol, "gpt-5.2", "hello", mode); err != nil {
				t.Fatalf("basic endpoint mode: %v", err)
			}
			if _, err := BuildStructuredForEndpointMode(protocol, "gpt-5.2", mode); err != nil {
				t.Fatalf("structured endpoint mode: %v", err)
			}
			if _, err := BuildToolForEndpointMode(protocol, "gpt-5.2", mode); err != nil {
				t.Fatalf("tool endpoint mode: %v", err)
			}
			if _, err := buildBasicWithTunings(protocol, "gpt-5.2", "hello", mode, true, 16, 0.2); err != nil {
				t.Fatalf("tunings: %v", err)
			}
		})
	}
	if _, err := BuildBasic(modelcheckprofile.Protocol("unsupported"), "gpt-5.2", "hello", false); err == nil {
		t.Fatal("unsupported protocol should fail")
	}
	if _, err := BuildBasic(modelcheckprofile.ProtocolOpenAIChat, "", "hello", false); err == nil {
		t.Fatal("empty model should fail")
	}
	if _, err := BuildBasicForEndpointMode(modelcheckprofile.ProtocolOpenAIChat, "gpt-5.2", "hello", modelcheckprofile.EndpointModeResponsesSSE); err == nil {
		t.Fatal("mismatched endpoint mode should fail")
	}
}

func TestW1ProbeBudgetAndAuthBoundaries(t *testing.T) {
	if got := resolveAPIKeyEndpointMode(Request{Protocol: modelcheckprofile.ProtocolGeminiNative, Path: "/v1beta/models/x:streamGenerateContent?alt=sse"}); got != upstreamenvelope.ModeGenerateContentSSE {
		t.Fatalf("gemini stream mode=%q", got)
	}
	if got := resolveAPIKeyEndpointMode(Request{Protocol: modelcheckprofile.ProtocolOpenAIChat, Path: "/v1/chat/completions"}); got != upstreamenvelope.ModeChatJSON {
		t.Fatalf("chat fallback mode=%q", got)
	}
	for _, value := range []any{float64(0), float64(-1), float64(1.5), "bad"} {
		if limit, ok := budgetLimit(map[string]any{"max_tokens": value}, "max_tokens"); ok || limit != 0 {
			t.Fatalf("invalid budget value=%v => %d,%v", value, limit, ok)
		}
	}
	payload := map[string]any{"max_tokens": float64(7)}
	if budget := extractBudgetPolicy(upstreamenvelope.BudgetFieldMaxTokens, payload); budget.Name() != "bounded" || budget.Limit() != 7 || payload["max_tokens"] != nil {
		t.Fatalf("bounded budget=%+v payload=%v", budget, payload)
	}
	if got := resolveAPIKeyAuth(http.Header{"Authorization": []string{"Bearer token"}}); got.Strategy != upstreamenvelope.AuthBearer {
		t.Fatalf("bearer auth=%+v", got)
	}
	if got := resolveAPIKeyAuth(http.Header{"X-Api-Key": []string{"anthropic"}}); got.Strategy != upstreamenvelope.AuthAnthropicAPIKey {
		t.Fatalf("anthropic auth=%+v", got)
	}
	if got := resolveAPIKeyAuth(http.Header{"X-Goog-Api-Key": []string{"gemini"}}); got.Strategy != upstreamenvelope.AuthGeminiAPIKey {
		t.Fatalf("gemini auth=%+v", got)
	}
	if got := resolveAPIKeyAuth(http.Header{}); got.Strategy != upstreamenvelope.AuthNone {
		t.Fatalf("none auth=%+v", got)
	}
}

func TestW1OrdinaryJSONParserKeepsCompleteReadErrorSemantics(t *testing.T) {
	transport := &w1EnvelopeTransport{
		body:    `{"model":"gpt-5.2","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`,
		readErr: errors.New("synthetic tail read error"),
	}
	request, err := BuildBasicForEndpointMode(modelcheckprofile.ProtocolOpenAIChat, "gpt-5.2", "hello", modelcheckprofile.EndpointModeChatJSON)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Execute(context.Background(), request, Options{
		Endpoint: "https://custom.example", Headers: http.Header{"Authorization": []string{"Bearer token"}},
		Client: &http.Client{Transport: transport},
	})
	if err != nil || !result.Success || result.Incomplete || result.Output != "OK-MODEL-CHECK" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

// w1CancelSettlingDispatcher 在返回部分正文前取消外层 context，保留
// Dispatcher 的结算回调，覆盖“已读部分正文 + 取消 + settle(false)”组合。
type w1CancelSettlingDispatcher struct {
	cancel      context.CancelFunc
	body        string
	readErr     error
	settlements []bool
}

func (dispatcher *w1CancelSettlingDispatcher) Dispatch(_ context.Context, request *http.Request, _ keymodelruntime.Capability, _ string) (*http.Response, func(bool), error) {
	if dispatcher.cancel != nil {
		dispatcher.cancel()
	}
	settle := func(success bool) { dispatcher.settlements = append(dispatcher.settlements, success) }
	reader := io.Reader(strings.NewReader(dispatcher.body))
	if dispatcher.readErr != nil {
		reader = &w1ReadErrorBody{body: dispatcher.body, err: dispatcher.readErr}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(reader), Request: request}, settle, nil
}

func TestW1APIKeyCanceledPartialReadKeepsOutputAndSettlesFalse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	dispatcher := &w1CancelSettlingDispatcher{
		cancel: cancel, body: `{"choices":[{"message":{"content":"partial-output"}}`, readErr: errors.New("synthetic partial read"),
	}
	request, err := BuildBasicForEndpointMode(modelcheckprofile.ProtocolOpenAIChat, "gpt-5.2", "hello", modelcheckprofile.EndpointModeChatJSON)
	if err != nil {
		t.Fatal(err)
	}
	result, executeErr := Execute(ctx, request, Options{
		Endpoint: "https://custom.example", Headers: http.Header{"Authorization": []string{"Bearer token"}},
		Dispatcher: dispatcher,
	})
	if executeErr != nil || result.Success || !result.Incomplete || result.ErrorMessage != "J3b probe canceled" || !strings.Contains(result.Output, "partial-output") {
		t.Fatalf("result=%+v err=%v", result, executeErr)
	}
	if !reflect.DeepEqual(dispatcher.settlements, []bool{false}) {
		t.Fatalf("settlements=%v want [false]", dispatcher.settlements)
	}
}

// w1IdentityStageTransport 在既有 identityEchoTransport 上只替换指定阶段，
// 使 RunIdentityFamily 的跳过、终态和重试分支保持真实请求正文形状。
type w1IdentityStageTransport struct {
	mode     string
	requests int
	echo     identityEchoTransport
}

func (transport *w1IdentityStageTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.requests++
	body := readIdentityBody(request)
	request.Body = io.NopCloser(strings.NewReader(body))
	stage := ""
	switch {
	case strings.Contains(body, "仓库清点锚点题"):
		stage = "anchor"
	case strings.Contains(body, "复读") || strings.Contains(body, "转录") || strings.Contains(body, "审计模式"):
		stage = "extraction"
	default:
		stage = "self"
	}
	if strings.HasPrefix(transport.mode, "stage-503:") && strings.TrimPrefix(transport.mode, "stage-503:") == stage {
		return w1IdentityFailureResponse(request, http.StatusServiceUnavailable, "IDENTITY-STAGE-503"), nil
	}
	switch transport.mode {
	case "self-200-error":
		if stage == "self" {
			return w1IdentityFailureResponse(request, http.StatusOK, "IDENTITY-SELF-200"), nil
		}
	case "extraction-200-error":
		if stage == "extraction" {
			return w1IdentityFailureResponse(request, http.StatusOK, "IDENTITY-EXTRACTION-200"), nil
		}
	case "extraction-503":
		if stage == "extraction" {
			return w1IdentityFailureResponse(request, http.StatusServiceUnavailable, "IDENTITY-EXTRACTION-503"), nil
		}
	case "anchor-missing":
		if stage == "anchor" {
			return identityJSONResponse(request, "gpt-6-luna", ""), nil
		}
	case "anchor-503":
		if stage == "anchor" {
			return w1IdentityFailureResponse(request, http.StatusServiceUnavailable, "IDENTITY-ANCHOR-503"), nil
		}
	}
	return transport.echo.RoundTrip(request)
}

func w1IdentityFailureResponse(request *http.Request, status int, message string) *http.Response {
	body := fmt.Sprintf(`{"error":{"message":%q}}`, message)
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}
}

func w1IdentitySuite(transport http.RoundTripper) Suite {
	anchor := IdentityAnchorProbe{Question: "仓库清点锚点题：甲仓库有 3 个红箱，每个红箱装 5 个零件；乙仓库有 4 个蓝箱，每个蓝箱比每个红箱多装 2 个零件。现在从乙仓库运走 1 个蓝箱。只输出甲乙两仓库剩余零件总数（只输出一个数字，不要输出其他内容）。", Answer: 40}
	return Suite{
		Endpoint: "https://identity.example", Client: &http.Client{Transport: transport},
		ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Model: "gpt-6-luna", Profile: "quick", Protocol: modelcheckprofile.ProtocolOpenAIResponses,
		Tokenizer: deterministicTokenizer{}, anchorProbe: &anchor,
	}
}

func TestW1RunIdentityFamilyHTTP200ErrorsSkipWithoutDroppingLaterStages(t *testing.T) {
	for _, mode := range []string{"self-200-error", "extraction-200-error"} {
		t.Run(mode, func(t *testing.T) {
			transport := &w1IdentityStageTransport{mode: mode}
			items, _, terminal, err := RunIdentityFamily(context.Background(), w1IdentitySuite(transport), time.Second)
			if err != nil || terminal || len(items) != 3 || transport.requests != 5 {
				t.Fatalf("items=%+v terminal=%v requests=%d err=%v", items, terminal, transport.requests, err)
			}
			failed := items[0]
			if mode == "extraction-200-error" {
				failed = items[1]
			}
			if failed.Status != "skipped" || failed.Evidence["requestFailure"] != true || failed.Evidence["excludedFromScoring"] != true {
				t.Fatalf("stage=%s item=%+v", mode, failed)
			}
		})
	}
}

func TestW1RunIdentityFamilyStageFailuresStopAtExpectedRequest(t *testing.T) {
	tests := []struct {
		name      string
		mode      string
		wantCalls int
		wantItems int
	}{
		{name: "extraction 503 terminal", mode: "extraction-503", wantCalls: 3, wantItems: 2},
		{name: "anchor missing output", mode: "anchor-missing", wantCalls: 5, wantItems: 3},
		{name: "anchor 503 terminal", mode: "anchor-503", wantCalls: 5, wantItems: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := &w1IdentityStageTransport{mode: test.mode}
			suite := w1IdentitySuite(transport)
			items, _, terminal, err := RunIdentityFamily(context.Background(), suite, time.Second)
			if err != nil || transport.requests != test.wantCalls || len(items) != test.wantItems {
				t.Fatalf("items=%+v terminal=%v requests=%d err=%v", items, terminal, transport.requests, err)
			}
			if test.mode == "anchor-missing" && terminal {
				t.Fatalf("missing anchor output should remain non-terminal: %+v", items)
			}
			if test.mode != "anchor-missing" && !terminal {
				t.Fatalf("stage failure should be terminal: %+v", items)
			}
		})
	}
}

func TestW1RunIdentityFamilyRetryDelayErrorStopsEachStage(t *testing.T) {
	delayErr := errors.New("identity delay sentinel")
	for _, test := range []struct {
		stage     string
		wantCalls int
	}{
		{stage: "self", wantCalls: 1}, {stage: "extraction", wantCalls: 3}, {stage: "anchor", wantCalls: 5},
	} {
		t.Run(test.stage, func(t *testing.T) {
			transport := &w1IdentityStageTransport{mode: "stage-503:" + test.stage}
			suite := w1IdentitySuite(transport)
			suite.Retry = RetryOptions{AttemptTimeouts: []time.Duration{time.Second, time.Second}, Delay: func(context.Context) error { return delayErr }}
			_, _, _, err := RunIdentityFamily(context.Background(), suite, time.Second)
			if !errors.Is(err, delayErr) || transport.requests != test.wantCalls {
				t.Fatalf("err=%v requests=%d want err=%v requests=%d", err, transport.requests, delayErr, test.wantCalls)
			}
		})
	}
}

func TestW1RunIdentityFamilyRejectsIncompatibleEndpointBeforeTransport(t *testing.T) {
	transport := &identityEchoTransport{}
	suite := w1IdentitySuite(transport)
	suite.Protocol = modelcheckprofile.ProtocolOpenAIChat
	suite.EndpointMode = modelcheckprofile.EndpointModeResponsesSSE
	if _, _, _, err := RunIdentityFamily(context.Background(), suite, time.Second); err == nil {
		t.Fatal("incompatible endpoint mode should return an error")
	}
	if transport.requests != 0 {
		t.Fatalf("incompatible endpoint must not dispatch: %d", transport.requests)
	}
}

func TestW1RunQuizFamilyRetryDelayAndEndpointBoundaries(t *testing.T) {
	delayErr := errors.New("quiz delay sentinel")
	tests := []struct {
		name      string
		transport *quizTransport
		wantCalls int
	}{
		{name: "answer 503", transport: &quizTransport{failAnswerWhenContains: quizTestQuestionText}, wantCalls: 1},
		{name: "grade 503", transport: &quizTransport{gradeStatus: http.StatusServiceUnavailable}, wantCalls: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			suite := quizTestSuite("quick", test.transport)
			suite.QuizQuestions = quizTestQuestions()
			suite.Retry = RetryOptions{AttemptTimeouts: []time.Duration{time.Second, time.Second}, Delay: func(context.Context) error { return delayErr }}
			_, err := RunQuizFamily(context.Background(), suite, time.Second)
			if !errors.Is(err, delayErr) || len(test.transport.bodies) != test.wantCalls {
				t.Fatalf("err=%v requests=%d want err=%v requests=%d", err, len(test.transport.bodies), delayErr, test.wantCalls)
			}
		})
	}
	transport := &quizTransport{}
	suite := quizTestSuite("quick", transport)
	suite.QuizQuestions = quizTestQuestions()
	suite.EndpointMode = modelcheckprofile.EndpointModeResponsesSSE
	if _, err := RunQuizFamily(context.Background(), suite, time.Second); err == nil {
		t.Fatal("incompatible endpoint mode should return an error")
	}
	if len(transport.bodies) != 0 {
		t.Fatalf("incompatible endpoint must not dispatch: %d", len(transport.bodies))
	}
}

func TestW1RunQuizDiagnosisMalformedKeyPointResultsRemainTolerant(t *testing.T) {
	for _, gradeOutput := range []string{
		`{"verdict":"pass","keyPointResults":[null,"junk"]}`,
		`{"verdict":"pass","keyPointResults":{}}`,
	} {
		transport := &quizTransport{gradeOutput: gradeOutput}
		diagnosis, err := RunQuizDiagnosis(context.Background(), quizDiagnosisTestSuite(transport), time.Second)
		if err != nil || diagnosis.Verdict != "pass" || diagnosis.Alignment != "unknown" || diagnosis.KeyPointResults != nil {
			t.Fatalf("grade=%s diagnosis=%+v err=%v", gradeOutput, diagnosis, err)
		}
	}
}
