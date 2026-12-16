import type { Dayjs } from 'dayjs'

import { formatServerDateTimeInput } from '@/shared/formatters'
import type {
  AccountBatchEditContextField,
  AccountBatchEditContextItem,
  AccountBatchEditRequest,
  AccountGptReasoningEffortOverride,
  AccountGptServiceTierOverride,
  AccountModelMapping,
  AccountSupportedEndpointMode,
  AccountSupportedModelInput
} from '@/types/domain'
import {
  buildAccountAvailabilitySchedulePayload,
  createAccountAvailabilityScheduleForm,
  validateAccountAvailabilityScheduleForm,
  type AccountAvailabilityScheduleForm
} from './accountAvailabilitySchedule'
import {
  buildAccountErrorPolicyPayload,
  validateAccountErrorPolicyRules
} from './accountErrorPolicyPayload'
import type { AccountErrorPolicyRuleForm, AccountErrorPolicyRuleOverrideForm } from './accountErrorPolicyTypes'
import {
  buildAccountResponseInspectionPayload,
  validateAccountResponseInspectionRules
} from './accountResponseInspectionPolicyPayload'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import { accountModelMappingProtocolValidationMessage } from './accountModelMappingProtocolMatrix'
import type { AccountModelMappingProviderProfile } from './accountModelMappingProtocolMatrix'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import { joinProxyCompositeValue, splitProxyCompositeValue } from '@/shared/proxyLabelCache'
import {
  exactSupportedModelNames,
  intersectSupportedModelInputs,
  normalizeSupportedModelInputs,
  validateSupportedModelInputs
} from './accountSupportedModels'
import { normalizeAccountModelMappings, validateAccountModelMappingRow } from './accountModelMappingInput'
import { validateAccountLockConfigForm, validateAccountModelMappings } from './accountSavePayload'
import { normalizeAccountProtocolFaces } from './accountProtocolFaces'
import { buildAccountBalancePayload, validateAccountBalanceForm } from './accountBalanceQuery'

export type AccountBatchEditFieldKey =
  | 'tags'
  | 'proxyProfileId'
  | 'proxyPoolId'
  | 'concurrencyLimit'
  | 'rpmLimit'
  | 'priority'
  | 'superPriorityEnabled'
  | 'fallbackEnabled'
  | 'accountExpiresAt'
  | 'availabilitySchedule'
  | 'notes'
  | 'errorHandlingRules'
  | 'responseInspectionRules'
  | 'supportedModels'
  | 'healthCheckModel'
  | 'modelMappings'
  | 'serviceTierOverride'
  | 'reasoningEffortOverride'
  // 扩展批量字段（AI 账户批量编辑设计 §4.1/§4.2/§6）：协议、探活、锁死、余额查询。
  | 'protocols'
  | 'testProtocol'
  | 'backgroundProbeEnabled'
  | 'temporaryUnavailableContinuousProbeEnabled'
  | 'lockConfig'
  | 'balanceQuery'

export interface AccountBatchEditForm {
  enabled: Record<AccountBatchEditFieldKey, boolean>
  tags: string[]
  proxyProfileId?: string
  /** 代理池批量绑定（代理池设计 §8.4）：与 proxyProfileId 互斥，由复合值拆分写入。 */
  proxyPoolId?: string
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.4）：0 表示不限制。 */
  rpmLimit: number
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  accountExpiresAt?: Dayjs | null
  availabilitySchedule: AccountAvailabilityScheduleForm
  notes: string
  errorHandlingRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel: string
  modelMappings: AccountModelMapping[]
  serviceTierOverride: AccountGptServiceTierOverride
  reasoningEffortOverride: AccountGptReasoningEffortOverride
  /** 支持协议集合（chat 域整组覆盖；保存时归一去重，非空）。 */
  protocols: string[]
  /** 检查协议（必须 ∈ 本次支持协议，或未覆盖支持协议时 ∈ 各账户现有支持协议）。 */
  testProtocol: string
  /** 后台自动探测总开关（缺省 true，与账户缺省口径一致）。 */
  backgroundProbeEnabled: boolean
  /** 持续恢复探活开关（缺省 true）。 */
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 账户锁死死期（秒，30..3600；与创建/单编辑同缺省 300）。 */
  lockDeathTimeoutSeconds: number
  /** 账户锁死重试间隔（秒，5..30；与创建/单编辑同缺省 5）。 */
  lockRetryIntervalSeconds: number
  /** 上游余额查询开关（缺省 false；关闭表示全部账户停用余额查询）。 */
  balanceQueryEnabled: boolean
  balanceQueryAdapter: 'builtin' | 'custom'
  balanceQueryIntervalMinutes: number
  balanceQueryCustomPath: string
  balanceQueryRemainingPointer: string
  balanceQueryTotalPointer: string
  balanceQueryUsedPointer: string
  balanceQueryDivisor: string
  /** 系统错误规则覆盖（replace/delete）：与 errorHandlingRules 同一勾选项随同提交。 */
  errorHandlingRuleOverrides: AccountErrorPolicyRuleOverrideForm[]
}

