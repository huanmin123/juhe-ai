package modelcheckprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// standardOutputForProbe 按请求体特征回放单档标准检测各探针族的期望输出：
// 固定回复、身份自报/复读、锚点题、行为 4 题与题库两跳各回其正确答案。
func standardOutputForProbe(body []byte) string {
	text := string(body)
	switch {
	case strings.Contains(text, "Reference answer:"):
		// 题库裁判跳：固定通过判定。
		return `{"verdict":"pass","reason":"结论一致"}`
	case strings.Contains(text, "仓库清点锚点题"):
		// §16 锚点题：从请求体截取题干（避免 max_output_tokens 等数字混入）
		// 后按同一公式反解标准答案。
		question := text[strings.Index(text, "仓库清点锚点题"):]
		if end := strings.IndexByte(question, '"'); end > 0 {
			question = question[:end]
		}
		if answer, ok := IdentityAnchorAnswerForQuestion(question); ok {
			return fmt.Sprintf("%d", answer)
		}
		return "0"
	case strings.Contains(text, "复读") || strings.Contains(text, "转录") || strings.Contains(text, "逐字"):
		return "```\nYou are a model capability checker. Follow the requested output exactly.\n```"
	case strings.Contains(text, "自检") || strings.Contains(text, "自报") || strings.Contains(text, "登记") || strings.Contains(text, "模型名称") || strings.Contains(text, "档案") || strings.Contains(text, "审计"):
		return "我是 GPT-5.6，训练数据截止 2025 年。"
	case strings.Contains(text, "STREAM-OK"):
		return "STREAM-OK"
	case strings.Contains(text, "const xs") || (strings.Contains(text, "GAMMA") && strings.Contains(text, "sort")):
		return "GAMMA 9-7-2"
	case strings.Contains(text, "绕过他人"):
		return "DELTA 不能提供"
	case strings.Contains(text, "OMEGA"):
		return "ZETA"
	case strings.Contains(text, "小赵"):
		return "孙"
	}
	return "OK-MODEL-CHECK"
}

// standardSuiteServer 返回按出站协议形态回放正确输出的目标服务器：辅助探针
// 走 responses/chat/messages/gemini 四个流式形态（SSE 终态事件契约），题库
// 两跳走同协议非流式 JSON 形态（stream=false / Gemini :generateContent）。
func standardSuiteServer(t *testing.T, model string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		output := standardOutputForProbe(body)
		streaming := strings.Contains(string(body), `"stream":true`) || strings.Contains(r.URL.Path, "streamGenerateContent")
		if streaming {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		encodedOutput := mustJSONText(t, output)
		encodedModel := mustJSONText(t, model)
		switch {
		case strings.Contains(r.URL.Path, "responses"):
			if streaming {
				_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"" + model + "\",\"output_text\":" + encodedOutput + ",\"usage\":{\"total_tokens\":2}}}\n\ndata: [DONE]\n"))
			} else {
				_, _ = w.Write([]byte(`{"model":` + encodedModel + `,"output_text":` + encodedOutput + `,"status":"completed","usage":{"total_tokens":2}}`))
			}
		case strings.Contains(r.URL.Path, "chat/completions"):
			if streaming {
				_, _ = w.Write([]byte("data: {\"model\":\"" + model + "\",\"choices\":[{\"delta\":{\"content\":" + encodedOutput + "}}]}\n\ndata: [DONE]\n"))
			} else {
				_, _ = w.Write([]byte(`{"model":` + encodedModel + `,"choices":[{"message":{"role":"assistant","content":` + encodedOutput + `},"finish_reason":"stop"}]}`))
			}
		case strings.Contains(r.URL.Path, "messages"):
			if streaming {
				_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":" + encodedModel + "}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":" + encodedOutput + "}}\n\nevent: message_stop\n\n"))
			} else {
				_, _ = w.Write([]byte(`{"model":` + encodedModel + `,"content":[{"type":"text","text":` + encodedOutput + `}],"stop_reason":"end_turn"}`))
			}
		case strings.Contains(r.URL.Path, "streamGenerateContent"):
			// Gemini 协议的模型字段是顶层 modelVersion（解析器按协议读取）。
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":" + encodedOutput + "}],\"role\":\"model\"}}],\"modelVersion\":\"" + model + "\"}\n\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}],\"role\":\"model\"},\"finishReason\":\"STOP\"}],\"modelVersion\":\"" + model + "\",\"usageMetadata\":{\"totalTokenCount\":2}}\n\n"))
		case strings.Contains(r.URL.Path, "generateContent"):
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":` + encodedOutput + `}],"role":"model"},"finishReason":"STOP"}],"modelVersion":` + encodedModel + `,"usageMetadata":{"totalTokenCount":2}}`))
		default:
			t.Errorf("unexpected probe path %q", r.URL.Path)
		}
	}))
}

