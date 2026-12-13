import type {
  AccountFamilyDetail,
  AccountFamilySharedConfig,
  AccountFamilySharedConfigPatch,
  AccountFamilyUpdatePayload
} from '@/types/domain'

import type { AccountFormModel } from './accountFormTypes'
import type {
  AccountErrorPolicyRuleForm
} from './accountErrorPolicyTypes'
import type {
  AccountResponseInspectionRuleForm
} from './accountResponseInspectionPolicyTypes'
import {
  buildAccountAvailabilitySchedulePayload,
  createAccountAvailabilityScheduleForm,
  validateAccountAvailabilityScheduleForm
} from './accountAvailabilitySchedule'
import {
  buildAccountErrorPolicyPayload,
  loadAccountErrorPolicyRules,
  validateAccountErrorPolicyRules
} from './accountErrorPolicyPayload'
import {
  buildAccountResponseInspectionPayload,
  loadAccountResponseInspectionRules,
  validateAccountResponseInspectionRules
} from './accountResponseInspectionPolicyPayload'
import { normalizeAccountProtocolFaces, accountProtocolSelectionModes } from './accountProtocolFaces'
import { accountFamilySharedConfigWithDefaults } from '@/shared/accountFamilySharedConfigWire'
import type { AccountModelMappingProviderProfile } from './accountModelMappingProtocolMatrix'
import { normalizeAccountModelMappings } from './accountModelMappingInput'
import { normalizeAccountTags, validateAccountModelMappings, validateAccountTags } from './accountSavePayload'
import {
  exactSupportedModelNames,
  normalizeSupportedModelInputs,
  validateSupportedModelInputs
} from './accountSupportedModels'

/**
 * 父层共享配置的表单转换（父子账户设计 §7.1/§7.2）。共享字段组件都绑定
 * `AccountFormModel`，所以父编辑用一份默认账户表单承载共享字段；这里只负责
 * 详情 ↔ 表单 ↔ PATCH 三者之间的转换与校验，校验文案与账户保存同名字段一致。
 */

/** 错误与响应规则不挂在 AccountFormModel 上（规则卡用独立 v-model），单独成组。 */
export interface AccountFamilySharedRuleForms {
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
}

type BuildResult = { value: AccountFamilySharedConfigPatch } | { error: string }

/** 族级降级备用开启前的确认文案（设计 §13.4）：父编辑保存与父行菜单共用同一份。 */
export const ACCOUNT_FAMILY_FALLBACK_CONFIRMATION = {
  title: '整族设为降级备用',
  content: '整族只在主池不可用后才会尝试：其他账户可用时，本族子账户不承接请求。',
  okText: '继续'
}

/** 共享配置 → 规则表单（与账户详情回填同一套读取函数：无本地规则时显示系统规则预览）。 */
export function accountFamilySharedRuleForms(
  shared: AccountFamilySharedConfigPatch
): AccountFamilySharedRuleForms {
  const normalized = accountFamilySharedConfigWithDefaults(shared)
  return {
    errorPolicyRules: loadAccountErrorPolicyRules({ error_handling_rules: normalized.errorPolicyRules }),
    responseInspectionRules: loadAccountResponseInspectionRules({
      response_inspection_rules: normalized.responseInspectionRules
    })
  }
}

