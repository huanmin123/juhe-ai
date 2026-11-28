import type {
  AccountSummary,
  AccountType,
  ProviderProtocolProfileDefinition,
  ProviderModelApiProtocol,
  ProviderModelPricing,
  ProviderModelReasoningEffort,
  ProviderModelServiceTier
} from '@/types/domain'
import { asString } from './accountBasicFormatters'
import { accountProviderProtocolKind } from './accountProviderCapabilities'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import type { AccountFormModel } from './accountFormTypes'
import { normalizeAccountModelMappings } from './accountModelMappingInput'

export interface AccountModelSelectOption {
  label: string
  value: string
  supportedApiProtocols?: ProviderModelApiProtocol[]
  supportedServiceTiers?: ProviderModelServiceTier[]
  supportedReasoningEfforts?: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort | null
}

// 非 chat 协议族：media/向量/重排（五域）不进入对话账户的模型下拉。这是
// 「域 → 协议」的语义边界，不是供应商/连接器清单。
const NON_CHAT_API_PROTOCOLS: ReadonlySet<ProviderModelApiProtocol> = new Set([
  'images',
  'video',
  'audio_speech',
  'audio_transcription',
  'embeddings',
  'rerank'
])

// 五域各域放行的协议集：媒体/向量/重排域的模型下拉只出现本域协议 + chat 协议。
const DOMAIN_API_PROTOCOLS: Partial<Record<AccountCapabilityDomain, ReadonlySet<ProviderModelApiProtocol>>> = {
  image: new Set(['images']),
  video: new Set(['video']),
  audio: new Set(['audio_speech', 'audio_transcription']),
  embedding: new Set(['embeddings']),
  rerank: new Set(['rerank'])
}

export function providerModelsToOptions(models: ProviderModelPricing[]): AccountModelSelectOption[] {
  return models.map((item) => ({
    label: item.model,
    value: item.model,
    supportedApiProtocols: item.supportedApiProtocols,
    supportedServiceTiers: item.supportedServiceTiers,
    supportedReasoningEfforts: item.supportedReasoningEfforts,
    defaultReasoningEffort: item.defaultReasoningEffort
  }))
}

export function providerModelsForProtocolProfile(
  models: AccountModelSelectOption[],
  profile?: ProviderProtocolProfileDefinition,
  accountType?: AccountType,
  capabilityDomain?: AccountCapabilityDomain
): AccountModelSelectOption[] {
  // v8-C：仅保留协议层过滤（域 mode 过滤之后的协议正确性）。gpt api_key 追加
  // 'images' 的分支已随对话域纯粹化（v8-A）删除——对话账户不再经此放行
  // image-only 模型，图像域账户由域 mode 过滤 + 媒体域 token 过滤承担。
  const allowedProtocols = providerProfileModelProtocols(profile, accountType, capabilityDomain)
  if (!allowedProtocols.size) return models
  return models.filter((item) => {
    const protocols = item.supportedApiProtocols ?? []
    return protocols.length === 0 || protocols.some((protocol) => allowedProtocols.has(protocol))
  })
}

