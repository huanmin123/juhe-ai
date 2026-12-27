import type { GroupModelRecovery, GroupRecoveryPriority, GroupRecoveryStatus, GroupRecoveryTarget } from '@/api/domains/groups'

export interface GroupRecoveryRow extends GroupRecoveryPriority {
  key: string
  status?: GroupRecoveryStatus
}

const reasons: Record<string, string> = {
  pending: '等待轮转',
  blocked: '等待可用名额、冷却或退避结束',
  expired: '需求已过期',
  exhausted: '查找机会已耗尽',
  healthy: '已恢复',
  probing: '正在查找',
  stopped: '本轮已停止',
  unknown: '暂时无法确认'
}

const families: Record<string, string> = {
  chat_completions: 'Chat Completions',
  responses: 'Responses',
  messages: 'Messages',
  generate_content: 'Gemini GenerateContent',
  stream_generate_content: 'Gemini StreamGenerateContent'
}

export function recoveryFamilyName(family: string): string {
  return Object.hasOwn(families, family) ? families[family] : family
}

export function recoveryStatusText(status?: GroupRecoveryStatus): string {
  if (!status) return '等待新请求'
  return Object.hasOwn(reasons, status.reason) ? reasons[status.reason] : reasons.unknown
}

function targetKey(target: GroupRecoveryTarget) {
  return JSON.stringify([target.model, target.family])
}

export function recoveryRows(snapshot: GroupModelRecovery): GroupRecoveryRow[] {
  const rows = new Map<string, GroupRecoveryRow>()
  for (const status of snapshot.targets) {
    const key = targetKey(status)
    rows.set(key, { key, model: status.model, family: status.family, status, priority: false })
  }
  for (const target of snapshot.priority) {
    const key = targetKey(target)
    const active = rows.get(key)
    if (active) active.priority = true
    else rows.set(key, { key, model: target.model, family: target.family, priority: true })
  }
  return Array.from(rows.values())
}
