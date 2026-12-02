import type {
  AccountProtocolFamily,
  AccountSupportedEndpointMode,
  ProviderDefinition,
  ProviderProtocolFaceDefinition,
  ProviderProtocolProfileDefinition
} from '@/types/domain'

import { GENERIC_VENDOR_CODE, normalizeProviderToken } from '@/shared/providerProtocol'

import { ACCOUNT_CAPABILITY_DOMAIN_LABELS, type AccountCapabilityDomain } from './accountCapabilityDomains'
import { endpointModesForProfile } from './accountProviderCapabilities'

// 账户协议唯一文案层（2026-11-30 账户协议面选择改造，2026-12-01 单协议化）：
// - 协议名固定为全名 Chat Completions / Responses / Messages / Gemini GenerateContent；
//   五域「协议」是该能力域的上游协议（2026-12-02 五域协议选择），不再显示域中文名；
// - 一个账户恰好一个协议：选项 = 档案声明面逐项，没有「全部」组合项也没有
//   「仅」前缀；账户行的 protocolFace 是身份文案的唯一来源，缺值即「协议未知」；
// - 选项派生与身份文案都收口在本文件，组件不各自拼字面量；
// - 档案声明面只读 connector-options 投影（profile.protocolFaces），本文件不维护
//   preset → 面的第二份清单；五域协议候选同理只来自 connector-options 投影
//   （profile.domainProtocols），本文件不维护 preset → 协议的第二份清单。

export type AccountProtocolFace = ProviderProtocolFaceDefinition

/** chat 协议全名（账户行 protocolFace → 文案；投影 label 缺失时也按此回退；五域不使用）。 */
const CHAT_PROTOCOL_FACE_LABELS: Record<string, string> = {
  chat_completions: 'Chat Completions',
  responses: 'Responses',
  messages: 'Messages',
  generate_content: 'Gemini GenerateContent'
}

/** 面选项与组合文案的固定顺序：Chat Completions → Responses → Messages → Gemini。 */
const CHAT_PROTOCOL_FACE_ORDER: readonly string[] = [
  'chat_completions',
  'responses',
  'messages',
  'generate_content'
]

/** 协议 → 该协议的完整 mode 族（与后端 contracts.protocolFaceModeFamily 同源）。 */
const CHAT_PROTOCOL_FACE_MODES: Record<string, readonly AccountSupportedEndpointMode[]> = {
  chat_completions: ['chat_json', 'chat_sse'],
  responses: ['responses_json', 'responses_sse'],
  messages: ['messages_json', 'messages_sse', 'message_token_counting'],
  generate_content: [
    'generate_content_json',
    'generate_content_sse',
    'interactions_json',
    'interactions_sse',
    'count_tokens',
    'embed_content'
  ]
}

/** 协议的 SSE 形态（检查形态默认落值，与后端 contracts.ProtocolFaceSSEMode 同源）。 */
const CHAT_PROTOCOL_FACE_SSE_MODES: Record<string, AccountSupportedEndpointMode> = {
  chat_completions: 'chat_sse',
  responses: 'responses_sse',
  messages: 'messages_sse',
  generate_content: 'generate_content_sse'
}

/** 只命中自有键的词表查询（协议值来自服务端/表单，不得落到 Object 原型成员）。 */
function faceLookup<T>(table: Record<string, T>, key: string): T | undefined {
  return Object.hasOwn(table, key) ? table[key] : undefined
}

/** 是否 chat 域四个协议面之一（五域面 = 域名，不在面词表内）。 */
export function accountIsChatProtocolFace(face?: string): boolean {
  return faceLookup(CHAT_PROTOCOL_FACE_MODES, normalizeFace(face)) !== undefined
}

/**
 * 把一组 mode 收窄到所选协议的能力集：chat 域且协议在词表内才收窄（协议不在
 * 词表内时不收窄、原样返回，空值由保存门禁拦截）；五域或无协议值时原样返回。
 * 测试形态候选的各条推导路径（本地初判、服务端返回合并）统一经此收口，保证
 * 一个账户（含草稿）的可测试形态不越出它的协议。
 */
export function accountRestrictModesToProtocolFace(
  modes: readonly AccountSupportedEndpointMode[],
  source: { protocolFace?: string; capabilityDomain?: string }
): AccountSupportedEndpointMode[] {
  if ((source.capabilityDomain ?? 'chat') !== 'chat' || !accountIsChatProtocolFace(source.protocolFace)) {
    return [...modes]
  }
  return accountProtocolFaceModes({
    face: source.protocolFace,
    capabilityDomain: 'chat',
    baseModes: modes
  })
}

