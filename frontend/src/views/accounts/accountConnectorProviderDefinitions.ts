import { api } from '@/api/client'
import type { ConnectorDomainProtocol, ConnectorOption, ConnectorProtocolFace, ConnectorProtocolFamily } from '@/api/domains/connectorOptions'
import { GENERIC_VENDOR_CODE, normalizeProviderToken } from '@/shared/providerProtocol'
import type {
  AccountProtocolFamily,
  AccountSupportedEndpointMode,
  ProviderDefinition,
  ProviderDomainProtocolDefinition,
  ProviderProtocolProfileDefinition
} from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'

// 账户表单供应商/协议档案的投影装配（自定义模型与模型映射设计 §302/§304）：
// `GET /accounts/connector-options` 是连接器身份、能力域、协议族、默认 Base URL
// 与 chat endpoint modes 的唯一来源。本模块只做投影的读取与聚合，不维护任何
// 供应商清单、协议族常量或 preset 字典。
//
// OAuth 账户退场后一个连接器 = 一个 (vendor, preset)；账户表单按
// vendorCode + capabilityDomain + protocolFamily 选取唯一 profile。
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
  protocolFamily: AccountProtocolFamily
  /** registry 连接预设 code（`protocolProfileId` 字段原值）。 */
  presetCode: string
  /** 该连接器所属 preset 是其 vendor 的新建默认协议档案（每 vendor 恰一个 preset）。 */
  defaultProtocolProfile: boolean
  protocolSurfaceCode: string
  /** chat 域面声明（五域单元素域名面不进入档案面清单：账户表单只锁 chat 面）。 */
  protocolFaces: ConnectorProtocolFace[]
  /** 五域上游协议，按域累积（仅五域投影携带；chat 域无此键）。 */
  domainProtocols?: Partial<Record<AccountCapabilityDomain, ProviderDomainProtocolDefinition>>
  defaultBaseUrl: string
  /**
   * 按域累积的缺省 Base URL（connector-options 按域投影，键唯一）：同一连接器
   * 跨域根地址可能不同（如 qwen chat/embedding 为 compatible-mode 根，
   * video/audio/rerank 为 api/v1 根）。`defaultBaseUrl` 保留 chat 首域投影值，
   * 仅作回落与既有消费面兼容。
   */
  domainDefaultBaseUrls?: Partial<Record<AccountCapabilityDomain, string>>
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
 * - 补齐默认档案身份；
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
  const enriched = providers.map((provider) => assembleProviderDefinition(provider, connectors))
  // 2026-12-02 账户去供应商化：通用中转（generic）是账户创建的默认身份，但
  // `/providers/*` 按产品裁决隐藏该行（供应商管理/模型广场不展示）。表单的
  // 协议档案、Base URL 默认值只读 connector-options 投影，这里用投影补一个
  // 仅存在于内存的供应商壳，不改变服务端供应商名单。
  if (!enriched.some((provider) => normalizeProviderToken(provider.code) === GENERIC_VENDOR_CODE)
    && connectors.some((connector) => normalizeProviderToken(connector.vendorCode) === GENERIC_VENDOR_CODE)) {
    enriched.push(assembleProviderDefinition(genericProviderShell(), connectors))
  }
  return enriched
}

/**
 * 通用中转供应商壳：只有身份元数据，协议档案全部由 connector-options 投影
 * 装配（三个 generic preset × 六域）。名称不进入账户列表/标题展示。
 */
export function genericProviderShell(): ProviderDefinition {
  return {
    id: GENERIC_VENDOR_CODE,
    code: GENERIC_VENDOR_CODE,
    name: '通用中转',
    enabled: true,
    defaultProtocolProfileId: '',
    protocolCode: '',
    protocolVersion: '',
    baseUrl: '',
    defaultHealthCheckModel: '',
    defaultSupportedModels: [],
    capabilities: [],
    protocolProfiles: []
  }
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
  // 排序稳定：preset 字典序；每个 preset 一个协议族，不再有账户类型排序。
  return [...grouped.keys()]
    .sort(compareText)
    .map((preset) => buildConnectorProfile(preset, [...(grouped.get(preset) ?? [])], provider))
}

