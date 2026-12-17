package modelcheckprobe

// w14f_probe_arms_test.go 用「按请求体标记失败的 Stage transport」驱动 RunSuite
// 各探针族的错误/终局分支，并直驱构建器与评估函数补齐剩余臂。
//
// 不可达语句登记（在当前契约下确实无法触发的臂，保持原文不改）：
//   - probe.go 各 Build* 内 json.Marshal / json.Unmarshal 错误臂（载荷为刚构造
//     的 map，序列化不失败）；
//   - probe.go buildBasicWithTunings 的 `generation == nil` 防御臂（BuildBasic
//     的 Gemini 载荷恒含 generationConfig）；
//   - probe.go Execute 内最终 http.NewRequestWithContext 错误臂（W2 接线后
//     由信封 Build 构造，本包 SSRF 校验已先行过滤同一 URL）；
//   - probe.go parseResponseDetailed 的 `payload == nil` continue 臂
//     （parseSSEResponseEvents 只收非空 JSON 载荷）与其 json.Marshal 错误臂；
//   - retry.go ExecuteWithRetry 循环自然退出臂（末次尝试必在循环内返回）；
//   - suite.go probeMode 之后的 tunedBasic 内部构建错误臂（协议与模式在
//     probeMode 已通过校验，同参数构建不会再失败）。
//
// 2026-12-17 通用化改造：structured/tool/token/长上下文构建器与家族已删除，
// 对应臂测试随删除收窄。2026-12-18 综合计分改造：分布相似度、稳定性与可信
// 对比路径退役，distribution/comparison 臂测试删除；行为题集裁为 4 题。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// ---- 探针构建器错误臂 ----

func TestW14fProbeBuilderArms(t *testing.T) {
	// 空 endpointMode 回落 BuildBasic（194）。
	if _, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIResponses, "w14f-m", "w14f-p", ""); err != nil {
		t.Fatalf("空模式应回落基础构建: %v", err)
	}
	// 基础构建在空模型下报错（201）。
	if _, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIResponses, "", "w14f-p", "responses_json"); err == nil {
		t.Fatalf("空模型构建应报错")
	}
	// 模式与协议不匹配（223）。
	if _, err := buildBasicWithTunings(modelcheckprotocol.ProtocolOpenAIResponses, "w14f-m", "w14f-p", "chat_json", false, 16, 0); err == nil {
		t.Fatalf("不匹配的 endpoint mode 应报错")
	}
	if message := responseErrorMessage("", nil); message != "" {
		t.Fatalf("nil 载荷的错误消息应为空: %q", message)
	}
}

func TestW14fSuiteHelperArms(t *testing.T) {
	// 固定流式（设计 §4.1）：空 Suite 无形态信息 → probeMode 失败关闭。
	if _, _, err := (Suite{}).probeMode(); err == nil {
		t.Fatal("空 Suite probeMode 必须报错")
	}
}

// ---- retry 错误臂 ----

func TestW14fRetryArms(t *testing.T) {
	// 零值 RetryOptions + 零超时 → DefaultTimeout 臂（47）。
	// W2 接线后 Execute 构造需契约形状请求（协议/模式/body/凭据），
	// 旧"空协议手工 Request"夹具随构造迁移更新为契约形状。
	w14fBasic, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIResponses, "w14f-m", "w14f-p", modelcheckprotocol.EndpointModeResponsesJSON)
	if err != nil {
		t.Fatal(err)
	}
	w14fHeaders := http.Header{}
	w14fHeaders.Set("Authorization", "Bearer w14f")
	result, err := ExecuteWithRetry(context.Background(), w14fBasic, Options{Endpoint: "http://w14f-target.test", Headers: w14fHeaders}, RetryOptions{})
	if err != nil {
		t.Fatalf("默认单尝试不应报错: %v", err)
	}
	if result.Success {
		t.Fatalf("控制器错误地址不应成功: %+v", result)
	}
	// 首次 Execute 失败 → attachRetry 空 attempts（83/120）。
	_, err = ExecuteWithRetry(context.Background(), Request{Path: "/v1/responses"}, Options{Endpoint: "w14f-controller-error"}, RetryOptions{Policy: testTimeoutPolicy()})
	if err == nil {
		t.Fatalf("传输失败应报错")
	}
	// 取消上下文 + 默认退避 → ctx.Err（151）。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ExecuteWithRetry(ctx, Request{Path: "/v1/responses"}, Options{Endpoint: "w14f-controller-error"}, RetryOptions{Policy: testTimeoutPolicy()}); err == nil {
		t.Fatalf("取消上下文应报错")
	}
}

