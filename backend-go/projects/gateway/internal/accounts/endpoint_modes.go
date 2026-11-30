package accounts

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// Endpoint-mode domain (第 1 段凭据规范化域的支撑面): the port of
// backend/src/domain/provider-protocol.ts, openai-endpoint-modes.ts,
// anthropic-endpoint-modes.ts, gemini-endpoint-modes.ts,
// account-health-check-endpoint-mode.ts and
// modules/providers/drivers/ (the credential-driver registry subset the
// credentials write path consumes). Only the write-side normalization plus the
// batch compatibility asserts are ported; the request-shape mappers
// (endpointModeForRequestShape family) belong to the gateway proto slices.
//
// REFACTOR-0005 阶段 0：谓词族、模式值表与运行时默认解析已下沉
// accountscore（中立包，供 accountstest 等子域 import）；根包保留私有结构
// protocolPredicateInput / endpointModeDefaultContext 与同名包装，包内既有
// 调用点零改动。写入侧归一化、凭据 driver 注册表、兼容断言与健康检查解析
// 仍留本包。

const (
	gptOpenAIV1ProfileIDConstant     = accountscore.GptOpenAIV1ProfileID
	xaiOpenAIV1ProfileID             = accountscore.XaiOpenAIV1ProfileID
	deepSeekOpenAIV1ProfileID        = accountscore.DeepSeekOpenAIV1ProfileID
	deepSeekAnthropicV1ProfileID     = accountscore.DeepSeekAnthropicV1ProfileID
	glmGeneralOpenAIV1ProfileID      = accountscore.GlmGeneralOpenAIV1ProfileID
	glmCodingAnthropicV1ProfileID    = accountscore.GlmCodingAnthropicV1ProfileID
	geminiOpenAIChatV1BetaProfileID  = accountscore.GeminiOpenAIChatV1BetaProfileID
	minimaxOpenAIV1ProfileID         = accountscore.MinimaxOpenAIV1ProfileID
	volcengineOpenAIV1ProfileID      = accountscore.VolcengineOpenAIV1ProfileID
	qwenOpenAIV1ProfileID            = accountscore.QwenOpenAIV1ProfileID
	moonshotOpenAIV1ProfileID        = accountscore.MoonshotOpenAIV1ProfileID
	moonshotAnthropicV1ProfileID     = accountscore.MoonshotAnthropicV1ProfileID
	anthropicProviderCode            = accountscore.AnthropicProviderCode
	geminiProviderCode               = accountscore.GeminiProviderCode
	anthropicProtocolCodeConstant    = accountscore.AnthropicProtocolCode
	anthropicProtocolVersionConstant = accountscore.AnthropicProtocolVersion
	geminiProtocolCodeConstant       = accountscore.GeminiProtocolCode
	geminiProtocolVersionConstant    = accountscore.GeminiProtocolVersion
	deepSeekProviderCode             = accountscore.DeepSeekProviderCode
	glmProviderCode                  = accountscore.GlmProviderCode
	minimaxProviderCode              = accountscore.MinimaxProviderCode
	volcengineProviderCode           = accountscore.VolcengineProviderCode
	qwenProviderCode                 = accountscore.QwenProviderCode
	moonshotProviderCode             = accountscore.MoonshotProviderCode
	xaiProviderCode                  = accountscore.XaiProviderCode
)

var openAIChatEndpointModes = accountscore.OpenAIChatEndpointModes
var openAIResponsesEndpointModes = accountscore.OpenAIResponsesEndpointModes
var anthropicEndpointModeValues = accountscore.AnthropicEndpointModeValues
var geminiEndpointModeValues = accountscore.GeminiEndpointModeValues
var openAIChatEndpointModeSet = accountscore.StringSet(openAIChatEndpointModes)

// glmVideoEndpointModeSet 是 glm OpenAI 协议档案可显式勾选的视频端点模式
// （M3 cogvideo adapter，契约 §7.1；与 openai 族共享 video_* token，opt-in
// 不进默认集——DefaultOpenAIEndpointModes 的 glm 分支仍只落 chat 对）。
// M2 下沉 accountscore（capabilityallowed.go 词表路由共用，禁止两处词表）。
var glmVideoEndpointModeSet = accountscore.StringSet(accountscore.GlmVideoEndpointModeValues)

// glmSpeechEndpointModeSet 是 glm OpenAI 协议档案可显式勾选的同步音频端点
// 模式（M6 语音透传，契约 §7.2：audio_speech（TTS 透传 /api/paas/v4/
// audio/speech）+ audio_transcription_json（STT 透传 transcriptions/
// translations）；与 openai 族共享 token，opt-in 不进默认集——glm 默认集
// 仍只落 chat 对）。
var glmSpeechEndpointModeSet = accountscore.StringSet(accountscore.GlmSpeechEndpointModeValues)

// minimaxMediaEndpointModeSet 是 minimax 媒体档案（profile_minimax_openai_v1）
// 可声明的全部端点模式（M3，契约 §8）：audio_speech（t2a_v2）+ video_*
// 四值（video_generation）——档案 Capabilities 只声明媒体，不承接 chat/
// responses（MiniMax 聊天端点非 OpenAI Chat 形态）；全部 opt-in，默认集
// 只有 audio_speech（与档案 DefaultHealthCheckModel=speech-02-turbo 的
// 健康检查面对应，同 glm 默认 chat 对的先例结构）。
var minimaxMediaEndpointModeSet = accountscore.StringSet(accountscore.MinimaxMediaEndpointModeValues)

