import type { ProviderDefinition } from '@/types/domain'

export const OPENAI_PROTOCOL_CODE = 'openai'
export const OPENAI_PROTOCOL_VERSION = 'v1'
export const GPT_VENDOR_CODE = 'gpt'
export const XAI_PROVIDER_CODE = 'xai'
export const DEEPSEEK_PROVIDER_CODE = 'deepseek'
export const GLM_PROVIDER_CODE = 'glm'
export const MINIMAX_PROVIDER_CODE = 'minimax'
export const VOLCENGINE_PROVIDER_CODE = 'volcengine'
export const QWEN_PROVIDER_CODE = 'qwen'
export const MOONSHOT_PROVIDER_CODE = 'moonshot'
/** 通用中转厂商标识（与后端 contracts.VendorGeneric 同值）。 */
export const GENERIC_VENDOR_CODE = 'generic'
export const ANTHROPIC_PROTOCOL_CODE = 'anthropic'
export const ANTHROPIC_PROTOCOL_VERSION = 'v1'
export const ANTHROPIC_PROVIDER_CODE = 'anthropic'
export const GEMINI_PROTOCOL_CODE = 'gemini'
export const GEMINI_PROTOCOL_VERSION = 'v1beta'
export const GEMINI_PROVIDER_CODE = 'gemini'
export const GPT_OPENAI_V1_PROFILE_ID = 'profile_gpt_openai_v1'
export const XAI_OPENAI_V1_PROFILE_ID = 'profile_xai_openai_v1'
export const DEEPSEEK_OPENAI_V1_PROFILE_ID = 'profile_deepseek_openai_v1'
export const DEEPSEEK_ANTHROPIC_V1_PROFILE_ID = 'profile_deepseek_anthropic_v1'
export const GLM_GENERAL_OPENAI_V1_PROFILE_ID = 'profile_glm_general_openai_v1'
export const GLM_CODING_OPENAI_V1_PROFILE_ID = 'profile_glm_coding_openai_v1'
export const GLM_CODING_ANTHROPIC_V1_PROFILE_ID = 'profile_glm_coding_anthropic_v1'
export const MINIMAX_OPENAI_V1_PROFILE_ID = 'profile_minimax_openai_v1'
// 2026-12-01 对话档放宽批：minimax 对话域两档各自持有档案身份；媒体档沿用的
// profile_minimax_openai_v1 是历史档案 ID（registry minimax_media 行）。
export const MINIMAX_CHAT_OPENAI_V1_PROFILE_ID = 'profile_minimax_chat_openai_v1'
export const MINIMAX_ANTHROPIC_V1_PROFILE_ID = 'profile_minimax_anthropic_v1'
export const VOLCENGINE_OPENAI_V1_PROFILE_ID = 'profile_volcengine_openai_v1'
// 火山 OpenSpeech 音频连接（registry preset volcengine_openspeech，契约 §9.2）
// 有独立档案身份（T254：profile_volcengine_openspeech_v1），不再与 ark 共用
// profile_volcengine_openai_v1。前端只引用档案 ID 常量，preset↔profile 映射
// 与协议面均由后端 connector-options 投影下发；保存链直接消费表单携带的
// connectionPresetCode，不做正/反查或 vendor 默认回落补偿。
export const VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID = 'profile_volcengine_openspeech_v1'
export const QWEN_OPENAI_V1_PROFILE_ID = 'profile_qwen_openai_v1'
export const MOONSHOT_OPENAI_V1_PROFILE_ID = 'profile_moonshot_openai_v1'
export const MOONSHOT_ANTHROPIC_V1_PROFILE_ID = 'profile_moonshot_anthropic_v1'
export const ANTHROPIC_ANTHROPIC_V1_PROFILE_ID = 'profile_anthropic_anthropic_v1'
export const GEMINI_NATIVE_V1BETA_PROFILE_ID = 'profile_gemini_native_v1beta'
export const GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID = 'profile_gemini_openai_chat_v1beta'
export const OPENAI_CHAT_COMPLETIONS_FAMILY = 'chat_completions'
export const OPENAI_RESPONSES_FAMILY = 'responses'
// M3 媒体新增（媒体设计 §9/契约 §8）：openai 协议族的厂商原生媒体端点族——
// minimax 档案（profile_minimax_openai_v1）只挂这两个族。
export const OPENAI_VIDEO_GENERATION_FAMILY = 'video_generation'
export const OPENAI_TTS_FAMILY = 'tts'
// 五域独立域同族改名族（自定义模型与模型映射设计 §6.2，2026-11-26）：模型名
// 改写不改变请求/响应结构，上游面仍是对应域的 OpenAI 形态端点。
export const OPENAI_IMAGES_FAMILY = 'images'
export const OPENAI_EMBEDDINGS_FAMILY = 'embeddings'
export const OPENAI_RERANK_FAMILY = 'rerank'
export const OPENAI_AUDIO_TRANSCRIPTION_FAMILY = 'audio_transcription'
export const ANTHROPIC_MESSAGES_FAMILY = 'messages'
export const ANTHROPIC_MODELS_FAMILY = 'models'
export const ANTHROPIC_MESSAGE_TOKEN_COUNTING_FAMILY = 'message_token_counting'
export const GEMINI_GENERATE_CONTENT_FAMILY = 'generate_content'
export const GEMINI_STREAM_GENERATE_CONTENT_FAMILY = 'stream_generate_content'
export const GEMINI_INTERACTIONS_FAMILY = 'interactions'
export const GEMINI_COUNT_TOKENS_FAMILY = 'count_tokens'
export const GEMINI_EMBED_CONTENT_FAMILY = 'embed_content'

