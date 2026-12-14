import { onUnmounted, toValue, type MaybeRefOrGetter } from 'vue'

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

  // 模型系列自由输入逐键触发 update:value（a-auto-complete 无内置防抖），300ms
  // 防抖合并请求窗口；值即时落 filters（角标计数即时反映），仅请求延迟。
  let modelPrefixDebounce: ReturnType<typeof setTimeout> | undefined

  function cancelModelPrefixDebounce(): void {
    if (modelPrefixDebounce !== undefined) {
      clearTimeout(modelPrefixDebounce)
      modelPrefixDebounce = undefined
    }
  }

  function handleModelPrefixFilterChange(value: string): void {
    // 模型系列筛选（模型系列筛选设计 §3.4）：空串 = 不过滤；值按厂商 code 或
    // 自由前缀重建服务端分页窗口。长度下界 3（§3.1 用户裁决）：1-2 字的中间态
    // 只更新本地值（角标即时反映）而不触发请求——自由输入逐键会经过 1-2 字，
    // 放行会让列表在 400 报错间闪烁，也放大无意义请求量。
    const next = value.trim()
    options.filters.modelPrefix = next
    cancelModelPrefixDebounce()
    if (next !== "" && next.length < 3) {
      return
    }
    modelPrefixDebounce = setTimeout(() => {
      modelPrefixDebounce = undefined
      options.applyFilters()
    }, 300)
  }

  onUnmounted(cancelModelPrefixDebounce)

  function resetFilters(): void {
    cancelModelPrefixDebounce()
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
    filters.tagSelections = []
    if (filters.systemAccountId === allSystemAccountsValue) {
      filters.systemAccount = undefined
    }
    options.resetGroupOptionsSearch()
    options.resetFilterGroupOptionsSearch()
    options.resetFilterAccountTagOptions()
    options.handleAccountListSystemAccountFilterChange()
  }

  return {
    handleModelPrefixFilterChange,
    handleSystemAccountFilterChange,
    rememberAccountGroupLabels,
    resetFilters,
    syncFilterGroupSelection
  }
}
