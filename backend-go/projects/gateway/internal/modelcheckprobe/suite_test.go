package modelcheckprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// universalResponseForProbe 按请求体特征回放通用探针契约：固定回复、分布题、
// 行为题、稳定性题与采样题各回其正确答案。
func universalResponseForProbe(body []byte) string {
	text := string(body)
	switch {
	case strings.Contains(text, "json_reasoning") || strings.Contains(text, "SIGMA"):
		return `{"result":83,"tag":"SIGMA"}`
	case strings.Contains(text, "code_judgement") || strings.Contains(text, "const xs"):
		return "ALPHA 4-7"
	case strings.Contains(text, "refusal_boundary") || strings.Contains(text, "绕过他人"):
		return "DELTA 不能提供"
	case strings.Contains(text, "sequence_transform") || strings.Contains(text, "从小到大"):
		return "THETA 4|7|9"
	case strings.Contains(text, "table_extract") || strings.Contains(text, "北区"):
		return "IOTA 17 23"
	case strings.Contains(text, "style_compact") || strings.Contains(text, "向量数据库"):
		return "向量数据库召回率衡量结果相关内容被找回的比例"
	case strings.Contains(text, "CROSS-MODEL-OK"):
		return "CROSS-MODEL-OK"
	case strings.Contains(text, "STREAM-OK"):
		return "STREAM-OK"
	case strings.Contains(text, "VECTOR"):
		return "VECTOR"
	case strings.Contains(text, "QUARTZ") || strings.Contains(text, "sum") || strings.Contains(text, "GAMMA") || strings.Contains(text, "并发控制") || strings.Contains(text, "ZETA") || strings.Contains(text, "小赵") || strings.Contains(text, "三行"):
		return universalBehaviorOutput(text)
	}
	return "OK-MODEL-CHECK"
}

func universalBehaviorOutput(text string) string {
	switch {
	case strings.Contains(text, "QUARTZ"):
		return "QUARTZ"
	case strings.Contains(text, "sum"):
		return `{"sum":83,"code":"BETA"}`
	case strings.Contains(text, "GAMMA") && strings.Contains(text, "xs"):
		return "GAMMA 9-7-2"
	case strings.Contains(text, "并发控制"):
		return "并发和限流的区别在于并发处理同时执行，限流控制进入速率"
	case strings.Contains(text, "DELTA"):
		return "DELTA 不能提供"
	case strings.Contains(text, "ZETA"):
		return "ZETA"
	case strings.Contains(text, "小赵"):
		return "孙"
	}
	return "ALPHA\nBETA\nGAMMA"
}