// volcengineEndpointModeSet 是 volcengine 档案（profile_volcengine_openai_v1）
// 可声明的全部端点模式（M3，契约 §9.1 + M6 TTS §9.2 + 对话批 chat +
// 2026-10-17 图像域开通）：chat 对（豆包对话 OpenAI 兼容端点 ark
// /api/v3/chat/completions，出站按 /api/v3 服务根归一）+ video_* 四值
// （video_generation）+ audio_speech（豆包 TTS openspeech /api/v3/tts adapter，
// 语音应用双值凭据 speech_appid/speech_token——缺失即该账户无该能力，派发时
// 显式失败）+ images_json（豆包 seedream 系图像端点 ark
// /api/v3/images/generations，出站按 /api/v3 服务根归一）。全部 opt-in；
// 写侧缺省集 video_get（只读任务查询形态——volcengine 无零费用健康检查面，
// 视频/语音均按量计费不做自动真实生成探针（媒体设计 §11.9），video_get 是
// 唯一零费用档的合法默认；chat_json/chat_sse 与创建 video_create / 语音
// audio_speech 均需显式开启——chat 探针同为真实计费请求，且档案
// DefaultHealthCheckModel 仍为媒体模型，chat 进默认集会让直建账户默认形态
// 与检查模型错配）；images_json 不进写侧缺省集，仅作为图像域（image lane）
// 的允许/默认集成员经 capabilityallowed.go 求交落值。
var volcengineEndpointModeSet = accountscore.StringSet(accountscore.VolcengineEndpointModeValues)

// qwenEndpointModeSet 是 qwen 档案（profile_qwen_openai_v1）可声明的全部
// 端点模式（M3 第五批 video_* 四值 + M3f 长音频 audio_job_* 四值 + 对话批
// chat 对，契约 §10.1/§10.2）：chat 对（qwen 对话 OpenAI 兼容模式
// /compatible-mode/v1/chat/completions，出站按 /compatible-mode/v1 服务根
// 归一）+ video_*（video_generation）+ audio_job_*（audio_transcription 长
// 转写，首个上游 paraformer）——CosyVoice TTS 面（契约 §10.2）未回填不收录
// audio_speech。全部 opt-in；默认集 video_get（只读任务查询形态，零费用档
// ——同 volcengine 先例：qwen 无零费用探针面，视频/长转写/对话不做自动真实
// 生成探针（媒体设计 §11.9），创建 video_create / audio_job_create 与 chat
// 对仍需显式开启）。
var qwenEndpointModeSet = accountscore.StringSet(accountscore.QwenEndpointModeValues)

// moonshotOpenAIEndpointModeSet 是 Kimi OpenAI 协议档案可声明的全部端点模式
// （Kimi 接入设计）：chat 对 + responses 对。Kimi 不提供 images/audio/video/
// embedding/rerank 面，写侧越界门据此拒绝这些声明（同 minimax/volcengine/
// qwen 结构先例）。
var moonshotOpenAIEndpointModeSet = accountscore.StringSet(accountscore.MoonshotOpenAIEndpointModeValues)

func stringSet(values []string) map[string]bool {
	return accountscore.StringSet(values)
}

func isOpenAIEndpointMode(value string) bool    { return accountscore.IsOpenAIEndpointMode(value) }
func isAnthropicEndpointMode(value string) bool { return accountscore.IsAnthropicEndpointMode(value) }
func isGeminiEndpointMode(value string) bool    { return accountscore.IsGeminiEndpointMode(value) }

// ---- provider-protocol.ts predicates ----

func isGptVendorCodeToken(value string) bool {
	return accountscore.IsGptVendorCodeToken(value)
}

func isXaiProviderCodeToken(value string) bool {
	return accountscore.IsXaiProviderCodeToken(value)
}

func isDeepSeekProviderCodeToken(value string) bool {
	return accountscore.IsDeepSeekProviderCodeToken(value)
}

func isGlmProviderCodeToken(value string) bool {
	return accountscore.IsGlmProviderCodeToken(value)
}

func isMinimaxProviderCodeToken(value string) bool {
	return accountscore.IsMinimaxProviderCodeToken(value)
}

func isVolcengineProviderCodeToken(value string) bool {
	return accountscore.IsVolcengineProviderCodeToken(value)
}

func isQwenProviderCodeToken(value string) bool {
	return accountscore.IsQwenProviderCodeToken(value)
}

func isMoonshotProviderCodeToken(value string) bool {
	return accountscore.IsMoonshotProviderCodeToken(value)
}

func isGeminiProviderCodeToken(value string) bool {
	return accountscore.IsGeminiProviderCodeToken(value)
}

// protocolPredicateInput mirrors the ProviderProtocolDefinition/
// ProviderProtocolProfileDefinition shapes the predicates consume.
type protocolPredicateInput struct {
	providerCode              string
	protocolCode              string
	protocolVersion           string
	providerProtocolProfileID string
}

// toProtocolPredicate converts the facade-private predicate input into the
// neutral accountscore shape (包装转换，行为不变).
func toProtocolPredicate(input protocolPredicateInput) accountscore.ProtocolPredicate {
	return accountscore.ProtocolPredicate{
		ProviderCode:              input.providerCode,
		ProtocolCode:              input.protocolCode,
		ProtocolVersion:           input.protocolVersion,
		ProviderProtocolProfileID: input.providerProtocolProfileID,
	}
}

