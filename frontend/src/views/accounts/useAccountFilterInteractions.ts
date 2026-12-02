import { toValue, type MaybeRefOrGetter } from 'vue'

import { rememberGroupLabel } from '@/shared/groupLabelCache'
import type { AccountListItem, GroupOptionSummary } from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import type { AccountFilters } from './accountFormTypes'

interface UseAccountFilterInteractionsOptions {
  accounts: MaybeRefOrGetter<AccountListItem[]>
  applyFilters: () => void
  clearSelection: () => void
  filterGroupOptions: MaybeRefOrGetter<GroupOptionSummary[]>
  filters: AccountFilters
  handleAccountListSystemAccountFilterChange: () => void
  resetAccountListFilters: () => void
  resetFilterAccountTagOptions: () => void
  resetFilterGroupOptionsSearch: () => void
  resetGroupOptionsSearch: () => void
}

export function useAccountFilterInteractions(options: UseAccountFilterInteractionsOptions) {
  function rememberAccountGroupLabels(items: AccountListItem[]): void {
    for (const account of items) {
      rememberGroupLabel(account.boundGroupId, account.boundGroupName)
    }
  }

  function syncFilterGroupSelection(): void {
    const filters = options.filters
    if (!filters.groupId) {
      filters.group = undefined
      return
    }
    const group = toValue(options.filterGroupOptions).find((item) => item.id === filters.groupId)
    if (group) {
      filters.group = { id: group.id, name: group.name }
      return
    }
    const account = toValue(options.accounts).find((item) => item.boundGroupId === filters.groupId && item.boundGroupName)
    if (account?.boundGroupName) {
      filters.group = { id: filters.groupId, name: account.boundGroupName }
    }
  }

  function handleProviderFilterChange(value: string): void {
    // 供应商筛选（2026-12-02 走查裁决恢复）：分组实体已无供应商维度，切换时
    // 不再清空分组选择，直接按新供应商重建服务端分页窗口。
    options.filters.providerCode = value || 'all'
    options.applyFilters()
  }

  function resetFilters(): void {
    options.clearSelection()
    options.resetGroupOptionsSearch()
    options.resetFilterGroupOptionsSearch()
    options.resetFilterAccountTagOptions()
    options.resetAccountListFilters()
  }

  function handleSystemAccountFilterChange(): void {
    const filters = options.filters
    options.clearSelection()
    filters.groupId = ''
    filters.group = undefined
    filters.tagIds = []
    if (filters.systemAccountId === allSystemAccountsValue) {
      filters.systemAccount = undefined
    }
    options.resetGroupOptionsSearch()
    options.resetFilterGroupOptionsSearch()
    options.resetFilterAccountTagOptions()
    options.handleAccountListSystemAccountFilterChange()
  }

  return {
    handleProviderFilterChange,
    handleSystemAccountFilterChange,
    rememberAccountGroupLabels,
    resetFilters,
    syncFilterGroupSelection
  }
}
