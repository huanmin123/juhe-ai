import { formatMillisecondsAsSeconds } from '@/shared/formatters'
import type { ProxyPoolMemberDetail, ProxyPoolStrategy } from '@/types/domain'

// 代理池管理页展示辅助（代理池设计 §9.1）。

export const proxyPoolStrategyOptions: Array<{ label: string; value: ProxyPoolStrategy }> = [
  { label: '轮询', value: 'round_robin' },
  { label: '权重', value: 'weighted' }
]

export function proxyPoolStrategyText(strategy: string): string {
  return proxyPoolStrategyOptions.find((option) => option.value === strategy)?.label ?? strategy
}

export function proxyPoolStrategyColor(strategy: string): string {
  return strategy === 'weighted' ? 'gold' : 'blue'
}

export function formatPoolMemberLatency(value?: number): string {
  return formatMillisecondsAsSeconds(value)
}

/** 池成员可分配判定（§6.2 可分配成员），与后端 assignablePredicate 同口径：
 * 成员启用 + 代理启用 + 代理检测未失败（test_status !== 'failed'，空/unknown/warning/passed
 * 均可分配，分配门统一收敛到代理检测）。前端按当前表单值计算，
 * 使成员启停未保存前「可分配」即时刷新，不依赖服务端快照字段。 */
export function isPoolMemberAssignable(
  member: Pick<ProxyPoolMemberDetail, 'memberEnabled' | 'enabled' | 'testStatus'>
): boolean {
  return member.memberEnabled
    && member.enabled
    && member.testStatus !== 'failed'
}

export function poolMemberAssignableText(
  member: Pick<ProxyPoolMemberDetail, 'memberEnabled' | 'enabled' | 'testStatus'>
): string {
  if (!member.memberEnabled) return '成员已停用'
  if (!member.enabled) return '代理已停用'
  if (!isPoolMemberAssignable(member)) return '代理检测失败'
  return '可分配'
}

export function poolMemberAssignableColor(
  member: Pick<ProxyPoolMemberDetail, 'memberEnabled' | 'enabled' | 'testStatus'>
): string {
  if (!member.memberEnabled || !member.enabled) return 'default'
  return isPoolMemberAssignable(member) ? 'green' : 'gold'
}

// 代理协议/检测状态/延迟沿用代理管理页的既有展示口径（同一字段来源），
// 避免池成员表复制一套颜色与文案。
export { formatLatency, proxyTypeColor, testStatusColor, testStatusText } from './proxyDisplay'
