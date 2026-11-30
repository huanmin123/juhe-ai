package accountprobe

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamidentity"
)

// fakeSource 是 CandidateSource 的 Mock：按 ProbeRequest 返回预置视图。
type fakeSource struct {
	view *View
	err  error
	last accountquality.ProbeRequest
}

func (f *fakeSource) LoadProbeView(_ context.Context, req accountquality.ProbeRequest) (*View, error) {
	f.last = req
	if f.err != nil {
		return nil, f.err
	}
	return f.view, nil
}

func probeView(baseURL string) *View {
	return &View{
		AccountID:               "acc-1",
		AccountName:             "账户一",
		Status:                  "active",
		ProviderCode:            "openai",
		ProtocolCode:            "openai",
		HealthCheckModel:        "gpt-test",
		HealthCheckEndpointMode: string(ModeChatJSON),
		SupportedModels:         []string{"gpt-test"},
		BaseURL:                 baseURL,
		Credentials:             map[string]any{},
		SelectedAPIKey:          "sk-test",
		APIKeyEntries:           []KeyEntry{{Key: "sk-test", Fingerprint: "fp-default", Index: 0}},
		NormalizeEndpointModes: map[EndpointMode]bool{
			ModeChatJSON: true, ModeChatSSE: true, ModeResponsesJSON: true, ModeResponsesSSE: true,
		},
	}
}

func newTestService(t *testing.T, source CandidateSource) *Service {
	t.Helper()
	service, err := NewService(Options{Source: source, Secret: "test-secret"})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// TestProbeAccountViewPinsRequestModel 验证请求级模型钉住（账户电路恢复
// 探测缺陷 D 修复，用户 2026-09-25 拍板）：ProbeModel 非空时探针使用钉住
// 模型并跳过健康检查模型的 SupportedModels 校验；空/空白时保持健康检查
// 模型默认逻辑，既有调用方行为不变。
func TestProbeAccountViewPinsRequestModel(t *testing.T) {
	var seenModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("请求体必须是 JSON: %v", err)
		}
		seenModel, _ = payload["model"].(string)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(body) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	cases := []struct {
		name       string
		probeModel string
		wantModel  string
	}{
		{
			// 钉住模型不在 SupportedModels 中也必须照常探测（上游裁决是
			// 真实结果；旧路径会报“不在支持模型列表”并永远 unknown 退避）。
			name:       "钉住模型绕过支持列表校验",
			probeModel: "gpt-pinned",
			wantModel:  "gpt-pinned",
		},
		{
			name:       "空 ProbeModel 保持健康检查模型",
			probeModel: "",
			wantModel:  "gpt-test",
		},
		{
			name:       "空白 ProbeModel 视同未钉住",
			probeModel: "   ",
			wantModel:  "gpt-test",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seenModel = ""
			source := &fakeSource{view: probeView(server.URL)}
			observation, err := newTestService(t, source).ProbeAccountView(context.Background(), accountquality.ProbeRequest{
				AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1",
				TrafficSource: "runtime_recovery_probe", Full: false,
				ProbeModel: tc.probeModel,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !observation.Result.Success {
				t.Fatalf("success=%v message=%q", observation.Result.Success, observation.Result.Message)
			}
			if seenModel != tc.wantModel {
				t.Fatalf("上游请求 model = %q, want %q", seenModel, tc.wantModel)
			}
		})
	}
}

// TestProbeChatJSONSuccess 验证 OpenAI chat_json 完整成功路径：
// finish_reason + 输出包含预期答案 → success；证据 framing_complete。
func TestProbeChatJSONSuccess(t *testing.T) {
	var seenPath, seenAuth, seenUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("authorization")
		seenUserAgent = r.Header.Get("User-Agent")
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("请求体必须是 JSON: %v", err)
		}
		if payload["stream"] != false {
			t.Errorf("chat_json 不得流式: %v", payload["stream"])
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromBody(body) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	// R3：探针 base_url 携带 /v1 版本根（R1 删除运行时补根），mock 断言路径不变。
	source := &fakeSource{view: probeView(server.URL + "/v1")}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", TrafficSource: "runtime_recovery_probe", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenPath != "/v1/chat/completions" {
		t.Fatalf("upstream path=%q", seenPath)
	}
	if seenAuth != "Bearer sk-test" {
		t.Fatalf("authorization=%q", seenAuth)
	}
	// 泛化上游（provider openai，无家族档案）的系统探针不得携带任何伪造身份
	// （BUG-0201），User-Agent 头留空，由传输层补 Go 默认值。
	if !strings.HasPrefix(seenUserAgent, "Go-http-client/") {
		t.Fatalf("generic system probe User-Agent=%q, want Go default", seenUserAgent)
	}
	if !observation.Result.Success {
		t.Fatalf("success=%v message=%q", observation.Result.Success, observation.Result.Message)
	}
	if observation.Result.StatusCode == nil || *observation.Result.StatusCode != 200 {
		t.Fatalf("statusCode=%v", observation.Result.StatusCode)
	}
	if outcome := accountquality.AutomaticProbeOutcome(observation.Result, observation.Evidence); outcome != accountquality.OutcomeCompleteSuccess {
		t.Fatalf("outcome=%s", outcome)
	}
}