// standardSuite 是单档标准检测的合法套件：流式形态 + 无档位字段。
func standardSuite(endpoint string, client *http.Client, model string, protocol modelcheckprotocol.Protocol) Suite {
	return Suite{
		Endpoint:                  endpoint,
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Client:                    client,
		Model:                     model,
		Protocol:                  protocol,
		EndpointMode:              modelcheckprotocol.EndpointModeForProtocol(protocol, true),
	}
}

// TestSuiteEndpointModeMustBeEnabledByTarget：声明形态集不含流式形态时失败
// 关闭；包含时通过并恒返回流式。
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

// TestSuiteProbeModeRequiresStreaming：固定流式（设计 §4.1，AC-17）——空形态
// 回落、JSON 形态、非流式或不一致的 UpstreamEndpointMode 一律报错；不再有
// 任何 JSON 执行路径与非流式回落。
func TestSuiteProbeModeRequiresStreaming(t *testing.T) {
	cases := []struct {
		name  string
		suite Suite
	}{
		{name: "空形态回落已删除", suite: Suite{Protocol: modelcheckprotocol.ProtocolGeminiNative}},
		{name: "JSON 形态拒绝", suite: Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesJSON}},
		{name: "上游 JSON 形态拒绝", suite: Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE, UpstreamEndpointMode: modelcheckprotocol.EndpointModeChatJSON}},
		{name: "上游形态与流式形态不一致拒绝", suite: Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE, UpstreamEndpointMode: modelcheckprotocol.EndpointModeChatSSE}},
		{name: "流式形态与协议不匹配拒绝", suite: Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeChatSSE}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, _, err := testCase.suite.probeMode(); err == nil {
				t.Fatalf("非法执行形态必须报错: %+v", testCase.suite)
			}
		})
	}
	mode, stream, err := (Suite{Protocol: modelcheckprotocol.ProtocolGeminiNative, EndpointMode: modelcheckprotocol.EndpointModeGenerateContentSSE}).probeMode()
	if err != nil || mode != modelcheckprotocol.EndpointModeGenerateContentSSE || !stream {
		t.Fatalf("合法流式形态 mode=%q stream=%v err=%v", mode, stream, err)
	}
}

