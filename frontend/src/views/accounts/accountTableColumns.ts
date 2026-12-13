import type { AccountListSortField, AccountListSortParam } from '@/api/client'
import type { ResponsiveDataListSort, TableSortOrder } from '@/components/responsiveDataListSorting'
import type { AccountListItem } from '@/types/domain'

export type AccountTableSortOrderResolver = (field: AccountListSortField) => TableSortOrder

export function buildAccountTableColumns(isManagementView: boolean, sortOrder: AccountTableSortOrderResolver): Array<Record<string, unknown>> {
  // 2026-12-02 账户去供应商化：删除「供应商 / 协议」列（vendor 只保留在模型
  // 广场/目录语境；账户身份由名称、协议字段与模型事实表达）。
  const baseColumns: Array<Record<string, unknown>> = [
    { title: '名称', dataIndex: 'name', key: 'name', width: 230, fixed: 'left' }
  ]
  if (isManagementView) {
    baseColumns.push(sortableColumn({ title: '系统账户', key: 'systemAccount', width: 180 }, 'systemAccount', sortOrder))
  }
  baseColumns.push(
    { title: '限频', key: 'concurrency', width: 150, align: 'center' },
    sortableColumn({ title: '状态', key: 'status', width: 120, align: 'center' }, 'status', sortOrder),
    sortableColumn({ title: '优先级', dataIndex: 'priority', key: 'priority', width: 90 }, 'priority', sortOrder),
    { title: '用量(日)', key: 'usage', width: 180 },
    { title: '标签', key: 'tags', width: 160 },
    { title: '代理', key: 'proxy', width: 180 },
    { title: '加入分组', key: 'group', width: 240, className: 'account-group-column' },
    sortableColumn({ title: '最近使用时间', key: 'lastUsedAt', width: 180 }, 'lastUsedAt', sortOrder),
    sortableColumn({ title: '账户到期时间', key: 'accountExpiresAt', width: 180 }, 'accountExpiresAt', sortOrder),
    { title: '时间计划', key: 'availabilitySchedule', width: 220 },
    { title: '说明', dataIndex: 'notes', key: 'notes', width: 200 },
    { title: '操作', key: 'actions', fixed: 'right' }
  )
  return baseColumns
}

export function accountColumnSortOrder(sorts: AccountListSortParam[], field: AccountListSortField): TableSortOrder {
  const sort = sorts.find((item) => item.field === field)
  if (!sort) return null
  return sort.order === 'asc' ? 'ascend' : 'descend'
}

/**
 * 给已套用列设置的列换一套排序状态：表头的排序方向跟随调用方给的 sorts，而不是
 * 列定义里烘进去的那一份（成员页的列排序独立于主列表的服务端排序状态）。
 */
export function withAccountTableSortOrder(
  columns: Array<Record<string, unknown>>,
  sorts: AccountListSortParam[]
): Array<Record<string, unknown>> {
  return columns.map((column) => {
    const field = typeof column.key === 'string' ? accountSortFieldFromColumn(column.key) : undefined
    return field ? { ...column, sortOrder: accountColumnSortOrder(sorts, field) } : column
  })
}

export function normalizeAccountTableSorts(sorts: ResponsiveDataListSort[]): AccountListSortParam[] {
  const mappedSorts = sorts
    .map((sort) => {
      const field = accountSortFieldFromColumn(sort.columnKey)
      if (!field) return undefined
      return {
        field,
        order: sort.order === 'ascend' ? 'asc' : 'desc',
        priority: sort.priority
      }
    })
    .filter((sort): sort is AccountListSortParam & { priority: number } => Boolean(sort))
    .sort((left, right) => right.priority - left.priority)
  return normalizeAccountTableSortParams(mappedSorts)
}

export function normalizeAccountTableSortParams(sorts: AccountListSortParam[]): AccountListSortParam[] {
  const seenFields = new Set<AccountListSortField>()
  const inputSorts = sorts.filter((sort) => {
    if (!accountSortFields.includes(sort.field) || seenFields.has(sort.field)) return false
    seenFields.add(sort.field)
    return sort.order === 'asc' || sort.order === 'desc'
  })
  const prioritySort = inputSorts.find((sort) => sort.field === 'priority') ?? { field: 'priority', order: 'asc' }
  const statusSort = inputSorts.find((sort) => sort.field === 'status')
  const normalizedSorts = [
    prioritySort,
    ...(statusSort ? [statusSort] : []),
    ...inputSorts.filter((sort) => sort.field !== 'priority' && sort.field !== 'status')
  ]
  return normalizedSorts.map(({ field, order }) => ({ field, order }))
}

function accountSortFieldFromColumn(columnKey: string): AccountListSortField | undefined {
  if (accountSortFields.includes(columnKey as AccountListSortField)) return columnKey as AccountListSortField
  return undefined
}

function sortableColumn(column: Record<string, unknown>, field: AccountListSortField, sortOrder: AccountTableSortOrderResolver): Record<string, unknown> {
  return {
    ...column,
    sorter: { multiple: accountSortMultiple(field) },
    sortOrder: sortOrder(field)
  }
}

function accountSortMultiple(field: AccountListSortField): number {
  const index = accountSortFields.indexOf(field)
  return index >= 0 ? accountSortFields.length - index : 1
}

const accountSortFields: AccountListSortField[] = [
  'priority',
  'status',
  'superPriority',
  'fallback',
  'systemAccount',
  'lastUsedAt',
  'accountExpiresAt'
]

export const accountSelectionColumnWidth = 32

export function tableColumnKey(column: { key?: unknown; dataIndex?: unknown }): string {
  return String(column.key ?? column.dataIndex ?? '')
}

export function accountTableScrollX(isManagementView: boolean): number {
  // 「类型」列删除后总宽同步 -120；「限频」列宽 100→150（RPM 设计 §6.2 单行双数对 + 一体化双输入）；
  // 2026-12-02 账户去供应商化再删除「供应商 / 协议」列（-200）。
  return (isManagementView ? 2470 : 2290) + accountSelectionColumnWidth
}

export function accountTableScrollY(): string {
  return 'calc(100dvh - 286px)'
}

export type AccountTableRecord = AccountListItem
