import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import { accountUsesConnectionTest, capabilityDomainIsMedia, capabilityDomainSupportsDeclaration, defaultHealthCheckEndpointModeForCapabilityDomain } from './accountCapabilityDomains'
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
import { buildAccountCredentials, normalizedAccountApiKeys } from './accountCredentials'
import type { AccountFormModel } from './accountFormTypes'
import {
  buildAccountAvailabilitySchedulePayload,
  validateAccountAvailabilityScheduleForm,
  type AccountAvailabilitySchedulePayload
} from './accountAvailabilitySchedule'
import { validateOpenAICompatibleBaseUrl } from './accountBaseUrlValidation'
import { validateAccountEndpointModes } from './accountEndpointModes'
import { endpointModesForProfile, managedOAuthProviderKind, supportsOAuthAccountType } from './accountProviderCapabilities'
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
import { accountHealthCheckEndpointModeOptions } from './accountHealthCheckEndpointMode'
import { normalizeGrokSsoTokens } from './grokSsoTokens'

export const ACCOUNT_API_KEY_BATCH_CREATE_LIMIT = 10

export function validateAccountLockConfigForm(form: AccountFormModel): string | undefined {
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

// 连接集合载荷（设计 §8/§9.3）：创建时以账户当前表单的档案、Base URL 与
// 接口能力推导唯一连接行；PATCH 更新链在显式提供时整集合替换（T94：编辑链
// 与创建链同构携带，差量比较后仅在 Base URL/请求形态实际变化时进入请求）。
// 五域退役（AI账户上游接口能力设计 §3）：非对话域连接行不写
// account_endpoint_modes，载荷省略 endpointModes 键（chat 恒携带）。
export type AccountConnectionPayload = {
  connectionPresetCode: string
  baseUrl: string
  endpointModes?: AccountFormModel['supportedEndpointModes']
  enabled: boolean
}

export type AccountSavePayload = {
  providerCode: AccountFormModel['providerCode']
  name?: string
  type: AccountFormModel['type']
  credentials: Record<string, unknown>
  connections?: AccountConnectionPayload[]
  healthCheckConnectionPresetCode?: string
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.3）：0 = 不限制；授权实例载荷不得携带该键。 */
  rpmLimit: number
  priority: number
  status: AccountFormModel['status']
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel?: string
  /** 连接测试账户可省略：后端按域与连接派生；模型测试账户仍必填。 */
  healthCheckEndpointMode?: AccountFormModel['healthCheckEndpointMode']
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

// 过渡 DTO 收口（#B4 ⑫ + OAuth managed 创建收口）：providerProtocolProfileId
// 是 legacy profile 面入参残留，普通创建链与草稿测试链均已停发（创建链协议
// 身份由 connections 载荷推导，§1.1/§9.3；草稿链由 vendor 语义推导）；OAuth
// managed 创建载荷同样停发——oauthmgmt 创建链缺省时按 registry 由 provider
// 派生唯一合法档案身份（显式提交值仍保留等值校验）。仅模型目录同步载荷
// （AccountModelCatalogDiscoveryAccountPayload）和导入协议仍显式携带。
export type AccountUpdatePayload = Omit<AccountSavePayload, 'providerCode' | 'type' | 'status'> & {
  status?: AccountSavePayload['status']
}

export type AccountOAuthCreateCommonPayload = {
  capabilityDomain?: AccountCapabilityDomain
  name?: string
  groupId?: string
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.3）：0 = 不限制；授权实例载荷不得携带该键。 */
  rpmLimit: number
  priority: number
  status: AccountFormModel['status']
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel?: string
  /** 连接测试账户可省略：后端按域与连接派生；模型测试账户仍必填。 */
  healthCheckEndpointMode?: AccountFormModel['healthCheckEndpointMode']
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关（总开关设计 §2）：全部能力域统一适用。 */
  backgroundProbeEnabled?: boolean
  modelMappings: AccountFormModel['modelMappings']
  tags: string[]
  proxyProfileId?: string
  /** OAuth 建号池绑定（§8.3）：与 proxyProfileId 互斥；建号前临时分配成员，创建时固化租约。 */
  proxyPoolId?: string
  accountExpiresAt: string | null
  availabilitySchedule?: AccountAvailabilitySchedulePayload | null
  cloneSourceId?: string
  credentialsPatch?: {
    supported_endpoint_modes?: AccountFormModel['supportedEndpointModes']
    service_tier_override?: Exclude<AccountFormModel['serviceTierOverride'], ''>
    reasoning_effort_override?: Exclude<AccountFormModel['reasoningEffortOverride'], ''>
    error_handling_rules?: unknown
    error_handling_rule_overrides?: unknown
    response_inspection_rules?: unknown
    quota_recovery_policy?: unknown
  }
  notes?: string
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
  if (!form.providerProtocolProfileId) {
    return editingId
      ? '该账户的连接类型没有可用的协议档案，暂不支持表单编辑：请重建账户或联系管理员'
      : '当前供应商配置不完整，请刷新后重试'
  }
  if (!form.type) return '请先选择账户类型'
  // 手动模式二态状态门禁（总开关设计 §4）：后台探测关闭的账户不允许提交
  // 待检查等过程态。2026-11-21 起图像/音频/视频统一适用该开关，不再按域豁免。
  if (
    form.backgroundProbeEnabled === false
    && form.statusSelectionExplicit
    && form.status === 'pending_test'
  ) {
    return '手动模式不适用待检查状态：请选择可调度或停用'
  }
  if ((editingId || form.type === 'api_key') && !form.name.trim()) return '请填写账户名称'
  if (!form.groupId) return '请选择加入分组'
  const apiKeyCount = normalizedAccountApiKeys(form).length
  if (form.type === 'api_key' && apiKeyCount === 0) return '请填写 API Key'
  if (form.type === 'api_key' && apiKeyCount > ACCOUNT_API_KEY_BATCH_CREATE_LIMIT) return `单个账户最多配置 ${ACCOUNT_API_KEY_BATCH_CREATE_LIMIT} 个 API Key`
  if (form.type === 'api_key' && !form.baseUrl.trim()) return '请填写 Base URL'
  if (form.type === 'api_key') {
    const baseUrlValidation = validateOpenAICompatibleBaseUrl(form.baseUrl)
    if (baseUrlValidation) return baseUrlValidation
  }
  // 火山方舟音频域单值凭据（2026-10-17 TTS 迁移批定案）：speech_token 承载
  // X-Api-Key；speech_appid 已退役为可选遗留键，不再要求填写。
  if (form.capabilityDomain === 'audio'
    && isVolcengineProviderCode(form.providerCode)
    && !form.speechToken.trim()) {
    return '火山方舟音频账户必须填写语音应用 Access Token'
  }
  const formProviderProfile = resolveFormProviderProfile(form, input.providers ?? [])
  const managedOAuthProvider = managedOAuthProviderKind(formProviderProfile)
  if (!editingId && form.type === 'google_oauth') {
    if (!form.baseUrl.trim()) return '请填写 Base URL'
    if (form.oauthType === 'ai_studio'
      && form.oauthMode !== 'access_token'
      && (!form.googleClientId.trim() || !form.googleClientSecret.trim())) {
      return 'Gemini AI Studio OAuth 需要 Client ID 和 Client Secret'
    }
    if (form.oauthMode === 'access_token' && !form.accessToken.trim()) return '请填写 Google Access Token'
    if (form.oauthMode === 'access_token' && form.oauthType !== 'ai_studio' && !form.projectId.trim()) {
      return 'Gemini Code Assist / Google One 直接 Token 需要 GCP Project ID'
    }
  }
  if (!editingId && form.type === 'oauth' && !supportsOAuthAccountType(formProviderProfile)) return '当前供应商协议不支持创建 OAuth 账户'
  if (!editingId && form.type === 'oauth' && !form.baseUrl.trim()) return '请填写 Base URL'
  const managedOAuthCreation = !editingId
    && (form.type === 'oauth' || form.type === 'google_oauth')
    && Boolean(managedOAuthProvider)
    && form.oauthMode !== 'access_token'
  // 代理/代理池互斥（代理池设计 §8.3）：两者同时非空后端 400 proxy_target_conflict，
  // 前端在提交前拦截并给出可操作文案。
  if (form.proxyProfileId?.trim() && form.proxyPoolId?.trim()) {
    return '代理与代理池不能同时选择：请只保留一个绑定目标'
  }
  // 国外 OAuth 供应商（Grok/GPT/Anthropic/Gemini）的上游必须经代理可达：
  // 创建与 OAuth 授权录入（refresh/SSO 模式）强制绑定代理，与后端拦截一致；
  // 代理池与代理等价（§9.2：profile 或 pool 至少一个）。
  if (
    (managedOAuthCreation || form.oauthMode === 'refresh_token' || form.oauthMode === 'sso_cookie')
    && ['gpt', 'anthropic', 'gemini', 'xai'].includes(form.providerCode)
    && !form.proxyProfileId?.trim()
    && !form.proxyPoolId?.trim()
  ) {
    return '该供应商的 OAuth 账户必须绑定出海代理：请在下方“代理”中选择代理或代理池后再提交'
  }
  if (managedOAuthCreation && form.oauthMode === 'manual' && !input.hasAuthSession) return '请先生成授权链接'
  if (managedOAuthCreation && form.oauthMode === 'manual' && !form.callbackUrl.trim()) return '请粘贴回调 URL'
  if (managedOAuthCreation && form.oauthMode === 'refresh_token' && !form.refreshToken.trim()) return '请填写 Refresh Token'
  if (managedOAuthProvider === 'grok' && form.oauthMode === 'sso_cookie' && !normalizeGrokSsoTokens(form.ssoTokens).length) {
    return '请填写至少一个 Grok Web SSO key'
  }
  if (!managedOAuthCreation && !editingId && form.type === 'oauth' && !form.accessToken.trim()) {
    return form.providerCode === 'anthropic' ? '请填写 Claude Code OAuth Token' : '请填写 Access Token'
  }
  const supportedModels = normalizeSupportedModelInputs(form.supportedModels)
  // 托管 OAuth 授权形态（manual code / refresh_token / sso_cookie）创建时支持模型/
  // 检查模型允许留空：后端自动取模型目录最新的对话模型并默认检查模型（留空项由
  // 系统兜底，见 oauthmgmt CreateOAuthAccount）。access_token 直录走普通 create 端
  // 点（accounts/routes.go create → Store.Create），后端对空支持模型硬拒绝且无任何
  // 派生兜底，必须排除在放行之外、提交前由前端拦截。其余场景保持必填；媒体域无
  // 该兜底（D7：支持模型一律必选），gemini native google_oauth 媒体账户同样必选。
  const oauthDefaultsAllowed = !editingId
    && !capabilityDomainIsMedia(form.capabilityDomain)
    && (form.type === 'oauth' || form.type === 'google_oauth')
    && ['gpt', 'anthropic', 'gemini', 'xai'].includes(form.providerCode)
    && form.oauthMode !== 'access_token'
  const supportedModelValidation = validateSupportedModelInputs(supportedModels, { allowEmpty: oauthDefaultsAllowed })
  if (supportedModelValidation) return supportedModelValidation
  const connectionTest = accountUsesConnectionTest(form.capabilityDomain, form.supportedEndpointModes)
  const healthCheckModel = form.healthCheckModel.trim()
  // 检查模型必须是 exact 支持项（§5.3：prefix 通配不能充当锚点）。
  if (healthCheckModel && !exactSupportedModelNames(supportedModels).includes(healthCheckModel)) {
    return '检查模型必须从账户精确支持模型中选择'
  }
  if (!connectionTest) {
    if (!healthCheckModel && !oauthDefaultsAllowed) return '请选择检查模型'
    // 检查形态校验只对模型测试账户生效；连接测试账户的检查三件套由后端按连接
    // 与注册表规格派生，不再要求用户选择「测试协议」。
    if (
      form.healthCheckEndpointMode !== 'images_json'
      && !accountHealthCheckEndpointModeOptions(form.supportedEndpointModes).some((option) => option.value === form.healthCheckEndpointMode)
    ) {
      return '检查请求形态必须选择已启用的 JSON 或流式上游能力'
    }
  }
  // 服务等级 / 思考级别覆盖（2026-10-18 简化定案）：保存前不再做模型能力校验，
  // 值域由后端族集校验负责（单一真源 backend-go/shared/platform/requestoverride）。
  const tagValidation = validateAccountTags(form.tags)
  if (tagValidation) return tagValidation
  const scheduleValidation = validateAccountAvailabilityScheduleForm(form.availabilitySchedule)
  if (scheduleValidation) return scheduleValidation
  const balanceValidation = validateAccountBalanceForm(form)
  if (balanceValidation) return balanceValidation
  // 五域退役（AI账户上游接口能力设计 §3）：声明校验仅服务 chat 域账户；
  // 五域跳过「至少一项」等全部声明校验。
  if (capabilityDomainSupportsDeclaration(form.capabilityDomain)) {
    const endpointModeValidation = validateAccountEndpointModes({
      modes: form.supportedEndpointModes,
      type: form.type,
      profile: formProviderProfile.profile ?? formProviderProfile.provider,
      // 词表按账户能力域收敛（chat 域不含向量/重排 mode），
      // 与 allowedEndpointModesFor 的域×词表求交同一口径。
      allowedModes: endpointModesForProfile(formProviderProfile.profile ?? formProviderProfile.provider, form.type, form.capabilityDomain)
    })
    if (endpointModeValidation) return endpointModeValidation
  }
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
  const profile = provider?.protocolProfiles.find((item) => item.id === form.providerProtocolProfileId)
    ?? provider?.protocolProfiles.find((item) => item.id === provider.defaultProtocolProfileId)
    ?? provider?.protocolProfiles.find((item) => item.enabled)
    ?? provider?.protocolProfiles[0]
  return { provider, profile }
}

/**
 * 载荷出口的检查形态域契约（唯一出口，保存创建与草稿测试/目录发现共用）：
 * 非对话域恒回退域常量（image→images_json、video→video_create、audio→
 * audio_speech、embedding→embeddings_json、rerank→rerank_json）。表单可能
 * 携带 provider 语义残留（如 xAI→chat_sse，27 值白名单内仍「合法」），UI 层
 * 归位（useAccountEditForm 域切换侦听）之外这里兜底，防止残留值进载荷被后端
 * 按账户形态集拒绝（图像域 xAI 生图账户实测 400「请求形态 chat_sse 未启用」）。
 * chat 域维持 provider 语义（chat_sse/messages_sse/responses_sse 本就是对话
 * 形态集成员），原样透传。
 */
function payloadHealthCheckEndpointMode(form: AccountFormModel): AccountFormModel['healthCheckEndpointMode'] | undefined {
  if (!form.healthCheckEndpointMode) return undefined
  if (form.capabilityDomain && form.capabilityDomain !== 'chat') {
    return defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: form.capabilityDomain })
  }
  return form.healthCheckEndpointMode
}

