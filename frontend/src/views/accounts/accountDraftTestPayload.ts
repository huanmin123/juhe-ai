import type { AccountDraftTestAccountPayload } from '@/api/client'
import { groupLabelForId } from '@/shared/groupLabelCache'
import { chatTestMock } from './accountChatDraftTest'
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
import { buildAccountSavePayload, validateAccountSaveForm } from './accountSavePayload'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { accountUsesConnectionTest } from './accountCapabilityDomains'
import { normalizeAccountProtocolFaces } from './accountProtocolFaces'
import { exactSupportedModelNames, normalizeSupportedModelInputs } from './accountSupportedModels'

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
  /** 草稿表单当前协议（chat 域非空）：摘要按表单面投影展示，与草稿载荷 protocolFace 同源。 */
  protocolFace?: string
  scopeSystemAccountId?: string
}

export function validateAccountDraftTestForm(input: AccountDraftTestPayloadInput & { hasAuthSession: boolean }): string | undefined {
  if (!input.form.providerProtocolProfileId) return '当前供应商配置不完整，请刷新后重试'
  // 本机 Mock 的百模型样例仅用于预览单次测试。真实草稿和保存仍按账户上限校验。
  const preview = chatTestMock && input.form.capabilityDomain === 'chat'
  return validateAccountSaveForm(input, preview ? { maxModels: 100 } : undefined)
}

export function buildAccountDraftTestPayload(input: AccountDraftTestPayloadInput): AccountDraftTestAccountPayload {
  const payload = buildAccountSavePayload(input)
  const connectionTest = accountUsesConnectionTest(input.form.capabilityDomain, input.form.supportedEndpointModes)
  if (!connectionTest && !payload.healthCheckModel) throw new Error('请先同步上游模型或选择检查模型后再测试')
  const credentials = accountDraftTestCredentials(payload.credentials, input.accountDetail)
  const connectionPresetCode = input.form.connectionPresetCode.trim() || undefined
  const isChatDomain = input.form.capabilityDomain === 'chat'
  const chatProtocols = isChatDomain
    ? (payload.protocols?.length ? payload.protocols : normalizeAccountProtocolFaces(input.form.protocols))
    : undefined
  const chatTestProtocol = isChatDomain
    ? ((payload.testProtocol ?? input.form.testProtocol).trim().toLowerCase() || undefined)
    : undefined
  const chatProtocolFamily = isChatDomain
    ? (payload.protocolFamily ?? input.form.protocolFamily)
    : undefined
  return {
    // 管理面通用中转账户创建载荷省略 providerCode（后端缺省 generic）；
    // 草稿测试链仍要求显式供应商，回落到表单身份（generic）。
    providerCode: payload.providerCode ?? input.form.providerCode,
    // 唯一连接地址：草稿测试与保存同源，缺失会让自定义中转地址打到 preset
    // 默认域名（后端连接解析以本字段为权威）。
    baseUrl: payload.baseUrl,
    // capabilityDomain 是草稿能力域通道（五域退役修订，AI账户上游接口能力设计
    // §3/§5）：后端草稿链按入参域走写面退役臂（凭据剥声明键、不播种默认集）并判定
    // 测试方式——缺失会被按 chat 缺省误播默认集，五域草稿恒 400；chat 域透传等值，
    // 行为不变。saved 草稿后端以账户行域覆写为权威。
    capabilityDomain: input.form.capabilityDomain,
    // chat 域多协议草稿透传 protocols / testProtocol / protocolFamily；非 chat 域不提交。
    ...(chatProtocols?.length ? { protocols: chatProtocols } : {}),
    ...(chatTestProtocol ? { testProtocol: chatTestProtocol } : {}),
    ...(chatProtocolFamily ? { protocolFamily: chatProtocolFamily } : {}),
    // protocolFace 保持兼容镜像：chat 域跟随 testProtocol（回退表单 protocolFace），
    // 非 chat 域按表单域落值而不回退 chat 声明面，避免五域草稿被 400「协议无效」拒绝。
    protocolFace: isChatDomain
      ? (chatTestProtocol || payload.protocolFace || input.form.protocolFace)
      : input.form.capabilityDomain,
    // providerProtocolProfileId 已停发且后端草稿链已拒绝该键（B4 两表退役批）：
    // 协议上下文按 vendor 语义推导；协议档案维度在前端仅经
    // buildAccountDraftTestSummary 的本地投影保留。
    // connectionPresetCode 是连接测试规格查找的唯一入参，必须随草稿透传：
    // 后端无法从 vendor 唯一反推 volcengine OpenSpeech / Ark 等共用 vendor
    // 的档案，缺失会让草稿连接测试直接报“没有可用请求形态”。
    ...(connectionPresetCode ? { connectionPresetCode } : {}),
    name: payload.name ?? input.accountDetail?.name ?? input.form.name.trim(),
    // 草稿测试 wire 契约仍以 type 标记账户形态（已保存账户均 API Key）；
    // 这是测试信封兼容字段，不是账户配置维度，保存载荷不再携带。
    type: 'api_key',
    credentials,
    concurrencyLimit: payload.concurrencyLimit,
    priority: payload.priority,
    // 草稿测试载荷携带表单完整支持项（exact + prefix）：后端草稿链用完整列表
    // 校验映射目标（prefix 目标必须可引用），人工测试候选只取其中的具体 exact
    // 项（prefix 是匹配模式不是可测模型，由后端过滤）。
    supportedModels: normalizeSupportedModelInputs(payload.supportedModels),
    ...(payload.healthCheckModel ? { healthCheckModel: payload.healthCheckModel } : {}),
    // 检查请求形态不再由用户选择；草稿测试仍按后端草稿契约透传派生值，
    // 已保存账户 PATCH 不再携带该键。
    ...(input.form.healthCheckEndpointMode ? { healthCheckEndpointMode: input.form.healthCheckEndpointMode } : {}),
    modelMappings: payload.modelMappings,
    // 草稿输入池-only（代理池设计 §8.3/§9.2）：只提交裸 proxyPoolId，不再提交已退役的
    // 直接代理入参；草稿有效成员由后端执行快照返回。未绑定池不携带该键。
    ...(payload.proxyPoolId !== undefined ? { proxyPoolId: payload.proxyPoolId } : {}),
    groupId: payload.groupId ?? '',
    accountExpiresAt: payload.accountExpiresAt,
    availabilitySchedule: payload.availabilitySchedule as AccountDraftTestAccountPayload['availabilitySchedule'],
    notes: payload.notes
  }
}

