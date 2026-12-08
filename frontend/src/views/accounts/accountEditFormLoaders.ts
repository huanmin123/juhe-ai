import type { AccountAdvancedDetail, AccountCloneContext, AccountCloneCredentialOptions, AccountEditBasicDetail, AccountEffectiveErrorHandlingRule, ProviderDefinition } from '@/types/domain'
import type { GroupSelection } from '@/shared/groupLabelCache'

import { accountAvailabilityScheduleFormFingerprint, createAccountAvailabilityScheduleForm } from './accountAvailabilitySchedule'
import {
  accountApiKeysForForm,
  accountApiKeyWeightsForForm,
  accountTagNames,
  cloneAccountModelMappings,
  cloneAccountName
} from './accountEditFormPayload'
import { loadAccountErrorPolicyRules } from './accountErrorPolicyPayload'
import {
  systemInheritedErrorPolicyRulesPreview,
  type AccountErrorPolicyInheritedRule,
  type AccountErrorPolicyRuleForm
} from './accountErrorPolicyTypes'
import { loadAccountResponseInspectionRules } from './accountResponseInspectionPolicyPayload'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import { asString } from './accountBasicFormatters'
import { parseStrictDatePickerValue } from './accountFormatters'
import { rememberProxyPoolLabel } from '@/shared/proxyLabelCache'
import { capabilityDomainSupportsDeclaration, type AccountCapabilityDomain } from './accountCapabilityDomains'
import type { AccountFormModel } from './accountFormTypes'
import {
  defaultAccountEndpointModes,
  normalizeAccountEndpointModes
} from './accountEndpointModes'
import { accountGptRequestOverridesForForm } from './accountGptRequestOverrides'
import { loadAccountQuotaRecoveryPolicy } from './accountQuotaRecoveryPolicyTypes'
import { normalizeSupportedModelInputs } from './accountSupportedModels'

export class AccountEditFormLoadError extends Error {
  readonly cause: unknown
  readonly fallbackMessage?: string
  readonly log: boolean

  constructor(message: string, options: { cause?: unknown; fallbackMessage?: string; log?: boolean } = {}) {
    super(message)
    this.name = 'AccountEditFormLoadError'
    this.cause = options.cause
    this.fallbackMessage = options.fallbackMessage
    this.log = options.log ?? false
  }
}