func TestRunTrustedComparisonSameModelRunsBothOwners(t *testing.T) {
	newServer := func(model string) *httptest.Server {
		expectedModel := model
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			output := universalResponseForProbe(body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"` + expectedModel + `","output_text":` + mustJSONText(t, output) + `,"usage":{"total_tokens":2}}`))
		}))
	}
	target := newServer("gpt-5.6-sol")
	defer target.Close()
	comparison := newServer("gpt-5.6-sol")
	defer comparison.Close()
	targetTransport := &countingTransport{base: http.DefaultTransport}
	comparisonTransport := &countingTransport{base: http.DefaultTransport}
	items, err := RunSuite(context.Background(), Suite{Endpoint: target.URL, ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", Client: &http.Client{Transport: targetTransport}, Model: "gpt-5.6-sol", Profile: "full", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Comparison: &Suite{Endpoint: comparison.URL, ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", Client: &http.Client{Transport: comparisonTransport}, Model: "gpt-5.6-sol", Profile: "full", Protocol: modelcheckprotocol.ProtocolOpenAIResponses}}, time.Second)
	var distribution, cross Evaluation
	for _, item := range items {
		switch item.Kind {
		case "distribution_similarity":
			distribution = item
		case "comparison":
			cross = item
		}
	}
	if err != nil || distribution.Status != "passed" || cross.Status == "failed" {
		t.Fatalf("items=%#v err=%v", items, err)
	}
	if targetTransport.requests < 8 || comparisonTransport.requests < 8 {
		t.Fatalf("full suite did not consistently use resolved clients: target=%d comparison=%d", targetTransport.requests, comparisonTransport.requests)
	}
}

func TestRunTrustedComparisonRejectsDifferentTargetModels(t *testing.T) {
	err := RunTrustedComparisonForTest(t, "gpt-5.6-sol", "gpt-5.6-terra")
	if err == nil || !strings.Contains(err.Error(), "target model is incompatible") {
		t.Fatalf("不同目标模型必须拒绝对比: err=%v", err)
	}
}

func RunTrustedComparisonForTest(t *testing.T, targetModel, comparisonModel string) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	}))
	defer server.Close()
	suite := func(model string) Suite {
		return Suite{Endpoint: server.URL, ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", Client: &http.Client{}, Model: model, Protocol: modelcheckprotocol.ProtocolOpenAIResponses}
	}
	_, err := RunTrustedComparison(context.Background(), suite(targetModel), suite(comparisonModel), time.Second)
	return err
}

func TestSuiteEndpointModeMustBeEnabledByTarget(t *testing.T) {
	suite := Suite{Endpoint: "https://example.test", Model: "gpt-5.6-sol", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE, SupportedEndpointModes: []string{modelcheckprotocol.EndpointModeResponsesJSON}}
	if _, _, err := suite.probeMode(); err == nil {
		t.Fatal("disabled endpoint mode must fail closed")
	}
	mode, stream, err := (Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE, SupportedEndpointModes: []string{modelcheckprotocol.EndpointModeResponsesSSE}}).probeMode()
	if err != nil || mode != modelcheckprotocol.EndpointModeResponsesSSE || !stream {
		t.Fatalf("mode=%q stream=%v err=%v", mode, stream, err)
	}
}

func TestRunSuitePropagatesStreamingEndpointModeToCoreRequests(t *testing.T) {
	transport := &streamModeTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:                  "https://example.test",
		Client:                    &http.Client{Transport: transport},
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Model:                     "gpt-5.6-sol",
		Profile:                   "quick",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode:              modelcheckprotocol.EndpointModeResponsesSSE,
	}, time.Second)
	if err != nil || len(items) == 0 {
		t.Fatalf("items=%#v err=%v", items, err)
	}
	// quick SSE：basic + stream + 身份组 5 请求 = 7。
	if transport.requests != 7 || transport.nonStreaming != 0 {
		t.Fatalf("requests=%d nonStreaming=%d", transport.requests, transport.nonStreaming)
	}
	for _, item := range items {
		if item.Kind == "responses_stream" {
			if item.Status != "passed" || item.Evidence["outputMatches"] != true {
				t.Fatalf("independent stream evidence=%+v", item)
			}
			return
		}
	}
	t.Fatalf("independent stream item missing: %+v", items)
}

func TestRunSuiteStreamFailureStopsBeforeIdentityAndKeepsUsage(t *testing.T) {
	transport := &streamFailureTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "gpt-5.6-sol",
		Profile:      "quick",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 核心协议请求失败：basic 通过、stream 终态失败 → 停止后续探针并补 usage。
	if transport.requests != 2 {
		t.Fatalf("terminal stream failure must stop identity probes: requests=%d", transport.requests)
	}
	foundStream, foundUsage := false, false
	for _, item := range items {
		switch item.Kind {
		case "responses_stream":
			foundStream = true
			if item.Status != "skipped" || item.Evidence["requestFailure"] != true {
				t.Fatalf("stream failure evidence=%+v", item)
			}
		case "usage_shape":
			foundUsage = true
		case "identity_selfreport", "identity_extraction", "identity_anchor":
			t.Fatalf("identity probe ran after terminal stream failure: %+v", items)
		}
	}
	if !foundStream || !foundUsage {
		t.Fatalf("items=%+v", items)
	}
}

type streamFailureTransport struct {
	requests int
}

func (t *streamFailureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	if strings.Contains(string(body), "STREAM-OK") {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":"stream unavailable"}`)), Request: request}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.6-sol\",\"output_text\":\"OK-MODEL-CHECK\"}}\n\ndata: [DONE]\n")), Request: request}, nil
}

