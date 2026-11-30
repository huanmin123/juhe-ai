package upstreamenvelope

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamidentity"
)

// fixedCodexIdentity 返回 golden 测试的固定身份输入（§9.3 身份单源：生产中
// 由调用方每次请求生成，测试以固定值参数化对比兼容画像的 body 注入与身份头）。
func fixedCodexIdentity() CodexIdentity {
	return CodexIdentity{
		InstallationID:   "install-golden",
		SessionID:        "session-golden",
		ThreadID:         "thread-golden",
		TurnID:           "turn-golden",
		WindowID:         "thread-golden:0",
		TurnMetadataJSON: `{"installation_id":"install-golden","request_kind":"turn","session_id":"session-golden","thread_id":"thread-golden","turn_id":"turn-golden","turn_started_at_unix_ms":1760000000000}`,
	}
}

// codexFormIdentityHeaders 是 Codex 形态（§9.1）Build 统一写入的身份头
// 期望：八项身份头。User-Agent 断言对内置常量：单测无版本覆盖，运行时生效
// 值与 CodexExecUserAgent 逐字一致。
func codexFormIdentityHeaders() map[string]string {
	return map[string]string{
		"Originator":            "codex_exec",
		"User-Agent":            upstreamidentity.CodexExecUserAgent,
		"Session-Id":            "session-golden",
		"Thread-Id":             "thread-golden",
		"X-Client-Request-Id":   "session-golden",
		"X-Codex-Beta-Features": "remote_compaction_v2",
		"X-Codex-Window-Id":     "thread-golden:0",
		"X-Codex-Turn-Metadata": fixedCodexIdentity().TurnMetadataJSON,
	}
}