/** 共享配置回填到父编辑表单；规则表单与系统规则覆盖由返回值/表单字段承接。 */
export function applyAccountFamilySharedConfig(
  form: AccountFormModel,
  shared: AccountFamilySharedConfig
): AccountFamilySharedRuleForms {
  // 后端 canonical JSON 的 omitempty 会省略空集合/空串/缺省 true 的键；
  // 回填前统一补齐缺省，避免把 undefined 当成空值参与迭代或比较。
  const normalized = accountFamilySharedConfigWithDefaults(shared)
  // 能力域是 shared 里的只读身份（undefined 按 chat 理解）：非 chat 域 canonical
  // shared 的 protocols/testProtocol 保持为空（设计 §7.1），协议面 = 域名。
  form.capabilityDomain = normalized.capabilityDomain ?? 'chat'
  form.protocols = [...normalized.protocols]
  form.testProtocol = normalized.testProtocol
  form.protocolFace = form.capabilityDomain === 'chat' ? normalized.testProtocol : form.capabilityDomain
  form.supportedModels = normalized.supportedModels.map((item) => ({ ...item }))
  form.healthCheckModel = normalized.healthCheckModel ?? ''
  form.proxyProfileId = normalized.proxyProfileId || undefined
  form.proxyPoolId = normalized.proxyPoolId || undefined
  form.tags = [...normalized.tags]
  form.availabilitySchedule = createAccountAvailabilityScheduleForm(normalized.availabilitySchedule ?? undefined)
  form.temporaryUnavailableContinuousProbeEnabled = normalized.temporaryUnavailableContinuousProbeEnabled
  form.backgroundProbeEnabled = normalized.backgroundProbeEnabled
  form.modelMappings = normalized.modelMappings.map((item) => ({ ...item }))
  form.serviceTierOverride = normalized.serviceTierOverride ?? ''
  form.reasoningEffortOverride = normalized.reasoningEffortOverride ?? ''
  // 非 chat 的空协议集推导出空 mode 集（chat 声明面之外没有 mode 词表映射）。
  form.supportedEndpointModes = accountProtocolSelectionModes(form.protocols)
  form.errorHandlingRuleOverrides = normalized.errorHandlingRuleOverrides?.map((item) => ({ ...item })) ?? []
  return accountFamilySharedRuleForms(normalized)
}

/** 父编辑表单 → `shared` PATCH 字段；任一校验不过返回面向表单的错误文案。 */
export function buildAccountFamilySharedConfig(
  form: AccountFormModel,
  rules: AccountFamilySharedRuleForms,
  options: { providerProfile?: AccountModelMappingProviderProfile } = {}
): BuildResult {
  // 协议字段按能力域分支（设计 §7.2）：chat 域校验并提交 protocols/testProtocol；
  // 五域协议由父表 capabilityDomain+connection_preset_code 唯一决定，shared 中
  // 保持为空（不校验、恒提交空值），其余共享字段校验与 chat 域同名同文案。
  const isChat = form.capabilityDomain === 'chat'
  const protocols = isChat ? normalizeAccountProtocolFaces(form.protocols) : []
  if (isChat && !protocols.length) return { error: '请选择至少一个支持协议' }
  const testProtocol = isChat ? form.testProtocol.trim().toLowerCase() : ''
  if (isChat && !testProtocol) return { error: '请选择检查协议' }
  if (isChat && !protocols.includes(testProtocol)) return { error: '检查协议必须属于支持协议' }
  if (form.proxyProfileId?.trim() && form.proxyPoolId?.trim()) {
    return { error: '代理与代理池不能同时选择：请只保留一个绑定目标' }
  }
  const supportedModels = normalizeSupportedModelInputs(form.supportedModels)
  const supportedModelsValidation = validateSupportedModelInputs(supportedModels)
  if (supportedModelsValidation) return { error: supportedModelsValidation }
  const healthCheckModel = form.healthCheckModel.trim()
  if (!healthCheckModel) return { error: '请选择检查模型' }
  if (!exactSupportedModelNames(supportedModels).includes(healthCheckModel)) {
    return { error: '检查模型必须从账户精确支持模型中选择' }
  }
  const modelMappingsValidation = validateAccountModelMappings(
    form.modelMappings,
    supportedModels,
    form.supportedEndpointModes,
    options.providerProfile,
    { capabilityDomain: form.capabilityDomain }
  )
  if (modelMappingsValidation) return { error: modelMappingsValidation }
  const tagValidation = validateAccountTags(form.tags)
  if (tagValidation) return { error: tagValidation }
  const scheduleValidation = validateAccountAvailabilityScheduleForm(form.availabilitySchedule)
  if (scheduleValidation) return { error: scheduleValidation }
  const errorPolicyValidation = validateAccountErrorPolicyRules(rules.errorPolicyRules)
  if (!errorPolicyValidation.valid) return { error: errorPolicyValidation.message || '账户错误处理策略配置不完整' }
  const responseInspectionValidation = validateAccountResponseInspectionRules(rules.responseInspectionRules)
  if (!responseInspectionValidation.valid) {
    return { error: responseInspectionValidation.message || '账户响应检查策略配置不完整' }
  }
  return {
    value: {
      protocols,
      testProtocol,
      supportedModels,
      healthCheckModel,
      proxyProfileId: form.proxyProfileId?.trim() || null,
      proxyPoolId: form.proxyPoolId?.trim() || null,
      tags: normalizeAccountTags(form.tags),
      availabilitySchedule: buildAccountAvailabilitySchedulePayload(form.availabilitySchedule),
      temporaryUnavailableContinuousProbeEnabled: form.temporaryUnavailableContinuousProbeEnabled,
      backgroundProbeEnabled: form.backgroundProbeEnabled,
      modelMappings: normalizeAccountModelMappings(form.modelMappings),
      serviceTierOverride: form.serviceTierOverride || undefined,
      reasoningEffortOverride: form.reasoningEffortOverride || undefined,
      errorPolicyRules: buildAccountErrorPolicyPayload(rules.errorPolicyRules),
      errorHandlingRuleOverrides: form.errorHandlingRuleOverrides?.length
        ? form.errorHandlingRuleOverrides.map((item) => ({ ...item }))
        : undefined,
      responseInspectionRules: buildAccountResponseInspectionPayload(rules.responseInspectionRules)
    }
  }
}

