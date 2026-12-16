import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import type {
  AccountEditBasicDetail,
  AccountListItem,
  AccountSupportedModelInput,
  AccountSummary,
  ProviderDefinition,
  ProviderModelApiProtocol,
  ProviderModelReasoningEffort,
  ProviderModelServiceTier
} from '@/types/domain'
import { formatServerDateTimeInput } from './accountFormatters'
import { validateAccountErrorPolicyRules } from './accountErrorPolicyPayload'
import type { AccountErrorPolicyRuleForm } from './accountErrorPolicyTypes'
import { validateAccountResponseInspectionRules } from './accountResponseInspectionPolicyPayload'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import { buildAccountCredentials } from './accountCredentials'
import { ACCOUNT_API_KEY_BATCH_CREATE_LIMIT, extractApiKeysFromText } from './apiKeyPaste'
import type { AccountFormModel } from './accountFormTypes'
import {
  buildAccountAvailabilitySchedulePayload,
  validateAccountAvailabilityScheduleForm,
  type AccountAvailabilitySchedulePayload
} from './accountAvailabilitySchedule'
import { validateOpenAICompatibleBaseUrl } from './accountBaseUrlValidation'
import {
  accountModelMappingEndpointFamilyText,
  accountModelMappingProtocolValidationMessage
} from './accountModelMappingProtocolMatrix'
import type { AccountModelMappingProviderProfile } from './accountModelMappingProtocolMatrix'
import {
  accountModelMappingOverlapsSupportItems,
  normalizeAccountModelMappings,
  validateAccountModelMappingRow
} from './accountModelMappingInput'
import {
  exactSupportedModelNames,
  normalizeSupportedModelInputs,
  validateSupportedModelInputs
} from './accountSupportedModels'
import { isVolcengineProviderCode } from '@/shared/providerProtocol'
import { buildAccountBalancePayload, validateAccountBalanceForm } from './accountBalanceQuery'
import { normalizeAccountProtocolFaces } from './accountProtocolFaces'

export function validateAccountLockConfigForm(
  form: Pick<AccountFormModel, 'lockDeathTimeoutSeconds' | 'lockRetryIntervalSeconds'>
): string | undefined {
  const timeout = Math.trunc(Number(form.lockDeathTimeoutSeconds))
  if (!Number.isInteger(timeout) || timeout < 30 || timeout > 3600) {
    return '锁死死期必须是 30..3600 秒的整数'
  }
  const interval = Math.trunc(Number(form.lockRetryIntervalSeconds))
  if (!Number.isInteger(interval) || interval < 5 || interval > 30) {
    return '锁死重试间隔必须是 5..30 秒的整数'
  }
  return undefined
}

// 账户保存载荷（OAuth 账户退场与协议单选改造）：账户唯一形态是
// providerCode + protocolFamily + capabilityDomain + baseUrl + API Key +
// supportedModels[] + healthCheckModel；端点形态与连接 preset 不再由前端提交。
export type AccountSavePayload = {
  /** 显式厂商（公开 API/厂商账户创建）；generic 管理面新建省略（后端缺省）。 */
  providerCode?: AccountFormModel['providerCode']
  name?: string
  /** 协议族单选（创建与 PATCH 新键）。 */
  protocolFamily: AccountFormModel['protocolFamily']
  /** 支持协议集合（chat 域非空；创建与 PATCH 整替换）。 */
  protocols?: string[]
  /** 测试协议（chat 域；必须 ∈ protocols）。 */
  testProtocol?: string
  /** 旧单协议键（仅兼容公开 API/导入旧包；管理面不再提交）。 */
  protocolFace?: string
  /** 账户唯一连接的 Base URL（创建与 PATCH 新键，缺省取 preset 默认值）。 */
  baseUrl: string
  credentials: Record<string, unknown>
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.3）：0 = 不限制；授权实例载荷不得携带该键。 */
  rpmLimit: number
  priority: number
  status: AccountFormModel['status']
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel?: string
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关（总开关设计 §2）：全部能力域统一适用。 */
  backgroundProbeEnabled?: boolean
  modelMappings: AccountFormModel['modelMappings']
  tags: string[]
  proxyProfileId?: string | null
  /** 代理池绑定（代理池设计 §8.3）：与 proxyProfileId 互斥；null=清除该目标。 */
  proxyPoolId?: string | null
  accountExpiresAt: string | null
  availabilitySchedule?: AccountAvailabilitySchedulePayload | null
  groupId?: string
  notes: string
  balanceQueryEnabled?: boolean
  balanceQueryConfig?: Record<string, unknown>
  // M2 能力域契约（D3/D6）：仅创建 payload 携带（域创建时确定、不可更改）；
  // 更新 payload 由 buildAccountUpdatePayload 显式字段构造，天然不携带域字段。
  capabilityDomain?: AccountCapabilityDomain
  cloneSourceId?: string
}