func isOpenAIProtocolProfileOf(input protocolPredicateInput) bool {
	return accountscore.IsOpenAIProtocolProfileOf(toProtocolPredicate(input))
}

func isAnthropicProtocolProfileOf(input protocolPredicateInput) bool {
	return accountscore.IsAnthropicProtocolProfileOf(toProtocolPredicate(input))
}

func isGeminiProtocolProfileOf(input protocolPredicateInput) bool {
	return accountscore.IsGeminiProtocolProfileOf(toProtocolPredicate(input))
}

// ---- endpoint-mode defaults + write normalization ----

// endpointModeDefaultContext mirrors OpenAIEndpointModeDefaultContext /
// AnthropicEndpointModeDefaultContext / GeminiEndpointModeDefaultContext (the
// shared field set; unused fields stay empty per family).
type endpointModeDefaultContext struct {
	providerCode              string
	protocolCode              string
	protocolVersion           string
	providerProtocolProfileID string
	clientCompatibility       string
}

// toModeDefaultContext converts the facade-private default context into the
// neutral accountscore shape (包装转换，行为不变).
func toModeDefaultContext(input endpointModeDefaultContext) accountscore.ModeDefaultContext {
	return accountscore.ModeDefaultContext{
		ProviderCode:              input.providerCode,
		ProtocolCode:              input.protocolCode,
		ProtocolVersion:           input.protocolVersion,
		ProviderProtocolProfileID: input.providerProtocolProfileID,
	}
}

func (c endpointModeDefaultContext) predicate() protocolPredicateInput {
	return protocolPredicateInput{
		providerCode:              c.providerCode,
		protocolCode:              c.protocolCode,
		protocolVersion:           c.protocolVersion,
		providerProtocolProfileID: c.providerProtocolProfileID,
	}
}

func defaultOpenAIEndpointModes(input endpointModeDefaultContext) []string {
	return accountscore.DefaultOpenAIEndpointModes(toModeDefaultContext(input))
}

// normalizeEndpointModeList carries the shared array validation body of
// normalizeXEndpointModesForWrite: absent keys fall back to the defaults, an
// explicit null or a non-array value throws, values must belong to the family
// set, dedupe in order, non-empty.
// optionalValue carries the JS undefined-vs-null distinction for credential
// record fields: absent keys stay !present (defaults apply), explicit null
// arrives as present=true with a nil value (the array checks reject it).
type optionalValue struct {
	value   any
	present bool
}

func opt(value any) optionalValue { return optionalValue{value: value, present: true} }

// normalizeEndpointModeList carries the shared array validation body of
// normalizeXEndpointModesForWrite: absent keys fall back to the defaults, an
// explicit null or a non-array value throws, values must belong to the family
// set, dedupe in order, non-empty.
func normalizeEndpointModeList(value optionalValue, known func(string) bool, defaults []string, label string) ([]string, error) {
	if !value.present {
		return defaults, nil
	}
	list, ok := value.value.([]any)
	if !ok {
		return nil, errors.New(label + "必须是数组")
	}
	output := []string{}
	seen := map[string]bool{}
	for _, item := range list {
		text, ok := item.(string)
		if !ok || !known(text) {
			return nil, fmt.Errorf("%s包含不支持的能力：%s", label, renderUnsupportedValue(item))
		}
		if seen[text] {
			continue
		}
		seen[text] = true
		output = append(output, text)
	}
	if len(output) == 0 {
		return nil, errors.New(label + "至少选择一项")
	}
	return output, nil
}

// renderUnsupportedValue mirrors String(item) for the rejected entry.
func renderUnsupportedValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", value)
	}
}

func defaultAnthropicEndpointModes(input endpointModeDefaultContext) []string {
	return accountscore.DefaultAnthropicEndpointModes(toModeDefaultContext(input))
}

func defaultGeminiEndpointModes(endpointModeDefaultContext) []string {
	return accountscore.DefaultGeminiEndpointModes(accountscore.ModeDefaultContext{})
}

// ---- credential driver registry (account-credentials.registry.ts) ----

// credentialDriver mirrors ProviderAccountCredentialDriver for the write path.
type credentialDriver struct {
	id                string
	supportsContext   func(endpointModeDefaultContext) bool
	normalizeForWrite func(optionalValue, endpointModeDefaultContext) ([]string, error)
}

