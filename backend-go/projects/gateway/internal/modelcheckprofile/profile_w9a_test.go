package modelcheckprofile

import (
	"reflect"
	"testing"
)

// TestW9AFrozenCatalogShape freezes the structural contract of the catalog:
// every entry is fully populated, DefaultModel is a member of Models and
// (profile ID, protocol) pairs are unique across the whole catalog. 同一档案
// ID 可出现多行（xAI 的 Chat Completions / Responses 共用
// profile_xai_openai_v1），按协议区分由 FindForEndpointMode 选定。
func TestW9AFrozenCatalogShape(t *testing.T) {
	profiles := Profiles()
	if len(profiles) != 14 {
		t.Fatalf("catalog size = %d, want 14（10 个厂商档 + 4 个通用中转协议行）", len(profiles))
	}
	seenProfileIDs := map[string]bool{}
	for _, p := range profiles {
		if p.ID == "" || p.ProtocolLabel == "" || p.ProviderCode == "" {
			t.Fatalf("catalog entry has empty identity fields: %+v", p)
		}
		if p.AllowAnyModel {
			// 通用中转档：模型由账户声明，目录不设白名单。
			if len(p.Models) != 0 || p.DefaultModel != "" {
				t.Fatalf("AllowAnyModel entry %s must not carry catalog models: %+v", p.ID, p)
			}
		} else {
			if p.DefaultModel == "" {
				t.Fatalf("catalog entry has empty DefaultModel: %+v", p)
			}
			if len(p.Models) == 0 {
				t.Fatalf("catalog entry %s has no models", p.ID)
			}
		}
		if len(p.ProviderProtocolProfileIDs) == 0 {
			t.Fatalf("catalog entry %s has no provider profile ids", p.ID)
		}
		if !p.AllowAnyModel {
			found := false
			for _, m := range p.Models {
				if m == p.DefaultModel {
					found = true
				}
			}
			if !found {
				t.Fatalf("DefaultModel %q not in Models for %s", p.DefaultModel, p.ID)
			}
		}
		for _, id := range p.ProviderProtocolProfileIDs {
			key := id + "\x00" + string(p.Protocol)
			if seenProfileIDs[key] {
				t.Fatalf("provider profile id %s duplicated for protocol %s", id, p.Protocol)
			}
			seenProfileIDs[key] = true
		}
		switch p.Protocol {
		case ProtocolOpenAIResponses, ProtocolOpenAIChat, ProtocolAnthropic, ProtocolGeminiNative:
		default:
			t.Fatalf("unknown protocol %q in catalog", p.Protocol)
		}
	}
	if DefaultModel != "gpt-5.6-sol" || DefaultProfile != "quick" || DistributionSampleCount != 5 {
		t.Fatalf("frozen constants drifted: %q %q %d", DefaultModel, DefaultProfile, DistributionSampleCount)
	}
	if ProbeSetVersion != "multi-provider-model-check-v6-universal-sampling" || QuickProbeSetVersion != "multi-provider-model-check-quick-v4-identity" {
		t.Fatalf("probe set versions drifted: %q %q", ProbeSetVersion, QuickProbeSetVersion)
	}
}

// TestW9AProfilesReturnsDeepCopies verifies callers cannot mutate the shared
// catalog through the returned slice.
func TestW9AProfilesReturnsDeepCopies(t *testing.T) {
	first := Profiles()
	first[0].Models[0] = "mutated"
	first[0].ProviderProtocolProfileIDs[0] = "mutated-id"
	second := Profiles()
	if second[0].Models[0] == "mutated" {
		t.Fatal("Profiles() leaked mutable Models slice")
	}
	if second[0].ProviderProtocolProfileIDs[0] == "mutated-id" {
		t.Fatal("Profiles() leaked mutable ProviderProtocolProfileIDs slice")
	}
	if !reflect.DeepEqual(Profiles(), Profiles()) {
		t.Fatal("Profiles() output not deterministic")
	}
}