export type AccountUpdatePayload = Omit<
  AccountSavePayload,
  'providerCode' | 'status' | 'capabilityDomain' | 'cloneSourceId' | 'protocolFace'
> & {
  status?: AccountSavePayload['status']
}

// 向导步骤归属：创建向导（三步）下校验消息应带回的步骤。名称/供应商/类型/加入分组/凭证/模型/检查字段
// 都在第 1 步，标签与调度字段在第 2 步、高级配置字段在第 3 步。
// 与 validateAccountSaveForm 的消息文本同文件维护：调整上方消息文案时须同步本表关键词。
const VALIDATION_STEP_HINTS: Array<{ step: 2 | 3; keywords: string[] }> = [
  { step: 2, keywords: ['标签'] },
  { step: 3, keywords: ['时段', '余额', '锁死', '服务等级', '思考级别', '错误处理策略', '响应检查策略', '映射'] }
]

export function accountValidationErrorStep(message: string): 1 | 2 | 3 {
  for (const hint of VALIDATION_STEP_HINTS) {
    if (hint.keywords.some((keyword) => message.includes(keyword))) return hint.step
  }
  return 1
}

export function validateAccountSaveForm(input: {
  editingId?: string
  form: AccountFormModel
  hasAuthSession: boolean
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  providers?: ProviderDefinition[]
}): string | undefined {
  const { editingId, form } = input
  // T102：编辑态供应商身份由详情连接 preset 反查派生（shared/providerProtocol），
  // 派生仍为空说明账户行与连接行都没有可用的供应商/档案身份（fail-closed）——
  // 刷新不可解，文案必须可操作；创建态保留选择引导原文案。
  if (!form.providerCode) {
    return editingId
      ? '该账户没有可编辑的供应商身份（自定义协议连接），暂不支持表单编辑：请重建账户或联系管理员'
      : '请先选择供应商'
  }
  if (!form.protocolFamily) return '请先选择协议'
  // 2026-12-02 多协议：chat 域支持协议非空且测试协议 ∈ 支持协议；五域协议由
  // 能力域唯一决定，不校验。
  if (form.capabilityDomain === 'chat') {
    const protocols = normalizedAccountProtocols(form)
    if (!protocols.length) return '请选择至少一个支持协议'
    const testProtocol = form.testProtocol.trim().toLowerCase()
    if (!testProtocol) return '请选择检查协议'
    if (!protocols.includes(testProtocol)) return '检查协议必须属于支持协议'
  }
  if (!form.providerProtocolProfileId) {
    return editingId
      ? '该账户的连接类型没有可用的协议档案，暂不支持表单编辑：请重建账户或联系管理员'
      : '当前供应商配置不完整，请刷新后重试'
  }
  // 手动模式二态状态门禁（总开关设计 §4）：后台探测关闭的账户不允许提交
  // 待检查等过程态。2026-11-21 起图像/音频/视频统一适用该开关，不再按域豁免。
  if (
    form.backgroundProbeEnabled === false
    && form.statusSelectionExplicit
    && form.status === 'pending_test'
  ) {
    return '手动模式不适用待检查状态：请选择可调度或停用'
  }
  if (!form.name.trim()) return '请填写账户名称'
  if (!form.groupId) return '请选择加入分组'
  // 账户多 key 退役（设计 §4/§5.1/§5.2）：凭据只允许唯一 `api_key`；创建态
  // 粘贴多把 Key 走批量创建（上限内），编辑态出现多把 Key 直接拦截。
  if (!form.apiKey.trim()) return '请填写 API Key'
  const pastedKeys = extractApiKeysFromText(form.apiKey)
  if (editingId) {
    if (pastedKeys.length > 1) return '检测到多个 Key：请使用批量创建；编辑仅支持单 Key'
  } else if (pastedKeys.length > ACCOUNT_API_KEY_BATCH_CREATE_LIMIT) {
    return `一次最多批量创建 ${ACCOUNT_API_KEY_BATCH_CREATE_LIMIT} 个账户，请减少 Key 数量`
  }
  if (!form.baseUrl.trim()) return '请填写 Base URL'
  const baseUrlValidation = validateOpenAICompatibleBaseUrl(form.baseUrl)
  if (baseUrlValidation) return baseUrlValidation
  // 火山方舟音频域单值凭据（2026-10-17 TTS 迁移批定案）：speech_token 承载
  // X-Api-Key；speech_appid 已退役为可选遗留键，不再要求填写。
  if (form.capabilityDomain === 'audio'
    && isVolcengineProviderCode(form.providerCode)
    && !form.speechToken.trim()) {
    return '火山方舟音频账户必须填写语音应用 Access Token'
  }
  const formProviderProfile = resolveFormProviderProfile(form, input.providers ?? [])
  // 代理/代理池互斥（代理池设计 §8.3）：两者同时非空后端 400 proxy_target_conflict，
  // 前端在提交前拦截并给出可操作文案。
  if (form.proxyProfileId?.trim() && form.proxyPoolId?.trim()) {
    return '代理与代理池不能同时选择：请只保留一个绑定目标'
  }
  const supportedModels = normalizeSupportedModelInputs(form.supportedModels)
  const supportedModelValidation = validateSupportedModelInputs(supportedModels)
  if (supportedModelValidation) return supportedModelValidation
  const healthCheckModel = form.healthCheckModel.trim()
  // 检查模型必须是 exact 支持项（§5.3：prefix 通配不能充当锚点）。
  if (!healthCheckModel) return '请选择检查模型'
  if (!exactSupportedModelNames(supportedModels).includes(healthCheckModel)) {
    return '检查模型必须从账户精确支持模型中选择'
  }
  // 服务等级 / 思考级别覆盖（2026-10-18 简化定案）：保存前不再做模型能力校验，
  // 值域由后端族集校验负责（单一真源 backend-go/shared/platform/requestoverride）。
  const tagValidation = validateAccountTags(form.tags)
  if (tagValidation) return tagValidation
  const scheduleValidation = validateAccountAvailabilityScheduleForm(form.availabilitySchedule)
  if (scheduleValidation) return scheduleValidation
  const balanceValidation = validateAccountBalanceForm(form)
  if (balanceValidation) return balanceValidation
  const accountErrorPolicyValidation = validateAccountErrorPolicyRules(input.errorPolicyRules)
  if (!accountErrorPolicyValidation.valid) return accountErrorPolicyValidation.message || '账户错误处理策略配置不完整'
  const responseInspectionValidation = validateAccountResponseInspectionRules(input.responseInspectionRules)
  if (!responseInspectionValidation.valid) return responseInspectionValidation.message || '账户响应检查策略配置不完整'
  return validateAccountModelMappings(
    form.modelMappings,
    supportedModels,
    form.supportedEndpointModes,
    formProviderProfile.profile ?? formProviderProfile.provider,
    {
      // 五域映射不再按声明集做目标族能力校验（AI账户上游接口能力设计 §6.2）。
      capabilityDomain: form.capabilityDomain
    }
  )
}

