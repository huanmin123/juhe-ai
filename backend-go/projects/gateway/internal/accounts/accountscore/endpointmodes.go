package accountscore

// Endpoint-mode predicate layer (REFACTOR-0005 阶段 0 下沉): the port of
// backend/src/domain/provider-protocol.ts plus the openai/anthropic/gemini
// endpoint-mode families (openai-endpoint-modes.ts, anthropic-endpoint-modes.ts,
// gemini-endpoint-modes.ts). Only the shared predicate family, the mode value
// tables and the runtime default resolution sink here; the write-side
// normalization, the credential driver registry and the compatibility asserts
// stay in the accounts facade (they consume these symbols through the facade
// wrappers).

const (
	// GptVendorCode mirrors the gpt vendor token (provider-protocol.ts:4,
	// shared with the import-source slice).
	GptVendorCode = "gpt"
	// XaiProviderCode / DeepSeekProviderCode / GlmProviderCode /
	// GeminiProviderCode / AnthropicProviderCode mirror the vendor tokens.
	// MinimaxProviderCode / VolcengineProviderCode / QwenProviderCode 是 M3
	// 媒体新增供应商 token（媒体设计 §9/契约 §8/§9/§10，仅媒体能力——不参与
	// DefaultOpenAIEndpointModes 的 chat 默认分支）。
	XaiProviderCode        = "xai"
	DeepSeekProviderCode   = "deepseek"
	GlmProviderCode        = "glm"
	GeminiProviderCode     = "gemini"
	AnthropicProviderCode  = "anthropic"
	MinimaxProviderCode    = "minimax"
	VolcengineProviderCode = "volcengine"
	QwenProviderCode       = "qwen"
	// MoonshotProviderCode 是 Kimi（moonshot）vendor token（2026-11-30 第十家
	// 真实厂商接入批）：OpenAI 面 Chat + Responses、Anthropic Messages 面；
	// 不提供图像/音频/视频/向量/重排能力。
	MoonshotProviderCode = "moonshot"
	// Protocol code/version pairs mirror provider-protocol.ts:1-2 and the
	// anthropic/gemini protocol constants.
	OpenAIProtocolCode       = "openai"
	OpenAIProtocolVersion    = "v1"
	AnthropicProtocolCode    = "anthropic"
	AnthropicProtocolVersion = "v1"
	GeminiProtocolCode       = "gemini"
	GeminiProtocolVersion    = "v1beta"
	// Profile IDs the runtime default resolution pins against.
	DeepSeekAnthropicV1ProfileID  = "profile_deepseek_anthropic_v1"
	GlmCodingAnthropicV1ProfileID = "profile_glm_coding_anthropic_v1"
	// MoonshotAnthropicV1ProfileID 是 Kimi Anthropic Messages 兼容面的档案
	//（2026-11-30 Kimi 接入批）：默认集 pin 到 Messages 两值
	//（AnthropicMessagesEndpointModeValues，不含 message_token_counting）。
	MoonshotAnthropicV1ProfileID = "profile_moonshot_anthropic_v1"
	// M2 能力域允许集（capabilityallowed.go）复用的档案 ID：与写侧 driver
	// 路由（门面 endpoint_modes.go providerAccountCredentialDrivers）同一批
	// 常量下沉，门面保留同名别名，不新增第二处字面量。
	GptOpenAIV1ProfileID            = "profile_gpt_openai_v1"
	XaiOpenAIV1ProfileID            = "profile_xai_openai_v1"
	DeepSeekOpenAIV1ProfileID       = "profile_deepseek_openai_v1"
	GlmGeneralOpenAIV1ProfileID     = "profile_glm_general_openai_v1"
	GeminiOpenAIChatV1BetaProfileID = "profile_gemini_openai_chat_v1beta"
	MinimaxOpenAIV1ProfileID        = "profile_minimax_openai_v1"
	VolcengineOpenAIV1ProfileID     = "profile_volcengine_openai_v1"
	// VolcengineOpenSpeechProfileID 是 volcengine_openspeech preset 的档案 ID
	// （registry ProfileID）。与 ark 档案同属 volcengine openai 协议族，媒体
	// 写侧与能力矩阵按同一族放行。
	VolcengineOpenSpeechProfileID = "profile_volcengine_openspeech_v1"
	QwenOpenAIV1ProfileID         = "profile_qwen_openai_v1"
	// MoonshotOpenAIV1ProfileID 是 Kimi OpenAI Chat + Responses 面的档案
	//（2026-11-30 Kimi 接入批，capabilityallowed.go 能力矩阵复用）。
	MoonshotOpenAIV1ProfileID = "profile_moonshot_openai_v1"
	// 2026-12-01 协议面放宽批新档案（registry ProfileID 同值）：anthropic
	// OpenAI SDK 兼容层 chat 档（Bearer 由 openai 协议认证链天然承接）、
	// 百炼/方舟/minimax 的 Anthropic 兼容档与 minimax 对话 OpenAI 档。
	AnthropicOpenAIV1ProfileID     = "profile_anthropic_openai_v1"
	QwenAnthropicV1ProfileID       = "profile_qwen_anthropic_v1"
	VolcengineAnthropicV1ProfileID = "profile_volcengine_anthropic_v1"
	MinimaxChatOpenAIV1ProfileID   = "profile_minimax_chat_openai_v1"
	MinimaxAnthropicV1ProfileID    = "profile_minimax_anthropic_v1"
)

