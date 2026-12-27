import type {
  AccountBatchEditContextField,
  AccountBatchEditContextItem,
  AccountBatchEditRequest,
  AccountBatchEditResult,
  AccountExportResult,
  AccountImportOptions,
  AccountImportResult,
  AccountImportSourceMode,
  AccountBatchCreateResult,
  AccountAdvancedDetail,
  AccountCreateResult,
  AccountCloneContext,
  AccountEditBasicDetail,
  AccountFamilyBatchUpdatePayload,
  AccountFamilyBatchUpdateResult,
  AccountFamilyDeleteResult,
  AccountFamilyDetail,
  AccountFamilyMemberAddPayload,
  AccountFamilyMemberAddResult,
  AccountFamilyMemberListResult,
  AccountFamilyStatusResult,
  AccountFamilyTrafficMigrationResult,
  AccountFamilyUpdatePayload,
  AccountListResult,
  AccountMutationResult,
  AuthorizedAccountDispatchMutationResult,
  AccountOptionSummary,
  AccountSummary,
  AccountTagSummary,
  AccountTestSession,
  AccountTestTask,
  AccountTrafficInboundResult,
  AccountTrafficMigrationResult,
  AccountTrafficMigrationSourceStatus,
  AccountSupportedEndpointMode,
  AccountModelHealthParams,
  AccountModelHealthResponse,
  AccountModelHealthVerifyPayload
} from '@/types/domain'
import type {
  AccountBalanceDraftTestPayload,
  AccountDraftTestPayload,
  AccountModelCatalogDiscoveryAccountPayload,
  AccountExportPayload,
  AccountListParams,
  AccountOptionParams,
  AccountTestDraftOptionsPayload,
  AccountTestPayload,
  AccountTestOptionsParams,
  ListParams,
  RequestControlOptions
} from '../contracts'
import type { AccountCapabilityDomain } from '@/views/accounts/accountCapabilityDomains'
import { accountFamilyDetailWithDefaults } from '@/shared/accountFamilySharedConfigWire'
import { http, noTimeout, unwrap } from '../http'
import { accountListParams, accountOptionsParams } from '../params'

// M2 创建契约（AI 账户能力域拆分）：创建 payload 携带能力域（域创建时确定、不可更改），
// 克隆必须显式声明来源（服务端按 clone-context 校验归属与域一致；缺省即普通新建）。
export interface AccountCreatePayload extends Record<string, unknown> {
  capabilityDomain?: AccountCapabilityDomain
  cloneSourceId?: string
}

/**
 * 批量创建载荷（多 key 退役设计 §6，仅管理面）：请求 = 现有创建载荷 + apiKeys；
 * 服务端按 apiKeys 与表单 apiKey 合并去重为待创建列表，编号名预校验冲突后
 * 整批原子创建。公开面 my-accounts 不提供批量创建（设计 §3 非目标）。
 */
export interface AccountBatchCreatePayload extends AccountCreatePayload {
  apiKeys: string[]
  /** 关系模式：independent 缺省；family 创建 1 个父容器 + N 个子账户。 */
  relationMode?: 'independent' | 'family'
}

// 列表查询序列化后追加能力域过滤参数（M1 读通道 domain 参数；前端六域菜单恒传具体域）。
function accountListRequestParams(params?: AccountListParams, includeSystemAccount = true): Record<string, unknown> | undefined {
  const serialized = accountListParams(params, includeSystemAccount)
  if (!params?.domain) return serialized
  return { ...serialized, domain: params.domain }
}

export interface AccountTestModelOption {
  label: string
  testEndpointModes: AccountSupportedEndpointMode[]
  value: string
}

export interface AccountManualTestModelOption {
  id: string
  name: string
  testEndpointModes: AccountSupportedEndpointMode[]
}

export interface AccountModelCatalogRefreshResult {
  addedModels: string[]
  recommendedHealthCheckModel?: string
}