/** 协议值归一：去空白并小写（与后端 resolveCreateConnection 同规则）。 */
function normalizeFace(face?: string): string {
  return face?.trim().toLowerCase() ?? ''
}

/**
 * 账户所选协议的能力集：协议 mode 族 ∩ 基础集（缺省 = 档案 chat 词表；传入
 * baseModes 时在其上收窄），与后端 ProtocolFaceModes 同源——表单 mode 集、
 * 检查形态候选、映射预校验与草稿测试都只按该集合运行，和保存后的实际派发
 * 形态一致。非 chat 域恒空；chat 域无协议值时沿用基础集（旧数据/夹具），
 * 未知协议返回空集（保存门禁拦截）。
 */
export function accountProtocolFaceModes(input: {
  profile?: ProviderProtocolProfileDefinition
  face?: string
  capabilityDomain?: AccountCapabilityDomain
  baseModes?: readonly AccountSupportedEndpointMode[]
}): AccountSupportedEndpointMode[] {
  if ((input.capabilityDomain ?? 'chat') !== 'chat') return []
  const base = input.baseModes ?? endpointModesForProfile(input.profile, 'chat')
  const face = normalizeFace(input.face)
  if (!face) return [...base]
  const family = faceLookup(CHAT_PROTOCOL_FACE_MODES, face)
  if (!family) return []
  const familySet = new Set<AccountSupportedEndpointMode>(family)
  return base.filter((mode) => familySet.has(mode))
}

/** 所选协议的 SSE 形态（检查形态在该协议内归位时使用）。 */
export function accountProtocolFaceSSEMode(face?: string): AccountSupportedEndpointMode | undefined {
  return faceLookup(CHAT_PROTOCOL_FACE_SSE_MODES, normalizeFace(face))
}

/**
 * 协议面归属协议族（与后端 contracts.ProtocolFamilyForFace 同源）：
 * chat_completions / responses → openai，messages → anthropic，
 * generate_content → gemini；未知面返回 undefined。
 */
export function accountProtocolFamilyForFace(face?: string): AccountProtocolFamily | undefined {
  const normalized = normalizeFace(face)
  if (normalized === 'chat_completions' || normalized === 'responses') return 'openai'
  if (normalized === 'messages') return 'anthropic'
  if (normalized === 'generate_content') return 'gemini'
  return undefined
}

/** 支持协议集合归一：去空白、小写、去重、保持首次出现顺序。 */
export function normalizeAccountProtocolFaces(values: readonly string[] | undefined): string[] {
  const seen = new Set<string>()
  const output: string[] = []
  for (const value of values ?? []) {
    const face = normalizeFace(value)
    if (!face || seen.has(face)) continue
    seen.add(face)
    output.push(face)
  }
  return output
}

export interface AccountChatProtocolFaceOption {
  value: string
  label: string
}

/**
 * 支持协议候选（chat 域）：
 * - 通用中转账户：全部启用 generic 档案声明面的并集（Chat Completions /
 *   Responses / Messages / Gemini GenerateContent 四项）；
 * - 十家厂商账户：仅当前档案声明面（计划 §7 编辑：厂商账户限当前档案声明面）。
 * 固定面顺序，文案走协议全名表。
 */
export function accountChatProtocolFaceOptions(input: {
  profiles: readonly ProviderProtocolProfileDefinition[]
  /** 厂商账户当前档案 id；通用账户不传（取全部启用档案并集）。 */
  currentProfileId?: string
}): AccountChatProtocolFaceOption[] {
  const profiles = input.currentProfileId
    ? input.profiles.filter((profile) => profile.id === input.currentProfileId)
    : input.profiles.filter((profile) => profile.enabled)
  const byCode = new Map<string, AccountProtocolFace>()
  for (const profile of profiles) {
    for (const face of profile.protocolFaces ?? []) {
      if (face.code && !byCode.has(face.code)) byCode.set(face.code, face)
    }
  }
  return CHAT_PROTOCOL_FACE_ORDER
    .filter((code) => byCode.has(code))
    .map((code) => ({ value: code, label: accountProtocolFaceLabel(byCode.get(code)!) }))
}