// AnthropicMessagesEndpointModeValues 是 anthropic 族 pin 档案（deepseek/glm
// coding anthropic）的写侧默认与值域收敛集（原 DefaultAnthropicEndpointModes
// 内联字面量与门面 normalizeDeepSeek/GLM 的 anthropicMessagesModes 局部表，
// M2 收敛为单一常量）。
var AnthropicMessagesEndpointModeValues = []string{"messages_json", "messages_sse"}

// 门面 endpoint_modes.go 的 per-provider opt-in 集合（M3/M6/M2 对话批）下沉
// accountscore：capabilityallowed.go 的写侧词表路由与门面归一化共用同一批
// 集合（禁止新造词表），门面保留同名别名。
var (
	// GlmVideoEndpointModeValues 是 glm OpenAI 协议档案可显式勾选的视频端点
	// 模式（M3 cogvideo adapter，契约 §7.1；与 openai 族共享 video_* token，
	// opt-in 不进默认集——DefaultOpenAIEndpointModes 的 glm 分支仍只落 chat 对）。
	GlmVideoEndpointModeValues = []string{
		"video_create", "video_get", "video_content", "video_cancel",
	}
	// GlmSpeechEndpointModeValues 是 glm OpenAI 协议档案可显式勾选的同步音频
	// 端点模式（M6 语音透传，契约 §7.2：audio_speech（TTS 透传）+
	// audio_transcription_json（STT 透传）；opt-in 不进默认集）。
	GlmSpeechEndpointModeValues = []string{
		"audio_speech", "audio_transcription_json",
	}
	// MinimaxMediaEndpointModeValues 是 minimax 媒体档案可声明的全部端点模式
	// （M3，契约 §8）：audio_speech（t2a_v2）+ video_* 四值；全部 opt-in，
	// 默认集只有 audio_speech。
	MinimaxMediaEndpointModeValues = []string{
		"audio_speech", "video_create", "video_get", "video_content", "video_cancel",
	}
	// VolcengineEndpointModeValues 是 volcengine 档案可声明的全部端点模式
	// （M3 §9.1 + M6 TTS §9.2 + 对话批 chat + 2026-10-17 图像域开通）：chat 对
	// + video_* 四值 + audio_speech + audio_job_* 四值（契约 §9.2 长转写臂，
	// 2026-10-17 承接批——录音文件识别 2.0 经 /v1/audio/jobs 统一面承接）
	// + images_json（图像域 lane，ark 官方 OpenAI 兼容图像端点
	// /api/v3/images/generations 实测出图成功）。全部 opt-in；写侧缺省集
	// video_get（零费用档）不变，images_json 只经图像域
	//（capabilityallowed.go imageDomainLaneModes 求交）成为图像域默认/允许集。
	VolcengineEndpointModeValues = []string{
		"chat_json", "chat_sse",
		"video_create", "video_get", "video_content", "video_cancel", "audio_speech",
		"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel",
		"images_json",
	}
	// QwenEndpointModeValues 是 qwen 档案可声明的全部端点模式（M3 §10.1 +
	// M3f 长音频 §10.2 + 对话批 chat + 2026-11-20 向量/重排批 + 2026-12-01
	// 协议面放宽批 responses 对——官方兼容模式 /compatible-mode/v1/responses
	// 与 chat 同前缀）：chat 对 + responses 对 + video_* 四值 + audio_job_*
	// 四值 + embeddings_json / rerank_json（DashScope 兼容模式
	// /compatible-mode/v1/embeddings 与 text-rerank 服务；CosyVoice TTS 未回填
	// 不收录 audio_speech）。全部 opt-in；默认集 video_get（零费用档）。
	QwenEndpointModeValues = []string{
		"chat_json", "chat_sse", "responses_json", "responses_sse",
		"video_create", "video_get", "video_content", "video_cancel",
		"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel",
		"embeddings_json", "rerank_json",
	}
	// MoonshotOpenAIEndpointModeValues 是 moonshot OpenAI 协议档案（Kimi
	// OpenAI 面）可声明的全部端点模式（Kimi（moonshot）账号接入设计）：chat
	// 对 + responses 对。Kimi 不提供 images/audio/video/embedding 面，词表
	// 不得含对应 token——写侧越界门据此拒绝这些声明。
	MoonshotOpenAIEndpointModeValues = []string{
		"chat_json", "chat_sse", "responses_json", "responses_sse",
	}
)

