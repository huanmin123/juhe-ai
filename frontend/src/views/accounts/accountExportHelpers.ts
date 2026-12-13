import type { AccountExportFilters, AccountListSortParam } from '@/api/client'
import type { AccountListItem } from '@/types/domain'
import type { AccountStatusFilterValue } from './accountFormTypes'
import { accountStatusFilterQuery } from './accountListFilters'

export const ACCOUNT_EXPORT_MAX_ACCOUNTS = 500
/**
 * 含父行的整族导出与导入协议共用 50 账户上限（成员计入）；纯独立账户导出
 * 沿用 500。服务端 export.go 对 families 非空时按 50 校验，前端提前同口径提示。
 */
export const ACCOUNT_EXPORT_MAX_FAMILY_ACCOUNTS = 50

export function accountExportSelectionLimit(accounts: AccountListItem[]): number {
  return accounts.some((account) => account.rowType === 'family')
    ? ACCOUNT_EXPORT_MAX_FAMILY_ACCOUNTS
    : ACCOUNT_EXPORT_MAX_ACCOUNTS
}

export interface AccountExportFilterState {
  keyword: string
  /** 模型系列筛选（模型系列筛选设计 §3.4）：空串 = 不过滤。 */
  modelPrefix: string
  groupId: string
  tagIds: string[]
  status: AccountStatusFilterValue[]
}

export interface AccountExportTargetOption {
  id: string
  displayName?: string
}

export interface AccountExportTargetState {
  selectedSystemAccountId?: string
  selectedSystemAccountName?: string
  systemAccounts: AccountExportTargetOption[]
}

export function accountExportFiltersFromState(filters: AccountExportFilterState, sorts: AccountListSortParam[]): AccountExportFilters {
  // 导出与列表同口径：模型系列 / 状态筛选直接映射；时段外并入 active（时间计划闸门设计 §5.4，2026-11-07 裁决）。
  const statusQuery = accountStatusFilterQuery(filters.status)
  return {
    sorts,
    keyword: filters.keyword.trim() || undefined,
    modelPrefix: filters.modelPrefix.trim() || undefined,
    groupId: filters.groupId || undefined,
    tagIds: filters.tagIds.length ? filters.tagIds : undefined,
    status: statusQuery.status
  }
}

/**
 * 勾选导出载荷（父子账户设计 §10.4）：父行写 familyIds 并按整族嵌套导出，
 * 独立账户写 accountIds；两者可同时出现，服务端输出 v5。
 */
export function accountExportPayloadByIds(
  accounts: AccountListItem[]
): { accountIds?: string[]; familyIds?: string[] } {
  const accountIds = accounts
    .filter((account) => account.rowType !== 'family')
    .map((account) => account.id)
  const familyIds = accounts
    .filter((account) => account.rowType === 'family')
    .map((account) => account.id)
  return {
    ...(accountIds.length ? { accountIds } : {}),
    ...(familyIds.length ? { familyIds } : {})
  }
}

/** 导出上限按“独立账户 + 全部成员”合计（父行计 memberCount）。 */
export function accountExportSelectionSize(accounts: AccountListItem[]): number {
  return accounts.reduce((total, account) => (
    total + (account.rowType === 'family' ? Math.max(1, account.memberCount ?? 1) : 1)
  ), 0)
}

export function accountExportFilename(accountCount: number, targetState: AccountExportTargetState): string {
  const target = accountExportTargetSystemAccountLabel(targetState)
  const safeTarget = target.replace(/[<>:"/\\|?*\u0000-\u001f]+/g, '-').replace(/\s+/g, '-').replace(/-+/g, '-').replace(/^-|-$/g, '')
  const timestamp = new Date().toISOString().replace(/[:.]/g, '-')
  return `${safeTarget || 'AI账户'}-${accountCount}个账户-${timestamp}.json`
}

export function downloadJsonFile(filename: string, data: unknown): void {
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  URL.revokeObjectURL(url)
}

function accountExportTargetSystemAccountLabel(targetState: AccountExportTargetState): string {
  const { selectedSystemAccountId, selectedSystemAccountName, systemAccounts } = targetState
  if (!selectedSystemAccountId) return 'AI账户'
  const account = systemAccounts.find((item) => item.id === selectedSystemAccountId)
  return account?.displayName || selectedSystemAccountName || 'AI账户'
}
