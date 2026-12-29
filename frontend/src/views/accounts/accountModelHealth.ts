import { formatDateTime, serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountModelHealthPath, AccountModelHealthResponse, AccountSupportedEndpointMode, AccountTestResult, AccountTestTask } from '@/types/domain'

export const modelHealthLabels = {
  normal: '正常',
  partial: '部分异常',
  isolated: '已隔离',
  abnormal: '异常',
  unverified: '未验证'
} as const

type ModelHealthStatus = keyof typeof modelHealthLabels
export type HealthGroup = 'normal' | 'abnormal' | 'unverified'

export interface HealthPath extends AccountModelHealthPath {
  recovery?: string
  dormant?: boolean
  recoveryBlockedReason?: string
  verification?: 'running' | 'failed' | 'succeeded' | 'rechecked' | 'unknown'
}

export interface ModelHealthRow {
  model: string
  status: ModelHealthStatus
  lastUsedAt?: string
  lastSuccessAt?: string
  paths: HealthPath[]
  initialCheck?: { mode: AccountSupportedEndpointMode; state: 'running' | 'unknown' }
}

export type ModelHealthSummary = Record<HealthGroup, number> & { models: ModelHealthRow[] }

export function verificationResultMessage(task: Pick<AccountTestTask, 'health' | 'healthWriteback' | 'message' | 'status'>) {
  if (task.healthWriteback === 'skipped_stale') return '验证结果已过期，健康状态未更新。请刷新账户后重试。'
  if (task.healthWriteback === 'skipped_canceled') return '验证已取消，健康状态未更新。'
  if (task.health?.outcome === 'unknown') {
    const reason = task.health.error || (task.status === 'failed' ? task.message : undefined)
    return reason ? `${reason}，健康状态未更新。` : '验证完成，但健康状态未更新，请稍后重试。'
  }
  return task.health?.error || task.message || (task.health?.outcome === 'success'
    ? '验证成功，所选协议已标记为正常'
    : '验证失败，健康状态未恢复')
}

/**
 * 把健康验证任务的安全诊断投影合并到统一账户测试结果。
 * 只接收状态、追踪和耗时字段，明确丢弃任何请求体或响应正文，保证两类弹窗
 * 共享同一展示 formatter，同时不扩大健康验证的敏感数据面。
 */
export function healthVerificationResult(task: Pick<AccountTestTask, 'result'>, base: AccountTestResult): AccountTestResult {
  const diagnostic = task.result
  if (!diagnostic) return base
  return {
    ...base,
    traceId: diagnostic.traceId ?? base.traceId,
    statusCode: diagnostic.statusCode ?? base.statusCode,
    errorCode: base.errorCode ?? diagnostic.errorCode,
    protocolCode: diagnostic.protocolCode ?? base.protocolCode,
    protocolVersion: diagnostic.protocolVersion ?? base.protocolVersion,
    model: diagnostic.model ?? base.model,
    testEndpointMode: diagnostic.testEndpointMode ?? base.testEndpointMode,
    durationMs: diagnostic.durationMs ?? base.durationMs,
    firstTokenMs: diagnostic.firstTokenMs ?? base.firstTokenMs
  }
}

/** 将服务端的当前事实投影成明细弹窗使用的轻量视图模型。 */
export function modelHealthSummaryFromResponse(response: AccountModelHealthResponse): ModelHealthSummary {
  return {
    normal: response.summary.normal,
    abnormal: response.summary.abnormal,
    unverified: response.summary.unverified,
    models: response.items.map(item => ({
      model: item.model,
      status: item.status,
      lastUsedAt: item.lastUsedAt,
      lastSuccessAt: item.lastSuccessAt,
      paths: item.paths.map(path => ({
        ...path,
        upstreamModel: path.upstreamModel === item.model ? undefined : path.upstreamModel
      }))
    }))
  }
}

export function pathRecoveryHint(path: HealthPath): string {
  if (path.status !== 'isolated') return ''
  switch (path.recoveryStatus) {
    case 'waiting':
      return path.retryEligibleAt ? `等待复测，最早可复测时间 ${formatDateTime(path.retryEligibleAt)}` : '等待复测'
    case 'verifying': return '正在验证'
    case 'dormant': return '常规复测已停止'
    case 'disabled': return '自动恢复已关闭'
    default: return ''
  }
}

export function healthGroup(status: ModelHealthStatus): HealthGroup {
  return status === 'partial' || status === 'isolated' ? 'abnormal' : status
}

const priority = { abnormal: 0, normal: 1, unverified: 2 }

export function visibleHealthModels(models: ModelHealthRow[], keyword: string, filter: HealthGroup | 'all') {
  const query = keyword.trim().toLowerCase()
  return models
    .filter(item => (filter === 'all' || healthGroup(item.status) === filter)
      && item.model.toLowerCase().includes(query))
    .sort((a, b) => priority[healthGroup(a.status)] - priority[healthGroup(b.status)]
      || (serverDateTimeTimestamp(b.lastUsedAt) ?? 0) - (serverDateTimeTimestamp(a.lastUsedAt) ?? 0))
}

// 只展示距上次使用或成功的时间。冷却到期表示允许重试，并不代表一定会检测。
export function healthTime(value: string | undefined, now: number, retry = false): string {
  if (!value) return '—'
  const timestamp = serverDateTimeTimestamp(value)
  if (timestamp === undefined) return '时间格式异常'
  if (retry) {
    const minutes = Math.ceil((timestamp - now) / 60_000)
    return minutes > 0 ? `约 ${minutes} 分钟后具备重试资格` : '已具备重试资格'
  }
  const minutes = Math.floor((now - timestamp) / 60_000)
  if (minutes < 1) return '刚刚'
  if (minutes < 60) return `${minutes} 分钟前`
  if (minutes < 1440) return `${Math.floor(minutes / 60)} 小时前`
  return `${Math.floor(minutes / 1440)} 天前`
}
