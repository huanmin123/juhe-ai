package accounts

// 账户级协议上下文推导测试（protocol_context.go，#B1 剩余①的语义替代面）：
// profile 行删除后，连接载荷的 registry preset/surface 是协议身份的唯一来源。

import (
	"context"
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

func TestDeriveConnectionProtocolContext(t *testing.T) {
	cases := []struct {
		name        string
		connections []resolvedConnection
		want        protocolContext
	}{
		{
			name:        "gpt 文本连接",
			connections: []resolvedConnection{{preset: "gpt_openai_v1", surface: "openai_v1"}},
			want: protocolContext{
				protocolCode:    accountscore.OpenAIProtocolCode,
				protocolVersion: accountscore.OpenAIProtocolVersion,
				profileID:       accountscore.GptOpenAIV1ProfileID,
			},
		},
		{
			name:        "deepseek anthropic 连接",
			connections: []resolvedConnection{{preset: "deepseek_anthropic_v1", surface: "anthropic_v1"}},
			want: protocolContext{
				protocolCode:    accountscore.AnthropicProtocolCode,
				protocolVersion: accountscore.AnthropicProtocolVersion,
				profileID:       accountscore.DeepSeekAnthropicV1ProfileID,
			},
		},
		{
			name: "多连接取首个（跨协议面账户）",
			connections: []resolvedConnection{
				{preset: "gemini_native_v1beta", surface: "gemini_v1beta"},
				{preset: "gemini_openai_chat_v1beta", surface: "openai_v1"},
			},
			want: protocolContext{
				protocolCode:    accountscore.GeminiProtocolCode,
				protocolVersion: accountscore.GeminiProtocolVersion,
				profileID:       geminiNativeV1BetaProfileID,
			},
		},
		{
			// 纯媒体预设（surface 空）凭 preset 对应表落 pin，协议对退 openai 族
			// ——丢 pin 会让 legacy 词表路由解析不到媒体档案行、合法媒体域创建
			// 被误拒（minimax 音频 / volcengine 语音域）。
			name:        "minimax 纯媒体连接保留 pin",
			connections: []resolvedConnection{{preset: "minimax_media", surface: ""}},
			want: protocolContext{
				protocolCode:    accountscore.OpenAIProtocolCode,
				protocolVersion: accountscore.OpenAIProtocolVersion,
				profileID:       accountscore.MinimaxOpenAIV1ProfileID,
			},
		},
		{
			name:        "volcengine 纯媒体语音连接保留 pin",
			connections: []resolvedConnection{{preset: "volcengine_openspeech", surface: ""}},
			want: protocolContext{
				protocolCode:    accountscore.OpenAIProtocolCode,
				protocolVersion: accountscore.OpenAIProtocolVersion,
				profileID:       accountscore.VolcengineOpenSpeechProfileID,
			},
		},
		{
			// 未知 preset 且无协议面：按 openai 族默认上下文回落，不制造 pin。
			name:        "未知预设退 openai 族无 pin",
			connections: []resolvedConnection{{preset: "unknown_preset", surface: ""}},
			want: protocolContext{
				protocolCode:    accountscore.OpenAIProtocolCode,
				protocolVersion: accountscore.OpenAIProtocolVersion,
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := deriveConnectionProtocolContext(testCase.connections)
			if got != testCase.want {
				t.Fatalf("推导 = %+v, want %+v", got, testCase.want)
			}
		})
	}
}

func TestVendorDefaultProtocolContext(t *testing.T) {
	// vendor 语义默认（草稿/探针链，无 connections 载荷）：gemini 默认 native
	// 档案、anthropic 默认官方档案；九家之外的 provider 无默认档案（空上下文）。
	if got := vendorDefaultProtocolContext("gemini"); got.profileID != geminiNativeV1BetaProfileID ||
		got.protocolCode != accountscore.GeminiProtocolCode {
		t.Fatalf("gemini 默认 = %+v", got)
	}
	if got := vendorDefaultProtocolContext("anthropic"); got.profileID != "profile_anthropic_anthropic_v1" ||
		got.protocolCode != accountscore.AnthropicProtocolCode {
		t.Fatalf("anthropic 默认 = %+v", got)
	}
	if got := vendorDefaultProtocolContext("gpt"); got.profileID != accountscore.GptOpenAIV1ProfileID {
		t.Fatalf("gpt 默认 = %+v", got)
	}
	if got := vendorDefaultProtocolContext("glm"); got.profileID != accountscore.GlmGeneralOpenAIV1ProfileID {
		t.Fatalf("glm 默认档案必须与 registry 默认 openai 档一致：%+v", got)
	}
	if got := vendorDefaultProtocolContext("openai"); got != (protocolContext{}) {
		t.Fatalf("非九家 provider 无默认档案，应为空上下文：%+v", got)
	}
}

func TestDraftProtocolContext(t *testing.T) {
	// 草稿链入参推导（revision 38 过渡入参收口，契约矩阵 §余额测试草稿行）：
	// 入参收敛为 connectionPresetCode，按 registry 唯一推导；registry 外
	// preset 显式拒绝；无入参回落 vendor 默认（gemini → native）。
	if got, err := draftProtocolContextFromInput("gemini", contracts.PresetGeminiOpenAIChatV1Beta); err != nil || got != (protocolContext{
		protocolCode:    accountscore.OpenAIProtocolCode,
		protocolVersion: accountscore.OpenAIProtocolVersion,
		profileID:       accountscore.GeminiOpenAIChatV1BetaProfileID,
	}) {
		t.Fatalf("openai_chat preset 应落 openai 族上下文：%+v, %v", got, err)
	}
	if got, err := draftProtocolContextFromInput("gemini", contracts.PresetGeminiNativeV1Beta); err != nil ||
		got.profileID != geminiNativeV1BetaProfileID ||
		got.protocolCode != accountscore.GeminiProtocolCode {
		t.Fatalf("native preset 应落 gemini 上下文：%+v, %v", got, err)
	}
	if got, err := draftProtocolContextFromInput("deepseek", contracts.PresetDeepSeekAnthropicV1); err != nil ||
		got.protocolCode != accountscore.AnthropicProtocolCode {
		t.Fatalf("anthropic preset 入参应落 anthropic 上下文：%+v, %v", got, err)
	}
	// 无入参 = vendor 默认（现状不变）。
	if got, err := draftProtocolContextFromInput("gemini", ""); err != nil {
		t.Fatalf("无入参不应报错：%v", err)
	} else if want := vendorDefaultProtocolContext("gemini"); got != want {
		t.Fatalf("无入参应回落 vendor 默认：%+v != %+v", got, want)
	}
	// registry 外 preset 无协议事实，显式拒绝（不静默回落 vendor 默认）。
	if _, err := draftProtocolContextFromInput("gemini", "preset-bogus"); err == nil {
		t.Fatalf("registry 外 preset 应显式拒绝")
	}
}

func TestDraftProtocolContextResolvesRegistryPresets(t *testing.T) {
	// 草稿链入参 → 协议上下文的映射只读 registry：preset 唯一定协议对与档案
	// pin，纯媒体 preset（surface 空）与文本 preset 一样落 pin。
	pairs := map[string]protocolContext{
		contracts.PresetGeminiOpenAIChatV1Beta: {
			protocolCode: accountscore.OpenAIProtocolCode, protocolVersion: accountscore.OpenAIProtocolVersion,
			profileID: accountscore.GeminiOpenAIChatV1BetaProfileID,
		},
		contracts.PresetGeminiNativeV1Beta: {
			protocolCode: accountscore.GeminiProtocolCode, protocolVersion: accountscore.GeminiProtocolVersion,
			profileID: geminiNativeV1BetaProfileID,
		},
		contracts.PresetDeepSeekAnthropicV1: {
			protocolCode: accountscore.AnthropicProtocolCode, protocolVersion: accountscore.AnthropicProtocolVersion,
			profileID: accountscore.DeepSeekAnthropicV1ProfileID,
		},
		contracts.PresetGLMCodingAnthropicV1: {
			protocolCode: accountscore.AnthropicProtocolCode, protocolVersion: accountscore.AnthropicProtocolVersion,
			profileID: accountscore.GlmCodingAnthropicV1ProfileID,
		},
		contracts.PresetGPTOpenAIV1: {
			protocolCode: accountscore.OpenAIProtocolCode, protocolVersion: accountscore.OpenAIProtocolVersion,
			profileID: accountscore.GptOpenAIV1ProfileID,
		},
		contracts.PresetVolcengineOpenSpeech: {
			protocolCode: accountscore.OpenAIProtocolCode, protocolVersion: accountscore.OpenAIProtocolVersion,
			profileID: accountscore.VolcengineOpenSpeechProfileID,
		},
	}
	for preset, want := range pairs {
		got, err := draftProtocolContextFromInput("", preset)
		if err != nil {
			t.Errorf("draft(%q) 意外报错: %v", preset, err)
			continue
		}
		if got != want {
			t.Errorf("draft(%q) = %+v, want %+v", preset, got, want)
		}
	}
	// 每个 preset 都必须注册 ProfileID（单点登记约束）。
	for preset := range pairs {
		if _, ok := contracts.PresetProfileID(preset); !ok {
			t.Errorf("preset %q 不在 registry ProfileID 映射中", preset)
		}
	}
}

func TestB4DraftBalanceRespectsInputProfileID(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.exec(t, `INSERT INTO vendors (id, code, name, enabled, created_at, updated_at)
		VALUES ('ven-fixture-gemini', 'gemini', 'Gemini', 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')
		ON CONFLICT DO NOTHING`)
	access := AccessScope{ViewerID: adminID}
	groupID := "grp-default-" + adminID

	// revision 38（§9.11 T253 过渡入参收口）：旧 providerProtocolProfileId 入参
	// 严格拒绝（与 /accounts/test-draft 同口径），openai_chat 协议上下文改由
	// connectionPresetCode=gemini_openai_chat_v1beta 唯一推导。
	if _, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": groupID, "providerCode": "gemini", "type": "api_key",
		"providerProtocolProfileId": accountscore.GeminiOpenAIChatV1BetaProfileID,
		"credentials": map[string]any{
			"api_key": "sk-gemini-chat", "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
			"supported_endpoint_modes": []any{"chat_json", "chat_sse"},
		},
	}, access); err == nil || !strings.Contains(err.Error(), "providerProtocolProfileId") {
		t.Fatalf("旧 providerProtocolProfileId 入参应严格拒绝：%v", err)
	}
	row, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": groupID, "providerCode": "gemini", "type": "api_key",
		"connectionPresetCode": "gemini_openai_chat_v1beta",
		"credentials": map[string]any{
			"api_key": "sk-gemini-chat", "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
			"supported_endpoint_modes": []any{"chat_json", "chat_sse"},
		},
	}, access)
	if err != nil || row == nil {
		t.Fatalf("openai_chat preset 草稿应通过：%v", err)
	}
	if row.providerProfile == nil ||
		row.providerProfile.id != accountscore.GeminiOpenAIChatV1BetaProfileID ||
		row.providerProfile.protocolCode != accountscore.OpenAIProtocolCode {
		t.Fatalf("草稿档案应按 preset 落 openai_chat/openai：%+v", row.providerProfile)
	}

	// 无入参 + gemini 族模式：回落 vendor 默认 native，现状通过路径不变。
	row, err = env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": groupID, "providerCode": "gemini", "type": "api_key",
		"credentials": map[string]any{
			"api_key": "sk-gemini-native", "base_url": "https://generativelanguage.googleapis.com",
			"supported_endpoint_modes": []any{"generate_content_json", "generate_content_sse"},
		},
	}, access)
	if err != nil || row == nil {
		t.Fatalf("无入参 gemini 草稿应通过：%v", err)
	}
	if row.providerProfile == nil || row.providerProfile.id != geminiNativeV1BetaProfileID ||
		row.providerProfile.protocolCode != accountscore.GeminiProtocolCode {
		t.Fatalf("无入参应落 native/gemini：%+v", row.providerProfile)
	}

	// 无入参 + openai 族模式：仍被 gemini 词表拒绝（不带入参行为与现状一致）。
	if _, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": groupID, "providerCode": "gemini", "type": "api_key",
		"credentials": map[string]any{
			"api_key": "sk-gemini-chat", "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
			"supported_endpoint_modes": []any{"chat_json", "chat_sse"},
		},
	}, access); err == nil || !strings.Contains(err.Error(), "上游接口能力包含不支持的能力") {
		t.Fatalf("无入参 openai 族模式应保持现状 400：%v", err)
	}

	// 词表外入参 ID：同样命中旧入参严格拒绝（revision 38 收口后不存在回落臂）。
	if _, err := env.store.prepareBalanceDraft(context.Background(), map[string]any{
		"groupId": groupID, "providerCode": "gemini", "type": "api_key",
		"providerProtocolProfileId": "profile-bogus",
		"credentials": map[string]any{
			"api_key": "sk-gemini-chat", "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
			"supported_endpoint_modes": []any{"chat_json", "chat_sse"},
		},
	}, access); err == nil || !strings.Contains(err.Error(), "providerProtocolProfileId") {
		t.Fatalf("词表外旧入参应严格拒绝：%v", err)
	}
}

