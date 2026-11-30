import type {
  AccountClientCompatibility,
  AccountProtocolFamily,
  AccountSupportedEndpointMode,
  ProviderDefinition,
  ProviderProtocolProfileDefinition
} from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  DEEPSEEK_OPENAI_V1_PROFILE_ID,
  GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
  GLM_GENERAL_OPENAI_V1_PROFILE_ID,
  isGptVendorCode,
  isXaiProviderCode,
  isAnthropicProtocolProfile,
  isGeminiProtocolProfile,
  isOpenAIProtocolProfile
} from '@/shared/providerProtocol'

export type AccountProviderProtocolKind = 'openai_v1' | 'anthropic_v1' | 'gemini_v1beta' | 'unknown'
export type ClientCompatibilityCapability = 'openai_standard' | 'codex_responses' | 'anthropic_native' | 'claude_code'

export type AccountProviderProfileLike = {
  code?: string
  providerCode?: string
  id?: string
  providerProtocolProfileId?: string
  /** registry 连接 preset（v3 起的档案身份；旧 profile_* 常量仍作兼容比较）。 */
  presetCode?: string
  protocolCode?: string
  protocolVersion?: string
  /** 协议族单选（openai/anthropic/gemini/media）。 */
  protocolFamily?: AccountProtocolFamily
  capabilities?: string[]
  endpointFamilies?: Array<{ code?: string } | string>
  clientCompatibility?: AccountClientCompatibility
  /** connector-options 投影聚合（P5c2）：域归属与 chat 可声明 modes 的唯一来源。 */
  capabilityDomains?: string[]
  chatEndpointModes?: AccountSupportedEndpointMode[]
}

export const clientCompatibilityCapabilityOptions: Array<{ label: string; value: ClientCompatibilityCapability }> = [
  { label: 'OpenAI-compatible', value: 'openai_standard' },
  { label: 'Codex Responses', value: 'codex_responses' },
  { label: 'Anthropic API', value: 'anthropic_native' },
  { label: 'Claude Code', value: 'claude_code' }
]

export const chatEndpointModes: AccountSupportedEndpointMode[] = ['chat_json', 'chat_sse']
export const responsesEndpointModes: AccountSupportedEndpointMode[] = ['responses_json', 'responses_sse']
// images_json 是 openai 族的合法可表达能力（/v1/images 图像 lane 派发依赖它），
// 词表与后端 OpenAIEndpointModeValues 同构（images_json 居首）；但它只能显式
// 开启——defaultEndpointModesForAccount 会在默认集中过滤掉它。
export const openAIEndpointModes: AccountSupportedEndpointMode[] = [
  'images_json',
  'audio_speech',
  'audio_transcription_json',
  'video_create',
  'video_get',
  'video_content',
  'video_cancel',
  'audio_job_create',
  'audio_job_get',
  'audio_job_content',
  'audio_job_cancel',
  'realtime_session',
  'embeddings_json',
  ...chatEndpointModes,
  ...responsesEndpointModes
]
export const anthropicAccountEndpointModes: AccountSupportedEndpointMode[] = ['messages_json', 'messages_sse', 'message_token_counting']
export const geminiAccountEndpointModes: AccountSupportedEndpointMode[] = ['generate_content_json', 'generate_content_sse', 'count_tokens', 'embed_content', 'interactions_json', 'interactions_sse', 'audio_speech', 'video_create', 'video_get', 'video_content', 'video_cancel']
export const allAccountEndpointModes: AccountSupportedEndpointMode[] = [
  ...openAIEndpointModes,
  ...anthropicAccountEndpointModes,
  ...geminiAccountEndpointModes,
  'rerank_json'
]

export function accountProviderProtocolKind(profile?: AccountProviderProfileLike): AccountProviderProtocolKind {
  if (isOpenAIProtocolProfile(profile)) return 'openai_v1'
  if (isAnthropicProtocolProfile(profile)) return 'anthropic_v1'
  if (isGeminiProtocolProfile(profile)) return 'gemini_v1beta'
  return 'unknown'
}

export function defaultAccountClientCompatibilityForProvider(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition
}): AccountClientCompatibility {
  if (accountProviderProtocolKind(input.profile ?? input.provider) === 'anthropic_v1') {
    return 'anthropic_native'
  }
  return 'openai_standard'
}

