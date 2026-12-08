import { authState } from '@/composables/useAuth'
import type {
  AccountListItem,
  AccountSupportedEndpointMode,
  AccountTestResult,
  AccountTestTask
} from '@/types/domain'
import { isAccountHealthCheckEndpointMode } from './accountHealthCheckEndpointMode'
import type { AccountTestEndpointMode } from './accountTestFlow'
import { accountTestApiKeyCount } from './accountTestTaskHelpers'

export const accountTestRunSessionStorageTtlMs = 12 * 60 * 60 * 1000

const accountTestRunSessionStoragePrefix = 'juhe-ai:account-test-run-session:'
const accountTestRunSessionStorageVersion = 6

export interface AccountTestRunSessionSnapshot {
  sessionId: string
  isManagementView: boolean
  scopeParams?: { systemAccountId: string }
  model: string
  modelOptions: Array<{ label: string; value: string }>
  testEndpointMode: AccountTestEndpointMode
  testEndpointModes: AccountSupportedEndpointMode[]
  testingAccount: AccountListItem
  activeTask: AccountTestTask
  result?: AccountTestResult
  running: boolean
}

interface StoredAccountTestRunSession {
  expiresAt: number
  version: number
  snapshot: StoredAccountTestRunSessionSnapshot
}

interface StoredAccountTestRunSessionSnapshot {
  sessionId: string
  isManagementView: boolean
  scopeParams?: { systemAccountId: string }
  model: string
  modelOptions: Array<{ label: string; value: string }>
  testEndpointMode: AccountTestEndpointMode
  testEndpointModes: AccountSupportedEndpointMode[]
  testingAccount: StoredAccountSummary
  activeTask: AccountTestTask
  running: boolean
}

interface StoredAccountSummary {
  id: string
  configRevision?: number
  systemAccountId?: string
  /** 存储键保留 providerCode：旧 sessionStorage 快照无需失效，值 = 账户连接驱动身份（vendor_code 退役换轨）。 */
  providerCode: AccountListItem['driverCode']
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  protocolFamily?: AccountListItem['protocolFamily']
  name: string
  status: AccountListItem['status']
  concurrencyLimit: number
  /** RPM 会话快照加法兼容：旧快照缺省读 0（不限制）。 */
  rpmLimit: number
  priority: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  clientCompatibility: AccountListItem['clientCompatibility']
  healthCheckModel: string
  healthCheckEndpointMode: AccountListItem['healthCheckEndpointMode']
  proxyProfileId?: string
  proxyProfileUnavailable?: boolean
  schedulable: boolean
  accessType?: AccountListItem['accessType']
  boundGroupId?: string
  bindingSystemAccountId?: string
  ownerSystemAccountId?: string
  /** 非敏感 Key 数量摘要：恢复多 Key 轮询等待上限使用，绝不保存 credentials 明文。 */
  apiKeyCount?: number
}

export function readAccountTestRunSession(
  isManagementView: boolean,
  accountId: string
): AccountTestRunSessionSnapshot | undefined {
  const storage = accountTestSessionStorage()
  if (!storage) return undefined
  const key = accountTestRunSessionStorageKey(isManagementView, accountId)
  try {
    const raw = storage.getItem(key)
    if (!raw) return undefined
    const parsed = JSON.parse(raw) as Partial<StoredAccountTestRunSession>
    if (
      parsed.version !== accountTestRunSessionStorageVersion
      || !parsed.expiresAt
      || parsed.expiresAt <= Date.now()
      || !parsed.snapshot
    ) {
      storage.removeItem(key)
      return undefined
    }
    const snapshot = restoreSnapshot(parsed.snapshot)
    if (!snapshot || snapshot.testingAccount.id !== accountId) {
      storage.removeItem(key)
      return undefined
    }
    return snapshot
  } catch {
    storage.removeItem(key)
    return undefined
  }
}

export function writeAccountTestRunSession(snapshot: AccountTestRunSessionSnapshot): void {
  const storage = accountTestSessionStorage()
  if (!storage) return
  try {
    const payload: StoredAccountTestRunSession = {
      expiresAt: Date.now() + accountTestRunSessionStorageTtlMs,
      version: accountTestRunSessionStorageVersion,
      snapshot: storeSnapshot(snapshot)
    }
    storage.setItem(
      accountTestRunSessionStorageKey(snapshot.isManagementView, snapshot.testingAccount.id),
      JSON.stringify(payload)
    )
  } catch {
    // 本地会话存储不可用时，后端测试任务仍继续执行。
  }
}

export function clearAccountTestRunSession(isManagementView: boolean, accountId: string): void {
  const storage = accountTestSessionStorage()
  if (!storage) return
  try {
    storage.removeItem(accountTestRunSessionStorageKey(isManagementView, accountId))
  } catch {
    // 清理失败不影响后端任务和当前页面内存状态。
  }
}

