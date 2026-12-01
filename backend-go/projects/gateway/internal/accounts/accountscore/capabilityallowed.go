package accountscore

import (
	"fmt"
	"sort"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// AI 账户能力域拆分（PLAN-20261011T141004000Z）：服务端统一保存规则的
// 允许集计算（计划 §服务端统一校验）。
//
//   - 允许能力集（allowed）＝ 域 lane 集 × 显式供应商矩阵门（
//     capabilityDomainMatrix，计划《域 × 供应商合法矩阵》的常量实现）×
//     既有写侧 per-provider×type 词表。词表只复用 endpointmodes.go 的既有
//     集合与门面 driver 路由语义（resolveCapabilityWriteContext），不定义
//     任何新模式值（禁止新造词表）。
//   - 默认能力集（default）＝ 新建账户 modes 缺省时按域落默认集；chat 域缺省
//     ⊆ 域允许集（BUG-0323 根治口径）：现行默认本就域内的供应商（openai 族/
//     gemini/anthropic/glm）逐项不变，媒体优先供应商（volcengine/qwen 缺省
//     video_get）落词表内基础对话对，由测试钉住。
//   - 严格不变式（2026-11-21 五域退役后收窄为 chat 域不变式）：账户声明集
//     （credentials JSON 的 supported_endpoint_modes）必须 ⊆ 所在域允许集，
//     chat 域全链路强制——新建/导入/克隆/编辑/批量同一规则，越界一律拒绝
//     （CapabilityDomainOutlierError），不存在任何跨域保留状态。五域
//     （image/audio/video/embedding/rerank）声明面已退役（设计 §3）：写侧
//     不校验、不播种、凭据不落键、连接行不写 modes，历史键由 revision 30
//     清洗与写侧入口剥离收敛。

// 域 lane 集（计划 §域模型设计 + §对话域纯粹化 v8-A + 向量/重排拆分设计 §3）：
// chat = 平台包「对话 modes」13 值锚集（v8-A 后不追加 images_json——图像 lane
// 移出对话域，新增声明一律隔离在各域之内；v2 起 embeddings_json / rerank_json
// 移出对话锚集归独立两域）；embedding = embeddings_json 单值；rerank =
// rerank_json 单值；video = 视频任务四值；audio = 语音合成 + 长音频任务四值
// + 短转写 + 实时会话（v8-A 自对话域移入）；image = images_json。
var (
	videoDomainLaneModes = []string{"video_create", "video_get", "video_content", "video_cancel"}
	audioJobLaneModes    = []string{"audio_job_create", "audio_job_get", "audio_job_content", "audio_job_cancel"}
	audioSpeechLaneModes = []string{"audio_speech"}
	// v8-A 对话域纯粹化：短转写与实时会话归音频域 lane 集。
	audioTranscriptionLaneModes = []string{"audio_transcription_json"}
	realtimeSessionLaneModes    = []string{"realtime_session"}
	imageDomainLaneModes        = []string{"images_json"}
)

// CapabilityDomainLabels 是六个域的用户可见名称（错误文案用）。
var CapabilityDomainLabels = map[string]string{
	CapabilityDomainChat:      "对话",
	CapabilityDomainVideo:     "视频",
	CapabilityDomainAudio:     "音频",
	CapabilityDomainImage:     "图像",
	CapabilityDomainEmbedding: "向量",
	CapabilityDomainRerank:    "重排",
}

// CapabilityDomainLabel 返回域的用户可见名称；未知域原样返回。
func CapabilityDomainLabel(domain string) string {
	if label, ok := CapabilityDomainLabels[domain]; ok {
		return label
	}
	return domain
}

// chatDomainLaneModes 返回对话域 lane 集（平台包 13 值锚集；v8-A 后不追加
// images_json，图像 lane 声明只走图像域；v2 起 embeddings_json / rerank_json
// 归独立两域 lane）。
func chatDomainLaneModes() []string {
	return capabilitydomain.ChatModes()
}

// domainLaneModes 返回域 lane 集；未知/空域返回 nil。
func domainLaneModes(domain string) []string {
	switch domain {
	case CapabilityDomainChat:
		return chatDomainLaneModes()
	case CapabilityDomainEmbedding, CapabilityDomainRerank:
		return capabilitydomain.LaneModesForDomain(capabilitydomain.Domain(domain))
	case CapabilityDomainVideo:
		return append([]string{}, videoDomainLaneModes...)
	case CapabilityDomainAudio:
		return append(append(append(append([]string{},
			audioSpeechLaneModes...), audioJobLaneModes...),
			audioTranscriptionLaneModes...), realtimeSessionLaneModes...)
	case CapabilityDomainImage:
		return append([]string{}, imageDomainLaneModes...)
	}
	return nil
}

// openAIFamilyVocabulary 是 openai 族上下文（gpt/xai/deepseek-openai）的写侧
// 词表。OAuth 退场后不再有账户类型收窄（原 oauth 账户的 Responses 词表已随
// OAuth 能力删除）。
func openAIFamilyVocabulary() []string {
	return append([]string{}, OpenAIEndpointModeValues...)
}

// xaiOpenAIWriteVocabulary 是 xai OpenAI 档案的写侧词表（2026-11-30 协议面
// 改造批）：openai 族词表去掉 responses 对，与 contracts
// xaiOpenAINarrowedVocabulary 同源——Responses 面仅 gpt/moonshot 声明；xai
// 矩阵开通 video/image（2026-10-31 实测出图），chat 域收窄不波及非 chat lane。
func xaiOpenAIWriteVocabulary() []string {
	narrowed := make([]string, 0, len(OpenAIEndpointModeValues))
	for _, mode := range OpenAIEndpointModeValues {
		if mode == contracts.ModeResponsesJSON || mode == contracts.ModeResponsesSSE {
			continue
		}
		narrowed = append(narrowed, mode)
	}
	return narrowed
}

// geminiOpenAIChatVocabulary 是 Gemini OpenAI Chat 档案的写侧词表：该档案只
// 承接 OpenAI Chat Completions 直连（连接注册表 preset 词表与官方接入设计均
// 只开放 chat 对），不承接 Responses / Embeddings / 媒体面。向量能力由 Gemini
// native 档案的 embed_content 承载。
func geminiOpenAIChatVocabulary() []string {
	return append([]string{}, OpenAIChatEndpointModes...)
}

// glmOpenAIVocabulary 是 glm OpenAI 协议档案的写侧词表（chat 对 + responses
// 对（2026-12-01 官方文档放宽批：GLM /api/v1/responses，与 contracts
// glmOpenAINarrowedVocabulary 同源）+ M3 视频 opt-in + M6 语音透传 opt-in；
// 与门面 normalizeGLMEndpointModesForWrite 的收敛集同源）。
func glmOpenAIVocabulary() []string {
	return append(append(append(append([]string{}, OpenAIChatEndpointModes...), OpenAIResponsesEndpointModes...), GlmVideoEndpointModeValues...), GlmSpeechEndpointModeValues...)
}

// volcengineArkVocabulary 是 ark 档案的写侧词表：VolcengineEndpointModeValues
// 追加 responses 对（2026-12-01 官方文档放宽批：方舟 /api/v3/responses）。与
// openspeech 档案（VolcengineEndpointModeValues 原表）分开——openspeech 是
// 纯音频 preset，词表不含对话值，避免音频账户经矩阵 chat 格获得对话声明能力。
func volcengineArkVocabulary() []string {
	return append(append([]string{}, VolcengineEndpointModeValues...), OpenAIResponsesEndpointModes...)
}

// 矩阵行标识：与计划《域 × 供应商合法矩阵》的行一一对应（capabilityDomainMatrix
// 注释给出逐行对照）。路由语义与门面 providerAccountCredentialDrivers 一致。
const (
	capabilityMatrixOpenAI           = "openai"               // 「openai / gpt」行（openai-compatible 与 gpt driver，含 oauth）
	capabilityMatrixXai              = "xai"                  // 「xai」行（audio 待契约回填后随矩阵更新开通）
	capabilityMatrixDeepSeekOpenAI   = "deepseek-openai"      // 「deepseek（openai 档案）」行
	capabilityMatrixAnthropic        = "anthropic"            // 「anthropic / deepseek-anthropic」行（anthropic provider 与 deepseek anthropic pin 档案）
	capabilityMatrixGlmOpenAI        = "glm-openai"           // 「glm（openai 档案）」行（general + coding）
	capabilityMatrixGlmAnthropic     = "glm-coding-anthropic" // 「glm-coding-anthropic」行（glm anthropic 路由整体）
	capabilityMatrixGeminiNative     = "gemini-native"        // 「gemini native」行
	capabilityMatrixGeminiOpenAIChat = "gemini-openai-chat"   // 「gemini（OpenAI Chat 档案）」行
	capabilityMatrixMinimax          = "minimax"              // 「minimax」行
	capabilityMatrixVolcengine       = "volcengine"           // 「volcengine」行
	capabilityMatrixQwen             = "qwen"                 // 「qwen」行
	// capabilityMatrixMoonshot 是 Kimi（moonshot）行（2026-11-30 接入批）：
	// 仅对话域（OpenAI Chat + Responses / Anthropic Messages 两个档案面），
	// 图像/音频/视频/向量/重排五域一律拒绝。
	capabilityMatrixMoonshot = "moonshot"
)

// capabilityDomainMatrix 是域 × 供应商合法矩阵的显式常量表（计划《域 × 供应
// 商合法矩阵》，2026-10-12 主代理裁决：矩阵是产品事实，开通判据 = 已实施
// adapter + 写侧校验 + 凭据要求齐备；标「—」的格一律拒绝，不允许词表求交的
// 自然结果，避免造出必然失败的问题账户）。矩阵门与词表求交叠加，单收敛点：
// AllowedEndpointModes 与 DefaultEndpointModesForDomain 共用
// resolveCapabilityWriteContext 的行判定，导入/批量经同一对函数自动覆盖。
// xai 行 audio 位待上游契约回填后随计划矩阵更新开通。
var capabilityDomainMatrix = map[string]map[string]bool{
	// openai 行 embedding 格 2026-11-21 开通（向量/重排拆分设计 §5：OpenAI 族
	// 词表含 embeddings_json；rerank 全平台仅 qwen）。
	capabilityMatrixOpenAI: {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: true, CapabilityDomainEmbedding: true},
	// xai 行图像格 2026-10-31 开通（真实上游取证：用户经 api.shenwenai.com/v1
	// 中转对 grok-imagine-image 以 OpenAI images 形态实测出图成功；演练场
	// E2E 驱动，连接注册表 xai_openai_v1 同批补 DomainImage 组合）。
	capabilityMatrixXai:              {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: false, CapabilityDomainImage: true},
	capabilityMatrixDeepSeekOpenAI:   {CapabilityDomainChat: true, CapabilityDomainVideo: false, CapabilityDomainAudio: false, CapabilityDomainImage: false},
	capabilityMatrixAnthropic:        {CapabilityDomainChat: true, CapabilityDomainVideo: false, CapabilityDomainAudio: false, CapabilityDomainImage: false},
	capabilityMatrixGlmOpenAI:        {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: false},
	capabilityMatrixGlmAnthropic:     {CapabilityDomainChat: true, CapabilityDomainVideo: false, CapabilityDomainAudio: false, CapabilityDomainImage: false},
	capabilityMatrixGeminiNative:     {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: false},
	capabilityMatrixGeminiOpenAIChat: {CapabilityDomainChat: true, CapabilityDomainVideo: false, CapabilityDomainAudio: false, CapabilityDomainImage: false},
	// minimax 行 chat 格 2026-12-01 官方文档放宽批开通（官方 api.minimax.cn
	// OpenAI 兼容 /v1/chat/completions、/v1/responses 与 Anthropic 兼容
	// /anthropic/v1/messages 三面文档；既有注释「MiniMax 聊天端点非 OpenAI
	// Chat 形态」已被官方文档证伪）。媒体两格维持 M3 批事实。
	capabilityMatrixMinimax: {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: false},
	// volcengine 行图像格 2026-10-17 开通（真实上游取证：ark 官方 OpenAI
	// 兼容图像端点 /api/v3/images/generations 实测出图成功
	//（doubao-seedream-5-0-flash-260915，OpenAI images 形态响应 data[].url +
	// usage）；Agent Plan 专属端点 /api/plan/v3/images/generations 实测可用，
	// 出站 URL 由链上层按 base_url 版本根直拼承接）。
	capabilityMatrixVolcengine: {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: true},
	// qwen 行 embedding/rerank 格 2026-11-21 开通（向量/重排拆分设计 §5：
	// qwenDashScopeVocabulary 含 embeddings_json 与 rerank_json，rerank 行
	// 全平台唯一）。
	capabilityMatrixQwen: {CapabilityDomainChat: true, CapabilityDomainVideo: true, CapabilityDomainAudio: true, CapabilityDomainImage: false, CapabilityDomainEmbedding: true, CapabilityDomainRerank: true},
	// moonshot 行（Kimi 接入设计）：只有对话域；图像/音频/视频/向量/重排格
	// 一律拒绝（Kimi 不提供对应上游面）。
	capabilityMatrixMoonshot: {CapabilityDomainChat: true, CapabilityDomainVideo: false, CapabilityDomainAudio: false, CapabilityDomainImage: false, CapabilityDomainEmbedding: false, CapabilityDomainRerank: false},
}

// capabilityDomainMatrixAllows 查矩阵门：行未列出（未知上下文）默认拒绝，
// 与计划「矩阵未列出的组合默认拒绝」一致。
func capabilityDomainMatrixAllows(row, domain string) bool {
	allowed, ok := capabilityDomainMatrix[row]
	if !ok {
		return false
	}
	return allowed[domain]
}

// profileMatches 精确匹配协议档案 ID（设计 §2.1：
// provider_protocol_profile_id 列退役后，档案由连接 preset 派生，可能为空）。
func profileMatches(profileID string, expected ...string) bool {
	for _, candidate := range expected {
		if profileID == candidate {
			return true
		}
	}
	return false
}

// profileUnpinnedMatches 供「一族只有一个档案」的分支使用：档案为空时由
// vendor + 协议面唯一确定该分支，按通配放行；有多档案的 vendor（deepseek /
// glm）必须先用协议面区分族，不能走这里。
func profileUnpinnedMatches(profileID string, expected ...string) bool {
	return profileID == "" || profileMatches(profileID, expected...)
}

// ProtocolPredicateForPreset 由 registry preset 派生写侧协议谓词（协议面 →
// 协议 code/version，preset → 历史档案 ID）。协议族单选后 preset 是唯一协议
// 事实来源：端点形态、能力矩阵与词表都从 preset 派生，写侧不再接受独立的
// protocolCode / profile 入参。
func ProtocolPredicateForPreset(preset string) ProtocolPredicate {
	predicate := ProtocolPredicate{}
	if profileID, ok := contracts.PresetProfileID(preset); ok {
		predicate.ProviderProtocolProfileID = profileID
	}
	surface, ok := contracts.PresetProtocolSurface(preset)
	if !ok {
		return predicate
	}
	switch surface {
	case contracts.SurfaceOpenAIV1:
		predicate.ProtocolCode = OpenAIProtocolCode
		predicate.ProtocolVersion = OpenAIProtocolVersion
	case contracts.SurfaceAnthropicV1:
		predicate.ProtocolCode = AnthropicProtocolCode
		predicate.ProtocolVersion = AnthropicProtocolVersion
	case contracts.SurfaceGeminiV1Beta:
		predicate.ProtocolCode = GeminiProtocolCode
		predicate.ProtocolVersion = GeminiProtocolVersion
	}
	return predicate
}

// presetBelongsToVendor 校验 preset 的注册厂商与请求 provider 一致。正常链路
// 由 (vendor, domain, protocolFamily) 解析 preset，不会出现错配；这里兜住
// 程序化调用方传入交叉组合。
func presetBelongsToVendor(preset, vendor string) bool {
	for _, combo := range contracts.AllowedConnectorCombos() {
		if combo.Preset == preset {
			return combo.Vendor == NormalizeProviderToken(vendor)
		}
	}
	return false
}

// resolveCapabilityWriteContext 解析 preset 对应的矩阵行与写侧词表。OAuth
// 退场与账户类型维度删除后，上下文只由 preset 决定：preset 唯一绑定
// 厂商、协议面与域组合，矩阵行按 preset 直接取值，词表即该 preset 的
// 已登记写侧词表。未注册 preset 或厂商错配返回空行与 nil 词表（允许集为空
// = 该上下文不支持任何域的账户声明）。
func resolveCapabilityWriteContext(providerCode, preset string) (string, []string) {
	if !presetBelongsToVendor(preset, providerCode) {
		return "", nil
	}
	switch preset {
	case contracts.PresetGeminiOpenAIChatV1Beta:
		return capabilityMatrixGeminiOpenAIChat, geminiOpenAIChatVocabulary()
	case contracts.PresetGPTOpenAIV1:
		return capabilityMatrixOpenAI, openAIFamilyVocabulary()
	case contracts.PresetXAIOpenAIV1:
		// 2026-11-30 协议面改造批：与 contracts xaiOpenAINarrowedVocabulary
		// 同源——Responses 面仅 gpt/moonshot 声明，词表仅去 responses 对；
		// video/image lane 不受 chat 域收窄影响（2026-10-31 实测出图）。
		return capabilityMatrixXai, xaiOpenAIWriteVocabulary()
	case contracts.PresetDeepSeekAnthropicV1:
		return capabilityMatrixAnthropic, append([]string{}, AnthropicMessagesEndpointModeValues...)
	case contracts.PresetDeepSeekOpenAIV1:
		// 2026-12-01 官方文档放宽批：与 contracts deepseekOpenAIVocabulary
		// 同源——官方 /responses 上线，词表回 chat 对 + responses 对。
		return capabilityMatrixDeepSeekOpenAI, append([]string{}, OpenAIDefaultEndpointModes...)
	case contracts.PresetAnthropicOpenAIV1:
		// 2026-12-01 放宽批：官方 OpenAI SDK 兼容层（/v1/chat/completions，
		// Bearer 走 openai 协议认证链）；文档仅 core chat completions，词表
		// chat 对。
		return capabilityMatrixAnthropic, append([]string{}, OpenAIChatEndpointModes...)
	case contracts.PresetMoonshotAnthropicV1:
		return capabilityMatrixMoonshot, append([]string{}, AnthropicMessagesEndpointModeValues...)
	case contracts.PresetMoonshotOpenAIV1:
		return capabilityMatrixMoonshot, append([]string{}, MoonshotOpenAIEndpointModeValues...)
	case contracts.PresetAnthropicV1:
		return capabilityMatrixAnthropic, append([]string{}, AnthropicEndpointModeValues...)
	case contracts.PresetGeminiNativeV1Beta:
		return capabilityMatrixGeminiNative, append([]string{}, GeminiEndpointModeValues...)
	case contracts.PresetGLMCodingAnthropicV1:
		return capabilityMatrixGlmAnthropic, append([]string{}, AnthropicMessagesEndpointModeValues...)
	case contracts.PresetGLMGeneralOpenAIV1:
		// 2026-12-01 放宽批：词表含 responses 对（GLM /api/v1/responses 与
		// chat /api/paas/v4 不同根，出站路由特判在 chain driver）。
		return capabilityMatrixGlmOpenAI, glmOpenAIVocabulary()
	case contracts.PresetMiniMaxMedia:
		return capabilityMatrixMinimax, append([]string{}, MinimaxMediaEndpointModeValues...)
	case contracts.PresetMiniMaxOpenAIV1:
		// 2026-12-01 放宽批：minimax 对话 OpenAI 面（api.minimax.cn/v1），
		// chat 对 + responses 对。
		return capabilityMatrixMinimax, append([]string{}, OpenAIDefaultEndpointModes...)
	case contracts.PresetMiniMaxAnthropicV1:
		// 2026-12-01 放宽批：minimax Anthropic 兼容（官方含 count_tokens）。
		return capabilityMatrixMinimax, append([]string{}, AnthropicEndpointModeValues...)
	case contracts.PresetVolcengineArk:
		// 2026-12-01 放宽批：ark 词表 + responses 对（方舟 /api/v3/responses）。
		return capabilityMatrixVolcengine, volcengineArkVocabulary()
	case contracts.PresetVolcengineOpenSpeech:
		return capabilityMatrixVolcengine, append([]string{}, VolcengineEndpointModeValues...)
	case contracts.PresetVolcengineAnthropicV1:
		// 2026-12-01 放宽批：方舟 Anthropic 兼容（官方含 count_tokens）。
		return capabilityMatrixVolcengine, append([]string{}, AnthropicEndpointModeValues...)
	case contracts.PresetQwenDashScope:
		// 2026-12-01 放宽批：QwenEndpointModeValues 含 responses 对（兼容模式
		// /compatible-mode/v1/responses，出站与 chat 同前缀）。
		return capabilityMatrixQwen, append([]string{}, QwenEndpointModeValues...)
	case contracts.PresetQwenAnthropicV1:
		// 2026-12-01 放宽批：百炼 Anthropic 兼容（/apps/anthropic，无
		// count_tokens 证据）——Messages 两值。
		return capabilityMatrixQwen, append([]string{}, AnthropicMessagesEndpointModeValues...)
	}
	return "", nil
}

// legacyDefaultEndpointModes 返回 preset 的现行写侧默认集（chat 域 modes
// 缺省时落下的集合）。路由与集合复用既有默认解析（DefaultOpenAI /
// Anthropic / GeminiEndpointModes + minimax/volcengine/qwen 的固定默认），
// 逐项不改（I3）；preset 是唯一入参。
func legacyDefaultEndpointModes(preset string) []string {
	switch preset {
	case contracts.PresetGPTOpenAIV1, contracts.PresetDeepSeekOpenAIV1, contracts.PresetGLMGeneralOpenAIV1, contracts.PresetMiniMaxOpenAIV1:
		// 2026-12-01 放宽批：deepseek/glm 与 contracts 词表同源回四值；
		// minimax 对话 OpenAI 面同四值。gpt 语义不变。
		return DefaultOpenAIEndpointModes(ModeDefaultContext{ProviderCode: providerCodeForPreset(preset)})
	case contracts.PresetXAIOpenAIV1, contracts.PresetGeminiOpenAIChatV1Beta, contracts.PresetAnthropicOpenAIV1:
		// xai/gemini openai 档：无 Responses 面证据，维持 chat 对（2026-11-30
		// 收窄口径不变）。anthropic OpenAI 兼容层仅 core chat completions，
		// 默认同 chat 对。
		return append([]string{}, OpenAIChatEndpointModes...)
	case contracts.PresetAnthropicV1:
		profileID, _ := contracts.PresetProfileID(preset)
		return DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: profileID})
	case contracts.PresetDeepSeekAnthropicV1:
		return DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: DeepSeekAnthropicV1ProfileID})
	case contracts.PresetGLMCodingAnthropicV1:
		return DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: GlmCodingAnthropicV1ProfileID})
	case contracts.PresetMoonshotOpenAIV1:
		return append([]string{}, MoonshotOpenAIEndpointModeValues...)
	case contracts.PresetMoonshotAnthropicV1:
		return DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: MoonshotAnthropicV1ProfileID})
	case contracts.PresetQwenAnthropicV1:
		// 无 count_tokens 证据：Messages 两值（DefaultAnthropicEndpointModes
		// 同一 pin 表）。
		return DefaultAnthropicEndpointModes(ModeDefaultContext{ProviderProtocolProfileID: QwenAnthropicV1ProfileID})
	case contracts.PresetVolcengineAnthropicV1, contracts.PresetMiniMaxAnthropicV1:
		// 官方含 count_tokens：Anthropic 三值全集。
		return append([]string{}, AnthropicEndpointModeValues...)
	case contracts.PresetGeminiNativeV1Beta:
		return DefaultGeminiEndpointModes(ModeDefaultContext{})
	case contracts.PresetMiniMaxMedia:
		return []string{"audio_speech"}
	case contracts.PresetVolcengineArk, contracts.PresetVolcengineOpenSpeech, contracts.PresetQwenDashScope:
		return []string{"video_get"}
	}
	return nil
}

