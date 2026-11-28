// 连接器 registry：vendor、connection driver、connection preset、protocol surface、
// capability domain 与 endpoint mode 的编译期唯一事实源。
//
// 数据与计数契约来自 docs/functions/供应商与上游协议面重构设计.md：
//   - §1.1（:29-50 的 20 行注册表去掉 generic_http 三行后 18 行）展开的允许
//     连接组合与单 mode 组合：2026-11-20 协议补齐批单 mode 组合由 133 增至
//     138；2026-11-21 向量/重排拆分批（《AI账户能力域向量重排拆分设计》§3/§5）
//     域四值→六值、chat lane 15→13、embedding/rerank 独立 lane，gpt API Key
//     行增 embedding、qwen 行增 embedding+rerank，组合 42→45、单 mode 组合
//     138→136；2026-11-21 五域退役批（《AI账户上游接口能力设计》§3）单 mode
//     组合收缩为 chat 域 136→60——「上游接口能力」自该批起仅 chat 域账户
//     持有，五域（image/audio/video/embedding/rerank）账户彻底去除声明/校验/
//     过滤；五域连接组合保留（账户仍按六域创建），五域 lane 降格为域探测
//     形态集（健康检查默认形态与连通性探测规格选型，不再是账户声明校验
//     依据）；
//   - §1（:95）的公共协议面 upstream operation template 清单（OpenAI 16 条、Anthropic 2 条、Gemini native 8 条）；
//   - §2.2 的域 lane（chat 13、embedding 1、rerank 1、video 4、audio 7、
//     image 1）、preset 词表（8 行）与 driver 收窄规则。2026-11-20 向量/重排
//     协议补齐批：openAIVocabulary 与 qwenDashScopeVocabulary 追加新 mode
//     （qwen 两项、OpenAI 族一项）；volcengine ark 标准 /api/v3/embeddings
//     对其现役向量行不可用，词表不扩。
//
// 45 连接组合与 60 chat 单 mode 组合必须由本文件的组合行 + 词表 + 域 lane +
// 收窄规则推导，禁止另建第二份手写清单互相对账（设计 §1.1「计数来源和阻断
// 规则」）。
//
// 2026-11 裁决：registry 只注册九家真实厂商（gpt/xai/deepseek/anthropic/gemini/
// glm/minimax/volcengine/qwen），不再提供 generic_http 通用连接器与三条 generic
// preset；vendor_code 在所有注册行均为非 NULL。

package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// ---------------------------------------------------------------------------
// 枚举常量（设计 §1 与 §2.2 的完整取值空间）
// ---------------------------------------------------------------------------

// 真实厂商标识（设计 §1 身份表，恰好 9 个值；未知厂商在数据库中为 SQL NULL）。
const (
	VendorGPT        = "gpt"
	VendorXAI        = "xai"
	VendorDeepSeek   = "deepseek"
	VendorAnthropic  = "anthropic"
	VendorGemini     = "gemini"
	VendorGLM        = "glm"
	VendorMiniMax    = "minimax"
	VendorVolcengine = "volcengine"
	VendorQwen       = "qwen"
)

// 连接 driver 标识（connection_driver_code，设计 §1 身份表）：
// 恰好 9 个真实厂商 driver，与 vendors 表一一对应。
const (
	DriverGPT        = "gpt"
	DriverXAI        = "xai"
	DriverDeepSeek   = "deepseek"
	DriverAnthropic  = "anthropic"
	DriverGemini     = "gemini"
	DriverGLM        = "glm"
	DriverMiniMax    = "minimax"
	DriverVolcengine = "volcengine"
	DriverQwen       = "qwen"
)

// 协议面标识（protocol_surface_code，设计 §1 身份表，恰好 3 个值）。
const (
	SurfaceOpenAIV1     = "openai_v1"
	SurfaceAnthropicV1  = "anthropic_v1"
	SurfaceGeminiV1Beta = "gemini_v1beta"
)

// 账户类型（设计 §1.1 注册表 account type 列，恰好 3 个值）。
const (
	AccountTypeAPIKey      = "api_key"
	AccountTypeOAuth       = "oauth"
	AccountTypeGoogleOAuth = "google_oauth"
)

// OAuth type（设计 §1.1 注册表 OAuth type 列与附加规则 4，恰好 3 个值）。
// 注册表中 oauth_type 为 “—” 的行 registry 内以空字符串表达，数据库侧必须为 SQL NULL。
const (
	OAuthTypeCodeAssist = "code_assist"
	OAuthTypeGoogleOne  = "google_one"
	OAuthTypeAIStudio   = "ai_studio"
)

// 认证策略引用键（设计 §1.1 :58 preset record 的认证策略引用）。
// 真实厂商 preset 不重复定义认证，由各自 driver 实现（含 gpt/xai 的 oauth 行），
// 因此全部 preset 统一引用 driver_defined。
const (
	AuthStrategyDriverDefined = "driver_defined"
)

// 账户能力域（capability_domain，设计 §2 + 向量/重排拆分设计 §3，恰好 6 个值）。
const (
	DomainChat      = "chat"
	DomainVideo     = "video"
	DomainAudio     = "audio"
	DomainImage     = "image"
	DomainEmbedding = "embedding"
	DomainRerank    = "rerank"
)

// 连接预设标识（connection_preset_code，设计 §1.1 注册表，恰好 14 个值）。
const (
	PresetGPTOpenAIV1            = "gpt_openai_v1"
	PresetXAIOpenAIV1            = "xai_openai_v1"
	PresetDeepSeekOpenAIV1       = "deepseek_openai_v1"
	PresetDeepSeekAnthropicV1    = "deepseek_anthropic_v1"
	PresetAnthropicV1            = "anthropic_v1"
	PresetGeminiOpenAIChatV1Beta = "gemini_openai_chat_v1beta"
	PresetGeminiNativeV1Beta     = "gemini_native_v1beta"
	PresetGLMGeneralOpenAIV1     = "glm_general_openai_v1"
	PresetGLMCodingOpenAIV1      = "glm_coding_openai_v1"
	PresetGLMCodingAnthropicV1   = "glm_coding_anthropic_v1"
	PresetMiniMaxMedia           = "minimax_media"
	PresetVolcengineArk          = "volcengine_ark"
	PresetVolcengineOpenSpeech   = "volcengine_openspeech"
	PresetQwenDashScope          = "qwen_dashscope"
)

// endpoint mode（设计 §2.2 域 lane 的并集，恰好 27 个值）。
const (
	// chat lane（13 个；2026-11-20 协议补齐批曾达 15 个，v2 向量/重排拆分
	// 把 embeddings_json / rerank_json 移出 chat lane，见下方两域 lane）。
	ModeChatJSON             = "chat_json"
	ModeChatSSE              = "chat_sse"
	ModeResponsesJSON        = "responses_json"
	ModeResponsesSSE         = "responses_sse"
	ModeMessagesJSON         = "messages_json"
	ModeMessagesSSE          = "messages_sse"
	ModeMessageTokenCounting = "message_token_counting"
	ModeGenerateContentJSON  = "generate_content_json"
	ModeGenerateContentSSE   = "generate_content_sse"
	ModeInteractionsJSON     = "interactions_json"
	ModeInteractionsSSE      = "interactions_sse"
	ModeCountTokens          = "count_tokens"
	ModeEmbedContent         = "embed_content"
	// embedding / rerank lane（各 1 个）：OpenAI Embeddings 规范面与
	// Cohere/Jina 重排面，2026-11-21 起为独立落库能力域。
	ModeEmbeddingsJSON = "embeddings_json"
	ModeRerankJSON     = "rerank_json"

	// video lane（4 个）。
	ModeVideoCreate  = "video_create"
	ModeVideoGet     = "video_get"
	ModeVideoContent = "video_content"
	ModeVideoCancel  = "video_cancel"

	// audio lane（7 个）。
	ModeAudioSpeech            = "audio_speech"
	ModeAudioTranscriptionJSON = "audio_transcription_json"
	ModeAudioJobCreate         = "audio_job_create"
	ModeAudioJobGet            = "audio_job_get"
	ModeAudioJobContent        = "audio_job_content"
	ModeAudioJobCancel         = "audio_job_cancel"
	ModeRealtimeSession        = "realtime_session"

	// image lane（1 个）。
	ModeImagesJSON = "images_json"
)