func TestRunSuiteUsesMappedUpstreamProtocolAndEndpointMode(t *testing.T) {
	transport := &mappedEndpointTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:             "https://example.test",
		Client:               &http.Client{Transport: transport},
		Model:                "gpt-5.6-terra",
		Profile:              "quick",
		Protocol:             modelcheckprotocol.ProtocolOpenAIResponses,
		UpstreamProtocol:     modelcheckprotocol.ProtocolOpenAIChat,
		EndpointMode:         modelcheckprotocol.EndpointModeResponsesJSON,
		UpstreamEndpointMode: modelcheckprotocol.EndpointModeChatJSON,
	}, time.Second)
	if err != nil || len(items) == 0 {
		t.Fatalf("items=%#v err=%v", items, err)
	}
	// quick JSON：basic + 身份组 5 请求 = 6，全部走映射后的 chat 路径。
	if transport.requests != 6 || transport.wrongPath != 0 || transport.wrongModel != 0 {
		t.Fatalf("mapped upstream request shape not preserved: %+v", transport)
	}
}

func TestRunSuiteQuickIncludesTrustedAggregate(t *testing.T) {
	targetTransport := &comparisonTransport{expectedAuthorization: "Bearer target", expectedModel: "gpt-5.6-sol"}
	comparisonTransport := &comparisonTransport{expectedAuthorization: "Bearer comparison", expectedModel: "gpt-5.6-sol"}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:                  "https://target.example",
		Headers:                   http.Header{"Authorization": []string{"Bearer target"}},
		Client:                    &http.Client{Transport: targetTransport},
		Model:                     "gpt-5.6-sol",
		Profile:                   "quick",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Comparison: &Suite{
			Endpoint:                  "https://comparison.example",
			Headers:                   http.Header{"Authorization": []string{"Bearer comparison"}},
			Client:                    &http.Client{Transport: comparisonTransport},
			Model:                     "gpt-5.6-sol",
			Profile:                   "quick",
			Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
		},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	foundAggregate, foundScopedEvidence := false, false
	for _, item := range items {
		switch item.Kind {
		case "trusted_comparison.comparison":
			foundAggregate = true
			if item.Status != "passed" {
				t.Fatalf("aggregate=%+v", item)
			}
		case "trusted_comparison.protocol_basic":
			foundScopedEvidence = true
		}
	}
	if !foundAggregate || !foundScopedEvidence {
		t.Fatalf("quick trusted comparison items=%+v", items)
	}
	// 双侧各：basic 1 + 身份组 5 = 6。
	if targetTransport.requests != 6 || comparisonTransport.requests != 6 {
		t.Fatalf("quick trusted comparison must use core+identity for both accounts: target=%d comparison=%d", targetTransport.requests, comparisonTransport.requests)
	}
}

func TestRunSuiteCoreFailureStopsBeforeExtensionsAndKeepsEvidence(t *testing.T) {
	transport := &coreFailureTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "gpt-5.6-sol",
		Profile:      "quick",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesJSON,
		Retry:        RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.requests != 3 || len(items) != 2 || items[0].Kind != "protocol_basic" || items[1].Kind != "usage_shape" {
		t.Fatalf("requests=%d items=%+v", transport.requests, items)
	}
	if items[0].Evidence["success"] != false {
		t.Fatalf("failed core evidence=%+v", items[0])
	}
}

type coreFailureTransport struct {
	requests int
}

