import type { AccountDraftTestAccountPayload } from '@/api/client'
import { groupLabelForId } from '@/shared/groupLabelCache'
import { isGptVendorCode, isOpenAIProtocolProfile } from '@/shared/providerProtocol'
import type {
  AccountEditBasicDetail,
  AccountListItem,
  AccountSummary,
  ProviderDefinition,
  ProviderProtocolProfileDefinition
} from '@/types/domain'
import type { AccountErrorPolicyRuleForm } from './accountErrorPolicyTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import type { AccountFormModel } from './accountFormTypes'
import { buildAccountSavePayload, resolveFormProviderProfile, validateAccountSaveForm } from './accountSavePayload'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { canCreateOAuthAccount } from './accountProviderCapabilities'
import { accountUsesConnectionTest } from './accountCapabilityDomains'
import { exactSupportedModelItems, exactSupportedModelNames } from './accountSupportedModels'

interface AccountDraftTestPayloadInput {
  accountDetail?: AccountEditBasicDetail | AccountSummary
  accounts: AccountListItem[]
  editingId?: string
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  form: AccountFormModel
  /** 映射客户端模型候选：跨供应商全量目录。 */
  mappingSourceModelOptions?: AccountModelSelectOption[]
  mappingUpstreamModelOptions?: AccountModelSelectOption[]
  providers?: ProviderDefinition[]
}

interface AccountDraftTestSummaryInput {
  accountDetail?: AccountEditBasicDetail | AccountSummary
  draftPayload: AccountDraftTestAccountPayload
  protocolProfile?: ProviderProtocolProfileDefinition
  scopeSystemAccountId?: string
}

export function validateAccountDraftTestForm(input: AccountDraftTestPayloadInput & { hasAuthSession: boolean }): string | undefined {
  if (!input.form.providerProtocolProfileId) return '当前供应商配置不完整，请刷新后重试'
  if (!input.editingId
    && input.form.type === 'oauth'
    && input.form.oauthMode === 'manual'
    && canCreateOAuthAccount(resolveFormProviderProfile(input.form, input.providers ?? []))) {
    return '手动授权创建需先保存账户，完成换取 Token 后再测试'
  }
  const validationMessage = validateAccountSaveForm(input)
  if (validationMessage) return validationMessage
  if (input.form.type === 'oauth' && !hasOAuthTestCredential(input)) {
    return '请填写 Access Token 或 Refresh Token 后再测试'
  }
  return undefined
}

export function buildAccountDraftTestPayload(input: AccountDraftTestPayloadInput): AccountDraftTestAccountPayload {
  const payload = buildAccountSavePayload(input)
  const connectionTest = accountUsesConnectionTest(input.form.capabilityDomain, input.form.supportedEndpointModes)
  if (!connectionTest && !payload.healthCheckModel) throw new Error('请先同步上游模型或选择检查模型后再测试')
  const credentials = accountDraftTestCredentials(payload.credentials, input.accountDetail)
  const connectionPresetCode = input.form.connectionPresetCode.trim() || undefined
  return {
    providerCode: payload.providerCode,
    // capabilityDomain 是草稿能力域通道（五域退役修订，设计 §3/§5）：后端
    // 草稿链按入参域走写面退役臂（凭据剥声明键、不播种默认集）并判定测试
    // 方式——缺失会被按 chat 缺省误播默认集，五域草稿恒 400；chat 域透传
    // 等值，行为不变。saved 草稿后端以账户行域覆写为权威。
    capabilityDomain: input.form.capabilityDomain,
    // providerProtocolProfileId 已停发且后端草稿链已拒绝该键（B4 两表退役批）：
    // 协议上下文按 vendor 语义推导；协议档案维度在前端仅经
    // buildAccountDraftTestSummary 的本地投影保留。
    // connectionPresetCode 是连接测试规格查找的唯一入参，必须随草稿透传：
    // 后端无法从 vendor 唯一反推 volcengine OpenSpeech / Ark 等共用 vendor
    // 的档案，缺失会让草稿连接测试直接报“没有可用请求形态”。
    ...(connectionPresetCode ? { connectionPresetCode } : {}),
    name: payload.name ?? input.accountDetail?.name ?? input.form.name.trim(),
    type: payload.type,
    credentials,
    concurrencyLimit: payload.concurrencyLimit,
    priority: payload.priority,
    // 草稿测试载荷与保存载荷同形（后端 test-dispatch 契约只收 {model,
    // matchMode} 对象数组，73b1cb8b1 起，字符串数组是退役形态、按 400 拒绝）：
    // 通配支持项不是可测试的具体模型，按 exact 支持项对象投影，检查模型必在
    // 其中有锚点。
    supportedModels: exactSupportedModelItems(payload.supportedModels),
    ...(payload.healthCheckModel ? { healthCheckModel: payload.healthCheckModel } : {}),
    ...(payload.healthCheckEndpointMode ? { healthCheckEndpointMode: payload.healthCheckEndpointMode } : {}),
    modelMappings: payload.modelMappings,
    proxyProfileId: payload.proxyProfileId,
    proxyPoolId: payload.proxyPoolId,
    groupId: payload.groupId ?? '',
    accountExpiresAt: payload.accountExpiresAt,
    availabilitySchedule: payload.availabilitySchedule as AccountDraftTestAccountPayload['availabilitySchedule'],
    notes: payload.notes
  }
}