/**
 * `/accounts/{id}/test-options` 与 `POST /accounts/test-draft-options` 的返回
 * 列表（T23）：envelope data 数组 + 服务端截断元数据。`total` 是 keyword/
 * selected 过滤与去重后、limit 截断前的候选总数，`hasMore` = total > 返回条数；
 * 旧响应未携带元数据时两者为 undefined，消费方按「无法判定 → 不提示」处理。
 */
export type AccountTestOptions = AccountManualTestModelOption[] & {
  total?: number
  hasMore?: boolean
  /** 测试方式：connection 时 data 恒为空，前端不渲染模型/请求形态选择。 */
  testKind?: 'model' | 'connection'
}

interface AccountTestOptionsEnvelope {
  data: AccountManualTestModelOption[]
  total?: number
  hasMore?: boolean
  testKind?: 'model' | 'connection'
}

function attachAccountTestOptionsMeta(list: AccountTestOptions, payload: AccountTestOptionsEnvelope): AccountTestOptions {
  if (typeof payload.total === 'number') list.total = payload.total
  if (typeof payload.hasMore === 'boolean') list.hasMore = payload.hasMore
  if (payload.testKind === 'model' || payload.testKind === 'connection') list.testKind = payload.testKind
  return list
}

export interface AccountUpdatePayload extends Record<string, unknown> {
  expectedConfigRevision: number
  /** 协议族单选与账户唯一连接的 Base URL（编辑链 delta；协议不可变，仅显式提供时提交）。 */
  protocolFamily?: string
  baseUrl?: string
  // 「限频」行内整体编辑：并发上限与每分钟请求上限可同请求差量提交。
  concurrencyLimit?: number
  rpmLimit?: number
}

interface AccountImportRequestPayload {
  data: unknown
  sourceMode?: AccountImportSourceMode
  options?: AccountImportOptions
}

export interface AuthorizedAccountDispatchPayload {
  expectedConfigRevision: number
  status?: 'active' | 'disabled'
  priority?: number
  superPriorityEnabled?: boolean
  fallbackEnabled?: boolean
  concurrencyLimit?: number
  rpmLimit?: number
  clearFailureState?: boolean
}

export interface AccountLockMutationPayload {
  expectedConfigRevision?: number
  lockDeathTimeoutSeconds?: number
  lockRetryIntervalSeconds?: number
}

export interface AccountRuntimeResetResult {
  id: string
  configRevision: number
  dispatchRevision?: number
  changed: boolean
  status: AccountSummary['status']
  schedulable: boolean
  dispatchEligible: boolean
  gatewayRuntime: 'cleared' | 'unchanged' | 'unavailable'
  latencyDegradationCleared: number
  cleared: string[]
  skipped: string[]
  failed: string[]
}

