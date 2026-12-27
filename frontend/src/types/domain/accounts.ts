import type { AccountGroupBindStatus, AccountProtocolFamily, AccountStatus, AccountTrafficMigrationSourceStatus, AuthorizationStatus, GroupType, ProviderCode, ResourceAccessType } from './base'
import type { AuthorizationSourceSummary } from './authorizations'
import type { AccountUsageSummary } from './usage-stats'
import type { AccountCapabilityDomain } from '@/views/accounts/accountCapabilityDomains'
import type { AccountErrorHandlingRulePayload, AccountErrorPolicyRuleOverridePayload } from '@/views/accounts/accountErrorPolicyTypes'
import type { AccountResponseInspectionRulePayload } from '@/views/accounts/accountResponseInspectionPolicyTypes'

export type AccountClientCompatibility = 'openai_standard' | 'codex_responses' | 'anthropic_native' | 'claude_code'
export type AccountGptServiceTierOverride = string
export type AccountGptReasoningEffortOverride = string
export type AccountSupportedEndpointMode =
  | 'images_json'
  | 'chat_json'
  | 'chat_sse'
  | 'responses_json'
  | 'responses_sse'
  | 'messages_json'
  | 'messages_sse'
  | 'message_token_counting'
  | 'generate_content_json'
  | 'generate_content_sse'
  | 'count_tokens'
  | 'embed_content'
  | 'embeddings_json'
  | 'rerank_json'
  | 'interactions_json'
  | 'interactions_sse'
  | 'audio_speech'
  | 'audio_transcription_json'
  | 'video_create'
  | 'video_get'
  | 'video_content'
  | 'video_cancel'
  | 'audio_job_create'
  | 'audio_job_get'
  | 'audio_job_content'
  | 'audio_job_cancel'
  | 'realtime_session'
export type AccountHealthCheckEndpointMode = Extract<
  AccountSupportedEndpointMode,
  | 'images_json'
  | 'chat_json'
  | 'chat_sse'
  | 'responses_json'
  | 'responses_sse'
  | 'messages_json'
  | 'messages_sse'
  | 'generate_content_json'
  | 'generate_content_sse'
  | 'interactions_json'
  | 'interactions_sse'
  | 'message_token_counting'
  | 'count_tokens'
  | 'embed_content'
  | 'audio_speech'
  | 'audio_transcription_json'
  | 'video_create'
  | 'video_get'
  | 'video_content'
  | 'video_cancel'
  | 'audio_job_create'
  | 'audio_job_get'
  | 'audio_job_content'
  | 'audio_job_cancel'
  | 'realtime_session'
  // 2026-11-20 向量/重排协议补齐批：只作持久化诊断形态（无自动探针）。
  | 'embeddings_json'
  | 'rerank_json'
>
export interface AccountCredentials {
  api_key?: string
  /** 旧版凭据副本中的 Base URL；v3 账户连接 Base URL 由账户顶层 baseUrl 承载。 */
  base_url?: string
  /** 旧版凭据副本中的端点形态；端点形态已由 registry 自动派生，仅为兼容读取保留。 */
  supported_endpoint_modes?: AccountSupportedEndpointMode[]
  service_tier_override?: Exclude<AccountGptServiceTierOverride, ''>
  reasoning_effort_override?: Exclude<AccountGptReasoningEffortOverride, ''>
  response_inspection_rules?: unknown[]
  quota_recovery_policy?: Record<string, unknown>
  [key: string]: unknown
}

export interface ResourcePermissions {
  canUse: boolean
  canEdit: boolean
  canDelete: boolean
  canAuthorize: boolean
  canViewCredentials: boolean
  canManageAccounts?: boolean
  canBindToApiKey?: boolean
  canLock?: boolean
}


export type AccountRuntimeAvailabilityStatus = 'normal' | 'degraded' | 'local_suppressed' | 'half_open' | 'precheck_pending' | 'precheck_failed'

export interface AccountRuntimeAvailability {
  status: AccountRuntimeAvailabilityStatus
  reason?: string
  since?: string
}

export type AccountEffectiveAvailabilityStatus =
  | 'available'
  | 'permission_denied'
  | 'authorization_expired'
  | 'authorization_paused'
  | 'authorization_unavailable'
  | 'source_deleted'
  | 'source_expired'
  | 'source_pending_test'
  | 'source_disabled'
  | 'source_error'
  | 'source_rate_limited'
  | 'source_temporary_unavailable'
  | 'source_quality_isolated'
  | 'source_cooldown'
  | 'source_unschedulable'
  | 'instance_expired'
  | 'instance_pending_test'
  | 'instance_disabled'
  | 'instance_error'
  | 'instance_rate_limited'
  | 'instance_temporary_unavailable'
  | 'instance_quality_isolated'
  | 'instance_cooldown'
  | 'instance_unschedulable'
  | 'binding_missing'
  | 'runtime_degraded'
  | 'runtime_local_suppressed'
  | 'runtime_half_open'
  | 'runtime_precheck_pending'
  | 'runtime_precheck_failed'
  /** 时间计划闸门（时间计划闸门设计 §5.4）：status='active' 且 gate=0，仅暂停调度，不是停用。 */
  | 'schedule_out_of_window'

export type AccountEffectiveAvailabilityBlockerScope =
  | 'permission'
  | 'authorization'
  | 'source_account'
  | 'account'
  | 'authorized_instance'
  | 'binding'
  | 'runtime'
  /** 时间计划闸门：当前不在允许时段内。 */
  | 'schedule'

export interface AccountEffectiveAvailability {
  available: boolean
  status: AccountEffectiveAvailabilityStatus
  label: string
  color: string
  blockerScope?: AccountEffectiveAvailabilityBlockerScope
  reason?: string
  retryAt?: string
}

export interface AccountProbeObservation {
  observationId: string
  attemptedAt: string
  result: 'success' | 'failed'
  httpStatus?: number
  errorCode?: string
  reason?: string
  traceId?: string
}

export interface AccountProbeSummary {
  kind: 'health_check' | 'activation_check' | 'cooldown_retest' | 'runtime_probe' | 'api_key_retest' | 'source_account_probe'
  lastObservation?: AccountProbeObservation
  schedule: {
    state: 'scheduled' | 'due_waiting' | 'running' | 'none'
    nextAttemptAt?: string
  }
}

export interface AccountAvailabilityPresentation {
  status: string
  label: string
  reason?: string
  action?: string
  statusBoundary?: {
    at: string
    kind: 'policy_ttl_expiry' | 'quota_reset' | 'cooldown_expiry' | 'account_expired' | 'authorization_expired' | 'source_expired' | 'schedule_window_open'
  }
  probe?: AccountProbeSummary
}

export type AccountAvailabilityScheduleMode = 'allow_windows'
export type AccountAvailabilityScheduleExceptionAction = 'allow' | 'deny'

export interface AccountAvailabilityScheduleWindow {
  daysOfWeek: number[]
  start: string
  end: string
}

export type AccountAvailabilityScheduleException =
  | {
    date: string
    action: 'allow'
    windows: Array<Pick<AccountAvailabilityScheduleWindow, 'start' | 'end'>>
  }
  | {
    date: string
    action: 'deny'
    windows?: never
  }

export interface AccountAvailabilitySchedule {
  enabled: boolean
  timezone: string
  mode: AccountAvailabilityScheduleMode
  windows: AccountAvailabilityScheduleWindow[]
  dateRange?: {
    startDate?: string
    endDate?: string
  }
  exceptions?: AccountAvailabilityScheduleException[]
}