export type ModelMappingProtocolOption = {
  value: string
  supportedApiProtocols?: ProviderModelApiProtocol[]
  supportedServiceTiers?: ProviderModelServiceTier[]
  supportedReasoningEfforts?: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort | null
}

/**
 * 表单身份 → 供应商/协议档案（P5c2）：`providers` 必须是 connector-options
 * 投影装配后的完整清单（唯一来源），调用方不得省略或依赖本地回退表。
 */
export function resolveFormProviderProfile(form: AccountFormModel, providers: ProviderDefinition[]): {
  provider?: ProviderDefinition
  profile?: ProviderDefinition['protocolProfiles'][number]
} {
  const provider = providers.find((item) => item.code === form.providerCode)
  const profile = provider?.protocolProfiles.find((item) => item.presetCode === form.connectionPresetCode)
    ?? provider?.protocolProfiles.find((item) => item.id === form.providerProtocolProfileId)
    ?? provider?.protocolProfiles.find((item) => item.id === provider.defaultProtocolProfileId)
    ?? provider?.protocolProfiles.find((item) => item.enabled)
    ?? provider?.protocolProfiles[0]
  return { provider, profile }
}

/**
 * 创建/更新载荷协议集合（2026-12-02 多协议）：chat 域提交去重后的支持协议
 * 数组与测试协议；五域不提交（协议由能力域唯一决定，后端 PATCH 拒绝协议编辑）。
 * 旧 protocolFace 键不再由管理面提交，公开 API/导入旧包仍可单独使用。
 */