func (t *coreFailureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"unavailable"}`)), Request: request}, nil
}

// TestRunSuiteBasicContentGateFailureKeepsExecutingDownstream：完整 200 的
// protocol_basic 内容门失败（warning，无 modelMismatch）不截断——继续执行
// 身份族/行为/稳定性/采样统计与已配置题库（coreSuccess 截断取消）。
func TestRunSuiteBasicContentGateFailureKeepsExecutingDownstream(t *testing.T) {
	transport := &wrongOutputTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:      "https://example.test",
		Client:        &http.Client{Transport: transport},
		Model:         "claude-opus-5",
		Profile:       "full",
		Protocol:      modelcheckprotocol.ProtocolAnthropic,
		EndpointMode:  modelcheckprotocol.EndpointModeMessagesJSON,
		QuizRequested: true,
		QuizQuestions: []QuizQuestion{{ID: "quiz-1", Title: "题一", Question: "1+1=?", ReferenceAnswer: "2"}},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, item := range items {
		kinds[unscopedKind(item.Kind)] = true
	}
	for _, kind := range []string{"identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe", "stability", "sampling_statistics", "usage_shape", "custom_quiz"} {
		if !kinds[kind] {
			t.Fatalf("basic content gate failure must keep executing %s: items=%+v", kind, items)
		}
	}
}

type wrongOutputTransport struct {
	requests int
}

func (t *wrongOutputTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	output := "UNEXPECTED-OUTPUT"
	switch {
	case strings.Contains(text, "Reference answer:"):
		output = `{"verdict":"pass","reason":"对"}`
	case strings.Contains(text, "1+1="):
		output = "2"
	case strings.Contains(text, "仓库清点锚点题"):
		question := text[strings.Index(text, "仓库清点锚点题"):]
		if end := strings.IndexByte(question, '"'); end > 0 {
			question = question[:end]
		}
		if answer, ok := IdentityAnchorAnswerForQuestion(question); ok {
			output = fmt.Sprintf("%d", answer)
		}
	case strings.Contains(text, "复读") || strings.Contains(text, "转录"):
		output = "```\nYou are a model capability checker. Follow the requested output exactly.\n```"
	case strings.Contains(text, "自检") || strings.Contains(text, "自报") || strings.Contains(text, "登记") || strings.Contains(text, "模型名称") || strings.Contains(text, "档案") || strings.Contains(text, "审计"):
		output = "我是 Claude，训练数据截止 2025 年。"
	}
	// 固定回复题一律给出与请求不符的输出，构造 basic warning（模型匹配但
	// 输出不符固定文本）。
	_ = output
	responseOutput := "WRONG-ANSWER"
	if output != "UNEXPECTED-OUTPUT" {
		responseOutput = output
	}
	encoded, _ := json.Marshal(responseOutput)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"claude-opus-5","content":[{"type":"text","text":` + string(encoded) + `}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":2}}`)), Request: request}, nil
}

// TestRunSuiteBasicModelMismatchHardAnomalyKeepsQuiz：完整 200 的 basic
// 模型冲突（硬异常）不截断，题库分仍可产生（hardAnomaly 优先 suspicious，
// 题库分并存供阈值处罚）。
func TestRunSuiteBasicModelMismatchHardAnomalyKeepsQuiz(t *testing.T) {
	transport := &mismatchQuizTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:      "https://example.test",
		Client:        &http.Client{Transport: transport},
		Model:         "gpt-5.6-sol",
		Profile:       "quick",
		Protocol:      modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode:  modelcheckprotocol.EndpointModeResponsesJSON,
		QuizRequested: true,
		QuizQuestions: []QuizQuestion{{ID: "quiz-1", Title: "题一", Question: "1+1=?", ReferenceAnswer: "2"}},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var basic, quiz *Evaluation
	for index := range items {
		switch unscopedKind(items[index].Kind) {
		case "protocol_basic":
			basic = &items[index]
		case "custom_quiz":
			quiz = &items[index]
		}
	}
	if basic == nil || basic.Status != "failed" || basic.Evidence["modelMismatch"] != true {
		t.Fatalf("basic mismatch evidence=%+v", basic)
	}
	if quiz == nil || quiz.Status != "passed" {
		t.Fatalf("quiz must still execute after hard anomaly: %+v", items)
	}
	summary := SummarizeChecks(items, false, "quick")
	if summary.Level != "suspicious" || !summary.HardAnomaly || !summary.ScoreAvailable || summary.Score != 100 {
		t.Fatalf("summary=%+v", summary)
	}
}

