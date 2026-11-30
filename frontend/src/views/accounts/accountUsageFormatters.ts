import {
  formatCompactUsageAmount,
  formatRequestCountTag,
  formatUsd,
  serverDateTimeTimestamp
} from '@/shared/formatters'
import type { AccountUsageSummary } from '@/types/domain'

// OAuth 账户退场（2026-11-30）：OAuth 用量投影（5h/7d、Claude/Grok 窗口条）随
// OAuth 账户能力一并删除，余额与请求用量走统一 relay 统计口径。
export function formatAccountUsageSummary(usage: AccountUsageSummary): string {
  return `${formatRequestCountTag(usage.requestCount)} / ${formatUsageAmount(usage.totalTokens)} / ${formatCost(usage.totalCost)}`
}

export function formatUsageAmount(value?: number): string {
  return formatCompactUsageAmount(value)
}

export function formatCost(value?: number): string {
  return formatUsd(value)
}

export function formatRelativeReset(value: string): string {
  const time = serverDateTimeTimestamp(value)
  if (time === undefined) return '时间格式异常'
  const diffMs = time - Date.now()
  if (diffMs <= 0) return '现在'
  const totalMinutes = Math.ceil(diffMs / 60_000)
  const days = Math.floor(totalMinutes / 1440)
  const hours = Math.floor((totalMinutes % 1440) / 60)
  const minutes = totalMinutes % 60
  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${minutes}m`
  return `${minutes}m`
}