export interface GroupAccountStats {
  total: number
  available: number
  active: number
  disabled: number
  error: number
  rateLimited: number
  currentConcurrency?: number
  concurrencyLimit: number
  todayUsage?: AccountUsageSummary
  usage: AccountUsageSummary
}

/** 账户支持项匹配模式（自定义模型与模型映射设计 §5.2）：exact 字面相等，prefix 末尾单星前缀。 */
export type AccountSupportedMatchMode = 'exact' | 'prefix'

/** 账户支持项（管理 API / 批量 / 克隆 / 导入导出统一对象数组，§11.5）。 */
export interface AccountSupportedModelInput {
  /** 上游原名；prefix 模式携带末尾单星（如 `wan3.0-*`）。 */
  model: string
  matchMode: AccountSupportedMatchMode
}

export interface AccountModelMapping {
  sourceModel: string
  /** 客户端模型匹配模式，由 sourceModel 末尾单星推导（§6.3）。 */
  sourceMatchMode: AccountSupportedMatchMode
  // 五域映射族（自定义模型与模型映射设计 §6.2）：video_generation / tts /
  // images / embeddings / rerank 同族模型名改写，与后端
  // accountSourceEndpointFamilies 同枚举。
  sourceEndpointFamily: 'chat_completions' | 'responses' | 'messages' | 'generate_content' | 'stream_generate_content' | 'video_generation' | 'tts' | 'images' | 'embeddings' | 'rerank'
  /** 目标支持项名字（本账户支持项，prefix 目标携带末尾单星）；服务端解析为 target_supported_model_id。 */
  targetSupportedModel: string
  // 上游枚举与后端 accountUpstreamEndpointFamilies 同集（stream_generate_content
  // 仅作 source，五域上游面恒为对应域的 OpenAI 形态端点）。
  targetEndpointFamily: 'chat_completions' | 'responses' | 'messages' | 'generate_content' | 'video_generation' | 'tts' | 'images' | 'embeddings' | 'rerank'
  enabled: boolean
}

export interface AccountTagSummary {
  id: string
  name: string
  accountCount?: number
  createdAt?: string
  updatedAt?: string
}

export type AccountBalanceBuiltinAdapter = 'sub2api' | 'newapi' | 'openai_billing' | 'litellm' | 'user_balance'
export type AccountBalanceAdapter = 'builtin' | 'custom'
export type AccountBalanceStatus = 'pending' | 'refreshing' | 'fresh' | 'unlimited' | 'unsupported' | 'failed'
export type AccountBalanceScope = 'key' | 'account' | 'unknown'

export interface AccountBalanceQueryConfig {
  adapter: AccountBalanceAdapter
  intervalMinutes: number
  preferredBuiltinAdapter?: AccountBalanceBuiltinAdapter
  custom?: {
    path: string
    remainingPointer?: string
    totalPointer?: string
    usedPointer?: string
    divisor?: string
  }
}

export interface AccountBalanceSnapshot {
  status: AccountBalanceStatus
  /** 生成该余额快照的账户配置版本。 */
  configRevision?: number
  remainingUsd?: string
  rawUnit?: 'usd' | 'cny' | 'quota'
  errorMessage?: string
  lastAttemptAt?: string
  lastSuccessAt?: string
  consecutiveTransientFailures?: number
  lastTransientErrorMessage?: string
  lastTransientFailureAt?: string
  /** 归属口径（多 key 退役设计 §5.8）：单 key 化后恒 'account'，仅为后端契约镜像保留。 */
  scope?: AccountBalanceScope
}

export interface AccountTagsUpdateResult {
  id: string
  tags: Array<Pick<AccountTagSummary, 'id' | 'name'>>
}

export interface AccountUsageListSummary {
  requestCount: number
  totalTokens: number
  totalCost: number
  inputTokens?: number
  cacheReadTokens?: number
  /** 后端注入的今日缓存读占比（cache_read ÷ input 分数）；null 表示无有效数据 */
  cacheReadRate?: number | null
}

export interface AccountSummary {
  id: string
  configRevision?: number
  systemAccountId?: string
  systemAccountName?: string
  /** 连接驱动身份（模型系列筛选与 vendor_code 退役设计 §4.1）：值域 = 厂商 code + generic，供内部派生；供应商维度不再暴露。 */
  driverCode: ProviderCode
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  /** 协议族单选（列表/详情只读展示；缺省时前端可按档案身份从连接器投影反查）。 */
  protocolFamily?: AccountProtocolFamily
  /** 账户协议（chat_completions/responses/messages/generate_content；九值恒回显，五域为域名）：身份协议文案唯一来源。 */
  protocolFace?: string
  /** 支持协议集合（2026-12-02 多协议读面）：chat 域按固定顺序派生；五域为 [域名]。 */
  protocols?: string[]
  /** 测试协议（= protocol_face）：决定健康检查/探针/手动测试的协议身份。 */
  testProtocol?: string
  /** 能力域（草稿测试摘要等内存投影携带；缺省视作对话域）。 */
  capabilityDomain?: AccountCapabilityDomain
  name: string
  notes?: string
  status: AccountStatus
  credentials: AccountCredentials
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.1）：0 表示不限制；授权实例继承来源账户值。 */
  rpmLimit: number
  /** 本分钟已派发次数（授权实例按来源账户读）；读失败降级 0。 */
  rpmCurrent?: number
  /** RPM 窗口结束时刻（RFC3339，可空）。 */
  rpmResetAt?: string
  currentConcurrency: number
  runtimeAvailability?: AccountRuntimeAvailability
  circuitSummary?: {
    status: 'normal' | 'verifying' | 'avoided' | 'recovering'
    reason?: 'connect_failed' | 'timeout_before_complete' | 'read_interrupted' | 'incomplete_response' | 'explicit_policy'
    since?: string
    nextCheckAt?: string
  }
  effectiveAvailability?: AccountEffectiveAvailability
  availabilityPresentation?: AccountAvailabilityPresentation
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  clientCompatibility: AccountClientCompatibility
  supportedModels?: string[]
  modelMappings?: AccountModelMapping[]
  tags?: AccountTagSummary[]
  healthCheckModel: string
  healthCheckEndpointMode: AccountHealthCheckEndpointMode
  /** 遗留命名（代理池设计 §8.5）：池不可用/待分配标志，语义明确为池；无绑定账户不适用。 */
  proxyProfileUnavailable?: boolean
  /** 遗留命名（代理池设计 §8.5）：池级错误原因（含池名）；无绑定账户不适用。 */
  proxyProfileErrorMessage?: string
  // 代理池绑定展示字段（代理池设计 §8.5）：账户只绑代理池，无绑定为 null；
  // proxyMember* 是当前租约成员；proxyPoolAssignableMemberCount 驱动待分配/待切换/无可用成员三态。
  proxyTargetType?: 'pool' | null
  proxyPoolId?: string
  proxyPoolName?: string
  proxyPoolEnabled?: boolean
  proxyMemberProfileId?: string
  proxyMemberProfileName?: string
  proxyMemberProfileType?: 'http' | 'https' | 'socks5' | 'socks5h'
  proxyMemberProfileEnabled?: boolean
  proxyPoolAssignableMemberCount?: number
  schedulable: boolean
  availabilitySchedule?: AccountAvailabilitySchedule
  accountExpiresAt?: string
  cooldownUntil?: string
  lastErrorCode?: string
  lastErrorMessage?: string
  lastErrorTraceId?: string
  cooldownRetestFailureCount?: number
  cooldownRetestObservationStartedAt?: string
  cooldownRetestLastAt?: string
  cooldownRetestLastStatusCode?: number
  temporaryUnavailableContinuousProbeEnabled?: boolean
  /** 后台自动探测总开关（总开关设计 §2）：授权实例行回显来源账户值，只读；缺省视作开启。 */
  backgroundProbeEnabled?: boolean
  lastHealthCheckAt?: string
  nextHealthCheckAt?: string
  lastHealthSuccessAt?: string
  lastHealthCheckErrorCode?: string
  lastHealthCheckErrorMessage?: string
  lastHealthCheckTraceId?: string
  streamFailureCount?: number
  streamFailureWindowStartedAt?: string
  balanceQueryEnabled?: boolean
  balanceQueryConfig?: AccountBalanceQueryConfig
  balanceQueryNextRefreshAt?: string
  balanceSnapshot?: AccountBalanceSnapshot
  lastUsedAt?: string
  todayUsage: AccountUsageSummary
  usage: AccountUsageSummary
  accessType?: ResourceAccessType
  accountAuthorizationId?: string
  authorizationInstanceSourceAccountId?: string
  authorizationInstanceSourceAccountStatus?: AccountStatus
  authorizationInstanceSourceAccountSchedulable?: boolean
  authorizationInstanceSourceAccountExpiresAt?: string
  authorizationInstanceSourceAccountCooldownUntil?: string
  authorizationInstanceSourceAccountLastErrorCode?: string
  authorizationInstanceSourceAccountLastErrorMessage?: string
  boundGroupId?: string
  boundGroupName?: string
  groupBindStatus?: AccountGroupBindStatus
  bindingSystemAccountId?: string
  ownerSystemAccountId?: string
  ownerSystemAccountName?: string
  authorizationStatus?: AuthorizationStatus
  authorizationExpiresAt?: string
  authorizationSources?: AuthorizationSourceSummary[]
  /** 运行态锁死状态只读投影（只读展示用，不作为配置提交）。 */
  lockState?: 'UNLOCKED' | 'LOCKED_IDLE' | 'ENGAGED' | 'DEAD_CONFIRMED'
  // List/options endpoints may return only the permissions relevant to that action.
  permissions?: Partial<ResourcePermissions>
  authorizationUsageAvailable?: boolean
  authorizationCount?: number
  authorizationTeamCount?: number
}

