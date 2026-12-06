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
//     依据）；2026-11-30 Kimi（moonshot）接入批新增第十家厂商与两个窄词表
//     preset；同批 OAuth 退场与账户类型维度删除批（PLAN-20261130T030430596Z）
//     删除全部 OAuth 连接行与 `glm_coding_openai_v1`，连接组合收敛为 32；
//     2026-11-30 账户协议面选择改造批（PLAN-20261130T145141056129Z）新增
//     面声明表，xai_openai_v1 / deepseek_openai_v1 的 Responses 面曾退役
//     （各自移除 responses 对；xai 非 chat lane 不变，deepseek 收敛为
//     chat 对），chat 域单 mode 组合收敛为 35；2026-12-01
//     官方文档放宽批按官方文档恢复 deepseek 等厂商的 Responses 面，单 mode
//     组合 35→57；同日后补 xAI 取证批（官方 xai-sdk-ts 已覆盖 Responses
//     API：client.responses.create / stream / 按 ID 检索）恢复
//     xai_openai_v1 的 Responses 面，单 mode 组合 57→59
//     （派生计数由本文件单一来源生成）；
//   - §1（:95）的公共协议面 upstream operation template 清单（OpenAI 16 条、Anthropic 2 条、Gemini native 8 条）；
//   - §2.2 的域 lane（chat 13、embedding 1、rerank 1、video 4、audio 7、
//     image 1）、preset 词表（8 行）与 driver 收窄规则。2026-11-20 向量/重排
//     协议补齐批：openAIVocabulary 与 qwenDashScopeVocabulary 追加新 mode
//     （qwen 两项、OpenAI 族一项）；volcengine ark 标准 /api/v3/embeddings
//     对其现役向量行不可用，词表不扩。
//
// 45 连接组合与 72 chat 单 mode 组合必须由本文件的组合行 + 词表 + 域 lane +
// 收窄规则推导，禁止另建第二份手写清单互相对账（设计 §1.1「计数来源和阻断
// 规则」）。
//
// 2026-12-02 账户去供应商化批（《账户去供应商化与多协议支持》§2.3）：新增
// generic 厂商/driver 与三个 generic preset（openai / anthropic / gemini
// 协议族各一，Base URL 用户自填），组合 37→45、chat 单 mode 组合 59→72。
// generic 与十家真实厂商同权注册（vendor 非空、driver 凭据键同格式），但
// 不提供默认 Base URL 与默认支持模型；管理面新建账户缺省走 generic。
//
// 2026-11 裁决：registry 只注册真实厂商（2026-11-30 起十家：gpt/xai/deepseek/
// anthropic/gemini/glm/minimax/volcengine/qwen/moonshot），不再提供 generic_http
// 通用连接器与三条 generic preset；vendor_code 在所有注册行均为非 NULL。
// 2026-12-02 起「真实厂商」口径扩展为十家真实厂商 + generic 通用中转（用户
// 自填 Base URL 的中转站连接，不是 generic_http 旧通用连接器形态）。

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

// 真实厂商标识（设计 §1 身份表，2026-12-02 起 10 家真实厂商 + generic
// 通用中转；未知厂商在数据库中为 SQL NULL）。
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
	VendorMoonshot   = "moonshot"
	// VendorGeneric 是 2026-12-02 通用中转账户的厂商标识：用户自填 Base URL +
	// API Key 的中转站连接，供应商不再作为账户创建维度。它不是已退役的
	// generic_http 通用连接器（那是不绑定厂商的任意协议连接）。
	VendorGeneric = "generic"
)

// 连接 driver 标识（connection_driver_code，设计 §1 身份表）：
// 2026-12-02 起 10 家真实厂商 driver + generic 通用 driver，与 vendors 表
// 一一对应。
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
	DriverMoonshot   = "moonshot"
	// DriverGeneric 是通用中转 driver；凭据为单一 API Key。
	DriverGeneric = "generic"
)

// 协议面标识（protocol_surface_code，设计 §1 身份表，恰好 3 个值）。
const (
	SurfaceOpenAIV1     = "openai_v1"
	SurfaceAnthropicV1  = "anthropic_v1"
	SurfaceGeminiV1Beta = "gemini_v1beta"
)

// 协议族（账户唯一的协议选择维度；由 preset 的 Surface 派生）。
//   - openai：OpenAI Chat/Responses 兼容面；
//   - anthropic：Anthropic Messages 面；
//   - gemini：Gemini 原生 generateContent 面；
//   - media：纯媒体连接（视频/音频/图像，preset Surface 为空）。
//
// 协议族不是协议面（surface）：同一协议族可包含多个 preset（如 DeepSeek 的
// OpenAI 与 Anthropic 两档分属两个族），但同一 (vendor, domain, family)
// 必须唯一确定一个 preset。
const (
	ProtocolFamilyOpenAI    = "openai"
	ProtocolFamilyAnthropic = "anthropic"
	ProtocolFamilyGemini    = "gemini"
	ProtocolFamilyMedia     = "media"
)

// 协议面（protocol face）标识：账户创建时可选的真实 API 面词表，恰好 4 个
// 值（仅 chat 域支持面锁定；五域不锁面）。字符串值与 shared/platform 的
// endpoint family 枚举同名；contracts 不 import 业务包，因此在此自行定义。
// 协议面不是协议族，也不是 preset 的 protocol_surface：面锁定是账户级 mode
// 收窄，协议身份仍由 preset surface 派生。
const (
	ProtocolFaceChatCompletions = "chat_completions"
	ProtocolFaceResponses       = "responses"
	ProtocolFaceMessages        = "messages"
	ProtocolFaceGenerateContent = "generate_content"
)

// ProtocolFace 是一个可选协议面及其显示名；Code 是账户 protocol_face 的
// 落库值与 API 载荷值。
type ProtocolFace struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// 认证策略引用键（设计 §1.1 :58 preset record 的认证策略引用）。
// 真实厂商 preset 不重复定义认证，由各自 driver 实现，因此全部 preset 统一
// 引用 driver_defined。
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