// providerAccountCredentialDrivers mirrors the registry order; lookup scans in
// order exactly like Node's find().
var providerAccountCredentialDrivers = []credentialDriver{
	{
		// gemini_openai_chat_v1beta 是 gemini 的 OpenAI 兼容子面（surface
		// openai_v1），接口能力按 openai 族词表归一。通用 openai /
		// openai-compatible 供应商已随通用连接器退场，此驱动只承载该子面。
		id: "gemini-openai-chat",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return normalizeProviderToken(c.providerCode) == geminiProviderCode &&
				profileUnpinnedMatches(c.providerProtocolProfileID, geminiOpenAIChatV1BetaProfileID) &&
				isOpenAIProtocolProfileOf(c.predicate())
		},
		normalizeForWrite: func(value optionalValue, c endpointModeDefaultContext) ([]string, error) {
			return normalizeOpenAIEndpointModesForWrite(value, c)
		},
	},
	{
		id: "gpt",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return isGptVendorCodeToken(c.providerCode) && isOpenAIProtocolProfileOf(c.predicate())
		},
		normalizeForWrite: func(value optionalValue, c endpointModeDefaultContext) ([]string, error) {
			return normalizeOpenAIEndpointModesForWrite(value, c)
		},
	},
		{
			id: "xai",
			supportsContext: func(c endpointModeDefaultContext) bool {
				return isXaiProviderCodeToken(c.providerCode) &&
					isOpenAIProtocolProfileOf(c.predicate()) &&
					profileMatches(c.providerProtocolProfileID, xaiOpenAIV1ProfileID)
			},
		normalizeForWrite: func(value optionalValue, c endpointModeDefaultContext) ([]string, error) {
			pinned := c
			pinned.providerCode = xaiProviderCode
			pinned.providerProtocolProfileID = xaiOpenAIV1ProfileID
			return normalizeOpenAIEndpointModesForWrite(value, pinned)
		},
	},
	{
		id: "deepseek",
		supportsContext: func(c endpointModeDefaultContext) bool {
			if !isDeepSeekProviderCodeToken(c.providerCode) {
				return false
			}
			if isOpenAIProtocolProfileOf(c.predicate()) && profileUnpinnedMatches(c.providerProtocolProfileID, deepSeekOpenAIV1ProfileID) {
				return true
			}
			return isAnthropicProtocolProfileOf(c.predicate()) && profileUnpinnedMatches(c.providerProtocolProfileID, deepSeekAnthropicV1ProfileID)
		},
		normalizeForWrite: normalizeDeepSeekEndpointModesForWrite,
	},
	{
		id: "anthropic",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return normalizeProviderToken(c.providerCode) == anthropicProviderCode &&
				isAnthropicProtocolProfileOf(c.predicate())
		},
		normalizeForWrite: func(value optionalValue, c endpointModeDefaultContext) ([]string, error) {
			return normalizeAnthropicEndpointModesForWrite(value, c)
		},
	},
	{
		id: "gemini",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return normalizeProviderToken(c.providerCode) == geminiProviderCode &&
				isGeminiProtocolProfileOf(c.predicate())
		},
		normalizeForWrite: func(value optionalValue, c endpointModeDefaultContext) ([]string, error) {
			return normalizeGeminiEndpointModesForWrite(value, c)
		},
	},
	{
		id: "glm",
		supportsContext: func(c endpointModeDefaultContext) bool {
			if !isGlmProviderCodeToken(c.providerCode) {
				return false
			}
			if isOpenAIProtocolProfileOf(c.predicate()) {
				return profileUnpinnedMatches(c.providerProtocolProfileID, glmGeneralOpenAIV1ProfileID)
			}
			return isAnthropicProtocolProfileOf(c.predicate()) && profileUnpinnedMatches(c.providerProtocolProfileID, glmCodingAnthropicV1ProfileID)
		},
		normalizeForWrite: normalizeGLMEndpointModesForWrite,
	},
	{
		// M3 媒体供应商（契约 §8）：minimax 唯一档案 profile_minimax_openai_v1
		//（openai 协议、API Key）。词表只放媒体 token——词表缺失会让管理面
		// 账户创建报「供应商协议档案未注册接口能力归一化：minimax」。
		id: "minimax",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return isMinimaxProviderCodeToken(c.providerCode) &&
				isOpenAIProtocolProfileOf(c.predicate()) &&
				profileUnpinnedMatches(c.providerProtocolProfileID, minimaxOpenAIV1ProfileID)
		},
		normalizeForWrite: normalizeMinimaxEndpointModesForWrite,
	},
	{
		// M3 媒体供应商（契约 §9.1）：volcengine 唯一档案
		// profile_volcengine_openai_v1（openai 协议、API Key）。词表收
		// chat 对（对话批）+ 视频/语音 token——词表缺失会让管理面账户创建报
		// 「供应商协议档案未注册接口能力归一化：volcengine」（同 minimax 结构
		// 先例）。
		id: "volcengine",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return isVolcengineProviderCodeToken(c.providerCode) &&
				isOpenAIProtocolProfileOf(c.predicate()) &&
				profileUnpinnedMatches(c.providerProtocolProfileID, volcengineOpenAIV1ProfileID)
		},
		normalizeForWrite: normalizeVolcengineEndpointModesForWrite,
	},
	{
		// M3 媒体供应商（契约 §10.1/§10.2）：qwen 唯一档案
		// profile_qwen_openai_v1（openai 协议、API Key）。词表收 chat 对
		//（对话批）+ 媒体 token（video_* 四值 + M3f audio_job_* 长转写四值）
		// ——词表缺失会让管理面账户创建报「供应商协议档案未注册接口能力归一
		// 化：qwen」（同 minimax/volcengine 结构先例）。
		id: "qwen",
		supportsContext: func(c endpointModeDefaultContext) bool {
			return isQwenProviderCodeToken(c.providerCode) &&
				isOpenAIProtocolProfileOf(c.predicate()) &&
				profileUnpinnedMatches(c.providerProtocolProfileID, qwenOpenAIV1ProfileID)
		},
		normalizeForWrite: normalizeQwenEndpointModesForWrite,
	},
	{
		// Kimi（moonshot，2026-11-30 第十家真实厂商接入批）：两个协议档案——
		// OpenAI 面 profile_moonshot_openai_v1（chat 对 + responses 对）、
		// Anthropic 兼容面 profile_moonshot_anthropic_v1（Messages 两值，不含
		// message_token_counting）。词表收窄到 Kimi 真实能力，不承接
		// images/audio/video/embeddings/rerank（同 minimax/volcengine/qwen
		// 结构先例；词表缺失会让管理面账户创建报「供应商协议档案未注册接口
		// 能力归一化：moonshot」）。
		id: "moonshot",
		supportsContext: func(c endpointModeDefaultContext) bool {
			if !isMoonshotProviderCodeToken(c.providerCode) {
				return false
			}
			if isOpenAIProtocolProfileOf(c.predicate()) {
				return profileUnpinnedMatches(c.providerProtocolProfileID, moonshotOpenAIV1ProfileID)
			}
			return isAnthropicProtocolProfileOf(c.predicate()) &&
				profileUnpinnedMatches(c.providerProtocolProfileID, moonshotAnthropicV1ProfileID)
		},
		normalizeForWrite: normalizeMoonshotEndpointModesForWrite,
	},
}

