import { serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountSupportedEndpointMode } from '@/types/domain'

export const modelHealthLabels = {
  normal: '正常',
  partial: '部分异常',
  isolated: '已隔离',
  abnormal: '异常',
  unverified: '未验证'
} as const

type ModelHealthStatus = keyof typeof modelHealthLabels
export type HealthGroup = 'normal' | 'abnormal' | 'unverified'

export interface HealthPath {
  protocol: string
  mode: AccountSupportedEndpointMode
  status: 'normal' | 'isolated'
  lastSuccessAt?: string
  lastCheckedAt?: string
  reason?: string
  recovery?: string
  retryEligibleAt?: string
  dormant?: boolean
  recoveryBlockedReason?: string
  verification?: 'running' | 'failed' | 'succeeded'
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