export interface AccountListItem {
  id: string
  /** 行类型（父子账户一期）：缺省/account = 普通账户，family = 父容器聚合行。 */
  rowType?: 'account' | 'family'
  /** 所属父容器 ID，成员页与本人平铺列表的子账户均返回。 */
  familyId?: string
  /** 子账户 Key 掩码预览（仅成员行）：首 8 位 + `...` + 末 8 位；子账户不展示内部名称。 */
  apiKeyPreview?: string
  /** 父容器成员数（仅 family 行，未删除子账户数）。 */
  memberCount?: number
  /** 当前可调度子账户数（仅 family 行）。 */
  availableCount?: number
  /** 子账户基础状态计数（仅 family 行）。 */
  statusCounts?: AccountFamilyStatusCounts
  /** 父容器族档位（仅 family 行）：越小越靠前；子账户 priority 只在族内排序。 */
  familyTier?: number
  /** 族级锁死（仅 family 行）：请求只在族内切换，不写子账户锁死。 */
  familyLockEnabled?: boolean
  configRevision?: number
  systemAccountId?: string
  systemAccountName?: string
  ownerSystemAccountId?: string
  ownerSystemAccountName?: string
  /** 连接驱动身份（模型系列筛选与 vendor_code 退役设计 §4.1）：值域 = 厂商 code + generic，供内部派生；供应商维度不再暴露。 */
  driverCode: ProviderCode
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  /** 协议族单选（列表/详情只读展示；缺省时前端可按档案身份从连接器投影反查）。 */
  protocolFamily?: AccountProtocolFamily
  /** 账户协议（chat_completions/responses/messages/generate_content；九值恒回显，五域为域名）：身份协议文案唯一来源。 */
  protocolFace?: string
  /** 支持协议集合（2026-12-02 多协议读面）。 */
  protocols?: string[]
  /** 测试协议（= protocol_face）。 */
  testProtocol?: string
  name: string
  notes?: string
  /** 账户能力域（M1 读通道回显）：六域菜单按域请求，响应域与请求一致；缺省视作对话域。 */
  capabilityDomain?: AccountCapabilityDomain
  status: AccountStatus
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.1）：0 表示不限制；授权实例继承来源账户值。 */
  rpmLimit: number
  /** 本分钟已派发次数（授权实例按来源账户读）；读失败降级 0。 */
  rpmCurrent?: number
  /** RPM 窗口结束时刻（RFC3339，可空）。 */
  rpmResetAt?: string
  currentConcurrency: number
  runtimeAvailability?: AccountRuntimeAvailability
  circuitSummary?: AccountSummary['circuitSummary']
  effectiveAvailability?: AccountEffectiveAvailability
  availabilityPresentation?: AccountAvailabilityPresentation
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  clientCompatibility: AccountClientCompatibility
  tags?: Array<Pick<AccountTagSummary, 'id' | 'name'>>
  healthCheckModel: string
  healthCheckEndpointMode: AccountHealthCheckEndpointMode
  // 服务端按有效连接声明形态派生的测试方式；旧后端/旧快照可能缺省，
  // 前端此时回退到按能力域与检查形态本地初判。
  testKind?: 'model' | 'connection'
  /** 遗留命名（代理池设计 §8.5）：池不可用/待分配标志，语义明确为池；无绑定账户不适用。 */
  proxyProfileUnavailable?: boolean
  /** 遗留命名（代理池设计 §8.5）：池级错误原因（含池名）；无绑定账户不适用。 */
  proxyProfileErrorMessage?: string
  // 代理池绑定展示字段（代理池设计 §8.5）：账户只绑代理池，无绑定为 null；
  // proxyMember* 是当前租约成员；proxyPoolAssignableMemberCount 驱动待分配/待切换/无可用成员三态。
  proxyTargetType?: 'pool' | null
  proxyPoolId?: string
  proxyPoolName?: string
  proxyPoolEnabled?: boolean
  proxyMemberProfileId?: string
  proxyMemberProfileName?: string
  proxyMemberProfileType?: 'http' | 'https' | 'socks5' | 'socks5h'
  proxyMemberProfileEnabled?: boolean
  proxyPoolAssignableMemberCount?: number
  schedulable: boolean
  /**
   * 时间计划闸门（时间计划闸门与账户状态解耦设计 §3.1）：null=未配置计划（恒开），
   * 1=当前在允许时段内，0=当前不在允许时段内（仅暂停调度，不改写 status）。
   */
  availabilityScheduleGate?: number | null
  availabilitySchedule?: AccountAvailabilitySchedule
  accountExpiresAt?: string
  cooldownUntil?: string
  lastErrorCode?: string
  lastErrorMessage?: string
  lastErrorTraceId?: string
  cooldownRetestFailureCount?: number
  cooldownRetestObservationStartedAt?: string
  cooldownRetestLastAt?: string
  cooldownRetestLastStatusCode?: number
  lastHealthCheckAt?: string
  nextHealthCheckAt?: string
  lastHealthSuccessAt?: string
  lastHealthCheckErrorCode?: string
  lastHealthCheckErrorMessage?: string
  lastHealthCheckTraceId?: string
  /** 当前支持模型的健康摘要（仅普通对话账户列表按权限返回）。 */
  modelHealthSummary?: AccountModelHealthSummaryCounts
  streamFailureCount?: number
  streamFailureWindowStartedAt?: string
  balanceQueryEnabled?: boolean
  balanceQueryNextRefreshAt?: string
  balanceSnapshot?: AccountBalanceSnapshot
  lastUsedAt?: string
  todayUsage: AccountUsageListSummary
  accessType?: ResourceAccessType
  accountAuthorizationId?: string
  authorizationInstanceSourceAccountId?: string
  authorizationInstanceSourceAccountStatus?: AccountStatus
  authorizationInstanceSourceAccountSchedulable?: boolean
  authorizationInstanceSourceAccountExpiresAt?: string
  authorizationInstanceSourceAccountCooldownUntil?: string
  authorizationInstanceSourceAccountLastErrorCode?: string
  authorizationInstanceSourceAccountLastErrorMessage?: string
  boundGroupId?: string
  boundGroupName?: string
  groupBindStatus?: AccountGroupBindStatus
  bindingSystemAccountId?: string
  authorizationStatus?: AuthorizationStatus
  authorizationExpiresAt?: string
  lockState?: 'UNLOCKED' | 'LOCKED_IDLE' | 'ENGAGED' | 'DEAD_CONFIRMED'
  lockDeathTimeoutSeconds?: number
  lockRetryIntervalSeconds?: number
  /** 后台自动探测总开关（总开关设计 §2）：授权实例行回显来源账户值，只读；缺省视作开启。 */
  backgroundProbeEnabled?: boolean
  /** 特供快速恢复（恢复道加速档）：行属性标记；列表投影恒输出（合成行可能缺省）。 */
  expeditedRecoveryEnabled?: boolean
  /** 归属系统账户特供名额超限展示位：归属超限时名下所有行（含未特供行）都为 true。 */
  expeditedOverLimit?: boolean
  permissions?: Partial<Pick<ResourcePermissions,
    | 'canUse'
    | 'canEdit'
    | 'canDelete'
    | 'canAuthorize'
    | 'canViewCredentials'
    | 'canLock'
  >>
}