func TestW9ANormalizeToken(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  GPT ", "gpt"},
		{"OpenAI_Responses", "openai_responses"},
		{"", ""},
		{"\tMixed CASE\n", "mixed case"},
	}
	for _, c := range cases {
		if got := NormalizeToken(c.in); got != c.want {
			t.Fatalf("NormalizeToken(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestW9AFind(t *testing.T) {
	p, ok := Find("GPT", "PROFILE_GPT_OPENAI_V1")
	if !ok || p.ProviderCode != "gpt" || p.Protocol != ProtocolOpenAIResponses {
		t.Fatalf("Find case-insensitive hit failed: %+v ok=%v", p, ok)
	}
	if _, ok := Find("OpenAI", "profile_openai_openai_v1"); ok {
		t.Fatal("retired openai-compatible provider profile must miss")
	}
	if p, ok := Find("nope", "profile_gpt_openai_v1"); ok || p.ID != "" {
		t.Fatalf("unknown provider must miss, got %+v ok=%v", p, ok)
	}
	if p, ok := Find("gpt", "unknown-profile"); ok || p.ID != "" {
		t.Fatalf("unknown profile id must miss, got %+v ok=%v", p, ok)
	}
}

func TestW9AFindForModel(t *testing.T) {
	if p, ok := FindForModel("gpt", "profile_gpt_openai_v1", "gpt-5.6-terra"); !ok || p.DefaultModel != "gpt-5.6-sol" {
		t.Fatalf("FindForModel known model failed: %+v ok=%v", p, ok)
	}
	if _, ok := FindForModel("gpt", "profile_gpt_openai_v1", "not-a-model"); ok {
		t.Fatal("model outside profile must miss")
	}
	if _, ok := FindForModel("gpt", "unknown", "gpt-5.6-sol"); ok {
		t.Fatal("unknown profile must miss")
	}
}

func TestW9AFindForEndpointMode(t *testing.T) {
	// xAI 同一档案 ID 按健康检查形态分行：chat / responses 各自命中。
	chat, ok := FindForEndpointMode("xai", "profile_xai_openai_v1", EndpointModeChatSSE)
	if !ok || chat.Protocol != ProtocolOpenAIChat || chat.ProviderCode != "xai" {
		t.Fatalf("xai chat_sse must resolve Chat profile: %+v ok=%v", chat, ok)
	}
	responses, ok := FindForEndpointMode("xai", "profile_xai_openai_v1", EndpointModeResponsesJSON)
	if !ok || responses.Protocol != ProtocolOpenAIResponses || responses.ProviderCode != "xai" {
		t.Fatalf("xai responses_json must resolve Responses profile: %+v ok=%v", responses, ok)
	}
	if len(chat.Models) == 0 || len(responses.Models) == 0 || chat.DefaultModel != "grok-4.7" || responses.DefaultModel != "grok-4.7" {
		t.Fatalf("xai profiles must carry catalog models: chat=%+v responses=%+v", chat, responses)
	}
	// 单一协议档案仍按形态命中；跨协议形态未分行时 miss（调用方决定回退）。
	if p, ok := FindForEndpointMode("deepseek", "profile_deepseek_openai_v1", EndpointModeChatJSON); !ok || p.Protocol != ProtocolOpenAIChat {
		t.Fatalf("deepseek chat must hit: %+v ok=%v", p, ok)
	}
	if _, ok := FindForEndpointMode("deepseek", "profile_deepseek_openai_v1", EndpointModeResponsesJSON); ok {
		t.Fatal("deepseek responses mode has no catalog row and must miss")
	}
	if _, ok := FindForEndpointMode("xai", "profile_xai_openai_v1", "images_json"); ok {
		t.Fatal("non-checkable mode must miss")
	}
}

func TestW9AFindForModelGenericsAcceptAnyModel(t *testing.T) {
	// 通用中转档不设模型白名单：任意非空模型都命中，空模型 fail closed。
	for _, mode := range []struct {
		mode     string
		protocol Protocol
	}{
		{EndpointModeChatJSON, ProtocolOpenAIChat},
		{EndpointModeResponsesJSON, ProtocolOpenAIResponses},
	} {
		profile, ok := FindForEndpointMode("generic", "profile_generic_openai_v1", mode.mode)
		if !ok || profile.Protocol != mode.protocol || !profile.AllowAnyModel {
			t.Fatalf("generic openai %s = %+v ok=%v", mode.mode, profile, ok)
		}
		if _, ok := FindForModel("generic", "profile_generic_openai_v1", "any-upstream-model"); !ok {
			t.Fatalf("generic openai must accept any non-empty model")
		}
	}
	if _, ok := FindForModel("generic", "profile_generic_openai_v1", "  "); ok {
		t.Fatal("generic openai must reject empty model")
	}
	anthropic, ok := FindForEndpointMode("generic", "profile_generic_anthropic_v1", EndpointModeMessagesJSON)
	if !ok || anthropic.Protocol != ProtocolAnthropic {
		t.Fatalf("generic anthropic messages = %+v ok=%v", anthropic, ok)
	}
	gemini, ok := FindForEndpointMode("generic", "profile_generic_gemini_v1beta", EndpointModeGenerateContentJSON)
	if !ok || gemini.Protocol != ProtocolGeminiNative {
		t.Fatalf("generic gemini generate_content = %+v ok=%v", gemini, ok)
	}
}

func TestW9ASupportedModels(t *testing.T) {
	models := SupportedModels()
	if len(models) == 0 {
		t.Fatal("SupportedModels empty")
	}
	seen := map[string]bool{}
	for _, m := range models {
		if m == "" {
			t.Fatal("empty model in SupportedModels")
		}
		if seen[m] {
			t.Fatalf("model %s duplicated despite dedup", m)
		}
		seen[m] = true
	}
	if !seen[DefaultModel] {
		t.Fatalf("default model %s missing from SupportedModels", DefaultModel)
	}
}

func TestW9ASourceEndpointFamilies(t *testing.T) {
	cases := []struct {
		protocol Protocol
		want     []EndpointFamily
	}{
		{ProtocolOpenAIResponses, []EndpointFamily{EndpointResponses}},
		{ProtocolOpenAIChat, []EndpointFamily{EndpointChatCompletions}},
		{ProtocolAnthropic, []EndpointFamily{EndpointMessages}},
		{ProtocolGeminiNative, []EndpointFamily{EndpointGenerateContent, EndpointStreamGenerate}},
		{Protocol("bogus"), nil},
	}
	for _, c := range cases {
		got := SourceEndpointFamilies(ProtocolProfile{Protocol: c.protocol})
		if !reflect.DeepEqual(got, c.want) {
			t.Fatalf("SourceEndpointFamilies(%s) = %v, want %v", c.protocol, got, c.want)
		}
	}
}

func TestW9AEndpointModeForProtocol(t *testing.T) {
	cases := []struct {
		protocol Protocol
		stream   bool
		want     string
	}{
		{ProtocolOpenAIResponses, false, EndpointModeResponsesJSON},
		{ProtocolOpenAIResponses, true, EndpointModeResponsesSSE},
		{ProtocolOpenAIChat, false, EndpointModeChatJSON},
		{ProtocolOpenAIChat, true, EndpointModeChatSSE},
		{ProtocolAnthropic, false, EndpointModeMessagesJSON},
		{ProtocolAnthropic, true, EndpointModeMessagesSSE},
		{ProtocolGeminiNative, false, EndpointModeGenerateContentJSON},
		{ProtocolGeminiNative, true, EndpointModeGenerateContentSSE},
		{Protocol("bogus"), false, ""},
		{Protocol("bogus"), true, ""},
	}
	for _, c := range cases {
		got := EndpointModeForProtocol(c.protocol, c.stream)
		if got != c.want {
			t.Fatalf("EndpointModeForProtocol(%s, %v) = %q, want %q", c.protocol, c.stream, got, c.want)
		}
	}
}

func TestW9AProtocolForEndpointMode(t *testing.T) {
	cases := []struct {
		mode   string
		want   Protocol
		wantOK bool
	}{
		{EndpointModeResponsesJSON, ProtocolOpenAIResponses, true},
		{EndpointModeResponsesSSE, ProtocolOpenAIResponses, true},
		{EndpointModeChatJSON, ProtocolOpenAIChat, true},
		{EndpointModeChatSSE, ProtocolOpenAIChat, true},
		{EndpointModeMessagesJSON, ProtocolAnthropic, true},
		{EndpointModeMessagesSSE, ProtocolAnthropic, true},
		{EndpointModeGenerateContentJSON, ProtocolGeminiNative, true},
		{EndpointModeGenerateContentSSE, ProtocolGeminiNative, true},
		{" images_json ", "", false},
		{"", "", false},
		{"bogus", "", false},
	}
	for _, c := range cases {
		got, ok := ProtocolForEndpointMode(c.mode)
		if ok != c.wantOK || got != c.want {
			t.Fatalf("ProtocolForEndpointMode(%q) = (%q, %v), want (%q, %v)", c.mode, got, ok, c.want, c.wantOK)
		}
	}
}

func TestW9AEndpointModeIsStreaming(t *testing.T) {
	streaming := []string{EndpointModeResponsesSSE, EndpointModeChatSSE, EndpointModeMessagesSSE, EndpointModeGenerateContentSSE}
	for _, mode := range streaming {
		if !EndpointModeIsStreaming(mode) {
			t.Fatalf("mode %q should be streaming", mode)
		}
	}
	nonStreaming := []string{EndpointModeResponsesJSON, EndpointModeChatJSON, EndpointModeMessagesJSON, EndpointModeGenerateContentJSON, "bogus", ""}
	for _, mode := range nonStreaming {
		if EndpointModeIsStreaming(mode) {
			t.Fatalf("mode %q should not be streaming", mode)
		}
	}
}

func TestW9AEndpointModeMatchesProtocol(t *testing.T) {
	if !EndpointModeMatchesProtocol(ProtocolOpenAIResponses, EndpointModeResponsesSSE) {
		t.Fatal("matching mode should resolve to its protocol")
	}
	if EndpointModeMatchesProtocol(ProtocolAnthropic, EndpointModeResponsesSSE) {
		t.Fatal("mismatched mode should not match protocol")
	}
	if EndpointModeMatchesProtocol(ProtocolOpenAIChat, "bogus-mode") {
		t.Fatal("unknown mode should never match")
	}
}