export function buildAccountDraftTestSummary(input: AccountDraftTestSummaryInput): AccountSummary {
  const usage = emptyAccountUsageSummary()
  const ownerSystemAccountId = input.accountDetail?.ownerSystemAccountId ?? input.accountDetail?.systemAccountId ?? input.scopeSystemAccountId
  return {
    id: input.accountDetail?.id ?? `draft:${Date.now()}`,
    systemAccountId: ownerSystemAccountId,
    ownerSystemAccountId,
    providerCode: input.draftPayload.providerCode,
    providerProtocolProfileId: input.accountDetail?.providerProtocolProfileId ?? input.protocolProfile?.id ?? '',
    protocolCode: input.accountDetail?.protocolCode ?? input.protocolProfile?.protocolCode,
    protocolVersion: input.accountDetail?.protocolVersion ?? input.protocolProfile?.protocolVersion,
    name: input.draftPayload.name || input.accountDetail?.name || '未命名账户',
    notes: input.draftPayload.notes,
    type: input.draftPayload.type,
    credentials: input.draftPayload.credentials,
    status: 'active',
    concurrencyLimit: input.draftPayload.concurrencyLimit,
    // 草稿测试摘要不承载 RPM 配置（账户尚未落库），按 0（不限制）投影。
    rpmLimit: input.accountDetail?.rpmLimit ?? 0,
    currentConcurrency: 0,
    priority: input.draftPayload.priority,
    superPriorityEnabled: input.accountDetail?.superPriorityEnabled ?? false,
    fallbackEnabled: input.accountDetail?.fallbackEnabled ?? false,
    clientCompatibility: input.accountDetail?.clientCompatibility ?? draftAccountClientCompatibility(input),
    // 摘要的 supportedModels 是本地展示投影（string[]，AccountSummary 契约），
    // 载荷对象数组在此回退为 exact 名字清单。
    supportedModels: exactSupportedModelNames(input.draftPayload.supportedModels),
    // 连接测试草稿不携带检查模型/形态；摘要类型要求非空，仅作占位，
    // 测试弹窗按 testKind=connection 隐藏这两项，不参与请求。
    healthCheckModel: input.draftPayload.healthCheckModel ?? '',
    healthCheckEndpointMode: input.draftPayload.healthCheckEndpointMode ?? 'chat_json',
    modelMappings: input.draftPayload.modelMappings,
    proxyProfileId: input.draftPayload.proxyProfileId ?? undefined,
    proxyPoolId: input.draftPayload.proxyPoolId ?? undefined,
    schedulable: true,
    accountExpiresAt: input.draftPayload.accountExpiresAt ?? undefined,
    todayUsage: usage,
    usage,
    accessType: 'owner',
    boundGroupId: input.draftPayload.groupId,
    boundGroupName: input.accountDetail?.boundGroupName ?? groupLabelForId(input.draftPayload.groupId),
    groupBindStatus: 'bound',
    permissions: {
      canUse: true,
      canEdit: true,
      canDelete: true,
      canAuthorize: false,
      canViewCredentials: true,
      canManageAccounts: true,
      canBindToApiKey: true
    },
    effectiveAvailability: {
      available: true,
      status: 'available',
      label: '草稿测试',
      color: 'blue'
    }
  }
}

function draftAccountClientCompatibility(input: AccountDraftTestSummaryInput): AccountSummary['clientCompatibility'] {
  if (input.draftPayload.type === 'oauth'
    && isGptVendorCode(input.draftPayload.providerCode)
    && isOpenAIProtocolProfile(input.accountDetail ?? input.protocolProfile)) {
    return 'codex_responses'
  }
  return 'openai_standard'
}

function accountDraftTestCredentials(
  credentials: Record<string, unknown>,
  accountDetail?: AccountEditBasicDetail | AccountSummary
): Record<string, unknown> {
  if (!accountDetail) return credentials
  const output = { ...credentials }
  preserveCredentialText(output, accountDetail.credentials, 'base_url')
  if (accountDetail.type === 'api_key') {
    preserveCredentialText(output, accountDetail.credentials, 'api_key')
    return output
  }
  for (const key of accountDetail.type === 'google_oauth'
    ? ['access_token', 'refresh_token', 'expires_at', 'client_id', 'client_secret', 'quota_project_id']
    : [
    'access_token',
    'refresh_token',
    'expires_at',
    'client_id',
    'id_token',
    'email',
    'account_id',
    'chatgpt_user_id',
    'plan_type'
        ]) {
    preserveCredentialText(output, accountDetail.credentials, key)
  }
  return output
}

function hasOAuthTestCredential(input: AccountDraftTestPayloadInput): boolean {
  if (input.form.accessToken.trim() || input.form.refreshToken.trim()) return true
  const credentials = input.accountDetail?.credentials
  return hasCredentialText(credentials?.access_token) || hasCredentialText(credentials?.refresh_token)
}

function preserveCredentialText(output: Record<string, unknown>, source: Record<string, unknown>, key: string): void {
  if (hasCredentialText(output[key])) return
  const value = source[key]
  if (hasCredentialText(value)) {
    output[key] = value
  }
}

function hasCredentialText(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

function emptyAccountUsageSummary(): AccountSummary['usage'] {
  return {
    requestCount: 0,
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheReadCost: 0,
    cacheWriteTokens: 0,
    cacheWrite1hTokens: 0,
    cacheWriteCost: 0,
    thinkingTokens: 0,
    inputImageTokens: 0,
    outputImageTokens: 0,
    inputAudioTokens: 0,
    outputAudioTokens: 0,
    ttsInputChars: 0,
    audioInputSeconds: 0,
    outputVideoSeconds: 0,

    totalTokens: 0,
    totalCost: 0
  }
}