// 连接预设标识（connection_preset_code，设计 §1.1 注册表，2026-12-02 起
// 恰好 23 个值：20 个真实厂商 preset + 3 个 generic 通用中转 preset）。
const (
	PresetGPTOpenAIV1            = "gpt_openai_v1"
	PresetXAIOpenAIV1            = "xai_openai_v1"
	PresetDeepSeekOpenAIV1       = "deepseek_openai_v1"
	PresetDeepSeekAnthropicV1    = "deepseek_anthropic_v1"
	PresetAnthropicV1            = "anthropic_v1"
	PresetAnthropicOpenAIV1      = "anthropic_openai_v1"
	PresetGeminiOpenAIChatV1Beta = "gemini_openai_chat_v1beta"
	PresetGeminiNativeV1Beta     = "gemini_native_v1beta"
	PresetGLMGeneralOpenAIV1     = "glm_general_openai_v1"
	PresetGLMCodingAnthropicV1   = "glm_coding_anthropic_v1"
	PresetMiniMaxMedia           = "minimax_media"
	PresetMiniMaxOpenAIV1        = "minimax_openai_v1"
	PresetMiniMaxAnthropicV1     = "minimax_anthropic_v1"
	PresetVolcengineArk          = "volcengine_ark"
	PresetVolcengineOpenSpeech   = "volcengine_openspeech"
	PresetVolcengineAnthropicV1  = "volcengine_anthropic_v1"
	PresetQwenDashScope          = "qwen_dashscope"
	PresetQwenAnthropicV1        = "qwen_anthropic_v1"
	PresetMoonshotOpenAIV1       = "moonshot_openai_v1"
	PresetMoonshotAnthropicV1    = "moonshot_anthropic_v1"
	// 2026-12-02 通用中转账户三个协议族 preset：Base URL 用户自填。
	PresetGenericOpenAIV1     = "generic_openai_v1"
	PresetGenericAnthropicV1  = "generic_anthropic_v1"
	PresetGenericGeminiV1Beta = "generic_gemini_v1beta"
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
// /v1beta、/api/v3 等）属于 base_url 版本根（R3）。2026-12-06 用户裁决废除
// qwen_dashscope 的 R6 origin 特例：base_url 统一版本根语义——对话/向量档
// 版本根 = https://dashscope.aliyuncs.com/compatible-mode/v1，重排/视频/音频
// 档版本根 = https://dashscope.aliyuncs.com/api/v1，模板一并去服务根前缀
// （/compatible-mode/v1、/api/v1），缺省按能力域投影
// （PresetDefaultBaseURLForDomain）；origin 裸根不再有 qwen 运行语义（存量
// 迁移另批处理）。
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

	// moonshotOpenAIOperationTemplates 是 moonshot_openai_v1 的窄模板清单
	//（Kimi OpenAI 兼容面只承接 chat 与 native responses；不复用 16 条公共
	// OpenAI 清单，避免把未取证/未授权的媒体与 embeddings 路径登记进来）。
	moonshotOpenAIOperationTemplates = []string{
		"POST /chat/completions",
		"POST /responses",
	}

	// moonshotAnthropicOperationTemplates 是 moonshot_anthropic_v1 的窄模板
	// 清单：官方 Messages 文档未列 count_tokens，Kimi 不登记
	// POST /messages/count_tokens。
	moonshotAnthropicOperationTemplates = []string{
		"POST /messages",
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
// /v1、volcengine /api/v3、qwen /compatible-mode/v1 与 /api/v1（2026-12-06
// 用户裁决废除 R6 origin 特例，见上）均属于 base_url 版本根。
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
	// §10.1/§11 两域共用的 DashScope 任务轮询 + OpenAI 兼容模式 chat +
	// 2026-11-20 向量/重排协议补齐批（兼容模式 embeddings 与原生 text-rerank
	// 服务路径）+ 2026-12-01 官方文档放宽批（兼容模式 responses，与 chat 同
	// 版本根，官方《通过 OpenAI Responses 调用 Qwen》文档登记）。
	// 2026-12-06 用户裁决废除 R6 origin 特例：模板统一去服务根前缀
	//（/compatible-mode/v1、/api/v1），base_url 由用户填版本根——对话/向量档
	// https://dashscope.aliyuncs.com/compatible-mode/v1，重排/视频/音频档
	// https://dashscope.aliyuncs.com/api/v1。
	qwenDashScopeOperationTemplates = []string{
		"POST /chat/completions",
		"POST /responses",
		"POST /embeddings",
		"POST /services/audio/asr/transcription",
		"POST /services/aigc/video-generation/video-synthesis",
		"POST /services/rerank/text-rerank/text-rerank",
		"GET /tasks/{task_id}",
	}
	// anthropicOpenAICompatOperationTemplates 是 anthropic_openai_v1 的窄模板
	// 清单（2026-12-01 官方文档放宽批）：官方 OpenAI SDK 兼容层只声明 core
	// chat completions 功能，不登记 /responses 或媒体路径。
	anthropicOpenAICompatOperationTemplates = []string{
		"POST /chat/completions",
	}
	// minimaxOpenAIChatOperationTemplates 是 minimax_openai_v1 的对话模板
	// 清单（官方 OpenAI 兼容 chat 与 OpenAI Responses 兼容端点各一条；
	// 不复用 16 条公共 OpenAI 清单，避免登记未取证的媒体/embeddings 路径）。
	minimaxOpenAIChatOperationTemplates = []string{
		"POST /chat/completions",
		"POST /responses",
	}
	// genericOpenAIOperationTemplates 是 generic_openai_v1 的模板清单（2026-12-02
	// 通用中转批）：OpenAI 兼容公共清单 16 条 + 中转站普遍实现的 Cohere 风格
	// `POST /rerank`（OpenAI 官方无重排面，故不进公共清单，只属于 generic
	// preset 的六域词表）。
	genericOpenAIOperationTemplates = append(append([]string{}, openAIOperationTemplates...), "POST /rerank")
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
		ModeChatJSON, ModeChatSSE,
		ModeResponsesJSON, ModeResponsesSSE,
		ModeImagesJSON,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
	}
	volcengineOpenSpeechVocabulary = []string{
		ModeAudioSpeech, ModeAudioTranscriptionJSON,
		ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel,
	}
	qwenDashScopeVocabulary = []string{
		ModeChatJSON, ModeChatSSE,
		ModeResponsesJSON, ModeResponsesSSE,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
		ModeAudioJobCreate, ModeAudioJobGet, ModeAudioJobContent, ModeAudioJobCancel,
		ModeEmbeddingsJSON, ModeRerankJSON,
	}

	// moonshotOpenAIVocabulary / moonshotAnthropicVocabulary 是 Kimi 两条
	// preset 的窄词表（docs/functions/Kimi账号接入.md §连接预设）：OpenAI 面
	// 只承接 chat_json/chat_sse/responses_json/responses_sse；Anthropic 面只
	// 承接 messages_json/messages_sse，不给 message_token_counting（官方
	// Messages 文档未列 count_tokens，是否可用待真实 Key 取证）。词表本身已
	// 窄，presetVocabulary 不需要新增收窄分支。
	moonshotOpenAIVocabulary = []string{
		ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE,
	}
	moonshotAnthropicVocabulary = []string{
		ModeMessagesJSON, ModeMessagesSSE,
	}
)

// driver 收窄词表（设计 §2.2 收窄规则）。OAuth 退场后不再有 responses-only
// 收窄；保留的收窄只服务 API Key preset 的窄词表。
var (
	// glmOpenAINarrowedVocabulary：glm_general_openai_v1 的收窄词表。
	// 2026-12-01 官方文档放宽批：加 responses 对（官方 Responses API 基址为
	// https://open.bigmodel.cn/api/v1，与 chat 的 /api/paas/v4 不同根，路由
	// 由 gateway chain driver 按 origin 特判拼接）。
	glmOpenAINarrowedVocabulary = []string{
		ModeChatJSON, ModeChatSSE,
		ModeResponsesJSON, ModeResponsesSSE,
		ModeVideoCreate, ModeVideoGet, ModeVideoContent, ModeVideoCancel,
		ModeAudioSpeech, ModeAudioTranscriptionJSON,
	}

	// messagesOnlyVocabulary：deepseek_anthropic_v1 与 glm_coding_anthropic_v1 的收窄词表。
	messagesOnlyVocabulary = []string{ModeMessagesJSON, ModeMessagesSSE}

	// deepseekOpenAIVocabulary：deepseek_openai_v1 的词表（2026-12-01 官方
	// 文档放宽批：官方 Responses API 已上线——POST {base}/responses，stateless、
	// 为 Codex 适配，2026-07-31 变更日志登记；官方无 image/audio/video 对话
	// 证据，词表只收 chat+responses 四值，不回 openAIVocabulary 全集）。
	deepseekOpenAIVocabulary = []string{
		ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE,
	}

	// anthropicOpenAICompatVocabulary：anthropic_openai_v1（官方 OpenAI SDK
	// 兼容层，文档 status: stable）的词表。兼容层只声明 core chat completions
	// 功能（官方原文「primarily intended to test and compare model
	// capabilities」），无 responses/embeddings/媒体证据，只收 chat 对。
	anthropicOpenAICompatVocabulary = []string{ModeChatJSON, ModeChatSSE}

	// minimaxOpenAIChatVocabulary：minimax_openai_v1 的对话词表（2026-12-01
	// 官方文档放宽批：官方 OpenAI 兼容 chat 与 OpenAI Responses 兼容端点均有
	// 文档，无 image/audio 对话证据，收 chat+responses 四值）。
	minimaxOpenAIChatVocabulary = []string{
		ModeChatJSON, ModeChatSSE, ModeResponsesJSON, ModeResponsesSSE,
	}

	// genericOpenAIVocabulary：generic_openai_v1 的六域词表（2026-12-02 通用
	// 中转批）= openAIVocabulary + rerank_json。中转站按 OpenAI 兼容形态承接
	// 向量/图像/音频/视频/重排；rerank 走 Cohere 风格 POST /rerank。
	genericOpenAIVocabulary = append(append([]string{}, openAIVocabulary...), ModeRerankJSON)

	// xai_openai_v1 不再有独立窄词表：官方 TypeScript SDK（xai-sdk-ts）已
	// 明确覆盖 Responses API（client.responses.create、stream: true、
	// store/按 ID 检索），2026-12-01 后补取证批回退到 openAIVocabulary。
)

