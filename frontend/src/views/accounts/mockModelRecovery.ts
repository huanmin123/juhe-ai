import { reactive, toRaw } from 'vue'
import { serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountListItem } from '@/types/domain'
import { isAuthorizationInstanceAccount } from './accountFormatters'
import { hasAccountEditPermission } from './accountRules'
import type { HealthPath, ModelHealthRow, ModelHealthSummary } from './accountModelHealth'

// 同一份 Mock 列表数据的桌面行、手机卡片和弹窗共用预览。刷新后不沿用旧快照。
const previews = new WeakMap<ModelHealthSummary, ModelHealthSummary>()

export function mockHealthPreview(source: ModelHealthSummary): ModelHealthSummary {
  const key = toRaw(source)
  let preview = previews.get(key)
  if (!preview) {
    preview = reactive(structuredClone(key))
    previews.set(key, preview)
  }
  return preview
}

export function verificationBlockedReason(account: AccountListItem, now: number, path?: HealthPath): string {
  if (account.accessType !== 'owner' || isAuthorizationInstanceAccount(account) || !hasAccountEditPermission(account)) {
    return path ? '无权验证此账户的恢复状态' : '无权验证此账户的模型'
  }
  if (path?.recoveryBlockedReason) return path.recoveryBlockedReason
  if (account.status === 'disabled') return '账户已停用'
  if ((serverDateTimeTimestamp(account.cooldownUntil) ?? 0) > now) return '账户处于冷却期'
  if (account.currentConcurrency >= account.concurrencyLimit) return '账户并发已满，请稍后重试'
  const eligible = serverDateTimeTimestamp(path?.retryEligibleAt)
  if (eligible && eligible > now) return `${Math.ceil((eligible - now) / 1000)} 秒后可重试`
  return ''
}

export function recoveryBlockedReason(account: AccountListItem, path: HealthPath, now: number): string {
  return verificationBlockedReason(account, now, path)
}

// 仅在浏览器内演示。一次确认只模拟一次完整验证，首次失败后须由用户再次确认。
export async function verifyMockPath(
  account: AccountListItem,
  summary: ModelHealthSummary,
  item: ModelHealthRow,
  path: HealthPath
) {
  const revision = account.configRevision
  const current = () => account.configRevision === revision && summary.models.includes(item)
    && item.paths.includes(path) && path.status === 'isolated' && !recoveryBlockedReason(account, path, Date.now())
  if (!current() || path.verification === 'running') return
  const retry = path.verification === 'failed'
  path.verification = 'running'
  await new Promise(resolve => setTimeout(resolve, 1800))
  if (!current() || path.verification !== 'running') {
    if (path.verification === 'running') path.verification = retry ? 'failed' : undefined
    return
  }
  path.lastCheckedAt = new Date().toISOString()
  if (!retry) {
    path.verification = 'failed'
    path.reason = 'HTTP 504 · 模拟上游响应超时'
    path.recovery = '验证失败，仍处于隔离状态'
    path.retryEligibleAt = new Date(Date.now() + 3000).toISOString()
    return 'failed'
  }
  path.verification = 'succeeded'
  path.status = 'normal'
  path.lastSuccessAt = path.lastCheckedAt
  delete path.reason
  delete path.recovery
  delete path.retryEligibleAt
  delete path.dormant
  item.lastSuccessAt = path.lastSuccessAt
  item.status = item.paths.some(other => other.status === 'isolated') ? 'partial' : 'normal'
  if (item.status === 'normal') {
    summary.abnormal--
    summary.normal++
  }
  return 'succeeded'
}
