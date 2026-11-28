import { api } from '@/api/client'
import type { ConnectorOption } from '@/api/domains/connectorOptions'
import { normalizeProviderToken } from '@/shared/providerProtocol'
import type {
  AccountSupportedEndpointMode,
  AccountType,
  ProviderDefinition,
  ProviderProtocolProfileConnectorUsage,
  ProviderProtocolProfileDefinition
} from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'

// 账户表单供应商/协议档案的投影装配（自定义模型与模型映射设计 §302/§304，
// 2026-11-27 P5c2）：`GET /accounts/connector-options` 是连接器身份、能力域、
// 可声明 endpoint modes 与默认上游的唯一来源。本模块只做投影的读取与聚合，
// 不维护任何供应商清单、域矩阵或 profile_* 常量；表单、创建墙、保存校验与
// 模型下拉都消费装配后的 `ProviderDefinition`。
//
// 失败语义：投影读取失败不缓存、不回落本地常量，由调用方（账户列表装载）
// 置错误态并阻止创建/编辑；此时 `providers` 保持 `/providers/*` 的
// identity-only 形状（无协议档案），错误必须对用户可观察。

/** 读取投影的六个能力域（与 `connector-options` 契约同序）。 */
export const ACCOUNT_CONNECTOR_CATALOG_DOMAINS: readonly AccountCapabilityDomain[] = [
  'chat',
  'embedding',
  'rerank',
  'video',
  'audio',
  'image'
]

/**
 * 按 connectorId 合并后的投影项：`domains` 为该连接器支持的全部域，
 * `chatEndpointModes` 仅 chat 域非空（五域恒空，五域退役设计 §3）。
 */
export interface AccountConnectorCatalogEntry {
  connectorId: string
  displayName: string
  vendorCode: string
  accountType: AccountType
  oauthType: string
  /** registry 连接预设 code（`protocolProfileId` 字段原值）。 */
  presetCode: string
  /** preset 对应的历史档案 id（`providerProtocolProfileId` 字段原值）。 */
  providerProfileId: string
  /** 该连接器所属 preset 是其 vendor 的新建默认协议档案（每 vendor 恰一个 preset）。 */
  defaultProtocolProfile: boolean
  protocolSurfaceCode: string
  defaultBaseUrl: string
  domains: AccountCapabilityDomain[]
  chatEndpointModes: AccountSupportedEndpointMode[]
}

let catalogCache: Promise<AccountConnectorCatalogEntry[]> | undefined

/**
 * 并行读取六域投影并按 connectorId 合并。成功结果在模块级缓存；任一域失败
 * 都不写入缓存（下次调用重试），错误原样上抛给调用方展示。
 */
export function loadAccountConnectorCatalog(): Promise<AccountConnectorCatalogEntry[]> {
  if (catalogCache) return catalogCache
  const request = Promise.all(
    ACCOUNT_CONNECTOR_CATALOG_DOMAINS.map(async (domain) => ({
      domain,
      options: await api.connectorOptions.list(domain)
    }))
  ).then((perDomain) => mergeConnectorOptions(perDomain))
  catalogCache = request.catch((error: unknown) => {
    catalogCache = undefined
    throw error
  })
  return catalogCache
}

/** 测试或身份/作用域切换后清空投影缓存（只含只读元数据）。 */
export function resetAccountConnectorCatalogCache(): void {
  catalogCache = undefined
}

/**
 * 把投影装配到 `/providers/*` 的供应商清单上：
 * - 按 vendorCode 生成该 vendor 全部连接 preset 的 `protocolProfiles`；
 * - 补齐 provider 级 `accountTypes` / `capabilities` 与默认档案身份；
 * - id/code/name/enabled/peakWindows/defaultHealthCheckModel/defaultSupportedModels
 *   等供应商元数据保持调用方传入值（仍来自 `/providers/*`）。
 *
 * 投影里有连接器但供应商清单缺失该 vendor 时不新增供应商（供应商启停/名单由
 * `/providers/*` 决定），对应连接器忽略。无连接器的供应商保持 identity-only。
 */
export async function enrichProviderDefinitionsWithConnectors(
  providers: ProviderDefinition[]
): Promise<ProviderDefinition[]> {
  const connectors = await loadAccountConnectorCatalog()
  return providers.map((provider) => assembleProviderDefinition(provider, connectors))
}

/**
 * 纯装配函数（单测入口）：按 vendorCode 过滤投影项，再按 preset 生成档案。
 * 不含任何 vendor 判断。
 */