export interface AccountBatchEditBuildResult {
  payload?: AccountBatchEditRequest
  message?: string
}

export interface AccountBatchEditModelMappingOptions {
  providerProfile?: AccountModelMappingProviderProfile
  /** 账户能力域：五域映射不做声明集目标族能力校验（结构校验保留）。 */
  capabilityDomain?: AccountCapabilityDomain
  /** 支持协议候选（chat 域协议覆盖保存校验）：与弹窗下拉同一 accountChatProtocolFaceOptions 计算。 */
  protocolFaceCandidates?: readonly string[]
}

export const accountBatchEditFieldLabels: Record<AccountBatchEditFieldKey, string> = {
  tags: '账户标签',
  proxyProfileId: '代理',
  proxyPoolId: '代理池',
  concurrencyLimit: '并发上限',
  rpmLimit: '每分钟请求上限',
  priority: '优先级',
  superPriorityEnabled: '超级优先',
  fallbackEnabled: '降级备用',
  accountExpiresAt: '账户到期时间',
  availabilitySchedule: '时间计划',
  notes: '说明',
  errorHandlingRules: '错误处理策略',
  responseInspectionRules: '响应检查策略',
  supportedModels: '支持模型',
  healthCheckModel: '检查模型',
  modelMappings: '账号模型别名',
  serviceTierOverride: '服务等级',
  reasoningEffortOverride: '思考级别',
  protocols: '支持协议',
  testProtocol: '检查协议',
  backgroundProbeEnabled: '后台自动探测',
  temporaryUnavailableContinuousProbeEnabled: '持续恢复探活',
  lockConfig: '账户锁死配置',
  balanceQuery: '余额查询'
}

export function createAccountBatchEditForm(): AccountBatchEditForm {
  return {
    enabled: Object.fromEntries(
      Object.keys(accountBatchEditFieldLabels).map((key) => [key, false])
    ) as Record<AccountBatchEditFieldKey, boolean>,
    tags: [],
    proxyProfileId: undefined,
    proxyPoolId: undefined,
    concurrencyLimit: 1,
    // RPM 默认 0（不限制），与创建表单同口径（RPM 设计 §6.4）。
    rpmLimit: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    accountExpiresAt: undefined,
    availabilitySchedule: createAccountAvailabilityScheduleForm(),
    notes: '',
    errorHandlingRules: [],
    responseInspectionRules: [],
    supportedModels: [],
    healthCheckModel: '',
    modelMappings: [],
    serviceTierOverride: '',
    reasoningEffortOverride: '',
    protocols: [],
    testProtocol: '',
    // 探活开关缺省 true、锁死 300s/5s（与创建与单账户编辑同一缺省口径）。
    backgroundProbeEnabled: true,
    temporaryUnavailableContinuousProbeEnabled: true,
    lockDeathTimeoutSeconds: 300,
    lockRetryIntervalSeconds: 5,
    balanceQueryEnabled: false,
    balanceQueryAdapter: 'builtin',
    balanceQueryIntervalMinutes: 5,
    balanceQueryCustomPath: '',
    balanceQueryRemainingPointer: '',
    balanceQueryTotalPointer: '',
    balanceQueryUsedPointer: '',
    balanceQueryDivisor: '',
    errorHandlingRuleOverrides: []
  }
}

export function enabledAccountBatchEditFieldLabels(form: AccountBatchEditForm): string[] {
  return (Object.keys(form.enabled) as AccountBatchEditFieldKey[])
    .filter((key) => form.enabled[key])
    .map((key) => accountBatchEditFieldLabels[key])
}