function accountTestRunSessionStorageKey(isManagementView: boolean, accountId: string): string {
  const user = authState.currentUser.value
  const userKey = user?.id || user?.username || 'anonymous'
  const accountKey = encodeURIComponent(accountId)
  return `${accountTestRunSessionStoragePrefix}${userKey}:${isManagementView ? 'management' : 'self'}:${accountKey}:v${accountTestRunSessionStorageVersion}`
}

function accountTestSessionStorage(): Storage | undefined {
  try {
    return typeof window === 'undefined' ? undefined : window.sessionStorage
  } catch {
    return undefined
  }
}

function storeSnapshot(snapshot: AccountTestRunSessionSnapshot): StoredAccountTestRunSessionSnapshot {
  return {
    sessionId: snapshot.sessionId,
    isManagementView: snapshot.isManagementView,
    scopeParams: normalizedScopeParams(snapshot.scopeParams),
    model: snapshot.model,
    modelOptions: normalizeModelOptions(snapshot.modelOptions),
    testEndpointMode: snapshot.testEndpointMode,
    testEndpointModes: normalizeEndpointModes(snapshot.testEndpointModes),
    testingAccount: storeAccountSummary(snapshot.testingAccount),
    activeTask: storeTask(snapshot.activeTask),
    running: snapshot.running
  }
}

function restoreSnapshot(snapshot: StoredAccountTestRunSessionSnapshot): AccountTestRunSessionSnapshot | undefined {
  if (!snapshot || typeof snapshot !== 'object') return undefined
  if (typeof snapshot.sessionId !== 'string' || !snapshot.sessionId.trim()) return undefined
  if (typeof snapshot.model !== 'string' || !isAccountTestEndpointMode(snapshot.testEndpointMode)) return undefined
  const testingAccount = restoreAccountSummary(snapshot.testingAccount)
  const activeTask = sanitizeTask(snapshot.activeTask)
  if (!testingAccount || !activeTask || activeTask.accountId !== testingAccount.id) return undefined
  return {
    sessionId: snapshot.sessionId.trim(),
    isManagementView: snapshot.isManagementView === true,
    scopeParams: normalizedScopeParams(snapshot.scopeParams),
    model: snapshot.model,
    modelOptions: normalizeModelOptions(snapshot.modelOptions),
    testEndpointMode: snapshot.testEndpointMode,
    testEndpointModes: normalizeEndpointModes(snapshot.testEndpointModes),
    testingAccount,
    activeTask,
    result: undefined,
    running: snapshot.running === true
  }
}

function storeTask(task: AccountTestTask): AccountTestTask {
  return {
    id: task.id,
    sessionId: task.sessionId,
    accountId: task.accountId,
    accountName: task.accountName,
    providerCode: task.providerCode,
    protocolCode: task.protocolCode,
    protocolVersion: task.protocolVersion,
    status: task.status,
    model: task.model,
    testEndpointMode: task.testEndpointMode,
    cancelRequested: task.cancelRequested,
    createdAt: task.createdAt,
    queuedAt: task.queuedAt,
    startedAt: task.startedAt,
    finishedAt: task.finishedAt,
    updatedAt: task.updatedAt
  }
}

function storeAccountSummary(account: AccountListItem): StoredAccountSummary {
  const apiKeyCount = accountTestApiKeyCount(account)
  return {
    id: account.id,
    configRevision: account.configRevision,
    systemAccountId: account.systemAccountId,
    providerCode: account.driverCode,
    providerProtocolProfileId: account.providerProtocolProfileId,
    protocolCode: account.protocolCode,
    protocolVersion: account.protocolVersion,
    protocolFamily: account.protocolFamily,
    name: account.name,
    status: account.status,
    concurrencyLimit: account.concurrencyLimit,
    rpmLimit: account.rpmLimit,
    priority: account.priority,
    superPriorityEnabled: account.superPriorityEnabled,
    fallbackEnabled: account.fallbackEnabled,
    clientCompatibility: account.clientCompatibility,
    healthCheckModel: account.healthCheckModel,
    healthCheckEndpointMode: account.healthCheckEndpointMode,
    proxyProfileId: account.proxyProfileId,
    proxyProfileUnavailable: account.proxyProfileUnavailable,
    schedulable: account.schedulable,
    accessType: account.accessType,
    boundGroupId: account.boundGroupId,
    bindingSystemAccountId: account.bindingSystemAccountId,
    ownerSystemAccountId: account.ownerSystemAccountId,
    ...(apiKeyCount > 1 ? { apiKeyCount } : {})
  }
}