// Endpoint-mode value tables mirror the *-endpoint-modes.ts families.
// OpenAIEndpointModeValues carries images_json first (order mirrors
// accountHealthCheckEndpointModeOrder): the Images API is an expressible
// openai-family capability, so explicit supported_endpoint_modes containing
// images_json survive the dispatch candidate filter instead of every new
// account being rejected by the images lane (endpoint_mode_unsupported).
var (
	// M1 同步音频（音频设计 §11.6）：audio_speech / audio_transcription_json
	// 是可表达、opt-in 的 openai 族能力（与 images_json 同语义：进词表、
	// 不进默认集，显式 supported_endpoint_modes 含它的账户在 audio 车道
	// 存活）。
	// M2 同步视频（媒体设计 §11.6）：video_create / video_get /
	// video_content / video_cancel 四 token 同语义追加（进词表、opt-in、
	// 不进默认集；与 gatewaypreauth 词表、链路投影词表
	// chainOpenAIEndpointModeValues 及 accounts.health_check_endpoint_mode
	// CHECK 一致。词表缺失会让管理面无法创建视频账户，/v1/video/generations 创建链
	// 按 video_create 候选过滤无账户可命中）。
	// M3f 长音频任务族（媒体设计 §4.2，契约 §10.2）：audio_job_create /
	// audio_job_get / audio_job_content / audio_job_cancel 四 token 同语义
	// 追加（audio_job_create 是 /v1/audio/jobs 创建链候选过滤消费面；词表
	// 缺失会让管理面无法勾选长转写能力，创建链无账户可命中）。
	// M5b realtime（Realtime 设计 §6）：realtime_session（GET /v1/realtime
	// WS 升级请求）同语义追加——进词表、opt-in、不进默认集；WS 桥接
	// handler 未交付前候选过滤消费面未接线，词表先行保持四层一致。
	OpenAIEndpointModeValues     = []string{"images_json", "chat_json", "chat_sse", "responses_json", "responses_sse", "audio_speech", "audio_transcription_json", "video_create", "video_get", "video_content", "video_cancel", "audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel", "realtime_session", "embeddings_json"}
	OpenAIChatEndpointModes      = []string{"chat_json", "chat_sse"}
	OpenAIResponsesEndpointModes = []string{"responses_json", "responses_sse"}
	// OpenAIDefaultEndpointModes is the write-side default set for new openai
	// family accounts: the chat and responses pairs only. images_json stays
	// opt-in and never enters the defaults (DefaultOpenAIEndpointModes pins
	// this list so expanding OpenAIEndpointModeValues does not leak into
	// account defaults).
	OpenAIDefaultEndpointModes  = []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	AnthropicEndpointModeValues = []string{"messages_json", "messages_sse", "message_token_counting"}
	// gemini 族 M1 补 audio_speech（gemini TTS adapter 承载；gemini 无
	// /v1/audio/transcriptions 直连形态）；M3 视频补 video_create /
	// video_get / video_content / video_cancel（veo adapter 承载
	// predictLongRunning 形态，契约 §5.2；与 openai 族同 token——跨协议
	// 共享，opt-in、不进默认集 DefaultGeminiEndpointModes）。
	GeminiEndpointModeValues = []string{
		"generate_content_json", "generate_content_sse", "count_tokens",
		"embed_content", "interactions_json", "interactions_sse", "audio_speech",
		"video_create", "video_get", "video_content", "video_cancel",
	}
)