export interface AccountDomainProtocolOption {
  /** 下拉值 = 协议 code。 */
  value: string
  label: string
  providerCode: string
  /** 代表档案 id（五域协议切换时写入表单档案身份）。 */
  providerProtocolProfileId: string
  presetCode: string
  protocolFamily: AccountProtocolFamily
  enabled: boolean
}

/** 档案在指定五域解析出的上游协议 code（chat 域或档案无登记时 undefined）。 */
export function accountDomainProtocolCode(
  profile: ProviderProtocolProfileDefinition | undefined,
  domain: AccountCapabilityDomain
): string | undefined {
  if (domain === 'chat') return undefined
  const code = profile?.domainProtocols?.[domain]?.code?.trim()
  return code || undefined
}

/**
 * 五域协议候选（2026-12-02 五域协议选择）：
 * - 候选只来自 connector-options 投影（档案 domainProtocols），本文件不维护
 *   preset → 协议的第二份清单；
 * - 按协议 code 归组，只有存在启用档案的协议才入选；
 * - 代表档案：启用档案中 vendorCode === 'generic' 优先，否则取 providers
 *   遍历顺序中首个启用档案；
 * - 顺序：「通用中转（OpenAI 兼容）」代表固定首位，其余按首次出现顺序；
 * - chat 域返回空数组。
 */
export function accountDomainProtocolOptions(
  providers: readonly ProviderDefinition[],
  domain: AccountCapabilityDomain
): AccountDomainProtocolOption[] {
  if (domain === 'chat') return []
  const groups = new Map<string, DomainProtocolGroup>()
  let order = 0
  for (const provider of providers) {
    for (const profile of provider.protocolProfiles ?? []) {
      order += 1
      if (!profile.enabled) continue
      const protocol = profile.domainProtocols?.[domain]
      const code = protocol?.code?.trim()
      if (!code) continue
      const candidate: DomainProtocolCandidate = {
        providerCode: profile.providerCode || provider.code,
        vendorCode: normalizeProviderToken(profile.providerCode || provider.code),
        profile
      }
      const group = groups.get(code)
      if (group) {
        group.candidates.push(candidate)
        continue
      }
      groups.set(code, {
        code,
        firstIndex: order,
        candidates: [candidate]
      })
    }
  }
  const entries = [...groups.values()].map((group) => ({
    group,
    representative: group.candidates.find((candidate) => candidate.vendorCode === GENERIC_VENDOR_CODE)
      ?? group.candidates[0]
  }))
  entries.sort((left, right) => {
    const leftGeneric = left.representative.vendorCode === GENERIC_VENDOR_CODE
    const rightGeneric = right.representative.vendorCode === GENERIC_VENDOR_CODE
    if (leftGeneric !== rightGeneric) return leftGeneric ? -1 : 1
    return left.group.firstIndex - right.group.firstIndex
  })
  return entries.map(({ group, representative }) => ({
    value: group.code,
    label: representative.profile.domainProtocols?.[domain]?.label?.trim() || group.code,
    providerCode: representative.providerCode,
    providerProtocolProfileId: representative.profile.id,
    presetCode: representative.profile.presetCode || representative.profile.id,
    protocolFamily: representative.profile.protocolFamily,
    enabled: true
  }))
}

interface DomainProtocolCandidate {
  /** 供应商实际 code（写回 form.providerCode，用于 provider 查表）。 */
  providerCode: string
  /** 归一化 vendor 标记（仅用于 generic 优先判定）。 */
  vendorCode: string
  profile: ProviderProtocolProfileDefinition
}

interface DomainProtocolGroup {
  code: string
  firstIndex: number
  candidates: DomainProtocolCandidate[]
}

/** 测试协议的默认检查形态（与后端 chatTestProtocolHealthCheckMode 同源）：
 * Gemini GenerateContent 取非流式 generate_content_json，其余取面 SSE。 */
export function accountTestProtocolHealthCheckMode(face?: string): AccountSupportedEndpointMode | undefined {
  const normalized = normalizeFace(face)
  if (normalized === 'generate_content') return 'generate_content_json'
  return accountProtocolFaceSSEMode(normalized)
}

/**
 * 支持协议集合的 endpoint mode 并集（去重、面顺序固定）：多协议通用账户的
 * 能力集必须覆盖全部所选协议族，而不是单个档案的 chat 词表。
 */
export function accountProtocolSelectionModes(faces: readonly string[]): AccountSupportedEndpointMode[] {
  const seen = new Set<AccountSupportedEndpointMode>()
  const output: AccountSupportedEndpointMode[] = []
  for (const item of faces) {
    const family = faceLookup(CHAT_PROTOCOL_FACE_MODES, normalizeFace(item))
    if (!family) continue
    for (const mode of family) {
      if (seen.has(mode)) continue
      seen.add(mode)
      output.push(mode)
    }
  }
  return output
}