// ---------------------------------------------------------------------------
// driver record（设计 §1.1 driver 维度与 §1 :58 的 credential_schema_key 要求）
// ---------------------------------------------------------------------------

// connectorDriverRecord 描述一个 connection driver 的身份与凭据注册事实。
type connectorDriverRecord struct {
	// Code 是 connection_driver_code。
	Code string
	// Vendor 是 driver 绑定的真实厂商；registry 只注册真实厂商，恒为非空。
	Vendor string
	// CredentialSchemaKey 是 API Key 凭据校验器的稳定键（driver + ".api_key"）。
	CredentialSchemaKey string
}

var connectorDriverRecords = []connectorDriverRecord{
	{Code: DriverGPT, Vendor: VendorGPT, CredentialSchemaKey: "gpt.api_key"},
	{Code: DriverXAI, Vendor: VendorXAI, CredentialSchemaKey: "xai.api_key"},
	{Code: DriverDeepSeek, Vendor: VendorDeepSeek, CredentialSchemaKey: "deepseek.api_key"},
	{Code: DriverAnthropic, Vendor: VendorAnthropic, CredentialSchemaKey: "anthropic.api_key"},
	{Code: DriverGemini, Vendor: VendorGemini, CredentialSchemaKey: "gemini.api_key"},
	{Code: DriverGLM, Vendor: VendorGLM, CredentialSchemaKey: "glm.api_key"},
	{Code: DriverMiniMax, Vendor: VendorMiniMax, CredentialSchemaKey: "minimax.api_key"},
	{Code: DriverVolcengine, Vendor: VendorVolcengine, CredentialSchemaKey: "volcengine.api_key"},
	{Code: DriverQwen, Vendor: VendorQwen, CredentialSchemaKey: "qwen.api_key"},
	{Code: DriverMoonshot, Vendor: VendorMoonshot, CredentialSchemaKey: "moonshot.api_key"},
	// 2026-12-02 通用中转账户：单一 API Key 凭据，Base URL 用户自填。
	{Code: DriverGeneric, Vendor: VendorGeneric, CredentialSchemaKey: "generic.api_key"},
}

// ---------------------------------------------------------------------------
// preset record（设计 §1.1 preset 维度与 §2.2 preset 词表）
// ---------------------------------------------------------------------------

// connectorPresetRecord 描述一个 connection preset 的协议、URL、认证与词表注册事实
// （设计 §1.1 :58：每个 preset record 必须同时包含 operation_path_templates[]、
// allowed_base_path_suffixes[]、认证策略引用、URL builder key、协议面和完整 mode 集合，
// 以及 nullable default_base_url，见设计 :58-80 的 15 值表）。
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
	// fallback、seed 和 UI 初始值，不覆盖 API 明确提交的 baseUrl；十家真实厂商的
	// 20 个 preset 均有固定上游地址，请求方未提交 baseUrl 时按此回退。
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
	// anthropic_openai_v1（2026-12-01 官方文档放宽批）：官方 OpenAI SDK 兼容层
	//（文档 status: stable），base_url=https://api.anthropic.com/v1/，认证走
	// Authorization: Bearer（兼容层 authorization 头全支持；由 driver 按 preset
	// 选择 Bearer，与 anthropic_v1 的 x-api-key 区分）。
	{Code: PresetAnthropicOpenAIV1, ProfileID: "profile_anthropic_openai_v1", URLBuilderKey: PresetAnthropicOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.anthropic.com/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOpenAICompatOperationTemplates,
		Vocabulary:              anthropicOpenAICompatVocabulary},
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
	// minimax 对话域两档（2026-12-01 官方文档放宽批）：官方当前文档域名为
	// api.minimax.cn（国内）/api.minimax.io（海外），国内站为对话 preset 默认；
	// media preset 的 api.minimax.chat 旧域名漂移另行核实（T266），本批不动。
	// OpenAI 档 chat/responses 同 base；Anthropic 档 base=/anthropic 版本根
	//（认证 x-api-key/Bearer 官方二选一，沿用 anthropic driver 默认 x-api-key）。
	{Code: PresetMiniMaxOpenAIV1, ProfileID: "profile_minimax_chat_openai_v1", URLBuilderKey: PresetMiniMaxOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.minimax.cn/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  minimaxOpenAIChatOperationTemplates,
		Vocabulary:              minimaxOpenAIChatVocabulary},
	{Code: PresetMiniMaxAnthropicV1, ProfileID: "profile_minimax_anthropic_v1", URLBuilderKey: PresetMiniMaxAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://api.minimax.cn/anthropic/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetVolcengineArk, ProfileID: "profile_volcengine_openai_v1", URLBuilderKey: PresetVolcengineArk, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://ark.cn-beijing.volces.com/api/v3",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  volcengineArkOperationTemplates,
		Vocabulary:              volcengineArkVocabulary},
	// volcengine_anthropic_v1（2026-12-01 官方文档放宽批）：方舟 Anthropic
	// 风格 Messages 端点在 /api/compatible 版本根（与 ark 的 /api/v3 不同根），
	// 认证 x-api-key（Claude Code 指南的 ANTHROPIC_AUTH_TOKEN 暗示 Bearer 可用，
	// 未取证不作为默认）。官方有 count_tokens 端点文档，词表用完整 anthropic
	// 三值。
	{Code: PresetVolcengineAnthropicV1, ProfileID: "profile_volcengine_anthropic_v1", URLBuilderKey: PresetVolcengineAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://ark.cn-beijing.volces.com/api/compatible/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetVolcengineOpenSpeech, ProfileID: "profile_volcengine_openspeech_v1", URLBuilderKey: PresetVolcengineOpenSpeech, AuthStrategyKey: AuthStrategyDriverDefined, Surface: "",
		DefaultBaseURL:          "https://openspeech.bytedance.com",
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  volcengineOpenSpeechOperationTemplates,
		Vocabulary:              volcengineOpenSpeechVocabulary},
	// 2026-12-06 用户裁决废除 R6 origin 特例：DefaultBaseURL = 对话/向量档
	// 版本根（compatible-mode/v1，qwenDashScopeOpenAICompatBaseURL）；video/
	// audio/rerank 档缺省由 PresetDefaultBaseURLForDomain 投影为 api/v1 版本
	// 根（qwenDashScopeNativeBaseURL）。AllowedBasePathSuffixes 自 R8 起不参与
	// 写面判定（数据保留）：现行口径下 compatible-mode 与 api/v1 服务根均为
	// 合法版本根。
	{Code: PresetQwenDashScope, ProfileID: "profile_qwen_openai_v1", URLBuilderKey: PresetQwenDashScope, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          qwenDashScopeOpenAICompatBaseURL,
		AllowedBasePathSuffixes: []string{"", "/compatible-mode/v1"},
		OperationPathTemplates:  qwenDashScopeOperationTemplates,
		Vocabulary:              qwenDashScopeVocabulary},
	// qwen_anthropic_v1（2026-12-01 官方文档放宽批）：百炼 Anthropic 兼容端点
	//（/apps/anthropic，官方「仅提供 Messages 接口」，无 count_tokens，
	// x-api-key/Authorization Bearer 二选一——沿用 anthropic driver 默认
	// x-api-key）。base 按版本根惯例登记 /apps/anthropic/v1。
	{Code: PresetQwenAnthropicV1, ProfileID: "profile_qwen_anthropic_v1", URLBuilderKey: PresetQwenAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://dashscope.aliyuncs.com/apps/anthropic/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  []string{"POST /messages"},
		Vocabulary:              messagesOnlyVocabulary},
	// Kimi（moonshot）两档均同族直连，只承接 chat 域；OpenAI 面 base_url 为
	// 版本根 https://api.moonshot.cn/v1，Anthropic 面为
	// https://api.moonshot.cn/anthropic/v1（认证为 Bearer，由 driver 实现）。
	{Code: PresetMoonshotOpenAIV1, ProfileID: "profile_moonshot_openai_v1", URLBuilderKey: PresetMoonshotOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		DefaultBaseURL:          "https://api.moonshot.cn/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  moonshotOpenAIOperationTemplates,
		Vocabulary:              moonshotOpenAIVocabulary},
	{Code: PresetMoonshotAnthropicV1, ProfileID: "profile_moonshot_anthropic_v1", URLBuilderKey: PresetMoonshotAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		DefaultBaseURL:          "https://api.moonshot.cn/anthropic/v1",
		AllowedBasePathSuffixes: []string{"", "/v1"},
		OperationPathTemplates:  moonshotAnthropicOperationTemplates,
		Vocabulary:              moonshotAnthropicVocabulary},
	// 2026-12-02 通用中转账户三档（《账户去供应商化与多协议支持》§2.3）：Base
	// URL 用户自填（DefaultBaseURL 为空），连接写面按站点根派生版本根——OpenAI /
	// Anthropic 族 + /v1、Gemini 族 + /v1beta。generic_openai_v1 承接六域（媒体
	// 与向量/重排按 OpenAI 兼容形态），另两档只承接 chat 域。
	{Code: PresetGenericOpenAIV1, ProfileID: "profile_generic_openai_v1", URLBuilderKey: PresetGenericOpenAIV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceOpenAIV1,
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  genericOpenAIOperationTemplates,
		Vocabulary:              genericOpenAIVocabulary},
	{Code: PresetGenericAnthropicV1, ProfileID: "profile_generic_anthropic_v1", URLBuilderKey: PresetGenericAnthropicV1, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceAnthropicV1,
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  anthropicOperationTemplates,
		Vocabulary:              anthropicVocabulary},
	{Code: PresetGenericGeminiV1Beta, ProfileID: "profile_generic_gemini_v1beta", URLBuilderKey: PresetGenericGeminiV1Beta, AuthStrategyKey: AuthStrategyDriverDefined, Surface: SurfaceGeminiV1Beta,
		AllowedBasePathSuffixes: []string{""},
		OperationPathTemplates:  geminiNativeOperationTemplates,
		Vocabulary:              geminiNativeVocabulary},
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

