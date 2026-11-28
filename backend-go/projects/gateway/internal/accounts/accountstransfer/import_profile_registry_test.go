package accountstransfer

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// TestImportProviderProfileDerivesFromRegistry 钉住 T254 导入链档案派生：
// 协议码/版本与账户类型允许集由 registry preset↔profile 唯一映射决定，不再
// 按 vendor 默认协议硬编码。覆盖文档中的 GLM Coding Anthropic、DeepSeek
// Anthropic、Gemini OpenAI Chat、xAI API Key 与纯媒体 OpenSpeech 档案。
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
		wantTypes   []string
	}{
		{"deepseek anthropic", "deepseek", "profile_deepseek_anthropic_v1", "anthropic", "v1", "deepseek_anthropic_v1", []string{"api_key"}},
		{"glm coding anthropic", "glm", "profile_glm_coding_anthropic_v1", "anthropic", "v1", "glm_coding_anthropic_v1", []string{"api_key"}},
		{"gemini openai chat", "gemini", "profile_gemini_openai_chat_v1beta", "openai", "v1", "gemini_openai_chat_v1beta", []string{"api_key"}},
		{"gemini native", "gemini", "profile_gemini_native_v1beta", "gemini", "v1beta", "gemini_native_v1beta", []string{"api_key", "google_oauth"}},
		{"xai api key + oauth", "xai", "profile_xai_openai_v1", "openai", "v1", "xai_openai_v1", []string{"api_key", "oauth"}},
		{"volcengine openspeech", "volcengine", "profile_volcengine_openspeech_v1", "openai", "v1", "volcengine_openspeech", []string{"api_key"}},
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
			if strings.Join(profile.accountTypes, ",") != strings.Join(testCase.wantTypes, ",") {
				t.Fatalf("账户类型允许集必须读 registry 组合表：%v", profile.accountTypes)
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

// TestImportConnectionPresetMustMatchProfile 钉住「档案唯一入口」：显式
// connections 与健康检查连接 preset 必须等于档案在 registry 的唯一 preset。
func TestImportConnectionPresetMustMatchProfile(t *testing.T) {
	messages := []string{}
	source := &NormalizedImportAccount{
		providerCode:                    "glm",
		providerProtocolProfileID:       "profile_glm_coding_openai_v1",
		healthCheckConnectionPresetCode: "glm_general_openai_v1",
		connections: []accountscore.ConnectionInput{
			{ConnectionPresetCode: "glm_general_openai_v1", BaseURL: "https://open.bigmodel.cn/api/paas/v4", Enabled: true},
		},
		Messages: &messages,
	}
	provider := &ImportProvider{code: "glm", enabled: true}
	applyImportAccountProtocolProfileDefaults(source, map[string]*ImportProvider{"glm": provider})
	if source.protocolCode != "openai" || source.protocolVersion != "v1" {
		t.Fatalf("coding 档案协议对应为 openai/v1：%s/%s", source.protocolCode, source.protocolVersion)
	}
	joined := strings.Join(messages, "\n")
	if !strings.Contains(joined, "connections[0].connectionPresetCode=glm_general_openai_v1") ||
		!strings.Contains(joined, "healthCheckConnectionPresetCode=glm_general_openai_v1") {
		t.Fatalf("连接 preset 与档案不一致必须逐项报错：%v", messages)
	}

	matched := []string{}
	matchedSource := &NormalizedImportAccount{
		providerCode:                    "glm",
		providerProtocolProfileID:       "profile_glm_coding_openai_v1",
		healthCheckConnectionPresetCode: "glm_coding_openai_v1",
		connections: []accountscore.ConnectionInput{
			{ConnectionPresetCode: "glm_coding_openai_v1", BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4", Enabled: true},
		},
		Messages: &matched,
	}
	applyImportAccountProtocolProfileDefaults(matchedSource, map[string]*ImportProvider{"glm": provider})
	if len(matched) != 0 {
		t.Fatalf("同 preset 不应产生错误：%v", matched)
	}
}