// providerCodeForPreset 返回 openai 族默认集分流所需的厂商 token（2026-12-01
// 放宽批：默认集四值的 openai 档共用 DefaultOpenAIEndpointModes 的 default
// 分支，chat 对档（xai/gemini）不经本函数—— anthropic openai 档在上层
// case 固定返回）。无 Responses 面的档案不走四值默认。
func providerCodeForPreset(preset string) string {
	switch preset {
	case contracts.PresetGPTOpenAIV1:
		return GptVendorCode
	case contracts.PresetDeepSeekOpenAIV1:
		return DeepSeekProviderCode
	case contracts.PresetGLMGeneralOpenAIV1:
		return GlmProviderCode
	case contracts.PresetMiniMaxOpenAIV1:
		return MinimaxProviderCode
	}
	return ""
}

// AllowedEndpointModes 返回 preset 上下文的允许能力集：显式供应商矩阵门 ×
// 域 lane 集 × preset 写侧词表。矩阵标「—」的格（如 anthropic+video、
// xai+audio、minimax+chat）与词表交集为空的组合、域非法与未注册 preset
// 一律返回空集——调用方把空集视为「该供应商不支持该域」。
func AllowedEndpointModes(domain, providerCode, preset string) []string {
	row, vocabulary := resolveCapabilityWriteContext(providerCode, preset)
	if len(vocabulary) == 0 {
		return []string{}
	}
	if !capabilityDomainMatrixAllows(row, domain) {
		return []string{}
	}
	lanes := domainLaneModes(domain)
	if lanes == nil {
		return []string{}
	}
	return intersectLaneModes(lanes, vocabulary)
}