export function normalizeProviderToken(value: unknown): string {
  return String(value ?? '').trim().toLowerCase()
}

export function isOpenAIProtocolProvider(provider?: Pick<ProviderDefinition, 'protocolCode' | 'protocolVersion'>): boolean {
  return normalizeProviderToken(provider?.protocolCode) === OPENAI_PROTOCOL_CODE
    && normalizeProviderToken(provider?.protocolVersion) === OPENAI_PROTOCOL_VERSION
}

export function isOpenAIProtocolProfile(profile?: { protocolCode?: string; protocolVersion?: string }): boolean {
  return normalizeProviderToken(profile?.protocolCode) === OPENAI_PROTOCOL_CODE
    && normalizeProviderToken(profile?.protocolVersion) === OPENAI_PROTOCOL_VERSION
}

export function isAnthropicProtocolProfile(profile?: { protocolCode?: string; protocolVersion?: string }): boolean {
  return normalizeProviderToken(profile?.protocolCode) === ANTHROPIC_PROTOCOL_CODE
    && normalizeProviderToken(profile?.protocolVersion) === ANTHROPIC_PROTOCOL_VERSION
}

export function isGeminiProtocolProfile(profile?: { protocolCode?: string; protocolVersion?: string }): boolean {
  return normalizeProviderToken(profile?.protocolCode) === GEMINI_PROTOCOL_CODE
    && normalizeProviderToken(profile?.protocolVersion) === GEMINI_PROTOCOL_VERSION
}

export function isGatewaySupportedProtocolProfile(profile?: { protocolCode?: string; protocolVersion?: string }): boolean {
  return isOpenAIProtocolProfile(profile) || isAnthropicProtocolProfile(profile) || isGeminiProtocolProfile(profile)
}

export function isGptVendorCode(value: unknown): boolean {
  return normalizeProviderToken(value) === GPT_VENDOR_CODE
}

export function isXaiProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === XAI_PROVIDER_CODE
}

export function isDeepSeekProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === DEEPSEEK_PROVIDER_CODE
}

export function isGlmProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === GLM_PROVIDER_CODE
}

export function isMinimaxProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === MINIMAX_PROVIDER_CODE
}

export function isVolcengineProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === VOLCENGINE_PROVIDER_CODE
}

export function isQwenProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === QWEN_PROVIDER_CODE
}

export function isGeminiProviderCode(value: unknown): boolean {
  return normalizeProviderToken(value) === GEMINI_PROVIDER_CODE
}

// profile↔preset 的档案映射只由后端 connector-options 投影下发（registry
// 单一真源）；前端不再维护正/反查表，保存链直接消费表单携带的
// connectionPresetCode。

export function preferredDefaultProvider(providers: ProviderDefinition[]): ProviderDefinition | undefined {
  const enabledProviders = providers.filter((provider) => provider.enabled)
  return enabledProviders.find((provider) => isGptVendorCode(provider.code)) ?? enabledProviders[0]
}

export function preferredDefaultProviderCode(providers: ProviderDefinition[]): string {
  return preferredDefaultProvider(providers)?.code ?? ''
}

export function defaultProviderProtocolProfileId(provider?: Pick<ProviderDefinition, 'defaultProtocolProfileId' | 'protocolProfiles'>): string {
  if (!provider) return ''
  return provider.protocolProfiles.find((profile) => profile.id === provider.defaultProtocolProfileId)?.id
    || provider.protocolProfiles.find((profile) => profile.enabled)?.id
    || provider.protocolProfiles[0]?.id
    || provider.defaultProtocolProfileId
    || ''
}
