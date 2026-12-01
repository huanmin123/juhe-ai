package accountscore

// endpointmodes_test.go 钉住 images_json 能力修复的词表契约：images_json 是
// openai 族的合法模式（图文问答 generate_image 工具回环 /v1/images 依赖它），
// 但默认集仍只有四个 chat/responses 模式（images_json 只能显式开启）。

import (
	"reflect"
	"testing"
)

func TestOpenAIEndpointModeValuesIncludeImages(t *testing.T) {
	if !IsOpenAIEndpointMode("images_json") {
		t.Fatal("images_json 应是 openai 族合法上游接口能力")
	}
	// M1 同步音频：audio_speech / audio_transcription_json 随 images_json
	// 同语义追加（可表达、opt-in、不进默认集）。
	// M2 同步视频：video_create / video_get / video_content / video_cancel
	// 四 token 同语义追加（候选过滤消费 video_create，其余为能力表达）。
	// M3f 长音频任务族：audio_job_create / audio_job_get / audio_job_content /
	// audio_job_cancel 四 token 同语义追加（候选过滤消费 audio_job_create，
	// /v1/audio/jobs 创建链，契约 §10.2）。
	// M5b realtime：realtime_session 同语义追加（GET /v1/realtime WS 升级
	// 请求的候选过滤消费面随 M5b2 WS 桥接 handler 生效，Realtime 设计 §6）。
	// 2026-11-20 协议补齐批：embeddings_json 同语义追加（POST /v1/embeddings
	// 候选过滤消费面，OpenAI Embeddings 规范面）。
	want := []string{"images_json", "chat_json", "chat_sse", "responses_json", "responses_sse", "audio_speech", "audio_transcription_json", "video_create", "video_get", "video_content", "video_cancel", "audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel", "realtime_session", "embeddings_json"}
	if len(OpenAIEndpointModeValues) != len(want) {
		t.Fatalf("openai 模式表长度不一致：%v", OpenAIEndpointModeValues)
	}
	for index, mode := range want {
		if OpenAIEndpointModeValues[index] != mode {
			t.Fatalf("openai 模式表顺序不一致（images_json 居首，镜像健康检查顺序）：%v", OpenAIEndpointModeValues)
		}
	}
}

func TestOpenAIDefaultEndpointModesExcludeImages(t *testing.T) {
	// gpt 与未知供应商回落：四值 chat/responses 默认集（2026-12-01 放宽批起
	// deepseek/glm 与 contracts 词表同源同落四值；moonshot 四值由
	// TestMoonshotEndpointModeDefaults 钉住）。
	for _, input := range []ModeDefaultContext{
		{ProviderCode: GptVendorCode},
		{ProviderCode: DeepSeekProviderCode},
		{ProviderCode: GlmProviderCode},
		{}, // 未知供应商回落分支。
	} {
		defaults := DefaultOpenAIEndpointModes(input)
		if len(defaults) != 4 {
			t.Fatalf("新账户默认集应保持四个 chat/responses 模式：%v", defaults)
		}
		for _, mode := range defaults {
			if mode == "images_json" {
				t.Fatalf("默认集不得包含 images_json（只能显式开启）：%v", defaults)
			}
		}
	}
	// xai/gemini 维持 chat 对：xai 无官方 Responses 证据（T266 出海复核），
	// gemini responses 属 gpt 兼容面（2026-11-30 收窄口径不变）。
	for _, input := range []ModeDefaultContext{
		{ProviderCode: XaiProviderCode},
		{ProviderCode: GeminiProviderCode},
	} {
		if defaults := DefaultOpenAIEndpointModes(input); !reflect.DeepEqual(defaults, OpenAIChatEndpointModes) {
			t.Fatalf("收窄厂商默认集应恰为 chat 对：%v -> %v", input.ProviderCode, defaults)
		}
	}
}

// TestMoonshotEndpointModeDefaults 钉住 Kimi（moonshot）两个协议面的默认集
// （2026-11-30 接入批）：OpenAI 面只有 chat/responses 两对四值（不提供
// images/audio/video/embedding 面，词表不得外溢）；Anthropic 面 pin 到
// Messages 两值（不含 message_token_counting），通用 anthropic 档案不受影响。
func TestMoonshotEndpointModeDefaults(t *testing.T) {
	wantOpenAI := []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	if !reflect.DeepEqual(MoonshotOpenAIEndpointModeValues, wantOpenAI) {
		t.Fatalf("moonshot OpenAI 词表 = %v, want %v", MoonshotOpenAIEndpointModeValues, wantOpenAI)
	}
	if got := DefaultOpenAIEndpointModes(ModeDefaultContext{ProviderCode: MoonshotProviderCode}); !reflect.DeepEqual(got, wantOpenAI) {
		t.Fatalf("moonshot OpenAI 默认集 = %v, want %v", got, wantOpenAI)
	}
	wantAnthropic := []string{"messages_json", "messages_sse"}
	if got := DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: MoonshotAnthropicV1ProfileID}); !reflect.DeepEqual(got, wantAnthropic) {
		t.Fatalf("moonshot Anthropic 默认集 = %v, want %v", got, wantAnthropic)
	}
	// pin 不外溢：通用 anthropic 档案仍保留 message_token_counting（真实
	// registry ProfileID 为 profile_anthropic_anthropic_v1；2026-12-01 复审
	// P2-8 修正——旧字面量 profile_anthropic_v1 不存在，靠 unknown profile
	// 落默认分支碰巧通过，不构成覆盖）。
	if got := DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: "profile_anthropic_anthropic_v1"}); !reflect.DeepEqual(got, []string{"messages_json", "messages_sse", "message_token_counting"}) {
		t.Fatalf("通用 anthropic 默认集 = %v, want 三值", got)
	}
}
