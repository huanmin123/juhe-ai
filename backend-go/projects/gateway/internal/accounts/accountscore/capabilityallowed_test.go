package accountscore

// M2 允许集计算纯函数测试（计划 §服务端统一校验 + §域 × 供应商合法矩阵）：
// AllowedEndpointModes 的显式矩阵门 × 域 lane 集 × 写侧词表叠加（矩阵标
// 「—」的格一律拒绝，2026-10-12 主代理裁决定案）、DefaultEndpointModesForDomain
// 的按域默认集、按域健康检查默认落值。OAuth 退场与账户类型维度删除后，写侧
// 上下文只由 (providerCode, preset) 决定，账户类型不再参与允许集/默认集。

import (
	"reflect"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

func TestAllowedEndpointModesIntersectsWithWriteVocabulary(t *testing.T) {
	cases := []struct {
		name         string
		domain       string
		providerCode string
		preset       string
		want         []string
	}{
		// 矩阵标「—」的格与矩阵外组合一律拒绝（矩阵门 × 词表求交叠加）。
		{name: "anthropic+video 空", domain: "video", providerCode: "anthropic", preset: contracts.PresetAnthropicV1, want: []string{}},
		{name: "glm+image 空", domain: "image", providerCode: "glm", preset: contracts.PresetGLMGeneralOpenAIV1, want: []string{}},
		// volcengine+image 2026-10-17 随矩阵开通（ark /api/v3/images/generations
		// 实测取证）：允许集 = 图像域 lane 集 × 词表 = images_json 单值。
		{name: "volcengine+image 开通", domain: "image", providerCode: "volcengine", preset: contracts.PresetVolcengineArk, want: []string{"images_json"}},
		// 2026-12-01 放宽批：矩阵 minimax chat 格开通，但媒体 preset 词表无
		// 对话值，交集仍为空；对话能力由 minimax_openai_v1/minimax_anthropic_v1
		// 档案承接（下方 2026-12-01 区块）。
		{name: "minimax media+chat 词表空", domain: "chat", providerCode: "minimax", preset: contracts.PresetMiniMaxMedia, want: []string{}},
		// 2026-12-01 官方文档放宽批新档案：
		{name: "minimax openai chat 四值", domain: "chat", providerCode: "minimax", preset: contracts.PresetMiniMaxOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "minimax anthropic chat 三值", domain: "chat", providerCode: "minimax", preset: contracts.PresetMiniMaxAnthropicV1,
			want: []string{"messages_json", "messages_sse", "message_token_counting"}},
		{name: "anthropic openai chat 对（官方兼容层仅 core chat）", domain: "chat", providerCode: "anthropic", preset: contracts.PresetAnthropicOpenAIV1,
			want: []string{"chat_json", "chat_sse"}},
		{name: "qwen anthropic chat 两值（无 count_tokens 证据）", domain: "chat", providerCode: "qwen", preset: contracts.PresetQwenAnthropicV1,
			want: []string{"messages_json", "messages_sse"}},
		{name: "volcengine anthropic chat 三值", domain: "chat", providerCode: "volcengine", preset: contracts.PresetVolcengineAnthropicV1,
			want: []string{"messages_json", "messages_sse", "message_token_counting"}},
		{name: "minimax openai video 矩阵拒绝", domain: "video", providerCode: "minimax", preset: contracts.PresetMiniMaxOpenAIV1, want: []string{}},
		{name: "anthropic openai video 矩阵拒绝", domain: "video", providerCode: "anthropic", preset: contracts.PresetAnthropicOpenAIV1, want: []string{}},
		{name: "gemini native+image 空", domain: "image", providerCode: "gemini", preset: contracts.PresetGeminiNativeV1Beta, want: []string{}},
		{name: "deepseek openai+video 矩阵拒绝", domain: "video", providerCode: "deepseek", preset: contracts.PresetDeepSeekOpenAIV1, want: []string{}},
		{name: "deepseek openai+audio 矩阵拒绝", domain: "audio", providerCode: "deepseek", preset: contracts.PresetDeepSeekOpenAIV1, want: []string{}},
		{name: "deepseek openai+image 矩阵拒绝", domain: "image", providerCode: "deepseek", preset: contracts.PresetDeepSeekOpenAIV1, want: []string{}},
		{name: "xai+audio 矩阵拒绝", domain: "audio", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1, want: []string{}},
		{name: "xai+image 矩阵开通（2026-10-31 实测出图）", domain: "image", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1, want: []string{"images_json"}},
		{name: "gemini openai-chat+video 矩阵拒绝", domain: "video", providerCode: "gemini", preset: contracts.PresetGeminiOpenAIChatV1Beta, want: []string{}},
		{name: "gemini openai-chat+audio 矩阵拒绝", domain: "audio", providerCode: "gemini", preset: contracts.PresetGeminiOpenAIChatV1Beta, want: []string{}},
		{name: "gemini openai-chat+image 矩阵拒绝", domain: "image", providerCode: "gemini", preset: contracts.PresetGeminiOpenAIChatV1Beta, want: []string{}},
		{name: "glm-coding-anthropic+video 矩阵拒绝", domain: "video", providerCode: "glm", preset: contracts.PresetGLMCodingAnthropicV1, want: []string{}},
		{name: "glm-coding-anthropic+audio 矩阵拒绝", domain: "audio", providerCode: "glm", preset: contracts.PresetGLMCodingAnthropicV1, want: []string{}},
		{name: "未知域空", domain: "bogus", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1, want: []string{}},
		{name: "未注册上下文空", domain: "chat", providerCode: "unknown", preset: "preset_unknown", want: []string{}},

		// 词表交集为空的矩阵外组合（矩阵内行 + 词表收窄）。
		{name: "qwen audio 无 audio_speech", domain: "audio", providerCode: "qwen", preset: contracts.PresetQwenDashScope, want: []string{"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel"}},

		// 矩阵内组合。v2 向量/重排拆分（2026-11-21 定案）：chat 域允许集 =
		// 13 值锚集 ∩ 词表（openai 族 gpt/xai 为 chat×2+responses×2；2026-11-30
		// 协议面批 deepseek 曾收窄为 chat 对，2026-12-01 放宽批回四值；
		// embeddings_json/rerank_json 移入独立两域）；images_json /
		// audio_transcription_json / realtime_session 移出对话域。
		{name: "gpt chat 恰为对话两对（v2 移出 embeddings）", domain: "chat", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "gpt embedding 单值（v2 矩阵开通）", domain: "embedding", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1,
			want: []string{"embeddings_json"}},
		{name: "gpt rerank 矩阵拒绝（rerank 全平台仅 qwen）", domain: "rerank", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1,
			want: []string{}},
		{name: "gpt audio 含 v8-A 新移入两项", domain: "audio", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1,
			want: []string{"audio_speech", "audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel", "audio_transcription_json", "realtime_session"}},
		{name: "gpt video 四值组", domain: "video", providerCode: "gpt", preset: contracts.PresetGPTOpenAIV1,
			want: []string{"video_create", "video_get", "video_content", "video_cancel"}},
		{name: "anthropic chat", domain: "chat", providerCode: "anthropic", preset: contracts.PresetAnthropicV1,
			want: []string{"messages_json", "messages_sse", "message_token_counting"}},
		{name: "anthropic embedding 矩阵拒绝", domain: "embedding", providerCode: "anthropic", preset: contracts.PresetAnthropicV1,
			want: []string{}},
		{name: "deepseek openai chat 矩阵内（2026-12-01 放宽批回四值）", domain: "chat", providerCode: "deepseek", preset: contracts.PresetDeepSeekOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "xai video 矩阵内", domain: "video", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1,
			want: []string{"video_create", "video_get", "video_content", "video_cancel"}},
		{name: "xai chat 矩阵内（2026-12-01 后补取证含 responses 对）", domain: "chat", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "xai embedding 矩阵拒绝", domain: "embedding", providerCode: "xai", preset: contracts.PresetXAIOpenAIV1,
			want: []string{}},
		{name: "gemini openai-chat chat 矩阵内（仅 Chat 对，向量走 native embed_content）", domain: "chat", providerCode: "gemini", preset: contracts.PresetGeminiOpenAIChatV1Beta,
			want: []string{"chat_json", "chat_sse"}},
		{name: "qwen chat 四值（2026-12-01 放宽批含 responses 对）", domain: "chat", providerCode: "qwen", preset: contracts.PresetQwenDashScope,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "qwen embedding 单值", domain: "embedding", providerCode: "qwen", preset: contracts.PresetQwenDashScope,
			want: []string{"embeddings_json"}},
		{name: "qwen rerank 单值（全平台唯一 rerank 行）", domain: "rerank", providerCode: "qwen", preset: contracts.PresetQwenDashScope,
			want: []string{"rerank_json"}},
		{name: "glm chat 四值（2026-12-01 放宽批含 responses 对）", domain: "chat", providerCode: "glm", preset: contracts.PresetGLMGeneralOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "glm video", domain: "video", providerCode: "glm", preset: contracts.PresetGLMGeneralOpenAIV1,
			want: []string{"video_create", "video_get", "video_content", "video_cancel"}},
		{name: "glm audio 含 STT 透传（v8-A 归音频域）", domain: "audio", providerCode: "glm", preset: contracts.PresetGLMGeneralOpenAIV1,
			want: []string{"audio_speech", "audio_transcription_json"}},
		{name: "glm-coding-anthropic chat", domain: "chat", providerCode: "glm", preset: contracts.PresetGLMCodingAnthropicV1,
			want: []string{"messages_json", "messages_sse"}},
		{name: "gemini native video", domain: "video", providerCode: "gemini", preset: contracts.PresetGeminiNativeV1Beta,
			want: []string{"video_create", "video_get", "video_content", "video_cancel"}},
		{name: "gemini native audio_speech", domain: "audio", providerCode: "gemini", preset: contracts.PresetGeminiNativeV1Beta,
			want: []string{"audio_speech"}},
		{name: "volcengine chat 四值（2026-12-01 放宽批含 responses 对）", domain: "chat", providerCode: "volcengine", preset: contracts.PresetVolcengineArk,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "minimax video 矩阵内", domain: "video", providerCode: "minimax", preset: contracts.PresetMiniMaxMedia,
			want: []string{"video_create", "video_get", "video_content", "video_cancel"}},
		{name: "minimax audio 矩阵内", domain: "audio", providerCode: "minimax", preset: contracts.PresetMiniMaxMedia,
			want: []string{"audio_speech"}},
		// §555 终态：legacy hybrid token 不再是供应商维度——矩阵无该行，任何
		// 域的允许集为空（与「未注册上下文」同类，B4④ 残留门拆除）。
		{name: "hybrid token 未注册上下文空（audio）", domain: "audio", providerCode: "hybrid", preset: "",
			want: []string{}},
		{name: "hybrid token 未注册上下文空（chat）", domain: "chat", providerCode: "hybrid", preset: "",
			want: []string{}},

		// Kimi（moonshot）接入批（2026-11-30）：两个协议面共用只有对话域的
		// 矩阵行——OpenAI 面允许集 = chat/responses 两对四值，Anthropic 面 =
		// Messages 两值；五域在矩阵门直接拒绝（空集）。
		{name: "moonshot openai chat 四值", domain: "chat", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}},
		{name: "moonshot anthropic chat 两值", domain: "chat", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{"messages_json", "messages_sse"}},
		{name: "moonshot openai video 矩阵拒绝", domain: "video", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{}},
		{name: "moonshot openai audio 矩阵拒绝", domain: "audio", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{}},
		{name: "moonshot openai image 矩阵拒绝", domain: "image", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{}},
		{name: "moonshot openai embedding 矩阵拒绝", domain: "embedding", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{}},
		{name: "moonshot openai rerank 矩阵拒绝", domain: "rerank", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotOpenAIV1,
			want: []string{}},
		{name: "moonshot anthropic video 矩阵拒绝", domain: "video", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{}},
		{name: "moonshot anthropic audio 矩阵拒绝", domain: "audio", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{}},
		{name: "moonshot anthropic image 矩阵拒绝", domain: "image", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{}},
		{name: "moonshot anthropic embedding 矩阵拒绝", domain: "embedding", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{}},
		{name: "moonshot anthropic rerank 矩阵拒绝", domain: "rerank", providerCode: MoonshotProviderCode, preset: contracts.PresetMoonshotAnthropicV1,
			want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AllowedEndpointModes(tc.domain, tc.providerCode, tc.preset)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("AllowedEndpointModes(%s,%s,%s) = %v, want %v", tc.domain, tc.providerCode, tc.preset, got, tc.want)
			}
		})
	}
}

