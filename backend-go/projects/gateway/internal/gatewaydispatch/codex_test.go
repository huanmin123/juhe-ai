package gatewaydispatch

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// Codex api_key 路径测试：builtin tools、responses-lite、客户端头识别与
// compact 判定。OAuth 请求归一/适配测试随 2026-11-30 OAuth 账户退场删除。

func TestNormalizeOpenAICodexBuiltinTools(t *testing.T) {
	body := map[string]any{
		"tools": []any{
			map[string]any{"type": "web_search_preview", "search_context_size": "medium"},
			map[string]any{"type": "function", "name": "f"},
		},
	}
	NormalizeOpenAICodexBuiltinTools(body)
	tools := body["tools"].([]any)
	if tools[0].(map[string]any)["type"] != "web_search" {
		t.Fatalf("tool type = %#v", tools[0].(map[string]any)["type"])
	}
	if tools[1].(map[string]any)["type"] != "function" {
		t.Fatalf("tool type = %#v", tools[1].(map[string]any)["type"])
	}
}

func TestNormalizeOpenAICodexResponsesLiteBody(t *testing.T) {
	body := map[string]any{"model": "gpt-5.6-luna", "reasoning": map[string]any{"effort": "low"}}
	NormalizeOpenAICodexResponsesLiteBody(body, "gpt-5.6-luna", nil)
	if body["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls = %#v", body["parallel_tool_calls"])
	}
	reasoning := body["reasoning"].(map[string]any)
	if reasoning["context"] != "all_turns" {
		t.Fatalf("reasoning.context = %#v", reasoning["context"])
	}
}

func TestIsOpenAICodexClientHeaders(t *testing.T) {
	cases := []struct {
		userAgent string
		want      bool
	}{
		{"codex_cli_rs", true},
		{"Codex Desktop/0.145.0", true},
		{"codex", true},
		{"codexicious", false},
		{"OpenAI/NodeJS", false},
	}
	for _, tc := range cases {
		headers := http.Header{}
		headers.Set("User-Agent", tc.userAgent)
		if got := IsOpenAICodexClientHeaders(headers); got != tc.want {
			t.Fatalf("ua %q: got %v want %v", tc.userAgent, got, tc.want)
		}
	}
}

func TestIsOpenAIOAuthCodexCompactRequest(t *testing.T) {
	if !IsOpenAIOAuthCodexCompactRequest(newCodexRequest(t, "/v1/responses/compact")) {
		t.Fatal("/v1/responses/compact must be compact")
	}
	if IsOpenAIOAuthCodexCompactRequest(newCodexRequest(t, "/v1/responses")) {
		t.Fatal("/v1/responses must not be compact")
	}
}

func newCodexRequest(t *testing.T, target string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	raw := httptest.NewRequest(http.MethodPost, target, nil)
	request := gatewaypreauth.NewGatewayRequest(raw)
	body := `{"model":"gpt-5","input":"hello"}`
	request.Body = &gatewaybody.Request{
		RawBody: []byte(body),
		Body:    mustJSONObject(t, body),
		State:   &gatewaybody.BodyState{JSONParseStatus: gatewaybody.JSONParseStatusParsed},
	}
	return request
}