// ---------------------------------------------------------------------------
// 域 lane（设计 §2.2「域 lane 固定如下」表）
// ---------------------------------------------------------------------------

// capabilityDomainLanes 是每个 capability domain 的 endpoint mode 形态集
// （向量/重排拆分设计 §3：chat 13 值、embedding/rerank 各 1 值）。2026-11-21
// 五域退役批（《AI账户上游接口能力设计》§3）起口径分域：
//   - chat lane 是对话域账户声明校验的锚集（AllowedModes = chat lane ∩
//     preset 词表，写侧校验/缺省播种/导入推域仍消费）；
//   - 五域 lane（embedding/rerank/video/audio/image）降格为「域探测形态集」：
//     供健康检查默认形态（DefaultHealthCheckEndpointModeForDomain）与连通性
//     探测规格选型（ConnectivityProbeForModes 输入），不再是账户声明校验
//     依据——五域账户不再声明 supported_endpoint_modes（revision 30 清洗），
//     派发按域闸门圈定候选，不做 mode 级过滤。
var capabilityDomainLanes = map[string][]string{
	DomainChat: {
		ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE,
		ModeMessagesJSON, ModeMessagesSSE, ModeMessageTokenCounting,
		ModeGenerateContentJSON, ModeGenerateContentSSE,
		ModeInteractionsJSON, ModeInteractionsSSE, ModeCountTokens, ModeEmbedContent,
	},
	DomainEmbedding: {ModeEmbeddingsJSON},
	DomainRerank:    {ModeRerankJSON},
	DomainVideo:     {ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel},
	DomainAudio: {
		ModeAudioSpeech, ModeAudioTranscriptionJSON, ModeAudioJobCreate,
		ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel, ModeRealtimeSession,
	},
	DomainImage: {ModeImagesJSON},
}

// ---------------------------------------------------------------------------
// 公共协议面 operation path template（设计 §1 :95 固定清单，逐条照抄）
// ---------------------------------------------------------------------------

// 模板格式固定为 METHOD + 一个 ASCII 空格 + 以 / 开头的 path；
// {id}/{model} 是单段占位符。本地列表入口（GET /videos、GET /audio/jobs）
// 不进入 operation template，也不选择上游（设计 §1 :95）。
// 模板不含版本前缀（上游 Base URL 版本根语义 v2 R2）：版本段（/v1、
// /v1beta、/api/v3 等）属于 base_url 版本根（R3）；唯一例外是 qwen_dashscope
// ——其 base_url 语义是 origin（默认 https://dashscope.aliyuncs.com），服务
// 路径 /compatible-mode/v1、/api/v1 属于操作路径，保持全路径（R6）。
var (
	// openAIOperationTemplates 是 openai_v1 公共清单（16 条）。重排不属于
	// OpenAI 兼容面：`POST /rerank` 只在 qwen DashScope preset 的原生模板中
	// 登记（openAIVocabulary 也不含 rerank_json），不能放进公共清单。
	// OperationPathTemplates 是 surface 级协议元数据，不是授权面；preset 的
	// 实际可写/可路由 mode 由 Vocabulary 与账户声明决定。GLM 等窄词表 preset
	// 共用本清单时，`POST /embeddings` 仅表示 OpenAI v1 surface 存在该路径，
	// 不表示该 preset 已授权 embeddings_json。
	openAIOperationTemplates = []string{
		"POST /chat/completions",
		"POST /responses",
		"POST /images/generations",
		"POST /audio/speech",
		"POST /audio/transcriptions",
		"POST /audio/translations",
		"POST /audio/jobs",
		"GET /audio/jobs/{id}",
		"GET /audio/jobs/{id}/content",
		"DELETE /audio/jobs/{id}",
		"POST /videos",
		"GET /videos/{id}",
		"GET /videos/{id}/content",
		"DELETE /videos/{id}",
		"GET /realtime",
		// 2026-11-20 协议补齐批：OpenAI Embeddings 规范面。
		"POST /embeddings",
	}

	// anthropicOperationTemplates 是 anthropic_v1 公共清单（2 条）。
	anthropicOperationTemplates = []string{
		"POST /messages",
		"POST /messages/count_tokens",
	}

	// geminiNativeOperationTemplates 是 gemini_v1beta 公共清单（8 条）。
	geminiNativeOperationTemplates = []string{
		"POST /models/{model}:generateContent",
		"POST /models/{model}:streamGenerateContent",
		"POST /models/{model}:countTokens",
		"POST /models/{model}:embedContent",
		"POST /interactions",
		"GET /interactions/{id}",
		"DELETE /interactions/{id}",
		"POST /interactions/{id}/cancel",
	}
)

// 媒体 preset additional templates 由媒体协议契约固定
// （设计 §1 :95：厂商媒体 preset 的 additional templates 必须由该 preset record
// 明确列出）。下列模板逐条来自 docs/functions/媒体上游协议契约与Mock上游规格.md
// 的现役上游端点，按章节注明来源；本地列表入口类端点与取消语义缺席的端点
// 不注册（如 volcengine 长转写无取消端点）。模板同样不含版本前缀：minimax
// /v1、volcengine /api/v3 属于 base_url 版本根；qwen 例外保持全路径（见上）。
var (
	// minimax_media：§8.1 视频创建与轮询、§8.2 同步 TTS。
	miniMaxMediaOperationTemplates = []string{
		"POST /video_generation",
		"GET /query/video_generation",
		"POST /t2a_v2",
	}
	// volcengine_ark：§9.1 seedance 视频任务创建与轮询；图像兼容端点。
	volcengineArkOperationTemplates = []string{
		"POST /contents/generations/tasks",
		"GET /contents/generations/tasks/{id}",
		"POST /images/generations",
	}
	// volcengine_openspeech：§9.2 豆包语音合成 + 长转写 submit/query 两段（无取消端点）。
	volcengineOpenSpeechOperationTemplates = []string{
		"POST /tts/create",
		"POST /auc/bigmodel/submit",
		"POST /auc/bigmodel/query",
	}
	// qwen_dashscope：§11 录音文件识别提交 + §10.1 万相视频创建 +
	// §10.1/§11 两域共用的 DashScope 任务轮询 + OpenAI 兼容模式 chat
	//（/compatible-mode/v1/chat/completions，R6：qwen base_url 是 origin，
	// 服务路径随操作路径登记，保持全路径）+ 2026-11-20 向量/重排协议补齐批
	//（兼容模式 /compatible-mode/v1/embeddings 与原生 text-rerank 服务全路径）。
	qwenDashScopeOperationTemplates = []string{
		"POST /compatible-mode/v1/chat/completions",
		"POST /compatible-mode/v1/embeddings",
		"POST /api/v1/services/audio/asr/transcription",
		"POST /api/v1/services/aigc/video-generation/video-synthesis",
		"POST /api/v1/services/rerank/text-rerank/text-rerank",
		"GET /api/v1/tasks/{task_id}",
	}
)