// CredentialShadowModes 返回账户凭据影子 supported_endpoint_modes 的重封值
// （revision 41 协议单选终态：影子恒等于所选协议的完整能力集，与连接面
// account_endpoint_modes 同源）。face 为空只出现在库未完成 revision 41 迁移或
// 测试夹具的原始插入行，此时沿用迁移前的 preset 允许集——不在写路径静默
// 清空影子；非空 face 以 contracts.ProtocolFaceModes 为准（单协议档案保留
// message_token_counting 等附属能力，多协议档案只保留所选协议）。
func CredentialShadowModes(domain, providerCode, preset, face string) []string {
	allowed := AllowedEndpointModes(domain, providerCode, preset)
	if len(allowed) == 0 || face == "" {
		return allowed
	}
	// 面能力集再与矩阵过滤后的允许集求交（供应商 × 域矩阵拒绝的组合恒空集，
	// fail-closed），保持 contracts 的 ASCII 升序。
	allowedSet := make(map[string]bool, len(allowed))
	for _, mode := range allowed {
		allowedSet[mode] = true
	}
	faceModes := contracts.ProtocolFaceModes(preset, face)
	modes := make([]string, 0, len(faceModes))
	for _, mode := range faceModes {
		if allowedSet[mode] {
			modes = append(modes, mode)
		}
	}
	if len(modes) == 0 {
		return allowed
	}
	return modes
}