func TestDefaultEndpointModesForDomain(t *testing.T) {
	if got := DefaultEndpointModesForDomain("video", "volcengine", contracts.PresetVolcengineArk); !reflect.DeepEqual(got, []string{"video_create", "video_get", "video_content", "video_cancel"}) {
		t.Fatalf("volcengine video 默认集应为四值组：%v", got)
	}
	if got := DefaultEndpointModesForDomain("audio", "qwen", contracts.PresetQwenDashScope); !reflect.DeepEqual(got, []string{"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel"}) {
		t.Fatalf("qwen audio 默认集应为长音频四值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("audio", "volcengine", contracts.PresetVolcengineArk); !reflect.DeepEqual(got, []string{"audio_speech"}) {
		t.Fatalf("volcengine audio 默认集应为 audio_speech：%v", got)
	}
	// v8-A：音频域默认集维持现状语义，不含新移入的短转写/实时会话（默认集
	// 不收，显式勾选承担；gpt 词表含两项但默认集仍只落 audio_speech）。
	if got := DefaultEndpointModesForDomain("audio", "gpt", contracts.PresetGPTOpenAIV1); !reflect.DeepEqual(got, []string{"audio_speech"}) {
		t.Fatalf("gpt audio 默认集应为 audio_speech（v8-A 不收新移入两项）：%v", got)
	}
	if got := DefaultEndpointModesForDomain("image", "gpt", contracts.PresetGPTOpenAIV1); !reflect.DeepEqual(got, []string{"images_json"}) {
		t.Fatalf("gpt image 默认集应为 images_json：%v", got)
	}
	// volcengine image 默认集 2026-10-17 随矩阵开通：图像域 lane 集与词表求交
	// = images_json 单值（opt-in 词表成员经域 lane 求交成为域内默认，写侧缺省
	// 集 video_get 不变）。
	if got := DefaultEndpointModesForDomain("image", "volcengine", contracts.PresetVolcengineArk); !reflect.DeepEqual(got, []string{"images_json"}) {
		t.Fatalf("volcengine image 默认集应为 images_json（矩阵已开通图像域）：%v", got)
	}
	if got := DefaultEndpointModesForDomain("video", "deepseek", contracts.PresetDeepSeekOpenAIV1); len(got) != 0 {
		t.Fatalf("deepseek video 默认集应为空（矩阵拒绝该域）：%v", got)
	}
	// 2026-12-01 放宽批：矩阵 minimax chat 格开通，但媒体 preset 词表无对话
	// 值，chat 域缺省交集恒空；对话档案默认集见下方新用例。
	if got := DefaultEndpointModesForDomain("chat", "minimax", contracts.PresetMiniMaxMedia); len(got) != 0 {
		t.Fatalf("minimax 媒体档案 chat 默认集应为空（词表无对话值）：%v", got)
	}
	if got := DefaultEndpointModesForDomain("video", "gemini", contracts.PresetGeminiNativeV1Beta); len(got) != 4 {
		t.Fatalf("gemini native video 默认集应为四值组：%v", got)
	}
	if got := DefaultEndpointModesForDomain("bogus", "gpt", contracts.PresetGPTOpenAIV1); len(got) != 0 {
		t.Fatalf("非法域默认集应为空：%v", got)
	}
	// chat 域默认集（BUG-0323 根治口径）：缺省恒 ⊆ chat 域允许集；现行默认
	// 本就域内的供应商逐项不变（gpt 四值，与归一化路径的全量对照在门面测试
	// m2_capability_save_rules_test.go 钉住）；媒体优先供应商落词表内基础
	// 对话对。
	if got := DefaultEndpointModesForDomain("chat", "gpt", contracts.PresetGPTOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("gpt chat 默认集应与现行一致：%v", got)
	}
	// volcengine/qwen 现行缺省 video_get 与 chat lane 集交集为空 → 落词表内
	// 基础对话对（词表核对：Volcengine/QwenEndpointModeValues 均含 chat 对）。
	if got := DefaultEndpointModesForDomain("chat", "volcengine", contracts.PresetVolcengineArk); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("volcengine chat 默认集应落词表内基础对话对：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "qwen", contracts.PresetQwenDashScope); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("qwen chat 默认集应落词表内基础对话对：%v", got)
	}
	// 2026-12-01 放宽批：deepseek/glm 缺省回四值（与 contracts 词表同源）；
	// 新档案默认集按各自官方证据收敛——minimax 对话四值、anthropic OpenAI
	// 兼容层 chat 对、qwen anthropic 两值、volcengine/minimax anthropic 三值。
	if got := DefaultEndpointModesForDomain("chat", "deepseek", contracts.PresetDeepSeekOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("deepseek chat 默认集应为四值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "glm", contracts.PresetGLMGeneralOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("glm chat 默认集应为四值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "minimax", contracts.PresetMiniMaxOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("minimax 对话档案 chat 默认集应为四值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "anthropic", contracts.PresetAnthropicOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("anthropic OpenAI 兼容档案 chat 默认集应恰为 chat 对：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "qwen", contracts.PresetQwenAnthropicV1); !reflect.DeepEqual(got, []string{"messages_json", "messages_sse"}) {
		t.Fatalf("qwen anthropic 档案 chat 默认集应为 Messages 两值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "volcengine", contracts.PresetVolcengineAnthropicV1); !reflect.DeepEqual(got, []string{"messages_json", "messages_sse", "message_token_counting"}) {
		t.Fatalf("volcengine anthropic 档案 chat 默认集应为三值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", "minimax", contracts.PresetMiniMaxAnthropicV1); !reflect.DeepEqual(got, []string{"messages_json", "messages_sse", "message_token_counting"}) {
		t.Fatalf("minimax anthropic 档案 chat 默认集应为三值：%v", got)
	}
	// Kimi（moonshot）接入批：chat 域默认集按协议面取该 preset 的完整允许集
	//（OAuth 退场与协议单选批后调用方不再勾选 endpoint mode，连接行 modes 恒
	// 为 AllowedEndpointModes 全量）——OpenAI 面 chat 对 + Responses 对，
	// Anthropic 面 Messages 两值；五域默认集为空（矩阵拒绝），媒体域同样为空。
	if got := DefaultEndpointModesForDomain("chat", MoonshotProviderCode, contracts.PresetMoonshotOpenAIV1); !reflect.DeepEqual(got, []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}) {
		t.Fatalf("moonshot openai chat 默认集应为完整允许集：%v", got)
	}
	if got := DefaultEndpointModesForDomain("chat", MoonshotProviderCode, contracts.PresetMoonshotAnthropicV1); !reflect.DeepEqual(got, []string{"messages_json", "messages_sse"}) {
		t.Fatalf("moonshot anthropic chat 默认集应为 Messages 两值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("video", MoonshotProviderCode, contracts.PresetMoonshotOpenAIV1); len(got) != 0 {
		t.Fatalf("moonshot openai video 默认集应为空（矩阵拒绝该域）：%v", got)
	}
	if got := DefaultEndpointModesForDomain("embedding", MoonshotProviderCode, contracts.PresetMoonshotAnthropicV1); len(got) != 0 {
		t.Fatalf("moonshot anthropic embedding 默认集应为空（矩阵拒绝该域）：%v", got)
	}
	// v2 向量/重排拆分设计 §3：两域 lane 单值，默认集=域 lane ∩ 词表（新建
	// ⊆ 允许集，D6；chat 对不在两域 lane 内，落它会被越界门拒绝）。
	if got := DefaultEndpointModesForDomain("embedding", "gpt", contracts.PresetGPTOpenAIV1); !reflect.DeepEqual(got, []string{"embeddings_json"}) {
		t.Fatalf("gpt embedding 默认集应为 embeddings_json 单值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("embedding", "qwen", contracts.PresetQwenDashScope); !reflect.DeepEqual(got, []string{"embeddings_json"}) {
		t.Fatalf("qwen embedding 默认集应为 embeddings_json 单值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("rerank", "qwen", contracts.PresetQwenDashScope); !reflect.DeepEqual(got, []string{"rerank_json"}) {
		t.Fatalf("qwen rerank 默认集应为 rerank_json 单值：%v", got)
	}
	if got := DefaultEndpointModesForDomain("embedding", "anthropic", contracts.PresetAnthropicV1); len(got) != 0 {
		t.Fatalf("anthropic embedding 默认集应为空（矩阵拒绝该域）：%v", got)
	}
	// §555 终态：legacy hybrid token 的矩阵行已拆除（B4④），任何域的默认集
	// 为空（词表未注册），与「未注册上下文」同类。
	if got := DefaultEndpointModesForDomain("chat", "hybrid", ""); len(got) != 0 {
		t.Fatalf("hybrid token 默认集应为空（矩阵无该行）：%v", got)
	}
}

func TestDefaultHealthCheckEndpointModeForDomain(t *testing.T) {
	// 对话域流式优先（chat_sse）；向量/重排域各落单值 lane（拆分设计 §7）；
	// 未知/空域同落 chat_sse。
	cases := map[string]string{
		"chat":      "chat_sse",
		"image":     "images_json",
		"audio":     "audio_speech",
		"video":     "video_create",
		"embedding": "embeddings_json",
		"rerank":    "rerank_json",
		"bogus":     "chat_sse",
		"":          "chat_sse",
	}
	for domain, want := range cases {
		if got := DefaultHealthCheckEndpointModeForDomain(domain); got != want {
			t.Fatalf("DefaultHealthCheckEndpointModeForDomain(%q) = %q, want %q", domain, got, want)
		}
	}
}

func TestCredentialShadowModesFollowsProtocolFace(t *testing.T) {
	// revision 41 协议单选终态：凭据影子 == 所选协议完整能力集；多协议档案只
	// 保留所选协议，单协议档案保留附属能力；面为空（未迁移库 / 原始夹具行）
	// 沿用迁移前 preset 允许集，不清空影子。
	cases := []struct {
		name      string
		preset    string
		provider  string
		face      string
		want      []string
		wantEmpty bool
	}{
		{"gpt responses", contracts.PresetGPTOpenAIV1, contracts.VendorGPT, contracts.ProtocolFaceResponses, []string{"responses_json", "responses_sse"}, false},
		{"gpt chat", contracts.PresetGPTOpenAIV1, contracts.VendorGPT, contracts.ProtocolFaceChatCompletions, []string{"chat_json", "chat_sse"}, false},
		{"anthropic messages keeps token counting", contracts.PresetAnthropicV1, contracts.VendorAnthropic, contracts.ProtocolFaceMessages, []string{"message_token_counting", "messages_json", "messages_sse"}, false},
		{"gpt empty face falls back to allowed set", contracts.PresetGPTOpenAIV1, contracts.VendorGPT, "", []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}, false},
		{"unknown provider stays empty", contracts.PresetGPTOpenAIV1, "hybrid", contracts.ProtocolFaceResponses, nil, true},
	}
	for _, testCase := range cases {
		got := CredentialShadowModes("chat", testCase.provider, testCase.preset, testCase.face)
		if testCase.wantEmpty {
			if len(got) != 0 {
				t.Fatalf("%s: want empty, got %v", testCase.name, got)
			}
			continue
		}
		if !reflect.DeepEqual(got, testCase.want) {
			t.Fatalf("%s: CredentialShadowModes = %v, want %v", testCase.name, got, testCase.want)
		}
	}
}
