package exactkeyprobe

// Kimi（moonshot）接入批：J1 真实模型探针必须支持两个对话档案——
// profile_moonshot_openai_v1（chat 对 + responses 对）与
// profile_moonshot_anthropic_v1（Messages 两值）。共享 preset 表同时承担
// 账户投影的 profile 派生（Anthropic 面 Bearer 认证依赖该派生），因此两个
// preset 必须落在 ConnectionPresetProfileID 的 target 集内。
import "testing"

func TestDirectProbeSupportsMoonshotProfiles(t *testing.T) {
	openAIModes := []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	for _, mode := range openAIModes {
		if !isSupportedDirectProfile("profile_moonshot_openai_v1", "moonshot", mode) {
			t.Fatalf("moonshot openai profile 必须支持 %q", mode)
		}
	}
	for _, mode := range []string{"images_json", "audio_speech", "video_create", "embeddings_json", "rerank_json"} {
		if isSupportedDirectProfile("profile_moonshot_openai_v1", "moonshot", mode) {
			t.Fatalf("moonshot openai profile 不得支持非对话模式 %q", mode)
		}
	}
	for _, mode := range []string{"messages_json", "messages_sse"} {
		if !isSupportedDirectProfile("profile_moonshot_anthropic_v1", "moonshot", mode) {
			t.Fatalf("moonshot anthropic profile 必须支持 %q", mode)
		}
	}
	if isSupportedDirectProfile("profile_moonshot_anthropic_v1", "moonshot", "message_token_counting") {
		t.Fatal("moonshot anthropic profile 不得支持 message_token_counting")
	}
	// 厂商错配不命中（派生 profile 与 vendor_code 必须同为 moonshot）。
	if isSupportedDirectProfile("profile_moonshot_openai_v1", "gpt", "chat_json") {
		t.Fatal("moonshot profile 配 gpt provider 必须不支持")
	}
}

func TestDirectProbeMoonshotPresetProfiles(t *testing.T) {
	cases := map[string]string{
		"moonshot_openai_v1":    "profile_moonshot_openai_v1",
		"moonshot_anthropic_v1": "profile_moonshot_anthropic_v1",
	}
	for preset, wantProfile := range cases {
		profile, ok := ConnectionPresetProfileID(preset)
		if !ok || profile != wantProfile {
			t.Fatalf("preset %q → profile = %q/%v, want %q", preset, profile, ok, wantProfile)
		}
		reverse, ok := ConnectionPresetForProfileID(wantProfile)
		if !ok || reverse != preset {
			t.Fatalf("profile %q → preset = %q/%v, want %q", wantProfile, reverse, ok, preset)
		}
	}
	if protocol, version, ok := directProfileProtocolMetadataFor("profile_moonshot_openai_v1"); !ok || protocol != "openai" || version != "v1" {
		t.Fatalf("moonshot openai 协议元数据 = %q/%q/%v", protocol, version, ok)
	}
	if protocol, version, ok := directProfileProtocolMetadataFor("profile_moonshot_anthropic_v1"); !ok || protocol != "anthropic" || version != "v1" {
		t.Fatalf("moonshot anthropic 协议元数据 = %q/%q/%v", protocol, version, ok)
	}
}