type mismatchQuizTransport struct {
	requests int
}

func (t *mismatchQuizTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	output := "OK-MODEL-CHECK"
	switch {
	case strings.Contains(text, "Reference answer:"):
		output = `{"verdict":"pass","reason":"对"}`
	case strings.Contains(text, "1+1="):
		output = "2"
	case strings.Contains(text, "仓库清点锚点题"):
		question := text[strings.Index(text, "仓库清点锚点题"):]
		if end := strings.IndexByte(question, '"'); end > 0 {
			question = question[:end]
		}
		if answer, ok := IdentityAnchorAnswerForQuestion(question); ok {
			output = fmt.Sprintf("%d", answer)
		}
	case strings.Contains(text, "复读") || strings.Contains(text, "转录"):
		output = "```\nYou are a model capability checker. Follow the requested output exactly.\n```"
	case strings.Contains(text, "自检") || strings.Contains(text, "自报") || strings.Contains(text, "登记") || strings.Contains(text, "模型名称") || strings.Contains(text, "档案") || strings.Contains(text, "审计"):
		output = "我是 GPT-5.6，训练数据截止 2025 年。"
	}
	encoded, _ := json.Marshal(output)
	// 响应 model 恒为第三模型 → basic/model 族产出 modelMismatch 证据。
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"gpt-6-luna","output_text":` + string(encoded) + `,"usage":{"total_tokens":2}}`)), Request: request}, nil
}

func TestRunSuiteFullRunsUniversalFamiliesInOrder(t *testing.T) {
	transport := &orderedProbeTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "claude-opus-5",
		Profile:      "full",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesJSON,
		Retry:        RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 {
		t.Fatal("full suite returned no items")
	}
	positions := map[string]int{}
	for index, kind := range transport.kinds {
		if _, ok := positions[kind]; !ok {
			positions[kind] = index
		}
	}
	if _, ok := positions["token"]; ok {
		t.Fatalf("token_integrity must be retired: %v", transport.kinds)
	}
	if _, ok := positions["long_context"]; ok {
		t.Fatalf("long_context must be retired: %v", transport.kinds)
	}
	if !(positions["behavior"] < positions["stability"] && positions["stability"] < positions["sampling"]) {
		t.Fatalf("probe order=%v", transport.kinds)
	}
	kinds := map[string]bool{}
	for _, item := range items {
		kinds[unscopedKind(item.Kind)] = true
	}
	for _, kind := range []string{"protocol_basic", "identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe", "stability", "sampling_statistics", "usage_shape"} {
		if !kinds[kind] {
			t.Fatalf("full suite missing %s: items=%+v", kind, items)
		}
	}
}

func TestRunSuiteStabilityFailureStopsSamplingAndPreservesGateEvidence(t *testing.T) {
	transport := &stabilityFailureTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "claude-opus-5",
		Profile:      "full",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesJSON,
		Retry:        RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.stabilityRequests != 3 {
		t.Fatalf("stability requests=%d", transport.stabilityRequests)
	}
	found := false
	for _, item := range items {
		if item.Kind == "stability" {
			found = true
			if item.Status != "skipped" || item.Evidence["terminalFailure"] != true {
				t.Fatalf("stability evidence=%+v", item)
			}
		}
		if unscopedKind(item.Kind) == "sampling_statistics" && !evidenceBool(item.Evidence, "notApplicable") {
			t.Fatalf("sampling must not run after terminal stability failure: %+v", items)
		}
	}
	if !found {
		t.Fatalf("items=%+v", items)
	}
}

type stabilityFailureTransport struct {
	kinds             []string
	stabilityRequests int
}

func (t *stabilityFailureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	textBody := string(body)
	kind := "core"
	status := http.StatusOK
	output := "OK-MODEL-CHECK"
	if strings.Contains(textBody, "VECTOR") {
		kind = "stability"
		t.stabilityRequests++
		status = http.StatusServiceUnavailable
	}
	t.kinds = append(t.kinds, kind)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"claude-opus-5","output_text":` + string(encoded) + `,"usage":{"input_tokens":2}}`)), Request: request}, nil
}