function buildConnectorProfile(
  preset: string,
  connectors: AccountConnectorCatalogEntry[],
  provider: ProviderDefinition
): ProviderProtocolProfileDefinition {
  const surface = protocolSurfaceFor(connectors[0]?.protocolSurfaceCode, preset)
  const domains = uniqueDomains(connectors.flatMap((connector) => connector.domains))
  const chatEndpointModes = uniqueModes(connectors.flatMap((connector) => connector.chatEndpointModes))
  const endpointFamilies = endpointFamiliesFor(chatEndpointModes, domains)
  const protocolFaces = uniqueProtocolFaces(connectors.flatMap((connector) => connector.protocolFaces))
  const domainProtocols = mergeDomainProtocols(connectors)
  const domainDefaultBaseUrls = mergeDomainDefaultBaseUrls(connectors)
  return {
    // 档案身份即 registry 连接 preset：创建载荷只用 protocolFamily，preset 仅作
    // 前端查表身份（模型下拉/批量编辑上下文），不再作为写入入参。
    id: preset,
    presetCode: preset,
    providerCode: provider.code,
    name: connectors[0]?.displayName?.trim() || provider.name,
    enabled: provider.enabled,
    protocolCode: surface.protocolCode,
    protocolVersion: surface.protocolVersion,
    baseUrl: connectors.find((connector) => connector.defaultBaseUrl.trim())?.defaultBaseUrl.trim() ?? provider.baseUrl,
    defaultHealthCheckModel: provider.defaultHealthCheckModel,
    protocolFamily: connectors[0]?.protocolFamily ?? 'media',
    capabilities: endpointFamilies.map((family) => family.code),
    endpointFamilies,
    capabilityDomains: domains,
    protocolFaces,
    chatEndpointModes,
    domainProtocols,
    domainDefaultBaseUrls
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
  return {
    ...provider,
    defaultProtocolProfileId: primary.id,
    protocolCode: primary.protocolCode,
    protocolVersion: primary.protocolVersion,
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
      // 面声明只取 chat 域投影：五域单元素域名面不是账户级可选面。
      const protocolFaces = domain === 'chat' ? uniqueProtocolFaces(option.protocolFaces) : []
      // 五域上游协议只取五域投影的 domainProtocol（chat 域响应不携带该键）。
      const domainProtocols = domainProtocolsFor(domain, option.domainProtocol)
      // 缺省 Base URL 按域累积（每域每连接器至多一次）：合并值只保留 chat
      // 首域投影，跨域根地址差异由 domainDefaultBaseUrls 承载。
      const domainDefaultBaseUrls = domainDefaultBaseUrlFor(domain, option.defaultBaseUrl)
      const existing = merged.get(connectorId)
      if (!existing) {
        merged.set(connectorId, {
          connectorId,
          displayName: String(option.displayName ?? '').trim(),
          vendorCode: String(option.vendorCode ?? '').trim(),
          protocolFamily: normalizeProtocolFamily(option.protocolFamily),
          presetCode: String(option.protocolProfileId ?? '').trim(),
          defaultProtocolProfile: option.defaultProtocolProfile === true,
          protocolSurfaceCode: String(option.protocolSurfaceCode ?? '').trim(),
          protocolFaces,
          domainProtocols,
          defaultBaseUrl: String(option.defaultBaseUrl ?? '').trim(),
          domainDefaultBaseUrls,
          domains: uniqueDomains(domains),
          chatEndpointModes
        })
        continue
      }
      existing.defaultProtocolProfile = existing.defaultProtocolProfile || option.defaultProtocolProfile === true
      existing.domains = uniqueDomains([...existing.domains, ...domains])
      existing.protocolFaces = uniqueProtocolFaces([...existing.protocolFaces, ...protocolFaces])
      existing.domainProtocols = { ...(existing.domainProtocols ?? {}), ...domainProtocols }
      existing.domainDefaultBaseUrls = { ...(existing.domainDefaultBaseUrls ?? {}), ...domainDefaultBaseUrls }
      existing.chatEndpointModes = uniqueModes([...existing.chatEndpointModes, ...chatEndpointModes])
    }
  }
  return [...merged.values()].sort((left, right) => compareText(left.connectorId, right.connectorId))
}

const PROTOCOL_FAMILIES: readonly AccountProtocolFamily[] = ['openai', 'anthropic', 'gemini', 'media']

