import type {
  AnnouncementLevel,
  AnnouncementStatus,
  AccountModelMapping,
  AccountProtocolFamily,
  AccountSupportedEndpointMode,
  AuditOutcome,
  AuditTrafficSource,
  AuthorizationResourceType,
  ClientIpStatsSortField,
  ClientIpStatus,
  ExternalIntegrationSourceStatus,
  ModelCheckProgressEvent,
  ModelCheckRunDetail,
  ModelCheckRunListParams,
  MediaJobKind,
  MediaJobStatus,
  PublicApiLogResultFilter,
  ResponseInspectionPolicyAction,
  ResponseInspectionPolicyMatch,
  ResponseInspectionPolicyProtocolCode,
  ResponseInspectionPolicyScopeType,
  UsageRecordTrafficSource
} from '@/types/domain'
import type { AccountCapabilityDomain } from '@/views/accounts/accountCapabilityDomains'

export interface ListParams {
  systemAccountId?: string
  viewScope?: 'admin' | 'self'
}

export interface GroupListParams extends ListParams {
  page?: number
  pageSize?: number
}

export interface GroupOptionParams extends ListParams {
  ids?: string[]
  keyword?: string
  groupKind?: 'standard' | 'super'
  limit?: number
  manageableOnly?: boolean
  preferDefault?: boolean
  purpose?: 'select' | 'account'
}

export interface TeamListParams extends ListParams {
  page?: number
  pageSize?: number
  keyword?: string
}

export interface ProxyListParams extends ListParams {
  page?: number
  pageSize?: number
  keyword?: string
}

export interface ProxyOptionParams {
  keyword?: string
  limit?: number
  selectedIds?: string[]
  /** 账户下拉（§8.2）：缺省 profile 保持既有调用方行为；pool 项仅在显式请求时返回。 */
  kinds?: Array<'profile' | 'pool'>
  /** 与 selectedIds 分开：只匹配代理池，均最多 20 个。 */
  selectedPoolIds?: string[]
}

export interface ProxyPoolListParams {
  page?: number
  pageSize?: number
  keyword?: string
}

export interface ProxyPoolMemberOptionsParams {
  keyword?: string
  limit?: number
  selectedIds?: string[]
}

export interface ProxyPoolMemberPayload {
  proxyProfileId: string
  weight: number
  /** 写侧键为 enabled（§8.1 严格白名单 {proxyProfileId, weight?, enabled?}）；读侧成员行才是 memberEnabled。 */
  enabled: boolean
}

export interface ProxyPoolCreatePayload {
  name: string
  description?: string
  strategy: 'round_robin' | 'weighted'
  enabled: boolean
  members: ProxyPoolMemberPayload[]
}

export interface ProxyPoolPatchPayload {
  name?: string
  /** members 出现即完整替换成员集合（§8.1）；CAS 版本必带。 */
  members?: ProxyPoolMemberPayload[]
  description?: string | null
  strategy?: 'round_robin' | 'weighted'
  enabled?: boolean
  expectedUpdatedAt: string
}

export interface SystemAccountOptionsParams {
  ids?: string[]
  keyword?: string
  limit?: number
}

export interface SystemAccountListParams {
  page?: number
  pageSize?: number
  keyword?: string
}

export interface RequestControlOptions {
  signal?: AbortSignal
}

export interface UsageOverviewParams extends ListParams {
  startDate?: string
  endDate?: string
}

export interface AccountUsageStatsParams extends ListParams {
  page?: number
  pageSize?: number
  keyword?: string
  startDate?: string
  endDate?: string
  schedulable?: 'all' | 'enabled' | 'disabled' | 'cooling'
  accountIds?: string[]
}

export interface AiPerformanceParams extends ListParams {
  startDate?: string
  endDate?: string
  // 读通道：按能力域过滤 AI 性能 base/series（六域 chat/embedding/rerank/video/audio/image；缺省=不过滤，前端 'all' 哨兵不下发）。
  domain?: AccountCapabilityDomain
}

export interface AiPerformanceSeriesParams extends AiPerformanceParams {
  accountIds: string[]
}