export interface AccountEditBasicDetail {
  id: string
  configRevision: number
  /** 子账户 Key 掩码预览（首 8 位 + `...` + 末 8 位）；编辑标题用它替代内部名称。 */
  apiKeyPreview?: string
  systemAccountId?: string
  ownerSystemAccountId: string
  /** 连接驱动身份（vendor_code 退役 §4.1）：编辑表单回填档案身份的数据源。 */
  driverCode: ProviderCode
  providerProtocolProfileId: string
  /**
   * 健康检查连接 preset（后端读面 currentHealthCheckPreset 投影，omitempty）。
   * T102：详情 providerProtocolProfileId 由探针表反查派生，媒体四档 preset 不在
   * 表内返回空串——前端按本字段经 shared/providerProtocol 反查表补齐供应商身份。
   */
  connectionPresetCode?: string
  protocolCode: string
  protocolVersion: string
  /** 协议族单选（编辑表单回显；缺省时按 providerProtocolProfileId 从连接器投影反查）。 */
  protocolFamily?: AccountProtocolFamily
  /** 账户协议（= 测试协议）：编辑表单回显；旧字段保留兼容。 */
  protocolFace?: string
  /** 支持协议集合（2026-12-02 多协议读面）：编辑表单回显并允许整替换。 */
  protocols?: string[]
  /** 测试协议（= protocol_face）：必须属于支持协议集合。 */
  testProtocol?: string
  /** 账户唯一连接的 Base URL（顶层字段；旧详情可能只带 credentials.base_url）。 */
  baseUrl?: string
  name: string
  notes?: string
  credentials: AccountCredentials
  status: AccountStatus
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.3）：0 表示不限制。 */
  rpmLimit: number
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  clientCompatibility: AccountClientCompatibility
  supportedModels: AccountSupportedModelInput[]
  tags: Array<Pick<AccountTagSummary, 'id' | 'name'>>
  healthCheckModel: string
  healthCheckEndpointMode: AccountHealthCheckEndpointMode
  boundGroupId?: string
  boundGroupName?: string
}

export interface AccountAdvancedDetail {
  id: string
  configRevision: number
  accessType: 'owner' | 'authorized'
  credentials?: AccountCredentials
  modelMappings: AccountModelMapping[]
  /** 配置的代理池绑定（§8.3）：编辑表单回填配置绑定，proxyPoolName 用于标签注入。 */
  proxyPoolId?: string
  proxyPoolName?: string
  /** 池运行摘要（m11 详情）：有效成员两字段；池策略/成员数/可分配数用于展示。 */
  proxyPoolStrategy?: string
  proxyPoolMemberCount?: number
  proxyPoolAssignableMemberCount?: number
  proxyMemberProfileId?: string
  proxyMemberProfileName?: string
  availabilitySchedule?: AccountAvailabilitySchedule
  accountExpiresAt?: string
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关（总开关设计 §2）：授权实例返回来源账户值，只读。 */
  backgroundProbeEnabled: boolean
  balanceQueryEnabled: boolean
  balanceQueryConfig?: AccountBalanceQueryConfig
  /**
   * Effective rules are display-only metadata.  Account credentials remain the
   * sole source of editable account-local rules.
   */
  effectiveErrorHandlingRules?: AccountEffectiveErrorHandlingRule[]
  /** Effective non-secret quota policy, including inherited source policy for authorized accounts. */
  effectiveQuotaRecoveryPolicy?: Record<string, unknown>
  authorizationInstanceSourceAccountStatus?: AccountStatus
  authorizationInstanceSourceAccountSchedulable?: boolean
  lockState?: 'UNLOCKED' | 'LOCKED_IDLE' | 'ENGAGED' | 'DEAD_CONFIRMED'
  lockDeathTimeoutSeconds?: number
  lockRetryIntervalSeconds?: number
  /** 特供快速恢复：advanced 详情投影，与列表行同名字段恒输出。 */
  expeditedRecoveryEnabled: boolean
  expeditedOverLimit: boolean
}

export interface AccountEffectiveErrorHandlingRule {
  id: string
  source: 'system' | 'account'
  inherited: boolean
  editable: boolean
  enabled: boolean
  name: string
  priority: number
  status_codes?: number[]
  error_codes?: string[]
  error_types?: string[]
  keywords?: string[]
  action: 'retry_next' | 'rate_limited' | 'temp_unschedulable' | 'error_disabled'
  reset_strategy?: 'duration' | 'daily' | 'weekly'
  duration_hours?: number
  daily_reset_hour?: number
  weekly_reset_day?: number
  weekly_reset_hour?: number
  description?: string
}

export interface AccountCloneContext {
  id: string
  configRevision: number
  /** 连接驱动身份（vendor_code 退役 §4.1）：克隆来源回填档案身份的数据源。 */
  driverCode: ProviderCode
  providerProtocolProfileId: string
  protocolCode: string
  protocolVersion: string
  /** 协议族单选（克隆来源回显；缺省时按档案身份反查）。 */
  protocolFamily?: AccountProtocolFamily
  /** 来源账户协议：克隆继承；目标档案未声明该面时前端回落目标档案首个声明面。 */
  protocolFace?: string
  /** 来源账户支持协议集合（2026-12-02 多协议克隆）；缺省回落 [protocolFace]。 */
  protocols?: string[]
  /** 来源账户测试协议（= protocol_face）；缺省按 protocolFace 回填。 */
  testProtocol?: string
  /** 来源账户唯一连接的 Base URL（顶层字段）。 */
  baseUrl?: string
  name: string
  notes?: string
  status: AccountStatus
  credentialOptions: AccountCloneCredentialOptions
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §3 克隆）：克隆是配置复制，不复制运行态计数。 */
  rpmLimit: number
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  clientCompatibility: AccountClientCompatibility
  supportedModels: AccountSupportedModelInput[]
  tags: Array<Pick<AccountTagSummary, 'id' | 'name'>>
  healthCheckModel: string
  healthCheckEndpointMode: AccountHealthCheckEndpointMode
  /**
   * 健康检查连接 preset（DR-40）：后端 clone-context 回显，供前端在
   * providerProtocolProfileId 为空（媒体 preset 不在探针表）时反查供应商身份。
   */
  connectionPresetCode?: string
  boundGroupId?: string
  boundGroupName?: string
  modelMappings: AccountModelMapping[]
  /** 来源账户的代理池绑定（§8.4 克隆）：复制配置绑定，不复制租约；proxyPoolName 供前端展示池名。 */
  proxyPoolId?: string
  proxyPoolName?: string
  availabilitySchedule?: AccountAvailabilitySchedule
  accountExpiresAt?: string
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关（总开关设计 §8 克隆）：继承来源账户值。 */
  backgroundProbeEnabled: boolean
  balanceQueryEnabled: boolean
  balanceQueryConfig?: AccountBalanceQueryConfig
}