export function buildConnectorProfiles(
  connectors: AccountConnectorCatalogEntry[],
  provider: ProviderDefinition
): ProviderProtocolProfileDefinition[] {
  const vendorCode = normalizeProviderToken(provider.code)
  const grouped = new Map<string, AccountConnectorCatalogEntry[]>()
  for (const connector of connectors) {
    if (normalizeProviderToken(connector.vendorCode) !== vendorCode) continue
    const preset = connector.presetCode.trim()
    if (!preset) continue
    const bucket = grouped.get(preset)
    if (bucket) bucket.push(connector)
    else grouped.set(preset, [connector])
  }
  // 排序稳定：preset 字典序；同一 preset 内 api_key 先于 oauth/google_oauth，
  // 再按 oauthType、connectorId 收敛，保证同一投影输入得到同一表单结构。
  return [...grouped.keys()]
    .sort(compareText)
    .map((preset) => buildConnectorProfile(preset, [...(grouped.get(preset) ?? [])].sort(compareConnectorRows), provider))
}

function buildConnectorProfile(
  preset: string,
  connectors: AccountConnectorCatalogEntry[],
  provider: ProviderDefinition
): ProviderProtocolProfileDefinition {
  const surface = protocolSurfaceFor(connectors[0]?.protocolSurfaceCode, preset)
  const accountTypes = uniqueText(connectors.map((connector) => connector.accountType))
  const domains = uniqueDomains(connectors.flatMap((connector) => connector.domains))
  const chatEndpointModes = uniqueModes(connectors.flatMap((connector) => connector.chatEndpointModes))
  const endpointFamilies = endpointFamiliesFor(chatEndpointModes, domains)
  const connectorUsage: Partial<Record<AccountType, ProviderProtocolProfileConnectorUsage>> = {}
  for (const connector of connectors) {
    const type = connector.accountType.trim()
    if (!type) continue
    const usage = connectorUsage[type] ?? { domains: [], chatEndpointModes: [] }
    usage.domains = uniqueDomains([...usage.domains, ...connector.domains])
    usage.chatEndpointModes = uniqueModes([...usage.chatEndpointModes, ...connector.chatEndpointModes])
    connectorUsage[type] = usage
  }
  return {
    // 表单仍以 profile_* 作内部身份；该 id 随 connector-options 投影下发
    // （registry ProfileID），前端不再维护翻译表。
    id: profileIdForConnector(connectors[0], preset),
    presetCode: preset,
    providerCode: provider.code,
    name: connectors[0]?.displayName?.trim() || provider.name,
    enabled: provider.enabled,
    protocolCode: surface.protocolCode,
    protocolVersion: surface.protocolVersion,
    baseUrl: connectors.find((connector) => connector.defaultBaseUrl.trim())?.defaultBaseUrl.trim() ?? provider.baseUrl,
    defaultHealthCheckModel: provider.defaultHealthCheckModel,
    accountTypes,
    capabilities: endpointFamilies.map((family) => family.code),
    endpointFamilies,
    capabilityDomains: domains,
    connectorUsage
  }
}

/**
 * 把投影装配到一个供应商定义上（单测/夹具与生产同逻辑）：档案取投影，
 * 默认档案取投影标记（不是排序第一），provider 级元数据保持调用方传入值。
 */
export function assembleProviderDefinition(
  provider: ProviderDefinition,
  connectors: AccountConnectorCatalogEntry[]
): ProviderDefinition {
  const profiles = buildConnectorProfiles(connectors, provider)
  if (!profiles.length) return provider
  const vendorCode = normalizeProviderToken(provider.code)
  const defaultPreset = connectors.find((connector) => (
    connector.defaultProtocolProfile && normalizeProviderToken(connector.vendorCode) === vendorCode
  ))?.presetCode
  const defaultProfile = defaultPreset
    ? profiles.find((profile) => profile.presetCode === defaultPreset)
    : undefined
  const primary = defaultProfile ?? profiles[0]
  const accountTypes = uniqueText(profiles.flatMap((profile) => profile.accountTypes))
  return {
    ...provider,
    defaultProtocolProfileId: primary.id,
    protocolCode: primary.protocolCode,
    protocolVersion: primary.protocolVersion,
    accountTypes: accountTypes.length ? accountTypes : provider.accountTypes,
    // capabilities 是服务端 /providers/* 的协议并集事实（models 内置目录派生），
    // 不是连接器域；投影装配不得覆盖。
    protocolProfiles: profiles
  }
}