export const accountsApi = {
  list: (params?: AccountListParams, options?: RequestControlOptions) => unwrap<AccountListResult>(http.get('/accounts', { params: accountListRequestParams(params), signal: options?.signal })),
  options: (params?: AccountOptionParams) => unwrap<AccountOptionSummary[]>(http.get('/accounts/options', { params: accountOptionsParams(params) })),
  tags: (params?: ListParams) => unwrap<AccountTagSummary[]>(http.get('/accounts/tags', { params })),
  deleteTag: (id: string, params?: ListParams) => http.delete(`/accounts/tags/${id}`, { params }),
  editBasicDetail: (id: string, params?: ListParams) => unwrap<AccountEditBasicDetail>(http.get(`/accounts/${id}/edit-basic`, { params })),
  advancedDetail: (id: string, params?: ListParams) => unwrap<AccountAdvancedDetail>(http.get(`/accounts/${id}/advanced`, { params })),
  cloneContext: (id: string, params?: ListParams) => unwrap<AccountCloneContext>(http.get(`/accounts/${id}/clone-context`, { params })),
  runtimeReset: (id: string, payload: { expectedConfigRevision: number }, params?: ListParams) => unwrap<AccountRuntimeResetResult>(http.post(`/accounts/${id}/runtime-reset`, payload, { params })),
  export: (payload: AccountExportPayload, params?: ListParams) => unwrap<AccountExportResult>(http.post('/accounts/export', payload, { params })),
  importPreview: (payload: AccountImportRequestPayload, params?: ListParams) => unwrap<AccountImportResult>(http.post('/accounts/import/preview', payload, { params })),
  importConfirm: (payload: AccountImportRequestPayload, params?: ListParams) => unwrap<AccountImportResult>(http.post('/accounts/import/confirm', payload, { params })),
  create: (payload: AccountCreatePayload, params?: ListParams) => unwrap<AccountCreateResult>(http.post('/accounts', payload, { params })),
  createBatch: (payload: AccountBatchCreatePayload, params?: ListParams) => unwrap<AccountBatchCreateResult>(http.post('/accounts/batch', payload, { params })),
  update: (id: string, payload: AccountUpdatePayload, params?: ListParams) => unwrap<AccountMutationResult>(http.patch(`/accounts/${id}`, payload, { params })),
  lock: (id: string, payload?: AccountLockMutationPayload, params?: ListParams) => unwrap<Record<string, unknown>>(http.post(`/accounts/${id}/lock`, payload ?? {}, { params })),
  unlock: (id: string, payload?: AccountLockMutationPayload, params?: ListParams) => unwrap<Record<string, unknown>>(http.post(`/accounts/${id}/unlock`, payload ?? {}, { params })),
  updateLockConfig: (id: string, payload: AccountLockMutationPayload, params?: ListParams) => unwrap<Record<string, unknown>>(http.post(`/accounts/${id}/lock-config`, payload, { params })),
  forceActivate: (id: string, params?: ListParams) => unwrap<AccountSummary>(http.post(`/accounts/${id}/force-activate`, { acknowledgedAccountAvailable: true }, { params })),
  refreshBalance: (id: string, params?: ListParams) => unwrap<AccountSummary['balanceSnapshot']>(http.post(`/accounts/${id}/balance/refresh`, {}, { params })),
  testBalanceDraft: (payload: AccountBalanceDraftTestPayload, params?: ListParams) => unwrap<AccountSummary['balanceSnapshot']>(http.post('/accounts/balance/test-draft', payload, { params })),
  refreshModelCatalog: (payload: { account: AccountModelCatalogDiscoveryAccountPayload }, params?: ListParams, options?: RequestControlOptions) => unwrap<AccountModelCatalogRefreshResult>(http.post('/accounts/model-catalog/refresh', payload, { params, signal: options?.signal })),
  batchEditContext: (accountIds: string[], fields: AccountBatchEditContextField[], params?: ListParams) => unwrap<AccountBatchEditContextItem[]>(http.post('/accounts/batch-edit-context', { accountIds, fields }, { params })),
  batchUpdate: (payload: AccountBatchEditRequest, params?: ListParams) => unwrap<AccountBatchEditResult>(http.post('/accounts/batch-update', payload, { params })),
  updateTags: (id: string, payload: { tags: string[]; expectedConfigRevision: number }, params?: ListParams) => unwrap<AccountMutationResult>(http.patch(`/accounts/${id}/tags`, payload, { params })),
  updateAuthorizedDispatch: (id: string, payload: AuthorizedAccountDispatchPayload, params?: ListParams) => unwrap<AuthorizedAccountDispatchMutationResult>(http.patch(`/accounts/${id}/authorized-dispatch`, payload, { params })),
  testOptions: async (id: string, params?: AccountTestOptionsParams, options?: RequestControlOptions) => {
    const response = await http.get<AccountTestOptionsEnvelope>(`/accounts/${id}/test-options`, { ...noTimeout, params, signal: options?.signal })
    return attachAccountTestOptionsMeta(response.data.data as AccountTestOptions, response.data)
  },
  bindGroup: (id: string, payload: { groupId: string; expectedConfigRevision: number }, params?: ListParams) => unwrap<AccountMutationResult>(http.post(`/accounts/${id}/group`, payload, { params })),
  migrateTraffic: (id: string, payload: { targetAccountId: string; sourceStatus?: AccountTrafficMigrationSourceStatus }, params?: ListParams) => unwrap<AccountTrafficMigrationResult>(http.post(`/accounts/${id}/traffic-migration`, payload, { params })),
  migrateTrafficInbound: (id: string, params?: ListParams) => unwrap<AccountTrafficInboundResult>(http.post(`/accounts/${id}/traffic-migration/inbound`, {}, { ...noTimeout, params })),
  test: (id: string, payload?: AccountTestPayload, params?: ListParams, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post(`/accounts/${id}/test`, payload ?? {}, { ...noTimeout, params, signal: options?.signal })),
  testDraft: (payload: AccountDraftTestPayload, params?: ListParams, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post('/accounts/test-draft', payload, { ...noTimeout, params, signal: options?.signal })),
  testDraftOptions: async (payload: AccountTestDraftOptionsPayload, params?: ListParams, options?: RequestControlOptions) => {
    const response = await http.post<AccountTestOptionsEnvelope>('/accounts/test-draft-options', payload, { ...noTimeout, params, signal: options?.signal })
    return attachAccountTestOptionsMeta(response.data.data as AccountTestOptions, response.data)
  },
  createTestSession: (params?: ListParams) => unwrap<AccountTestSession>(http.post('/accounts/test-sessions', {}, { ...noTimeout, params })),
  heartbeatTestSession: (sessionId: string, params?: ListParams) => unwrap<AccountTestSession>(http.post(`/accounts/test-sessions/${sessionId}/heartbeat`, {}, { ...noTimeout, params })),
  completeTestSession: (sessionId: string, params?: ListParams) => unwrap<AccountTestSession>(http.post(`/accounts/test-sessions/${sessionId}/complete`, {}, { ...noTimeout, params })),
  cancelTestSession: (sessionId: string, params?: ListParams) => unwrap<AccountTestSession>(http.post(`/accounts/test-sessions/${sessionId}/cancel`, {}, { ...noTimeout, params })),
  testTask: (taskId: string, params?: ListParams, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.get(`/accounts/test-tasks/${taskId}`, { ...noTimeout, params, signal: options?.signal })),
  cancelTestTask: (taskId: string, params?: ListParams) => unwrap<AccountTestTask>(http.post(`/accounts/test-tasks/${taskId}/cancel`, {}, { ...noTimeout, params })),
  modelHealth: (id: string, params?: AccountModelHealthParams, options?: RequestControlOptions) => unwrap<AccountModelHealthResponse>(http.get(`/accounts/${id}/model-health`, { params, signal: options?.signal })),
  verifyModelHealth: (id: string, payload: AccountModelHealthVerifyPayload, params?: ListParams, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post(`/accounts/${id}/model-health/verify`, payload, { ...noTimeout, params, signal: options?.signal })),
  // 父子账户（管理面）：父容器不是 accounts 行，读写走独立族端点。父详情
  // canonical shared 的空集合/空串/缺省 true 键会被 omitempty 省略，统一在
  // API 边界补齐，避免表单回填与共享配置比较读到 undefined。
  familyDetail: async (id: string, params?: ListParams) => accountFamilyDetailWithDefaults(
    await unwrap<AccountFamilyDetail>(http.get(`/account-families/${id}`, { params }))
  ),
  updateFamily: async (id: string, payload: AccountFamilyUpdatePayload, params?: ListParams) => accountFamilyDetailWithDefaults(
    await unwrap<AccountFamilyDetail>(http.patch(`/account-families/${id}`, payload, { params }))
  ),
  deleteFamily: (id: string, params?: ListParams) => unwrap<AccountFamilyDeleteResult>(http.delete(`/account-families/${id}`, { params })),
  setFamilyLock: async (id: string, enabled: boolean, params?: ListParams) => accountFamilyDetailWithDefaults(
    await unwrap<AccountFamilyDetail>(http.post(`/account-families/${id}/${enabled ? 'lock' : 'unlock'}`, {}, { params }))
  ),
  setFamilyStatus: (id: string, status: 'active' | 'disabled', params?: ListParams) => unwrap<AccountFamilyStatusResult>(http.post(`/account-families/${id}/status`, { status }, { params })),
  migrateFamilyTraffic: (id: string, payload: { targetAccountId: string; sourceStatus?: AccountTrafficMigrationSourceStatus }, params?: ListParams) => unwrap<AccountFamilyTrafficMigrationResult>(http.post(`/account-families/${id}/traffic-migration`, payload, { params })),
  batchUpdateFamilies: (payload: AccountFamilyBatchUpdatePayload, params?: ListParams) => unwrap<AccountFamilyBatchUpdateResult>(http.post('/account-families/batch-update', payload, { params })),
  familyMembers: (id: string, params?: ListParams) => unwrap<AccountFamilyMemberListResult>(http.get(`/account-families/${id}/members`, { params })),
  addFamilyMember: (id: string, payload: AccountFamilyMemberAddPayload, params?: ListParams) => unwrap<AccountFamilyMemberAddResult>(http.post(`/account-families/${id}/members`, payload, { params })),
  delete: (id: string, params?: ListParams) => http.delete(`/accounts/${id}`, { params })
}