var (
	openAIEndpointModeSet     = StringSet(OpenAIEndpointModeValues)
	anthropicEndpointModeSet  = StringSet(AnthropicEndpointModeValues)
	geminiEndpointModeSet     = StringSet(GeminiEndpointModeValues)
	openAIChatEndpointModeSet = StringSet(OpenAIChatEndpointModes)
)

// IsOpenAIEndpointMode mirrors isOpenAIEndpointMode.
func IsOpenAIEndpointMode(value string) bool { return openAIEndpointModeSet[value] }

// IsAnthropicEndpointMode mirrors isAnthropicEndpointMode.
func IsAnthropicEndpointMode(value string) bool { return anthropicEndpointModeSet[value] }

// IsGeminiEndpointMode mirrors isGeminiEndpointMode.
func IsGeminiEndpointMode(value string) bool { return geminiEndpointModeSet[value] }

// ---- provider-protocol.ts predicates ----

// IsGptVendorCodeToken mirrors isGptVendorCodeToken.
func IsGptVendorCodeToken(value string) bool {
	return NormalizeProviderToken(value) == GptVendorCode
}

// IsXaiProviderCodeToken mirrors isXaiProviderCodeToken.
func IsXaiProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == XaiProviderCode
}

// IsDeepSeekProviderCodeToken mirrors isDeepSeekProviderCodeToken.
func IsDeepSeekProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == DeepSeekProviderCode
}

// IsGlmProviderCodeToken mirrors isGlmProviderCodeToken.
func IsGlmProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == GlmProviderCode
}

// IsMinimaxProviderCodeToken mirrors isMinimaxProviderCodeToken.
func IsMinimaxProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == MinimaxProviderCode
}

// IsVolcengineProviderCodeToken mirrors isVolcengineProviderCodeToken.
func IsVolcengineProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == VolcengineProviderCode
}

// IsQwenProviderCodeToken mirrors isQwenProviderCodeToken.
func IsQwenProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == QwenProviderCode
}

// IsMoonshotProviderCodeToken 是 moonshot vendor token 的归一化判定（Kimi
// 接入批）：写侧 credential driver 路由与能力矩阵共用，禁止两处字面量。
func IsMoonshotProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == MoonshotProviderCode
}

// IsGeminiProviderCodeToken mirrors isGeminiProviderCodeToken.
func IsGeminiProviderCodeToken(value string) bool {
	return NormalizeProviderToken(value) == GeminiProviderCode
}

// ProtocolPredicate mirrors the ProviderProtocolDefinition/
// ProviderProtocolProfileDefinition shapes the predicates consume.
type ProtocolPredicate struct {
	ProviderCode              string
	ProtocolCode              string
	ProtocolVersion           string
	ProviderProtocolProfileID string
}

