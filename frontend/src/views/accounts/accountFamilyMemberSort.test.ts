import { describe, expect, it } from 'vitest'

import type { AccountListItem } from '@/types/domain'
import { sortFamilyMemberRows } from './accountFamilyMemberSort'

function member(overrides: Partial<AccountListItem>): AccountListItem {
  return {
    id: 'acc_member',
    name: '子账户',
    driverCode: 'gpt',
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    healthCheckModel: 'gpt-4o',
    healthCheckEndpointMode: 'chat_completions',
    schedulable: true,
    todayUsage: { requestCount: 0, totalTokens: 0, totalCost: 0 },
    permissions: { canEdit: true, canViewCredentials: true },
    ...overrides
  } as AccountListItem
}

describe('sortFamilyMemberRows', () => {
  it('优先级升序/降序只在页面内排序，不改原数组', () => {
    const rows = [
      member({ id: 'acc_2', priority: 20 }),
      member({ id: 'acc_1', priority: 10 }),
      member({ id: 'acc_3', priority: 30 })
    ]
    expect(sortFamilyMemberRows(rows, [{ field: 'priority', order: 'asc' }]).map((row) => row.id))
      .toEqual(['acc_1', 'acc_2', 'acc_3'])
    expect(sortFamilyMemberRows(rows, [{ field: 'priority', order: 'desc' }]).map((row) => row.id))
      .toEqual(['acc_3', 'acc_2', 'acc_1'])
    expect(rows.map((row) => row.id)).toEqual(['acc_2', 'acc_1', 'acc_3'])
  })

  it('状态按主列表展示顺序排序，未知状态排最后', () => {
    const rows = [
      member({ id: 'disabled', status: 'disabled' }),
      member({ id: 'active', status: 'active' }),
      member({ id: 'unknown', status: 'mystery' as AccountListItem['status'] }),
      member({ id: 'pending', status: 'pending_test' })
    ]
    expect(sortFamilyMemberRows(rows, [{ field: 'status', order: 'asc' }]).map((row) => row.id))
      .toEqual(['active', 'pending', 'disabled', 'unknown'])
  })

  it('最近使用时间为空的行恒排最后，与排序方向无关', () => {
    const rows = [
      member({ id: 'never' }),
      member({ id: 'older', lastUsedAt: '2026-12-01T00:00:00.000Z' }),
      member({ id: 'newer', lastUsedAt: '2026-12-10T00:00:00.000Z' })
    ]
    expect(sortFamilyMemberRows(rows, [{ field: 'lastUsedAt', order: 'asc' }]).map((row) => row.id))
      .toEqual(['older', 'newer', 'never'])
    expect(sortFamilyMemberRows(rows, [{ field: 'lastUsedAt', order: 'desc' }]).map((row) => row.id))
      .toEqual(['newer', 'older', 'never'])
  })

  it('多字段排序按给定顺序比较，全部相等时保持成员原有顺序', () => {
    const rows = [
      member({ id: 'acc_b', name: 'B', priority: 10 }),
      member({ id: 'acc_a', name: 'A', priority: 10 }),
      member({ id: 'acc_c', name: 'C', priority: 20 })
    ]
    expect(sortFamilyMemberRows(rows, [
      { field: 'priority', order: 'asc' },
      { field: 'name', order: 'asc' }
    ]).map((row) => row.id)).toEqual(['acc_a', 'acc_b', 'acc_c'])
  })
})