function providerProfileModelProtocols(
  profile?: ProviderProtocolProfileDefinition,
  accountType?: AccountType,
  capabilityDomain?: AccountCapabilityDomain
): Set<ProviderModelApiProtocol> {
  const endpointProtocols = (profile?.endpointFamilies ?? [])
    .map((family) => typeof family === 'string' ? family : family.code)
    .filter((value): value is ProviderModelApiProtocol => Boolean(value))
  if (endpointProtocols.length) {
    // OpenAI OAuth 的写侧词表只有 Responses 对（后端
    // openAIFamilyVocabulary("oauth")）：共用 profile 的 endpointFamilies 仍含
    // chat，但 OAuth 账户不能保存 chat mode，模型下拉也必须收敛到 responses，
    // 避免把 chat-only 模型展示成可调度支持模型。
    if (accountType === 'oauth' && accountProviderProtocolKind(profile) === 'openai_v1') {
      return new Set(['responses'])
    }
    // 2026-11-27 P5c2：档案 endpointFamilies 现在同时承载 chat 族与五域媒体族
    // （投影装配按域派生），模型下拉按当前域放行：chat 协议始终放行，五域协议
    // 只在其对应域放行（chat 域不出现媒体/向量/重排模型，embedding 域不出现
    // rerank/video 等）。
    const domain = capabilityDomain ?? 'chat'
    const protocols = new Set<ProviderModelApiProtocol>()
    for (const protocol of endpointProtocols) {
      if (!NON_CHAT_API_PROTOCOLS.has(protocol)) {
        protocols.add(protocol)
        continue
      }
      if (domain !== 'chat' && DOMAIN_API_PROTOCOLS[domain]?.has(protocol)) protocols.add(protocol)
    }
    // 2026-11-20 向量/重排协议补齐批：endpointFamilies 只表达 chat/responses/
    // 媒体族，向量的 OpenAI 兼容面与 qwen 重排面不在族表内。2026-11-27 P5c2：
    // 改读 connector-options 投影的 `connectorUsage`（域归属），不再按档案
    // endpoint modes 反推；五域声明集退役后 endpointModesForProfile 对五域恒空，
    // 不能再作为协议放行依据。glm / volcengine / xai / deepseek 的投影域不含
    // embedding/rerank，自然不会放行对应协议。
    const domains = new Set<string>()
    for (const [type, usage] of Object.entries(profile?.connectorUsage ?? {})) {
      if (accountType && type !== accountType) continue
      for (const connectorDomain of usage?.domains ?? []) domains.add(connectorDomain)
    }
    if (domain === 'embedding' && domains.has('embedding')) protocols.add('embeddings')
    if (domain === 'rerank' && domains.has('rerank')) protocols.add('rerank')
    return protocols
  }
  if (profile?.protocolCode === 'openai') return new Set(['chat_completions', 'responses'])
  if (profile?.protocolCode === 'anthropic') return new Set(['messages', 'message_token_counting'])
  if (profile?.protocolCode === 'gemini') {
    return new Set(['generate_content', 'stream_generate_content', 'count_tokens', 'embed_content', 'interactions'])
  }
  return new Set()
}

export function cloneAccountName(name: string): string {
  const trimmed = name.trim()
  return trimmed ? `${trimmed} - 克隆` : ''
}

export function cloneAccountModelMappings(value: AccountSummary['modelMappings']): AccountFormModel['modelMappings'] {
  return normalizeAccountModelMappings(value)
}

export function accountTagNames(value: AccountSummary['tags']): string[] {
  return (value ?? []).map((tag) => tag.name).filter(Boolean)
}

export function sameTagNames(left: string[], right: AccountSummary['tags']): boolean {
  return stableTagKey(normalizeFormTagNames(left)) === stableTagKey(accountTagNames(right))
}

export function normalizeFormTagNames(value: string[]): string[] {
  const output: string[] = []
  const seen = new Set<string>()
  for (const item of value ?? []) {
    const name = item.replace(/\s+/g, ' ').trim()
    if (!name) continue
    const key = name
    if (seen.has(key)) continue
    seen.add(key)
    output.push(name)
  }
  return output
}

function stableTagKey(value: string[]): string {
  return normalizeFormTagNames(value).sort().join('\n')
}

export function accountApiKeysForForm(credentials: Record<string, unknown>): string[] {
  const values = Array.isArray(credentials.api_keys)
    ? credentials.api_keys
    : [credentials.api_key]
  const keys = values.map((value) => asString(value) ?? '').filter(Boolean)
  return keys.length ? keys : ['']
}

export function accountApiKeyWeightsForForm(credentials: Record<string, unknown>): number[] {
  const keys = accountApiKeysForForm(credentials)
  const rawWeights = Array.isArray(credentials.api_key_weights) ? credentials.api_key_weights : []
  return keys.map((_, index) => {
    const value = Number(rawWeights[index] ?? 1)
    return Number.isInteger(value) ? Math.min(100, Math.max(1, value)) : 1
  })
}