function mergeConnectorOptions(
  perDomain: Array<{ domain: AccountCapabilityDomain; options: ConnectorOption[] }>
): AccountConnectorCatalogEntry[] {
  const merged = new Map<string, AccountConnectorCatalogEntry>()
  for (const { domain, options } of perDomain) {
    for (const option of options) {
      const connectorId = option.connectorId.trim()
      if (!connectorId) continue
      const domains = option.domains.filter(isCapabilityDomain)
      const chatEndpointModes = domain === 'chat' ? uniqueModes(option.endpointModeCombos) : []
      const existing = merged.get(connectorId)
      if (!existing) {
        merged.set(connectorId, {
          connectorId,
          displayName: String(option.displayName ?? '').trim(),
          vendorCode: String(option.vendorCode ?? '').trim(),
          accountType: String(option.accountType ?? '').trim(),
          oauthType: String(option.oauthType ?? '').trim(),
          presetCode: String(option.protocolProfileId ?? '').trim(),
          providerProfileId: String(option.providerProtocolProfileId ?? '').trim(),
          defaultProtocolProfile: option.defaultProtocolProfile === true,
          protocolSurfaceCode: String(option.protocolSurfaceCode ?? '').trim(),
          defaultBaseUrl: String(option.defaultBaseUrl ?? '').trim(),
          domains: uniqueDomains(domains),
          chatEndpointModes
        })
        continue
      }
      existing.defaultProtocolProfile = existing.defaultProtocolProfile || option.defaultProtocolProfile === true
      existing.domains = uniqueDomains([...existing.domains, ...domains])
      existing.chatEndpointModes = uniqueModes([...existing.chatEndpointModes, ...chatEndpointModes])
    }
  }
  return [...merged.values()].sort((left, right) => compareText(left.connectorId, right.connectorId))
}

const PROTOCOL_SURFACES: Record<string, { protocolCode: string; protocolVersion: string }> = {
  openai_v1: { protocolCode: 'openai', protocolVersion: 'v1' },
  anthropic_v1: { protocolCode: 'anthropic', protocolVersion: 'v1' },
  gemini_v1beta: { protocolCode: 'gemini', protocolVersion: 'v1beta' }
}

/** preset 的显示/表单档案 id 由投影携带，前端不再维护 profile↔preset 翻译。 */
function profileIdForConnector(connector: AccountConnectorCatalogEntry | undefined, preset: string): string {
  return connector?.providerProfileId || preset
}

/**
 * 协议面 → 前端协议对。空 surface 是纯媒体 preset（minimax / openspeech），
 * 沿用后端 openai/v1 pin 语义；非空但未登记的 surface 属于投影契约缺口，
 * 直接失败而不是静默按 OpenAI 面装配（会把新协议面的连接器错配到 /v1）。
 */
function protocolSurfaceFor(
  surface: string | undefined,
  preset: string
): { protocolCode: string; protocolVersion: string } {
  const key = normalizeProviderToken(surface)
  if (!key) return PROTOCOL_SURFACES.openai_v1
  const resolved = PROTOCOL_SURFACES[key]
  if (!resolved) {
    throw new Error(`连接器投影包含未登记的协议面：${surface}（preset ${preset}）`)
  }
  return resolved
}

// chat endpoint mode → 上游协议族（模型目录 supported_api_protocols 同源）。
// 只做投影 mode 到族的机器翻译，不是连接器清单。
const ENDPOINT_FAMILY_BY_CHAT_MODE: Record<string, { code: string; name: string }> = {
  chat_json: { code: 'chat_completions', name: 'Chat Completions' },
  chat_sse: { code: 'chat_completions', name: 'Chat Completions' },
  responses_json: { code: 'responses', name: 'Responses' },
  responses_sse: { code: 'responses', name: 'Responses' },
  messages_json: { code: 'messages', name: 'Messages' },
  messages_sse: { code: 'messages', name: 'Messages' },
  message_token_counting: { code: 'message_token_counting', name: 'Message Token Counting' },
  generate_content_json: { code: 'generate_content', name: 'Generate Content' },
  generate_content_sse: { code: 'stream_generate_content', name: 'Stream Generate Content' },
  count_tokens: { code: 'count_tokens', name: 'Count Tokens' },
  embed_content: { code: 'embed_content', name: 'Embed Content' },
  interactions_json: { code: 'interactions', name: 'Interactions' },
  interactions_sse: { code: 'interactions', name: 'Interactions' }
}