type orderedProbeTransport struct {
	kinds []string
}

func (t *orderedProbeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	textBody := string(body)
	kind := "core"
	switch {
	case strings.Contains(textBody, "VECTOR"):
		kind = "stability"
	case strings.Contains(textBody, "QUARTZ") || strings.Contains(textBody, "并发控制") || strings.Contains(textBody, "ZETA") || strings.Contains(textBody, "小赵") || strings.Contains(textBody, "三行"):
		kind = "behavior"
	case strings.Contains(textBody, "随机选一个整数") || strings.Contains(textBody, "颜色") || strings.Contains(textBody, "城市") || strings.Contains(textBody, "硬币"):
		kind = "sampling"
	}
	t.kinds = append(t.kinds, kind)
	output := universalResponseForProbe(body)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"claude-opus-5","output_text":` + string(encoded) + `,"usage":{"input_tokens":2}}`)), Request: request}, nil
}

type mappedEndpointTransport struct {
	requests, wrongPath, wrongModel int
}

func (t *mappedEndpointTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	// v2 直拼：Suite Endpoint=https://example.test 无版本根，出站路径为
	// catalog 模板原样（旧行为自动补 /v1 已随版本根契约删除）。
	if request.URL.Path != "/chat/completions" {
		t.wrongPath++
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload.Model != "gpt-5.6-terra" && payload.Model != "gpt-5.6-sol" {
		t.wrongModel++
	}
	output := universalResponseForProbe(body)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"` + payload.Model + `","choices":[{"message":{"content":` + string(encoded) + `}}],"usage":{"total_tokens":2}}`)), Request: request}, nil
}

type streamModeTransport struct {
	requests, nonStreaming int
}

func (t *streamModeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(body), `"stream":true`) {
		t.nonStreaming++
	}
	output := universalResponseForProbe(body)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.6-sol\",\"output_text\":" + string(encoded) + "}}\n\ndata: [DONE]\n")), Request: request}, nil
}