function accountProtocolsForSave(form: AccountFormModel): { protocols: string[]; testProtocol: string } | undefined {
  if (form.capabilityDomain !== 'chat') return undefined
  const protocols = normalizedAccountProtocols(form)
  if (!protocols.length) return undefined
  return { protocols, testProtocol: form.testProtocol.trim().toLowerCase() || protocols[0] }
}

function normalizedAccountProtocols(form: AccountFormModel): string[] {
  return normalizeAccountProtocolFaces(form.protocols)
}

export function buildAccountSavePayload(input: {
  accounts: AccountListItem[]
  accountDetail?: AccountEditBasicDetail | AccountSummary
  editingId?: string
  form: AccountFormModel
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  /**
   * 与 validateAccountSaveForm 共用同一入参形状：该校验解析档案仅用于模型映射
   * 校验；本函数不读取。所选协议是否属于档案声明面由后端 400「协议无效」兜底。
   */
  providers?: ProviderDefinition[]
}): AccountSavePayload {
  const balancePayload = buildAccountBalancePayload(input.form)
  const protocolSelection = accountProtocolsForSave(input.form)
  return {
    // 管理面新表单不再提交 providerCode（后端缺省 generic）；显式厂商/公开 API
    // 调用仍经 buildAccountSavePayload 的 providerCode 入参路径。
    ...(input.form.providerCode && input.form.providerCode !== 'generic'
      ? { providerCode: input.form.providerCode }
      : {}),
    name: input.form.name.trim() || undefined,
    // v3 账户形态：协议族单选 + 唯一 Base URL。端点形态、连接 preset、检查请求
    // 形态一律由后端 registry 按 (供应商, 能力域, 协议族) 派生，前端不提交。
    protocolFamily: input.form.protocolFamily,
    ...(protocolSelection ?? {}),
    baseUrl: input.form.baseUrl.trim(),
    credentials: accountCredentials(input),
    concurrencyLimit: input.form.concurrencyLimit,
    rpmLimit: input.form.rpmLimit,
    priority: input.form.priority,
    status: input.form.status,
    superPriorityEnabled: input.form.privilege === 'super_priority',
    fallbackEnabled: input.form.privilege === 'fallback',
    supportedModels: normalizeSupportedModelInputs(input.form.supportedModels),
    ...(input.form.healthCheckModel.trim() ? { healthCheckModel: input.form.healthCheckModel.trim() } : {}),
    temporaryUnavailableContinuousProbeEnabled: input.form.temporaryUnavailableContinuousProbeEnabled,
    // 后台自动探测总开关（总开关设计 §2）：2026-11-21 起图像/音频/视频统一适用，
    // 所有域都携带该键。
    backgroundProbeEnabled: input.form.backgroundProbeEnabled,
    modelMappings: normalizeAccountModelMappings(input.form.modelMappings),
    tags: normalizeAccountTags(input.form.tags),
    // 互斥输出（§8.3/§9.2）：裸 id 二选一；编辑链未勾选的目标显式传 null 清除，
    // 保证「池改代理/代理改池」都能整替生效（后端 proxy_target_conflict 不会触发）。
    proxyProfileId: saveProxyProfileId(input.form.proxyProfileId, Boolean(input.editingId), input.form.proxyPoolId),
    proxyPoolId: saveProxyPoolId(input.form.proxyPoolId, Boolean(input.editingId), input.form.proxyProfileId),
    accountExpiresAt: formatServerDateTimeInput(input.form.accountExpiresAt),
    availabilitySchedule: buildAccountAvailabilitySchedulePayload(input.form.availabilitySchedule),
    groupId: input.form.groupId,
    notes: input.form.notes,
    ...balancePayload,
    // M2 能力域（D3）：创建携带当前域；编辑场景该字段被 buildAccountUpdatePayload
    // 显式字段构造排除（域不可变，更新 payload 不携带）。
    capabilityDomain: input.form.capabilityDomain
  }
}