export function effectiveAccountTestClientCompatibility(
  account: AccountProviderProfileLike,
  clientCompatibility: 'account_default' | AccountClientCompatibility
): AccountClientCompatibility {
  if (clientCompatibility !== 'account_default') return clientCompatibility
  if (accountProviderProtocolKind(account) === 'anthropic_v1') {
    return 'anthropic_native'
  }
  return 'openai_standard'
}

export function isGatewayTestableAccountProfile(profile?: AccountProviderProfileLike): boolean {
  return accountProviderProtocolKind(profile) !== 'unknown'
}

export function canSelectClientCompatibility(account: AccountProviderProfileLike): boolean {
  return accountProviderProtocolKind(account) === 'openai_v1'
    && (
      isGptVendorCode(account.providerCode)
      || isXaiProviderCode(account.providerCode)
      || profileSupportsCodexResponsesChatBridge(account)
    )
}

export function accountClientCompatibilityCapabilities(account: AccountProviderProfileLike): ClientCompatibilityCapability[] {
  const protocolKind = accountProviderProtocolKind(account)
  if (protocolKind === 'anthropic_v1') {
    return ['anthropic_native', 'claude_code']
  }
  if (protocolKind === 'gemini_v1beta') {
    return ['openai_standard']
  }
  if (protocolKind !== 'openai_v1') {
    return ['openai_standard']
  }
  return isGptVendorCode(account.providerCode)
    || isXaiProviderCode(account.providerCode)
    || profileSupportsCodexResponsesChatBridge(account)
    ? ['openai_standard', 'codex_responses']
    : ['openai_standard']
}

export function clientCompatibilityCapabilityLabel(value: ClientCompatibilityCapability): string {
  return clientCompatibilityCapabilityOptions.find((option) => option.value === value)?.label ?? value
}

export function fixedCompatibilityLabel(accounts: AccountProviderProfileLike[]): string {
  return accounts.length ? '测试请求形态' : '客户端兼容'
}

export function fixedCompatibilityText(accounts: AccountProviderProfileLike[]): string {
  if (accounts.some((account) => accountProviderProtocolKind(account) === 'gemini_v1beta')) {
    return 'Gemini API 请求'
  }
  if (accounts.some((account) => accountProviderProtocolKind(account) === 'anthropic_v1')) {
    return 'Anthropic API 请求'
  }
  const capabilities = new Set(accounts.flatMap(accountClientCompatibilityCapabilities))
  if (capabilities.has('codex_responses') && !capabilities.has('openai_standard')) {
    return 'Codex Responses 请求'
  }
  return 'OpenAI-compatible 请求'
}

export function defaultEndpointModesForAccount(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
  clientCompatibility?: AccountClientCompatibility
}): AccountSupportedEndpointMode[] {
  // P5c2：默认集是对外声明集的子集，唯一来源是投影的 chat endpoint modes。
  // 五域不声明 endpoint modes（applyMediaCreateDefaults 清空表单切片），本函数
  // 只服务 chat 域；端点形态自动派生，不再有账户类型收窄分支。
  const profile = input.profile ?? input.provider
  return endpointModesForProfile(profile, 'chat')
}

export function profileSupportsCodexResponsesChatBridge(profile?: AccountProviderProfileLike): boolean {
  const ids = new Set([profile?.providerProtocolProfileId, profile?.id, profile?.presetCode].filter(Boolean))
  return ids.has(GLM_GENERAL_OPENAI_V1_PROFILE_ID)
    || ids.has(DEEPSEEK_OPENAI_V1_PROFILE_ID)
    || ids.has(GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID)
    || ids.has('deepseek_openai_v1')
    || ids.has('glm_general_openai_v1')
    || ids.has('gemini_openai_chat_v1beta')
}

/**
 * 档案在指定能力域可声明的 chat endpoint modes：直接读 connector-options 投影
 * （`chatEndpointModes`）。五域（image/audio/video/embedding/rerank）恒返回空集：
 * 声明集自 2026-11-21 五域退役后只属于 chat 域。
 */
export function endpointModesForProfile(
  profile?: AccountProviderProfileLike,
  capabilityDomain?: AccountCapabilityDomain
): AccountSupportedEndpointMode[] {
  if ((capabilityDomain ?? 'chat') !== 'chat') return []
  return [...(profile?.chatEndpointModes ?? [])]
}