export function buildAccountSavePayload(input: {
  accounts: AccountListItem[]
  accountDetail?: AccountEditBasicDetail | AccountSummary
  editingId?: string
  form: AccountFormModel
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
}): AccountSavePayload {
  const balancePayload = buildAccountBalancePayload(input.form)
  // 创建链按 §8 要求显式提交 connections 与健康检查连接 preset；连接 preset
  // 由 connector 投影随表单带入（registry 单一真源），前端不再按 profile id 反查。
  const connectionPresetCode = input.form.connectionPresetCode.trim() || undefined
  const connections: AccountConnectionPayload[] | undefined = connectionPresetCode && input.form.baseUrl.trim()
    ? [{
        connectionPresetCode,
        baseUrl: input.form.baseUrl.trim(),
        // 五域退役：非对话域连接行不写 account_endpoint_modes，载荷省略该键。
        ...(capabilityDomainSupportsDeclaration(input.form.capabilityDomain)
          ? { endpointModes: [...input.form.supportedEndpointModes] }
          : {}),
        enabled: true
      }]
    : undefined
  return {
    providerCode: input.form.providerCode,
    name: input.form.name.trim() || undefined,
    type: input.form.type,
    credentials: accountCredentials(input),
    ...(connections
      ? { connections, healthCheckConnectionPresetCode: connectionPresetCode }
      : {}),
    concurrencyLimit: input.form.concurrencyLimit,
    rpmLimit: input.form.rpmLimit,
    priority: input.form.priority,
    status: input.form.status,
    superPriorityEnabled: input.form.privilege === 'super_priority',
    fallbackEnabled: input.form.privilege === 'fallback',
    supportedModels: normalizeSupportedModelInputs(input.form.supportedModels),
    ...(input.form.healthCheckModel.trim() ? { healthCheckModel: input.form.healthCheckModel.trim() } : {}),
    ...(payloadHealthCheckEndpointMode(input.form)
      ? { healthCheckEndpointMode: payloadHealthCheckEndpointMode(input.form)! }
      : {}),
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
    credentials: payload.credentials,
    // T94：编辑链与创建链同构携带连接集合（差量比较后仅在 baseUrl/请求形态
    // 实际变化时进入 PATCH），否则网关拨号的 account_connections.base_url 只
    // 能在创建时写入，编辑 Base URL 永不生效。
    ...(payload.connections ? { connections: payload.connections } : {}),
    concurrencyLimit: payload.concurrencyLimit,
    rpmLimit: payload.rpmLimit,
    priority: payload.priority,
    ...(statusSelectionExplicit ? { status: payload.status } : {}),
    superPriorityEnabled: payload.superPriorityEnabled,
    fallbackEnabled: payload.fallbackEnabled,
    supportedModels: payload.supportedModels,
    ...(payload.healthCheckModel ? { healthCheckModel: payload.healthCheckModel } : {}),
    ...(payload.healthCheckConnectionPresetCode
      ? { healthCheckConnectionPresetCode: payload.healthCheckConnectionPresetCode }
      : {}),
    ...(payload.healthCheckEndpointMode ? { healthCheckEndpointMode: payload.healthCheckEndpointMode } : {}),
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

export function buildOAuthCreateCommonPayload(input: {
  accounts: AccountListItem[]
  cloningSourceId?: string
  editingId?: string
  form: AccountFormModel
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
}): AccountOAuthCreateCommonPayload {
  const credentials = accountCredentials(input)
  const payload: AccountOAuthCreateCommonPayload = {
    name: input.form.name.trim() || undefined,
    // OAuth managed 创建收口：停发 providerProtocolProfileId，后端按 registry
    // 由 provider 派生唯一合法档案身份（缺省派生 + 显式值等值校验）。
    // M2 能力域（D3）：OAuth 创建同样携带当前域（媒体域 gemini native google_oauth
    // 走此通道；chat 域显式携带 'chat'）。
    capabilityDomain: input.form.capabilityDomain,
    ...(input.cloningSourceId && !input.editingId ? { cloneSourceId: input.cloningSourceId } : {}),
    groupId: input.form.groupId,
    concurrencyLimit: input.form.concurrencyLimit,
    rpmLimit: input.form.rpmLimit,
    priority: input.form.priority,
    status: input.form.status,
    superPriorityEnabled: input.form.privilege === 'super_priority',
    fallbackEnabled: input.form.privilege === 'fallback',
    supportedModels: normalizeSupportedModelInputs(input.form.supportedModels),
    ...(input.form.healthCheckModel.trim() ? { healthCheckModel: input.form.healthCheckModel.trim() } : {}),
    ...(payloadHealthCheckEndpointMode(input.form)
      ? { healthCheckEndpointMode: payloadHealthCheckEndpointMode(input.form)! }
      : {}),
    temporaryUnavailableContinuousProbeEnabled: input.form.temporaryUnavailableContinuousProbeEnabled,
    // 后台自动探测总开关（总开关设计 §2）：OAuth 创建同样适用全部域。
    backgroundProbeEnabled: input.form.backgroundProbeEnabled,
    modelMappings: normalizeAccountModelMappings(input.form.modelMappings),
    tags: normalizeAccountTags(input.form.tags),
    proxyProfileId: input.form.proxyProfileId,
    proxyPoolId: input.form.proxyPoolId,
    accountExpiresAt: formatServerDateTimeInput(input.form.accountExpiresAt),
    availabilitySchedule: buildAccountAvailabilitySchedulePayload(input.form.availabilitySchedule),
    notes: input.form.notes || undefined
  }
  const credentialsPatch: NonNullable<AccountOAuthCreateCommonPayload['credentialsPatch']> = {}
  // 五域退役（AI账户上游接口能力设计 §3）：非对话域（gemini native google_oauth
  // 媒体域）OAuth 创建链不提交声明集 patch。
  if (capabilityDomainSupportsDeclaration(input.form.capabilityDomain) && Array.isArray(credentials.supported_endpoint_modes)) {
    credentialsPatch.supported_endpoint_modes = [...credentials.supported_endpoint_modes] as AccountFormModel['supportedEndpointModes']
  }
  if (typeof credentials.service_tier_override === 'string') {
    credentialsPatch.service_tier_override = credentials.service_tier_override as Exclude<AccountFormModel['serviceTierOverride'], ''>
  }
  if (typeof credentials.reasoning_effort_override === 'string') {
    credentialsPatch.reasoning_effort_override = credentials.reasoning_effort_override as Exclude<AccountFormModel['reasoningEffortOverride'], ''>
  }
  if (Object.prototype.hasOwnProperty.call(credentials, 'error_handling_rules')) {
    credentialsPatch.error_handling_rules = credentials.error_handling_rules
  }
  if (Object.prototype.hasOwnProperty.call(credentials, 'error_handling_rule_overrides')) {
    credentialsPatch.error_handling_rule_overrides = credentials.error_handling_rule_overrides
  }
  if (Object.prototype.hasOwnProperty.call(credentials, 'response_inspection_rules')) {
    credentialsPatch.response_inspection_rules = credentials.response_inspection_rules
  }
  if (Object.prototype.hasOwnProperty.call(credentials, 'quota_recovery_policy')) {
    credentialsPatch.quota_recovery_policy = credentials.quota_recovery_policy
  }
  if (Object.keys(credentialsPatch).length) {
    payload.credentialsPatch = credentialsPatch
  }
  return payload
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

function normalizeAccountTags(value: AccountFormModel['tags']): string[] {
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

function validateAccountTags(value: AccountFormModel['tags']): string | undefined {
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