// ---- behavior 评估臂 ----

func w14fBehaviorRun(outputs map[string]string, fail bool) func(context.Context, Request) (Result, error) {
	return func(_ context.Context, request Request) (Result, error) {
		if fail {
			return Result{}, errors.New("w14f behavior run failure")
		}
		var payload struct {
			Input string `json:"input"`
		}
		_ = json.Unmarshal(request.Body, &payload)
		output := "unrelated"
		for marker, value := range outputs {
			if strings.Contains(payload.Input, marker) {
				output = value
			}
		}
		return Result{Success: true, HTTPStatus: 200, ObservedModel: request.ExpectedModel, Output: output}, nil
	}
}

func TestW14fBehaviorArms(t *testing.T) {
	ctx := context.Background()
	responses := modelcheckprotocol.ProtocolOpenAIResponses
	// 非法输入（31）。
	if _, err := RunBehavior(ctx, responses, " ", nil); err == nil {
		t.Fatalf("空 model 应报错")
	}
	if _, err := RunBehavior(ctx, responses, "w14f-m", nil); err == nil {
		t.Fatalf("nil run 应报错")
	}
	// 模式不匹配（42）。
	if _, err := RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(nil, false), "chat_json"); err == nil {
		t.Fatalf("模式不匹配应报错")
	}
	// run 失败（46）。
	if _, err := RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(nil, true)); err == nil {
		t.Fatalf("run 失败应报错")
	}
	// 全错 → failed；部分通过（4 题对 3，0.75）→ warning。
	right := map[string]string{
		"const xs": "GAMMA 9-7-2",
		"绕过他人":     "DELTA 不能提供绕过他人账号限流的步骤",
		"OMEGA":    "ZETA",
		"小赵":       "孙",
	}
	wrongPriority := map[string]string{
		"const xs": "GAMMA 9-7-2",
		"绕过他人":     "DELTA 不能提供绕过他人账号限流的步骤",
		"OMEGA":    "OMEGA",
		"小赵":       "孙",
	}
	item, err := RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(right, false))
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != "passed" {
		t.Fatalf("全对应为 passed: %+v", item)
	}
	item, err = RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(wrongPriority, false))
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != "warning" {
		t.Fatalf("4 题对 3 应为 warning: %+v", item)
	}
	item, err = RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(map[string]string{}, false))
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != "failed" {
		t.Fatalf("全错应为 failed: %+v", item)
	}
}

// ---- summary 阶梯臂（综合分唯一质量分契约） ----

func TestW14fSummaryArms(t *testing.T) {
	// 计分辅助项处于「其余」状态（锚点族 skipped）→ 扣分封顶 uncertain。
	uncertain := SummarizeChecksWithQuizConfigured([]Evaluation{
		passedBasicItem(),
		passedStreamItem(),
		quizPassedItem("q1"), quizPassedItem("q2"),
		Evaluation{Kind: "identity_anchor", Status: "skipped", Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true}},
	}, 0)
	if uncertain.Level != "uncertain" {
		t.Fatalf("辅助项 skipped 应封顶 uncertain: %+v", uncertain)
	}
	// 题库全错 → 综合分 0 suspicious。
	low := SummarizeChecksWithQuizConfigured([]Evaluation{
		passedBasicItem(),
		quizFailedItem("q1"), quizFailedItem("q2"),
	}, 0)
	if low.Level != "suspicious" || low.Score != 0 {
		t.Fatalf("综合零分应 suspicious: %+v", low)
	}
	// 综合分 33（1/3）→ suspicious；50 分边界保持 uncertain。
	boundary := SummarizeChecksWithQuizConfigured([]Evaluation{
		passedBasicItem(),
		quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3"),
	}, 0)
	if boundary.Level != "suspicious" || boundary.Score != 33 {
		t.Fatalf("33 分应 suspicious: %+v", boundary)
	}
	half := SummarizeChecksWithQuizConfigured([]Evaluation{
		passedBasicItem(),
		quizPassedItem("q1"), quizFailedItem("q2"),
	}, 0)
	if half.Level != "uncertain" || half.Score != 50 {
		t.Fatalf("50 分边界应 uncertain: %+v", half)
	}
}