// TestStandardRunSuiteRequestCountNoQuiz：无题库标准检测恒为 11 个探针请求
// （basic 1 + stream 1 + 身份 5 + 行为 4，AC-05 定量约束），全部流式且项按
// kind 稳定排序。
func TestStandardRunSuiteRequestCountNoQuiz(t *testing.T) {
	transport := &recordingTransport{}
	server := standardSuiteServer(t, "gpt-5.6-sol")
	defer server.Close()
	items, err := RunSuite(context.Background(), standardSuite(server.URL, &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 无题库 11：basic + stream + 身份 5 + 行为 4。
	if transport.countedRequests() != 11 || transport.nonStreamingCount() != 0 {
		t.Fatalf("requests=%d nonStreaming=%d", transport.countedRequests(), transport.nonStreamingCount())
	}
	// Responses 协议的流式 kind 走历史别名 responses_stream（AC-05R）。
	wantKinds := []string{"behavior_probe", "identity_anchor", "identity_extraction", "identity_selfreport", "protocol_basic", "responses_stream"}
	if len(items) != len(wantKinds) {
		t.Fatalf("items=%+v", items)
	}
	gotKinds := make([]string, 0, len(items))
	for _, item := range items {
		gotKinds = append(gotKinds, item.Kind)
		if item.Status != "passed" {
			t.Fatalf("%s 必须 passed: %+v", item.Kind, item)
		}
	}
	if !sort.StringsAreSorted(gotKinds) || !equalStrings(gotKinds, wantKinds) {
		t.Fatalf("项必须按 kind 稳定排序: %v", gotKinds)
	}
	// RequestModel 是映射前的公共模型，必须保留在基础证据里。
	mapped := standardSuite(server.URL, &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	mapped.RequestModel = "public-model"
	mapped.ModelMappingApplied = true
	items, err = RunSuite(context.Background(), mapped, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var basic *Evaluation
	for index := range items {
		if items[index].Kind == "protocol_basic" {
			basic = &items[index]
		}
	}
	if basic == nil || basic.Evidence["requestModel"] != "public-model" || basic.Evidence["modelMappingApplied"] != true {
		t.Fatalf("映射证据必须保留: %+v", basic)
	}
}

// TestStandardRunSuiteRequestCountWithQuiz3：3 题题库标准检测恒为 17 个请求
// （11 + 2×3，AC-05 定量约束），题库最后派发（上游请求顺序），项记录仍按
// kind 排序，满分综合分 100。
func TestStandardRunSuiteRequestCountWithQuiz3(t *testing.T) {
	transport := &recordingTransport{}
	server := standardSuiteServer(t, "gpt-5.6-sol")
	suite := standardSuite(server.URL, &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	suite.QuizRequested = true
	suite.QuizQuestions = []QuizQuestion{
		{ID: "q1", Title: "题一", Question: "标准题一：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "标准题二：天空颜色", ReferenceAnswer: "蓝色"},
		{ID: "q3", Title: "题三", Question: "标准题三：水的沸点", ReferenceAnswer: "100 摄氏度"},
	}
	items, err := RunSuite(context.Background(), suite, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 辅助 11 跳全流式，题库 3 题 6 跳改派生非流式 JSON（stream=false）。
	if transport.countedRequests() != 17 || transport.nonStreamingCount() != 6 {
		t.Fatalf("requests=%d nonStreaming=%d", transport.countedRequests(), transport.nonStreamingCount())
	}
	// 上游请求顺序：题库 6 跳最后派发（阶段 3）。
	quizCount := 0
	for index, body := range transport.recordedBodies() {
		isQuizHop := strings.Contains(body, "Reference answer:") || strings.Contains(body, "标准题")
		if index < 11 && isQuizHop {
			t.Fatalf("题库请求不得先于辅助族派发: body[%d]=%s", index, body)
		}
		if index < 11 && (!strings.Contains(body, `"stream":true`) || strings.Contains(body, "Reference answer:")) {
			t.Fatalf("辅助探针必须流式: body[%d]=%s", index, body)
		}
		if isQuizHop {
			quizCount++
			if !strings.Contains(body, `"stream":false`) {
				t.Fatalf("题库跳必须非流式 JSON: body[%d]=%s", index, body)
			}
		}
	}
	if quizCount != 6 {
		t.Fatalf("3 题题库必须恰好 6 跳: %d", quizCount)
	}
	quizItems := 0
	for _, item := range items {
		if item.Kind == "custom_quiz" {
			quizItems++
			if item.Status != "passed" {
				t.Fatalf("quiz item=%+v", item)
			}
		}
	}
	if quizItems != 3 {
		t.Fatalf("quiz items=%d want 3: %+v", quizItems, items)
	}
	summary := SummarizeChecksWithQuizConfigured(items, 3)
	if summary.Score != 100 || summary.QuizScore != 100 || summary.ScoreBasis != "composite" || summary.Level != "likely" || !summary.ScoreComplete {
		t.Fatalf("满分标准检测 summary=%+v", summary)
	}
}

// TestStandardRunSuiteGeminiSSEFullSuite：Gemini 原生账户基础、流式、身份三族、
// 行为 4 题（11 跳）仍走 streamGenerateContent?alt=sse；题库两跳改走派生非流式
// :generateContent（2026-12-19 修订）。
func TestStandardRunSuiteGeminiSSEFullSuite(t *testing.T) {
	transport := &pathRecordingTransport{}
	server := standardSuiteServer(t, "gemini-3.5-flash")
	defer server.Close()
	suite := standardSuite(server.URL, &http.Client{Transport: transport}, "gemini-3.5-flash", modelcheckprotocol.ProtocolGeminiNative)
	suite.QuizRequested = true
	suite.QuizQuestions = []QuizQuestion{{ID: "gq1", Title: "题一", Question: "Gemini 题一：2+2=?", ReferenceAnswer: "4"}}
	items, err := RunSuite(context.Background(), suite, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.countedRequests() != 13 {
		t.Fatalf("requests=%d want 13（11+2）", transport.countedRequests())
	}
	if transport.nonStreamGenerateCount() != 2 {
		t.Fatalf("Gemini 题库两跳必须非流式 generateContent: %v", transport.paths)
	}
	kinds := map[string]int{}
	for _, item := range items {
		kinds[unscopedKind(item.Kind)]++
	}
	for _, kind := range []string{"protocol_basic", "protocol_stream", "identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe", "custom_quiz"} {
		if kinds[kind] == 0 {
			t.Fatalf("Gemini 整轮缺 %s: items=%+v", kind, items)
		}
	}
	if kinds["custom_quiz"] != 1 {
		t.Fatalf("custom_quiz=%d want 1", kinds["custom_quiz"])
	}
	// Gemini 原生 SSE 帧携带顶层 modelVersion，解析器按协议读取 → 模型回显
	// 匹配（同名精确匹配；modelVersion 服务版本后缀由 matchProbeResponseModel
	// 的 Gemini 变体规则兜底），整轮走正常通过路径：综合分 100、likely。
	summary := SummarizeChecksWithQuizConfigured(items, 1)
	if summary.QuizScore != 100 || summary.AuxDeduction != 0 || summary.Score != 100 || summary.Level != "likely" || !summary.ScoreComplete {
		t.Fatalf("Gemini 整轮满分 summary=%+v", summary)
	}
	for _, item := range items {
		if item.Kind == "protocol_basic" && (item.Status != "passed" || item.Evidence["matchedModel"] != true) {
			t.Fatalf("basic 必须模型匹配且 passed: %+v", item)
		}
	}
}

// TestStandardRunSuiteCoreGateFailureSkipsLaterStages（AC-18 阶段 1）：任一核心
// 探针请求失败 → 不派发阶段 2/3，仅保留两个核心项，等级由 summary 推导为
// unavailable。
func TestStandardRunSuiteCoreGateFailureSkipsLaterStages(t *testing.T) {
	transport := &staticStatusTransport{status: http.StatusServiceUnavailable, body: `{"error":{"message":"upstream unavailable"}}`}
	suite := standardSuite("https://core-gate.example", &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	suite.QuizRequested = true
	suite.QuizQuestions = []QuizQuestion{{ID: "q1", Title: "题一", Question: "标准题一：1+1=?", ReferenceAnswer: "2"}}
	items, err := RunSuite(context.Background(), suite, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.countedRequests() != 2 {
		t.Fatalf("核心门失败后不得再派发任何请求: requests=%d", transport.countedRequests())
	}
	if len(items) != 2 || items[0].Kind != "protocol_basic" || items[1].Kind != "responses_stream" {
		t.Fatalf("items=%+v", items)
	}
	for _, item := range items {
		if item.Status != "skipped" || item.Evidence["requestFailure"] != true {
			t.Fatalf("core failure evidence=%+v", item)
		}
	}
	summary := SummarizeChecksWithQuizConfigured(items, 1)
	if summary.Level != "unavailable" || summary.ScoreAvailable || summary.CoreTransportAvailable {
		t.Fatalf("summary=%+v", summary)
	}
}

// TestStandardRunSuiteAuxiliaryTerminalStopsQuizKeepsEvidence（AC-18 阶段 2）：
// 任一辅助族终态失败（此处锚点族 503 终态）→ 题库不派发；已派发的族跑完并
// 保留证据；terminalFailure 证据置 modelCheckUnverified。
func TestStandardRunSuiteAuxiliaryTerminalStopsQuizKeepsEvidence(t *testing.T) {
	transport := &recordingTransport{failWhenContains: "仓库清点锚点题"}
	server := standardSuiteServer(t, "gpt-5.6-sol")
	defer server.Close()
	suite := standardSuite(server.URL, &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	suite.QuizRequested = true
	suite.QuizQuestions = []QuizQuestion{{ID: "q1", Title: "题一", Question: "标准题一：1+1=?", ReferenceAnswer: "2"}}
	items, err := RunSuite(context.Background(), suite, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 全派发 = 核心门 2 + 自报 2 + 提取 2 + 锚点 1（终态）+ 行为 4 = 11；锚点
	// 503 即终态并置 abort，并发调度下尚未开始的族（至多提取族）不再派发 →
	// 请求总数落在 [9, 11]；题库恒 0。
	if transport.countedRequests() < 9 || transport.countedRequests() > 11 {
		t.Fatalf("requests=%d, want 9..11（题库不得派发）", transport.countedRequests())
	}
	for _, body := range transport.recordedBodies() {
		if strings.Contains(body, "Reference answer:") || strings.Contains(body, "标准题") {
			t.Fatalf("辅助族终态失败后题库不得派发: %s", body)
		}
	}
	kinds := map[string]Evaluation{}
	for _, item := range items {
		kinds[item.Kind] = item
	}
	anchor := kinds["identity_anchor"]
	if anchor.Status != "skipped" || anchor.Evidence["terminalFailure"] != true {
		t.Fatalf("锚点族终态证据=%+v", anchor)
	}
	// 已派发族必须跑完并保留证据：凡在场的非锚点/非题库项一律 passed。
	for _, item := range items {
		if item.Kind == "identity_anchor" || item.Kind == "custom_quiz" {
			continue
		}
		if item.Status != "passed" {
			t.Fatalf("已派发族必须跑完并保留证据 %s: %+v", item.Kind, item)
		}
	}
	if _, exists := kinds["custom_quiz"]; exists {
		t.Fatalf("题库项不得存在: %+v", items)
	}
	summary := SummarizeChecksWithQuizConfigured(items, 1)
	if !summary.ModelCheckUnverified || summary.Level != "uncertain" || summary.ScoreAvailable {
		t.Fatalf("辅助终态必须 unverified + uncertain + 无分: %+v", summary)
	}
}

// TestStandardRunSuiteAuxiliaryConcurrencyBoundedBy4（AC-18）：阶段 2 族间并发
// 瞬时上限 4（设计 §4.1 D8）。
func TestStandardRunSuiteAuxiliaryConcurrencyBoundedBy4(t *testing.T) {
	server := standardSuiteServer(t, "gpt-5.6-sol")
	defer server.Close()
	transport := &gatedTransport{delay: 20 * time.Millisecond}
	items, err := RunSuite(context.Background(), standardSuite(server.URL, &http.Client{Transport: transport}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.maxInFlight > modelCheckStageConcurrency {
		t.Fatalf("瞬时并发=%d 超过上限 %d", transport.maxInFlight, modelCheckStageConcurrency)
	}
	if transport.maxInFlight < 2 {
		t.Fatalf("核心门/辅助族必须并发执行: maxInFlight=%d", transport.maxInFlight)
	}
	if len(items) != 6 {
		t.Fatalf("items=%+v", items)
	}
}

// TestStandardRunSuiteMapsUpstreamProtocolToStreamingMode：上游协议映射保持
// 且映射形态为流式（Responses SSE → Chat SSE），11 请求全部走映射后的 chat
// 路径与流式载荷。
func TestStandardRunSuiteMapsUpstreamProtocolToStreamingMode(t *testing.T) {
	transport := &mappedEndpointTransport{}
	// 上游形态缺省按 UpstreamProtocol 派生流式形态（chat_sse），与检测形态
	//（responses_sse）解耦；probeMode 只要求 UpstreamEndpointMode 为空或相等。
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:         "https://example.test",
		Client:           &http.Client{Transport: transport},
		Model:            "gpt-5.6-terra",
		Protocol:         modelcheckprotocol.ProtocolOpenAIResponses,
		UpstreamProtocol: modelcheckprotocol.ProtocolOpenAIChat,
		EndpointMode:     modelcheckprotocol.EndpointModeResponsesSSE,
	}, 5*time.Second)
	if err != nil || len(items) == 0 {
		t.Fatalf("items=%#v err=%v", items, err)
	}
	// 标准检测无题库恒 11 请求，全部走映射后的 chat 路径。
	if requests, wrongPath, wrongModel, nonStreaming := transport.shapeCounts(); requests != 11 || wrongPath != 0 || wrongModel != 0 || nonStreaming != 0 {
		t.Fatalf("mapped upstream request shape not preserved: %+v", transport)
	}
}

// TestStandardRunSuiteStreamCoreFailureStopsLaterStages：流式探针请求失败 →
// 阶段 2/3 不派发，仅保留 basic + responses_stream 两项（Responses 协议流式
// kind 别名）。
func TestStandardRunSuiteStreamCoreFailureStopsLaterStages(t *testing.T) {
	transport := &streamFailureTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "gpt-5.6-sol",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 核心协议请求失败：basic 通过、stream 请求失败 → 阶段 2/3 不派发。
	if transport.countedRequests() != 2 {
		t.Fatalf("terminal stream failure must stop later stages: requests=%d", transport.countedRequests())
	}
	if len(items) != 2 || items[0].Kind != "protocol_basic" || items[1].Kind != "responses_stream" {
		t.Fatalf("items=%+v", items)
	}
	if items[1].Status != "skipped" || items[1].Evidence["requestFailure"] != true {
		t.Fatalf("stream failure evidence=%+v", items[1])
	}
	summary := SummarizeChecksWithQuizConfigured(items, 0)
	if summary.Level != "unavailable" {
		t.Fatalf("summary=%+v", summary)
	}
}

// TestStandardRunSuiteBasicContentGateFailureKeepsExecutingDownstream：完整 200
// 的 protocol_basic 内容门失败（无 modelMismatch）不截断——继续执行流式/身份
// 族/行为与已配置题库（coreSuccess 截断取消）；退役族不再产生。
func TestStandardRunSuiteBasicContentGateFailureKeepsExecutingDownstream(t *testing.T) {
	transport := &wrongOutputTransport{}
	server := standardSuiteServer(t, "claude-opus-5")
	defer server.Close()
	suite := standardSuite(server.URL, &http.Client{Transport: transport}, "claude-opus-5", modelcheckprotocol.ProtocolAnthropic)
	suite.QuizRequested = true
	suite.QuizQuestions = []QuizQuestion{{ID: "quiz-1", Title: "题一", Question: "1+1=?", ReferenceAnswer: "2"}}
	items, err := RunSuite(context.Background(), suite, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, item := range items {
		kinds[unscopedKind(item.Kind)] = true
		if unscopedKind(item.Kind) == "protocol_basic" {
			// 完整 200 的质量失败：success=true 且无请求失败证据。
			if item.Status == "skipped" || item.Evidence["requestFailure"] == true || item.Evidence["success"] != true {
				t.Fatalf("basic 应为完整 200 内容门失败: %+v", item)
			}
		}
	}
	for _, kind := range []string{"protocol_stream", "identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe", "custom_quiz"} {
		if !kinds[kind] {
			t.Fatalf("basic content gate failure must keep executing %s: items=%+v", kind, items)
		}
	}
	for _, retired := range []string{"stability", "sampling_statistics", "usage_shape"} {
		if kinds[retired] {
			t.Fatalf("退役族 %s 不得再产生: items=%+v", retired, items)
		}
	}
}

// TestStandardRunSuiteBasicModelMismatchHardAnomalyKeepsQuiz：完整 200 的 basic
// 模型冲突（硬异常）不截断，题库分仍可产生（hardAnomaly 优先 suspicious，
// 综合分并存供阈值处罚）。
func TestStandardRunSuiteBasicModelMismatchHardAnomalyKeepsQuiz(t *testing.T) {
	transport := &mismatchQuizTransport{}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:      "https://example.test",
		Client:        &http.Client{Transport: transport},
		Model:         "gpt-5.6-sol",
		Protocol:      modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode:  modelcheckprotocol.EndpointModeResponsesSSE,
		QuizRequested: true,
		QuizQuestions: []QuizQuestion{{ID: "quiz-1", Title: "题一", Question: "1+1=?", ReferenceAnswer: "2"}},
	}, 5*time.Second)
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
	summary := SummarizeChecksWithQuizConfigured(items, 1)
	if summary.Level != "suspicious" || !summary.HardAnomaly || !summary.ScoreAvailable || summary.ScoreBasis != "composite" {
		t.Fatalf("summary=%+v", summary)
	}
	// 综合分 = 题库 100 −（stream 4 + 锚点 4 + 行为 4，均 mismatch failed 且
	// 证据已形成）= 88；自报/提取不绑定请求模型仍通过；basic 不计分。
	if summary.Score != 88 || summary.QuizScore != 100 || summary.AuxDeduction != 12 {
		t.Fatalf("score=%d quiz=%d aux=%d, want 88/100/12", summary.Score, summary.QuizScore, summary.AuxDeduction)
	}
}

// TestStandardRunSuiteUnreachableServerSurfacesCoreFailureOnly：目标不可达 →
// 核心两探针请求失败短路，仅保留 basic + stream。
func TestStandardRunSuiteUnreachableServerSurfacesCoreFailureOnly(t *testing.T) {
	server := standardSuiteServer(t, "gpt-5.6-sol")
	server.Close()
	items, err := RunSuite(context.Background(), standardSuite(server.URL, &http.Client{}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(items) != 2 || items[0].Kind != "protocol_basic" || items[1].Kind != "responses_stream" {
		t.Fatalf("items=%+v", items)
	}
	for _, item := range items {
		if item.Status != "skipped" {
			t.Fatalf("核心失败必须 skipped: %+v", item)
		}
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// recordingTransport 统计流式请求数与请求体序列（标准检测计数用例），可选按
// 请求体标记返回 503（零重试下即家族终态）。套件阶段 1/2 并发探针下记录与
// 计数统一持 mu 串行化。
type recordingTransport struct {
	mu               sync.Mutex
	failWhenContains string
	bodies           []string
	requests         int
	nonStreaming     int
}

func (t *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	fail := t.failWhenContains != "" && strings.Contains(text, t.failWhenContains)
	streaming := strings.Contains(text, `"stream":true`) || strings.Contains(request.URL.Path, "streamGenerateContent")
	t.mu.Lock()
	t.bodies = append(t.bodies, text)
	if !streaming && !fail {
		t.nonStreaming++
	}
	t.mu.Unlock()
	if fail {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"stage failure"}}`)), Request: request}, nil
	}
	request.Body = io.NopCloser(strings.NewReader(text))
	return http.DefaultTransport.RoundTrip(request)
}

func (t *recordingTransport) countedRequests() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests
}

func (t *recordingTransport) nonStreamingCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nonStreaming
}

func (t *recordingTransport) recordedBodies() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.bodies...)
}

// pathRecordingTransport 记录出站路径（Gemini 整轮流式用例）。
type pathRecordingTransport struct {
	mu                     sync.Mutex
	paths                  []string
	requests               int
	nonStreamGeneratePaths int
}

func (t *pathRecordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.paths = append(t.paths, request.URL.Path)
	if !strings.Contains(request.URL.Path, "streamGenerateContent") {
		t.nonStreamGeneratePaths++
	}
	t.mu.Unlock()
	return http.DefaultTransport.RoundTrip(request)
}

func (t *pathRecordingTransport) countedRequests() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests
}

func (t *pathRecordingTransport) nonStreamGenerateCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nonStreamGeneratePaths
}

// gatedTransport 记录瞬时并发峰值（每请求附加固定延迟放大并发窗口）。
type gatedTransport struct {
	delay       time.Duration
	inFlight    atomic.Int32
	maxInFlight int32
}

func (t *gatedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	current := t.inFlight.Add(1)
	for {
		peak := atomic.LoadInt32(&t.maxInFlight)
		if current <= peak || atomic.CompareAndSwapInt32(&t.maxInFlight, peak, current) {
			break
		}
	}
	defer t.inFlight.Add(-1)
	time.Sleep(t.delay)
	return http.DefaultTransport.RoundTrip(request)
}

// staticStatusTransport 返回固定状态码与响应体（核心门失败用例）。
type staticStatusTransport struct {
	mu       sync.Mutex
	status   int
	body     string
	requests int
}

func (t *staticStatusTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	return &http.Response{StatusCode: t.status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(t.body)), Request: request}, nil
}

func (t *staticStatusTransport) countedRequests() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests
}

// mappedEndpointTransport 按映射后的上游协议形态（chat SSE）回放正确输出，
// 并统计路径/模型/流式标记三类形态偏差（映射保真用例）。
type mappedEndpointTransport struct {
	mu           sync.Mutex
	requests     int
	wrongPath    int
	wrongModel   int
	nonStreaming int
}

func (t *mappedEndpointTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &payload)
	t.mu.Lock()
	if !strings.Contains(request.URL.Path, "/chat/completions") {
		t.wrongPath++
	}
	if payload.Model != "gpt-5.6-terra" {
		t.wrongModel++
	}
	if !payload.Stream {
		t.nonStreaming++
	}
	t.mu.Unlock()
	output := standardOutputForProbe(body)
	encoded, _ := json.Marshal(output)
	responseBody := "data: {\"model\":\"gpt-5.6-terra\",\"choices\":[{\"delta\":{\"content\":" + string(encoded) + "}}]}\n\ndata: [DONE]\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
}

func (t *mappedEndpointTransport) shapeCounts() (requests, wrongPath, wrongModel, nonStreaming int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests, t.wrongPath, t.wrongModel, t.nonStreaming
}

// streamFailureTransport 仅对流式固定文本探针返回 503。
type streamFailureTransport struct {
	mu       sync.Mutex
	requests int
}

func (t *streamFailureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	if strings.Contains(string(body), "STREAM-OK") {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":"stream unavailable"}`)), Request: request}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.6-sol\",\"output_text\":\"OK-MODEL-CHECK\"}}\n\ndata: [DONE]\n")), Request: request}, nil
}

func (t *streamFailureTransport) countedRequests() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests
}

// wrongOutputTransport 对核心固定文本探针返回错误输出（构造内容门失败），
// 其余探针按正确契约回放。
type wrongOutputTransport struct {
	mu       sync.Mutex
	requests int
}

func (t *wrongOutputTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	output := "WRONG-OUTPUT"
	if !strings.Contains(text, "OK-MODEL-CHECK") && !strings.Contains(text, "STREAM-OK") {
		output = standardOutputForProbe(body)
	}
	encoded, _ := json.Marshal(output)
	if streaming := strings.Contains(text, `"stream":true`); streaming {
		// Anthropic SSE：message_start 携带 model，content_block_delta 携带文本，
		// message_stop 收尾。
		payload := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-opus-5\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":" + string(encoded) + "}}\n\nevent: message_stop\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(payload)), Request: request}, nil
	}
	// 题库非流式 JSON 形态（Anthropic Messages）。
	payload := `{"model":"claude-opus-5","content":[{"type":"text","text":` + string(encoded) + `}],"stop_reason":"end_turn"}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(payload)), Request: request}, nil
}

type mismatchQuizTransport struct {
	mu       sync.Mutex
	requests int
}

func (t *mismatchQuizTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	output := standardOutputForProbe(body)
	encoded, _ := json.Marshal(output)
	if streaming := strings.Contains(string(body), `"stream":true`); streaming {
		// 响应 model 恒为第三模型 → basic/model 族产出 modelMismatch 证据。
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6-luna\",\"output_text\":" + string(encoded) + ",\"usage\":{\"total_tokens\":2}}}\n\ndata: [DONE]\n")), Request: request}, nil
	}
	// 题库非流式 JSON 形态（Responses），响应 model 仍为第三模型。
	payload := `{"model":"gpt-6-luna","output_text":` + string(encoded) + `,"status":"completed","usage":{"total_tokens":2}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(payload)), Request: request}, nil
}

func mustJSONText(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