// DefaultEndpointModesForDomain 返回新建账户 modes 缺省时按域落下的默认集：
// chat 域=现行默认与域 lane 集、词表求交（BUG-0323 根治：缺省恒 ⊆ 域允许集；
// 现行默认本就域内的供应商逐项不变，媒体优先供应商缺省不含对话值时落词表内
// 基础对话对）；embedding/rerank 域=域 lane 单值 ∩ 词表（向量/重排拆分设计
// §3/§8.2：两域 lane 均单值，新建 ⊆ 允许集（D6），与媒体域 images_json /
// video_create 先例同构；chat 对不在两域 lane 内）；
// video=四值组；audio=audio_speech（无 audio_speech 词表的供应商退为长音频
// 四值，如 qwen）；image=images_json——经同一矩阵门与写侧词表求交（与
// AllowedEndpointModes 单收敛点），空集视为该供应商不支持该域。v8-A：音频域
// 默认集维持现状语义，不含新移入的 audio_transcription_json /
// realtime_session（默认集不收，显式勾选承担，契约 §媒体域表单完整性升级
// v8-B 联动明文），纯转写账户显式选 audio_transcription_json。
func DefaultEndpointModesForDomain(domain, providerCode, preset string) []string {
	row, vocabulary := resolveCapabilityWriteContext(providerCode, preset)
	if len(vocabulary) == 0 {
		return []string{}
	}
	if !capabilityDomainMatrixAllows(row, domain) {
		return []string{}
	}
	switch domain {
	case CapabilityDomainChat:
		inDomain := intersectLaneModes(intersectLaneModes(legacyDefaultEndpointModes(preset), vocabulary), chatDomainLaneModes())
		if len(inDomain) > 0 {
			return inDomain
		}
		// 现行默认不含对话值（媒体优先供应商，如 volcengine/qwen 缺省
		// video_get）：落词表内基础对话对，保证 chat 域缺省恒 ⊆ 允许集
		// （BUG-0323 根治）。
		return intersectLaneModes([]string{"chat_json", "chat_sse"}, vocabulary)
	case CapabilityDomainEmbedding, CapabilityDomainRerank:
		// 向量/重排拆分设计 §3：两域 lane 均为单值，默认集=域 lane ∩ 词表
		// （新建 ⊆ 允许集，D6；与媒体域 images_json/video_create 先例同构）。
		// chat 对不在两域 lane 内，落它会被 write.go 的越界门拒绝。
		return intersectLaneModes(domainLaneModes(domain), vocabulary)
	case CapabilityDomainVideo:
		return intersectLaneModes(videoDomainLaneModes, vocabulary)
	case CapabilityDomainAudio:
		if speech := intersectLaneModes(audioSpeechLaneModes, vocabulary); len(speech) > 0 {
			return speech
		}
		return intersectLaneModes(audioJobLaneModes, vocabulary)
	case CapabilityDomainImage:
		return intersectLaneModes(imageDomainLaneModes, vocabulary)
	}
	return []string{}
}