func normalizeOpenAIEndpointModesForWrite(value optionalValue, defaults endpointModeDefaultContext) ([]string, error) {
	return normalizeEndpointModeList(value, isOpenAIEndpointMode, defaultOpenAIEndpointModes(defaults), "上游接口能力")
}

func normalizeAnthropicEndpointModesForWrite(value optionalValue, defaults endpointModeDefaultContext) ([]string, error) {
	return normalizeEndpointModeList(value, isAnthropicEndpointMode, defaultAnthropicEndpointModes(defaults), "上游接口能力")
}

func normalizeGeminiEndpointModesForWrite(value optionalValue, defaults endpointModeDefaultContext) ([]string, error) {
	return normalizeEndpointModeList(value, isGeminiEndpointMode, defaultGeminiEndpointModes(defaults), "上游接口能力")
}

// normalizeDeepSeekEndpointModesForWrite mirrors the deepSeek driver body:
// anthropic profiles pin the messages pair, openai profiles normalize plainly.
func normalizeDeepSeekEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	anthropicMessagesModes := accountscore.StringSet(accountscore.AnthropicMessagesEndpointModeValues)
	if isAnthropicProtocolProfileOf(context.predicate()) || (normalizeProviderToken(context.protocolCode) == "" && profileMatches(context.providerProtocolProfileID, deepSeekAnthropicV1ProfileID)) {
		pinned := context
		pinned.providerCode = deepSeekProviderCode
		pinned.providerProtocolProfileID = deepSeekAnthropicV1ProfileID
		modes, err := normalizeAnthropicEndpointModesForWrite(value, pinned)
		if err != nil {
			return nil, err
		}
		unsupported := []string{}
		for _, mode := range modes {
			if !anthropicMessagesModes[mode] {
				unsupported = append(unsupported, mode)
			}
		}
		if len(unsupported) > 0 {
			return nil, fmt.Errorf("DeepSeek Anthropic 账户上游接口能力只支持 Messages API (JSON) 或 Messages API (Streaming)：%s",
				strings.Join(unsupported, ", "))
		}
		return modes, nil
	}
	pinned := context
	pinned.providerCode = deepSeekProviderCode
	return normalizeOpenAIEndpointModesForWrite(value, pinned)
}

// normalizeGLMEndpointModesForWrite mirrors the glm driver body: anthropic
// profiles pin the messages pair, openai profiles pin the chat pair + the M3
// video tokens (opt-in, cogvideo adapter; 契约 §7.1——词表缺失会让显式勾选
// 视频能力的 glm 账户在创建/编辑时被拒，/v1/video/generations 创建链按 video_create
// 候选过滤无账户可命中，与 M2 openai 族 video_* 同语义，不进默认集)。
func normalizeGLMEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	anthropicMessagesModes := accountscore.StringSet(accountscore.AnthropicMessagesEndpointModeValues)
	if isAnthropicProtocolProfileOf(context.predicate()) || (normalizeProviderToken(context.protocolCode) == "" && profileMatches(context.providerProtocolProfileID, glmCodingAnthropicV1ProfileID)) {
		pinned := context
		pinned.providerCode = glmProviderCode
		pinned.providerProtocolProfileID = glmCodingAnthropicV1ProfileID
		modes, err := normalizeAnthropicEndpointModesForWrite(value, pinned)
		if err != nil {
			return nil, err
		}
		unsupported := []string{}
		for _, mode := range modes {
			if !anthropicMessagesModes[mode] {
				unsupported = append(unsupported, mode)
			}
		}
		if len(unsupported) > 0 {
			return nil, fmt.Errorf("智谱 GLM Coding Anthropic 账户上游接口能力只支持 Messages API (JSON) 或 Messages API (Streaming)：%s",
				strings.Join(unsupported, ", "))
		}
		return modes, nil
	}
	pinned := context
	pinned.providerCode = glmProviderCode
	modes, err := normalizeOpenAIEndpointModesForWrite(value, pinned)
	if err != nil {
		return nil, err
	}
	unsupported := []string{}
	for _, mode := range modes {
		// M6 语音透传（契约 §7.2）：audio_speech / audio_transcription_json
		// 与 openai 族共享 token，glm 账户 opt-in 声明（官方通用根端点）。
		if !openAIChatEndpointModeSet[mode] && !glmVideoEndpointModeSet[mode] && !glmSpeechEndpointModeSet[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("智谱 GLM 账户上游接口能力只支持 对话补全 (JSON)、对话补全 (Streaming)、视频生成端点 (video_*) 或同步音频端点 (audio_speech/audio_transcription_json)：%s",
			strings.Join(unsupported, ", "))
	}
	return modes, nil
}