func TestProbeGLMCodingUsesZCodeIdentityAndDoesNotLeakInternalProfile(t *testing.T) {
	var captured http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r.Header.Clone()
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromRequest(r) + `"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.ProviderCode = "glm"
	view.ProviderProtocolProfileID = "profile_glm_coding_openai_v1"
	observation, err := newTestService(t, &fakeSource{view: view}).Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil || !observation.Result.Success {
		t.Fatalf("GLM Coding probe observation=%+v err=%v", observation, err)
	}
	if captured.Get("User-Agent") != "ZCode/"+upstreamidentity.ZCodeVersion || captured.Get("HTTP-Referer") != "https://zcode.z.ai" || captured.Get("X-ZCode-App-Version") != upstreamidentity.ZCodeVersion || captured.Get("X-Title") != "Z Code@electron" {
		t.Fatalf("GLM Coding identity headers=%v", captured)
	}
	if captured.Get(clientProfileHeader) != "" {
		t.Fatalf("internal client profile leaked upstream: %v", captured)
	}
}

func TestProbeGLMCodingAnthropicUsesBearerAndZCodeIdentity(t *testing.T) {
	var captured http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r.Header.Clone()
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"` + challengeAnswerFromRequest(r) + `"}],"stop_reason":"end_turn"}`))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.ProviderCode = "glm"
	view.ProviderProtocolProfileID = "profile_glm_coding_anthropic_v1"
	view.ProtocolCode = "anthropic"
	view.HealthCheckEndpointMode = string(ModeMessagesJSON)
	view.NormalizeEndpointModes = map[EndpointMode]bool{ModeMessagesJSON: true}
	observation, err := newTestService(t, &fakeSource{view: view}).Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil || !observation.Result.Success {
		t.Fatalf("GLM Coding Anthropic probe observation=%+v err=%v", observation, err)
	}
	if captured.Get("Authorization") != "Bearer sk-test" || captured.Get("x-api-key") != "" || captured.Get("User-Agent") != "ZCode/"+upstreamidentity.ZCodeVersion {
		t.Fatalf("GLM Coding Anthropic headers=%v", captured)
	}
	if captured.Get(clientProfileHeader) != "" {
		t.Fatalf("internal client profile leaked upstream: %v", captured)
	}
}