/** 键序无关的稳定序列化：详情返回的规则对象键序可能与表单构造的不同；值为 undefined 的可选键按缺省处理。 */
function stableStringify(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(stableStringify).join(',')}]`
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>
    return `{${Object.keys(record).filter((key) => record[key] !== undefined).sort()
      .map((key) => `${JSON.stringify(key)}:${stableStringify(record[key])}`)
      .join(',')}}`
  }
  return JSON.stringify(value ?? null)
}

const SHARED_CONFIG_FIELDS: Array<keyof AccountFamilySharedConfigPatch> = [
  'availabilitySchedule',
  'backgroundProbeEnabled',
  'errorHandlingRuleOverrides',
  'errorPolicyRules',
  'healthCheckModel',
  'modelMappings',
  'proxyPoolId',
  'proxyProfileId',
  'protocols',
  'reasoningEffortOverride',
  'responseInspectionRules',
  'serviceTierOverride',
  'supportedModels',
  'tags',
  'temporaryUnavailableContinuousProbeEnabled',
  'testProtocol'
]

/** 单个共享字段的归一化值：比较与逐字段差异共用同一口径，忽略可选键缺省与键序差异。 */
function normalizedSharedConfigField(
  value: AccountFamilySharedConfigPatch,
  key: keyof AccountFamilySharedConfigPatch
): unknown {
  switch (key) {
    case 'availabilitySchedule':
      return value.availabilitySchedule ?? null
    case 'backgroundProbeEnabled':
      return value.backgroundProbeEnabled ?? true
    case 'errorHandlingRuleOverrides':
      return value.errorHandlingRuleOverrides ?? []
    case 'healthCheckModel':
      return value.healthCheckModel?.trim() || ''
    case 'modelMappings':
      return normalizeAccountModelMappings(value.modelMappings)
    case 'proxyPoolId':
      return value.proxyPoolId?.trim() || ''
    case 'proxyProfileId':
      return value.proxyProfileId?.trim() || ''
    case 'protocols':
      return normalizeAccountProtocolFaces(value.protocols)
    case 'reasoningEffortOverride':
      return value.reasoningEffortOverride ?? ''
    case 'serviceTierOverride':
      return value.serviceTierOverride ?? ''
    case 'supportedModels':
      return normalizeSupportedModelInputs(value.supportedModels)
    case 'tags':
      return normalizeAccountTags(value.tags)
    case 'testProtocol':
      return value.testProtocol?.trim().toLowerCase() ?? ''
    default:
      return value[key]
  }
}

function sharedConfigFingerprint(value: AccountFamilySharedConfigPatch): string {
  // 比较前补 wire 缺省键：后端 omitempty 省略的空集合/缺省 true 不能与表单
  // 的显式空值/true 被误判为变化（批量编辑会因此把空规则整包推给其他父账户）。
  const normalized = accountFamilySharedConfigWithDefaults(value)
  return stableStringify(Object.fromEntries(
    SHARED_CONFIG_FIELDS.map((key) => [key, normalizedSharedConfigField(normalized, key)])
  ))
}

/** 共享配置是否变化；不变时 PATCH 不带 `shared`，避免无意义地重写全部子账户。 */
export function accountFamilySharedConfigEquals(
  before: AccountFamilySharedConfigPatch,
  after: AccountFamilySharedConfigPatch
): boolean {
  return sharedConfigFingerprint(before) === sharedConfigFingerprint(after)
}

/**
 * 逐字段差异（父行批量编辑）：只提交实际变化的共享字段，未变化字段保留各父账户现值。
 * 键序与可选键缺省按 `accountFamilySharedConfigEquals` 同一口径归一化。
 */
export function accountFamilySharedConfigChangedFields(
  before: AccountFamilySharedConfigPatch,
  after: AccountFamilySharedConfigPatch
): Array<keyof AccountFamilySharedConfigPatch> {
  const normalizedBefore = accountFamilySharedConfigWithDefaults(before)
  const normalizedAfter = accountFamilySharedConfigWithDefaults(after)
  return SHARED_CONFIG_FIELDS.filter((key) => (
    stableStringify(normalizedSharedConfigField(normalizedBefore, key))
    !== stableStringify(normalizedSharedConfigField(normalizedAfter, key))
  ))
}

export interface AccountFamilyConnectionFields {
  baseUrl: string
  protocols: string[]
  testProtocol: string
  proxyProfileId?: string | null
  proxyPoolId?: string | null
}

/**
 * 连接类字段变化（设计 §7.2 第 7 条，口径同账户 patch 的 connectionChanged）：
 * Base URL、协议、代理/代理池。变化且后台探测开启时整族进入待检查。
 */
export function accountFamilyConnectionChangedFields(
  before: AccountFamilyConnectionFields,
  after: AccountFamilyConnectionFields
): string[] {
  const changed: string[] = []
  if (before.baseUrl.trim() !== after.baseUrl.trim()) changed.push('Base URL')
  if (normalizeAccountProtocolFaces(before.protocols).join(',') !== normalizeAccountProtocolFaces(after.protocols).join(',')) {
    changed.push('支持协议')
  }
  if ((before.testProtocol ?? '').trim().toLowerCase() !== (after.testProtocol ?? '').trim().toLowerCase()) changed.push('检查协议')
  // 代理与代理池是两种绑定目标：同 id 的档案与池互换也算变化。
  const proxyTarget = (value: AccountFamilyConnectionFields): string => {
    if (value.proxyProfileId?.trim()) return `profile:${value.proxyProfileId.trim()}`
    if (value.proxyPoolId?.trim()) return `pool:${value.proxyPoolId.trim()}`
    return ''
  }
  if (proxyTarget(before) !== proxyTarget(after)) changed.push('代理')
  return changed
}

export interface AccountFamilySaveConfirmation {
  title: string
  content: string
}

/**
 * 父编辑保存前的条件确认（设计 §13.4）：连接类字段变化且后台探测开启时提示整族
 * 待检查；族级特权改为降级备用时提示主池语义。PATCH 不带 `shared` 表示共享配置保持；
 * 没有子账户时没有整族后果，不确认。
 */
export function accountFamilySaveConfirmations(
  current: Pick<AccountFamilyDetail, 'baseUrl' | 'shared' | 'fallbackEnabled' | 'memberCount'>,
  payload: AccountFamilyUpdatePayload
): AccountFamilySaveConfirmation[] {
  if (!current.memberCount) return []
  const confirmations: AccountFamilySaveConfirmation[] = []
  const connectionChanged = accountFamilyConnectionChangedFields(
    { baseUrl: current.baseUrl, ...current.shared },
    { baseUrl: payload.baseUrl ?? current.baseUrl, ...(payload.shared ?? current.shared) }
  )
  const backgroundProbeEnabled = (payload.shared?.backgroundProbeEnabled
    ?? current.shared.backgroundProbeEnabled) !== false
  if (connectionChanged.length && backgroundProbeEnabled) {
    confirmations.push({
      title: '保存后整族可能进入待检查，期间不可调度',
      content: `本次变更：${connectionChanged.join('、')}。将同步到 ${current.memberCount} 个子账户；检查通过前整族不可调度。`
    })
  }
  if (payload.fallbackEnabled && !current.fallbackEnabled) {
    confirmations.push({
      title: ACCOUNT_FAMILY_FALLBACK_CONFIRMATION.title,
      content: ACCOUNT_FAMILY_FALLBACK_CONFIRMATION.content
    })
  }
  return confirmations
}
