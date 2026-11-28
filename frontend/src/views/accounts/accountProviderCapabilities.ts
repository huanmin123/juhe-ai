import type {
  AccountClientCompatibility,
  AccountSupportedEndpointMode,
  AccountType,
  ProviderDefinition,
  ProviderProtocolProfileConnectorUsage,
  ProviderProtocolProfileDefinition
} from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  DEEPSEEK_OPENAI_V1_PROFILE_ID,
  GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
  GLM_CODING_OPENAI_V1_PROFILE_ID,
  GLM_GENERAL_OPENAI_V1_PROFILE_ID,
  isGptVendorCode,
  isGeminiProviderCode,
  isXaiProviderCode,
  isAnthropicProtocolProfile,
  isGeminiProtocolProfile,
  isOpenAIProtocolProfile
} from '@/shared/providerProtocol'

export type AccountProviderProtocolKind = 'openai_v1' | 'anthropic_v1' | 'gemini_v1beta' | 'unknown'
export type ManagedOAuthProviderKind = 'openai' | 'anthropic' | 'gemini' | 'grok'
export type ClientCompatibilityCapability = 'openai_standard' | 'codex_responses' | 'anthropic_native' | 'claude_code'

export type AccountProviderProfileLike = {
  code?: string
  providerCode?: string
  id?: string
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  accountTypes?: AccountType[]
  capabilities?: string[]
  endpointFamilies?: Array<{ code?: string } | string>
  type?: AccountType
  clientCompatibility?: AccountClientCompatibility
  /** connector-options 投影聚合（P5c2）：域归属与 chat 可声明 modes 的唯一来源。 */
  capabilityDomains?: string[]
  connectorUsage?: Partial<Record<AccountType, ProviderProtocolProfileConnectorUsage>>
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
// M1 同步音频新增 audio_speech（POST /v1/audio/speech）与
// audio_transcription_json（POST /v1/audio/transcriptions|translations），与
// accounts.health_check_endpoint_mode CHECK 及 gatewaypreauth 端点模式词表同步
// （音频设计 §11.1/§11.6）；M2 视频新增 video_create（POST /v1/video/generations）、
// video_get（GET /v1/video/generations|/v1/video/generations/{id}）、video_content
// （GET /v1/video/generations/{id}/content）、video_cancel（DELETE /v1/video/generations/{id}），同步
// 口径同上（媒体设计 §11.6）；同样只能显式开启，不进默认集（视频不做自动
// 真实生成探针，媒体设计 §11.9）。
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
  // 2026-11-20 向量协议补齐批：OpenAI 兼容 /v1/embeddings（后端
  // OpenAIEndpointModeValues 同批收录）。2026-11-21 向量/重排独立域拆分后，该
  // mode 只属于 embedding 域 lane：词表保留（openAIVocabulary 含它，gpt 词表
  // 求交依据），是否可勾选由 endpointModesForProfile 按域参数化决定（仅
  // embedding 域且 gpt 承载，§5 矩阵），chat 域不再出现。
  'embeddings_json',
  ...chatEndpointModes,
  ...responsesEndpointModes
]
export const anthropicAccountEndpointModes: AccountSupportedEndpointMode[] = ['messages_json', 'messages_sse', 'message_token_counting']
// gemini 族含 audio_speech（gemini TTS 经混合账户跨协议转换服务
// /v1/audio/speech，契约 §5.1）与 M3 视频四值 video_create / video_get /
// video_content / video_cancel（gemini Veo 经 veo adapter 承载
// predictLongRunning 形态，契约 §5.2）：与 openai 族的 audio/video 值同样
// 只能显式开启（defaultEndpointModesForAccount 过滤，不进默认集）。
// audio_speech 与 video_* 是跨协议共享 token（同时属于 openai/gemini 词表），
// 协议互斥校验按非共享 token 判定。
export const geminiAccountEndpointModes: AccountSupportedEndpointMode[] = ['generate_content_json', 'generate_content_sse', 'count_tokens', 'embed_content', 'interactions_json', 'interactions_sse', 'audio_speech', 'video_create', 'video_get', 'video_content', 'video_cancel']
export const allAccountEndpointModes: AccountSupportedEndpointMode[] = [
  ...openAIEndpointModes,
  ...anthropicAccountEndpointModes,
  ...geminiAccountEndpointModes,
  // rerank_json 属 rerank 域单值 lane（2026-11-21 拆分），不属于 OpenAI 兼容词表：
  // 仅 qwen DashScope 原生 text-rerank 承载（对外 Cohere/Jina 形态），由 provider
  // 分支按域显式追加；收进全局词表用于 normalize/validate 的白名单，避免 rerank
  // 域账户已勾选的 rerank 在保存时被静默丢弃。
  'rerank_json'
]