// TestProbeMoonshotAnthropicUsesBearer 验证 Kimi（moonshot）Anthropic Messages
// 兼容面探针使用 Authorization: Bearer 且不写 x-api-key（Kimi 接入设计
// §认证：Messages 面认证是 Bearer，与官方 Anthropic 不同）。
func TestProbeMoonshotAnthropicUsesBearer(t *testing.T) {
	var captured http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r.Header.Clone()
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"` + challengeAnswerFromRequest(r) + `"}],"stop_reason":"end_turn"}`))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.ProviderCode = "moonshot"
	view.ProtocolCode = "anthropic"
	view.ProviderProtocolProfileID = "profile_moonshot_anthropic_v1"
	view.HealthCheckModel = "kimi-k3.1-pro"
	view.SupportedModels = []string{"kimi-k3.1-pro"}
	view.HealthCheckEndpointMode = string(ModeMessagesJSON)
	view.NormalizeEndpointModes = map[EndpointMode]bool{ModeMessagesJSON: true}
	observation, err := newTestService(t, &fakeSource{view: view}).Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil || !observation.Result.Success {
		t.Fatalf("Moonshot Anthropic probe observation=%+v err=%v", observation, err)
	}
	if captured.Get("Authorization") != "Bearer sk-test" || captured.Get("x-api-key") != "" {
		t.Fatalf("Moonshot Anthropic headers=%v", captured)
	}
}

// TestProbeLimitedQuotaFailure 验证 limited（cooldown-retest）路径的额度失败
// 脱敏：message=上游额度不足，保留 retry-after 头与完整响应体文本。
func TestProbeLimitedQuotaFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.Header().Set("retry-after", "120")
		w.Header().Set("x-request-id", "should-not-leak")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"You exceeded your current quota, please check your plan and billing details."}}`))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.FixedKey = &KeyEntry{Key: "sk-fixed", Fingerprint: "fp-1", Index: 1}
	source := &fakeSource{view: view}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1",
		TrafficSource: "cooldown_retest", Full: false,
		FixedAPIKey: "sk-fixed", FixedKeyFingerprint: "fp-1", FixedKeyIndex: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Result.Success {
		t.Fatal("额度失败不得 success")
	}
	if observation.Result.Message != "上游额度不足" {
		t.Fatalf("limited message=%q", observation.Result.Message)
	}
	if observation.Result.ResponseHeaders["retry-after"] != "120" {
		t.Fatalf("quota headers=%v", observation.Result.ResponseHeaders)
	}
	if _, leak := observation.Result.ResponseHeaders["x-request-id"]; leak {
		t.Fatalf("limited 不得保留非白名单头: %v", observation.Result.ResponseHeaders)
	}
	if !strings.Contains(observation.Result.ResponseBodyText, "insufficient_quota") {
		t.Fatalf("responseBodyText 必须保留完整上游文本: %q", observation.Result.ResponseBodyText)
	}
}

// TestProbeConnectionFailure 验证连接失败分类：transport_incomplete/connection
// → upstream_failure（连接类失败不重试升级）。
func TestProbeConnectionFailure(t *testing.T) {
	source := &fakeSource{view: probeView("http://127.0.0.1:1")}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", TrafficSource: "runtime_recovery_probe", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Result.Success {
		t.Fatal("连接失败不得 success")
	}
	if observation.Evidence.TransportFailureKind != accountquality.TransportFailureConnection {
		t.Fatalf("failure kind=%q", observation.Evidence.TransportFailureKind)
	}
	if outcome := accountquality.AutomaticProbeOutcome(observation.Result, observation.Evidence); outcome != accountquality.OutcomeUpstreamFailure {
		t.Fatalf("outcome=%s", outcome)
	}
}

// TestProbeAnthropicMessages 验证 Anthropic 协议请求构造与成功证据。
func TestProbeAnthropicMessages(t *testing.T) {
	var seenPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"` + challengeAnswerFromRequest(r) + `"}],"stop_reason":"end_turn"}`))
	}))
	defer server.Close()

	// R3：base_url 携带 /v1 版本根（R1 删除运行时补根），mock 断言路径不变。
	view := probeView(server.URL + "/v1")
	view.ProtocolCode = "anthropic"
	view.HealthCheckEndpointMode = string(ModeMessagesJSON)
	view.NormalizeEndpointModes = map[EndpointMode]bool{ModeMessagesJSON: true, ModeMessagesSSE: true}
	source := &fakeSource{view: view}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenPath != "/v1/messages" {
		t.Fatalf("anthropic path=%q", seenPath)
	}
	if !observation.Result.Success {
		t.Fatalf("anthropic success=%v message=%q", observation.Result.Success, observation.Result.Message)
	}
	if observation.Result.ProtocolCode != string(ProtocolAnthropic) {
		t.Fatalf("protocol=%q", observation.Result.ProtocolCode)
	}
}

// TestProbeGeminiGenerateContent 验证 Gemini 协议 URL 拼接与成功证据。
func TestProbeGeminiGenerateContent(t *testing.T) {
	var seenPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"` + challengeAnswerFromRequest(r) + `"}]},"finishReason":"STOP"}]}`))
	}))
	defer server.Close()

	// R3：base_url 携带 /v1beta 版本根（R1 删除运行时补根），mock 断言路径不变。
	view := probeView(server.URL + "/v1beta")
	view.ProtocolCode = "gemini"
	view.HealthCheckEndpointMode = string(ModeGenerateContentJSON)
	view.NormalizeEndpointModes = map[EndpointMode]bool{ModeGenerateContentJSON: true, ModeGenerateContentSSE: true}
	source := &fakeSource{view: view}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenPath != "/v1beta/models/gpt-test:generateContent" {
		t.Fatalf("gemini path=%q", seenPath)
	}
	if !observation.Result.Success {
		t.Fatalf("gemini success=%v message=%q", observation.Result.Success, observation.Result.Message)
	}
}

