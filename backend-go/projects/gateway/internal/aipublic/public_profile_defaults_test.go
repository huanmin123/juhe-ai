package aipublic

import (
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// publicResolveProtocolFamily 是公开写入面的协议身份解析：显式
// protocolFamily 优先；历史 providerProtocolProfileId 仅作为档案别名映射到
// 协议族（不再落库）；两者都缺省时取 vendor × chat 域 registry 首个协议族。
func TestPublicResolveProtocolFamily(t *testing.T) {
	family, err := publicResolveProtocolFamily(contracts.VendorGPT, "", "")
	if err != nil || family != contracts.ProtocolFamilyOpenAI {
		t.Fatalf("gpt 缺省协议族=%q err=%v", family, err)
	}
	family, err = publicResolveProtocolFamily(contracts.VendorGPT, " OpenAI ", "")
	if err != nil || family != contracts.ProtocolFamilyOpenAI {
		t.Fatalf("显式协议族应归一化=%q err=%v", family, err)
	}
	// GLM 的 anthropic 协议档：档案别名映射到协议族，显式族一致时放行。
	family, err = publicResolveProtocolFamily(contracts.VendorGLM, "", "profile_glm_coding_anthropic_v1")
	if err != nil || family != contracts.ProtocolFamilyAnthropic {
		t.Fatalf("档案别名映射=%q err=%v", family, err)
	}
	family, err = publicResolveProtocolFamily(contracts.VendorGLM, contracts.ProtocolFamilyAnthropic, "profile_glm_coding_anthropic_v1")
	if err != nil || family != contracts.ProtocolFamilyAnthropic {
		t.Fatalf("显式族与档案一致=%q err=%v", family, err)
	}
	if _, err := publicResolveProtocolFamily(contracts.VendorGLM, contracts.ProtocolFamilyOpenAI, "profile_glm_coding_anthropic_v1"); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("显式族与档案冲突必须拒绝: %v", err)
	}
	if _, err := publicResolveProtocolFamily(contracts.VendorGLM, "", "profile_unregistered_v1"); err == nil {
		t.Fatal("未登记档案必须拒绝")
	}
	if _, err := publicResolveProtocolFamily(contracts.VendorGPT, "", "profile_glm_coding_anthropic_v1"); err == nil {
		t.Fatal("跨 vendor 档案必须拒绝")
	}
	if _, err := publicResolveProtocolFamily(contracts.VendorGPT, contracts.ProtocolFamilyAnthropic, ""); err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("vendor × chat 域不允许的协议族必须拒绝: %v", err)
	}
	if _, err := publicResolveProtocolFamily("mystery", "", ""); err == nil {
		t.Fatal("未注册 vendor 必须拒绝")
	}
}

// publicDerivedProtocolProfiles 由 registry 派生公开 basic tab 的协议档案：
// 每个协议族一条，身份字段与登记表一致，不再有账户类型维度。
func TestPublicDerivedProtocolProfilesUseRegistry(t *testing.T) {
	profiles := publicDerivedProtocolProfiles(contracts.VendorGLM)
	if len(profiles) == 0 {
		t.Fatal("GLM 应派生协议档案")
	}
	foundAnthropic := false
	for _, profile := range profiles {
		if profile.ID == "" || profile.ProtocolFamily == "" {
			t.Fatalf("派生档案缺身份字段: %+v", profile)
		}
		if profile.ProtocolFamily == contracts.ProtocolFamilyAnthropic {
			foundAnthropic = true
			if profile.ID != "profile_glm_coding_anthropic_v1" {
				t.Fatalf("anthropic 档案 ID=%q", profile.ID)
			}
			if profile.ProtocolCode != "anthropic" || profile.ProtocolVersion != "v1" {
				t.Fatalf("anthropic 协议标识=%q/%q", profile.ProtocolCode, profile.ProtocolVersion)
			}
			if profile.BaseURL != contracts.PresetDefaultBaseURL(contracts.PresetGLMCodingAnthropicV1) {
				t.Fatalf("anthropic 缺省 baseUrl=%q", profile.BaseURL)
			}
		}
	}
	if !foundAnthropic {
		t.Fatalf("GLM 派生档案缺少 anthropic 协议族: %+v", profiles)
	}
	if profiles := publicDerivedProtocolProfiles("mystery"); profiles != nil {
		t.Fatalf("未注册 vendor 不应派生档案: %+v", profiles)
	}
}