export function accountProviderProtocolKind(profile?: AccountProviderProfileLike): AccountProviderProtocolKind {
  if (isOpenAIProtocolProfile(profile)) return 'openai_v1'
  if (isAnthropicProtocolProfile(profile)) return 'anthropic_v1'
  if (isGeminiProtocolProfile(profile)) return 'gemini_v1beta'
  return 'unknown'
}

export function providerProfileSupportsAccountType(
  type: AccountType,
  provider?: ProviderDefinition,
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
): boolean {
  if (profile && 'type' in profile && profile.type === type) return true
  const accountTypes = profile?.accountTypes?.length ? profile.accountTypes : provider?.accountTypes ?? []
  return accountTypes.includes(type)
}

export function canCreateOAuthAccount(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
}): boolean {
  return providerProfileSupportsAccountType('oauth', input.provider, input.profile)
    && isGptVendorCode(providerCodeForOAuthFlow(input))
    && accountProviderProtocolKind(input.profile ?? input.provider) === 'openai_v1'
}

export function canManageNativeOAuthAccount(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
}): boolean {
  return managedOAuthProviderKind(input) !== undefined
}

export function managedOAuthProviderKind(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
}): ManagedOAuthProviderKind | undefined {
  const providerCode = providerCodeForOAuthFlow(input)
  const protocolKind = accountProviderProtocolKind(input.profile ?? input.provider)
  if (isGptVendorCode(providerCode)
    && protocolKind === 'openai_v1'
    && providerProfileSupportsAccountType('oauth', input.provider, input.profile)) {
    return 'openai'
  }
  if (providerCode === 'anthropic'
    && protocolKind === 'anthropic_v1'
    && providerProfileSupportsAccountType('oauth', input.provider, input.profile)) {
    return 'anthropic'
  }
  if (isGeminiProviderCode(providerCode)
    && protocolKind === 'gemini_v1beta'
    && providerProfileSupportsAccountType('google_oauth', input.provider, input.profile)) {
    return 'gemini'
  }
  if (isXaiProviderCode(providerCode)
    && protocolKind === 'openai_v1'
    && providerProfileSupportsAccountType('oauth', input.provider, input.profile)) {
    return 'grok'
  }
  return undefined
}

export function supportsOAuthAccountType(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
}): boolean {
  return providerProfileSupportsAccountType('oauth', input.provider, input.profile)
}

export function defaultAccountClientCompatibilityForProvider(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition
}): AccountClientCompatibility {
  if (accountProviderProtocolKind(input.profile ?? input.provider) === 'anthropic_v1') {
    return 'anthropic_native'
  }
  return canCreateOAuthAccount(input) ? 'codex_responses' : 'openai_standard'
}

export function effectiveAccountTestClientCompatibility(
  account: AccountProviderProfileLike,
  clientCompatibility: 'account_default' | AccountClientCompatibility
): AccountClientCompatibility {
  if (account.type === 'oauth'
    && isGptVendorCode(account.providerCode)
    && accountProviderProtocolKind(account) === 'openai_v1') {
    return 'codex_responses'
  }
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
  return account.type === 'api_key'
    && accountProviderProtocolKind(account) === 'openai_v1'
    && (
      isGptVendorCode(account.providerCode)
      || isXaiProviderCode(account.providerCode)
      || profileSupportsCodexResponsesChatBridge(account)
    )
}

