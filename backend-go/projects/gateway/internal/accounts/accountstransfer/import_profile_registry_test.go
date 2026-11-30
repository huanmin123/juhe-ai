package accountstransfer

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// TestImportProviderProfileDerivesFromRegistry 钉住 T254 导入链档案派生：
// 协议码/版本由 registry preset↔profile 唯一映射决定，不再按 vendor 默认协议
// 硬编码。OAuth 退场与账户类型维度删除后，档案不再携带账户类型允许集，
// registry 组合表只约束协议面与 preset 归属。覆盖文档中的 GLM Coding
// Anthropic、DeepSeek Anthropic、Gemini OpenAI Chat、xAI API Key 与纯媒体
// OpenSpeech 档案。
func TestImportProviderProfileDerivesFromRegistry(t *testing.T) {
	providers := map[string]*ImportProvider{
		"deepseek":   {code: "deepseek", enabled: true},
		"glm":        {code: "glm", enabled: true},
		"gemini":     {code: "gemini", enabled: true},
		"xai":        {code: "xai", enabled: true},
		"volcengine": {code: "volcengine", enabled: true},
	}
	cases := []struct {
		name        string
		vendor      string
		profileID   string
		wantCode    string
		wantVersion string
		wantPreset  string
	}{
		{"deepseek anthropic", "deepseek", "profile_deepseek_anthropic_v1", "anthropic", "v1", "deepseek_anthropic_v1"},
		{"glm coding anthropic", "glm", "profile_glm_coding_anthropic_v1", "anthropic", "v1", "glm_coding_anthropic_v1"},
		{"gemini openai chat", "gemini", "profile_gemini_openai_chat_v1beta", "openai", "v1", "gemini_openai_chat_v1beta"},
		{"gemini native", "gemini", "profile_gemini_native_v1beta", "gemini", "v1beta", "gemini_native_v1beta"},
		{"xai api key", "xai", "profile_xai_openai_v1", "openai", "v1", "xai_openai_v1"},
		{"volcengine openspeech", "volcengine", "profile_volcengine_openspeech_v1", "openai", "v1", "volcengine_openspeech"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			profile := importProviderProfileFor(providers[testCase.vendor], testCase.profileID)
			if profile == nil {
				t.Fatalf("档案 %s 应可导入", testCase.profileID)
			}
			if profile.protocolCode != testCase.wantCode || profile.protocolVersion != testCase.wantVersion {
				t.Fatalf("协议对必须读 registry surface：%s/%s", profile.protocolCode, profile.protocolVersion)
			}
			if profile.preset != testCase.wantPreset {
				t.Fatalf("preset 必须读 registry：%s", profile.preset)
			}
		})
	}

	for _, testCase := range []struct {
		name      string
		vendor    string
		profileID string
	}{
		{"未登记档案", "gpt", "profile_ghost"},
		{"跨 vendor 档案", "gpt", "profile_glm_coding_openai_v1"},
		{"空档案", "gpt", ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			providers["gpt"] = &ImportProvider{code: "gpt", enabled: true}
			if profile := importProviderProfileFor(providers[testCase.vendor], testCase.profileID); profile != nil {
				t.Fatalf("应拒绝派生：%+v", profile)
			}
		})
	}
}

// TestResolveImportAccountConnectionSinglePreset 钉住「协议唯一入口」：
// v3 包由 protocolFamily + capabilityDomain 唯一解析 preset；旧包显式
// connectionPresetCode 必须属于该供应商×能力域的 registry 组合，且协议族
// 与 protocolFamily 一致——端点形态由 preset 自动派生，入参不再携带连接
// 集合或健康检查连接。
func TestResolveImportAccountConnectionSinglePreset(t *testing.T) {
	providers := map[string]*ImportProvider{"glm": {code: "glm", enabled: true}}

	t.Run("v3 protocolFamily 唯一解析 preset", func(t *testing.T) {
		source := &NormalizedImportAccount{
			providerCode:     "glm",
			protocolFamily:   "anthropic",
			capabilityDomain: accountscore.CapabilityDomainChat,
		}
		resolveImportAccountConnection(source, providers)
		if source.connectionPreset != "glm_coding_anthropic_v1" {
			t.Fatalf("anthropic 面应解析 glm_coding_anthropic_v1：%q", source.connectionPreset)
		}
		if source.protocolCode != "anthropic" || source.protocolVersion != "v1" {
			t.Fatalf("协议对应读 registry surface：%s/%s", source.protocolCode, source.protocolVersion)
		}

		openAI := &NormalizedImportAccount{
			providerCode:     "glm",
			protocolFamily:   "openai",
			capabilityDomain: accountscore.CapabilityDomainChat,
		}
		resolveImportAccountConnection(openAI, providers)
		if openAI.connectionPreset != "glm_general_openai_v1" {
			t.Fatalf("openai 面应解析 glm_general_openai_v1：%q", openAI.connectionPreset)
		}
		if openAI.protocolCode != "openai" || openAI.protocolVersion != "v1" {
			t.Fatalf("协议对应读 registry surface：%s/%s", openAI.protocolCode, openAI.protocolVersion)
		}
	})

	t.Run("旧包显式 preset 与 protocolFamily 不一致报错", func(t *testing.T) {
		messages := []string{}
		source := &NormalizedImportAccount{
			providerCode:     "glm",
			protocolFamily:   "anthropic",
			connectionPreset: "glm_general_openai_v1",
			capabilityDomain: accountscore.CapabilityDomainChat,
			Messages:         &messages,
		}
		resolveImportAccountConnection(source, providers)
		joined := strings.Join(messages, "\n")
		if !strings.Contains(joined, "protocolFamily=anthropic") || !strings.Contains(joined, "glm_general_openai_v1") {
			t.Fatalf("协议族与档案不一致必须报错：%v", messages)
		}
	})

	t.Run("旧包 preset 不属于供应商×能力域报错", func(t *testing.T) {
		messages := []string{}
		source := &NormalizedImportAccount{
			providerCode:     "glm",
			connectionPreset: "gpt_openai_v1",
			capabilityDomain: accountscore.CapabilityDomainChat,
			Messages:         &messages,
		}
		resolveImportAccountConnection(source, providers)
		if len(messages) != 1 || !strings.Contains(messages[0], "gpt_openai_v1") ||
			!strings.Contains(messages[0], "不属于供应商 glm") {
			t.Fatalf("跨供应商 preset 必须报错：%v", messages)
		}
	})

	t.Run("同 preset 且同协议族不产生消息", func(t *testing.T) {
		messages := []string{}
		source := &NormalizedImportAccount{
			providerCode:     "glm",
			protocolFamily:   "anthropic",
			connectionPreset: "glm_coding_anthropic_v1",
			capabilityDomain: accountscore.CapabilityDomainChat,
			Messages:         &messages,
		}
		resolveImportAccountConnection(source, providers)
		if len(messages) != 0 {
			t.Fatalf("同 preset 不应产生错误：%v", messages)
		}
		if source.protocolCode != "anthropic" || source.protocolVersion != "v1" {
			t.Fatalf("协议对应读 registry surface：%s/%s", source.protocolCode, source.protocolVersion)
		}
	})
}
