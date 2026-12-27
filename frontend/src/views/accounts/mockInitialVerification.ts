import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import { chatTestProtocolLabel, mockListChatTargets } from './accountChatDraftTest'
import { healthGroup, type HealthPath, type ModelHealthRow, type ModelHealthSummary } from './accountModelHealth'
import { verificationBlockedReason, waitForMockVerification } from './mockModelRecovery'

export function unverifiedTargets(account: AccountListItem, item: ModelHealthRow) {
  const chat = mockListChatTargets(account)
  if (!chat?.models.includes(item.model)) return []
  const known = new Set(item.paths.map(path => path.mode))
  return chat.option(item.model).testEndpointModes
    .filter(mode => !known.has(mode))
    .map(mode => {
      const protocol = chat.faces.get(mode)!
      return { value: mode, protocol, label: chatTestProtocolLabel(protocol, mode) }
    })
}

// 只有本地演示模型的指定组合模拟故障或超时，不能由目录推断真实可用性。
export async function verifyUnobservedPath(
  account: AccountListItem,
  summary: ModelHealthSummary,
  item: ModelHealthRow,
  mode: AccountSupportedEndpointMode,
  signal?: AbortSignal
) {
  const revision = account.configRevision
  const current = () => !signal?.aborted && account.configRevision === revision && summary.models.includes(item)
    && !verificationBlockedReason(account, Date.now())
  if (!current() || item.initialCheck?.state === 'running') return
  const target = unverifiedTargets(account, item).find(option => option.value === mode)
  if (!target) return
  item.initialCheck = { mode, state: 'running' }
  await waitForMockVerification(1500, signal)
  if (item.initialCheck?.mode !== mode || item.initialCheck.state !== 'running') return
  delete item.initialCheck
  if (!current() || !unverifiedTargets(account, item).some(option => option.value === mode)) return
  if (item.model === 'demo-model-3' && mode === 'chat_sse') {
    item.initialCheck = { mode, state: 'unknown' }
    return { label: target.label, status: 'unknown' as const }
  }

  const checked = new Date().toISOString()
  const isolated = item.model === 'demo-model-2' && mode === 'chat_sse'
  const path: HealthPath = isolated
    ? { protocol: target.protocol, mode, status: 'isolated', lastCheckedAt: checked,
        reason: 'HTTP 400 · 上游明确拒绝该模型的流式请求' }
    : { protocol: target.protocol, mode, status: 'normal', lastCheckedAt: checked, lastSuccessAt: checked }
  item.paths.push(path)
  if (!isolated) item.lastSuccessAt = checked
  syncModelHealth(account, summary, item)
  return { label: target.label, status: path.status }
}

// 多条路径共用一个模型计数，仅在模型所属分组变化时调整摘要。
export function syncModelHealth(account: AccountListItem, summary: ModelHealthSummary, item: ModelHealthRow) {
  const before = healthGroup(item.status)
  const hasFailure = item.paths.some(p => p.status === 'isolated')
  const hasSuccess = item.paths.some(p => p.status === 'normal')
  if (!hasFailure) item.status = 'normal'
  else if (hasSuccess) item.status = 'partial'
  else item.status = unverifiedTargets(account, item).length ? 'abnormal' : 'isolated'
  const after = healthGroup(item.status)
  if (before !== after) {
    summary[before]--
    summary[after]++
  }
}
