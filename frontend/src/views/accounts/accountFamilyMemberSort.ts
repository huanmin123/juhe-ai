import type { AccountListItem } from '@/types/domain'
import type { AccountListSortParam } from '@/api/client'

/** 成员状态排序权重：与主列表 status 列的展示顺序一致。 */
const MEMBER_STATUS_SORT_RANK: Record<string, number> = {
  active: 0,
  pending_test: 1,
  temporary_unavailable: 2,
  rate_limited: 3,
  quality_isolated: 4,
  error: 5,
  disabled: 6
}

function optionalTimestamp(value?: string): number {
  if (!value) return Number.POSITIVE_INFINITY
  const timestamp = Date.parse(value)
  return Number.isNaN(timestamp) ? Number.POSITIVE_INFINITY : timestamp
}

function compareMemberRows(
  a: AccountListItem,
  b: AccountListItem,
  field: AccountListSortParam['field']
): number {
  switch (field) {
    case 'priority':
      return Math.sign(a.priority - b.priority)
    case 'superPriority':
      return Number(a.superPriorityEnabled === true) - Number(b.superPriorityEnabled === true)
    case 'fallback':
      return Number(a.fallbackEnabled === true) - Number(b.fallbackEnabled === true)
    case 'name':
      return Math.sign(a.name.localeCompare(b.name, 'zh-Hans-CN'))
    case 'systemAccount':
      return Math.sign((a.systemAccountName ?? a.systemAccountId ?? '').localeCompare(
        b.systemAccountName ?? b.systemAccountId ?? ''
      ))
    case 'concurrency':
      return Math.sign(a.concurrencyLimit - b.concurrencyLimit)
    case 'status':
      return (MEMBER_STATUS_SORT_RANK[a.status] ?? 8) - (MEMBER_STATUS_SORT_RANK[b.status] ?? 8)
    case 'accountExpiresAt':
      return Math.sign(optionalTimestamp(a.accountExpiresAt) - optionalTimestamp(b.accountExpiresAt))
    case 'lastUsedAt':
      return Math.sign(optionalTimestamp(a.lastUsedAt) - optionalTimestamp(b.lastUsedAt))
    default:
      return 0
  }
}

/**
 * 成员页的列排序（成员上限 20，在页面内完成，不触发列表重载）：可排序字段与主列表
 * 同一套，方向语义照后端 listOrderClause——最近使用时间为空的行恒排最后；其余按值
 * 比较。全部相等时保持成员原有顺序（对应 created_at / id 升序）。
 */
export function sortFamilyMemberRows(
  rows: AccountListItem[],
  sorts: AccountListSortParam[]
): AccountListItem[] {
  return [...rows].sort((a, b) => {
    for (const { field, order } of sorts) {
      if (field === 'lastUsedAt' && Boolean(a.lastUsedAt) !== Boolean(b.lastUsedAt)) {
        return a.lastUsedAt ? -1 : 1
      }
      const result = compareMemberRows(a, b, field)
      if (result !== 0) return order === 'asc' ? result : -result
    }
    return 0
  })
}