// ---------------------------------------------------------------------------
// preset 完整 mode 词表（设计 §2.2 preset 词表 8 行；收窄前的基线集合）
// ---------------------------------------------------------------------------

var (
	// openAIVocabulary：*_openai_v1 共用（17 个 mode）。2026-11-20 协议补齐批
	// 增 embeddings_json（OpenAI Embeddings 规范面，/v1/embeddings 精确路径）。
	openAIVocabulary = []string{
		ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE, ModeImagesJSON,
		ModeAudioSpeech, ModeAudioTranscriptionJSON,
		ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
		ModeRealtimeSession, ModeEmbeddingsJSON,
	}

	// anthropicVocabulary：*_anthropic_v1 共用（3 个 mode）。
	anthropicVocabulary = []string{ModeMessagesJSON, ModeMessagesSSE, ModeMessageTokenCounting}

	// geminiNativeVocabulary：gemini_native_v1beta（11 个 mode）。
	geminiNativeVocabulary = []string{
		ModeGenerateContentJSON, ModeGenerateContentSSE,
		ModeInteractionsJSON, ModeInteractionsSSE,
		ModeCountTokens, ModeEmbedContent, ModeAudioSpeech,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
	}

	// geminiOpenAIChatVocabulary：gemini_openai_chat_v1beta（2 个 mode）。
	geminiOpenAIChatVocabulary = []string{ModeChatJSON, ModeChatSSE}

	// 以下 4 行为厂商媒体 preset 词表（设计 §2.2 :174-177）。2026-11-20
	// 协议补齐批：qwen 增 embeddings_json 与 rerank_json（兼容模式
	// /compatible-mode/v1/embeddings 与 text-rerank 服务）。volcengine 标准
	// /api/v3/embeddings 面对其现役唯一向量行报 400（仅私有
	// /api/v3/embeddings/multimodal 可用，维持透传），故不扩 ark 词表。
	miniMaxMediaVocabulary = []string{
		ModeAudioSpeech, ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
	}
	volcengineArkVocabulary = []string{
		ModeChatJSON, ModeChatSSE, ModeImagesJSON,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
	}
	volcengineOpenSpeechVocabulary = []string{
		ModeAudioSpeech, ModeAudioTranscriptionJSON,
		ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel,
	}
	qwenDashScopeVocabulary = []string{
		ModeChatJSON, ModeChatSSE,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
		ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel,
		ModeEmbeddingsJSON, ModeRerankJSON,
	}
)

// driver 收窄词表（设计 §2.2 收窄规则）。
var (
	// responsesOnlyVocabulary：gpt.oauth 与 xai.oauth 的 OpenAI 词表收窄。
	responsesOnlyVocabulary = []string{ModeResponsesJSON, ModeResponsesSSE}

	// glmOpenAINarrowedVocabulary：glm 两个 OpenAI 预设的收窄词表。
	glmOpenAINarrowedVocabulary = []string{
		ModeChatJSON, ModeChatSSE,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
		ModeAudioSpeech, ModeAudioTranscriptionJSON,
	}

	// messagesOnlyVocabulary：deepseek_anthropic_v1 与 glm_coding_anthropic_v1 的收窄词表。
	messagesOnlyVocabulary = []string{ModeMessagesJSON, ModeMessagesSSE}
)

// ---------------------------------------------------------------------------
// driver record（设计 §1.1 driver 维度与 §1 :58 的 credential_schema_key 要求）
// ---------------------------------------------------------------------------

// connectorDriverRecord 描述一个 connection driver 的身份与凭据注册事实。
type connectorDriverRecord struct {
	// Code 是 connection_driver_code。
	Code string
	// Vendor 是 driver 绑定的真实厂商；registry 只注册九家真实厂商，恒为非空。
	Vendor string
	// AccountTypes 是该 driver 允许的 account type 集合。
	AccountTypes []string
	// OAuthTypes 是 account_type=google_oauth 时允许的 oauth type 集合；
	// 其余 driver 行为空，表示 oauth_type 必须为 SQL NULL。
	OAuthTypes []string
	// CredentialSchemaKeys 按 account type 给出现有凭据校验器的稳定键，
	// 键格式固定为 driver + "." + account_type（如 gpt.oauth）。
	CredentialSchemaKeys map[string]string
}

var connectorDriverRecords = []connectorDriverRecord{
	{Code: DriverGPT, Vendor: VendorGPT, AccountTypes: []string{AccountTypeAPIKey, AccountTypeOAuth},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "gpt.api_key", AccountTypeOAuth: "gpt.oauth"}},
	{Code: DriverXAI, Vendor: VendorXAI, AccountTypes: []string{AccountTypeAPIKey, AccountTypeOAuth},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "xai.api_key", AccountTypeOAuth: "xai.oauth"}},
	{Code: DriverDeepSeek, Vendor: VendorDeepSeek, AccountTypes: []string{AccountTypeAPIKey},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "deepseek.api_key"}},
	{Code: DriverAnthropic, Vendor: VendorAnthropic, AccountTypes: []string{AccountTypeAPIKey, AccountTypeOAuth},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "anthropic.api_key", AccountTypeOAuth: "anthropic.oauth"}},
	{Code: DriverGemini, Vendor: VendorGemini, AccountTypes: []string{AccountTypeAPIKey, AccountTypeGoogleOAuth},
		OAuthTypes:           []string{OAuthTypeCodeAssist, OAuthTypeGoogleOne, OAuthTypeAIStudio},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "gemini.api_key", AccountTypeGoogleOAuth: "gemini.google_oauth"}},
	{Code: DriverGLM, Vendor: VendorGLM, AccountTypes: []string{AccountTypeAPIKey},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "glm.api_key"}},
	{Code: DriverMiniMax, Vendor: VendorMiniMax, AccountTypes: []string{AccountTypeAPIKey},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "minimax.api_key"}},
	{Code: DriverVolcengine, Vendor: VendorVolcengine, AccountTypes: []string{AccountTypeAPIKey},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "volcengine.api_key"}},
	{Code: DriverQwen, Vendor: VendorQwen, AccountTypes: []string{AccountTypeAPIKey},
		CredentialSchemaKeys: map[string]string{AccountTypeAPIKey: "qwen.api_key"}},
}

// ---------------------------------------------------------------------------
// preset record（设计 §1.1 preset 维度与 §2.2 preset 词表）
// ---------------------------------------------------------------------------