export interface AccountProtocolChoiceOption {
  /** 下拉值：档案 id + 面的唯一编码。 */
  value: string
  label: string
  profileId: string
  face: string
}

export function accountProtocolFaceLabel(face: AccountProtocolFace): string {
  // 已知协议面以本地全名表为准，服务端 label 只用于未知 code：即使投影回退
  // 短名（如 Chat），用户可见协议名仍必须是协议全名（2026-12-01 裁决）。
  return faceLookup(CHAT_PROTOCOL_FACE_LABELS, face.code) ?? (face.label.trim() || face.code)
}

/**
 * 创建表单的协议选项：当前供应商当前域的启用档案 × 档案声明面。
 * 一个账户恰好一个协议——每个档案声明的每个面各一项，选项文案即协议
 * 全名（Chat Completions / Responses / Messages / Gemini GenerateContent），
 * 没有「全部」组合项也没有「仅」前缀（2026-12-01 用户裁决）；
 * 默认档案的面在前，其余保持 provider.protocolProfiles 顺序；
 * 非 chat 域不提供面选择（返回空）。
 */
export function accountProtocolChoiceOptions(input: {
  profiles: readonly ProviderProtocolProfileDefinition[]
  defaultProfileId?: string
  capabilityDomain: AccountCapabilityDomain
}): AccountProtocolChoiceOption[] {
  if (input.capabilityDomain !== 'chat') return []
  const defaultProfileId = input.defaultProfileId?.trim() ?? ''
  const enabled = input.profiles.filter((profile) => profile.enabled)
  const ordered = defaultProfileId
    ? [
        ...enabled.filter((profile) => profile.id === defaultProfileId),
        ...enabled.filter((profile) => profile.id !== defaultProfileId)
      ]
    : enabled
  const options: AccountProtocolChoiceOption[] = []
  for (const profile of ordered) {
    for (const face of orderedChatFaces(profile.protocolFaces ?? [])) {
      options.push(accountProtocolChoiceOption(profile.id, face.code, accountProtocolFaceLabel(face)))
    }
  }
  return options
}

/**
 * 身份协议文案（列表行/移动卡/测试弹窗/标题徽章共用）：
 * - 非 chat 域静态显示能力域中文名；
 * - 账户协议 → 协议全名；账户无协议值或值不在词表 → 「协议未知」
 *   （rev41 后 protocol_face 全表非空，缺值只会是数据缺陷，不回退档案声明面，
 *   也绝不回退协议族名）。
 */
export function accountIdentityProtocolText(input: {
  protocolFace?: string
  capabilityDomain?: AccountCapabilityDomain
}): string {
  const capabilityDomain = input.capabilityDomain ?? 'chat'
  if (capabilityDomain !== 'chat') {
    return ACCOUNT_CAPABILITY_DOMAIN_LABELS[capabilityDomain]
  }
  const faceCode = normalizeFace(input.protocolFace)
  return faceCode ? (faceLookup(CHAT_PROTOCOL_FACE_LABELS, faceCode) ?? '协议未知') : '协议未知'
}

export function accountIdentityProtocolTextForAccount(account: {
  protocolFace?: string
  capabilityDomain?: AccountCapabilityDomain
}): string {
  return accountIdentityProtocolText({
    protocolFace: account.protocolFace,
    capabilityDomain: account.capabilityDomain
  })
}

function accountProtocolChoiceOption(profileId: string, face: string, label: string): AccountProtocolChoiceOption {
  return {
    value: `${profileId}\u0000${face}`,
    label,
    profileId,
    face
  }
}

function orderedChatFaces(faces: readonly AccountProtocolFace[]): AccountProtocolFace[] {
  const rank = new Map(CHAT_PROTOCOL_FACE_ORDER.map((code, index) => [code, index]))
  const seen = new Set<string>()
  const unique: AccountProtocolFace[] = []
  for (const face of faces) {
    if (!face.code || seen.has(face.code)) continue
    seen.add(face.code)
    unique.push(face)
  }
  return unique.sort((left, right) => (
    (rank.get(left.code) ?? Number.MAX_SAFE_INTEGER) - (rank.get(right.code) ?? Number.MAX_SAFE_INTEGER)
  ))
}