export const myAccountsApi = {
  list: (params?: AccountListParams, options?: RequestControlOptions) => unwrap<AccountListResult>(http.get('/my-accounts', { params: accountListRequestParams(params, false), signal: options?.signal })),
  options: (params?: AccountOptionParams) => unwrap<AccountOptionSummary[]>(http.get('/my-accounts/options', { params: accountOptionsParams(params, false) })),
  tags: () => unwrap<AccountTagSummary[]>(http.get('/my-accounts/tags')),
  deleteTag: (id: string) => http.delete(`/my-accounts/tags/${id}`),
  editBasicDetail: (id: string) => unwrap<AccountEditBasicDetail>(http.get(`/my-accounts/${id}/edit-basic`)),
  advancedDetail: (id: string) => unwrap<AccountAdvancedDetail>(http.get(`/my-accounts/${id}/advanced`)),
  cloneContext: (id: string) => unwrap<AccountCloneContext>(http.get(`/my-accounts/${id}/clone-context`)),
  runtimeReset: (id: string, payload: { expectedConfigRevision: number }) => unwrap<AccountRuntimeResetResult>(http.post(`/my-accounts/${id}/runtime-reset`, payload)),
  export: (payload: AccountExportPayload) => unwrap<AccountExportResult>(http.post('/my-accounts/export', payload)),
  importPreview: (payload: AccountImportRequestPayload) => unwrap<AccountImportResult>(http.post('/my-accounts/import/preview', payload)),
  importConfirm: (payload: AccountImportRequestPayload) => unwrap<AccountImportResult>(http.post('/my-accounts/import/confirm', payload)),
  create: (payload: AccountCreatePayload) => unwrap<AccountCreateResult>(http.post('/my-accounts', payload)),
  update: (id: string, payload: AccountUpdatePayload) => unwrap<AccountMutationResult>(http.patch(`/my-accounts/${id}`, payload)),
  lock: (id: string, payload?: AccountLockMutationPayload) => unwrap<Record<string, unknown>>(http.post(`/my-accounts/${id}/lock`, payload ?? {})),
  unlock: (id: string, payload?: AccountLockMutationPayload) => unwrap<Record<string, unknown>>(http.post(`/my-accounts/${id}/unlock`, payload ?? {})),
  updateLockConfig: (id: string, payload: AccountLockMutationPayload) => unwrap<Record<string, unknown>>(http.post(`/my-accounts/${id}/lock-config`, payload)),
  forceActivate: (id: string) => unwrap<AccountSummary>(http.post(`/my-accounts/${id}/force-activate`, { acknowledgedAccountAvailable: true })),
  refreshBalance: (id: string) => unwrap<AccountSummary['balanceSnapshot']>(http.post(`/my-accounts/${id}/balance/refresh`, {})),
  testBalanceDraft: (payload: AccountBalanceDraftTestPayload) => unwrap<AccountSummary['balanceSnapshot']>(http.post('/my-accounts/balance/test-draft', payload)),
  refreshModelCatalog: (payload: { account: AccountModelCatalogDiscoveryAccountPayload }, options?: RequestControlOptions) => unwrap<AccountModelCatalogRefreshResult>(http.post('/my-accounts/model-catalog/refresh', payload, { signal: options?.signal })),
  batchEditContext: (accountIds: string[], fields: AccountBatchEditContextField[]) => unwrap<AccountBatchEditContextItem[]>(http.post('/my-accounts/batch-edit-context', { accountIds, fields })),
  batchUpdate: (payload: AccountBatchEditRequest) => unwrap<AccountBatchEditResult>(http.post('/my-accounts/batch-update', payload)),
  updateTags: (id: string, payload: { tags: string[]; expectedConfigRevision: number }) => unwrap<AccountMutationResult>(http.patch(`/my-accounts/${id}/tags`, payload)),
  updateAuthorizedDispatch: (id: string, payload: AuthorizedAccountDispatchPayload) => unwrap<AuthorizedAccountDispatchMutationResult>(http.patch(`/my-accounts/${id}/authorized-dispatch`, payload)),
  testOptions: async (id: string, params?: AccountTestOptionsParams, options?: RequestControlOptions) => {
    const response = await http.get<AccountTestOptionsEnvelope>(`/my-accounts/${id}/test-options`, { ...noTimeout, params, signal: options?.signal })
    return attachAccountTestOptionsMeta(response.data.data as AccountTestOptions, response.data)
  },
  bindGroup: (id: string, payload: { groupId: string; expectedConfigRevision: number }) => unwrap<AccountMutationResult>(http.post(`/my-accounts/${id}/group`, payload)),
  migrateTraffic: (id: string, payload: { targetAccountId: string; sourceStatus?: AccountTrafficMigrationSourceStatus }) => unwrap<AccountTrafficMigrationResult>(http.post(`/my-accounts/${id}/traffic-migration`, payload)),
  migrateTrafficInbound: (id: string) => unwrap<AccountTrafficInboundResult>(http.post(`/my-accounts/${id}/traffic-migration/inbound`, {}, noTimeout)),
  test: (id: string, payload?: AccountTestPayload, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post(`/my-accounts/${id}/test`, payload ?? {}, { ...noTimeout, signal: options?.signal })),
  testDraft: (payload: AccountDraftTestPayload, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post('/my-accounts/test-draft', payload, { ...noTimeout, signal: options?.signal })),
  testDraftOptions: async (payload: AccountTestDraftOptionsPayload, options?: RequestControlOptions) => {
    const response = await http.post<AccountTestOptionsEnvelope>('/my-accounts/test-draft-options', payload, { ...noTimeout, signal: options?.signal })
    return attachAccountTestOptionsMeta(response.data.data as AccountTestOptions, response.data)
  },
  createTestSession: () => unwrap<AccountTestSession>(http.post('/my-accounts/test-sessions', {}, noTimeout)),
  heartbeatTestSession: (sessionId: string) => unwrap<AccountTestSession>(http.post(`/my-accounts/test-sessions/${sessionId}/heartbeat`, {}, noTimeout)),
  completeTestSession: (sessionId: string) => unwrap<AccountTestSession>(http.post(`/my-accounts/test-sessions/${sessionId}/complete`, {}, noTimeout)),
  cancelTestSession: (sessionId: string) => unwrap<AccountTestSession>(http.post(`/my-accounts/test-sessions/${sessionId}/cancel`, {}, noTimeout)),
  testTask: (taskId: string, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.get(`/my-accounts/test-tasks/${taskId}`, { ...noTimeout, signal: options?.signal })),
  cancelTestTask: (taskId: string) => unwrap<AccountTestTask>(http.post(`/my-accounts/test-tasks/${taskId}/cancel`, {}, noTimeout)),
  modelHealth: (id: string, params?: AccountModelHealthParams, options?: RequestControlOptions) => unwrap<AccountModelHealthResponse>(http.get(`/my-accounts/${id}/model-health`, { params, signal: options?.signal })),
  verifyModelHealth: (id: string, payload: AccountModelHealthVerifyPayload, options?: RequestControlOptions) => unwrap<AccountTestTask>(http.post(`/my-accounts/${id}/model-health/verify`, payload, { ...noTimeout, signal: options?.signal })),
  delete: (id: string) => http.delete(`/my-accounts/${id}`)
}