export function accountClientCompatibilityCapabilities(account: AccountProviderProfileLike): ClientCompatibilityCapability[] {
  const protocolKind = accountProviderProtocolKind(account)
  if (protocolKind === 'anthropic_v1') {
    return account.type === 'api_key'
      ? ['anthropic_native', 'claude_code']
      : ['anthropic_native']
  }
  if (protocolKind === 'gemini_v1beta') {
    return ['openai_standard']
  }
  if (protocolKind !== 'openai_v1') {
    return ['openai_standard']
  }
  if (account.type === 'oauth') {
    return isGptVendorCode(account.providerCode) ? ['codex_responses'] : ['openai_standard']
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
  type: AccountType
  clientCompatibility?: AccountClientCompatibility
}): AccountSupportedEndpointMode[] {
  // P5c2：默认集是对外声明集的子集，唯一来源是投影的 chat endpoint modes。
  // 五域不声明 endpoint modes（applyMediaCreateDefaults 清空表单切片），本函数
  // 只服务 chat 域；OpenAI OAuth 连接器的可声明面由 registry 收窄为 Responses 对
  // （gpt/xai oauth 行），这里再按协议面求交一层，防止共用档案的 chat 对泄漏。
  const profile = input.profile ?? input.provider
  const modes = endpointModesForProfile(profile, input.type, 'chat')
  if (input.type === 'oauth' && accountProviderProtocolKind(profile) === 'openai_v1') {
    return modes.filter((mode) => responsesEndpointModes.includes(mode))
  }
  return modes
}

export function profileSupportsCodexResponsesChatBridge(profile?: AccountProviderProfileLike): boolean {
  const profileId = profile?.providerProtocolProfileId ?? profile?.id
  return profileId === GLM_GENERAL_OPENAI_V1_PROFILE_ID
    || profileId === GLM_CODING_OPENAI_V1_PROFILE_ID
    || profileId === DEEPSEEK_OPENAI_V1_PROFILE_ID
    || profileId === GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID
}

/**
 * 档案某账户类型可声明的 chat endpoint modes：直接读 connector-options 投影聚合
 * （`connectorUsage[accountType].chatEndpointModes`）。2026-11-27 P5c2 起不再按
 * 协议族推断、也没有任何供应商分支——允许组合的全部事实由 registry 编码。
 *
 * - 五域（image/audio/video/embedding/rerank）恒返回空集：声明集自 2026-11-21
 *   五域退役后只属于 chat 域，五域建户只看域归属（`capabilityDomainAccountTypes`）。
 * - 未指定账户类型时返回该档案全部连接器类型的并集（调用方只掌握档案形状、
 *   不掌握具体类型的场景，如模型下拉的协议过滤）。
 */
export function endpointModesForProfile(
  profile?: AccountProviderProfileLike,
  accountType?: AccountType,
  capabilityDomain?: AccountCapabilityDomain
): AccountSupportedEndpointMode[] {
  if ((capabilityDomain ?? 'chat') !== 'chat') return []
  const usage = connectorUsageForAccountType(profile, accountType)
  return usage ? [...usage.chatEndpointModes] : []
}

function connectorUsageForAccountType(
  profile: AccountProviderProfileLike | undefined,
  accountType: AccountType | undefined
): ProviderProtocolProfileConnectorUsage | undefined {
  const usage = profile?.connectorUsage
  if (!usage) return undefined
  const type = String(accountType ?? '').trim()
  if (type) return usage[type]
  const merged: ProviderProtocolProfileConnectorUsage = { domains: [], chatEndpointModes: [] }
  for (const entry of Object.values(usage)) {
    if (!entry) continue
    for (const domain of entry.domains) {
      if (!merged.domains.includes(domain)) merged.domains.push(domain)
    }
    for (const mode of entry.chatEndpointModes) {
      if (!merged.chatEndpointModes.includes(mode)) merged.chatEndpointModes.push(mode)
    }
  }
  return merged
}

function providerCodeForOAuthFlow(input: {
  provider?: ProviderDefinition
  profile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
}): string | undefined {
  return input.profile?.providerCode ?? input.provider?.code
}