export interface AccountCloneCredentialOptions {
  base_url?: string
  supported_endpoint_modes?: AccountSupportedEndpointMode[]
  service_tier_override?: AccountGptServiceTierOverride
  reasoning_effort_override?: AccountGptReasoningEffortOverride
  error_handling_rules?: unknown[]
  response_inspection_rules?: unknown[]
  quota_recovery_policy?: Record<string, unknown>
}

export interface AccountMutationResult {
  id: string
  configRevision: number
  changedFields: string[]
  authorizationInstancesAffected?: boolean
}

export interface AuthorizedAccountDispatchMutationPatch {
  status?: AccountStatus
  schedulable?: boolean
  priority?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  failureStateCleared?: true
}

export interface AuthorizedAccountDispatchMutationResult extends AccountMutationResult {
  patch: AuthorizedAccountDispatchMutationPatch
}

export interface AccountCreateResult {
  id: string
  status: AccountStatus
}

export interface AccountBatchEditTarget {
  accountId: string
  configRevision: number
}

export type AccountBatchEditContextField =
  | 'supportedModels'
  | 'modelMappings'
  | 'supportedEndpointModes'

export interface AccountBatchEditContextItem {
  id: string
  configRevision: number
  /** 连接驱动身份（vendor_code 退役 §4.1）：批量编辑档案身份派生的数据源。 */
  driverCode: ProviderCode
  providerProtocolProfileId: string
  /** registry 连接 preset（协议单选后的档案身份）。 */
  connectionPresetCode?: string
  protocolCode: string
  protocolVersion: string
  /** 协议族单选（批量编辑上下文回显）。 */
  protocolFamily?: AccountProtocolFamily
  /** 账户唯一协议（来自列表行 protocolFace；模型与协议批量覆盖只对同协议账户开放）。 */
  protocolFace?: string
  /** 支持协议集合（来自列表行；检查协议未随支持协议覆盖时按各账户现有集合校验）。 */
  protocols?: string[]
  /** 后台自动探测开关现状（来自列表行；未覆盖探测开关时判定目标是否已处于手动模式）。 */
  backgroundProbeEnabled?: boolean
  supportedModels?: AccountSupportedModelInput[]
  modelMappings?: AccountModelMapping[]
  supportedEndpointModes?: AccountSupportedEndpointMode[]
}

export interface AccountBatchEditField<TValue> {
  enabled: boolean
  value: TValue
}

export interface AccountBatchEditUpdates {
  tags?: AccountBatchEditField<string[]>
  /** 代理池批量绑定（§8.4）：账户只支持绑定代理池；null 表示清空为直连。 */
  proxyPoolId?: AccountBatchEditField<string | null>
  concurrencyLimit?: AccountBatchEditField<number>
  rpmLimit?: AccountBatchEditField<number>
  priority?: AccountBatchEditField<number>
  superPriorityEnabled?: AccountBatchEditField<boolean>
  fallbackEnabled?: AccountBatchEditField<boolean>
  accountExpiresAt?: AccountBatchEditField<string | null>
  availabilitySchedule?: AccountBatchEditField<AccountAvailabilitySchedule | null>
  notes?: AccountBatchEditField<string>
  errorHandlingRules?: AccountBatchEditField<unknown[]>
  responseInspectionRules?: AccountBatchEditField<unknown[]>
  supportedModels?: AccountBatchEditField<AccountSupportedModelInput[]>
  healthCheckModel?: AccountBatchEditField<string>
  modelMappings?: AccountBatchEditField<AccountModelMapping[]>
  serviceTierOverride?: AccountBatchEditField<AccountGptServiceTierOverride | null>
  reasoningEffortOverride?: AccountBatchEditField<AccountGptReasoningEffortOverride | null>
  // ---- 扩展批量字段（AI 账户批量编辑设计 §6 白名单，2026-12 批）----
  /** 支持协议集合（chat 域整组覆盖；非空）。 */
  protocols?: AccountBatchEditField<string[]>
  /** 检查协议（chat 域；必须属于本次支持协议或各账户现有支持协议）。 */
  testProtocol?: AccountBatchEditField<string>
  /** 后台自动探测总开关（关闭臂按单账户语义做手动模式状态归一化与运行态清理）。 */
  backgroundProbeEnabled?: AccountBatchEditField<boolean>
  /** 持续恢复探活开关（temporary_unavailable 账户关闭时重置冷却重试观察窗口）。 */
  temporaryUnavailableContinuousProbeEnabled?: AccountBatchEditField<boolean>
  /** 账户锁死死期（30..3600 秒整数；与 lockRetryIntervalSeconds 同勾选一起提交）。 */
  lockDeathTimeoutSeconds?: AccountBatchEditField<number>
  /** 账户锁死重试间隔（5..30 秒整数）。 */
  lockRetryIntervalSeconds?: AccountBatchEditField<number>
  /** 系统错误规则覆盖（replace/delete）；必须与 errorHandlingRules 同批启用。 */
  errorHandlingRuleOverrides?: AccountBatchEditField<AccountErrorPolicyRuleOverridePayload[]>
  /** 上游余额查询开关（关闭时后端清空刷新时间）。 */
  balanceQueryEnabled?: AccountBatchEditField<boolean>
  /** 上游余额查询配置（形状同单账户 PATCH；只在 balanceQueryEnabled=true 时提交）。 */
  balanceQueryConfig?: AccountBatchEditField<Record<string, unknown>>
}

export interface AccountBatchEditRequest {
  targets: AccountBatchEditTarget[]
  updates: AccountBatchEditUpdates
}

export interface AccountBatchEditResult {
  changedFields: string[]
  items: Array<{
    id: string
    configRevision: number
    changedFields: string[]
    /** 逐账户跳过报告（T100）：批量改上游接口能力时多连接/无连接行账户跳过连接行写面（凭据域副本照常写），此处披露原因与动作；其余场景缺省。 */
    notice?: string
  }>
}

/** 批量创建响应（多 key 退役设计 §6）：整批成功返回 N 个账户摘要，无部分成功形态；201 信封 data 内键为 `accounts`。 */
export interface AccountBatchCreateResult {
  accounts: Array<{
    id: string
    name: string
  }>
  /** relationMode=family 时返回父容器摘要（父子账户设计 §5.1）。 */
  family?: {
    id: string
    name: string
    configRevision: number
    memberCount: number
  }
}

/** 父子账户一期：父行子账户基础状态计数。 */
export interface AccountFamilyStatusCounts {
  active: number
  scheduleOutOfWindow: number
  pendingTest: number
  disabled: number
  error: number
  temporaryUnavailable: number
}