export function buildAccountUpdatePayload(payload: AccountSavePayload, statusSelectionExplicit = false): AccountUpdatePayload {
  return {
    name: payload.name,
    // T94：编辑链与创建链同构携带协议族与 Base URL（差量比较后仅在值实际变化
    // 时进入 PATCH），否则 Base URL 只能在创建时写入，编辑永不生效。
    protocolFamily: payload.protocolFamily,
    ...(payload.protocols?.length ? { protocols: payload.protocols, testProtocol: payload.testProtocol } : {}),
    baseUrl: payload.baseUrl,
    credentials: payload.credentials,
    concurrencyLimit: payload.concurrencyLimit,
    rpmLimit: payload.rpmLimit,
    priority: payload.priority,
    ...(statusSelectionExplicit ? { status: payload.status } : {}),
    superPriorityEnabled: payload.superPriorityEnabled,
    fallbackEnabled: payload.fallbackEnabled,
    supportedModels: payload.supportedModels,
    ...(payload.healthCheckModel ? { healthCheckModel: payload.healthCheckModel } : {}),
    temporaryUnavailableContinuousProbeEnabled: payload.temporaryUnavailableContinuousProbeEnabled,
    // 总开关仅在值变化时进入 PATCH delta（accountEditPatch 按基线差量）；媒体域载荷
    // 不携带该键（buildAccountSavePayload 已排除），这里按缺省透传。
    ...(payload.backgroundProbeEnabled !== undefined
      ? { backgroundProbeEnabled: payload.backgroundProbeEnabled }
      : {}),
    modelMappings: payload.modelMappings,
    tags: payload.tags,
    proxyProfileId: payload.proxyProfileId,
    proxyPoolId: payload.proxyPoolId,
    accountExpiresAt: payload.accountExpiresAt,
    availabilitySchedule: payload.availabilitySchedule,
    groupId: payload.groupId,
    notes: payload.notes,
    balanceQueryEnabled: payload.balanceQueryEnabled,
    balanceQueryConfig: payload.balanceQueryConfig
  }
}