// TestBuildCodexCompatibilityAdapterWrapGolden 是 AdapterOpenAICodex
// Compatibility（codex_responses 兼容画像，§9.1-B）的 golden 契约。
// body 注入结构逐键等价 exactkeyprobe applyCodexResponsesCompatibility（身份
// 值参数化，经 Spec.CodexIdentity 单源传入）；预算字段与调用方 tuning 字段
// 保留；URL 走账户 Spec.BaseURL（不吞进固定上游）；Accept 按 entry+strategy
// 现行口径不强制 SSE；身份头由 Build 统一写入，openai-beta 不补，Lite 头按
// §9.5 模型条件。
func TestBuildCodexCompatibilityAdapterWrapGolden(t *testing.T) {
	identity := fixedCodexIdentity()
	clientMetadata := map[string]any{
		"x-codex-window-id":       identity.WindowID,
		"turn_id":                 identity.TurnID,
		"session_id":              identity.SessionID,
		"x-codex-turn-metadata":   identity.TurnMetadataJSON,
		"x-codex-installation-id": identity.InstallationID,
		"thread_id":               identity.ThreadID,
	}
	// 身份头期望：openai-beta 不由 Build 补齐。
	bFormIdentityHeaders := func() map[string]string {
		return codexFormIdentityHeaders()
	}
	bSpec := func(fields []BodyField, mode EndpointMode, budget BudgetPolicy) Spec {
		return Spec{
			BaseURL:       "https://account.example.com/v1",
			EndpointMode:  mode,
			Adapter:       AdapterOpenAICodexCompatibility,
			CodexIdentity: identity,
			Auth:          Auth{Strategy: AuthBearer, Token: testBearerToken},
			Budget:        budget,
			BodyFields:    fields,
		}
	}
	cases := []struct {
		name              string
		spec              Spec
		wantURL           string
		wantAccept        string
		wantHeaders       map[string]string
		wantAbsentHeaders []string
		wantBody          map[string]any
	}{
		{
			name: "responses_sse 兼容注入且预算与 tuning 字段保留",
			spec: bSpec([]BodyField{
				{Key: "model", Value: "gpt-5.4"},
				{Key: "input", Value: "接口连通性自动测试"},
				{Key: "stream", Value: true},
				{Key: "reasoning", Value: map[string]any{"effort": "low"}},
				{Key: "temperature", Value: 0.7},
			}, ModeResponsesSSE, BudgetBounded(DefaultProbeOutputTokens)),
			wantURL:    "https://account.example.com/v1/responses",
			wantAccept: "application/json, text/event-stream",
			wantAbsentHeaders: []string{
				"Openai-Beta",
				"X-Openai-Internal-Codex-Responses-Lite",
			},
			wantBody: map[string]any{
				"model":  "gpt-5.4",
				"input":  "接口连通性自动测试",
				"stream": true,
				// reasoning 整体覆盖写，调用方 effort 键不保留（F4 现状）。
				"reasoning":           map[string]any{"context": "all_turns"},
				"store":               false,
				"include":             []any{"reasoning.encrypted_content"},
				"parallel_tool_calls": false,
				"prompt_cache_key":    identity.SessionID,
				"client_metadata":     clientMetadata,
				// 预算字段保留（§9.1-B），tuning 字段不被删除。
				"max_output_tokens": float64(DefaultProbeOutputTokens),
				"temperature":       0.7,
			},
		},
		{
			// §9.5 Lite 头命中侧（B 形态）：Spec.Model 为最终上游模型，大小写
			// 混合 + 空白环绕仍精确命中。
			name: "responses_json gpt-5.6-Terra 命中 Lite 头",
			spec: func() Spec {
				spec := bSpec([]BodyField{
					{Key: "model", Value: "gpt-5.6-Terra"},
					{Key: "input", Value: "ok"},
					{Key: "stream", Value: false},
				}, ModeResponsesJSON, BudgetBounded(DefaultProbeOutputTokens))
				spec.Model = " gpt-5.6-Terra "
				return spec
			}(),
			wantURL:     "https://account.example.com/v1/responses",
			wantAccept:  "application/json",
			wantHeaders: map[string]string{"X-Openai-Internal-Codex-Responses-Lite": "true"},
			wantBody: map[string]any{
				"model":             "gpt-5.6-Terra",
				"store":             false,
				"include":           []any{"reasoning.encrypted_content"},
				"reasoning":         map[string]any{"context": "all_turns"},
				"prompt_cache_key":  identity.SessionID,
				"client_metadata":   clientMetadata,
				"max_output_tokens": float64(DefaultProbeOutputTokens),
			},
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			request, err := Build(context.Background(), item.spec)
			if err != nil {
				t.Fatalf("Build 失败: %v", err)
			}
			if request.Method != http.MethodPost {
				t.Fatalf("method = %q，期望 POST", request.Method)
			}
			if got := request.URL.String(); got != item.wantURL {
				t.Fatalf("URL = %q，期望 %q（B 形态必须走账户 Spec.BaseURL）", got, item.wantURL)
			}
			if got := request.Header.Get("Accept"); got != item.wantAccept {
				t.Fatalf("Accept = %q，期望 %q（B 形态不强制 SSE）", got, item.wantAccept)
			}
			wantHeaders := bFormIdentityHeaders()
			for name, want := range item.wantHeaders {
				wantHeaders[name] = want
			}
			for name, want := range wantHeaders {
				if got := request.Header.Get(name); got != want {
					t.Fatalf("请求头 %s = %q，期望 %q", name, got, want)
				}
			}
			for _, name := range item.wantAbsentHeaders {
				if got := request.Header.Get(name); got != "" {
					t.Fatalf("不应携带请求头 %s，实际 %q", name, got)
				}
			}
			body := decodeJSONBody(t, request)
			for key, want := range item.wantBody {
				if got, ok := body[key]; !ok || !reflect.DeepEqual(got, want) {
					t.Fatalf("body[%q] = %#v（存在 %v），期望 %#v", key, got, ok, want)
				}
			}
		})
	}

	errorCases := []struct {
		name string
		spec Spec
		want string
	}{
		{
			name: "非 responses 端点显式失败",
			spec: bSpec([]BodyField{{Key: "model", Value: "gpt-probe"}, {Key: "messages", Value: []map[string]any{{"role": "user", "content": "ok"}}}}, ModeChatJSON, BudgetBounded(DefaultProbeOutputTokens)),
			want: "仅支持 responses_json/responses_sse",
		},
		{
			name: "缺 Spec.CodexIdentity 显式失败（B 形态防静默丢身份）",
			spec: func() Spec {
				spec := bSpec([]BodyField{{Key: "model", Value: "gpt-probe"}, {Key: "input", Value: "ok"}}, ModeResponsesJSON, BudgetBounded(DefaultProbeOutputTokens))
				spec.CodexIdentity = CodexIdentity{}
				return spec
			}(),
			want: "CodexIdentity",
		},
	}
	for _, item := range errorCases {
		t.Run(item.name, func(t *testing.T) {
			request, err := Build(context.Background(), item.spec)
			if err == nil {
				t.Fatalf("必须返回错误，实际得到请求 %+v", request)
			}
			if !strings.Contains(err.Error(), item.want) {
				t.Fatalf("错误 %q 应包含 %q", err, item.want)
			}
		})
	}
}