// normalizeMinimaxEndpointModesForWrite 是 minimax 媒体档案的写侧归一化
// （M3，契约 §8；沿 glm driver 结构）：值域校验用 openai 族词表（audio_
// speech/video_* 是跨协议共享 token），再收敛到 minimax 媒体集——chat/
// responses 等对话模式对 minimax 账户报错（档案 Capabilities 只声明媒体，
// MiniMax 聊天端点非 OpenAI Chat 形态）。默认集 audio_speech（TTS 健康检查
// 面）；video_* opt-in。
func normalizeMinimaxEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	pinned := context
	pinned.providerCode = minimaxProviderCode
	modes, err := normalizeOpenAIEndpointModesForWrite(optOrDefault(value, []string{"audio_speech"}), pinned)
	if err != nil {
		return nil, err
	}
	unsupported := []string{}
	for _, mode := range modes {
		if !minimaxMediaEndpointModeSet[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("MiniMax 账户上游接口能力只支持语音合成 (audio_speech) 或视频生成端点 (video_*)：%s",
			strings.Join(unsupported, ", "))
	}
	return modes, nil
}

// normalizeVolcengineEndpointModesForWrite 是 volcengine 档案的写侧归一化
// （M3，契约 §9.1 + M6 TTS §9.2 + 对话批 chat + 2026-10-17 图像域开通；沿
// minimax driver 结构）：值域校验用 openai 族词表（chat 对/video_*/audio_
// speech/images_json 是跨协议共享 token），再收敛到 volcengine 集——
// responses_json/responses_sse 等模式对 volcengine 账户报错（档案
// Capabilities 声明 chat+视频+语音+图像，无原生 Responses 面）。chat 对
// opt-in 可勾选（豆包对话 /api/v3/chat/completions）；images_json opt-in
// 可勾选（豆包 seedream 系 /api/v3/images/generations）；写侧缺省集
// video_get（只读任务查询，零费用档）不变。
func normalizeVolcengineEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	pinned := context
	pinned.providerCode = volcengineProviderCode
	modes, err := normalizeOpenAIEndpointModesForWrite(optOrDefault(value, []string{"video_get"}), pinned)
	if err != nil {
		return nil, err
	}
	unsupported := []string{}
	for _, mode := range modes {
		if !volcengineEndpointModeSet[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("火山方舟账户上游接口能力只支持对话补全端点 (chat)、视频生成端点 (video_*)、语音合成端点 (audio_speech)、图像生成端点 (images_json) 或长转写任务端点 (audio_job_*)：%s",
			strings.Join(unsupported, ", "))
	}
	return modes, nil
}

// normalizeQwenEndpointModesForWrite 是 qwen 档案的写侧归一化（M3 第五批，
// 契约 §10.1 + 对话批 chat；沿 volcengine driver 结构）：值域校验用 openai
// 族词表（chat 对/video_* / audio_job_* 是跨协议共享 token），再收敛到 qwen
// 集（chat 对 + video_* 视频四值 + M3f audio_job_* 长转写四值，契约 §10.2）
// ——responses_json/audio_speech 等模式对 qwen 账户报错（档案 Capabilities
// 声明 chat+视频+长转写，无原生 Responses 面且 CosyVoice TTS 未回填）。
// chat 对 opt-in 可勾选（qwen 对话 /compatible-mode/v1/chat/completions）；
// 默认集 video_get（只读任务查询，零费用档）不变。
func normalizeQwenEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	pinned := context
	pinned.providerCode = qwenProviderCode
	modes, err := normalizeEndpointModeList(
		optOrDefault(value, []string{"video_get"}),
		// 值域用「openai 公共词表 ∪ rerank_json」：qwen 新增的 rerank 不属于
		// openai 公共面，但要让后面的 provider 专属校验产出通义百炼格式的
		// 错误文案（responses/audio 等其余非法值沿用公共词表先放行、再由
		// qwenEndpointModeSet 拒绝），与 volcengine 分支的结构保持一致。
		func(mode string) bool { return isOpenAIEndpointMode(mode) || mode == "rerank_json" },
		defaultOpenAIEndpointModes(pinned),
		"上游接口能力",
	)
	if err != nil {
		return nil, err
	}
	unsupported := []string{}
	for _, mode := range modes {
		if !qwenEndpointModeSet[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("通义百炼账户上游接口能力只支持对话补全端点 (chat)、视频生成端点 (video_*)、向量端点 (embeddings_json)、重排端点 (rerank_json) 或长音频转写端点 (audio_job_*)：%s",
			strings.Join(unsupported, ", "))
	}
	return modes, nil
}