var genericOpenAIConnectivityProbes = append(append([]ConnectorConnectivityProbe{}, openAIConnectivityProbes...),
	// 2026-12-02 通用中转批：中转站按 Cohere 风格 POST /rerank 承接重排。
	ConnectorConnectivityProbe{EndpointMode: ModeRerankJSON, Method: "POST", PathTemplate: "/rerank", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
)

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

// qwenConnectivityProbes 的 PathTemplate 与 qwenDashScopeOperationTemplates
// 同口径去服务根前缀（2026-12-06 用户裁决废除 R6 origin 特例）：服务根随
// base_url 版本根填写，探针只登记版本根之后的操作路径。
var qwenConnectivityProbes = []ConnectorConnectivityProbe{
	{EndpointMode: ModeVideoCreate, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoGet, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoContent, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeVideoCancel, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCreate, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobGet, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobContent, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioJobCancel, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeAudioTranscriptionJSON, Method: "GET", PathTemplate: "/tasks/{probe_id}", BodyKind: ConnectivityBodyNone,
		ExpectedRejectionStatus: []int{400, 404}},
	{EndpointMode: ModeEmbeddingsJSON, Method: "POST", PathTemplate: "/embeddings", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
	{EndpointMode: ModeRerankJSON, Method: "POST", PathTemplate: "/services/rerank/text-rerank/text-rerank", BodyKind: ConnectivityBodyModelOnly,
		ExpectedRejectionStatus: []int{400, 422}},
}

var connectivityProbesByPreset = map[string][]ConnectorConnectivityProbe{
	PresetGPTOpenAIV1:         openAIConnectivityProbes,
	PresetXAIOpenAIV1:         openAIConnectivityProbes,
	PresetDeepSeekOpenAIV1:    openAIConnectivityProbes,
	PresetDeepSeekAnthropicV1: anthropicConnectivityProbes,
	PresetAnthropicV1:         anthropicConnectivityProbes,
	// 2026-12-01 官方文档放宽批五个新对话档均为 chat 域，人工测试与健康检查
	// 走真实模型探针（J1），与 moonshot/glm_coding_anthropic_v1 同形态，
	// 不登记连通性探测规格。
	PresetAnthropicOpenAIV1:      nil,
	PresetGeminiOpenAIChatV1Beta: nil,
	PresetGeminiNativeV1Beta:     geminiNativeConnectivityProbes,
	PresetGLMGeneralOpenAIV1:     openAIConnectivityProbes,
	PresetGLMCodingAnthropicV1:   nil,
	PresetMiniMaxMedia:           miniMaxConnectivityProbes,
	PresetMiniMaxOpenAIV1:        nil,
	PresetMiniMaxAnthropicV1:     anthropicConnectivityProbes,
	PresetVolcengineArk:          volcengineArkConnectivityProbes,
	PresetVolcengineOpenSpeech:   volcengineOpenSpeechConnectivityProbes,
	PresetVolcengineAnthropicV1:  anthropicConnectivityProbes,
	PresetQwenDashScope:          qwenConnectivityProbes,
	PresetQwenAnthropicV1:        nil,
	// Kimi 两条 preset 均为 chat 域，人工测试与健康检查走真实模型探针（J1），
	// 与 glm_coding_anthropic_v1 / gemini_openai_chat_v1beta 同形态，不登记
	// 连通性探测规格。
	PresetMoonshotOpenAIV1:    nil,
	PresetMoonshotAnthropicV1: nil,
	// 2026-12-02 通用中转批：媒体域通用账户按 OpenAI 兼容形态探测；chat 域
	// 通用账户走 J1 真实模型探针（不登记 chat mode 的连通性规格）。
	PresetGenericOpenAIV1:     genericOpenAIConnectivityProbes,
	PresetGenericAnthropicV1:  anthropicConnectivityProbes,
	PresetGenericGeminiV1Beta: geminiNativeConnectivityProbes,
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
// OAuth 退场与账户类型维度删除后，组合只由 driver、preset、domain 三个维度
// 决定；每个 driver 只有一个 API Key 凭据行。
type connectorComboRow struct {
	Driver  string
	Preset  string
	Domains []string
}

var connectorComboRows = []connectorComboRow{
	// gpt 2026-11-21 增 DomainEmbedding（向量/重排拆分设计 §5：OpenAI 族
	// 词表含 embeddings_json）。
	{Driver: DriverGPT, Preset: PresetGPTOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio, DomainImage, DomainEmbedding}},
	{Driver: DriverXAI, Preset: PresetXAIOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainImage}},
	{Driver: DriverDeepSeek, Preset: PresetDeepSeekOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverDeepSeek, Preset: PresetDeepSeekAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverAnthropic, Preset: PresetAnthropicV1,
		Domains: []string{DomainChat}},
	// 2026-12-01 官方文档放宽批：anthropic OpenAI SDK 兼容层 chat 档。
	{Driver: DriverAnthropic, Preset: PresetAnthropicOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverGemini, Preset: PresetGeminiOpenAIChatV1Beta,
		Domains: []string{DomainChat}},
	{Driver: DriverGemini, Preset: PresetGeminiNativeV1Beta,
		Domains: []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGLM, Preset: PresetGLMGeneralOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio}},
	{Driver: DriverGLM, Preset: PresetGLMCodingAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverMiniMax, Preset: PresetMiniMaxMedia,
		Domains: []string{DomainVideo, DomainAudio}},
	// 2026-12-01 官方文档放宽批：minimax 对话域两档（官方 OpenAI 兼容 chat/
	// responses 与 Anthropic 兼容 messages，矩阵 chat 域随本批开通）。
	{Driver: DriverMiniMax, Preset: PresetMiniMaxOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverMiniMax, Preset: PresetMiniMaxAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverVolcengine, Preset: PresetVolcengineArk,
		Domains: []string{DomainChat, DomainVideo, DomainImage}},
	{Driver: DriverVolcengine, Preset: PresetVolcengineOpenSpeech,
		Domains: []string{DomainAudio}},
	// 2026-12-01 官方文档放宽批：方舟 Anthropic 风格 Messages 档。
	{Driver: DriverVolcengine, Preset: PresetVolcengineAnthropicV1,
		Domains: []string{DomainChat}},
	// qwen DashScope 2026-11-21 增 DomainEmbedding / DomainRerank（向量/重排
	// 拆分设计 §5：qwenDashScopeVocabulary 含 embeddings_json 与 rerank_json；
	// rerank 全平台仅此一行）。
	{Driver: DriverQwen, Preset: PresetQwenDashScope,
		Domains: []string{DomainChat, DomainVideo, DomainAudio, DomainEmbedding, DomainRerank}},
	// 2026-12-01 官方文档放宽批：百炼 Anthropic 兼容 Messages 档。
	{Driver: DriverQwen, Preset: PresetQwenAnthropicV1,
		Domains: []string{DomainChat}},
	// Kimi（moonshot）只注册 chat 域，两条 preset 各一行。
	{Driver: DriverMoonshot, Preset: PresetMoonshotOpenAIV1,
		Domains: []string{DomainChat}},
	{Driver: DriverMoonshot, Preset: PresetMoonshotAnthropicV1,
		Domains: []string{DomainChat}},
	// 2026-12-02 通用中转批：generic_openai_v1 承接六域（chat + 五域，媒体按
	// OpenAI 兼容形态），另两档只承接 chat；三档共用用户填写的同一站点根。
	{Driver: DriverGeneric, Preset: PresetGenericOpenAIV1,
		Domains: []string{DomainChat, DomainVideo, DomainAudio, DomainImage, DomainEmbedding, DomainRerank}},
	{Driver: DriverGeneric, Preset: PresetGenericAnthropicV1,
		Domains: []string{DomainChat}},
	{Driver: DriverGeneric, Preset: PresetGenericGeminiV1Beta,
		Domains: []string{DomainChat}},
}