// 原 TestBuildUpstreamURL* 四例（GeminiOpenAIProfile / AnthropicV1Base /
// AnthropicProviderRoots / GeminiSSEAltQuery）随 buildUpstreamURL 删除并入
// w7c_probe_service2_test.go 的 TestW7CUpstreamURLBranchArms。

// TestProbeChatSSEStreaming 验证流式 chat_sse 的完成证据解析与首字计时。
func TestProbeChatSSEStreaming(t *testing.T) {
	var captured http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r.Header.Clone()
		w.Header().Set("content-type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"" + challengeAnswerFromRequest(r) + "\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	view := probeView(server.URL)
	view.ProviderCode = "glm"
	view.ProviderProtocolProfileID = "profile_glm_coding_openai_v1"
	view.HealthCheckEndpointMode = string(ModeChatSSE)
	source := &fakeSource{view: view}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !observation.Result.Success {
		t.Fatalf("chat_sse success=%v message=%q", observation.Result.Success, observation.Result.Message)
	}
	if observation.Result.FirstTokenMS < 0 {
		t.Fatalf("firstTokenMs=%d", observation.Result.FirstTokenMS)
	}
	if captured.Get("User-Agent") != "ZCode/"+upstreamidentity.ZCodeVersion || captured.Get("HTTP-Referer") != "https://zcode.z.ai" {
		t.Fatalf("GLM Coding SSE identity headers=%v", captured)
	}
}

// TestProbeHTTP2xxWithoutProtocolEvidence 验证 2xx 但缺协议完成证据的语义失败
// （framing_complete_neutral：不得写入失败状态）。
func TestProbeHTTP2xxWithoutProtocolEvidence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + challengeAnswerFromRequest(r) + `"}}]}`))
	}))
	defer server.Close()

	source := &fakeSource{view: probeView(server.URL)}
	service := newTestService(t, source)
	observation, err := service.Probe(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Result.Success {
		t.Fatal("2xx 缺完成证据不得 success")
	}
	if observation.Result.ErrorCode != "invalid_protocol_success_response" {
		t.Fatalf("errorCode=%q", observation.Result.ErrorCode)
	}
	if outcome := accountquality.AutomaticProbeOutcome(observation.Result, observation.Evidence); outcome != accountquality.OutcomeFramingCompleteNeutral {
		t.Fatalf("outcome=%s", outcome)
	}
}

// TestProbeMissingCandidate 验证候选缺失时返回配置错误（等价 Node
// AccountTestConfigurationError → 队列 onExhausted 路径）。
func TestProbeMissingCandidate(t *testing.T) {
	source := &fakeSource{view: nil}
	service := newTestService(t, source)
	if _, err := service.Probe(context.Background(), accountquality.ProbeRequest{AccountID: "missing", Full: true}); err == nil {
		t.Fatal("候选缺失必须返回错误")
	}
}