/**
 * 父层共享配置（父子账户设计 §7.1）：父详情返回的 canonical `shared_config`，字段名与账户保存载荷的
 * 同名字段一致；父编辑保存时去掉连接身份后整包提交（§7.2），fan-out 到全部
 * 子账户。错误与响应规则在账户里序列化在 credentials 内，这里平铺成类型化
 * 字段——父层不使用 credentials 容器，任何情况下不携带 api_key。
 */
export interface AccountFamilySharedConfig extends AccountFamilySharedConfigPatch {
  /** 连接身份（只读）：前端据此解析协议候选与模型目录，不进 PATCH。 */
  providerCode: string
  protocolFamily: AccountProtocolFamily
  connectionPresetCode?: string
  /** 能力域（只读）：父编辑按域渲染共享字段，不进 PATCH。 */
  capabilityDomain?: AccountCapabilityDomain
  /**
   * 代理绑定名称投影（只读，T358）：账户只绑代理池；canonical 本体只保留
   * proxyPoolId，绑定指向已删除池时池名缺席。
   */
  proxyPoolName?: string
}

/**
 * 父编辑可改的共享字段；出现即整包覆盖（代理池、到期时间计划用 null 表示清除）。
 * 读取父详情时后端按 omitempty 省略空集合/空串/缺省 true 的探测开关，
 * 调用方须先经 `accountFamilySharedConfigWithDefaults` 补齐再迭代或比较。
 */
export interface AccountFamilySharedConfigPatch {
  protocols: string[]
  testProtocol: string
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel?: string
  proxyPoolId?: string | null
  tags: string[]
  availabilitySchedule?: AccountAvailabilitySchedule | null
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关；缺省按开启理解（与账户行口径一致）。 */
  backgroundProbeEnabled?: boolean
  /** 账号模型别名（父统一）：创建时复制给子账户，之后由父编辑维护。 */
  modelMappings: AccountModelMapping[]
  /** 上游请求覆盖（父统一；账户里序列化在 credentials 内，父层用类型化字段承载）。 */
  serviceTierOverride?: AccountGptServiceTierOverride
  reasoningEffortOverride?: AccountGptReasoningEffortOverride
  errorPolicyRules: AccountErrorHandlingRulePayload[]
  errorHandlingRuleOverrides?: AccountErrorPolicyRuleOverridePayload[]
  responseInspectionRules: AccountResponseInspectionRulePayload[]
}

/**
 * 父编辑上下文（设计 §7.1）：父字段 + 父表 canonical 共享配置 + 成员数。不返回成员行：
 * 子账户列表由子页面经成员接口读取（§6.2），行形状与主列表一致。
 */
export interface AccountFamilyDetail {
  id: string
  name: string
  baseUrl: string
  groupId?: string
  groupName?: string
  configRevision: number
  memberCount: number
  /** 连接身份（只读，父表顶层列）：与 shared 内同名只读键一致。 */
  providerCode?: string
  protocolFamily?: AccountProtocolFamily
  connectionPresetCode?: string
  capabilityDomain?: AccountCapabilityDomain
  /** 族级排序键：越小越靠前；子账户 priority 只在族内排序。 */
  familyTier: number
  /** 族级特权：作用于整族在父层级的调度分层，不改子账户自己的特权。 */
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  /** 族级锁死：请求只在族内子账户之间切换，不写子账户锁死。 */
  lockEnabled: boolean
  /** 到期是共享字段，位置保持在父字段（随 Base URL、分组一起读写）。 */
  accountExpiresAt?: string
  /** 父表 canonical 共享配置；父编辑据此回填表单。 */
  shared: AccountFamilySharedConfig
}

/** 父编辑提交（设计 §7.2）：只更新父层共享字段，子账户专属字段走独立账户编辑。 */
export interface AccountFamilyUpdatePayload {
  expectedConfigRevision: number
  name?: string
  baseUrl?: string
  groupId?: string
  accountExpiresAt?: string | null
  familyTier?: number
  /** 族级特权（父层级）：只作用于整族调度分层，不写子账户标记。 */
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  /** 族级锁死：只允许族内切换，不写子账户锁死。 */
  lockEnabled?: boolean
  /** 共享配置整包覆盖并 fan-out；不带表示保持。不得携带连接身份或 credentials。 */
  shared?: AccountFamilySharedConfigPatch
}

/** 父行批量编辑（设计 §10.4/§13.5）：只接受族级字段，shared 按字段合并到现有 canonical。 */
export interface AccountFamilyBatchUpdatePayload {
  targets: Array<{ familyId: string; configRevision?: number }>
  updates: {
    shared?: Partial<AccountFamilySharedConfigPatch>
    familyTier?: number
    superPriorityEnabled?: boolean
    fallbackEnabled?: boolean
    lockEnabled?: boolean
  }
}

export interface AccountFamilyBatchUpdateResult {
  items: Array<{ familyId: string; configRevision: number; changedFields: string[] }>
  skipped: Array<{ familyId: string; reason: string }>
}

/** 整族启停结果：按子账户汇总成功/跳过。 */
export interface AccountFamilyStatusResult {
  familyId: string
  status: 'active' | 'disabled'
  changedCount: number
  skippedCount: number
  configRevision: number
}

/** 整族迁出结果：可调度子账户逐个迁出，不可调度跳过计数。 */
export interface AccountFamilyTrafficMigrationResult {
  familyId: string
  migratedCount: number
  skippedCount: number
  configRevision: number
}

/** 显式整族删除结果。 */
export interface AccountFamilyDeleteResult {
  familyId: string
  deletedAccountIds: string[]
}

/** 成员新增（设计 §6.2）：只提交子账户专属字段，父层共享配置由服务端继承。 */
export interface AccountFamilyMemberAddPayload {
  apiKey: string
  priority?: number
  concurrencyLimit?: number
  rpmLimit?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  notes?: string
}

export interface AccountFamilyMemberAddResult {
  member: {
    id: string
    name: string
    status: AccountStatus
    configRevision: number
  }
  familyConfigRevision: number
}

/** 成员列表响应：行形状与主列表一致，带 familyId 与只读 Key 掩码。 */
export interface AccountFamilyMemberListResult {
  items: AccountListItem[]
  total: number
}

/** 父子模式创建关系（批量创建载荷扩展，设计 §5.1）。 */
export type AccountRelationMode = 'independent' | 'family'

export interface AccountListResult {
  items: AccountListItem[]
  generatedAt: string
  total: number
  hasMore?: boolean
  page: number
  pageSize: number
}

export type AccountOptionSummary = Pick<
  AccountSummary,
  | 'id'
  | 'systemAccountId'
  | 'systemAccountName'
  | 'ownerSystemAccountId'
  | 'ownerSystemAccountName'
  | 'driverCode'
  | 'providerProtocolProfileId'
  | 'protocolCode'
  | 'protocolVersion'
  | 'name'
  | 'status'
  | 'accessType'
  | 'accountAuthorizationId'
  | 'authorizationStatus'
  | 'authorizationExpiresAt'
  | 'accountExpiresAt'
  | 'permissions'
>

export interface AccountTestResult {
  accountId: string
  accountName: string
  providerCode: ProviderCode
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  protocolFamily?: AccountProtocolFamily
  traceId?: string
  success: boolean
  statusCode?: number
  errorCode?: string
  message: string
  model?: string
  upstreamModel?: string
  modelMappingApplied?: boolean
  modelMappingSource?: string
  sourceEndpointFamily?: AccountModelMapping['sourceEndpointFamily']
  upstreamEndpointFamily?: AccountModelMapping['targetEndpointFamily']
  requestUrl?: string
  requestBody?: unknown
  responseHeaders?: Record<string, string | string[]>
  responseBody?: unknown
  responseText?: string
  responseTruncated?: boolean
  outputText?: string
  modelsUrl?: string
  proxyUrl?: string
  tokenRefreshed?: boolean
  durationMs?: number
  firstTokenMs?: number
  accountStatusChanged?: boolean
  accountStatus?: AccountStatus
  accountFailureEligible?: boolean
  errorPolicyAction?: 'none' | 'retry_next' | 'cooldown' | 'disable'
  errorPolicyReason?: string
  testEndpointMode?: AccountSupportedEndpointMode
}