// normalizeMoonshotEndpointModesForWrite 是 Kimi（moonshot）两个协议档案的
// 写侧归一化（2026-11-30 接入批；沿 deepseek/glm 的双面 driver 结构）：
// Anthropic 面 pin 到 Messages 两值，OpenAI 面收敛到 chat 对 + responses 对。
// 两面都必须先过家族词表、再过 Kimi 专属集——否则 images/audio/video/
// embedding/rerank 等家族 token 会被静默接受，账户会声明不存在的上游能力。
func normalizeMoonshotEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	if isAnthropicProtocolProfileOf(context.predicate()) || (normalizeProviderToken(context.protocolCode) == "" && profileMatches(context.providerProtocolProfileID, moonshotAnthropicV1ProfileID)) {
		pinned := context
		pinned.providerCode = moonshotProviderCode
		pinned.providerProtocolProfileID = moonshotAnthropicV1ProfileID
		modes, err := normalizeAnthropicEndpointModesForWrite(value, pinned)
		if err != nil {
			return nil, err
		}
		anthropicMessagesModes := accountscore.StringSet(accountscore.AnthropicMessagesEndpointModeValues)
		unsupported := []string{}
		for _, mode := range modes {
			if !anthropicMessagesModes[mode] {
				unsupported = append(unsupported, mode)
			}
		}
		if len(unsupported) > 0 {
			return nil, fmt.Errorf("Kimi Anthropic 账户上游接口能力只支持 Messages API (JSON) 或 Messages API (Streaming)：%s",
				strings.Join(unsupported, ", "))
		}
		return modes, nil
	}
	pinned := context
	pinned.providerCode = moonshotProviderCode
	modes, err := normalizeOpenAIEndpointModesForWrite(value, pinned)
	if err != nil {
		return nil, err
	}
	unsupported := []string{}
	for _, mode := range modes {
		if !moonshotOpenAIEndpointModeSet[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("Kimi OpenAI 账户上游接口能力只支持 Chat Completions (JSON/Streaming) 或 Responses API (JSON/Streaming)：%s",
			strings.Join(unsupported, ", "))
	}
	return modes, nil
}

// optOrDefault 把缺省（!present）的可选值替换为固定默认（minimax/volcengine
// 写侧默认集不参与 DefaultOpenAIEndpointModes 的 chat 分支，单独承载）。默认
// 值经 anyStrings 包成 []any——normalizeEndpointModeList 的数组断言只认
// []any（凭据入口的 JSON 数组形态），包 []string 会让缺省键误报「上游接口
// 能力必须是数组」（M3 引入的先存缺陷，对话批修复：缺省键恢复文档语义的
// 默认集行为，对 minimax 同样生效）。
func optOrDefault(value optionalValue, defaults []string) optionalValue {
	if !value.present {
		return opt(anyStrings(defaults))
	}
	return value
}

// providerAccountCredentialDriverForContext mirrors
// providerAccountCredentialDriverForContext: normalize the provider token and
// fall back to the openai-compatible driver when both tokens are blank.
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

// profileUnpinnedMatches 供「一族只有一个档案」的 driver 分支使用：档案为空
// 时由 vendor + 协议面唯一确定该 driver，按通配放行；deepseek / glm 这类一
// vendor 多档案的驱动必须先用协议面区分族，不能走这里。
func profileUnpinnedMatches(profileID string, expected ...string) bool {
	return profileID == "" || profileMatches(profileID, expected...)
}

func providerAccountCredentialDriverForContext(context endpointModeDefaultContext) (*credentialDriver, error) {
	normalized := context
	normalized.providerCode = normalizeProviderToken(context.providerCode)
	// 九家真实厂商之外（含历史 generic_http 空 vendor 形态）不再有协议面兜底
	// 分派：没有驱动命中时由调用方按「供应商协议档案未注册接口能力归一化」拒绝。
	for index := range providerAccountCredentialDrivers {
		if providerAccountCredentialDrivers[index].supportsContext(normalized) {
			return &providerAccountCredentialDrivers[index], nil
		}
	}
	return nil, nil
}

// normalizeEndpointModesForWrite mirrors the storage helper of the same name:
// resolve the driver for the context and delegate; an unregistered context is
// a hard error.
func normalizeEndpointModesForWrite(value optionalValue, context endpointModeDefaultContext) ([]string, error) {
	driver, err := providerAccountCredentialDriverForContext(context)
	if err != nil {
		return nil, err
	}
	if driver == nil {
		providerCode := context.providerCode
		if providerCode == "" {
			providerCode = "unknown"
		}
		return nil, errors.New("供应商协议档案未注册接口能力归一化：" + providerCode)
	}
	return driver.normalizeForWrite(value, context)
}

// ---- compatibility asserts (batch + write paths) ----

// assertOpenAIEndpointModesCompatible 校验 openai 族声明集与客户端兼容性：
// OAuth 退场后只剩 Codex Responses 兼容约束（Codex 账户必须启用
// Responses Streaming）。
func assertOpenAIEndpointModesCompatible(modes []string, clientCompatibility string) error {
	if clientCompatibility == "codex_responses" && !containsString(modes, "responses_sse") {
		return errors.New("Codex Responses 账户上游接口能力必须启用 Responses API (Streaming)")
	}
	return nil
}