const ENDPOINT_FAMILY_ORDER: readonly string[] = [
  'chat_completions',
  'responses',
  'messages',
  'message_token_counting',
  'generate_content',
  'stream_generate_content',
  'count_tokens',
  'embed_content',
  'interactions',
  'images',
  'video',
  'audio_speech',
  'audio_transcription',
  'embeddings',
  'rerank'
]

// 能力域 → 协议族（模型目录 supported_api_protocols 同源词表）。这是域到协议
// 的机器翻译，不是连接器清单：五域在退役设计里不再声明 endpoint mode，但
// 模型下拉/分类标注仍需要协议族；audio 域由 Ark(TTS) 与 OpenSpeech(转写)
// 共同承载，故给两族并集（旧本地档案也是这两族）。
const MEDIA_FAMILIES_BY_DOMAIN: Partial<Record<AccountCapabilityDomain, Array<{ code: string; name: string }>>> = {
  video: [{ code: 'video', name: '视频生成' }],
  image: [{ code: 'images', name: '图像生成' }],
  audio: [
    { code: 'audio_speech', name: '语音合成' },
    { code: 'audio_transcription', name: '音频转写' }
  ],
  embedding: [{ code: 'embeddings', name: '向量' }],
  rerank: [{ code: 'rerank', name: '重排' }]
}

/**
 * 档案 endpointFamilies：chat 域由该连接器的 chat endpoint mode 派生，五域由
 * 能力域派生媒体协议族。只保留协议词表内的 code（表单/分类标注的消费面）。
 */
function endpointFamiliesFor(
  chatEndpointModes: AccountSupportedEndpointMode[],
  domains: AccountCapabilityDomain[]
): ProviderProtocolProfileDefinition['endpointFamilies'] {
  const byCode = new Map<string, { code: string; name: string }>()
  for (const mode of chatEndpointModes) {
    const family = ENDPOINT_FAMILY_BY_CHAT_MODE[mode]
    if (family && !byCode.has(family.code)) byCode.set(family.code, family)
  }
  for (const domain of domains) {
    for (const family of MEDIA_FAMILIES_BY_DOMAIN[domain] ?? []) {
      if (!byCode.has(family.code)) byCode.set(family.code, family)
    }
  }
  return ENDPOINT_FAMILY_ORDER
    .filter((code) => byCode.has(code))
    .map((code) => ({ ...byCode.get(code)! }))
}

const CAPABILITY_DOMAIN_SET = new Set<string>(ACCOUNT_CONNECTOR_CATALOG_DOMAINS)

function isCapabilityDomain(value: string): value is AccountCapabilityDomain {
  return CAPABILITY_DOMAIN_SET.has(value)
}

function uniqueDomains(domains: AccountCapabilityDomain[]): AccountCapabilityDomain[] {
  const output: AccountCapabilityDomain[] = []
  for (const domain of domains) {
    if (!CAPABILITY_DOMAIN_SET.has(domain) || output.includes(domain)) continue
    output.push(domain)
  }
  return output
}

function uniqueModes(modes: readonly string[]): AccountSupportedEndpointMode[] {
  const output: AccountSupportedEndpointMode[] = []
  for (const mode of modes) {
    const value = mode.trim()
    // 投影返回的 mode 原样保留（registry 是唯一词表来源）；未登记值只在
    // endpointFamilies 派生时跳过，不在装配层丢弃——否则 registry 新增
    // chat mode 会被前端静默降级成「该连接器不支持该形态」。
    if (!value || output.includes(value as AccountSupportedEndpointMode)) continue
    output.push(value as AccountSupportedEndpointMode)
  }
  return output
}

function uniqueText(values: string[]): string[] {
  const output: string[] = []
  for (const value of values) {
    const text = value.trim()
    if (!text || output.includes(text)) continue
    output.push(text)
  }
  return output
}

const ACCOUNT_TYPE_ORDER: Record<string, number> = {
  api_key: 0,
  oauth: 1,
  google_oauth: 2
}

function compareConnectorRows(left: AccountConnectorCatalogEntry, right: AccountConnectorCatalogEntry): number {
  return (ACCOUNT_TYPE_ORDER[left.accountType] ?? 9) - (ACCOUNT_TYPE_ORDER[right.accountType] ?? 9)
    || compareText(left.oauthType, right.oauthType)
    || compareText(left.connectorId, right.connectorId)
}

function compareText(left: string, right: string): number {
  return left < right ? -1 : left > right ? 1 : 0
}