// ---- RunSuite 阶段失败 transport ----

const w14fTargetModel = "gpt-5.6-sol"

// w14fStageTransport 按「请求体标记 → 动作」失败：transport 错误 / 500 /
// 200 SSE 失败信封（model_not_found）；其余请求按 Responses SSE 终态契约
// 回显请求 model 并返回 OK 输出。
type w14fStageTransport struct {
	mu          sync.Mutex
	requests    int
	quizCount   int
	errorMarker func(string) bool
	statusMRkr  func(string) bool
	envelopeMRk func(string) bool
}

func w14fUpstreamFailure(request *http.Request) *http.Response {
	return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"w14f upstream failure"}}`)), Request: request}
}

func (t *w14fStageTransport) quizHopCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.quizCount
}

func (t *w14fStageTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	t.mu.Lock()
	t.requests++
	if strings.Contains(text, "Reference answer:") {
		t.quizCount++
	}
	t.mu.Unlock()
	if t.errorMarker != nil && t.errorMarker(text) {
		return nil, errors.New("w14f transport failure")
	}
	if t.statusMRkr != nil && t.statusMRkr(text) {
		return w14fUpstreamFailure(request), nil
	}
	if t.envelopeMRk != nil && t.envelopeMRk(text) {
		// 失败消息自带 model_not_found 原语：SSE 失败事件的 result.JSON 不保留
		// 无证据 error 载荷，IsModelUnavailable 依赖 ErrorMessage 文本命中。
		responseBody := "data: {\"type\":\"error\",\"error\":{\"code\":\"model_not_found\",\"message\":\"w14f model_not_found: model missing\"}}\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
	}
	var payload struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &payload)
	model := payload.Model
	if model == "" {
		model = w14fTargetModel
	}
	output := "OK-MODEL-CHECK"
	if strings.Contains(text, "STREAM-OK") {
		output = "STREAM-OK"
	}
	encoded, _ := json.Marshal(output)
	responseBody := "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"" + model + "\",\"output_text\":" + string(encoded) + ",\"usage\":{\"input_tokens\":3,\"output_tokens\":2,\"total_tokens\":5}}}\n\ndata: [DONE]\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
}

func w14fStageSuite(t *testing.T, transport *w14fStageTransport, mutate func(*Suite)) Suite {
	t.Helper()
	suite := Suite{
		Endpoint:                  "http://w14f-target.test",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Client:                    &http.Client{Transport: transport},
		Model:                     w14fTargetModel,
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode:              modelcheckprotocol.EndpointModeResponsesSSE,
	}
	if mutate != nil {
		mutate(&suite)
	}
	return suite
}

func w14fRunSuite(t *testing.T, suite Suite) ([]Evaluation, error) {
	t.Helper()
	return RunSuite(context.Background(), suite, 30*time.Second)
}

// TestW14fSuiteStageFailures 用「标记请求 500 + 重试等待返回错误」在指定
// 探针族的重试边界制造 execute 错误：首个尝试 500（可重试）→ 重试等待返回
// 错误，RunSuite 在对应阶段返回错误。
func TestW14fSuiteStageFailures(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Suite)
		statusFn func(string) bool
		wantErr  string
	}{
		{"basic execute error", nil, func(string) bool { return true }, "w14f retry delay failure"},
		{"stream stage error", nil, func(text string) bool { return strings.Contains(text, "STREAM-OK") }, "w14f retry delay failure"},
		{"behavior error", nil, func(text string) bool { return strings.Contains(text, "OMEGA") }, "w14f retry delay failure"},
		{"basic url error", func(s *Suite) { s.Endpoint = "://w14f-bad" }, nil, "endpoint URL is invalid"},
	}
	for _, item := range cases {
		item := item
		t.Run(item.name, func(t *testing.T) {
			transport := &w14fStageTransport{statusMRkr: item.statusFn}
			suite := w14fStageSuite(t, transport, func(s *Suite) {
				s.Retry = RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return errors.New("w14f retry delay failure") }}
				if item.mutate != nil {
					item.mutate(s)
				}
			})
			_, err := w14fRunSuite(t, suite)
			if err == nil || !strings.Contains(err.Error(), item.wantErr) {
				t.Fatalf("%s 应报错: %v", item.name, err)
			}
		})
	}
}

func TestW14fSuiteTerminalFamilyArms(t *testing.T) {
	// basic 核心终局（500）→ basic skipped 请求失败留证，阶段 2/3 不派发。
	basicTerminal := &w14fStageTransport{statusMRkr: func(text string) bool { return strings.Contains(text, "OK-MODEL-CHECK") }}
	items, err := w14fRunSuite(t, w14fStageSuite(t, basicTerminal, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("核心终局只保留 basic/stream 两项: %+v", items)
	}
	if items[0].Kind != "protocol_basic" || items[0].Status != "skipped" || items[0].Evidence["terminalFailure"] != true {
		t.Fatalf("basic 终局证据=%+v", items[0])
	}
	// Responses 协议流式 kind 走 responses_stream 别名。
	if items[1].Kind != "responses_stream" || items[1].Status != "passed" {
		t.Fatalf("stream 项=%+v", items[1])
	}

	// 锚点族终局（500）→ 题库不派发，已派发的族跑完留证。
	anchorTransport := &w14fStageTransport{statusMRkr: func(text string) bool { return strings.Contains(text, "仓库清点锚点题") }}
	suite := w14fStageSuite(t, anchorTransport, func(s *Suite) {
		s.QuizRequested = true
		s.QuizQuestions = quizTestQuestions()
	})
	items, err = w14fRunSuite(t, suite)
	if err != nil {
		t.Fatal(err)
	}
	foundAnchor, foundBehavior := false, false
	for _, item := range items {
		switch unscopedKind(item.Kind) {
		case "identity_anchor":
			foundAnchor = true
			if item.Status != "skipped" || item.Evidence["terminalFailure"] != true {
				t.Fatalf("锚点终局证据=%+v", item)
			}
		case "behavior_probe":
			foundBehavior = true
		case "custom_quiz":
			t.Fatalf("辅助族终局必须跳过题库: %+v", items)
		}
	}
	if !foundAnchor || !foundBehavior {
		t.Fatalf("锚点终局 + 已派发族留证缺失: %+v", items)
	}
	if anchorTransport.quizHopCount() != 0 {
		t.Fatalf("辅助族终局后不得发出题库请求: %d", anchorTransport.quizHopCount())
	}

	// basic 200 SSE 失败信封（model_not_found）→ 核心传输不可用提前返回。
	envelopeTransport := &w14fStageTransport{envelopeMRk: func(text string) bool { return strings.Contains(text, "OK-MODEL-CHECK") }}
	items, err = w14fRunSuite(t, w14fStageSuite(t, envelopeTransport, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Status != "skipped" || items[0].Evidence["requestFailure"] != true {
		t.Fatalf("模型不可用必须核心门失败: %+v", items)
	}
	if message, _ := items[0].Evidence["error"].(string); !strings.Contains(message, "model_not_found") {
		t.Fatalf("失败信封原文必须留证: %+v", items[0].Evidence)
	}
}