// connectorPresetRecord 描述一个 connection preset 的协议、URL、认证与词表注册事实
// （设计 §1.1 :58：每个 preset record 必须同时包含 operation_path_templates[]、
// allowed_base_path_suffixes[]、认证策略引用、URL builder key、协议面和完整 mode 集合，
// 以及 nullable default_base_url，见设计 :58-80 的 14 值表）。
type connectorPresetRecord struct {
	// Code 是 connection_preset_code。
	Code string
	// ProfileID 是该 preset 唯一对应的历史 provider_protocol_profile_id。该列
	// 已停写，但管理面表单与探针目录仍以 profile_* 作为过渡期档案身份；映射
	// 只在 registry 维护一份，API 投影与后端读面均由此派生，禁止在别处另建
	// profile↔preset 对照表。
	ProfileID string
	// URLBuilderKey 是 route builder 选择键；按设计 §1.1 以 preset code 充当。
	URLBuilderKey string
	// AuthStrategyKey 是认证策略引用（设计 §1.1 :58）。
	AuthStrategyKey string
	// Surface 是绑定的协议面；空字符串表达纯媒体连接（SQL NULL，设计 §1.1 表）。
	Surface string
	// DefaultBaseURL 是 nullable default_base_url（设计 :58-80）：只用于迁移
	// fallback、seed 和 UI 初始值，不覆盖 API 明确提交的 baseUrl；九家真实厂商的
	// 14 个 preset 均有固定上游地址，请求方未提交 baseUrl 时按此回退。
	DefaultBaseURL string
	// AllowedBasePathSuffixes 是允许的 service/version 前缀后缀集合；
	// 空字符串表示根路径（设计 §2.1 base_url 约束）。
	AllowedBasePathSuffixes []string
	// OperationPathTemplates 是 upstream operation path 模板（METHOD /path）。
	OperationPathTemplates []string
	// Vocabulary 是收窄前的完整 mode 词表（设计 §2.2 preset 词表）。
	Vocabulary []string
}

var connectorPresetRecords = []connectorPresetRecord{
	{Code: PresetGPTOpenAIV1, ProfileID: "profile_gpt_openai_v1", URLBuilderKey: PresetGPTOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.openai.com/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  openAIOperationTemplates,
		Vocabulary:              openAIVocabulary},
	{Code: PresetXAIOpenAIV1, ProfileID: "profile_xai_openai_v1", URLBuilderKey: PresetXAIOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.x.ai/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  openAIOperationTemplates,
		Vocabulary:              openAIVocabulary},
	{Code: PresetDeepSeekOpenAIV1, ProfileID: "profile_deepseek_openai_v1", URLBuilderKey: PresetDeepSeekOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.deepseek.com/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  openAIOperationTemplates,
		Vocabulary:              openAIVocabulary},
	{Code: PresetDeepSeekAnthropicV1, ProfileID: "profile_deepseek_anthropic_v1", URLBuilderKey: PresetDeepSeekAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://api.deepseek.com/anthropic/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetAnthropicV1, ProfileID: "profile_anthropic_anthropic_v1", URLBuilderKey: PresetAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://api.anthropic.com/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetGeminiOpenAIChatV1Beta, ProfileID: "profile_gemini_openai_chat_v1beta", URLBuilderKey: PresetGeminiOpenAIChatV1Beta, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://generativelanguage.googleapis.com/v1beta/openai",
		AllowedBasePathSuffixes: []string{"", "/v1beta/openai"},
		OperationPathTemplates:  []string{"POST /chat/completions"},
		Vocabulary:              geminiOpenAIChatVocabulary},
	{Code: PresetGeminiNativeV1Beta, ProfileID: "profile_gemini_native_v1beta", URLBuilderKey: PresetGeminiNativeV1Beta, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceGeminiV1Beta,
		DefaultBaseURL:          "https://generativelanguage.googleapis.com/v1beta",
		AllowedBasePathSuffixes: []string{"", "/v1beta"},
		OperationPathTemplates:  geminiNativeOperationTemplates,
		Vocabulary:              geminiNativeVocabulary},
	{Code: PresetGLMGeneralOpenAIV1, ProfileID: "profile_glm_general_openai_v1", URLBuilderKey: PresetGLMGeneralOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://open.bigmodel.cn/api/paas/v4",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  openAIOperationTemplates,
		Vocabulary:              openAIVocabulary},
	{Code: PresetGLMCodingOpenAIV1, ProfileID: "profile_glm_coding_openai_v1", URLBuilderKey: PresetGLMCodingOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://open.bigmodel.cn/api/coding/paas/v4",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  openAIOperationTemplates,
		Vocabulary:              openAIVocabulary},
	{Code: PresetGLMCodingAnthropicV1, ProfileID: "profile_glm_coding_anthropic_v1", URLBuilderKey: PresetGLMCodingAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://open.bigmodel.cn/api/anthropic/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetMiniMaxMedia, ProfileID: "profile_minimax_openai_v1", URLBuilderKey: PresetMiniMaxMedia, AuthStrategyKey: AuthStrategyDriverDefined, Surface: "",
		DefaultBaseURL:          "https://api.minimax.chat/v1",
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  miniMaxMediaOperationTemplates,
		Vocabulary:              miniMaxMediaVocabulary},
	{Code: PresetVolcengineArk, ProfileID: "profile_volcengine_openai_v1", URLBuilderKey: PresetVolcengineArk, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://ark.cn-beijing.volces.com/api/v3",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  volcengineArkOperationTemplates,
		Vocabulary:              volcengineArkVocabulary},
	{Code: PresetVolcengineOpenSpeech, ProfileID: "profile_volcengine_openspeech_v1", URLBuilderKey: PresetVolcengineOpenSpeech, AuthStrategyKey: AuthStrategyDriverDefined, Surface: "",
		DefaultBaseURL:          "https://openspeech.bytedance.com",
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  volcengineOpenSpeechOperationTemplates,
		Vocabulary:              volcengineOpenSpeechVocabulary},
	{Code: PresetQwenDashScope, ProfileID: "profile_qwen_openai_v1", URLBuilderKey: PresetQwenDashScope, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://dashscope.aliyuncs.com",
		AllowedBasePathSuffixes: []string{"", "/compatible-mode/v1"},
		OperationPathTemplates:  qwenDashScopeOperationTemplates,
		Vocabulary:              qwenDashScopeVocabulary},
}

// ---------------------------------------------------------------------------
// 连通性探测规格（连接测试单一事实源）
// ---------------------------------------------------------------------------
//
// 非对话账户的人工/自动连接测试不再猜测上游路径：每个 preset 只登记其生产
// 适配器已证实、能够证明「认证已通过」的最小请求。operation 模板是优先来源，
// 固定语音域与版本前缀等适配器常量属已登记例外。规格按优先级排列——
// ConnectivityProbeForModes 取账户已声明形态中第一个命中的规格。
//
// 判定原则：2xx 或规格声明的预期拒绝码 = 连通；401/403 恒失败；5xx/网络
// 错误恒失败；其余失败。任何规格都不得把 401/403 放进预期拒绝码。

// 连通性探测请求体种类（由 accountprobe 统一编码）。
const (
	ConnectivityBodyNone      = "none"
	ConnectivityBodyEmptyJSON = "empty_json"
	ConnectivityBodyModelOnly = "model_only"
)

// ConnectorConnectivityProbe 是一个 preset × endpoint mode 的连通性探测规格。
// PathTemplate 支持 {probe_id} 与 {model} 占位；QueryTemplate 为可选 query
// （如 task_id={probe_id}），由调用方与路径拼接。
type ConnectorConnectivityProbe struct {
	EndpointMode  string
	Method        string
	PathTemplate  string
	QueryTemplate string
	BodyKind      string
	// ExpectedRejectionStatus 是「上游已完成认证、仅因探测请求不完整或目标
	// 不存在而拒绝」的状态码；命中即判连通。
	ExpectedRejectionStatus []int
	// BaseURLOverride 非空时忽略账户 base_url（火山语音固定语音域）。
	BaseURLOverride string
	// AuthHeaderName / AuthTokenCredentialKey 非空时从账户凭据读取指定键
	// 作为认证头（火山 openspeech 使用 speech_token + X-Api-Key）。
	AuthHeaderName         string
	AuthTokenCredentialKey string
	// ExtraHeaders 是认证之外的上游协议必需头（如火山 AUC 的
	// X-Api-Resource-Id / X-Api-Request-Id / X-Api-Sequence）。值支持
	// {probe_id} 占位，由 accountprobe 统一替换。
	ExtraHeaders map[string]string
}

var openAIConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeImagesJSON, Method: "POST", PathTemplate: "/images/generations", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeAudioSpeech, Method: "POST", PathTemplate: "/audio/speech", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/videos/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/videos/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCreate, Method: "GET", PathTemplate: "/audio/jobs/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobGet, Method: "GET", PathTemplate: "/audio/jobs/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioTranscriptionJSON, Method: "POST", PathTemplate: "/audio/transcriptions", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 415, 422}},
	{EndpointMode: ModeRealtimeSession, Method: "GET", PathTemplate: "/realtime", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404, 405, 426}},
	{EndpointMode: ModeEmbeddingsJSON, Method: "POST", PathTemplate: "/embeddings", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/videos/{probe_id}/content", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobContent, Method: "GET", PathTemplate: "/audio/jobs/{probe_id}/content", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/videos/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCancel, Method: "GET", PathTemplate: "/audio/jobs/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
}

var anthropicConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeMessageTokenCounting, Method: "POST", PathTemplate: "/messages/count_tokens", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 422}},
}

var geminiNativeConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/interactions/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/interactions/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	// content/cancel 与 get 共用同一任务查询路径：占位任务必然不存在，不会
	// 下载产物或取消真实任务，只验证认证与端点可达。
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/interactions/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/interactions/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioSpeech, Method: "POST", PathTemplate: "/models/{model}:generateContent", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeEmbedContent, Method: "POST", PathTemplate: "/models/{model}:embedContent", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeCountTokens, Method: "POST", PathTemplate: "/models/{model}:countTokens", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 422}},
}

var miniMaxConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/query/video_generation", QueryTemplate: "task_id={probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/query/video_generation", QueryTemplate: "task_id={probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/query/video_generation", QueryTemplate: "task_id={probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/query/video_generation", QueryTemplate: "task_id={probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioSpeech, Method: "POST", PathTemplate: "/t2a_v2", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
}

var volcengineArkConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/contents/generations/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/contents/generations/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/contents/generations/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/contents/generations/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeImagesJSON, Method: "POST", PathTemplate: "/images/generations", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
}

// volcengineAUCExtraHeaders 是豆包录音文件识别 AUC submit/query 的协议必需头：
// 生产适配器在鉴权之外必须同时携带资源 ID、请求 ID 与序号；缺失时上游可能
// 返回 200 + 业务错误码，连接测试会误判为连通。
var volcengineAUCExtraHeaders = map[string]string{
	"X-Api-Resource-Id": "volc.seedasr.auc",
	"X-Api-Request-Id":  "{uuid}",
	"X-Api-Sequence":    "-1",
}

var volcengineOpenSpeechConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeAudioSpeech, Method: "POST", PathTemplate: "/api/v3/tts/create", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token"},
	{EndpointMode: ModeAudioTranscriptionJSON, Method: "POST", PathTemplate: "/api/v3/auc/bigmodel/query", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 404, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token", ExtraHeaders: volcengineAUCExtraHeaders},
	{EndpointMode: ModeAudioJobCreate, Method: "POST", PathTemplate: "/api/v3/auc/bigmodel/query", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 404, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token", ExtraHeaders: volcengineAUCExtraHeaders},
	{EndpointMode: ModeAudioJobGet, Method: "POST", PathTemplate: "/api/v3/auc/bigmodel/query", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 404, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token", ExtraHeaders: volcengineAUCExtraHeaders},
	{EndpointMode: ModeAudioJobContent, Method: "POST", PathTemplate: "/api/v3/auc/bigmodel/query", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 404, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token", ExtraHeaders: volcengineAUCExtraHeaders},
	{EndpointMode: ModeAudioJobCancel, Method: "POST", PathTemplate: "/api/v3/auc/bigmodel/query", BodyKind: ConnectivityBodyEmptyJSON,
		ExpectedRejectionStatus: []int{400, 404, 422}, BaseURLOverride: "https://openspeech.bytedance.com",
		AuthHeaderName: "X-Api-Key", AuthTokenCredentialKey: "speech_token", ExtraHeaders: volcengineAUCExtraHeaders},
}

var qwenConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCreate, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobGet, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobContent, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCancel, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioTranscriptionJSON, Method: "GET", PathTemplate: "/api/v1/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeEmbeddingsJSON, Method: "POST", PathTemplate: "/compatible-mode/v1/embeddings", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeRerankJSON, Method: "POST", PathTemplate: "/api/v1/services/rerank/text-rerank/text-rerank", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
}

var connectivityProbesByPreset = map[string][]ConnectorConnectivityProbe{
	PresetGPTOpenAIV1:            openAIConnectivityProbes,
	PresetXAIOpenAIV1:            openAIConnectivityProbes,
	PresetDeepSeekOpenAIV1:       openAIConnectivityProbes,
	PresetDeepSeekAnthropicV1:    anthropicConnectivityProbes,
	PresetAnthropicV1:            anthropicConnectivityProbes,
	PresetGeminiOpenAIChatV1Beta: nil,
	PresetGeminiNativeV1Beta:     geminiNativeConnectivityProbes,
	PresetGLMGeneralOpenAIV1:     openAIConnectivityProbes,
	PresetGLMCodingOpenAIV1:      openAIConnectivityProbes,
	PresetGLMCodingAnthropicV1:   nil,
	PresetMiniMaxMedia:           miniMaxConnectivityProbes,
	PresetVolcengineArk:          volcengineArkConnectivityProbes,
	PresetVolcengineOpenSpeech:   volcengineOpenSpeechConnectivityProbes,
	PresetQwenDashScope:          qwenConnectivityProbes,
}

// ConnectivityProbeForPreset 返回 preset × endpoint mode 的连通性探测规格。
func ConnectivityProbeForPreset(preset, endpointMode string) (ConnectorConnectivityProbe, bool) {
	preset = strings.TrimSpace(preset)
	endpointMode = strings.TrimSpace(endpointMode)
	for _, spec := range connectivityProbesByPreset[preset] {
		if spec.EndpointMode == endpointMode {
			return spec, true
		}
	}
	return ConnectorConnectivityProbe{}, false
}

// ConnectivityProbeForModes 按 preset 的规格优先级，从账户已声明形态中选择
// 第一个可探测的形态。modes 为空时返回 false，调用方必须 fail closed，不得
// 猜测请求形态。
func ConnectivityProbeForModes(preset string, modes []string) (string, ConnectorConnectivityProbe, bool) {
	declared := make(map[string]bool, len(modes))
	for _, mode := range modes {
		declared[strings.TrimSpace(mode)] = true
	}
	if len(declared) == 0 {
		return "", ConnectorConnectivityProbe{}, false
	}
	for _, spec := range connectivityProbesByPreset[strings.TrimSpace(preset)] {
		if declared[spec.EndpointMode] {
			return spec.EndpointMode, spec, true
		}
	}
	return "", ConnectorConnectivityProbe{}, false
}

// ConnectivityProbeModesForPreset 返回 preset 已登记的连通性探测形态（按
// 规格优先级）。仅用于测试与文档生成，不参与运行期选择。
func ConnectivityProbeModesForPreset(preset string) []string {
	specs := connectivityProbesByPreset[strings.TrimSpace(preset)]
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		out = append(out, spec.EndpointMode)
	}
	return out
}

// ---------------------------------------------------------------------------
// 组合行（设计 §1.1 :29-50 的 20 行表，逐行照抄）
// ---------------------------------------------------------------------------

// connectorComboRow 是注册表的一行：driver 凭据行 × preset × 允许的 capability domain。
// AccountTypes/OAuthTypes 为多值时按笛卡尔积展开；OAuthTypes 为空表示该行
// oauth_type 必须为 SQL NULL（设计 §1.1 :52）。
type connectorComboRow struct {
	Driver       string
	AccountTypes []string
	OAuthTypes   []string
	Preset       string
	Domains      []string
}

var connectorComboRows = []connectorComboRow{
	// gpt API Key 行 2026-11-21 增 DomainEmbedding（向量/重排拆分设计 §5：
	// OpenAI 族词表含 embeddings_json）。
	{Driver: DriverGPT, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGPTOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio, DomainImage, DomainEmbedding}},
	{Driver: DriverGPT, AccountTypes: []string{AccountTypeOAuth}, Preset: PresetGPTOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverXAI, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetXAIOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainImage}},
	{Driver: DriverXAI, AccountTypes: []string{AccountTypeOAuth}, Preset: PresetXAIOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverDeepSeek, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetDeepSeekOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverDeepSeek, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetDeepSeekAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverAnthropic, AccountTypes: []string{AccountTypeAPIKey, AccountTypeOAuth}, Preset: PresetAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverGemini, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGeminiOpenAIChatV1Beta,
		Domains: []string{DomainChat}},
	{Driver: DriverGemini, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGeminiNativeV1Beta,
		Domains: []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGemini, AccountTypes: []string{AccountTypeGoogleOAuth},
		OAuthTypes: []string{OAuthTypeCodeAssist, OAuthTypeGoogleOne, OAuthTypeAIStudio},
		Preset:     PresetGeminiNativeV1Beta,
		Domains:    []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGLM, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGLMGeneralOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGLM, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGLMCodingOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGLM, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetGLMCodingAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverMiniMax, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetMiniMaxMedia,
		Domains: []string{DomainVideo, DomainAudio}},
	{Driver: DriverVolcengine, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetVolcengineArk,
		Domains: []string{DomainChat, DomainVideo, DomainImage}},
	{Driver: DriverVolcengine, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetVolcengineOpenSpeech,
		Domains: []string{DomainAudio}},
	// qwen DashScope 行 2026-11-21 增 DomainEmbedding / DomainRerank（向量/
	// 重排拆分设计 §5：qwenDashScopeVocabulary 含 embeddings_json 与
	// rerank_json；rerank 全平台仅此一行）。
	{Driver: DriverQwen, AccountTypes: []string{AccountTypeAPIKey}, Preset: PresetQwenDashScope,
		Domains: []string{DomainChat, DomainVideo, DomainAudio, DomainEmbedding, DomainRerank}},
}

// ---------------------------------------------------------------------------
// 派生数据（45 连接组合与 60 chat 域单 mode 组合的唯一来源）
// ---------------------------------------------------------------------------

// ConnectorCombo 是一个允许的连接组合（设计 §1.1 五元组 + driver/preset 投影字段）。
// OAuthType/Surface 为空字符串时等价于数据库 SQL NULL；Vendor 恒为非空（registry
// 只注册九家真实厂商）。
type ConnectorCombo struct {
	// Driver 是 connection_driver_code。
	Driver string
	// Vendor 是 driver 绑定的真实厂商，恒为非空。
	Vendor string
	// AccountType 是账户类型。
	AccountType string
	// OAuthType 是 google_oauth 行的 oauth type；其余行为空字符串（SQL NULL）。
	OAuthType string
	// Preset 是 connection_preset_code。
	Preset string
	// Surface 是 preset 绑定的协议面；纯媒体 preset 为空字符串（SQL NULL）。
	Surface string
	// Domain 是 capability domain。
	Domain string
}

// EndpointModeCombo 是 ConnectorCombo 的单 mode 展开：一个连接组合允许的每个
// endpoint mode 各一条。2026-11-21 五域退役批起只展开 chat 域连接组合
// （声明面收窄为 chat 域，60 条）；五域连接组合保留在 ConnectorCombo 清单，
// 其探测形态集见 capabilityDomainLanes 五域 lane。
type EndpointModeCombo struct {
	// Driver/Vendor/AccountType/OAuthType/Preset/Surface/Domain 语义与 ConnectorCombo 相同。
	Driver      string
	Vendor      string
	AccountType string
	OAuthType   string
	Preset      string
	Surface     string
	Domain      string
	// Mode 是该组合允许的单个 endpoint mode。
	Mode string
	// AllowedBaseSuffixes 是 preset 注册的 base path suffix 集合副本。
	AllowedBaseSuffixes []string
	// OperationTemplates 是 preset 注册的 operation path template 集合副本。
	OperationTemplates []string
}

var (
	connectorDriverRecordIndex = buildDriverRecordIndex(connectorDriverRecords)
	connectorPresetRecordIndex = buildPresetRecordIndex(connectorPresetRecords)
	// connectorPresetProfileIndex 是 ProfileID → preset 的逆向索引；ProfileID
	// 在 init 期校验非空且唯一。
	connectorPresetProfileIndex = buildPresetProfileIndex(connectorPresetRecords)
)

var (
	// connectorCombos 是 45 条允许连接组合的排序稳定清单。
	connectorCombos = buildConnectorCombos()
	// endpointModeCombos 是 60 条 chat 域单 mode 组合的排序稳定清单
	//（五域退役批起声明面仅 chat 域）。
	endpointModeCombos = buildEndpointModeCombos()
	// connectorComboIndex 是五元组判定索引。
	connectorComboIndex = buildConnectorComboIndex(connectorCombos)
	// registryCanonicalJSON 是 fingerprint 的 canonical 输入（设计 §1.1 :56）。
	registryCanonicalJSON = buildRegistryCanonicalJSON(endpointModeCombos)
)

func buildDriverRecordIndex(records []connectorDriverRecord) map[string]connectorDriverRecord {
	index := make(map[string]connectorDriverRecord, len(records))
	for _, record := range records {
		index[record.Code] = record
	}
	return index
}

func buildPresetRecordIndex(records []connectorPresetRecord) map[string]connectorPresetRecord {
	index := make(map[string]connectorPresetRecord, len(records))
	for _, record := range records {
		index[record.Code] = record
	}
	return index
}

func buildPresetProfileIndex(records []connectorPresetRecord) map[string]connectorPresetRecord {
	index := make(map[string]connectorPresetRecord, len(records))
	for _, record := range records {
		if record.ProfileID == "" {
			panic("connector registry: preset " + record.Code + " 缺少 ProfileID")
		}
		if existing, ok := index[record.ProfileID]; ok {
			panic("connector registry: ProfileID " + record.ProfileID + " 同时登记在 " + existing.Code + " 与 " + record.Code)
		}
		index[record.ProfileID] = record
	}
	return index
}

// PresetDefaultBaseURL 返回 preset 注册的 nullable default_base_url（设计
// :58-80 的 14 值表）。语义与 record 字段一致：只用于草稿缺省回退、迁移
// fallback、seed 和 UI 初始值，不覆盖 API 明确提交的 baseUrl；未知 preset
// 返回空串。
func PresetDefaultBaseURL(preset string) string {
	if record, ok := connectorPresetRecordIndex[preset]; ok {
		return record.DefaultBaseURL
	}
	return ""
}

// HasConnectionPreset 判定 preset code 是否已在 registry 注册。调用方用它在
// 返回 preset 前确认取值来自注册表，避免写入历史或臆造的 preset 字面量。
func HasConnectionPreset(preset string) bool {
	_, ok := connectorPresetRecordIndex[preset]
	return ok
}

// PresetProfileID 返回 preset 唯一对应的历史 provider_protocol_profile_id。
// 该映射只存在于 registry：管理面档案身份、探针目录与草稿链反查都从这里派生。
func PresetProfileID(preset string) (string, bool) {
	record, ok := connectorPresetRecordIndex[preset]
	if !ok || record.ProfileID == "" {
		return "", false
	}
	return record.ProfileID, true
}

// PresetForProfileID 是 PresetProfileID 的逆向查询；未知 profile 返回 false。
func PresetForProfileID(profileID string) (string, bool) {
	record, ok := connectorPresetProfileIndex[profileID]
	if !ok {
		return "", false
	}
	return record.Code, true
}

// PresetProtocolSurface 返回 preset 绑定的协议面；纯媒体 preset 返回空串与
// true，未知 preset 返回 false。
func PresetProtocolSurface(preset string) (string, bool) {
	record, ok := connectorPresetRecordIndex[preset]
	if !ok {
		return "", false
	}
	return record.Surface, true
}

// BasePathValidationTemplates 返回凭据域 base_url 路径校验使用的操作模板
// 并集副本（上游 Base URL 版本根语义 v2 R8）：三个公共协议面（openai_v1、
// anthropic_v1、gemini_v1beta）已去版本前缀的 operation template 全集。
// 凭据域校验无 preset 上下文，按协议面全集判定；连接域校验使用各 preset
// 自己的 OperationPathTemplates（EndpointModeCombo 投影，qwen 保持全路径），
// 不消费本并集。AllowedBasePathSuffixes 自 R8 起不再参与任何写面判定。
func BasePathValidationTemplates() []string {
	union := make([]string, 0, len(openAIOperationTemplates)+len(anthropicOperationTemplates)+len(geminiNativeOperationTemplates))
	union = append(union, openAIOperationTemplates...)
	union = append(union, anthropicOperationTemplates...)
	union = append(union, geminiNativeOperationTemplates...)
	return union
}

// connectorComboLess 按 driver、account type、oauth type、preset、domain 字典序比较。
func connectorComboLess(a, b ConnectorCombo) bool {
	if a.Driver != b.Driver {
		return a.Driver < b.Driver
	}
	if a.AccountType != b.AccountType {
		return a.AccountType < b.AccountType
	}
	if a.OAuthType != b.OAuthType {
		return a.OAuthType < b.OAuthType
	}
	if a.Preset != b.Preset {
		return a.Preset < b.Preset
	}
	return a.Domain < b.Domain
}

// endpointModeComboLess 在 connectorComboLess 之上追加 mode 字典序。
func endpointModeComboLess(a, b EndpointModeCombo) bool {
	if a.Driver != b.Driver {
		return a.Driver < b.Driver
	}
	if a.AccountType != b.AccountType {
		return a.AccountType < b.AccountType
	}
	if a.OAuthType != b.OAuthType {
		return a.OAuthType < b.OAuthType
	}
	if a.Preset != b.Preset {
		return a.Preset < b.Preset
	}
	if a.Domain != b.Domain {
		return a.Domain < b.Domain
	}
	return a.Mode < b.Mode
}

func buildConnectorCombos() []ConnectorCombo {
	var combos []ConnectorCombo
	for _, row := range connectorComboRows {
		driver, ok := connectorDriverRecordIndex[row.Driver]
		if !ok {
			panic("connector registry: 组合行引用了未注册 driver " + row.Driver)
		}
		preset, ok := connectorPresetRecordIndex[row.Preset]
		if !ok {
			panic("connector registry: 组合行引用了未注册 preset " + row.Preset)
		}
		for _, accountType := range row.AccountTypes {
			oauthTypes := row.OAuthTypes
			if len(oauthTypes) == 0 {
				oauthTypes = []string{""}
			}
			for _, oauthType := range oauthTypes {
				for _, domain := range row.Domains {
					combos = append(combos, ConnectorCombo{
						Driver:      row.Driver,
						Vendor:      driver.Vendor,
						AccountType: accountType,
						OAuthType:   oauthType,
						Preset:      row.Preset,
						Surface:     preset.Surface,
						Domain:      domain,
					})
				}
			}
		}
	}
	sort.Slice(combos, func(i, j int) bool { return connectorComboLess(combos[i], combos[j]) })
	return combos
}

func buildEndpointModeCombos() []EndpointModeCombo {
	combos := make([]EndpointModeCombo, 0, 4*len(connectorCombos))
	for _, combo := range connectorCombos {
		// 2026-11-21 五域退役批（《AI账户上游接口能力设计》§3）：单 mode 组合
		// 只展开 chat 域连接——「上游接口能力」声明面仅 chat 域账户持有；
		// 五域组合保留在 connectorCombos（账户仍按六域创建），不产生声明行。
		if combo.Domain != DomainChat {
			continue
		}
		preset := connectorPresetRecordIndex[combo.Preset]
		for _, mode := range AllowedModes(combo.Domain, combo.Preset, combo.AccountType, combo.OAuthType) {
			combos = append(combos, EndpointModeCombo{
				Driver:              combo.Driver,
				Vendor:              combo.Vendor,
				AccountType:         combo.AccountType,
				OAuthType:           combo.OAuthType,
				Preset:              combo.Preset,
				Surface:             combo.Surface,
				Domain:              combo.Domain,
				Mode:                mode,
				AllowedBaseSuffixes: append([]string(nil), preset.AllowedBasePathSuffixes...),
				OperationTemplates:  append([]string(nil), preset.OperationPathTemplates...),
			})
		}
	}
	sort.Slice(combos, func(i, j int) bool { return endpointModeComboLess(combos[i], combos[j]) })
	return combos
}

func connectorComboKey(driver, accountType, oauthType, preset, domain string) string {
	return driver + "\x00" + accountType + "\x00" + oauthType + "\x00" + preset + "\x00" + domain
}

func buildConnectorComboIndex(combos []ConnectorCombo) map[string]struct{} {
	index := make(map[string]struct{}, len(combos))
	for _, combo := range combos {
		index[connectorComboKey(combo.Driver, combo.AccountType, combo.OAuthType, combo.Preset, combo.Domain)] = struct{}{}
	}
	return index
}

// ---------------------------------------------------------------------------
// 收窄规则与 AllowedModes（设计 §2.2）
// ---------------------------------------------------------------------------

// presetVocabulary 返回 preset 在指定 account type / oauth type 下收窄后的 mode 词表
// （设计 §2.2：AllowedModes = DomainLane(capability_domain) ∩ PresetVocabulary(...)）。
// 收窄只作用于真实 driver 的注册行：gpt.oauth 与 xai.oauth 收窄为 responses 双 mode；
// glm 两个 OpenAI 预设与 deepseek_anthropic_v1、glm_coding_anthropic_v1 各自收窄；
// gemini google_oauth 三种 oauth type 与 api_key 同词表，不按 oauth_type 再收窄。
// oauthType 参数当前不产生额外收窄，保留以对齐设计公式的入参形状。
func presetVocabulary(preset, accountType, oauthType string) map[string]struct{} {
	_ = oauthType
	record, ok := connectorPresetRecordIndex[preset]
	if !ok {
		return map[string]struct{}{}
	}
	vocabulary := record.Vocabulary
	switch {
	case accountType == AccountTypeOAuth && (preset == PresetGPTOpenAIV1 || preset == PresetXAIOpenAIV1):
		vocabulary = responsesOnlyVocabulary
	case preset == PresetGLMGeneralOpenAIV1 || preset == PresetGLMCodingOpenAIV1:
		vocabulary = glmOpenAINarrowedVocabulary
	case preset == PresetDeepSeekAnthropicV1 || preset == PresetGLMCodingAnthropicV1:
		vocabulary = messagesOnlyVocabulary
	}
	set := make(map[string]struct{}, len(vocabulary))
	for _, mode := range vocabulary {
		set[mode] = struct{}{}
	}
	return set
}

// AllowedModes 返回 DomainLane(domain) ∩ PresetVocabulary(preset, accountType, oauthType)，
// 按 ASCII 升序排序；未知域、未知 preset 或空交集返回空切片（设计 §2.2）。
// 2026-11-21 五域退役批起，声明校验入口仅 chat 域：写侧（创建播种/PATCH
// 严格校验/批量编辑/连接 preset modes 组合校验）与导入只对 chat 域账户消费
// 本函数；五域账户不声明 endpoint modes（revision 30 清洗存量），其域 lane
// 交集仅作为域探测形态集（健康检查/连通性探测选型）保留，本函数逻辑不变。
func AllowedModes(domain, preset, accountType, oauthType string) []string {
	lane, ok := capabilityDomainLanes[domain]
	if !ok {
		return []string{}
	}
	vocabulary := presetVocabulary(preset, accountType, oauthType)
	modes := make([]string, 0, len(lane))
	for _, mode := range lane {
		if _, ok := vocabulary[mode]; ok {
			modes = append(modes, mode)
		}
	}
	sort.Strings(modes)
	return modes
}

// ---------------------------------------------------------------------------
// 公开 API（设计 §1.1：三个项目绑定同一 tuple，不得复制允许集合）
// ---------------------------------------------------------------------------

// AllowedConnectorCombos 返回全部 45 个允许连接组合，
// 按 driver、account type、oauth type、preset、domain 的字典序稳定排序。
// 返回值是 registry 内部数据的只读视图，调用方不得修改。
func AllowedConnectorCombos() []ConnectorCombo {
	return connectorCombos
}

// AllowedEndpointModeCombos 返回全部 60 个 chat 域单 mode 组合，
// 按 connectorCombos 同一排序规则追加 mode 字典序。
// 返回值是 registry 内部数据的只读视图，调用方不得修改。
func AllowedEndpointModeCombos() []EndpointModeCombo {
	return endpointModeCombos
}

// IsAllowedConnectorCombo 判定五元组是否为 registry 允许的连接组合；
// oauthType 为空字符串表示 SQL NULL，未注册组合一律拒绝（设计 §1.1）。
func IsAllowedConnectorCombo(driver, accountType, oauthType, preset, domain string) bool {
	_, ok := connectorComboIndex[connectorComboKey(driver, accountType, oauthType, preset, domain)]
	return ok
}

// ConnectorComboVerdict 是笛卡尔积判定辅助，语义与 IsAllowedConnectorCombo 相同，
// 供外部遍历全组合空间（9 driver × 3 account type × 4 oauth 值 × 14 preset × 6 domain
// = 9072）时统计允许/拒绝结论。
func ConnectorComboVerdict(driver, accountType, oauthType, preset, domain string) (allowed bool) {
	return IsAllowedConnectorCombo(driver, accountType, oauthType, preset, domain)
}

// ComboDriverCounts 返回 45 条连接组合按 driver 的计数。
func ComboDriverCounts() map[string]int {
	counts := make(map[string]int, len(connectorCombos))
	for _, combo := range connectorCombos {
		counts[combo.Driver]++
	}
	return counts
}

// ModeComboDriverCounts 返回 60 条 chat 域单 mode 组合按 driver 的计数。
func ModeComboDriverCounts() map[string]int {
	counts := make(map[string]int, len(endpointModeCombos))
	for _, combo := range endpointModeCombos {
		counts[combo.Driver]++
	}
	return counts
}

// RegistryFingerprint 返回 registry 的 SHA-256 指纹（64 位小写 hex）。
// 计算方式（设计 §1.1 :56）：对 60 条 chat 域单 mode 元素组成的 UTF-8 compact JSON 数组的
// 原始 bytes 计算 SHA-256；数组元素按 ASCII 字典序排序；每个元素字段顺序固定为
// driver、vendor、accountType、oauthType、preset、surface、domain、mode、
// allowedBaseSuffixes、operationTemplates、defaultBaseUrl；oauthType/surface
// 为空时输出 JSON null（九家真实厂商使 vendor 恒非空）；allowedBaseSuffixes 与
// operationTemplates 按 ASCII 排序；defaultBaseUrl 是标量，按注册表 canonical
// bytes 原样写入，不参与排序，空串输出 JSON null（设计 :81）；分隔紧凑（无空格、无缩进）。
func RegistryFingerprint() string {
	sum := sha256.Sum256([]byte(registryCanonicalJSON))
	return hex.EncodeToString(sum[:])
}

// registryFingerprintElement 是 canonical JSON 的单元素 struct；
// 字段声明顺序即序列化顺序，必须与设计 §1.1 :56 固定格式逐字段一致。
type registryFingerprintElement struct {
	Driver              string   `json:"driver"`
	Vendor              *string  `json:"vendor"`
	AccountType         string   `json:"accountType"`
	OAuthType           *string  `json:"oauthType"`
	Preset              string   `json:"preset"`
	Surface             *string  `json:"surface"`
	Domain              string   `json:"domain"`
	Mode                string   `json:"mode"`
	AllowedBaseSuffixes []string `json:"allowedBaseSuffixes"`
	OperationTemplates  []string `json:"operationTemplates"`
	// DefaultBaseURL 是标量尾字段（设计 :56/:81）：按 canonical bytes 原样
	// 写入、不参与排序；空串经 nullableJSONString 输出 JSON null。
	DefaultBaseURL *string `json:"defaultBaseUrl"`
}

func nullableJSONString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// buildRegistryCanonicalJSON 生成 fingerprint 的 canonical 紧凑 JSON 数组文本。
func buildRegistryCanonicalJSON(modeCombos []EndpointModeCombo) string {
	elements := make([]string, 0, len(modeCombos))
	for _, combo := range modeCombos {
		preset := connectorPresetRecordIndex[combo.Preset]
		suffixes := append([]string(nil), combo.AllowedBaseSuffixes...)
		sort.Strings(suffixes)
		templates := append([]string(nil), combo.OperationTemplates...)
		sort.Strings(templates)
		raw, err := json.Marshal(registryFingerprintElement{
			Driver:              combo.Driver,
			Vendor:              nullableJSONString(combo.Vendor),
			AccountType:         combo.AccountType,
			OAuthType:           nullableJSONString(combo.OAuthType),
			Preset:              combo.Preset,
			Surface:             nullableJSONString(combo.Surface),
			Domain:              combo.Domain,
			Mode:                combo.Mode,
			AllowedBaseSuffixes: suffixes,
			OperationTemplates:  templates,
			DefaultBaseURL:      nullableJSONString(preset.DefaultBaseURL),
		})
		if err != nil {
			// registry 数据只含 string 与 []string，序列化失败属于不可恢复的注册表错误。
			panic("connector registry: fingerprint 元素序列化失败: " + err.Error())
		}
		elements = append(elements, string(raw))
	}
	sort.Strings(elements)
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for i, element := range elements {
		if i > 0 {
			buffer.WriteByte(',')
		}
		buffer.WriteString(element)
	}
	buffer.WriteByte(']')
	return buffer.String()
}