// EndpointModesDeclarationRetired 报告能力域的「上游接口能力」声明面是否已
// 退役（AI账户上游接口能力设计 §3，2026-11-21 用户裁决）：仅 chat 域账户
// 持有声明、校验与派发过滤；image/audio/video/embedding/rerank 五域写侧
// 不校验、不播种默认集、凭据不落 supported_endpoint_modes 键、连接行不写
// account_endpoint_modes、克隆不透传。空串按 chat（列 DEFAULT 'chat' 同义）
// 处理，返回 false。判定委托共享包 capabilitydomain.DeclarationRetired
// （maintenance 迁移核验同源，五域清单单一权威）。
func EndpointModesDeclarationRetired(domain string) bool {
	return capabilitydomain.DeclarationRetired(capabilitydomain.Domain(domain))
}

// DefaultHealthCheckEndpointModeForDomain 是新建账户
// health_check_endpoint_mode 的按域默认落值（媒体账户生命周期定案表 + 向量/
// 重排拆分设计 §7）：chat=chat_sse（流式优先，AI账户检查模型与人工测试设计
// 2026-10-19 定案；原 chat_json）、image=images_json、audio=audio_speech、
// video=video_create、embedding=embeddings_json、rerank=rerank_json。
// 仅入参未显式提供时使用。
func DefaultHealthCheckEndpointModeForDomain(domain string) string {
	switch domain {
	case CapabilityDomainVideo:
		return "video_create"
	case CapabilityDomainAudio:
		return "audio_speech"
	case CapabilityDomainImage:
		return "images_json"
	case CapabilityDomainEmbedding:
		return "embeddings_json"
	case CapabilityDomainRerank:
		return "rerank_json"
	}
	return "chat_sse"
}