// ---------------------------------------------------------------------------
// 派生数据（45 连接组合与 72 chat 域单 mode 组合的唯一来源）
// ---------------------------------------------------------------------------

// ConnectorCombo 是一个允许的连接组合（driver × preset × domain）。
// Surface/ProtocolFamily 由 preset 派生；Vendor 恒为非空（registry 包含
// 十家真实厂商与 `generic` 通用中转）。
type ConnectorCombo struct {
	// Driver 是 connection_driver_code。
	Driver string
	// Vendor 是 driver 绑定的厂商（十家真实厂商或 `generic` 通用中转），恒为非空。
	Vendor string
	// Preset 是 connection_preset_code。
	Preset string
	// Surface 是 preset 绑定的协议面；纯媒体 preset 为空字符串（SQL NULL）。
	Surface string
	// ProtocolFamily 是由 Surface 派生的协议族（openai/anthropic/gemini/media）。
	ProtocolFamily string
	// Domain 是 capability domain。
	Domain string
}

// EndpointModeCombo 是 ConnectorCombo 的单 mode 展开：一个连接组合允许的每个
// endpoint mode 各一条。2026-11-21 五域退役批起只展开 chat 域连接组合
// （声明面收窄为 chat 域，59 条）；五域连接组合保留在 ConnectorCombo 清单，
// 其探测形态集见 capabilityDomainLanes 五域 lane。
type EndpointModeCombo struct {
	// Driver/Vendor/Preset/Surface/ProtocolFamily/Domain 语义与 ConnectorCombo 相同。
	Driver         string
	Vendor         string
	Preset         string
	Surface        string
	ProtocolFamily string
	Domain         string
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
	// endpointModeCombos 是 72 条 chat 域单 mode 组合的排序稳定清单
	//（五域退役批起声明面仅 chat 域）。
	endpointModeCombos = buildEndpointModeCombos()
	// connectorComboIndex 是三元组判定索引。
	connectorComboIndex = buildConnectorComboIndex(connectorCombos)
	// connectorProtocolFamilyIndex 是 (driver, domain, family) → preset 的
	// 唯一性索引；协议单选据此派生 preset。
	connectorProtocolFamilyIndex = buildProtocolFamilyIndex(connectorCombos)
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
// :58-80 的 16 值表）。语义与 record 字段一致：只用于草稿缺省回退、迁移
// fallback、seed 和 UI 初始值，不覆盖 API 明确提交的 baseUrl；未知 preset
// 返回空串。
func PresetDefaultBaseURL(preset string) string {
	if record, ok := connectorPresetRecordIndex[preset]; ok {
		return record.DefaultBaseURL
	}
	return ""
}

// qwen_dashscope 按能力域的缺省 base_url 版本根（2026-12-06 用户裁决废除
// R6 origin 特例）：对话/向量档走 OpenAI 兼容模式版本根，重排/视频/音频档
// 走 DashScope 原生服务版本根。
const (
	qwenDashScopeOpenAICompatBaseURL = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	qwenDashScopeNativeBaseURL       = "https://dashscope.aliyuncs.com/api/v1"
)

// PresetDefaultBaseURLForDomain 返回 preset × 能力域的缺省 base_url。语义与
// PresetDefaultBaseURL 一致（只用于草稿缺省回退、创建空值回退和 UI 初始值，
// 不覆盖 API 明确提交的 baseUrl）。qwen_dashscope 按域投影服务根版本根：
// DomainChat / DomainEmbedding → compatible-mode/v1，DomainVideo /
// DomainAudio / DomainRerank → api/v1；其余 preset、未知域与未知 preset 回落
// preset 级 PresetDefaultBaseURL（未知 preset 返回空串）。
func PresetDefaultBaseURLForDomain(preset, domain string) string {
	if preset == PresetQwenDashScope {
		switch domain {
		case DomainChat, DomainEmbedding:
			return qwenDashScopeOpenAICompatBaseURL
		case DomainVideo, DomainAudio, DomainRerank:
			return qwenDashScopeNativeBaseURL
		}
	}
	return PresetDefaultBaseURL(preset)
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
// 自己的 OperationPathTemplates（EndpointModeCombo 投影，模板已全部去服务
// 根前缀），不消费本并集。AllowedBasePathSuffixes 自 R8 起不再参与任何写面
// 判定。
func BasePathValidationTemplates() []string {
	union := make([]string, 0, len(openAIOperationTemplates)+len(anthropicOperationTemplates)+len(geminiNativeOperationTemplates))
	union = append(union, openAIOperationTemplates...)
	union = append(union, anthropicOperationTemplates...)
	union = append(union, geminiNativeOperationTemplates...)
	return union
}

// connectorComboLess 按 driver、preset、domain 字典序比较。
func connectorComboLess(a, b ConnectorCombo) bool {
	if a.Driver != b.Driver {
		return a.Driver < b.Driver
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
		family := ProtocolFamilyForSurface(preset.Surface)
		for _, domain := range row.Domains {
			combos = append(combos, ConnectorCombo{
				Driver:         row.Driver,
				Vendor:         driver.Vendor,
				Preset:         row.Preset,
				Surface:        preset.Surface,
				ProtocolFamily: family,
				Domain:         domain,
			})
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
		for _, mode := range AllowedModes(combo.Domain, combo.Preset) {
			combos = append(combos, EndpointModeCombo{
				Driver:              combo.Driver,
				Vendor:              combo.Vendor,
				Preset:              combo.Preset,
				Surface:             combo.Surface,
				ProtocolFamily:      combo.ProtocolFamily,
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

func connectorComboKey(driver, preset, domain string) string {
	return driver + "\x00" + preset + "\x00" + domain
}

func buildConnectorComboIndex(combos []ConnectorCombo) map[string]struct{} {
	index := make(map[string]struct{}, len(combos))
	for _, combo := range combos {
		index[connectorComboKey(combo.Driver, combo.Preset, combo.Domain)] = struct{}{}
	}
	return index
}

// buildProtocolFamilyIndex 建立 (driver, domain, protocolFamily) → preset 的
// 唯一索引。同一 vendor+domain 下同一协议族出现两个 preset 属于注册表歧义，
// 包初始化直接 panic；协议单选的 preset 派生只读本索引。
func buildProtocolFamilyIndex(combos []ConnectorCombo) map[string]string {
	index := make(map[string]string, len(combos))
	for _, combo := range combos {
		key := combo.Driver + "\x00" + combo.Domain + "\x00" + combo.ProtocolFamily
		if existing, ok := index[key]; ok && existing != combo.Preset {
			panic("connector registry: (" + combo.Driver + ", " + combo.Domain + ", " + combo.ProtocolFamily +
				") 同时解析到 preset " + existing + " 与 " + combo.Preset)
		}
		index[key] = combo.Preset
	}
	return index
}

// ProtocolFamilyForSurface 把协议面映射为协议族；纯媒体（空 surface）映射为
// media。未知 surface 返回空串，调用方必须 fail closed。
func ProtocolFamilyForSurface(surface string) string {
	switch surface {
	case SurfaceOpenAIV1:
		return ProtocolFamilyOpenAI
	case SurfaceAnthropicV1:
		return ProtocolFamilyAnthropic
	case SurfaceGeminiV1Beta:
		return ProtocolFamilyGemini
	case "":
		return ProtocolFamilyMedia
	default:
		return ""
	}
}

// ProtocolFamilyForPreset 返回 preset 的协议族；未知 preset 返回 false。
func ProtocolFamilyForPreset(preset string) (string, bool) {
	record, ok := connectorPresetRecordIndex[strings.TrimSpace(preset)]
	if !ok {
		return "", false
	}
	family := ProtocolFamilyForSurface(record.Surface)
	if family == "" {
		return "", false
	}
	return family, true
}

// ProtocolFamiliesForDriverDomain 返回该 driver × domain 允许的协议族（按
// registry 组合顺序去重）。前端协议单选直接消费本函数，禁止另建清单。
func ProtocolFamiliesForDriverDomain(driver, domain string) []string {
	families := []string{}
	seen := map[string]bool{}
	for _, combo := range connectorCombos {
		if combo.Driver != driver || combo.Domain != domain {
			continue
		}
		if combo.ProtocolFamily == "" || seen[combo.ProtocolFamily] {
			continue
		}
		seen[combo.ProtocolFamily] = true
		families = append(families, combo.ProtocolFamily)
	}
	return families
}

// PresetForDriverDomainFamily 返回 (driver, domain, protocolFamily) 唯一确定
// 的 preset；未注册组合返回 false。调用方不得自行按 surface 猜测 preset。
func PresetForDriverDomainFamily(driver, domain, family string) (string, bool) {
	preset, ok := connectorProtocolFamilyIndex[driver+"\x00"+domain+"\x00"+family]
	return preset, ok
}

// IsAllowedProtocolFamily 判定协议族是否为该 driver × domain 的注册组合。
func IsAllowedProtocolFamily(driver, domain, family string) bool {
	_, ok := PresetForDriverDomainFamily(driver, domain, family)
	return ok
}

// ---------------------------------------------------------------------------
// 收窄规则与 AllowedModes（设计 §2.2）
// ---------------------------------------------------------------------------

// presetVocabulary 返回 preset 收窄后的 mode 词表
// （设计 §2.2：AllowedModes = DomainLane(capability_domain) ∩ PresetVocabulary(preset)）。
// OAuth 退场后不再有账户类型维度；收窄只按 preset 的窄词表：
// glm_general_openai_v1、deepseek_anthropic_v1、glm_coding_anthropic_v1、
// deepseek_openai_v1（xai_openai_v1 已随 2026-12-01 后补取证批回退宽词表）。
func presetVocabulary(preset string) map[string]struct{} {
	record, ok := connectorPresetRecordIndex[preset]
	if !ok {
		return map[string]struct{}{}
	}
	vocabulary := record.Vocabulary
	switch preset {
	case PresetGLMGeneralOpenAIV1:
		vocabulary = glmOpenAINarrowedVocabulary
	case PresetDeepSeekAnthropicV1, PresetGLMCodingAnthropicV1:
		vocabulary = messagesOnlyVocabulary
	case PresetDeepSeekOpenAIV1:
		vocabulary = deepseekOpenAIVocabulary
	}
	set := make(map[string]struct{}, len(vocabulary))
	for _, mode := range vocabulary {
		set[mode] = struct{}{}
	}
	return set
}

// AllowedModes 返回 DomainLane(domain) ∩ PresetVocabulary(preset)，
// 按 ASCII 升序排序；未知域、未知 preset 或空交集返回空切片（设计 §2.2）。
// 2026-11-21 五域退役批起，声明校验入口仅 chat 域：写侧（创建播种/PATCH
// 严格校验/批量编辑/连接 preset modes 组合校验）与导入只对 chat 域账户消费
// 本函数；五域账户不声明 endpoint modes（revision 30 清洗存量），其域 lane
// 交集仅作为域探测形态集（健康检查/连通性探测选型）保留，本函数逻辑不变。
func AllowedModes(domain, preset string) []string {
	lane, ok := capabilityDomainLanes[domain]
	if !ok {
		return []string{}
	}
	vocabulary := presetVocabulary(preset)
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
// 协议声明（一个账户恰好一个协议的唯一来源）
// ---------------------------------------------------------------------------
//
// 2026-12-01 用户裁决：一个账户恰好一个协议（无「全部面」）——账户只有一个
// 检查模型与一种检查形态，多面账户无法被单一检查模型覆盖。协议分两类值：
//   - chat 域 4 个协议面：Chat Completions / Responses / Messages /
//     Gemini GenerateContent，由 preset 面声明表枚举；账户创建时选中的面把
//     account_endpoint_modes 收窄为该面的完整能力集（ProtocolFaceModes），
//     协议身份仍由 (vendor, domain, family) 唯一解析出的 preset surface 派生；
//   - 五域（video/audio/image/embedding/rerank）：协议由能力域唯一决定，面
//     code = 域名，不可选。
// accounts.protocol_face 全表非空，取值恒在这 9 个值之内（IsProtocolFace）。

// protocolFaceLabels 是 4 个 chat 协议面的显示名——协议全名（2026-12-01 用户
// 裁决：名称必须是完整协议名，不写 Chat 这类口语缩写；路径后缀不显示）。
var protocolFaceLabels = map[string]string{
	ProtocolFaceChatCompletions: "Chat Completions",
	ProtocolFaceResponses:       "Responses",
	ProtocolFaceMessages:        "Messages",
	ProtocolFaceGenerateContent: "Gemini GenerateContent",
}

// 五域协议面 code（= 能力域名）：accounts.protocol_face 对五域账户落此值。
const (
	ProtocolFaceVideo     = DomainVideo
	ProtocolFaceAudio     = DomainAudio
	ProtocolFaceImage     = DomainImage
	ProtocolFaceEmbedding = DomainEmbedding
	ProtocolFaceRerank    = DomainRerank
)

// protocolFaceModeFamily 是每个 chat 协议面包含的全部 endpoint mode（面的
// 完整能力集）。面决定路由：账户选中某个面后 account_endpoint_modes =
// AllowedModes(chat, preset) ∩ 该面 mode 集——单面档案（anthropic / gemini
// 原生）因此保留 message_token_counting / count_tokens / interactions 等
// 同一协议的附属能力；多面档案（同时声明 Chat Completions 与 Responses）
// 只保留所选协议的 mode。chat lane 13 个 mode 被 4 个面恰好划分完毕
// （validateProtocolFaceDeclarations 校验，无 mode 可归属两个协议）。
var protocolFaceModeFamily = map[string][]string{
	ProtocolFaceChatCompletions: {ModeChatJSON, ModeChatSSE},
	ProtocolFaceResponses:       {ModeResponsesJSON, ModeResponsesSSE},
	ProtocolFaceMessages:        {ModeMessagesJSON, ModeMessagesSSE, ModeMessageTokenCounting},
	ProtocolFaceGenerateContent: {
		ModeGenerateContentJSON, ModeGenerateContentSSE,
		ModeInteractionsJSON, ModeInteractionsSSE,
		ModeCountTokens, ModeEmbedContent,
	},
}

// protocolDomainFaceLabels 是五域协议面的显示名（域名即面 code），与前端能力域
// 文案 ACCOUNT_CAPABILITY_DOMAIN_LABELS 及菜单命名同口径（视频 / 音频 / 图像 /
// 向量 / 重排），避免投影与页面出现两套域名。
var protocolDomainFaceLabels = map[string]string{
	DomainVideo:     "视频",
	DomainAudio:     "音频",
	DomainImage:     "图像",
	DomainEmbedding: "向量",
	DomainRerank:    "重排",
}

// IsProtocolFace 判定 face 是否为 9 个合法 protocol_face 值之一
// （4 个 chat 协议面 + 5 个域名面）。
func IsProtocolFace(face string) bool {
	if _, ok := protocolFaceLabels[face]; ok {
		return true
	}
	_, ok := protocolDomainFaceLabels[face]
	return ok
}

// ProtocolFaceLabel 返回协议面显示名（chat 面 = 协议全名，五域 = 域中文名）；
// 未知面返回空串，调用方必须 fail closed。
func ProtocolFaceLabel(face string) string {
	if label, ok := protocolFaceLabels[face]; ok {
		return label
	}
	return protocolDomainFaceLabels[face]
}

// ProtocolFaceDomain 返回协议面所属能力域：chat 面恒 chat，五域面 = 域名；
// 未知面返回空串。
func ProtocolFaceDomain(face string) string {
	if _, ok := protocolFaceLabels[face]; ok {
		return DomainChat
	}
	if _, ok := protocolDomainFaceLabels[face]; ok {
		return face
	}
	return ""
}

// protocolFacesByPreset 是 chat 域 preset 的有序面声明表（preset → 面）。
// 顺序即创建表单下拉顺序（按声明顺序逐项，首项为账户缺省协议）。2026-12-01
// 官方文档放宽批：Responses 面按官方文档证据放宽到 deepseek/qwen/火山/GLM；
// 同日后补 xAI 取证批按官方 xai-sdk-ts 的 Responses API 覆盖（create /
// stream / 按 ID 检索）放宽 xai。Anthropic 官方 OpenAI SDK 兼容层以独立
// preset（anthropic_openai_v1）承载 chat 面。面 ∈ 词表由编译期校验保证
// （validateProtocolFaceDeclarations）。
var protocolFacesByPreset = map[string][]string{
	PresetGPTOpenAIV1:            {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetMoonshotOpenAIV1:       {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetMoonshotAnthropicV1:    {ProtocolFaceMessages},
	PresetDeepSeekAnthropicV1:    {ProtocolFaceMessages},
	PresetGLMCodingAnthropicV1:   {ProtocolFaceMessages},
	PresetAnthropicV1:            {ProtocolFaceMessages},
	PresetAnthropicOpenAIV1:      {ProtocolFaceChatCompletions},
	PresetXAIOpenAIV1:            {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetDeepSeekOpenAIV1:       {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetGLMGeneralOpenAIV1:     {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetGeminiOpenAIChatV1Beta: {ProtocolFaceChatCompletions},
	PresetQwenDashScope:          {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetQwenAnthropicV1:        {ProtocolFaceMessages},
	PresetVolcengineArk:          {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetVolcengineAnthropicV1:  {ProtocolFaceMessages},
	PresetMiniMaxOpenAIV1:        {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetMiniMaxAnthropicV1:     {ProtocolFaceMessages},
	PresetGeminiNativeV1Beta:     {ProtocolFaceGenerateContent},
	// 2026-12-02 通用中转批：三个协议族各一档，面声明与同族真实厂商一致。
	PresetGenericOpenAIV1:     {ProtocolFaceChatCompletions, ProtocolFaceResponses},
	PresetGenericAnthropicV1:  {ProtocolFaceMessages},
	PresetGenericGeminiV1Beta: {ProtocolFaceGenerateContent},
}

// ProtocolFacesForPresetDomain 返回 preset × domain 可选的协议面：
//   - chat 域按 preset 的面声明表返回（未知 preset 返回空切片，调用方必须
//     fail closed）；
//   - 五域（video/audio/image/embedding/rerank）返回单元素
//     [{Code: domain, Label: 域中文名}]——五域不锁面，无可枚举的子面；
//   - 其余未知域返回空切片。
//
// 返回值为独立副本，调用方可安全修改。
func ProtocolFacesForPresetDomain(preset, domain string) []ProtocolFace {
	if label, ok := protocolDomainFaceLabels[domain]; ok {
		return []ProtocolFace{{Code: domain, Label: label}}
	}
	if domain != DomainChat {
		return []ProtocolFace{}
	}
	declared, ok := protocolFacesByPreset[preset]
	if !ok {
		return []ProtocolFace{}
	}
	faces := make([]ProtocolFace, 0, len(declared))
	for _, code := range declared {
		faces = append(faces, ProtocolFace{Code: code, Label: protocolFaceLabels[code]})
	}
	return faces
}

// ProtocolFaceModes 返回 preset 在某个 chat 协议面上的完整能力集：
// AllowedModes(chat, preset) ∩ 该面 mode 集，ASCII 升序；未知面、未知
// preset 或空交集返回空切片（调用方必须 fail closed）。返回值为独立副本。
func ProtocolFaceModes(preset, face string) []string {
	family, ok := protocolFaceModeFamily[face]
	if !ok {
		return []string{}
	}
	allowed := make(map[string]bool)
	for _, mode := range AllowedModes(DomainChat, preset) {
		allowed[mode] = true
	}
	modes := make([]string, 0, len(family))
	for _, mode := range family {
		if allowed[mode] {
			modes = append(modes, mode)
		}
	}
	sort.Strings(modes)
	return modes
}

// ProtocolFaceSSEMode 返回 chat 协议面的流式对话形态（chat_sse / responses_sse /
// messages_sse / generate_content_sse）——账户健康检查形态落在所选面之外时的
// 确定性回落值；未知面或五域面返回空串。
func ProtocolFaceSSEMode(face string) string {
	switch face {
	case ProtocolFaceChatCompletions:
		return ModeChatSSE
	case ProtocolFaceResponses:
		return ModeResponsesSSE
	case ProtocolFaceMessages:
		return ModeMessagesSSE
	case ProtocolFaceGenerateContent:
		return ModeGenerateContentSSE
	default:
		return ""
	}
}

// DeriveGenericConnectionBaseURL 按协议族派生通用中转连接版本根：OpenAI /
// Anthropic 族（含五域媒体）→ 站点根 + /v1，Gemini 原生族 → 站点根 +
// /v1beta。写面只在创建/PATCH 时调用一次，运行时 URL 直拼契约不变。
func DeriveGenericConnectionBaseURL(siteRoot, family string) string {
	if family == ProtocolFamilyGemini {
		return strings.TrimRight(siteRoot, "/") + "/v1beta"
	}
	return strings.TrimRight(siteRoot, "/") + "/v1"
}

// GenericSiteRootFromConnectionBaseURL 是派生逆运算（读面/导出回显站点根）：
// 连接版本根去掉末尾 /v1beta 或 /v1。
func GenericSiteRootFromConnectionBaseURL(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	for _, suffix := range []string{"/v1beta", "/v1"} {
		if strings.HasSuffix(trimmed, suffix) {
			return strings.TrimSuffix(trimmed, suffix)
		}
	}
	return trimmed
}

// ProtocolFaceForMode 返回 chat endpoint mode 归属的协议面（init 校验每个
// chat lane mode 恰好归属一个面）；未知或非 chat mode 返回空串。
func ProtocolFaceForMode(mode string) string {
	for face, modes := range protocolFaceModeFamily {
		for _, candidate := range modes {
			if candidate == mode {
				return face
			}
		}
	}
	return ""
}

// protocolFaceReadOrder 是读面支持协议集合的固定输出顺序（账户去供应商化
// 与多协议支持计划 §5）：Chat Completions → Responses → Messages →
// Gemini GenerateContent。写面同一顺序用于缺省测试协议与稳定展示。
var protocolFaceReadOrder = []string{
	ProtocolFaceChatCompletions, ProtocolFaceResponses,
	ProtocolFaceMessages, ProtocolFaceGenerateContent,
}

// ProtocolFacesForPresetModes 返回 preset 已启用 modes 对应的支持协议集合
// （faces 按 protocolFaceReadOrder 固定顺序）：某个面只要有一个 mode 落在
// modes 内即视为支持（写面保证连接 modes = 所选面能力集并集）。未知 preset
// 或空集返回空切片。
func ProtocolFacesForPresetModes(preset string, modes []string) []string {
	enabled := make(map[string]bool, len(modes))
	for _, mode := range modes {
		enabled[strings.TrimSpace(mode)] = true
	}
	faces := make([]string, 0, len(protocolFaceReadOrder))
	for _, face := range protocolFaceReadOrder {
		if !IsDeclaredProtocolFace(preset, face) {
			continue
		}
		for _, mode := range ProtocolFaceModes(preset, face) {
			if enabled[mode] {
				faces = append(faces, face)
				break
			}
		}
	}
	return faces
}

// ProtocolFamilyForFace 把协议面映射为协议族（messages→anthropic、
// generate_content→gemini、chat_completions/responses→openai）；未知面返回
// 空串，调用方必须 fail closed。
func ProtocolFamilyForFace(face string) string {
	switch face {
	case ProtocolFaceMessages:
		return ProtocolFamilyAnthropic
	case ProtocolFaceGenerateContent:
		return ProtocolFamilyGemini
	case ProtocolFaceChatCompletions, ProtocolFaceResponses:
		return ProtocolFamilyOpenAI
	default:
		return ""
	}
}

// IsDeclaredProtocolFace 判定 face 是否属于 preset 在 chat 域声明的面；
// 创建/克隆写侧用它拒绝未声明的面（未知 preset 返回 false）。
func IsDeclaredProtocolFace(preset, face string) bool {
	for _, declared := range protocolFacesByPreset[preset] {
		if declared == face {
			return true
		}
	}
	return false
}

// validateProtocolFaceDeclarations 在包初始化时校验协议面表：
//   - protocolFaceModeFamily 恰好划分 chat lane：每个 chat mode 归属且仅归属
//     一个面（否则同一 mode 可被两个协议承接，路由归属不确定）；
//   - connectorCombos 中出现的每个 chat 域 preset 必须声明至少一个面；
//   - 反向不得登记无 chat 连接组合的 preset，声明项不得重复；
//   - 每个声明面必须有显示名，其在该 preset 上的完整能力集非空且是
//     AllowedModes("chat", preset) 的子集（不会写出词表外 mode）；
//   - preset 声明面的能力集并集必须覆盖其 AllowedModes 全集（不存在不属于
//     任何可选协议的 mode——单面档案不会因选面丢能力）。
func validateProtocolFaceDeclarations() {
	classified := make(map[string]bool)
	for face, modes := range protocolFaceModeFamily {
		if protocolFaceLabels[face] == "" {
			panic("connector registry: 面 mode 表登记了无显示名的协议面 " + face)
		}
		for _, mode := range modes {
			if classified[mode] {
				panic("connector registry: mode " + mode + " 同时归属多个协议面")
			}
			classified[mode] = true
		}
	}
	for _, mode := range capabilityDomainLanes[DomainChat] {
		if !classified[mode] {
			panic("connector registry: chat lane mode " + mode + " 未归属任何协议面")
		}
	}
	chatPresets := make(map[string]bool)
	for _, combo := range connectorCombos {
		if combo.Domain == DomainChat {
			chatPresets[combo.Preset] = true
		}
	}
	for preset := range chatPresets {
		if len(protocolFacesByPreset[preset]) == 0 {
			panic("connector registry: chat preset " + preset + " 缺少协议面声明")
		}
	}
	for preset, faces := range protocolFacesByPreset {
		if !chatPresets[preset] {
			panic("connector registry: 协议面声明表登记了无 chat 连接组合的 preset " + preset)
		}
		seen := make(map[string]bool, len(faces))
		allowed := make(map[string]bool)
		for _, mode := range AllowedModes(DomainChat, preset) {
			allowed[mode] = true
		}
		covered := make(map[string]bool)
		for _, face := range faces {
			if seen[face] {
				panic("connector registry: preset " + preset + " 重复声明协议面 " + face)
			}
			seen[face] = true
			modes := ProtocolFaceModes(preset, face)
			if len(modes) == 0 {
				panic("connector registry: preset " + preset + " 声明了未登记协议面 " + face)
			}
			for _, mode := range modes {
				if !allowed[mode] {
					panic("connector registry: preset " + preset + " 的面 " + face + " mode " + mode + " 不在 AllowedModes 内")
				}
				covered[mode] = true
			}
		}
		for mode := range allowed {
			if !covered[mode] {
				panic("connector registry: preset " + preset + " 的 mode " + mode + " 不属于任何声明协议面")
			}
		}
	}
}

func init() {
	validateProtocolFaceDeclarations()
}

// ---------------------------------------------------------------------------
// 公开 API（设计 §1.1：三个项目绑定同一 tuple，不得复制允许集合）
// ---------------------------------------------------------------------------

// AllowedConnectorCombos 返回全部 45 个允许连接组合，
// 按 driver、preset、domain 的字典序稳定排序。
// 返回值是 registry 内部数据的只读视图，调用方不得修改。
func AllowedConnectorCombos() []ConnectorCombo {
	return connectorCombos
}

// AllowedEndpointModeCombos 返回全部 72 个 chat 域单 mode 组合，
// 按 connectorCombos 同一排序规则追加 mode 字典序。
// 返回值是 registry 内部数据的只读视图，调用方不得修改。
func AllowedEndpointModeCombos() []EndpointModeCombo {
	return endpointModeCombos
}

// IsAllowedConnectorCombo 判定三元组是否为 registry 允许的连接组合；
// 未注册组合一律拒绝（设计 §1.1）。
func IsAllowedConnectorCombo(driver, preset, domain string) bool {
	_, ok := connectorComboIndex[connectorComboKey(driver, preset, domain)]
	return ok
}

// ConnectorComboVerdict 是笛卡尔积判定辅助，语义与 IsAllowedConnectorCombo 相同，
// 供外部遍历全组合空间（11 driver × 23 preset × 6 domain = 1518）时统计允许/拒绝结论。
func ConnectorComboVerdict(driver, preset, domain string) (allowed bool) {
	return IsAllowedConnectorCombo(driver, preset, domain)
}

// ComboDriverCounts 返回 45 条连接组合按 driver 的计数。
func ComboDriverCounts() map[string]int {
	counts := make(map[string]int, len(connectorCombos))
	for _, combo := range connectorCombos {
		counts[combo.Driver]++
	}
	return counts
}

// ModeComboDriverCounts 返回 72 条 chat 域单 mode 组合按 driver 的计数。
func ModeComboDriverCounts() map[string]int {
	counts := make(map[string]int, len(endpointModeCombos))
	for _, combo := range endpointModeCombos {
		counts[combo.Driver]++
	}
	return counts
}

// RegistryFingerprint 返回 registry 的 SHA-256 指纹（64 位小写 hex）。
// 计算方式（设计 §1.1 :56）：对 72 条 chat 域单 mode 元素组成的 UTF-8 compact JSON 数组的
// 原始 bytes 计算 SHA-256；数组元素按 ASCII 字典序排序；每个元素字段顺序固定为
// driver、vendor、preset、surface、protocolFamily、domain、mode、
// allowedBaseSuffixes、operationTemplates、defaultBaseUrl；surface 为空时输出
// JSON null（真实厂商使 vendor 恒非空）；allowedBaseSuffixes 与
// operationTemplates 按 ASCII 排序；defaultBaseUrl 是标量，按注册表 canonical
// bytes 原样写入，不参与排序，空串输出 JSON null（设计 :81）；分隔紧凑（无空格、无缩进）。
func RegistryFingerprint() string {
	sum := sha256.Sum256([]byte(registryCanonicalJSON))
	return hex.EncodeToString(sum[:])
}

// registryFingerprintElement 是 canonical JSON 的单元素 struct；
// 字段声明顺序即序列化顺序，必须与设计 §1.1 :56 固定格式逐字段一致。
// OAuth 退场与账户类型维度删除后，accountType/oauthType 两字段从指纹契约中
// 移除；protocolFamily 是 surface 的派生值，单列以显式钉住协议维度。
type registryFingerprintElement struct {
	Driver              string   `json:"driver"`
	Vendor              *string  `json:"vendor"`
	Preset              string   `json:"preset"`
	Surface             *string  `json:"surface"`
	ProtocolFamily      string   `json:"protocolFamily"`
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
			Preset:              combo.Preset,
			Surface:             nullableJSONString(combo.Surface),
			ProtocolFamily:      combo.ProtocolFamily,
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