export function buildAccountDraftTestSummary(input: AccountDraftTestSummaryInput): AccountSummary {
  const usage = emptyAccountUsageSummary()
  const ownerSystemAccountId = input.accountDetail?.ownerSystemAccountId ?? input.accountDetail?.systemAccountId ?? input.scopeSystemAccountId
  const testProtocol = input.draftPayload.testProtocol || input.protocolFace || undefined
  return {
    id: input.accountDetail?.id ?? `draft:${Date.now()}`,
    systemAccountId: ownerSystemAccountId,
    ownerSystemAccountId,
    driverCode: input.draftPayload.providerCode,
    // 表单当前选中的协议档案是最新协议族（如 generic 编辑态跨族切换协议），必须优先于滞后的 accountDetail。
    providerProtocolProfileId: input.protocolProfile?.id ?? input.accountDetail?.providerProtocolProfileId ?? '',
    protocolCode: input.protocolProfile?.protocolCode ?? input.accountDetail?.protocolCode,
    protocolVersion: input.protocolProfile?.protocolVersion ?? input.accountDetail?.protocolVersion,
    protocolFamily: input.protocolProfile?.protocolFamily ?? input.draftPayload.protocolFamily ?? input.accountDetail?.protocolFamily,
    // 协议面身份文案来源：草稿摘要按表单协议投影（与草稿载荷 testProtocol/protocolFace 同源），
    // 测试弹窗/移动卡片据此显示协议全名。
    protocolFace: testProtocol ?? '',
    ...(input.draftPayload.protocols ? { protocols: [...input.draftPayload.protocols] } : {}),
    ...(testProtocol ? { testProtocol } : {}),
    capabilityDomain: input.draftPayload.capabilityDomain,
    name: input.draftPayload.name || input.accountDetail?.name || '未命名账户',
    notes: input.draftPayload.notes,
    credentials: input.draftPayload.credentials,
    status: 'active',
    concurrencyLimit: input.draftPayload.concurrencyLimit,
    // 草稿测试摘要不承载 RPM 配置（账户尚未落库），按 0（不限制）投影。
    rpmLimit: input.accountDetail?.rpmLimit ?? 0,
    currentConcurrency: 0,
    priority: input.draftPayload.priority,
    superPriorityEnabled: input.accountDetail?.superPriorityEnabled ?? false,
    fallbackEnabled: input.accountDetail?.fallbackEnabled ?? false,
    clientCompatibility: input.accountDetail?.clientCompatibility ?? 'openai_standard',
    // 摘要的 supportedModels 是本地展示投影（string[]，AccountSummary 契约），
    // 载荷对象数组在此回退为 exact 名字清单。
    supportedModels: exactSupportedModelNames(input.draftPayload.supportedModels),
    // 连接测试草稿不携带检查模型/形态；摘要类型要求非空，仅作占位，
    // 测试弹窗按 testKind=connection 隐藏这两项，不参与请求。
    healthCheckModel: input.draftPayload.healthCheckModel ?? '',
    healthCheckEndpointMode: input.draftPayload.healthCheckEndpointMode ?? 'chat_json',
    modelMappings: input.draftPayload.modelMappings,
    proxyTargetType: input.draftPayload.proxyPoolId ? 'pool' : null,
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

function accountDraftTestCredentials(
  credentials: Record<string, unknown>,
  accountDetail?: AccountEditBasicDetail | AccountSummary
): Record<string, unknown> {
  if (!accountDetail) return credentials
  // 账户多 key 退役（设计 §4）：凭据仅保留唯一 api_key 的脱敏回传兜底。
  const output = { ...credentials }
  preserveCredentialText(output, accountDetail.credentials, 'api_key')
  return output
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