// intersectLaneModes 按 lanes 顺序保留 vocab 内的成员（去重由 lanes 本身
// 无重保证；空交集返回空切片）。
func intersectLaneModes(lanes, vocabulary []string) []string {
	set := StringSet(vocabulary)
	out := []string{}
	for _, mode := range lanes {
		if set[mode] {
			out = append(out, mode)
		}
	}
	return out
}

// OutOfDomainModes 返回声明集中域允许集之外的值（排序去重），供错误文案
// 列出越界值。
func OutOfDomainModes(declared, allowed []string) []string {
	permitted := StringSet(allowed)
	outliers := []string{}
	seen := map[string]bool{}
	for _, mode := range declared {
		if permitted[mode] || seen[mode] {
			continue
		}
		seen[mode] = true
		outliers = append(outliers, mode)
	}
	sort.Strings(outliers)
	return outliers
}

// CapabilityDomainUnsupportedError 渲染「{供应商} 不支持{域}账户」400。
func CapabilityDomainUnsupportedError(providerCode, domain string) error {
	return &ValidationError{Message: fmt.Sprintf("%s 不支持%s账户", providerCode, CapabilityDomainLabel(domain))}
}

// CapabilityDomainOutlierError 渲染新建声明越界的 400（列出越界值）。
func CapabilityDomainOutlierError(domain string, outliers []string) error {
	return &ValidationError{Message: fmt.Sprintf("账户能力域%s不支持上游接口能力：%s",
		CapabilityDomainLabel(domain), strings.Join(outliers, "、"))}
}