export type AccountModelHealthStatus = 'normal' | 'partial' | 'isolated' | 'unverified'
export type AccountModelHealthPathStatus = 'normal' | 'isolated' | 'unverified'

export interface AccountModelHealthSummaryCounts {
  total: number
  normal: number
  abnormal: number
  unverified: number
}

export interface AccountModelHealthPath {
  protocol: string
  mode: AccountSupportedEndpointMode
  upstreamModel?: string
  status: AccountModelHealthPathStatus
  lastCheckedAt?: string
  lastSuccessAt?: string
  recoveryStatus?: 'waiting' | 'verifying' | 'dormant' | 'disabled'
  retryEligibleAt?: string
  reasonCode?: string
  reason?: string
}

export interface AccountModelHealthItem {
  model: string
  status: AccountModelHealthStatus
  lastUsedAt?: string
  lastSuccessAt?: string
  paths: AccountModelHealthPath[]
}

export interface AccountModelHealthResponse {
  accountId: string
  configRevision: number
  exactOnly: boolean
  summary: AccountModelHealthSummaryCounts
  items: AccountModelHealthItem[]
  page: number
  pageSize: number
  hasMore: boolean
}

export interface AccountModelHealthParams {
  systemAccountId?: string
  viewScope?: 'admin' | 'self'
  keyword?: string
  status?: 'all' | 'normal' | 'abnormal' | 'unverified'
  page?: number
  pageSize?: number
}

export interface AccountModelHealthVerifyPayload {
  model: string
  protocol: string
  mode: AccountSupportedEndpointMode
  expectedConfigRevision?: number
}

export interface AccountTestHealth {
  model: string
  protocol: string
  mode: AccountSupportedEndpointMode
  outcome: 'success' | 'failure' | 'unknown'
  healthStatus: 'normal' | 'isolated' | 'unchanged'
  observedAt?: string
  error?: string
}

export type AccountTestTaskStatus = 'queued' | 'running' | 'success' | 'failed' | 'canceled'
export type AccountTestSessionStatus = 'running' | 'canceled' | 'expired' | 'completed'

export interface AccountTestSession {
  id: string
  status: AccountTestSessionStatus
  message?: string
  lastHeartbeatAt: string
  cancelRequestedAt?: string
  finishedAt?: string
  createdAt: string
  updatedAt: string
}

export interface AccountTestSessionDetail {
  session: AccountTestSession
  tasks: AccountTestTask[]
}

export interface AccountTestTask {
  id: string
  sessionId?: string
  accountId: string
  accountName: string
  providerCode: ProviderCode
  protocolCode?: string
  protocolVersion?: string
  protocolFamily?: AccountProtocolFamily
  status: AccountTestTaskStatus
  message?: string
  model?: string
  testEndpointMode?: AccountSupportedEndpointMode
  result?: AccountTestResult
  cancelRequested?: boolean
  createdAt: string
  queuedAt: string
  queuedDeadlineAt?: string
  startedAt?: string
  finishedAt?: string
  updatedAt: string
  purpose?: 'diagnostic' | 'health_verification'
  healthWriteback?: 'applied' | 'skipped_unknown' | 'skipped_stale' | 'skipped_canceled'
  health?: AccountTestHealth
}

export interface AccountTrafficMigrationResult {
  sourceAccount: AccountSummary
  targetAccount: AccountSummary
  migratedSessionCount: number
  sourceStatus: AccountTrafficMigrationSourceStatus
  sourceCooldownUntil?: string | null
}

export type AccountTrafficMigrationMode = 'inbound' | 'outbound'

export interface AccountTrafficInboundFailure {
  accountId: string
  name?: string
  message: string
}

export interface AccountTrafficInboundResult {
  targetAccount: AccountSummary
  sourceAccountCount: number
  migratedSessionCount: number
  failedSourceCount: number
  failures?: AccountTrafficInboundFailure[]
}

export interface AccountImportOptions {
  createMissingGroups?: boolean
  createMissingProxies?: boolean
  skipDuplicates?: boolean
}

export type AccountImportSourceMode = 'native' | 'sub2api' | 'newapi' | 'cpa' | 'oneapi'

export interface AccountImportSourceSummary {
  mode: AccountImportSourceMode
  records: number
  accepted: number
  skipped: number
  ignoredFields: number
  messages: string[]
}

export interface AccountImportSummary {
  accounts: {
    total: number
    create: number
    skip: number
    failed: number
  }
  /** v5 嵌套父子账户的父容器汇总；v4 导入包省略。 */
  families?: {
    total: number
    create: number
    skip: number
    failed: number
  }
  proxies: {
    total: number
    create: number
    reuse: number
    skip: number
    failed: number
  }
  groups: {
    create: number
    reuse: number
    failed: number
  }
}

export interface AccountImportItem {
  index: number
  ref?: string
  name?: string
  providerCode?: ProviderCode
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  protocolFamily?: AccountProtocolFamily
  /** 账户协议（v4 导入预览回显）：chat = 所选协议面，五域 = 域名。 */
  protocolFace?: string
  groupName?: string
  groupId?: string
  /** 旧协议代理引用回显（仅逐项失败的旧行会带；账户只支持 proxyPoolRef/proxyPoolId）。 */
  proxyRef?: string
  /** 代理池导入引用回显（代理池设计 §8.4 导入预览）。 */
  proxyPoolRef?: string
  action: 'create' | 'reuse' | 'skip' | 'failed'
  messages: string[]
  warnings: string[]
  accountId?: string
  /** v5 子账户条目所属父容器（执行成功后回填）；独立账户为空。 */
  familyId?: string
}

/** v5 嵌套导入预览的父容器条目；成员嵌套在 members[]，不进入顶层 accounts。 */
export interface AccountImportFamilyItem {
  index: number
  ref?: string
  name?: string
  baseUrl?: string
  groupId?: string
  groupName?: string
  familyTier?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  lockEnabled?: boolean
  accountExpiresAt?: string
  action: 'create' | 'reuse' | 'skip' | 'failed'
  messages: string[]
  warnings: string[]
  familyId?: string
  members: AccountImportItem[]
}

export interface AccountImportProxyItem {
  index: number
  ref?: string
  name?: string
  action: 'create' | 'reuse' | 'skip' | 'failed'
  messages: string[]
  warnings: string[]
}

/** 导入预览池引用行（§8.4/§9.4）：第一版只读引用不建池；缺失/停用池按条目失败提示。 */
export interface AccountImportPoolItem {
  index: number
  ref?: string
  name?: string
  action: 'create' | 'reuse' | 'skip' | 'failed'
  messages: string[]
  warnings: string[]
  proxyPoolId?: string
}

