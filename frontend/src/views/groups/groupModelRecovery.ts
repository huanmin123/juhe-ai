import type { GroupModelRecovery, GroupRecoveryPriority, GroupRecoveryStatus, GroupRecoveryTarget } from '@/api/domains/groups'
import { formatDateTimeToSeconds } from '@/shared/formatters'

export interface GroupRecoveryRow extends GroupRecoveryPriority {
  key: string
  status?: GroupRecoveryStatus
}

const reasons: Record<string, string> = {
  pending: '等待轮转',
  blocked: '等待可用名额',
  cooldown: '账户冷却中',
  backoff: '等待路径退避结束',
  forbidden: '禁止探测',
  no_candidates: '没有可查的候选来源',
  budget: '本轮可用额度已用完',
  limit: '补备用已停止，累计机会已耗尽',
  expired: '需求已过期，等待新请求',
  exhausted: '查找机会已耗尽',
  healthy: '本轮已满足需求',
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

export function recoveryIdle(status?: GroupRecoveryStatus): boolean {
  return !status || (status.running === 0 && ['expired', 'exhausted', 'limit', 'no_candidates', 'stopped', 'forbidden'].includes(status.reason))
}

export function recoveryEvidence(status?: GroupRecoveryStatus): string {
  if (!status?.recoveredAt || !['emergency', 'standby'].includes(status.lastRecovery ?? '')) return ''
  const mode = status.lastRecovery === 'emergency' ? '应急' : '补备用'
  const outcome = status.reisolated === true ? '曾再次隔离' : status.reisolated === false ? '未再次隔离' : '再次隔离情况待确认'
  return `最近恢复 ${formatDateTimeToSeconds(status.recoveredAt)} · ${mode}验证成功 · ${outcome}`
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
