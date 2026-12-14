import { message } from '@/lib/antd'
import { computed, onBeforeUnmount, ref } from 'vue'

import { api } from '@/api/client'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { rememberAccountLabels, rememberAccountSelection } from '@/shared/accountLabelCache'
import { mergeSelectedGroupOptions, rememberGroupLabels } from '@/shared/groupLabelCache'
import type { AccountOptionSummary, GroupOptionSummary } from '@/types/domain'
import { mergeOptionsById, normalizeSearchKeyword, selectedAccountFromOptions, selectedGroupFromOptions } from './authorizationOptionHelpers'
import { createAuthorizationSearchScheduler } from './authorizationSearchScheduler'
import { ensureSelectedAccountOption, ensureSelectedGroupOption } from './authorizationSelectedOptionLoaders'
import type { AuthorizationUsageResourceFilters } from './authorizationUsageFilters'

export interface AuthorizationUsageResourceFiltersConfig {
  /** 已选授权资源经远程确认不存在时由页面重新查询列表（筛选已在本组合式内清空）。 */
  onMissingSelectedResourceId?: () => void
}

export function useAuthorizationUsageResourceFilters(
  filters: AuthorizationUsageResourceFilters,
  config: AuthorizationUsageResourceFiltersConfig = {}
) {
  const { isManagementView, scopedSystemAccountId } = useScopedMenuView()
  const accounts = ref<AccountOptionSummary[]>([])
  const groups = ref<GroupOptionSummary[]>([])
  const resourceOptionsLoading = ref(false)
  const resourceOptionLimit = 50
  const searchDelayMs = 250
  let requestId = 0
  let selectedResourceId = 0
  let loadingKey: string | undefined
  let loadingPromise: Promise<void> | undefined
  const searchKeyword = ref('')
  const selectedResourceOwnerSystemAccountId = computed(() => {
    return isManagementView.value ? scopedSystemAccountId(filters.resourceOwnerSystemAccountId) : undefined
  })
  const resourceGroupDisabled = computed(() => {
    return isManagementView.value && filters.resourceType === 'group' && !selectedResourceOwnerSystemAccountId.value
  })
  const ownAuthorizableAccounts = computed(() => accounts.value.filter((account) => account.permissions?.canAuthorize !== false))
  const ownAuthorizableGroups = computed(() => groups.value.filter((group) => group.permissions?.canAuthorize !== false))
  const resourceOptions = computed(() => {
    if (filters.resourceType === 'all') return []
    if (resourceGroupDisabled.value) return []
    if (filters.resourceType === 'account') {
      return ownAuthorizableAccounts.value
        .filter((account) => matchesSelectedResourceOwner(account))
        .map((account) => ({ label: account.name, value: account.id }))
    }
    return mergeSelectedGroupOptions(ownAuthorizableGroups.value
      .filter((group) => matchesSelectedResourceOwner(group))
      .map((group) => ({ label: group.name, value: group.id })), [filters.resourceId], [filters.resourceGroup])
  })

  async function loadAuthorizableResourceOptions(keyword = searchKeyword.value) {
    searchKeyword.value = keyword
    if (filters.resourceType === 'all') {
      accounts.value = []
      groups.value = []
      filters.resourceAccount = undefined
      filters.resourceGroup = undefined
      loadingKey = undefined
      loadingPromise = undefined
      return
    }
    if (resourceGroupDisabled.value) {
      requestId += 1
      accounts.value = []
      groups.value = []
      resetResourceId()
      resourceOptionsLoading.value = false
      loadingKey = undefined
      loadingPromise = undefined
      return
    }
    const ownerSystemAccountId = selectedResourceOwnerSystemAccountId.value
    const normalizedKeyword = normalizeSearchKeyword(keyword)
    const requestKey = JSON.stringify([filters.resourceType, ownerSystemAccountId ?? '', normalizedKeyword ?? '', filters.resourceId ?? ''])
    if (loadingKey === requestKey && loadingPromise) {
      return loadingPromise
    }
    const currentRequestId = ++requestId
    resourceOptionsLoading.value = true
    loadingKey = requestKey
    loadingPromise = (async () => {
      try {
        const resourceType: 'account' | 'group' = filters.resourceType === 'account' ? 'account' : 'group'
        const result = resourceType === 'account'
          ? await loadAccountOptions()
          : await loadGroupOptions()
        if (currentRequestId !== requestId) return
        applyResourceOptions(resourceType, result, currentRequestId)

        async function loadAccountOptions(): Promise<AccountOptionSummary[]> {
          const baseOptions = await (isManagementView.value
              ? api.accounts.options({ systemAccountId: ownerSystemAccountId, keyword: normalizedKeyword, limit: resourceOptionLimit })
              : api.myAccounts.options({ keyword: normalizedKeyword, limit: resourceOptionLimit }))
          if (currentRequestId !== requestId) return []
          return await ensureSelectedAccountOption(
            baseOptions,
            filters.resourceId,
            ownerSystemAccountId,
            isManagementView.value,
            missingResourceHandler()
          )
        }

        async function loadGroupOptions(): Promise<GroupOptionSummary[]> {
          const baseOptions = await (isManagementView.value
              ? api.groups.authorizationOptions({ systemAccountId: ownerSystemAccountId, keyword: normalizedKeyword, limit: resourceOptionLimit })
              : api.myGroups.authorizationOptions({ keyword: normalizedKeyword, limit: resourceOptionLimit }))
          if (currentRequestId !== requestId) return []
          return await ensureSelectedGroupOption(
            baseOptions,
            filters.resourceId,
            ownerSystemAccountId,
            isManagementView.value,
            missingResourceHandler()
          )
        }
      } catch (error) {
        if (currentRequestId !== requestId) return
        console.error(error)
        message.error(filters.resourceType === 'account' ? '加载 AI 账户失败' : '加载分组失败')
      } finally {
        if (currentRequestId === requestId && loadingKey === requestKey) {
          loadingKey = undefined
          loadingPromise = undefined
        }
        if (currentRequestId === requestId) {
          resourceOptionsLoading.value = false
        }
      }
    })()
    return loadingPromise
  }

  function applyResourceOptions(
    resourceType: 'account' | 'group',
    nextOptions: AccountOptionSummary[] | GroupOptionSummary[],
    currentRequestId: number
  ): void {
    if (currentRequestId !== requestId || filters.resourceType !== resourceType) return
    // 候选已包含已选项（或当前没有已选项）时，此前挂起的深链接补拉已冗余，递增令牌作废；
    // 候选加载内部的按 ID 补齐失败、结果不含已选项时保留令牌，让迟到的补拉并入。
    const selectedId = filters.resourceId?.trim()
    if (!selectedId || nextOptions.some((item) => item.id === selectedId)) {
      selectedResourceId += 1
    }
    applyResourceTypeOptions(resourceType, nextOptions)
  }

  // 按类型落盘候选项并同步已选项名称，列表加载与深链接回显共用。
  function applyResourceTypeOptions(
    resourceType: 'account' | 'group',
    nextOptions: AccountOptionSummary[] | GroupOptionSummary[]
  ): void {
    if (resourceType === 'account') {
      const nextAccounts = nextOptions as AccountOptionSummary[]
      rememberAccountLabels(nextAccounts)
      syncResourceAccount(nextAccounts)
      accounts.value = nextAccounts
      groups.value = []
      return
    }
    const nextGroups = nextOptions as GroupOptionSummary[]
    rememberGroupLabels(nextGroups)
    syncResourceGroup(nextGroups)
    groups.value = nextGroups
    accounts.value = []
  }

  // 深链接回显：按已选资源 ID 只补拉已选项，不拉首页候选；
  // loader 内部吞错，加载失败时保持占位，用户展开下拉时仍按既有流程加载；
  // 管理面确认查不到时走缺失处理（清空筛选并提示），个人面查不到时保持已选项；
  // 落地时并入既有候选而不是整表替换，补拉晚于候选加载时不覆盖已加载列表。
  async function loadSelectedResourceOption(): Promise<void> {
    if (filters.resourceType === 'all' || resourceGroupDisabled.value) return
    if (!filters.resourceId?.trim()) return
    const resourceType: 'account' | 'group' = filters.resourceType === 'account' ? 'account' : 'group'
    const ownerSystemAccountId = selectedResourceOwnerSystemAccountId.value
    const currentRequestId = ++selectedResourceId
    if (resourceType === 'account') {
      const result = await ensureSelectedAccountOption([], filters.resourceId, ownerSystemAccountId, isManagementView.value, missingResourceHandler())
      if (currentRequestId !== selectedResourceId || filters.resourceType !== resourceType) return
      applyResourceTypeOptions(resourceType, mergeOptionsById(result, accounts.value))
      return
    }
    const result = await ensureSelectedGroupOption([], filters.resourceId, ownerSystemAccountId, isManagementView.value, missingResourceHandler())
    if (currentRequestId !== selectedResourceId || filters.resourceType !== resourceType) return
    applyResourceTypeOptions(resourceType, mergeOptionsById(result, groups.value))
  }

  // 已选授权资源经远程确认不存在或无权访问：清空筛选 ID 与成对已选名称并提示，
  // 由页面重新查询列表（通用组件规范 §3.5，待办 T361）；加载失败不动已选项。
  // 只在管理面启用：个人面的 by-ids 查询只返回本人名下的账户 / 分组，看不到别人
  // 授权给自己的资源，而个人面用量行引用的恰是这类资源，查不到不代表不存在。
  function missingResourceHandler(): ((id: string) => void) | undefined {
    return isManagementView.value ? handleMissingSelectedResource : undefined
  }

  function handleMissingSelectedResource(id: string): void {
    // 确认的是发起补拉时的那个资源；期间已切到别的资源则忽略，避免清掉新选择。
    if (filters.resourceId?.trim() !== id) return
    resetResourceId()
    message.warning('已移除不存在或无权访问的授权对象，请重新选择')
    config.onMissingSelectedResourceId?.()
  }

  function resetResourceId() {
    filters.resourceId = undefined
    filters.resourceAccount = undefined
    filters.resourceGroup = undefined
  }

  function handleResourceOptionsDropdown(open: boolean) {
    if (open) {
      void loadAuthorizableResourceOptions()
    }
  }

  const resourceOptionsSearch = createAuthorizationSearchScheduler({
    delayMs: searchDelayMs,
    keyword: searchKeyword,
    load: loadAuthorizableResourceOptions
  })
  const handleResourceOptionsSearch = resourceOptionsSearch.schedule
  const clearSearchTimer = resourceOptionsSearch.clear

  function resetResourceOptionsSearch() {
    searchKeyword.value = ''
    clearSearchTimer()
  }

  function invalidate(): void {
    clearSearchTimer()
    requestId += 1
    selectedResourceId += 1
    loadingKey = undefined
    loadingPromise = undefined
    resourceOptionsLoading.value = false
    accounts.value = []
    groups.value = []
  }

  function syncResourceGroup(nextGroups = groups.value): void {
    if (filters.resourceType !== 'group') {
      filters.resourceGroup = undefined
      return
    }
    filters.resourceAccount = undefined
    filters.resourceGroup = selectedGroupFromOptions(filters.resourceId, nextGroups, filters.resourceGroup)
  }

  function syncResourceAccount(nextAccounts = accounts.value): void {
    if (filters.resourceType !== 'account') {
      filters.resourceAccount = undefined
      return
    }
    filters.resourceGroup = undefined
    filters.resourceAccount = selectedAccountFromOptions(filters.resourceId, nextAccounts, filters.resourceAccount)
    rememberAccountSelection(filters.resourceAccount)
  }

  function matchesSelectedResourceOwner(resource: Pick<AccountOptionSummary | GroupOptionSummary, 'ownerSystemAccountId' | 'systemAccountId'>): boolean {
    const ownerSystemAccountId = selectedResourceOwnerSystemAccountId.value
    if (!ownerSystemAccountId) return true
    return (resource.ownerSystemAccountId ?? resource.systemAccountId) === ownerSystemAccountId
  }

  onBeforeUnmount(invalidate)

  return {
    isManagementView,
    scopedSystemAccountId,
    accounts,
    groups,
    selectedResourceOwnerSystemAccountId,
    resourceGroupDisabled,
    resourceOptions,
    resourceOptionsLoading,
    handleResourceOptionsDropdown,
    handleResourceOptionsSearch,
    invalidate,
    loadAuthorizableResourceOptions,
    loadSelectedResourceOption,
    resetResourceId,
    resetResourceOptionsSearch
  }
}