// assertAnthropicEndpointModesCompatible 校验 anthropic 族声明集。
func assertAnthropicEndpointModesCompatible(modes []string) error {
	known := stringSet(anthropicEndpointModeValues)
	unsupported := []string{}
	for _, mode := range modes {
		if !known[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return fmt.Errorf("Anthropic 账户上游接口能力不支持：%s", strings.Join(unsupported, ", "))
	}
	if !containsString(modes, "messages_json") && !containsString(modes, "messages_sse") {
		return errors.New("Anthropic 账户上游接口能力必须至少启用 Messages API (JSON) 或 Messages API (Streaming)")
	}
	return nil
}

// assertGeminiEndpointModesCompatible 校验 gemini 原生族声明集。
func assertGeminiEndpointModesCompatible(modes []string) error {
	known := stringSet(geminiEndpointModeValues)
	unsupported := []string{}
	for _, mode := range modes {
		if !known[mode] {
			unsupported = append(unsupported, mode)
		}
	}
	if len(unsupported) > 0 {
		return fmt.Errorf("Gemini 账户上游接口能力不支持：%s", strings.Join(unsupported, ", "))
	}
	for _, mode := range []string{"generate_content_json", "generate_content_sse", "interactions_json", "interactions_sse"} {
		if containsString(modes, mode) {
			return nil
		}
	}
	return errors.New("Gemini 账户上游接口能力必须至少启用 generateContent、streamGenerateContent 或 Interactions")
}

// assertEndpointModesCompatible 按协议面分派的批量/写入兼容断言，未知协议
// 族直通（legacy hybrid token 的整段豁免门已随 §555 终态扫描拆除）。
func assertEndpointModesCompatible(providerCode, clientCompatibility string, profile protocolPredicateInput, modes []string) error {
	if isAnthropicProtocolProfileOf(profile) {
		return assertAnthropicEndpointModesCompatible(modes)
	}
	if isOpenAIProtocolProfileOf(profile) {
		return assertOpenAIEndpointModesCompatible(modes, clientCompatibility)
	}
	if isGeminiProtocolProfileOf(profile) {
		return assertGeminiEndpointModesCompatible(modes)
	}
	return nil
}

// ---- health check endpoint mode (account-health-check-endpoint-mode.ts) ----

var accountHealthCheckEndpointModeOrder = []string{
	"images_json", "chat_json", "chat_sse", "responses_json", "responses_sse",
	"messages_json", "messages_sse", "generate_content_json", "generate_content_sse",
	"interactions_json", "interactions_sse",
	// M1 同步音频探针形态（尾部，opt-in）。
	"audio_speech", "audio_transcription_json",
}

func isAccountHealthCheckEndpointMode(value string) bool {
	return accountHealthCheckEndpointModes[value]
}

// preferredHealthCheckEndpointMode 返回建户/导入缺省时的首选检查形态（流式优先，
// AI账户检查模型与人工测试设计 §健康检查请求形态 2026-10-19 定案）：真实流量以
// 流式为主，非流式 2xx 可能被上游伪造或退化为空完成（空 choices 仍回 200），
// 流式形态能更早暴露上游真实异常。
func preferredHealthCheckEndpointMode(providerCode, providerProtocolProfileID string) string {
	if providerProtocolProfileID == "profile_gemini_native_v1beta" {
		return "generate_content_sse"
	}
	if strings.Contains(providerProtocolProfileID, "anthropic") {
		return "messages_sse"
	}
	if providerCode == anthropicProviderCode {
		return "messages_sse"
	}
	if providerCode == gptVendorCode {
		return "responses_sse"
	}
	return "chat_sse"
}

// resolveDefaultHealthCheckEndpointMode mirrors resolveDefaultHealthCheckEndpointMode.
func resolveDefaultHealthCheckEndpointMode(providerCode, providerProtocolProfileID string, enabledModes []string) (string, error) {
	known := accountHealthCheckEndpointModes
	filtered := []string{}
	for _, mode := range enabledModes {
		if known[mode] {
			filtered = append(filtered, mode)
		}
	}
	preferred := preferredHealthCheckEndpointMode(providerCode, providerProtocolProfileID)
	if containsString(filtered, preferred) {
		return preferred, nil
	}
	// 首选未启用：流式优先（_sse 后缀），其后才取 JSON 形态（_json 后缀）。
	for _, mode := range filtered {
		if strings.HasSuffix(mode, "_sse") {
			return mode, nil
		}
	}
	for _, mode := range filtered {
		if strings.HasSuffix(mode, "_json") {
			return mode, nil
		}
	}
	if len(filtered) > 0 {
		return filtered[0], nil
	}
	return "", errors.New("账户至少需要启用一个可用于健康检查的请求形态")
}

// resolveHealthCheckEndpointMode mirrors resolveHealthCheckEndpointMode.
// modelSupportsImages: nil means the caller had no catalog evidence (Node
// passes account.healthCheckEndpointMode === 'images_json' in that slot).
func resolveHealthCheckEndpointMode(value *string, providerCode, providerProtocolProfileID string, enabledModes []string, modelSupportsImages *bool) (string, error) {
	if value == nil {
		return resolveDefaultHealthCheckEndpointMode(providerCode, providerProtocolProfileID, enabledModes)
	}
	if !isAccountHealthCheckEndpointMode(*value) {
		return "", errors.New("账户健康检查请求形态无效")
	}
	mode := *value
	if mode == "images_json" {
		if modelSupportsImages == nil || !*modelSupportsImages {
			return "", errors.New("检查模型未被模型目录证实支持 Images API")
		}
		return mode, nil
	}
	if !containsString(enabledModes, mode) {
		return "", fmt.Errorf("账户健康检查请求形态 %s 未启用", mode)
	}
	return mode, nil
}