/**
 * 代理目标裸 id 输出（代理池设计 §8.3/§9.2）：
 * - 自身有值时输出裸 id；互斥目标的字段显式输出 null（编辑链），保证改绑整替生效；
 * - 两个目标都为空：创建不携带（无代理），编辑输出 null（清空回直连）。
 */
function saveProxyProfileId(proxyProfileId: string | undefined, editing: boolean, proxyPoolId?: string): string | null | undefined {
  if (proxyProfileId) return proxyProfileId
  if (proxyPoolId) return null
  return editing ? null : undefined
}

function saveProxyPoolId(proxyPoolId: string | undefined, editing: boolean, proxyProfileId?: string): string | null | undefined {
  if (proxyPoolId) return proxyPoolId
  if (proxyProfileId) return null
  return editing ? null : undefined
}

function accountCredentials(input: {
  accounts: AccountListItem[]
  accountDetail?: AccountEditBasicDetail | AccountSummary
  editingId?: string
  form: AccountFormModel
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
}): Record<string, unknown> {
  return buildAccountCredentials({
    currentCredentials: input.accountDetail?.credentials,
    errorPolicyRules: input.errorPolicyRules,
    responseInspectionRules: input.responseInspectionRules,
    form: input.form
  })
}

export function normalizeAccountTags(value: AccountFormModel['tags']): string[] {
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

export function validateAccountTags(value: AccountFormModel['tags']): string | undefined {
  const normalized = normalizeAccountTags(value)
  if (normalized.length > 24) return '单个账户最多配置 24 个标签'
  if (normalized.some((item) => item.length > 40)) return '账户标签不能超过 40 个字符'
  return undefined
}


export function validateAccountModelMappings(
  value: AccountFormModel['modelMappings'],
  supportedModels: AccountSupportedModelInput[],
  supportedEndpointModes: AccountFormModel['supportedEndpointModes'],
  providerProfile?: AccountModelMappingProviderProfile,
  options: {
    /** 账户能力域：五域映射不做声明集目标族能力校验（结构校验保留）。 */
    capabilityDomain?: AccountCapabilityDomain
  } = {}
): string | undefined {
  const seenSources = new Set<string>()
  const normalizedSupportedModels = normalizeSupportedModelInputs(supportedModels)
  const supportedNames = new Set(normalizedSupportedModels.map((item) => item.model))
  for (const item of value ?? []) {
    const sourceModel = item.sourceModel.trim()
    const targetSupportedModel = item.targetSupportedModel.trim()
    if (!sourceModel && !targetSupportedModel) {
      continue
    }
    const rowValidation = validateAccountModelMappingRow({ ...item, sourceModel, targetSupportedModel })
    if (rowValidation) return rowValidation
    // 目录只是建议：左侧允许目录外名字；右侧必须引用本账户最终支持项名字
    // （含同次 payload 尚未落库的项，§11.6）。
    if (!supportedNames.has(targetSupportedModel)) {
      return `模型映射的上游支持项必须从账户支持模型中选择：${targetSupportedModel}`
    }
    const overlapValidation = accountModelMappingOverlapsSupportItems(item, normalizedSupportedModels)
    if (overlapValidation) return overlapValidation
    const protocolValidation = accountModelMappingProtocolValidationMessage({
      sourceEndpointFamily: item.sourceEndpointFamily,
      upstreamEndpointFamily: item.targetEndpointFamily,
      enabled: item.enabled,
      context: { providerProfile, supportedEndpointModes, capabilityDomain: options.capabilityDomain }
    })
    if (protocolValidation) return protocolValidation
    const sourceKey = `${item.sourceEndpointFamily}\n${item.sourceMatchMode}\n${sourceModel}`
    if (seenSources.has(sourceKey)) {
      return `下游模型 ${sourceModel} / ${accountModelMappingEndpointFamilyText(item.sourceEndpointFamily)} 已重复配置映射`
    }
    seenSources.add(sourceKey)
  }
  return undefined
}