function restoreAccountSummary(value: StoredAccountSummary): AccountListItem | undefined {
  if (!value || typeof value !== 'object') return undefined
  if (typeof value.id !== 'string' || typeof value.name !== 'string' || typeof value.providerCode !== 'string') return undefined
  if (!isAccountHealthCheckEndpointMode(value.healthCheckEndpointMode)) return undefined
  const apiKeyCount = finiteOptionalPositiveInteger(value.apiKeyCount)
  return {
    id: value.id,
    configRevision: finiteOptionalPositiveInteger(value.configRevision),
    systemAccountId: optionalString(value.systemAccountId),
    driverCode: value.providerCode,
    providerProtocolProfileId: optionalString(value.providerProtocolProfileId),
    protocolCode: optionalString(value.protocolCode),
    protocolVersion: optionalString(value.protocolVersion),
    protocolFamily: value.protocolFamily === 'openai'
      || value.protocolFamily === 'anthropic'
      || value.protocolFamily === 'gemini'
      || value.protocolFamily === 'media'
      ? value.protocolFamily
      : undefined,
    name: value.name,
    status: value.status,
    ...(apiKeyCount && apiKeyCount > 1
      ? {
          apiKeyRuntime: {
            total: apiKeyCount,
            active: 0,
            temporaryUnavailable: 0,
            rateLimited: 0,
            error: 0,
            disabled: 0,
            unavailable: 0,
            allUnavailable: false
          }
        }
      : {}),
    concurrencyLimit: finiteNumber(value.concurrencyLimit, 1),
    // 旧会话快照无 rpmLimit 时按 0（不限制）恢复。
    rpmLimit: finiteNumber(value.rpmLimit, 0),
    currentConcurrency: 0,
    priority: finiteNumber(value.priority, 0),
    superPriorityEnabled: value.superPriorityEnabled === true,
    fallbackEnabled: value.fallbackEnabled === true,
    clientCompatibility: value.clientCompatibility,
    healthCheckModel: typeof value.healthCheckModel === 'string' ? value.healthCheckModel : '',
    healthCheckEndpointMode: value.healthCheckEndpointMode,
    proxyProfileId: optionalString(value.proxyProfileId),
    proxyProfileUnavailable: value.proxyProfileUnavailable === true,
    schedulable: value.schedulable !== false,
    accessType: value.accessType,
    boundGroupId: optionalString(value.boundGroupId),
    bindingSystemAccountId: optionalString(value.bindingSystemAccountId),
    ownerSystemAccountId: optionalString(value.ownerSystemAccountId),
    todayUsage: emptyListUsage()
  }
}

function sanitizeTask(value: unknown): AccountTestTask | undefined {
  if (!value || typeof value !== 'object') return undefined
  const task = value as Partial<AccountTestTask>
  return typeof task.id === 'string' && typeof task.accountId === 'string'
    ? task as AccountTestTask
    : undefined
}

function normalizedScopeParams(value: unknown): { systemAccountId: string } | undefined {
  if (!value || typeof value !== 'object') return undefined
  const systemAccountId = optionalString((value as { systemAccountId?: unknown }).systemAccountId)
  return systemAccountId ? { systemAccountId } : undefined
}

function isAccountTestEndpointMode(value: unknown): value is AccountTestEndpointMode {
  return value === 'account_default' || isAccountSupportedEndpointMode(value)
}

function isAccountSupportedEndpointMode(value: unknown): value is AccountSupportedEndpointMode {
  return value === 'images_json'
    || value === 'chat_json'
    || value === 'chat_sse'
    || value === 'responses_json'
    || value === 'responses_sse'
    || value === 'messages_json'
    || value === 'messages_sse'
    || value === 'message_token_counting'
    || value === 'generate_content_json'
    || value === 'generate_content_sse'
    || value === 'interactions_json'
    || value === 'interactions_sse'
    || value === 'count_tokens'
    || value === 'embed_content'
}

function normalizeEndpointModes(value: unknown): AccountSupportedEndpointMode[] {
  if (!Array.isArray(value)) return []
  return [...new Set(value.filter(isAccountSupportedEndpointMode))]
}

function normalizeModelOptions(value: unknown): Array<{ label: string; value: string }> {
  if (!Array.isArray(value)) return []
  const values = new Set<string>()
  const output: Array<{ label: string; value: string }> = []
  for (const item of value) {
    if (!item || typeof item !== 'object') continue
    const candidate = item as { label?: unknown; value?: unknown }
    const model = optionalString(candidate.value)
    if (!model || values.has(model)) continue
    values.add(model)
    output.push({
      label: optionalString(candidate.label) ?? model,
      value: model
    })
  }
  return output
}

function optionalString(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value.trim() : undefined
}

function finiteNumber(value: unknown, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback
}

function finiteOptionalPositiveInteger(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined
}

function emptyListUsage() {
  return {
    requestCount: 0,
    totalTokens: 0,
    totalCost: 0
  }
}