// TestFingerprintStableAndDistinct 锁定 HMAC-SHA256 指纹的形状与稳定性
// （跨语言向量由共享 accountcrypto crypto_test 覆盖同一信封算法域）。
func TestFingerprintStableAndDistinct(t *testing.T) {
	source := &fakeSource{}
	service := newTestService(t, source)
	first := service.FingerprintAPIKey("sk-abc")
	if len(first) != 64 {
		t.Fatalf("fingerprint 长度=%d", len(first))
	}
	if first != service.FingerprintAPIKey("sk-abc") {
		t.Fatal("指纹必须稳定")
	}
	if first == service.FingerprintAPIKey("sk-other") {
		t.Fatal("不同 Key 指纹必须不同")
	}
}

// TestConnectivityRetryTimeoutsPinned 锁定连接测试专用预算（2026-11-22 用户
// 裁决）：三级容错 [10s,20s,30s]，单 Key 最坏 60s；withScheduleForView 对
// ConnectivityOnly 视图必须派生该预算，不得回落对话诊断默认阶梯，也不得
// 使用 images_json 120s 长预算档；派生服务必须完整保留原服务字段（浅拷贝，
// 不丢 dialGuard/slots）。
func TestConnectivityRetryTimeoutsPinned(t *testing.T) {
	want := []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}
	if len(ConnectivityRetryTimeouts) != len(want) {
		t.Fatalf("ConnectivityRetryTimeouts = %v, want %v", ConnectivityRetryTimeouts, want)
	}
	for i, d := range want {
		if ConnectivityRetryTimeouts[i] != d {
			t.Fatalf("ConnectivityRetryTimeouts = %v, want %v", ConnectivityRetryTimeouts, want)
		}
	}
	guard := upstreamhttp.NewDialGuard(upstreamhttp.URLSecurityConfig{}, nil, nil)
	service := &Service{retryTimeouts: DiagnosticRetryTimeouts, dialGuard: guard}
	derived := service.withScheduleForView(&View{ConnectivityOnly: true})
	if len(derived.retryTimeouts) != len(want) {
		t.Fatalf("连接测试派生预算 = %v, want %v", derived.retryTimeouts, want)
	}
	for i, d := range want {
		if derived.retryTimeouts[i] != d {
			t.Fatalf("连接测试派生预算 = %v, want %v", derived.retryTimeouts, want)
		}
	}
	if derived.dialGuard != service.dialGuard {
		t.Fatal("连接测试派生服务必须保留原服务 dialGuard")
	}
	plain := service.withScheduleForView(&View{})
	if len(plain.retryTimeouts) != len(DiagnosticRetryTimeouts) {
		t.Fatalf("非连接视图不得改变默认阶梯: %v", plain.retryTimeouts)
	}
	for i, d := range DiagnosticRetryTimeouts {
		if plain.retryTimeouts[i] != d {
			t.Fatalf("非连接视图不得改变默认阶梯: %v", plain.retryTimeouts)
		}
	}
}

// TestImageRetryTimeoutsDerivedServiceKeepsGuard 锁定 images_json 长预算档
// 派生服务（T224 修复，2026-11-22）：整结构体拷贝只替换 retryTimeouts 为
// 单次 120s 长预算，dialGuard 等原服务字段必须完整保留——部分字段构造曾让
// 该分支静默失去部署级 SSRF 守卫。
func TestImageRetryTimeoutsDerivedServiceKeepsGuard(t *testing.T) {
	guard := upstreamhttp.NewDialGuard(upstreamhttp.URLSecurityConfig{}, nil, nil)
	service := &Service{retryTimeouts: DiagnosticRetryTimeouts, dialGuard: guard}
	view := probeView("https://img.example.com")
	view.HealthCheckEndpointMode = string(ModeImagesJSON)
	view.NormalizeEndpointModes = map[EndpointMode]bool{ModeImagesJSON: true}
	derived := service.withScheduleForView(view)
	if len(derived.retryTimeouts) != len(ImageDiagnosticRetryTimeouts) || derived.retryTimeouts[0] != ImageDiagnosticRetryTimeouts[0] {
		t.Fatalf("images 派生预算 = %v, want %v", derived.retryTimeouts, ImageDiagnosticRetryTimeouts)
	}
	if derived.dialGuard != service.dialGuard {
		t.Fatal("images 派生服务必须保留原服务 dialGuard")
	}
}