export interface AiHealthParams extends ListParams {
  hours?: number
  keyword?: string
  page?: number
  pageSize?: number
  // 读通道：按能力域过滤健康列表（缺省=不过滤，前端 'all' 哨兵不下发）。
  domain?: AccountCapabilityDomain
}

export interface AiHealthHourDetailParams extends ListParams {
  accountId: string
  statHour: string
}

export interface AiPerformanceAccountOptionsParams extends ListParams {
  keyword?: string
  accountIds?: string[]
  limit?: number
  // 读通道：按能力域过滤账户候选（缺省=不过滤，前端 'all' 哨兵不下发）。
  domain?: AccountCapabilityDomain
}

export type SortDirection = 'asc' | 'desc'
// providerCode 排序键随供应商维度退役（模型系列筛选与 vendor_code 退役设计 §4.1）。
export type AccountListSortField = 'priority' | 'superPriority' | 'fallback' | 'name' | 'systemAccount' | 'concurrency' | 'status' | 'accountExpiresAt' | 'lastUsedAt'

export interface AccountListSortParam {
  field: AccountListSortField
  order: SortDirection
}

export interface AccountListParams extends ListParams {
  ids?: string[]
  sorts?: AccountListSortParam[]
  page?: number
  pageSize?: number
  keyword?: string
  /** 模型系列筛选（模型系列筛选设计 §3.1）：空 / 缺省 = 不过滤；值为厂商 code 或自由前缀，服务端按支持模型前缀匹配。 */
  modelPrefix?: string
  groupId?: string
  tagIds?: string[]
  status?: string | string[]
  /** 2026-11-07 裁决：enabled 包含时段外（gate=0），out_of_window 值已退役。 */
  schedulable?: 'all' | 'enabled' | 'disabled' | 'cooling'
  // M1 读通道：按能力域过滤列表/导出（六域 chat/embedding/rerank/video/audio/image；all=不过滤，前端六域菜单恒传具体域）。
  domain?: AccountCapabilityDomain
}

export type AccountExportFilters = Omit<AccountListParams, 'systemAccountId' | 'page' | 'pageSize'>
export type AccountExportPayload =
  | { accountIds?: string[]; familyIds?: string[] }
  | { filters: AccountExportFilters }

export interface AccountOptionParams extends ListParams {
  ids?: string[]
  page?: number
  limit?: number
  keyword?: string
  /** 模型系列筛选（模型系列筛选设计 §3.1）：空 / 缺省 = 不过滤；语义同 AccountListParams.modelPrefix。 */
  modelPrefix?: string
  groupId?: string
  tagIds?: string[]
  status?: string | string[]
  /** options API 只接受 all/enabled/disabled/cooling；out_of_window 于 2026-11-07 退役。 */
  schedulable?: 'all' | 'enabled' | 'disabled' | 'cooling'
}

export interface AccountUsageStatsOptionParams extends ListParams {
  keyword?: string
  limit?: number
  selectedIds?: string[]
}

export interface AccountTestOptionsParams extends ListParams {
  keyword?: string
  limit?: number
  selectedIds?: string[]
}

export interface AccountTestPayload {
  model?: string
  testEndpointMode?: AccountSupportedEndpointMode
  prompt?: string
  testSessionId?: string
  account?: AccountDraftTestAccountPayload
}