function normalizeProtocolFamily(value: ConnectorProtocolFamily | string | null | undefined): AccountProtocolFamily {
  const text = String(value ?? '').trim()
  return (PROTOCOL_FAMILIES as readonly string[]).includes(text)
    ? text as AccountProtocolFamily
    : 'media'
}

const PROTOCOL_SURFACES: Record<string, { protocolCode: string; protocolVersion: string }> = {
  openai_v1: { protocolCode: 'openai', protocolVersion: 'v1' },
  anthropic_v1: { protocolCode: 'anthropic', protocolVersion: 'v1' },
  gemini_v1beta: { protocolCode: 'gemini', protocolVersion: 'v1beta' }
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

function uniqueProtocolFaces(faces: readonly ConnectorProtocolFace[]): ConnectorProtocolFace[] {
  const output: ConnectorProtocolFace[] = []
  const seen = new Set<string>()
  for (const face of faces) {
    const code = String(face.code ?? '').trim()
    if (!code || seen.has(code)) continue
    seen.add(code)
    output.push({ code, label: String(face.label ?? '').trim() })
  }
  return output
}

/** 单个域投影项 → 该域的协议登记；chat 域与空 code 不写入。 */
function domainProtocolsFor(
  domain: AccountCapabilityDomain,
  protocol: ConnectorDomainProtocol | undefined
): Partial<Record<AccountCapabilityDomain, ProviderDomainProtocolDefinition>> {
  if (domain === 'chat') return {}
  const code = String(protocol?.code ?? '').trim()
  if (!code) return {}
  return {
    [domain]: {
      code,
      label: String(protocol?.label ?? '').trim() || code
    }
  }
}

/** 同一 preset 跨域投影的协议登记取并集（每个域一份；同域后到值不覆盖先到值）。 */
function mergeDomainProtocols(
  connectors: AccountConnectorCatalogEntry[]
): Partial<Record<AccountCapabilityDomain, ProviderDomainProtocolDefinition>> {
  const output: Partial<Record<AccountCapabilityDomain, ProviderDomainProtocolDefinition>> = {}
  for (const connector of connectors) {
    for (const domain of ACCOUNT_CONNECTOR_CATALOG_DOMAINS) {
      if (output[domain]) continue
      const protocol = connector.domainProtocols?.[domain]
      const code = String(protocol?.code ?? '').trim()
      if (!code) continue
      output[domain] = { code, label: String(protocol?.label ?? '').trim() || code }
    }
  }
  return output
}

/** 单个域投影项 → 该域的缺省 Base URL 登记；空值不写入。 */
function domainDefaultBaseUrlFor(
  domain: AccountCapabilityDomain,
  baseUrl: string | undefined
): Partial<Record<AccountCapabilityDomain, string>> {
  const value = String(baseUrl ?? '').trim()
  if (!value) return {}
  return { [domain]: value }
}

/** 同一 preset 跨域投影的缺省 Base URL 取并集（每个域一份；同域先到值不覆盖）。 */
function mergeDomainDefaultBaseUrls(
  connectors: AccountConnectorCatalogEntry[]
): Partial<Record<AccountCapabilityDomain, string>> {
  const output: Partial<Record<AccountCapabilityDomain, string>> = {}
  for (const connector of connectors) {
    for (const domain of ACCOUNT_CONNECTOR_CATALOG_DOMAINS) {
      if (output[domain]) continue
      const value = String(connector.domainDefaultBaseUrls?.[domain] ?? '').trim()
      if (!value) continue
      output[domain] = value
    }
  }
  return output
}

/**
 * 档案在指定能力域的缺省 Base URL：该域投影登记值优先，否则回落档案级
 * `baseUrl`（chat 首域投影值；兼容无登记的档案/域）。无档案返回 undefined。
 * 五域表单预填与「未手填」判定统一走本助手（2026-12-06 按域预填契约）。
 */
export function profileDefaultBaseUrlForDomain(
  profile: ProviderProtocolProfileDefinition | undefined,
  domain: AccountCapabilityDomain | undefined
): string | undefined {
  if (!profile) return undefined
  const mapped = domain ? String(profile.domainDefaultBaseUrls?.[domain] ?? '').trim() : ''
  return mapped || profile.baseUrl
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

function compareText(left: string, right: string): number {
  return left < right ? -1 : left > right ? 1 : 0
}
