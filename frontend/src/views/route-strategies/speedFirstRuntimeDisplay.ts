import type { RouteStrategySpeedFirstLatencyRuntimeItem } from '@/types/domain'

/**
 * 速度优先运行态「策略分组」列展示文本（T360①，2026-12-15）：后端条目带
 * `groupName`（scope.groupId 的分组表展示名）；分组已删除或服务端解析不到时
 * 字段缺席，显示中文占位「已删除或未知」，不把裸 `grp_…` ID 当最终展示。
 */
export function speedFirstGroupDisplay(item: Pick<RouteStrategySpeedFirstLatencyRuntimeItem, 'groupName'>): string {
  const name = item.groupName?.trim()
  return name || '已删除或未知'
}