export interface AccountDraftTestAccountPayload {
  providerCode: string
  /** 账户唯一连接地址；与保存载荷同源，缺省由后端回退 preset 默认值。 */
  baseUrl?: string
  /** 草稿能力域（五域退役修订，AI账户上游接口能力设计 §3/§5）：后端草稿链按入参域走退役臂并判定测试方式；chat 域行为不变。 */
  capabilityDomain?: AccountCapabilityDomain
  /** 连接测试规格查找所用连接 preset；连接测试草稿必填，模型测试草稿可省略。 */
  connectionPresetCode?: string
  /** 支持协议集合（chat 域多协议草稿）；非 chat 域省略。 */
  protocols?: string[]
  /** 测试协议（chat 域多协议草稿，必须 ∈ protocols）；非 chat 域省略。 */
  testProtocol?: string
  /** 协议族（openai/anthropic/gemini/media）；chat 域草稿透传当前所选协议族。 */
  protocolFamily?: AccountProtocolFamily
  /** 账户唯一的协议（一个账户恰好一个协议）：草稿测试按所选协议解析连接与 mode 集，与保存后实际派发形态一致；非 chat 域 = 域名。 */
  protocolFace?: string
  name: string
  type: string
  credentials: Record<string, unknown>
  concurrencyLimit: number
  priority: number
  /** 支持项对象数组（后端 test-dispatch 契约只收 {model, matchMode}；字符串数组已退役按 400 拒绝）。 */
  supportedModels: import('@/types/domain').AccountSupportedModelInput[]
  /** 连接测试草稿可省略；模型测试草稿必填。 */
  healthCheckModel?: string
  /** 连接测试草稿可省略；模型测试草稿必填。 */
  healthCheckEndpointMode?: import('@/types/domain').AccountHealthCheckEndpointMode
  modelMappings: AccountModelMapping[]
  proxyProfileId?: string | null
  proxyPoolId?: string | null
  groupId: string
  accountExpiresAt?: string | null
  availabilitySchedule?: Record<string, unknown> | null
  notes?: string
}

export interface AccountModelCatalogDiscoveryAccountPayload {
  providerCode: string
  /** 账户唯一连接地址；与保存载荷同源，缺省由后端回退 preset 默认值。 */
  baseUrl?: string
  /** 连接 preset（revision 38 过渡入参收口）：协议上下文按 registry 唯一推导；缺省由后端按 vendor 默认回落（volcengine 等共用 vendor 档案需显式提交）。 */
  connectionPresetCode?: string
  /** 草稿能力域：通用中转账户的目录同步按域过滤全局目录；缺省后端按 chat 处理。 */
  capabilityDomain?: AccountCapabilityDomain
  type: string
  credentials: Record<string, unknown>
  name?: string
  groupId?: string
  proxyProfileId?: string | null
  supportedModels?: string[]
  healthCheckModel?: string
  healthCheckEndpointMode?: import('@/types/domain').AccountHealthCheckEndpointMode
}

export interface AccountDraftTestPayload {
  account: AccountDraftTestAccountPayload
  model?: string
  testEndpointMode?: AccountSupportedEndpointMode
  prompt?: string
  testSessionId?: string
}

export interface AccountTestDraftOptionsPayload {
  account: AccountDraftTestAccountPayload
  keyword?: string
  limit?: number
  selectedIds?: string[]
}

export interface AccountBalanceDraftTestPayload {
  account: AccountDraftTestAccountPayload
  balanceQueryConfig: Record<string, unknown>
}

export interface ApiKeyListParams extends ListParams {
  page?: number
  pageSize?: number
  keyword?: string
  /** out_of_window 服务端虚拟筛选值于 2026-11-07 退役：启用筛选天然包含时段外（gate=0），服务端已按不过滤归一。 */
  status?: 'active' | 'disabled' | 'all'
  routeStrategyId?: string
}

export interface UsageRecordListParams extends ListParams {
  page?: number
  pageSize?: number
  traceId?: string
  accountKeyword?: string
  clientIp?: string
  result?: 'success' | 'failed' | 'all'
  statusCode?: number
  groupId?: string
  model?: string
  trafficSource?: UsageRecordTrafficSource
  startDate?: string
  endDate?: string
  sortBy?: 'createdAt'
  sortOrder?: SortDirection
}

/** 媒体任务列表查询参数；键名与后端 `/media-jobs` 查询串契约一致（limit/offset + snake_case 过滤键）。 */
export interface MediaJobListParams {
  limit?: number
  offset?: number
  status?: MediaJobStatus
  kind?: MediaJobKind
  api_key_id?: string
  account_id?: string
  /** 管理面专属：按任务归属 API Key 的属主用户过滤；my 端点不接受该参数（归属恒钉死调用者）。 */
  system_account_id?: string
}

