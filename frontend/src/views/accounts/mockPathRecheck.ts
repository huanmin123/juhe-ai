import type { AccountListItem } from '@/types/domain'
import type { HealthPath, ModelHealthRow, ModelHealthSummary } from './accountModelHealth'
import { syncModelHealth } from './mockInitialVerification'
import { verificationBlockedReason, waitForMockVerification } from './mockModelRecovery'

// 只模拟已正常的精确路径。请求在途时，原有健康证据仍然有效。
export async function recheckMockPath(
  account: AccountListItem,
  summary: ModelHealthSummary,
  item: ModelHealthRow,
  path: HealthPath,
  signal?: AbortSignal
) {
  const revision = account.configRevision
  const { protocol, mode } = path
  const current = () => !signal?.aborted && account.configRevision === revision && summary.models.includes(item)
    && item.paths.includes(path) && path.status === 'normal' && path.protocol === protocol && path.mode === mode
    && !verificationBlockedReason(account, Date.now(), path)
  if (!current() || path.verification === 'running') return
  const previous = path.verification
  path.verification = 'running'
  await waitForMockVerification(1500, signal)
  if (path.verification !== 'running') return
  if (!current()) {
    path.verification = previous
    return
  }

  path.lastCheckedAt = new Date().toISOString()
  if (item.model === 'gpt-5' && mode === 'responses_sse') {
    path.verification = 'unknown'
    path.reason = '模拟上游响应超时'
    return 'unknown'
  }
  if (item.model === 'gpt-4.1-mini' && mode === 'chat_json') {
    delete path.verification
    path.status = 'isolated'
    path.reason = 'HTTP 503 · 已确认该模型的非流式请求不可用'
    syncModelHealth(account, summary, item)
    return 'isolated'
  }
  path.verification = 'rechecked'
  delete path.reason
  path.lastSuccessAt = path.lastCheckedAt
  item.lastSuccessAt = path.lastCheckedAt
  return 'normal'
}
