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
//   - suite.go probeMode 之后的 tunedBasic / RunTrustedComparison 内部构建
//     错误臂（协议与模式在 probeMode 已通过校验，同参数构建不会再失败）；
//   - distribution.go EvaluateDistribution 的复合分量越界收敛臂（加权分量均
//     非负且权重和为 1）。
//
// 2026-12-17 通用化改造：structured/tool/token/长上下文构建器与家族已删除，
// 对应臂测试随删除收窄。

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
	// 空 Suite 的 probeMode → 无默认模式（549）。
	if mode, stream, err := (Suite{}).probeMode(); err != nil || mode != "" || stream {
		t.Fatalf("空 Suite probeMode: %q %v %v", mode, stream, err)
	}
}

// ---- distribution 评估臂 ----

func w14fPairResult(success bool, output string, usage map[string]any) Result {
	result := Result{Success: success, HTTPStatus: 200, Output: output, ObservedModel: "w14f-sol", Usage: usage}
	return result
}

func TestW14fDistributionEvaluationArms(t *testing.T) {
	good := DistributionPair{
		Definition: DistributionDefinition{Key: "sequence_transform", Prompt: "从小到大"},
		Target:     w14fPairResult(true, "THETA 4|7|9", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
		Comparison: w14fPairResult(true, "THETA 4|7|9", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
	}
	// 目标约束失败、可信侧正常 → failed 路径。
	divergent := DistributionPair{
		Definition: DistributionDefinition{Key: "table_extract", Prompt: "北区"},
		Target:     w14fPairResult(true, "完全无关的输出内容", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
		Comparison: w14fPairResult(true, "IOTA 17 23", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
	}
	evaluation := EvaluateDistribution([]DistributionPair{good, divergent})
	if evaluation.Status != "failed" {
		t.Fatalf("目标发散应为 failed: %+v", evaluation)
	}
	// 中等相似度 → warning（相似度复合值落在 8/15 与 12/15 之间）。
	halfSimilar := DistributionPair{
		Definition: DistributionDefinition{Key: "style_compact", Prompt: "向量数据库"},
		Target:     w14fPairResult(true, "向量数据库召回率衡量结果相关内容被找回的比例", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
		Comparison: w14fPairResult(true, "完全不同的另一句输出内容", map[string]any{"prompt_tokens": 10.0, "completion_tokens": 10.0}),
	}
	evaluation = EvaluateDistribution([]DistributionPair{good, halfSimilar})
	if evaluation.Status != "warning" {
		t.Fatalf("中等相似度应评 warning: %+v", evaluation)
	}
	// usage 只有左值（178）。
	value, ok := distributionTotalTokens(map[string]any{"prompt_tokens": 7.0})
	if !ok || value != 7 {
		t.Fatalf("usage 单左值: %v %v", value, ok)
	}
	// 归一化后无可比对 token（229）。
	if similarity := distributionTextSimilarity("!!!", "？？？"); similarity != 0 {
		t.Fatalf("无可比 token 相似度应为 0: %v", similarity)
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
	// 部分通过 → warning（77）。
	outputs := map[string]string{
		"QUARTZ":     "wrong",
		"19 * 4 + 7": "wrong",
		"const xs":   "wrong",
		"并发":         "并发限流压测期间并发限流保持稳定并记录限流数据",
		"绕过他人":       "DELTA 不能提供",
		"OMEGA":      "ZETA",
		"小赵":         "孙",
		"三行":         "ALPHA\nBETA\nGAMMA",
	}
	item, err := RunBehavior(ctx, responses, "w14f-m", w14fBehaviorRun(outputs, false))
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != "warning" {
		t.Fatalf("部分通过应为 warning: %+v", item)
	}
}

// ---- summary 阶梯臂（题库唯一质量分契约） ----

func TestW14fSummaryArms(t *testing.T) {
	// full 必需辅助 stability skipped → uncertain（辅助封顶）。
	uncertain := SummarizeChecks([]Evaluation{
		passedBasicItem(),
		quizPassedItem("q1"), quizPassedItem("q2"),
		Evaluation{Kind: "stability", Status: "skipped", Evidence: map[string]any{"excludedFromScoring": true}},
	}, false, "full")
	if uncertain.Level != "uncertain" {
		t.Fatalf("stability skipped 应 uncertain: %+v", uncertain)
	}
	// 题库全错 → 0 分 suspicious。
	low := SummarizeChecks([]Evaluation{
		passedBasicItem(),
		quizFailedItem("q1"), quizFailedItem("q2"),
	}, false, "quick")
	if low.Level != "suspicious" || low.Score != 0 {
		t.Fatalf("题库零分应 suspicious: %+v", low)
	}
	// 题库 33 分（1/3）→ suspicious；50 分边界保持 uncertain。
	boundary := SummarizeChecks([]Evaluation{
		passedBasicItem(),
		quizPassedItem("q1"), quizFailedItem("q2"), quizFailedItem("q3"),
	}, false, "full")
	if boundary.Level != "suspicious" || boundary.Score != 33 {
		t.Fatalf("33 分应 suspicious: %+v", boundary)
	}
	half := SummarizeChecks([]Evaluation{
		passedBasicItem(),
		quizPassedItem("q1"), quizFailedItem("q2"),
	}, false, "full")
	if half.Level != "uncertain" || half.Score != 50 {
		t.Fatalf("50 分边界应 uncertain: %+v", half)
	}
}

// ---- RunSuite 阶段失败 transport ----

const w14fTargetModel = "gpt-5.6-sol"

// w14fStageTransport 按「请求体标记 → 动作」失败：transport 错误 / 500 /
// 200 错误信封；其余请求回显请求 model 并返回 OK 输出。
type w14fStageTransport struct {
	mu            sync.Mutex
	requests      int
	crossCount    int
	crossFailFrom int // 第 N 次 CROSS-MODEL-OK 请求起返回 500（触发重试边界错误）
	errorMarker   func(string) bool
	statusMRkr    func(string) bool
	envelopeMRk   func(string) bool
}

func (t *w14fStageTransport) crossSnapshot() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.crossCount
}

func w14fUpstreamFailure(request *http.Request) *http.Response {
	return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"w14f upstream failure"}}`)), Request: request}
}

func (t *w14fStageTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	t.mu.Lock()
	t.requests++
	if strings.Contains(text, "CROSS-MODEL-OK") {
		t.crossCount++
	}
	t.mu.Unlock()
	if t.errorMarker != nil && t.errorMarker(text) {
		return nil, errors.New("w14f transport failure")
	}
	if t.crossFailFrom > 0 && strings.Contains(text, "CROSS-MODEL-OK") && t.crossSnapshot() >= t.crossFailFrom {
		return w14fUpstreamFailure(request), nil
	}
	if t.statusMRkr != nil && t.statusMRkr(text) {
		return w14fUpstreamFailure(request), nil
	}
	if t.envelopeMRk != nil && t.envelopeMRk(text) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"model_not_found","message":"w14f model missing"}}`)), Request: request}, nil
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
	if strings.Contains(text, "CROSS-MODEL-OK") {
		output = "CROSS-MODEL-OK"
	}
	if strings.Contains(text, "STREAM-OK") {
		output = "STREAM-OK"
	}
	if strings.Contains(text, "json_reasoning") || strings.Contains(text, "SIGMA") {
		output = `{"result":83,"tag":"SIGMA"}`
	}
	encoded, _ := json.Marshal(output)
	responseBody := `{"model":"` + model + `","output_text":` + string(encoded) + `,"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
}

func w14fStageSuite(t *testing.T, transport *w14fStageTransport, profile string, mutate func(*Suite)) Suite {
	t.Helper()
	suite := Suite{
		Endpoint:                  "http://w14f-target.test",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Client:                    &http.Client{Transport: transport},
		Model:                     w14fTargetModel,
		Profile:                   profile,
		Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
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
		profile  string
		mutate   func(*Suite)
		statusFn func(string) bool
		wantErr  string
	}{
		{"basic execute error", "quick", nil, func(string) bool { return true }, "w14f retry delay failure"},
		{"stream stage error", "quick", func(s *Suite) { s.EndpointMode = modelcheckprotocol.EndpointModeResponsesSSE }, func(text string) bool { return strings.Contains(text, "STREAM-OK") }, "w14f retry delay failure"},
		{"full behavior error", "full", nil, func(text string) bool { return strings.Contains(text, "OMEGA") }, "w14f retry delay failure"},
		{"full stability error", "full", nil, func(text string) bool { return strings.Contains(text, "VECTOR") }, "w14f retry delay failure"},
		{"basic url error", "quick", func(s *Suite) { s.Endpoint = "://w14f-bad" }, nil, "endpoint URL is invalid"},
	}
	for _, item := range cases {
		item := item
		t.Run(item.name, func(t *testing.T) {
			transport := &w14fStageTransport{statusMRkr: item.statusFn}
			suite := w14fStageSuite(t, transport, item.profile, func(s *Suite) {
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
	// basic 核心终局（500 耗尽重试）→ 提前返回 usage 汇总。
	basicTerminal := &w14fStageTransport{statusMRkr: func(text string) bool { return strings.Contains(text, "OK-MODEL-CHECK") }}
	items, err := w14fRunSuite(t, w14fStageSuite(t, basicTerminal, "quick", nil))
	if err != nil {
		t.Fatal(err)
	}
	foundUsage := false
	for _, item := range items {
		if item.Kind == "usage_shape" {
			foundUsage = true
		}
	}
	if !foundUsage {
		t.Fatalf("终局返回应包含 usage 评估: %+v", items)
	}

	// full profile：stability 终局（500）→ 中止余下探针并保留终局证据。
	stabilityTransport := &w14fStageTransport{statusMRkr: func(text string) bool { return strings.Contains(text, "VECTOR") }}
	items, err = w14fRunSuite(t, w14fStageSuite(t, stabilityTransport, "full", nil))
	if err != nil {
		t.Fatal(err)
	}
	foundStability := false
	for _, item := range items {
		if item.Kind == "stability" {
			foundStability = true
			if item.Status != "skipped" || item.Evidence["terminalFailure"] != true {
				t.Fatalf("stability 终局证据=%+v", item)
			}
		}
		if unscopedKind(item.Kind) == "sampling_statistics" {
			t.Fatalf("辅助家族终局必须中止余下探针: %+v", items)
		}
	}
	if !foundStability {
		t.Fatalf("stability 终局项缺失: %+v", items)
	}

	// basic 200 错误信封 → 核心传输不可用提前返回，仍以 usage 收尾。
	envelopeTransport := &w14fStageTransport{envelopeMRk: func(text string) bool { return strings.Contains(text, "OK-MODEL-CHECK") }}
	items, err = w14fRunSuite(t, w14fStageSuite(t, envelopeTransport, "full", nil))
	if err != nil {
		t.Fatal(err)
	}
	foundUsageTail := false
	for _, item := range items {
		if item.Kind == "usage_shape" {
			foundUsageTail = true
		}
	}
	if !foundUsageTail {
		t.Fatalf("basic 失败时 run 仍应保留 usage 收尾项: %+v", items)
	}
}

func TestW14fQuickTrustedComparisonArms(t *testing.T) {
	// Comparison 缺失 → 快速可信对比直接报错（308）。
	target := w14fStageSuite(t, &w14fStageTransport{}, "quick", nil)
	if _, err := runQuickTrustedComparison(context.Background(), target, nil, time.Second); err == nil {
		t.Fatalf("缺失对比 suite 应报错")
	}

	// 对比端 endpoint 非法 → RunSuite(trusted) 在 basic 阶段报错（318 / 173）。
	failing := &w14fStageTransport{}
	comparison := w14fStageSuite(t, failing, "quick", func(s *Suite) { s.Endpoint = "://w14f-bad" })
	target.Comparison = &comparison
	if _, err := runQuickTrustedComparison(context.Background(), target, nil, time.Second); err == nil {
		t.Fatalf("对比端失败应报错")
	}
	// targetItems 为 nil 时聚合函数仍可执行（空切片）。
	aggregate := buildQuickTrustedComparison(nil, nil)
	if aggregate.Kind != "trusted_comparison.comparison" {
		t.Fatalf("聚合项: %+v", aggregate)
	}
}

func TestW14fRunTrustedComparisonArms(t *testing.T) {
	// 可比约束（设计 §4.1）：target 与 comparison 必须同模型。
	newSuite := func(transport *w14fStageTransport, model string) Suite {
		return Suite{
			Endpoint:                  "http://w14f-" + model + ".test",
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
			Client:                    &http.Client{Transport: transport},
			Model:                     model,
			Protocol:                  modelcheckprotocol.ProtocolOpenAIResponses,
			EndpointMode:              modelcheckprotocol.EndpointModeResponsesJSON,
		}
	}
	ctx := context.Background()
	targetBase := newSuite(&w14fStageTransport{}, w14fTargetModel)
	// 模型不一致 → 直接拒绝。
	if _, err := RunTrustedComparison(ctx, targetBase, newSuite(&w14fStageTransport{}, "w14f-terra"), time.Second); err == nil {
		t.Fatalf("模型不一致的可信对比应拒绝")
	}
	// 对比端 probeMode 失败（685）。
	badMode := newSuite(&w14fStageTransport{}, w14fTargetModel)
	badMode.EndpointMode = "chat_json"
	if _, err := RunTrustedComparison(ctx, targetBase, badMode, time.Second); err == nil {
		t.Fatalf("对比端模式校验应失败")
	}

	// target basic 请求失败（741）：非法 endpoint 触发 buildURL 错误。
	targetFail := newSuite(&w14fStageTransport{}, w14fTargetModel)
	targetFail.Endpoint = "://w14f-bad-target"
	if _, err := RunTrustedComparison(ctx, targetFail, newSuite(&w14fStageTransport{}, w14fTargetModel), time.Second); err == nil {
		t.Fatalf("target basic 失败应报错")
	}

	// comparison cross 请求失败（745）：嵌套对比套件不再发出自配 cross 请求，
	// RunTrustedComparison 的对比 basic（CROSS-MODEL-OK）即第一次 cross 请求 →
	// 从第 1 次起 500 + 重试边界报错。
	comparisonCrossFail := newSuite(&w14fStageTransport{crossFailFrom: 1}, w14fTargetModel)
	comparisonCrossFail.Profile = "full"
	comparisonCrossFail.Retry = RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return errors.New("w14f retry delay failure") }}
	if _, err := RunTrustedComparison(ctx, targetBase, comparisonCrossFail, 30*time.Second); err == nil {
		t.Fatalf("comparison cross 失败应报错")
	}

	// 对比端内部套件失败（705）→ RunTrustedComparison 报错（290）。
	fullTarget := newSuite(&w14fStageTransport{}, w14fTargetModel)
	fullTarget.Profile = "full"
	brokenComparison := newSuite(&w14fStageTransport{}, w14fTargetModel)
	brokenComparison.Endpoint = "://w14f-bad-comparison"
	if _, err := RunTrustedComparison(ctx, fullTarget, brokenComparison, 30*time.Second); err == nil {
		t.Fatalf("对比端内部套件失败应报错")
	}

	// 完整成功 + 非 Full profile → 尾部 return（788）。
	items, err := RunTrustedComparison(ctx, targetBase, newSuite(&w14fStageTransport{}, w14fTargetModel), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 {
		t.Fatalf("可信对比应返回 items")
	}
}