export function accountBatchEditContextFieldsForForm(
  form: Pick<AccountBatchEditForm, 'enabled'>,
  driverCode?: string
): AccountBatchEditContextField[] {
  const fields = new Set<AccountBatchEditContextField>()
  // 服务等级 / 思考级别覆盖（2026-10-18 简化定案）值域为协议族全集，不再依赖
  // 已选模型；只有检查模型与模型别名仍需要读取现有支持模型。
  if (!form.enabled.supportedModels && (
    form.enabled.healthCheckModel
    || form.enabled.modelMappings
  )) {
    fields.add('supportedModels')
  }
  // 端点形态不再是用户配置项：仅模型映射与 Gemini 请求覆盖守卫需要读取账户
  // 现有的允许集（只读上下文，写面由服务端派生）。
  if (
    form.enabled.modelMappings
    || ((form.enabled.serviceTierOverride || form.enabled.reasoningEffortOverride)
      && driverCode === 'gemini')
  ) {
    fields.add('supportedEndpointModes')
  }
  return [...fields]
}

export function buildAccountBatchEditRequest(
  accounts: AccountBatchEditContextItem[],
  form: AccountBatchEditForm,
  modelMappingOptions: AccountBatchEditModelMappingOptions = {}
): AccountBatchEditBuildResult {
  if (accounts.length < 2 || accounts.length > 100) {
    return { message: '批量编辑一次只能选择 2 到 100 个账户' }
  }
  const fields = enabledAccountBatchEditFieldLabels(form)
  if (!fields.length) return { message: '请至少勾选一项需要覆盖的配置' }
  const targets = accounts.map((account) => ({
    accountId: account.id,
    configRevision: Number(account.configRevision)
  }))
  if (targets.some((target) => !Number.isInteger(target.configRevision) || target.configRevision < 1)) {
    return { message: '账户版本信息缺失，请关闭弹窗并刷新列表后重试' }
  }
  if (form.enabled.concurrencyLimit && (!Number.isInteger(form.concurrencyLimit) || form.concurrencyLimit < 1)) {
    return { message: '并发上限必须是大于 0 的整数' }
  }
  if (form.enabled.concurrencyLimit && form.concurrencyLimit > 9999) {
    return { message: '并发上限最大为 9999' }
  }
  if (form.enabled.rpmLimit && (!Number.isInteger(form.rpmLimit) || form.rpmLimit < 0)) {
    return { message: '每分钟请求上限必须是大于等于 0 的整数' }
  }
  if (form.enabled.rpmLimit && form.rpmLimit > 9999) {
    return { message: '每分钟请求上限最大为 9999' }
  }
  if (form.enabled.priority && (!Number.isInteger(form.priority) || form.priority < 0)) {
    return { message: '优先级必须是大于等于 0 的整数' }
  }
  if (form.enabled.priority && form.priority > 2147483647) {
    return { message: '优先级最大为 2147483647' }
  }
  if (
    form.enabled.superPriorityEnabled
    && form.enabled.fallbackEnabled
    && form.superPriorityEnabled
    && form.fallbackEnabled
  ) {
    return { message: '超级优先和降级备用不能同时开启' }
  }
  if (form.enabled.tags && normalizedTextList(form.tags).length > 24) {
    return { message: '单个账户最多配置 24 个标签' }
  }
  if (form.enabled.availabilitySchedule) {
    const scheduleMessage = validateAccountAvailabilityScheduleForm(form.availabilitySchedule)
    if (scheduleMessage) return { message: scheduleMessage }
  }
  if (form.enabled.errorHandlingRules) {
    const validation = validateAccountErrorPolicyRules(form.errorHandlingRules)
    if (!validation.valid) return { message: validation.message ?? '错误处理策略无效' }
  }
  if (form.enabled.responseInspectionRules) {
    const validation = validateAccountResponseInspectionRules(form.responseInspectionRules)
    if (!validation.valid) return { message: validation.message ?? '响应检查策略无效' }
  }
  // ---- 扩展批量字段校验（AI 账户批量编辑设计 §4.1/§4.2/§6）----
  // 协议字段只在 chat 域允许：非 chat 域隐藏且不提交，前端先拦截（后端同文案 400）。
  const isChatDomain = (modelMappingOptions.capabilityDomain ?? 'chat') === 'chat'
  const protocols = normalizeAccountProtocolFaces(form.protocols)
  const testProtocol = form.testProtocol.trim().toLowerCase()
  if ((form.enabled.protocols || form.enabled.testProtocol) && !isChatDomain) {
    return { message: '非对话域不支持协议编辑' }
  }
  if (form.enabled.protocols) {
    if (!protocols.length) {
      return { message: '请选择至少一个支持协议' }
    }
    if (modelMappingOptions.protocolFaceCandidates) {
      const candidates = new Set(
        modelMappingOptions.protocolFaceCandidates.map((item) => item.trim().toLowerCase())
      )
      const invalidProtocol = protocols.find((item) => !candidates.has(item))
      if (invalidProtocol) {
        return { message: `支持协议必须来自当前供应商声明面：${invalidProtocol}` }
      }
    }
    if (!form.enabled.testProtocol) {
      // 只覆盖支持协议时保留各账户现有检查协议：任一账户现有协议面不在新集合内则整批拒绝（§4.2）。
      const staleFaceAccount = accounts.find((account) => {
        const face = account.protocolFace?.trim().toLowerCase() ?? ''
        return Boolean(face) && !protocols.includes(face)
      })
      if (staleFaceAccount) {
        return { message: '现有检查协议不属于新的支持协议：请同时勾选检查协议' }
      }
    }
  }
  if (form.enabled.testProtocol) {
    if (!testProtocol) {
      return { message: '请选择检查协议' }
    }
    if (form.enabled.protocols) {
      if (!protocols.includes(testProtocol)) {
        return { message: '检查协议必须属于支持协议' }
      }
    } else {
      // 未覆盖支持协议时：检查协议必须落在每个目标账户现有支持协议集合内。
      const outsideAccount = accounts.find((account) => {
        const ownProtocols = normalizeAccountProtocolFaces(account.protocols)
        return Boolean(ownProtocols.length) && !ownProtocols.includes(testProtocol)
      })
      if (outsideAccount) {
        return { message: '检查协议必须属于支持协议' }
      }
    }
  }
  // 手动模式：本批覆盖后台自动探测为关闭，或未覆盖时任一目标现状为手动。
  const effectiveManualProbeMode = form.enabled.backgroundProbeEnabled
    ? !form.backgroundProbeEnabled
    : accounts.some((account) => account.backgroundProbeEnabled === false)
  if (effectiveManualProbeMode) {
    if (form.enabled.temporaryUnavailableContinuousProbeEnabled && form.temporaryUnavailableContinuousProbeEnabled) {
      return { message: '手动模式不适用持续恢复探活' }
    }
    if (form.enabled.lockConfig) {
      return { message: '手动模式不适用账户锁死配置' }
    }
  }
  if (form.enabled.lockConfig) {
    const lockMessage = validateAccountLockConfigForm(form)
    if (lockMessage) return { message: lockMessage }
  }
  // 余额查询载荷与配置校验复用单账户同款函数；apiKey 固定 'batch' 仅为满足
  // 组件/校验的可见性门（批量编辑不携带真实凭据），不进入任何提交载荷。
  let balancePayload: ReturnType<typeof buildAccountBalancePayload> | undefined
  if (form.enabled.balanceQuery) {
    const balanceForm = {
      apiKey: 'batch',
      balanceQueryEnabled: form.balanceQueryEnabled,
      balanceQueryAdapter: form.balanceQueryAdapter,
      balanceQueryIntervalMinutes: form.balanceQueryIntervalMinutes,
      balanceQueryCustomPath: form.balanceQueryCustomPath,
      balanceQueryRemainingPointer: form.balanceQueryRemainingPointer,
      balanceQueryTotalPointer: form.balanceQueryTotalPointer,
      balanceQueryUsedPointer: form.balanceQueryUsedPointer,
      balanceQueryDivisor: form.balanceQueryDivisor
    }
    const balanceMessage = validateAccountBalanceForm(balanceForm)
    if (balanceMessage) return { message: balanceMessage }
    balancePayload = buildAccountBalancePayload(balanceForm)
  }
  const supportedModels = normalizeSupportedModelInputs(form.supportedModels)
  const supportedModelValidation = form.enabled.supportedModels
    ? validateSupportedModelInputs(supportedModels)
    : undefined
  if (supportedModelValidation) {
    return { message: supportedModelValidation }
  }
  const healthCheckModel = form.healthCheckModel.trim()
  if (form.enabled.healthCheckModel && !healthCheckModel) {
    return { message: '请选择检查模型' }
  }
  if (form.enabled.supportedModels && form.enabled.healthCheckModel) {
    if (!exactSupportedModelNames(supportedModels).includes(healthCheckModel)) {
      return { message: '检查模型必须属于本次覆盖的精确支持模型' }
    }
  }
  const invalidMappingIndex = form.enabled.modelMappings
    ? form.modelMappings.findIndex((mapping) => {
        if (!mapping.sourceModel.trim() && !mapping.targetSupportedModel.trim()) return false
        return Boolean(validateAccountModelMappingRow(mapping))
      })
    : -1
  if (invalidMappingIndex >= 0) {
    return { message: `第 ${invalidMappingIndex + 1} 条账号模型别名不完整或语法无效：${validateAccountModelMappingRow(form.modelMappings[invalidMappingIndex]) ?? '请完整填写'}` }
  }
  const mappingValidation = validateBatchAccountModelMappings(accounts, form, modelMappingOptions)
  if (mappingValidation) return { message: mappingValidation }

  const updates: AccountBatchEditRequest['updates'] = {}
  addUpdate(updates, 'tags', form.enabled.tags, normalizedTextList(form.tags))
  // 代理/代理池批量绑定（代理池设计 §8.4）：同一勾选状态下两键同时进入 updates，
  // 裸 id 与 null 恰好互斥——绑定池时清空直接代理、绑定代理时清空池、清空时两者都为 null。
  const proxyTarget = splitBatchProxyTarget(form)
  addUpdate(updates, 'proxyProfileId', form.enabled.proxyProfileId, proxyTarget.profileId)
  addUpdate(updates, 'proxyPoolId', form.enabled.proxyPoolId, proxyTarget.poolId)
  addUpdate(updates, 'concurrencyLimit', form.enabled.concurrencyLimit, form.concurrencyLimit)
  addUpdate(updates, 'rpmLimit', form.enabled.rpmLimit, form.rpmLimit)
  addUpdate(updates, 'priority', form.enabled.priority, form.priority)
  addUpdate(updates, 'superPriorityEnabled', form.enabled.superPriorityEnabled, form.superPriorityEnabled)
  addUpdate(updates, 'fallbackEnabled', form.enabled.fallbackEnabled, form.fallbackEnabled)
  addUpdate(updates, 'accountExpiresAt', form.enabled.accountExpiresAt, formatServerDateTimeInput(form.accountExpiresAt))
  addUpdate(
    updates,
    'availabilitySchedule',
    form.enabled.availabilitySchedule,
    buildAccountAvailabilitySchedulePayload(form.availabilitySchedule)
  )
  addUpdate(updates, 'notes', form.enabled.notes, form.notes)
  addUpdate(
    updates,
    'errorHandlingRules',
    form.enabled.errorHandlingRules,
    buildAccountErrorPolicyPayload(form.errorHandlingRules)
  )
  // 系统错误规则覆盖与 errorHandlingRules 同一勾选项随同提交（值原样，覆盖语义）；
  // 不支持单独提交覆盖而不提交专属规则（设计 §4.1）。
  if (form.enabled.errorHandlingRules) {
    updates.errorHandlingRuleOverrides = { enabled: true, value: form.errorHandlingRuleOverrides }
  }
  addUpdate(
    updates,
    'responseInspectionRules',
    form.enabled.responseInspectionRules,
    buildAccountResponseInspectionPayload(form.responseInspectionRules)
  )
  addUpdate(updates, 'supportedModels', form.enabled.supportedModels, supportedModels)
  addUpdate(updates, 'healthCheckModel', form.enabled.healthCheckModel, healthCheckModel)
  addUpdate(
    updates,
    'modelMappings',
    form.enabled.modelMappings,
    normalizeAccountModelMappings(form.modelMappings)
  )
  addUpdate(updates, 'serviceTierOverride', form.enabled.serviceTierOverride, form.serviceTierOverride)
  addUpdate(updates, 'reasoningEffortOverride', form.enabled.reasoningEffortOverride, form.reasoningEffortOverride)
  addUpdate(updates, 'protocols', form.enabled.protocols, protocols)
  addUpdate(updates, 'testProtocol', form.enabled.testProtocol, testProtocol)
  addUpdate(
    updates,
    'backgroundProbeEnabled',
    form.enabled.backgroundProbeEnabled,
    form.backgroundProbeEnabled
  )
  addUpdate(
    updates,
    'temporaryUnavailableContinuousProbeEnabled',
    form.enabled.temporaryUnavailableContinuousProbeEnabled,
    form.temporaryUnavailableContinuousProbeEnabled
  )
  // 锁死两项属于同一「账户锁死配置」勾选项：同一勾选状态下两键同时进入 updates。
  addUpdate(updates, 'lockDeathTimeoutSeconds', form.enabled.lockConfig, form.lockDeathTimeoutSeconds)
  addUpdate(updates, 'lockRetryIntervalSeconds', form.enabled.lockConfig, form.lockRetryIntervalSeconds)
  addUpdate(
    updates,
    'balanceQueryEnabled',
    form.enabled.balanceQuery,
    balancePayload?.balanceQueryEnabled ?? form.balanceQueryEnabled
  )
  // balanceQueryConfig 只在启用余额查询时提交（设计 §6）；形状由单账户同款
  // buildAccountBalancePayload 生成（{adapter, intervalMinutes, custom?}）。
  if (form.enabled.balanceQuery && balancePayload?.balanceQueryConfig) {
    updates.balanceQueryConfig = { enabled: true, value: balancePayload.balanceQueryConfig }
  }

  return { payload: { targets, updates } }
}