func TestVendorDefaultBaseURL(t *testing.T) {
	// OAuth 草稿缺省 base_url（§1.1 default_base_url 表）：按 vendor 默认
	// preset 查 registry 注册根——anthropic/xai 得到各自上游根，不再是恒
	// OpenAI 官方根（问题 B 修复）；generic 语义无 vendor preset 返回空串，
	// 由调用方落 legacy OpenAI 官方根。R9：deepseek/gemini registry 默认值
	// 改写为版本根（/v1、/v1beta），断言随 registry 同步。
	cases := []struct {
		providerCode string
		want         string
	}{
		{"anthropic", "https://api.anthropic.com/v1"},
		{"xai", "https://api.x.ai/v1"},
		{"gpt", "https://api.openai.com/v1"},
		{"deepseek", "https://api.deepseek.com/v1"},
		{"gemini", "https://generativelanguage.googleapis.com/v1beta"},
		{"glm", "https://open.bigmodel.cn/api/paas/v4"},
		{"openai", ""},
		{"hybrid", ""},
		{"nope", ""},
	}
	for _, testCase := range cases {
		if got := vendorDefaultBaseURL(testCase.providerCode); got != testCase.want {
			t.Errorf("vendorDefaultBaseURL(%q) = %q, want %q", testCase.providerCode, got, testCase.want)
		}
	}
}

