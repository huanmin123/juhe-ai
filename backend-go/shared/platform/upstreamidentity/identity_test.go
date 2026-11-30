package upstreamidentity

import (
	"net/http"
	"strings"
	"testing"
)

func TestApplySystemClientHeadersUsesZCodeForExactGLMCodingProfiles(t *testing.T) {
	for _, profileID := range []string{ProfileGLMCodingOpenAIV1, ProfileGLMCodingAnthropicV1} {
		t.Run(profileID, func(t *testing.T) {
			headers := http.Header{}
			ApplySystemClientHeaders(headers, Input{ProviderCode: "glm", ProviderProtocolProfileID: profileID})
			if headers.Get("User-Agent") != "ZCode/"+ZCodeVersion || headers.Get("HTTP-Referer") != "https://zcode.z.ai" || headers.Get("X-ZCode-App-Version") != ZCodeVersion || headers.Get("X-Title") != "Z Code@electron" {
				t.Fatalf("ZCode identity headers=%v", headers)
			}
			for _, dynamic := range []string{"X-Client-Ts", "X-Client-Sig", "X-Client-Nonce", "X-Device-Mid", "X-Client-Pow", "X-Session-Id"} {
				if value := headers.Get(dynamic); value != "" {
					t.Fatalf("dynamic header %s=%q must not be fabricated", dynamic, value)
				}
			}
		})
	}
}

// BUG-0201：GLM 家族（provider glm、profile_glm_ 前缀）的 API Key 系统请求
// 统一走 ZCode 全套身份，OpenCode 万金油兜底删除。
func TestApplySystemClientHeadersSelectsZCodeForWholeGLMFamily(t *testing.T) {
	for _, input := range []Input{
		{ProviderCode: "glm", ProviderProtocolProfileID: "profile_glm_general_openai_v1"},
		{ProviderCode: "", ProviderProtocolProfileID: "profile_glm_general_openai_v1"},
	} {
		headers := http.Header{}
		ApplySystemClientHeaders(headers, input)
		if headers.Get("User-Agent") != "ZCode/"+ZCodeVersion || headers.Get("HTTP-Referer") != "https://zcode.z.ai" || headers.Get("X-ZCode-App-Version") != ZCodeVersion || headers.Get("X-Title") != "Z Code@electron" {
			t.Fatalf("GLM family must use the full ZCode identity: input=%+v headers=%v", input, headers)
		}
		if headers.Get("anthropic-beta") != "" || strings.HasPrefix(headers.Get("User-Agent"), "opencode/") {
			t.Fatalf("GLM family identity must not leak OpenCode or Anthropic OAuth headers: input=%+v headers=%v", input, headers)
		}
	}
}

// BUG-0201：GPT/Codex 家族的 API Key 系统请求仅注入 Codex exec 静态 UA
// （源码锚定 exec surface，客户端版本自动跟版设计 §8.1）；
// originator/session-id 等每请求动态头由调用方生成。
func TestApplySystemClientHeadersUsesCodexExecUAForGPTFamilyAPIKeys(t *testing.T) {
	for _, input := range []Input{
		{ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1"},
		{ProviderCode: "codex"},
		{ProviderCode: "", ProviderProtocolProfileID: "profile_codex_responses_v1"},
	} {
		headers := http.Header{}
		ApplySystemClientHeaders(headers, input)
		if headers.Get("User-Agent") != CodexExecUserAgent || len(headers) != 1 {
			t.Fatalf("GPT family API-key requests must carry the static Codex exec UA only: input=%+v headers=%v", input, headers)
		}
		for _, dynamic := range []string{"Originator", "Session-Id", "Thread-Id", "X-Codex-Window-Id"} {
			if value := headers.Get(dynamic); value != "" {
				t.Fatalf("dynamic header %s=%q must stay with the caller", dynamic, value)
			}
		}
	}
}

// BUG-0201：无法识别的上游一律不注入身份。provider openai 承载「通用
// OpenAI-compatible 供应商」泛化档案（supeai 类第三方上游即挂此组合），
// 不构成家族依据。
func TestApplySystemClientHeadersLeavesUnrecognizedUpstreamsWithoutIdentity(t *testing.T) {
	for _, input := range []Input{
		{ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1"},
		{ProviderCode: "", ProviderProtocolProfileID: "profile_openai_openai_v1"},
		{ProviderCode: "deepseek", ProviderProtocolProfileID: "profile_deepseek_anthropic_v1"},
		{ProviderCode: "supeai"},
		{ProviderCode: ""},
	} {
		headers := http.Header{}
		ApplySystemClientHeaders(headers, input)
		if len(headers) != 0 {
			t.Fatalf("unrecognized upstream must not receive any fabricated identity: input=%+v headers=%v", input, headers)
		}
	}
}

func TestApplySystemClientHeadersKeepsExistingUserAgent(t *testing.T) {
	headers := http.Header{"User-Agent": []string{"custom-system-client/1.0"}}
	ApplySystemClientHeaders(headers, Input{ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1"})
	if got := headers.Get("User-Agent"); got != "custom-system-client/1.0" {
		t.Fatalf("existing User-Agent must win over fallback, got %q", got)
	}
	// 已有显式 UA 时即使命中家族也不得补充或部分覆盖成混合身份。
	familyHeaders := http.Header{"User-Agent": []string{"custom-system-client/1.0"}}
	ApplySystemClientHeaders(familyHeaders, Input{ProviderCode: "glm", ProviderProtocolProfileID: ProfileGLMCodingOpenAIV1})
	if got := familyHeaders.Get("User-Agent"); got != "custom-system-client/1.0" || familyHeaders.Get("X-ZCode-App-Version") != "" || familyHeaders.Get("HTTP-Referer") != "" {
		t.Fatalf("existing User-Agent must suppress the whole family identity, got headers=%v", familyHeaders)
	}
}

// OAuth 账户形态已随 PLAN-20261130T030430596Z 退场：Anthropic / Gemini / xai
// 不再有系统身份分支，即使命中官方协议档案或 Grok CLI 代理主机也不得伪造
// 客户端身份（Anthropic API Key 的 BUG-0201 结论扩展到整族）。
func TestApplySystemClientHeadersLeavesRetiredOAuthFamiliesWithoutIdentity(t *testing.T) {
	for _, input := range []Input{
		{ProviderCode: "anthropic", ProviderProtocolProfileID: ProfileAnthropicAnthropicV1},
		{ProviderCode: "", ProviderProtocolProfileID: ProfileAnthropicAnthropicV1},
		{ProviderCode: "gemini", ProviderProtocolProfileID: ProfileGeminiNativeV1Beta},
		{ProviderCode: "xai", ProviderProtocolProfileID: ProfileXAIOpenAIV1, UpstreamHostname: "cli-chat-proxy.grok.com"},
		{ProviderCode: "xai", ProviderProtocolProfileID: ProfileXAIOpenAIV1, UpstreamHostname: "api.x.ai"},
	} {
		headers := http.Header{}
		ApplySystemClientHeaders(headers, input)
		if len(headers) != 0 {
			t.Fatalf("retired OAuth families must not receive a fabricated identity: input=%+v headers=%v", input, headers)
		}
	}
}