export function intersectAccountSupportedEndpointModes(
  accounts: AccountBatchEditContextItem[]
): AccountSupportedEndpointMode[] {
  if (!accounts.length) return []
  const [first, ...rest] = accounts.map((account) => accountSupportedEndpointModes(account))
  return first.filter((mode) => rest.every((modes) => modes.includes(mode)))
}

function validateBatchAccountModelMappings(
  accounts: AccountBatchEditContextItem[],
  form: AccountBatchEditForm,
  modelMappingOptions: AccountBatchEditModelMappingOptions
): string | undefined {
  if (!form.enabled.modelMappings) return undefined
  // 批量原生映射写入先于扩展协议写链执行，后端按账户现有连接能力校验
  //（协议整替换后由 patchBody 再按最终协议连接形态复核）；前端按现有能力
  // 交集校验保持一致：新增协议对应的映射需下一批提交（设计 §4.2）。
  for (const account of accounts) {
    const mappings = form.modelMappings
    const supportedEndpointModes = accountSupportedEndpointModes(account)
    for (const mapping of mappings) {
      const message = accountModelMappingProtocolValidationMessage({
        sourceEndpointFamily: mapping.sourceEndpointFamily,
        upstreamEndpointFamily: mapping.targetEndpointFamily,
        enabled: mapping.enabled,
        context: {
          providerProfile: account,
          supportedEndpointModes,
          capabilityDomain: modelMappingOptions.capabilityDomain
        }
      })
      if (message) return message
    }
  }
  const supportedModels = form.enabled.supportedModels
    ? normalizeSupportedModelInputs(form.supportedModels)
    : intersectAccountSupportedModels(accounts)
  return validateAccountModelMappings(
    form.modelMappings,
    supportedModels,
    intersectAccountSupportedEndpointModes(accounts),
    modelMappingOptions.providerProfile ?? accounts[0],
    { capabilityDomain: modelMappingOptions.capabilityDomain }
  )
}