// IsOpenAIProtocolProfileOf mirrors isOpenAIProtocolProfileOf.
func IsOpenAIProtocolProfileOf(input ProtocolPredicate) bool {
	return NormalizeProviderToken(input.ProtocolCode) == OpenAIProtocolCode &&
		NormalizeProviderToken(input.ProtocolVersion) == OpenAIProtocolVersion
}

// IsAnthropicProtocolProfileOf mirrors isAnthropicProtocolProfileOf.
func IsAnthropicProtocolProfileOf(input ProtocolPredicate) bool {
	return NormalizeProviderToken(input.ProtocolCode) == AnthropicProtocolCode &&
		NormalizeProviderToken(input.ProtocolVersion) == AnthropicProtocolVersion
}

// IsGeminiProtocolProfileOf mirrors isGeminiProtocolProfileOf.
func IsGeminiProtocolProfileOf(input ProtocolPredicate) bool {
	return NormalizeProviderToken(input.ProtocolCode) == GeminiProtocolCode &&
		NormalizeProviderToken(input.ProtocolVersion) == GeminiProtocolVersion
}

// ModeDefaultContext mirrors OpenAIEndpointModeDefaultContext /
// AnthropicEndpointModeDefaultContext / GeminiEndpointModeDefaultContext (the
// shared field set; unused fields stay empty per family).
type ModeDefaultContext struct {
	ProviderCode              string
	ProtocolCode              string
	ProtocolVersion           string
	ProviderProtocolProfileID string
}

// DefaultOpenAIEndpointModes mirrors defaultOpenAIEndpointModes. API Key
// defaults stay the four chat/responses modes (OpenAIDefaultEndpointModes) for
// vendors with a declared Responses face — images_json is expressible but
// opt-in, never a default. 2026-11-30 协议面改造批按保守口径把 xai/deepseek
// 收窄为 chat 对；2026-12-01 官方文档放宽批 deepseek/glm 与 contracts 词表
// 同源回四值（deepseek /responses、GLM /api/v1/responses）；2026-12-01
// 后补 xAI 取证批 xai 随官方 xai-sdk-ts 的 Responses API 覆盖回四值。
// gemini responses 属 gpt 兼容面，维持 chat 对。
func DefaultOpenAIEndpointModes(input ModeDefaultContext) []string {
	providerCode := NormalizeProviderToken(input.ProviderCode)
	switch providerCode {
	case GeminiProviderCode:
		return append([]string{}, OpenAIChatEndpointModes...)
	}
	return append([]string{}, OpenAIDefaultEndpointModes...)
}

// DefaultAnthropicEndpointModes mirrors defaultAnthropicEndpointModes。无
// count_tokens 证据的 Anthropic 兼容档（deepseek/glm coding/qwen anthropic）
// pin Messages 两值；官方提供 count_tokens 的档（anthropic 本家、volcengine/
// minimax anthropic 兼容、moonshot anthropic 按 Kimi 接入设计两值）按各自
// 证据收敛。
func DefaultAnthropicEndpointModes(input ModeDefaultContext) []string {
	if input.ProviderProtocolProfileID == DeepSeekAnthropicV1ProfileID ||
		input.ProviderProtocolProfileID == GlmCodingAnthropicV1ProfileID ||
		input.ProviderProtocolProfileID == MoonshotAnthropicV1ProfileID ||
		input.ProviderProtocolProfileID == QwenAnthropicV1ProfileID {
		return append([]string{}, AnthropicMessagesEndpointModeValues...)
	}
	return append([]string{}, AnthropicEndpointModeValues...)
}

// DefaultGeminiEndpointModes mirrors defaultGeminiEndpointModes.
func DefaultGeminiEndpointModes(ModeDefaultContext) []string {
	return []string{"generate_content_json", "generate_content_sse", "count_tokens",
		"interactions_json", "interactions_sse"}
}
