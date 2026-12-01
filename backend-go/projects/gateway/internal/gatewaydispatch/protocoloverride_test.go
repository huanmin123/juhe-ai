package gatewaydispatch

// 通用中转账户的请求级协议族覆写（2026-12-02 账户去供应商化与多协议支持
// 计划 §6.1）：候选能力门、mode 门、出站认证/URL/协议模型键共享同一份覆写
// 事实；非通用账户与未声明协议族保持原样。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func protocolOverrideRequest(t *testing.T, path string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	return gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodPost, path, nil))
}

func protocolOverrideCandidate() AccountCandidate {
	return AccountCandidate{
		ID:                        "acct-generic",
		VendorCode:                contracts.VendorGeneric,
		ConnectionDriverCode:      contracts.DriverGeneric,
		ProtocolCode:              contracts.ProtocolFamilyOpenAI,
		ProtocolVersion:           "v1",
		ProviderProtocolProfileID: "profile_generic_openai_v1",
		BaseURL:                   "https://relay.example/v1",
		SupportedEndpointModes:    []string{contracts.ModeChatJSON, contracts.ModeChatSSE},
		ProtocolConnections: map[string]gatewayruntimecache.AccountProtocolConnection{
			contracts.ProtocolFamilyOpenAI: {
				Preset: contracts.PresetGenericOpenAIV1, ProtocolCode: contracts.ProtocolFamilyOpenAI,
				ProtocolVersion: "v1", ProviderProtocolProfileID: "profile_generic_openai_v1",
				BaseURL:       "https://relay.example/v1",
				EndpointModes: []string{contracts.ModeChatJSON, contracts.ModeChatSSE},
			},
			contracts.ProtocolFamilyAnthropic: {
				Preset: contracts.PresetGenericAnthropicV1, ProtocolCode: contracts.ProtocolFamilyAnthropic,
				ProtocolVersion: "v1", ProviderProtocolProfileID: "profile_generic_anthropic_v1",
				BaseURL:       "https://relay.example/v1",
				EndpointModes: []string{contracts.ModeMessagesJSON, contracts.ModeMessagesSSE},
			},
			contracts.ProtocolFamilyGemini: {
				Preset: contracts.PresetGenericGeminiV1Beta, ProtocolCode: contracts.ProtocolFamilyGemini,
				ProtocolVersion: "v1beta", ProviderProtocolProfileID: "profile_generic_gemini_v1beta",
				BaseURL:       "https://relay.example/v1beta",
				EndpointModes: []string{contracts.ModeGenerateContentJSON, contracts.ModeGenerateContentSSE},
			},
		},
	}
}

func TestApplyGatewayRequestProtocolOverrideFamilies(t *testing.T) {
	cases := []struct {
		path      string
		family    string
		code      string
		version   string
		profileID string
		baseURL   string
		wantModes []string
	}{
		{"/v1/chat/completions", contracts.ProtocolFamilyOpenAI, "openai", "v1", "profile_generic_openai_v1", "https://relay.example/v1", []string{contracts.ModeChatJSON, contracts.ModeChatSSE}},
		{"/v1/responses", contracts.ProtocolFamilyOpenAI, "openai", "v1", "profile_generic_openai_v1", "https://relay.example/v1", []string{contracts.ModeChatJSON, contracts.ModeChatSSE}},
		{"/v1/messages", contracts.ProtocolFamilyAnthropic, "anthropic", "v1", "profile_generic_anthropic_v1", "https://relay.example/v1", []string{contracts.ModeMessagesJSON, contracts.ModeMessagesSSE}},
		{"/v1beta/models/gemini-3.5-flash:generateContent", contracts.ProtocolFamilyGemini, "gemini", "v1beta", "profile_generic_gemini_v1beta", "https://relay.example/v1beta", []string{contracts.ModeGenerateContentJSON, contracts.ModeGenerateContentSSE}},
	}
	for _, testCase := range cases {
		candidates := []AccountCandidate{protocolOverrideCandidate()}
		overridden := ApplyGatewayRequestProtocolOverride(protocolOverrideRequest(t, testCase.path), candidates)
		if len(overridden) != 1 {
			t.Fatalf("%s 覆写后候选数 = %d", testCase.path, len(overridden))
		}
		got := overridden[0]
		if got.ProtocolCode != testCase.code || got.ProtocolVersion != testCase.version ||
			got.ProviderProtocolProfileID != testCase.profileID || got.BaseURL != testCase.baseURL {
			t.Fatalf("%s 覆写结果 = %+v", testCase.path, got)
		}
		if !slicesEqual(got.SupportedEndpointModes, testCase.wantModes) {
			t.Fatalf("%s modes = %v, want %v", testCase.path, got.SupportedEndpointModes, testCase.wantModes)
		}
		// 入参候选不得被就地修改（调用方可能复用同一候选切片）。
		if candidates[0].ProtocolCode != "openai" || candidates[0].BaseURL != "https://relay.example/v1" {
			t.Fatalf("%s 覆写污染了入参候选：%+v", testCase.path, candidates[0])
		}
	}
}

func TestApplyGatewayRequestProtocolOverrideSkipsVendorAndMissingFamily(t *testing.T) {
	vendor := protocolOverrideCandidate()
	vendor.VendorCode = contracts.VendorGPT
	vendor.ConnectionDriverCode = contracts.DriverGPT
	// vendor 账户即使携带同形连接事实也不覆写。
	got := ApplyGatewayRequestProtocolOverride(protocolOverrideRequest(t, "/v1/messages"), []AccountCandidate{vendor})
	if got[0].ProtocolCode != contracts.ProtocolFamilyOpenAI || got[0].BaseURL != "https://relay.example/v1" {
		t.Fatalf("非通用账户被误覆写：%+v", got[0])
	}

	// 通用账户未声明 anthropic 族：保留账户级测试协议事实（交给能力门拒绝）。
	missing := protocolOverrideCandidate()
	missing.ProtocolConnections = map[string]gatewayruntimecache.AccountProtocolConnection{
		contracts.ProtocolFamilyOpenAI: missing.ProtocolConnections[contracts.ProtocolFamilyOpenAI],
	}
	got = ApplyGatewayRequestProtocolOverride(protocolOverrideRequest(t, "/v1/messages"), []AccountCandidate{missing})
	if got[0].ProtocolCode != contracts.ProtocolFamilyOpenAI {
		t.Fatalf("未声明族不应覆写：%+v", got[0])
	}
}

func slicesEqual(left, right []string) bool {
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