function intersectAccountSupportedModels(accounts: AccountBatchEditContextItem[]): AccountSupportedModelInput[] {
  if (!accounts.length) return []
  const [first, ...rest] = accounts.map((account) => normalizeSupportedModelInputs(account.supportedModels ?? []))
  return rest.reduce((current, models) => intersectSupportedModelInputs(current, models), first)
}

function accountSupportedEndpointModes(account: AccountBatchEditContextItem): AccountSupportedEndpointMode[] {
  return account.supportedEndpointModes ?? []
}

function addUpdate<TKey extends keyof AccountBatchEditRequest['updates']>(
  updates: AccountBatchEditRequest['updates'],
  key: TKey,
  enabled: boolean,
  value: NonNullable<AccountBatchEditRequest['updates'][TKey]>['value']
): void {
  if (!enabled) return
  updates[key] = { enabled: true, value } as AccountBatchEditRequest['updates'][TKey]
}

/**
 * 批量代理目标三态拆分（代理池设计 §8.4）：
 * - 未勾选（enabled=false）：不进入 updates，不改任何账户；
 * - 勾选 + 清空：两键均为 null（全部改回直连）；
 * - 勾选 + 值：选中目标的裸 id + 另一键 null，绝不把复合值发给 API。
 */
function splitBatchProxyTarget(form: AccountBatchEditForm): { profileId: string | null; poolId: string | null } {
  const { profileId, poolId } = splitProxyCompositeValue(
    joinProxyCompositeValue(form.proxyProfileId, form.proxyPoolId)
  )
  return {
    profileId: profileId ?? null,
    poolId: poolId ?? null
  }
}

function normalizedTextList(values: string[]): string[] {
  const output: string[] = []
  const seen = new Set<string>()
  for (const value of values ?? []) {
    const text = value.replace(/\s+/g, ' ').trim()
    if (!text || seen.has(text)) continue
    seen.add(text)
    output.push(text)
  }
  return output
}