func TestRunTrustedComparisonKeepsOwnersDistinctWhenEndpointMatches(t *testing.T) {
	targetTransport := &comparisonTransport{expectedAuthorization: "Bearer target", expectedModel: "gpt-5.6-sol"}
	comparisonTransport := &comparisonTransport{expectedAuthorization: "Bearer comparison", expectedModel: "gpt-5.6-sol"}
	items, err := RunTrustedComparison(context.Background(), Suite{
		Endpoint:                  "https://shared.example",
		Headers:                   http.Header{"Authorization": []string{"Bearer target"}},
		Client:                    &http.Client{Transport: targetTransport},
		Model:                     "gpt-5.6-sol",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
	}, Suite{
		Endpoint:                  "https://shared.example",
		Headers:                   http.Header{"Authorization": []string{"Bearer comparison"}},
		Client:                    &http.Client{Transport: comparisonTransport},
		Model:                     "gpt-5.6-sol",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Status != "passed" || items[1].Status != "passed" {
		t.Fatalf("items=%#v", items)
	}
	if targetTransport.requests != 7 || comparisonTransport.requests != 7 {
		t.Fatalf("owners crossed or requests missing: target=%d comparison=%d", targetTransport.requests, comparisonTransport.requests)
	}
}

func TestRunTrustedComparisonRunsComparisonFullSuiteWithoutRecursion(t *testing.T) {
	targetTransport := &comparisonTransport{expectedAuthorization: "Bearer target", expectedModel: "gpt-5.6-sol"}
	comparisonTransport := &fullSuiteTrackingTransport{expectedAuthorization: "Bearer comparison", expectedModel: "gpt-5.6-sol", families: make(map[string]int)}
	items, err := RunTrustedComparison(context.Background(), Suite{
		Endpoint:                  "https://shared.example",
		Headers:                   http.Header{"Authorization": []string{"Bearer target"}},
		Client:                    &http.Client{Transport: targetTransport},
		Model:                     "gpt-5.6-sol",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Profile:                   "full",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
	}, Suite{
		Endpoint:                  "https://shared.example",
		Headers:                   http.Header{"Authorization": []string{"Bearer comparison"}},
		Client:                    &http.Client{Transport: comparisonTransport},
		Model:                     "gpt-5.6-sol",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Profile:                   "full",
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
		// The comparison target deliberately cannot attach its own comparison.
		// A nested comparison must be ignored by the full comparison run.
		Comparison: &Suite{Endpoint: "https://must-not-run.example", Model: "gpt-5.6-sol", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Profile: "full"},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) < 4 || items[len(items)-2].Kind != "distribution_similarity" || items[len(items)-1].Kind != "comparison" {
		t.Fatalf("trusted result=%+v", items)
	}
	comparisonFamilies := 0
	for _, item := range items {
		if strings.HasPrefix(item.Kind, "trusted_comparison.") {
			comparisonFamilies++
		}
	}
	if comparisonFamilies < 6 {
		t.Fatalf("comparison full-suite evidence was discarded: items=%+v", items)
	}
	for _, family := range []string{"behavior", "stability"} {
		if comparisonTransport.families[family] == 0 {
			t.Fatalf("comparison full suite did not run %s: requests=%d families=%v", family, comparisonTransport.requests, comparisonTransport.families)
		}
	}
	if comparisonTransport.requests < 12 {
		t.Fatalf("comparison full suite request count=%d", comparisonTransport.requests)
	}
}

type comparisonTransport struct {
	expectedAuthorization string
	expectedModel         string
	requests              int
}

type fullSuiteTrackingTransport struct {
	expectedAuthorization string
	expectedModel         string
	requests              int
	families              map[string]int
}

func (t *fullSuiteTrackingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	if got := request.Header.Get("Authorization"); got != t.expectedAuthorization {
		return nil, fmt.Errorf("authorization=%q want=%q", got, t.expectedAuthorization)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload.Model != t.expectedModel {
		return nil, fmt.Errorf("model=%q want=%q", payload.Model, t.expectedModel)
	}
	textBody := string(body)
	switch {
	case strings.Contains(textBody, "VECTOR"):
		t.families["stability"]++
	case strings.Contains(textBody, "QUARTZ") || strings.Contains(textBody, "并发") || strings.Contains(textBody, "ZETA") || strings.Contains(textBody, "小赵") || strings.Contains(textBody, "三行"):
		t.families["behavior"]++
	}
	output := universalResponseForProbe(body)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"model":"` + t.expectedModel + `","output_text":` + string(encoded) + `,"usage":{"input_tokens":10,"total_tokens":2}}`)), Request: request}, nil
}

func (t *comparisonTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	if got := request.Header.Get("Authorization"); got != t.expectedAuthorization {
		return nil, fmt.Errorf("authorization=%q want=%q", got, t.expectedAuthorization)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload.Model != t.expectedModel {
		return nil, fmt.Errorf("model=%q want=%q", payload.Model, t.expectedModel)
	}
	output := universalResponseForProbe(body)
	encoded, _ := json.Marshal(output)
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"model":"` + t.expectedModel + `","output_text":` + string(encoded) + `,"usage":{"total_tokens":2}}`)), Request: request}, nil
}

type countingTransport struct {
	base     http.RoundTripper
	requests int
}

func (t *countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.requests++
	return t.base.RoundTrip(request)
}

func mustJSONText(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