export interface AuditLogListParams extends ListParams {
  page?: number
  pageSize?: number
  traceId?: string
  sessionId?: string
  sessionClientType?: string
  outcome?: AuditOutcome | 'all'
  statusCode?: number
  path?: string
  model?: string
  clientIp?: string
  apiKeyId?: string
  groupId?: string
  accountId?: string
  errorGroupId?: string
  trafficSource?: AuditTrafficSource
}

export interface AuditLogHotSearchParams {
  keywords?: string
  limit?: number
  startAt?: string
  endAt?: string
}

export interface PublicApiLogListParams {
  page?: number
  pageSize?: number
  traceId?: string
  sourceRefId?: string
  path?: string
  result?: PublicApiLogResultFilter
  statusCode?: number
  clientIp?: string
  startAt?: string
  endAt?: string
}

export interface OperationLogListParams {
  page?: number
  pageSize?: number
  summaryKeyword?: string
  module?: string
  action?: string
  resourceType?: string
  resourceId?: string
  traceId?: string
  startAt?: string
  endAt?: string
  actorSystemAccountId?: string
  affectedSystemAccountId?: string
  operationScopeSystemAccountId?: string
}

export interface ClientIpStatsListParams {
  page?: number
  pageSize?: number
  keyword?: string
  status?: ClientIpStatus
  startDate?: string
  endDate?: string
  sortField?: ClientIpStatsSortField
  sortOrder?: SortDirection
}

export interface ClientIpStatsDetailParams {
  page?: number
  pageSize?: number
  startDate?: string
  endDate?: string
  sortField?: ClientIpStatsSortField
  sortOrder?: SortDirection
}

export interface ClientIpPolicyPayload {
  reason?: string
  durationMinutes?: number
  durationDays?: number
}

export interface ExternalIntegrationSourceListParams {
  page?: number
  pageSize?: number
  keyword?: string
  status?: ExternalIntegrationSourceStatus | 'all'
}

export interface ResponseInspectionPolicyCreatePayload {
  name: string
  enabled: boolean
  priority: number
  scopeType: ResponseInspectionPolicyScopeType
  protocolCode: ResponseInspectionPolicyProtocolCode
  providerCode?: string
  match: ResponseInspectionPolicyMatch
  action: ResponseInspectionPolicyAction
  notes?: string
}

export interface ResponseInspectionPolicyProviderOptionsParams {
  protocolCode: ResponseInspectionPolicyProtocolCode
  scopeType: ResponseInspectionPolicyScopeType
  keyword?: string
}

export type ResponseInspectionPolicyPatchChanges = Partial<Omit<ResponseInspectionPolicyCreatePayload, 'providerCode' | 'notes'>> & {
  providerCode?: string | null
  notes?: string | null
}

export type ResponseInspectionPolicyPatchPayload = {
  expectedUpdatedAt: string
} & ResponseInspectionPolicyPatchChanges

export interface ModelCheckScopeParams {
  systemAccountId?: string
}

export type ModelCheckListParams = ModelCheckRunListParams

export interface ModelCheckStreamOptions extends RequestControlOptions {
  onProgress?: (event: ModelCheckProgressEvent) => void
  onComplete?: (detail: ModelCheckRunDetail) => void
  onError?: (error: { message?: string; statusCode?: number }) => void
}

export interface AuthorizationUsageRowsParams extends ListParams {
  resourceType?: AuthorizationResourceType
  resourceId?: string
  granteeSystemAccountId?: string
  teamId?: string
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: number
}

export type AuthorizationTeamUsageSummaryParams = Omit<AuthorizationUsageRowsParams, 'page' | 'pageSize' | 'granteeSystemAccountId'>
export type AuthorizationUserUsageSummaryParams = Omit<AuthorizationUsageRowsParams, 'page' | 'pageSize'>

export interface AnnouncementListParams {
  limit?: number
}

export interface AnnouncementPayload {
  title: string
  content: string
  level?: AnnouncementLevel
  status?: AnnouncementStatus
}

export interface AnnouncementPatchPayload extends Partial<AnnouncementPayload> {
  expectedRevision: string
}

export interface AnnouncementVersionPayload {
  expectedRevision: string
}

export interface AnnouncementReadResult {
  readAt: string
  count: number
}
