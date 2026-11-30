package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// BUG-0174 M-4/M-5：主链上游认证头矩阵，对齐 Node driver.ts + 探针
// probe.go:413-461 的已对齐写法。

func newAuthMatrixRequest(t *testing.T, method, path, body string, header map[string]string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	for name, value := range header {
		request.Header.Set(name, value)
	}
	req := gatewaypreauth.NewGatewayRequest(request)
	if body != "" {
		req.Body = &gatewaybody.Request{RawBody: []byte(body)}
	}
	return req
}

func TestChainProviderDriverAnthropicAuthHeaderMatrix(t *testing.T) {
	driver := newChainProviderDriver()
	ctx := context.Background()

	t.Run("api_key uses x-api-key and default version", func(t *testing.T) {
		req := newAuthMatrixRequest(t, http.MethodPost, "/v1/messages", `{"model":"claude-x"}`, nil)
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_a1", ProtocolCode: "anthropic", VendorCode: "anthropic",
			APIKey: "sk-ant-1", BaseURL: "https://anthropic.example",
		}
		parts, err := driver.BuildGatewayUpstreamRequestParts(ctx, req, account, gatewaydispatch.UsageIdentity{}, "")
		if err != nil {
			t.Fatalf("build parts: %v", err)
		}
		if got := parts.Headers.Get("X-Api-Key"); got != "sk-ant-1" {
			t.Fatalf("x-api-key = %q, want sk-ant-1", got)
		}
		if got := parts.Headers.Get("Authorization"); got != "" {
			t.Fatalf("authorization must stay empty for api_key, got %q", got)
		}
		// M-4: "v1" 是协议段常量，头值必须默认 2023-06-01。
		if got := parts.Headers.Get("Anthropic-Version"); got != "2023-06-01" {
			t.Fatalf("anthropic-version = %q, want 2023-06-01", got)
		}
		if got := parts.Headers.Get("Anthropic-Beta"); got != "" {
			t.Fatalf("anthropic-beta must stay unset for api_key without client beta, got %q", got)
		}
	})

	t.Run("client anthropic-version passes through", func(t *testing.T) {
		req := newAuthMatrixRequest(t, http.MethodPost, "/v1/messages", `{"model":"claude-x"}`, map[string]string{"Anthropic-Version": "2025-01-01"})
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_a2", ProtocolCode: "anthropic", VendorCode: "anthropic",
			APIKey: "sk-ant-2", BaseURL: "https://anthropic.example",
		}
		parts, err := driver.BuildGatewayUpstreamRequestParts(ctx, req, account, gatewaydispatch.UsageIdentity{}, "")
		if err != nil {
			t.Fatalf("build parts: %v", err)
		}
		if got := parts.Headers.Get("Anthropic-Version"); got != "2025-01-01" {
			t.Fatalf("anthropic-version = %q, want client value 2025-01-01", got)
		}
	})

	t.Run("glm coding profile uses bearer api key", func(t *testing.T) {
		req := newAuthMatrixRequest(t, http.MethodPost, "/v1/messages", `{"model":"glm-x"}`, nil)
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_a5", ProtocolCode: "anthropic", VendorCode: "glm",
			ProviderProtocolProfileID: "profile_glm_coding_anthropic_v1",
			APIKey: "glm-key-1", BaseURL: "https://glm.example",
		}
		parts, err := driver.BuildGatewayUpstreamRequestParts(ctx, req, account, gatewaydispatch.UsageIdentity{}, "")
		if err != nil {
			t.Fatalf("build parts: %v", err)
		}
		if got := parts.Headers.Get("Authorization"); got != "Bearer glm-key-1" {
			t.Fatalf("authorization = %q, want Bearer glm-key-1", got)
		}
		if got := parts.Headers.Get("X-Api-Key"); got != "" {
			t.Fatalf("x-api-key must stay empty for glm profile, got %q", got)
		}
	})
}

// TestApplyAnthropicUpstreamAuthHeadersKimiBearer 钉住 Kimi Anthropic 兼容面
// 的 Bearer 认证：moonshot profile 写 Authorization: Bearer 且不写 X-Api-Key；
// 普通 Anthropic api_key 仍写 X-Api-Key（OAuth 账户分支已随账户维度退役）。
func TestApplyAnthropicUpstreamAuthHeadersKimiBearer(t *testing.T) {
	t.Run("moonshot profile uses bearer api key", func(t *testing.T) {
		headers := http.Header{}
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_m1", ProtocolCode: "anthropic", VendorCode: "moonshot",
			ProviderProtocolProfileID: moonshotAnthropicProfileID,
		}
		applyAnthropicUpstreamAuthHeaders(headers, account, "kimi-key-1")
		if got := headers.Get("Authorization"); got != "Bearer kimi-key-1" {
			t.Fatalf("authorization = %q, want Bearer kimi-key-1", got)
		}
		if got := headers.Get("X-Api-Key"); got != "" {
			t.Fatalf("x-api-key must stay empty for moonshot profile, got %q", got)
		}
		if got := headers.Get("Anthropic-Version"); got != anthropicVersionHeaderValue {
			t.Fatalf("anthropic-version = %q, want %q", got, anthropicVersionHeaderValue)
		}
	})

	t.Run("plain anthropic api key keeps x-api-key", func(t *testing.T) {
		headers := http.Header{}
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_m2", ProtocolCode: "anthropic", VendorCode: "anthropic",
		}
		applyAnthropicUpstreamAuthHeaders(headers, account, "sk-ant-1")
		if got := headers.Get("X-Api-Key"); got != "sk-ant-1" {
			t.Fatalf("x-api-key = %q, want sk-ant-1", got)
		}
		if got := headers.Get("Authorization"); got != "" {
			t.Fatalf("authorization must stay empty for plain api_key, got %q", got)
		}
	})

}

func geminiGenerateContentPath(model string) string {
	return "/v1beta/models/" + model + ":generateContent"
}

func TestChainProviderDriverGeminiAuthHeaderMatrix(t *testing.T) {
	driver := newChainProviderDriver()
	ctx := context.Background()
	body := `{"contents":[{"parts":[{"text":"hi"}]}]}`

	t.Run("api_key uses x-goog-api-key", func(t *testing.T) {
		req := newAuthMatrixRequest(t, http.MethodPost, geminiGenerateContentPath("gemini-2.5-flash"), body, nil)
		account := gatewaydispatch.AccountCandidate{
			ID: "acc_g1", ProtocolCode: "gemini", VendorCode: "gemini",
			APIKey: "gem-key-1", BaseURL: "https://gem.example",
		}
		parts, err := driver.BuildGatewayUpstreamRequestParts(ctx, req, account, gatewaydispatch.UsageIdentity{}, "")
		if err != nil {
			t.Fatalf("build parts: %v", err)
		}
		if got := parts.Headers.Get("X-Goog-Api-Key"); got != "gem-key-1" {
			t.Fatalf("x-goog-api-key = %q, want gem-key-1", got)
		}
		if got := parts.Headers.Get("Authorization"); got != "" {
			t.Fatalf("authorization must stay empty for api_key, got %q", got)
		}
	})

}