export interface AccountEditFormLoadResult {
  patch: AccountFormModel
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  inheritedErrorPolicyRules: AccountErrorPolicyInheritedRule[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  scheduleFingerprint: string
}

export interface AccountBasicEditFormLoadResult {
  patch: AccountFormModel
}

interface AccountBasicFormLoadInput {
  account: AccountEditBasicDetail
  credentials: Record<string, unknown>
  defaults: AccountFormModel
  fallbackGroupId?: string
  selectedGroup?: GroupSelection
  allowMissingBaseUrl?: boolean
  /** 当前路由能力域：五域装载不读声明集（2026-11-21 五域退役，设计 §3）。 */
  capabilityDomain?: AccountCapabilityDomain
}

interface AccountFormLoadInput extends AccountBasicFormLoadInput {
  advanced: AccountAdvancedDetail
}

interface AccountCloneFormLoadInput {
  account: AccountCloneContext
  defaults: AccountFormModel
  selectedGroup?: GroupSelection
  /** 当前路由能力域：五域克隆不透传来源声明集（设计 §3）。 */
  capabilityDomain?: AccountCapabilityDomain
  /** connector-options 投影装配后的供应商清单：校验目标档案是否声明来源协议面。 */
  providers: ProviderDefinition[]
}

export function buildAccountEditFormLoad(input: AccountFormLoadInput): AccountEditFormLoadResult {
  const { advanced, credentials } = input
  const basicPatch = buildAccountBasicFormPatch(input)
  const errorPolicyRules = loadCredentialErrorPolicyRules(credentials, '账户详情错误处理策略')
  const inheritedErrorPolicyRules = loadInheritedErrorPolicyRules(advanced.effectiveErrorHandlingRules)
  const responseInspectionRules = loadCredentialResponseInspectionRules(credentials, '账户详情响应检查策略')
  // Keep the form override separate from the effective system/default policy.
  // The latter is passed to the inline rule editor for display only; loading it
  // here would make an inherited account look locally overridden on save.
  const quotaRecoveryPolicy = loadAccountQuotaRecoveryPolicy(credentials.quota_recovery_policy)
  const { accountExpiresAt, availabilitySchedule } = parseAccountScheduleFields(
    advanced.accountExpiresAt,
    advanced.availabilitySchedule,
    '账户数据结构异常，请清理后再编辑'
  )
  const patch: AccountFormModel = {
    ...basicPatch,
    proxyProfileId: advanced.proxyProfileId,
    // 池绑定回填配置绑定（代理池设计 §9.2）：不能回填有效成员，否则保存会把池改成直接代理。
    proxyPoolId: advanced.proxyPoolId,
    accountExpiresAt,
    temporaryUnavailableContinuousProbeEnabled: advanced.temporaryUnavailableContinuousProbeEnabled !== false,
    // 后台自动探测总开关（总开关设计 §2）：授权实例行回显来源值；缺省视作开启。
    backgroundProbeEnabled: advanced.backgroundProbeEnabled !== false,
    lockDeathTimeoutSeconds: advanced.lockDeathTimeoutSeconds ?? 300,
    lockRetryIntervalSeconds: advanced.lockRetryIntervalSeconds ?? 5,
    // gpt 请求覆盖按派生后的九家真实厂商身份取词表（generic_http 已退役）。
    ...accountGptRequestOverridesForForm(basicPatch.providerCode, credentials),
    modelMappings: cloneAccountModelMappings(advanced.modelMappings),
    availabilitySchedule,
    ...accountBalanceFormFields(advanced),
    quotaRecoveryPolicy,
    errorHandlingRuleOverrides: Array.isArray(credentials.error_handling_rule_overrides) ? credentials.error_handling_rule_overrides as AccountFormModel['errorHandlingRuleOverrides'] : []
  }

  rememberPoolBindingLabel(advanced.proxyPoolId, advanced.proxyPoolName)

  return {
    patch,
    errorPolicyRules,
    inheritedErrorPolicyRules,
    responseInspectionRules,
    scheduleFingerprint: accountAvailabilityScheduleFormFingerprint(patch.availabilitySchedule)
  }
}

export function buildAccountBasicEditFormLoad(input: AccountBasicFormLoadInput): AccountBasicEditFormLoadResult {
  return { patch: buildAccountBasicFormPatch(input) }
}

function buildAccountBasicFormPatch(input: AccountBasicFormLoadInput): AccountFormModel {
  const { account, credentials, defaults, fallbackGroupId, selectedGroup, capabilityDomain } = input
  // 详情身份（驱动/档案/连接 preset）由后端按 registry 唯一映射投影，前端
  // 原样装载、不再做 preset 反查补偿；协议族优先读详情顶层字段（v3），缺省
  // 回落到默认档案，由保存校验 fail-closed。
  const providerCode = String(account.driverCode ?? '').trim()
  const providerProtocolProfileId = String(account.providerProtocolProfileId ?? '').trim()
  const connectionPresetCode = String(account.connectionPresetCode ?? '').trim()
  const protocolFamily = account.protocolFamily ?? defaults.protocolFamily
  // 2026-12-02 多协议：详情 protocols 为连接 modes 派生的支持协议集合，
  // testProtocol = 账户 protocol_face；旧详情缺 protocols 时回落 [protocolFace]
  // （rev41 单协议语义），由保存校验保证测试协议 ∈ 支持协议。
  const detailProtocolFace = String(account.protocolFace ?? '').trim() || defaults.protocolFace
  const detailProtocols = Array.isArray(account.protocols) && account.protocols.length
    ? account.protocols.map((item) => String(item).trim().toLowerCase()).filter(Boolean)
    : (detailProtocolFace ? [detailProtocolFace] : [])
  const detailTestProtocol = String(account.testProtocol ?? '').trim().toLowerCase() || detailProtocolFace
  return {
    ...defaults,
    providerCode,
    providerProtocolProfileId,
    connectionPresetCode,
    protocolFamily,
    protocolFace: detailTestProtocol,
    protocols: detailProtocols,
    testProtocol: detailTestProtocol,
    name: account.name,
    concurrencyLimit: account.concurrencyLimit,
    rpmLimit: account.rpmLimit,
    priority: account.priority,
    privilege: account.superPriorityEnabled ? 'super_priority' : account.fallbackEnabled ? 'fallback' : 'normal',
    status: account.status === 'active' ? 'active' : account.status === 'disabled' ? 'disabled' : 'pending_test',
    clientCompatibility: accountClientCompatibilityForForm(account),
    // 接口能力默认集按派生后的供应商身份推导（credentials 缺失时的 fallback 分支）；
    // 五域退役后非对话域装载恒为空集，凭据键（revision 30 已清洗）不再读入。
    supportedEndpointModes: accountEndpointModesForForm(
      { ...account, driverCode: providerCode, providerProtocolProfileId },
      credentials,
      capabilityDomain
    ),
    groupId: selectedGroup?.id ?? fallbackGroupId,
    group: selectedGroup,
    apiKey: asString(credentials.api_key) ?? '',
    apiKeys: accountApiKeysForForm(credentials),
    apiKeyStrategy: parseAccountApiKeyStrategy(credentials),
    apiKeyWeights: accountApiKeyWeightsForForm(credentials),
    // 火山方舟语音应用双值凭据（speech_appid/speech_token）：编辑装载原样回填，保存时仅 volcengine 提交。
    speechAppId: asString(credentials.speech_appid) ?? '',
    speechToken: asString(credentials.speech_token) ?? '',
    baseUrl: accountBaseUrlForForm(account, credentials, '账户详情凭据', input.allowMissingBaseUrl),
    supportedModels: normalizeSupportedModelInputs(account.supportedModels),
    healthCheckModel: account.healthCheckModel,
    healthCheckEndpointMode: account.healthCheckEndpointMode,
    tags: accountTagNames(account.tags),
    notes: account.notes ?? ''
  }
}

export function buildAccountCloneFormLoad(input: AccountCloneFormLoadInput): AccountEditFormLoadResult {
  const { account, defaults, selectedGroup, capabilityDomain, providers } = input
  const credentials = account.credentialOptions
  const errorPolicyRules = loadCredentialErrorPolicyRules(credentials, '克隆来源错误处理策略')
  const responseInspectionRules = loadCredentialResponseInspectionRules(credentials, '克隆来源响应检查策略')
  // A clone starts as a new account: do not carry the source account's
  // account-level quota override. It will display the effective global policy
  // and only fork a local override after the user edits it.
  const quotaRecoveryPolicy = loadAccountQuotaRecoveryPolicy(undefined)
  const baseUrl = accountBaseUrlForForm(account, credentials, '克隆来源凭据')
  const { accountExpiresAt, availabilitySchedule } = parseAccountScheduleFields(
    account.accountExpiresAt,
    account.availabilitySchedule,
    '克隆来源账户数据结构异常，请清理后再克隆'
  )
  // 克隆上下文与编辑详情同源：身份由后端按 registry 唯一映射投影，前端原样
  // 装载；缺值保持空身份，由保存校验 fail-closed。
  const providerCode = String(account.driverCode ?? '').trim()
  const providerProtocolProfileId = String(account.providerProtocolProfileId ?? '').trim()
  const connectionPresetCode = String(account.connectionPresetCode ?? '').trim()
  // 克隆继承来源协议集合；旧 clone-context 未回传 protocols 时回落来源面
  // （列表行回填的 protocolFace），保证测试协议 ∈ 支持协议。
  const cloneFace = cloneProtocolFace(account, providers) || defaults.protocolFace
  const cloneProtocols = Array.isArray(account.protocols) && account.protocols.length
    ? account.protocols.map((item) => String(item).trim().toLowerCase()).filter(Boolean)
    : (cloneFace ? [cloneFace] : [])
  const cloneTestProtocol = cloneFace || cloneProtocols[0] || ''
  const patch: AccountFormModel = {
    ...defaults,
    providerCode,
    providerProtocolProfileId,
    connectionPresetCode,
    protocolFamily: account.protocolFamily ?? defaults.protocolFamily,
    // 克隆继承来源协议；目标档案未声明该面时回落默认档案首个声明面（克隆
    // 载荷必须携带一个协议，不存在「全部面」）。
    protocolFace: cloneTestProtocol,
    protocols: cloneProtocols,
    testProtocol: cloneTestProtocol,
    name: cloneAccountName(account.name),
    concurrencyLimit: account.concurrencyLimit,
    rpmLimit: account.rpmLimit,
    priority: account.priority,
    privilege: account.superPriorityEnabled ? 'super_priority' : account.fallbackEnabled ? 'fallback' : 'normal',
    status: accountCloneStatusForForm(account.status),
    statusSelectionExplicit: true,
    clientCompatibility: accountClientCompatibilityForForm(account),
    // 克隆不透传来源声明集（五域退役设计 §3；chat 域按来源凭据回填）。
    supportedEndpointModes: accountEndpointModesForForm(
      { ...account, driverCode: providerCode, providerProtocolProfileId },
      credentials,
      capabilityDomain
    ),
    proxyProfileId: account.proxyProfileId,
    // 克隆复制配置绑定（代理池设计 §8.4）：复制 proxyPoolId（不复制租约），新账户按策略分配。
    proxyPoolId: account.proxyPoolId,
    accountExpiresAt,
    groupId: selectedGroup?.id,
    group: selectedGroup,
    apiKey: '',
    apiKeys: cloneAccountApiKeySlots(credentials),
    apiKeyStrategy: parseAccountApiKeyStrategy(credentials),
    apiKeyWeights: cloneAccountApiKeyWeights(credentials),
    baseUrl,
    supportedModels: normalizeSupportedModelInputs(account.supportedModels),
    healthCheckModel: account.healthCheckModel,
    temporaryUnavailableContinuousProbeEnabled: account.temporaryUnavailableContinuousProbeEnabled !== false,
    // 克隆继承来源账户总开关（总开关设计 §8）；缺省视作开启。
    backgroundProbeEnabled: account.backgroundProbeEnabled !== false,
    healthCheckEndpointMode: account.healthCheckEndpointMode,
    ...accountGptRequestOverridesForForm(providerCode, credentials),
    modelMappings: cloneAccountModelMappings(account.modelMappings),
    tags: accountTagNames(account.tags),
    availabilitySchedule,
    ...accountBalanceFormFields(account),
    notes: account.notes ?? '',
    quotaRecoveryPolicy,
    errorHandlingRuleOverrides: []
  }

  rememberPoolBindingLabel(account.proxyPoolId, account.proxyPoolName)

  return {
    patch,
    errorPolicyRules,
    inheritedErrorPolicyRules: systemInheritedErrorPolicyRulesPreview(),
    responseInspectionRules,
    scheduleFingerprint: accountAvailabilityScheduleFormFingerprint(patch.availabilitySchedule)
  }
}

/** 池绑定回填池名（代理池设计 §9.2）：候选未加载时 ProxySelect 按池标签缓存注入选中项。 */
function rememberPoolBindingLabel(poolId: string | undefined, poolName: string | undefined): void {
  if (!poolId?.trim() || !poolName?.trim()) return
  rememberProxyPoolLabel(poolId, poolName.trim())
}

function loadInheritedErrorPolicyRules(
  rules: AccountAdvancedDetail['effectiveErrorHandlingRules']
): AccountErrorPolicyInheritedRule[] {
  return (rules ?? [])
    .filter((rule) => rule.source === 'system' && rule.inherited === true && rule.editable === false)
    .map(toInheritedErrorPolicyRule)
}

function toInheritedErrorPolicyRule(rule: AccountEffectiveErrorHandlingRule): AccountErrorPolicyInheritedRule {
  const actions = ['retry_next', 'rate_limited', 'temp_unschedulable', 'error_disabled'] as const
  if (!actions.includes(rule.action)) {
    throw new Error(`系统错误处理策略动作无效：${String(rule.action)}`)
  }
  return {
    id: rule.id,
    source: 'system',
    inherited: true,
    editable: false,
    enabled: rule.enabled !== false,
    name: rule.name,
    priority: rule.priority,
    status_codes: listToText(rule.status_codes),
    error_codes: listToText(rule.error_codes),
    error_types: listToText(rule.error_types),
    keywords: listToText(rule.keywords),
    action: rule.action,
    reset_strategy: rule.reset_strategy ?? 'duration',
    duration_hours: rule.duration_hours ?? null,
    daily_reset_hour: rule.daily_reset_hour ?? null,
    weekly_reset_day: rule.weekly_reset_day ?? null,
    weekly_reset_hour: rule.weekly_reset_hour ?? null,
    description: rule.description ?? ''
  }
}

function listToText(value: unknown): string {
  if (!Array.isArray(value)) return ''
  return value.map((item) => String(item).trim()).filter(Boolean).join(', ')
}

function accountClientCompatibilityForForm(account: Pick<AccountEditBasicDetail, 'clientCompatibility'>): AccountFormModel['clientCompatibility'] {
  return account.clientCompatibility
}

function parseAccountApiKeyStrategy(credentials: { api_key_strategy?: unknown }): AccountFormModel['apiKeyStrategy'] {
  const strategy = credentials.api_key_strategy
  if (strategy === undefined || strategy === null || strategy === '') return 'failover'
  if (strategy === 'round_robin' || strategy === 'weighted_round_robin' || strategy === 'failover') return strategy
  throw new AccountEditFormLoadError('账户凭据 API Key 策略异常，请先修正已保存的账户凭据')
}

function accountEndpointModesForForm(
  account: Pick<AccountEditBasicDetail, 'driverCode' | 'providerProtocolProfileId'>
    & Partial<Pick<AccountEditBasicDetail, 'protocolCode' | 'protocolVersion'>>,
  credentials: Pick<AccountCloneCredentialOptions, 'supported_endpoint_modes'>,
  capabilityDomain?: AccountCapabilityDomain
): AccountFormModel['supportedEndpointModes'] {
  // 五域退役（AI账户上游接口能力设计 §3）：非对话域不装载声明集——存量凭据键
  // 已随 schema revision 30 清洗，供应商缺省推导也不得再为五域表单播种。
  if (!capabilityDomainSupportsDeclaration(capabilityDomain)) return []
  return normalizeAccountEndpointModes(
    credentials.supported_endpoint_modes,
    defaultAccountEndpointModes(account.driverCode, undefined, {
      protocolProfile: account
    })
  )
}

function accountBaseUrlForForm(
  account: Pick<AccountEditBasicDetail, 'baseUrl'>,
  credentials: { base_url?: unknown },
  label: string,
  allowMissing = false
): string {
  const baseUrl = account.baseUrl?.trim() || asString(credentials.base_url).trim()
  if (!baseUrl && allowMissing) return ''
  if (!baseUrl) {
    throw new AccountEditFormLoadError(`${label}缺少 Base URL，请先修正账户凭据`)
  }
  return baseUrl
}

function accountCloneStatusForForm(status: AccountCloneContext['status']): AccountFormModel['status'] {
  return status === 'active' || status === 'disabled' || status === 'pending_test' ? status : 'pending_test'
}

function cloneProtocolFace(account: AccountCloneContext, providers: ProviderDefinition[]): string {
  const face = String(account.protocolFace ?? '').trim()
  if (!face) return ''
  const providerCode = String(account.driverCode ?? '').trim()
  const provider = providers.find((item) => item.code === providerCode)
  if (!provider) return ''
  // 克隆来源的 providerProtocolProfileId 仍是历史 profile_* 身份；先按原值/去前缀
  // 匹配 preset，再按 connectionPresetCode 与协议族回落（与表单默认档案同口径）。
  const profileId = String(account.providerProtocolProfileId ?? '').trim()
  const normalizedId = profileId.replace(/^profile_/, '')
  const preset = String(account.connectionPresetCode ?? '').trim()
  const profile = provider.protocolProfiles.find((item) => (
    item.id === profileId
    || item.presetCode === profileId
    || item.id === normalizedId
    || item.presetCode === normalizedId
  ))
    ?? provider.protocolProfiles.find((item) => preset && (item.id === preset || item.presetCode === preset))
    ?? provider.protocolProfiles.find((item) => account.protocolFamily && item.protocolFamily === account.protocolFamily)
  return profile?.protocolFaces?.some((item) => item.code === face) ? face : ''
}

function cloneAccountApiKeySlots(credentials: AccountCloneCredentialOptions): string[] {
  const count = Number(credentials.api_key_count ?? 1)
  const slotCount = Number.isInteger(count) ? Math.min(Math.max(count, 1), 50) : 1
  return Array.from({ length: slotCount }, () => '')
}

function cloneAccountApiKeyWeights(credentials: AccountCloneCredentialOptions): number[] {
  const slots = cloneAccountApiKeySlots(credentials)
  const sourceWeights = Array.isArray(credentials.api_key_weights) ? credentials.api_key_weights : []
  return slots.map((_, index) => {
    const value = Number(sourceWeights[index] ?? 1)
    return Number.isInteger(value) ? Math.min(Math.max(value, 1), 100) : 1
  })
}

function accountBalanceFormFields(input: {
  balanceQueryEnabled: boolean
  balanceQueryConfig?: AccountAdvancedDetail['balanceQueryConfig']
}): Pick<AccountFormModel,
  | 'balanceQueryEnabled'
  | 'balanceQueryAdapter'
  | 'balanceQueryPreferredBuiltinAdapter'
  | 'balanceQueryIntervalMinutes'
  | 'balanceQueryCustomPath'
  | 'balanceQueryRemainingPointer'
  | 'balanceQueryTotalPointer'
  | 'balanceQueryUsedPointer'
  | 'balanceQueryDivisor'
> {
  return {
    balanceQueryEnabled: input.balanceQueryEnabled === true,
    balanceQueryAdapter: input.balanceQueryConfig?.adapter === 'custom' ? 'custom' : 'builtin',
    balanceQueryPreferredBuiltinAdapter: input.balanceQueryConfig?.preferredBuiltinAdapter,
    balanceQueryIntervalMinutes: input.balanceQueryConfig?.intervalMinutes ?? 5,
    balanceQueryCustomPath: input.balanceQueryConfig?.custom?.path ?? '',
    balanceQueryRemainingPointer: input.balanceQueryConfig?.custom?.remainingPointer ?? '',
    balanceQueryTotalPointer: input.balanceQueryConfig?.custom?.totalPointer ?? '',
    balanceQueryUsedPointer: input.balanceQueryConfig?.custom?.usedPointer ?? '',
    balanceQueryDivisor: input.balanceQueryConfig?.custom?.divisor ?? ''
  }
}

function loadCredentialErrorPolicyRules(credentials: { error_handling_rules?: unknown }, label: string): AccountErrorPolicyRuleForm[] {
  try {
    return loadAccountErrorPolicyRules(credentials as Record<string, unknown>)
  } catch (error) {
    throw new AccountEditFormLoadError(`${label}配置异常，请先修正已保存的账户凭据`, {
      cause: error,
      log: true
    })
  }
}

function loadCredentialResponseInspectionRules(credentials: { response_inspection_rules?: unknown }, label: string): AccountResponseInspectionRuleForm[] {
  try {
    return loadAccountResponseInspectionRules(credentials as Record<string, unknown>)
  } catch (error) {
    throw new AccountEditFormLoadError(`${label}配置异常，请先修正已保存的账户凭据`, {
      cause: error,
      log: true
    })
  }
}

function parseAccountScheduleFields(
  accountExpiresAtSource: AccountAdvancedDetail['accountExpiresAt'],
  availabilityScheduleSource: AccountAdvancedDetail['availabilitySchedule'],
  fallbackMessage: string
): Pick<AccountFormModel, 'accountExpiresAt' | 'availabilitySchedule'> {
  try {
    return {
      accountExpiresAt: parseStrictDatePickerValue(accountExpiresAtSource, '账户过期时间'),
      availabilitySchedule: createAccountAvailabilityScheduleForm(availabilityScheduleSource)
    }
  } catch (error) {
    throw new AccountEditFormLoadError(fallbackMessage, {
      cause: error,
      fallbackMessage,
      log: true
    })
  }
}