func TestVendorDefaultPresetPairsWithProtocolContext(t *testing.T) {
	// vendorDefaultPreset 与 vendorDefaultProtocolContext 的 vendor 行必须
	// 同批维护：九真实厂商两侧同时有行（preset 均为 §1.1 注册值），generic
	// 语义两侧同时为空。
	presets := map[string]bool{
		contracts.PresetGPTOpenAIV1: true, contracts.PresetXAIOpenAIV1: true,
		contracts.PresetDeepSeekOpenAIV1: true, contracts.PresetAnthropicV1: true,
		contracts.PresetGeminiNativeV1Beta: true, contracts.PresetGLMGeneralOpenAIV1: true,
		// minimax 默认档 2026-12-01 放宽批改对话 OpenAI 档（chat 创建默认态）。
		contracts.PresetMiniMaxOpenAIV1: true, contracts.PresetVolcengineArk: true,
		contracts.PresetQwenDashScope: true,
	}
	for _, vendor := range []string{"gpt", "xai", "deepseek", "anthropic", "gemini",
		"glm", "minimax", "volcengine", "qwen"} {
		if preset := vendorDefaultPreset(vendor); !presets[preset] {
			t.Errorf("vendor %q 的默认 preset %q 不是 §1.1 注册厂商默认值", vendor, preset)
		}
	}
	for _, generic := range []string{"openai", "hybrid", "nope"} {
		if preset := vendorDefaultPreset(generic); preset != "" {
			t.Errorf("generic 语义 %q 不应有 vendor 默认 preset, got %q", generic, preset)
		}
	}
}