export interface AccountExportAccount {
  ref: string
  name: string
  providerCode: ProviderCode
  /** 协议族单选（v3 导出账户行）。 */
  protocolFamily: AccountProtocolFamily
  /** 账户协议（v4 导出账户行）：chat = 所选协议面，五域 = 域名。 */
  protocolFace: string
  /** 账户唯一连接的 Base URL（v3 导出账户行，替代旧 connections[]）。 */
  baseUrl: string
  status: 'active' | 'pending_test' | 'disabled'
  groupId?: string
  groupName?: string
  /** 代理池导出引用（"proxy-pool-<id>"）；账户只输出 proxyPoolRef，恒不输出直连 proxyRef。 */
  proxyPoolRef?: string
  concurrencyLimit?: number
  /** 每分钟请求上限：仅 >0 时导出（与 concurrencyLimit 同省略规则）；导入缺省落 0。 */
  rpmLimit?: number
  priority?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  supportedModels?: AccountSupportedModelInput[]
  modelMappings?: AccountModelMapping[]
  tags?: string[]
  accountExpiresAt?: string
  availabilitySchedule?: AccountAvailabilitySchedule
  credentials: AccountCredentials
  notes?: string
}

export interface AccountExportFamilyMember {
  ref: string
  name?: string
  status: 'active' | 'pending_test' | 'disabled'
  credentials: AccountCredentials
  priority?: number
  concurrencyLimit?: number
  rpmLimit?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  notes?: string
}

/** v5 families[] 父容器导出行：共享配置在 shared，成员在 members[]。 */
export interface AccountExportFamily {
  ref: string
  name: string
  baseUrl: string
  groupId?: string
  groupName?: string
  familyTier?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  lockEnabled?: boolean
  accountExpiresAt?: string
  shared: AccountFamilySharedConfig
  members: AccountExportFamilyMember[]
}

export interface AccountImportResult {
  type: 'juhe-ai-account-import'
  /** 导入协议版本：v4 为独立账户格式，v5 增加父子账户 families 嵌套；读取侧兼容更早的 API Key 行。 */
  version: number
  mode: 'preview' | 'import'
  canImport: boolean
  imported: boolean
  summary: AccountImportSummary
  accounts: AccountImportItem[]
  /** v5 嵌套父子账户预览：父容器条目，成员在 members[]；v4 包省略。 */
  families?: AccountImportFamilyItem[]
  proxies: AccountImportProxyItem[]
  /** 池引用预览行（§9.4）：服务端按需返回；缺失时不渲染该表（前端不本地推导）。 */
  pools?: AccountImportPoolItem[]
  messages: string[]
  source: AccountImportSourceSummary
}

export interface AccountExportDocument {
  type: 'juhe-ai-account-import'
  /** v4 为独立账户扁平导出；v5 增加 families[] 嵌套父子账户。 */
  version: 4 | 5
  proxyPools?: Array<Record<string, unknown>>
  accounts: AccountExportAccount[]
  /** v5：父容器与成员嵌套导出，成员不进入 accounts[]。 */
  families?: AccountExportFamily[]
}

export interface AccountExportResult {
  document: AccountExportDocument
  summary: {
    accounts: number
    /** v5 导出的父容器数；纯独立账户导出省略。 */
    families?: number
    proxies: number
    proxyPools?: number
    skippedAccounts: number
    /** 子账户或父行按 ID 直选时跳过的数量；纯独立账户导出省略。 */
    skippedFamilies?: number
    matchedAccounts?: number
    truncated?: boolean
  }
}

// 普通分组可选调度策略（普通分组可选调度策略设计 §2.2；单键化见
// API Key 单 IP 并发限制设计 §2.4）：非空对象只允许 defaultSoftConcurrency
// 一个键；NULL 等价于默认值 -1。旧 16 键高并发策略与单 IP 并发限制键均已退出
// 分组策略。单 IP 并发限制现由 API Key 的 clientIpConcurrencyLimit 承载。
export interface GroupSchedulingPolicy {
  /** 最大单账户排队阈值：-1 关闭（默认）；1..1000000 生效；0 不是合法值。 */
  defaultSoftConcurrency?: number
}

export type GroupKind = 'standard' | 'super'

export interface GroupSummary {
  id: string
  systemAccountId?: string
  systemAccountName?: string
  name: string
  // 分组供应商维度已退役：后端分组响应不再携带 providerCode。
  description?: string
  enabled: boolean
  isDefault: boolean
  groupType: GroupType
  /** 分组形态：普通分组直接拥有账号；超级分组只拥有成员关系（超级分组设计 §3.1）。 */
  groupKind?: GroupKind
  /** 可选调度策略：NULL/缺省 = 最大单账户排队阈值取默认 -1（普通分组可选调度策略设计 §2.2）。 */
  schedulingPolicy?: GroupSchedulingPolicy | null
  accountIds?: string[]
  accountStats: GroupAccountStats
  accessType?: ResourceAccessType
  ownerSystemAccountId?: string
  ownerSystemAccountName?: string
  authorizationStatus?: AuthorizationStatus
  authorizationExpiresAt?: string
  authorizationSources?: AuthorizationSourceSummary[]
  authorizationSourceSummary?: {
    activeSourceCount: number
    hasManual: boolean
    hasTeam: boolean
    teamNames: string[]
  }
  permissions?: Partial<ResourcePermissions>
  canEdit?: boolean
  canDelete?: boolean
}

export interface GroupListItem extends Omit<
  GroupSummary,
  'accountIds' | 'schedulingPolicy' | 'authorizationSources' | 'accountStats' | 'permissions'
> {
  updatedAt: string
  /** 列表项可选调度策略（普通分组可选调度策略设计 §2.3）：供类型列摘要直接使用，不再逐行拉 edit-basic。 */
  schedulingPolicy?: GroupSchedulingPolicy | null
  accountStats: Pick<
    GroupAccountStats,
    'total' | 'available' | 'active' | 'disabled' | 'error' | 'rateLimited' | 'concurrencyLimit'
  > & {
    currentConcurrency?: number
    todayUsage?: AccountUsageSummary
  }
  canEdit: boolean
  canDelete: boolean
}

// 编辑详情同 GroupSummary：后端分组响应不再携带 providerCode，前端类型不声明。
export type GroupEditDetail = Pick<
  GroupSummary,
  'name' | 'description' | 'enabled' | 'groupType' | 'groupKind' | 'schedulingPolicy'
> & { updatedAt: string }

export interface GroupMutationResult {
  id: string
  changedFields: string[]
  updatedAt: string
  /** PATCH changedFields 含 schedulingPolicy 时的最终策略回显（普通分组可选调度策略设计 §2.3）。 */
  schedulingPolicy?: GroupSchedulingPolicy | null
}

export interface SuperGroupMember {
  memberGroupId: string
  memberGroupName: string
  priority: number
  enabled: boolean
  groupEnabled: boolean
}

export interface SuperGroupMembersSummary {
  superGroupId: string
  groupKind: 'super'
  revision: string
  members: SuperGroupMember[]
}

export interface SuperGroupMemberInput {
  memberGroupId: string
  priority: number
  enabled: boolean
}

export interface GroupListResult {
  items: GroupListItem[]
  generatedAt: string
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

// GroupOptionSummary 的字段白名单对应 options 端点（契约矩阵「分组 options」）：
// 大部分键与分组列表共享，`groupAuthorizationId` 仅 options 附带（列表投影
// 不发送），故独立声明而非从 GroupSummary Pick。
export type GroupOptionSummary = Pick<GroupSummary, 'id' | 'name'> & Partial<Pick<
  GroupSummary,
  | 'systemAccountId'
  | 'systemAccountName'
  | 'ownerSystemAccountId'
  | 'ownerSystemAccountName'
  | 'enabled'
  | 'isDefault'
  | 'groupType'
  | 'groupKind'
  | 'schedulingPolicy'
  | 'accessType'
  | 'authorizationExpiresAt'
  | 'authorizationStatus'
  | 'permissions'
>> & {
  groupAuthorizationId?: string
}

export interface AccountGroupOptionSummary extends GroupOptionSummary {
  accountIds: string[]
}
