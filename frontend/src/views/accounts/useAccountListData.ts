import { message } from '@/lib/antd'
import { computed, onBeforeUnmount, reactive, ref, watch, type ComputedRef } from 'vue'

import { api, type AccountListParams, type AccountListSortParam } from '@/api/client'
import type { ResponsiveDataListSort } from '@/components/responsiveDataListSorting'
import { authState } from '@/composables/useAuth'
import { usePageStateCache } from '@/composables/usePageStateCache'
import { loadProviderOptionsResource } from '@/composables/useProviderOptionsResource'
import { useRemoteSystemAccountOptions } from '@/composables/useRemoteSystemAccountOptions'
import { useResponsivePagedList } from '@/composables/useResponsivePagedList'
import { formatNumber } from '@/shared/formatters'
import { rememberGroupSelection } from '@/shared/groupLabelCache'
import { rememberPrincipalSelection } from '@/shared/principalLabelCache'
import type { AccountBalanceSnapshot, AccountListItem, AccountListResult, AccountMutationResult, AccountSummary, ProviderDefinition } from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  enrichProviderDefinitionsWithConnectors,
  resetAccountConnectorCatalogCache
} from './accountConnectorProviderDefinitions'
import type { AccountFilters } from './accountFormTypes'
import { ACCOUNT_PAGE_SIZE } from './accountOptions'
import { accountStatusFilterQuery, countActiveAccountFilters } from './accountListFilters'
import { normalizeAccountTableSortParams, normalizeAccountTableSorts } from './accountTableColumns'
import { canSelectAccountForBatch } from './accountRules'
import { isAbortError } from './accountTestTaskHelpers'
import {
  accountListHasAccumulatedPageWindow,
  accountListPageWindowChanged,
  mergeAccountListPageWithRevisionOverlays,
  replaceAccountBalanceSnapshot,
  replaceAccountListRow,
  type AccountListRevisionOverlay
} from './accountListMutations'

interface AccountsPageState {
  filters: AccountFilters
  pagination: { current: number; pageSize: number }
  sorts: AccountListSortParam[]
}

interface UseAccountListDataOptions {
  isManagementView: ComputedRef<boolean>
  // 当前能力域（来自 route.meta.capabilityDomain）：列表请求按域过滤，页状态缓存按域隔离。
  capabilityDomain: ComputedRef<AccountCapabilityDomain>
  scopedSystemAccountId: (filterValue?: string) => string | undefined
  onLoaded?: (selectableAccountIds: Set<string>) => void
}

interface AccountListLoadOptions extends Record<string, unknown> {
  forceData?: boolean
  requestIdentity?: number
}

interface ProviderDefinitionRequest {
  requestId: number
  promise: Promise<ProviderDefinition | undefined>
}

interface AccountOptionsRequest {
  requestId: number
  promise: Promise<void>
}

const defaultAccountsPageState = (): AccountsPageState => ({
  filters: { keyword: '', modelPrefix: '', groupId: '', group: undefined, tagIds: [], tagSelections: [], status: [], systemAccountId: allSystemAccountsValue, systemAccount: undefined },
  pagination: { current: 1, pageSize: ACCOUNT_PAGE_SIZE },
  sorts: [{ field: 'priority', order: 'asc' }]
})

// 模型系列筛选服务端契约下界 3 字（模型系列筛选设计 §3.1 用户裁决）：
// 非空但不足 3 字的值视同不过滤（清空），保证任何来源（持久化恢复、编程
// 设置）进入列表请求的值都合法，与 useAccountFilterInteractions 的输入
// 守卫（1-2 字中间态不触发请求）同口径。
function sanitizedModelPrefix(value: string): string {
  const trimmed = value.trim()
  return trimmed !== '' && trimmed.length < 3 ? '' : trimmed
}

export function useAccountListData(options: UseAccountListDataOptions) {
  // 页状态缓存 key 显式包含能力域：六域路由共用本视图，跨域的筛选/分页/排序互不串写。
  // 八条域路由按 path 强制重建组件实例，key 在每次挂载时随当前域固定。
  const capabilityDomain = options.capabilityDomain
  const pageStateCache = usePageStateCache<AccountsPageState>(`accounts:${capabilityDomain.value}`, defaultAccountsPageState, { version: 10 })
  const initialPageState = pageStateCache.read()
  // 模型系列筛选恢复守卫（T338）：服务端契约下界 3 字（模型系列筛选设计 §3.1
  // 用户裁决），持久化状态可能残留历史短值——恢复时短值视同不过滤，避免首屏
  // 列表请求被服务端 400 拒绝（与 useAccountFilterInteractions 输入守卫同口径）。
  initialPageState.filters.modelPrefix = sanitizedModelPrefix(initialPageState.filters.modelPrefix)
  rememberGroupSelection(initialPageState.filters.group)
  rememberPrincipalSelection(initialPageState.filters.systemAccount)
  const providers = ref<ProviderDefinition[]>([])
  // connector-options 投影装载态（P5c2）：唯一来源是 registry 投影，失败不回落
  // 本地常量；页面必须能观察 loading/error 并重试。
  const connectorCatalogLoading = ref(false)
  const connectorCatalogError = ref<unknown>(undefined)
  const providerDefinitions = ref<ProviderDefinition[]>([])
  const providerDefinitionsLoading = ref(false)
  const providerDefinitionsLoaded = ref(false)
  const providerDefinitionsScopeKey = ref('')
  const providerDefinitionsInFlight = new Map<string, ProviderDefinitionRequest>()
  let providerDefinitionsRequestId = 0
  const accountOptionsLoaded = ref(false)
  const accountOptionsScopeKey = ref('')
  const accountOptionsInFlight = new Map<string, AccountOptionsRequest>()
  let accountOptionsRequestId = 0
  // 供应商筛选下拉的轻量 options 装载态（2026-12-02 走查裁决恢复筛选）：下拉
  // 首次展开时经 loadAccountOptions 按需加载，列表首屏不预取。
  const providerOptionsLoading = ref(false)
  const accountSorts = ref<AccountListSortParam[]>(normalizeAccountTableSortParams(initialPageState.sorts))
  const filters = reactive<AccountFilters>({ ...initialPageState.filters })
  let listRequestController: AbortController | undefined
  const {
    handleDropdown: handleSystemAccountOptionsDropdown,
    handleSearch: handleSystemAccountOptionsSearch,
    invalidate: invalidateSystemAccountOptions,
    loading: systemAccountOptionsLoading,
    resetSearch: resetSystemAccountOptionsSearch,
    systemAccounts
  } = useRemoteSystemAccountOptions({
    enabled: () => options.isManagementView.value,
    onMissingSelectedIds: (ids) => {
      if (!ids.includes(filters.systemAccountId)) return
      filters.systemAccountId = allSystemAccountsValue
      filters.systemAccount = undefined
      resetAccountPagination()
      void loadData({ forceOptions: true })
    },
    selectedIds: () => [filters.systemAccountId]
  })

  const accountScopeParams = computed(() => {
    const systemAccountId = options.scopedSystemAccountId(filters.systemAccountId)
    return systemAccountId ? { systemAccountId } : undefined
  })
  const activeAdvancedFilterCount = computed(() => countActiveAccountFilters(filters, options.isManagementView.value, allSystemAccountsValue))
  let listMutationRevision = 0
  const listRevisionOverlays = new Map<string, AccountListRevisionOverlay>()
  const {
    items: accounts,
    loading,
    mobileHasMore: mobileHasMoreAccounts,
    mobileLoadingMore,
    pagination: accountPagination,
    tablePagination: accountTablePagination,
    handleTableChange: handleAccountTableChange,
    loadData,
    loadMoreMobile: loadMoreMobileAccounts,
    invalidatePendingLoads,
    removeItems: removeAccountItems,
    refreshMobile: refreshMobileAccountsCached,
    resetPagination: resetAccountListPagination,
  } = useResponsivePagedList<AccountListItem, AccountListLoadOptions>({
    pageSize: ACCOUNT_PAGE_SIZE,
    initialPagination: initialPageState.pagination,
    showTotal: (total, range, context) => context?.hasMore
      ? `已加载到第 ${formatNumber(range?.[1] ?? Math.max(0, total - 1))} 个账户，还有更多`
      : `共 ${formatNumber(total)} 个账户`,
    fetchPage: async (_loadOptions, pageState) => {
      const requestAuthRevision = authState.revision.value
      const requestMutationRevision = listMutationRevision
      const systemAccountId = options.isManagementView.value ? accountScopeParams.value?.systemAccountId : undefined
      const accountList = await fetchAccountList(systemAccountId, pageState)
      return {
        get superseded() {
          return requestAuthRevision !== authState.revision.value
            || requestMutationRevision !== listMutationRevision
        },
        items: accountList.items,
        page: accountList.page,
        pageSize: accountList.pageSize,
        total: accountList.total,
        hasMore: accountList.hasMore
      }
    },
    requestSignature: (_loadOptions, pageState) => {
      const systemAccountId = options.isManagementView.value ? accountScopeParams.value?.systemAccountId : undefined
      return [
        authState.revision.value,
        options.isManagementView.value ? 'management' : 'self',
        _loadOptions.requestIdentity,
        accountListParams(systemAccountId, pageState)
      ]
    },
    transformItems: (nextItems, _loadOptions, _result, currentItems) => (
      mergeAccountListPageWithRevisionOverlays(nextItems, currentItems, listRevisionOverlays)
    ),
    onLoaded: () => {
      const selectableAccountIds = new Set(accounts.value.filter(canSelectAccountForBatch).map((account) => account.id))
      options.onLoaded?.(selectableAccountIds)
    },
    onError: (error) => {
      if (isAbortError(error)) return
      console.error(error)
      message.error('加载账户失败')
    }
  })
  const filteredAccounts = computed(() => accounts.value)
  const mobileRefreshing = computed(() => loading.value)
  const mobileVisibleAccounts = computed(() => filteredAccounts.value)
  function fetchAccountList(
    systemAccountId: string | undefined,
    pageState: { current: number; pageSize: number },
  ): Promise<AccountListResult> {
    listRequestController?.abort()
    const controller = new AbortController()
    listRequestController = controller
    const params = accountListParams(systemAccountId, pageState)
    const loadNetwork = () => options.isManagementView.value
      ? api.accounts.list(params, { signal: controller.signal })
      : api.myAccounts.list(accountListParams(undefined, pageState), { signal: controller.signal })
    return loadNetwork().finally(() => {
      if (listRequestController === controller) listRequestController = undefined
    })
  }

  function refreshData() {
    resetSystemAccountOptionsSearch()
    void loadData({ forceData: true })
  }

  async function refreshMobileAccounts(): Promise<void> {
    await refreshMobileAccountsCached({ forceData: true })
  }

  function applyFilters() {
    filters.keyword = filters.keyword.trim()
    resetAccountPagination()
    void loadData()
  }

  function handleAccountTableChangeAndLoad(paginationInfo: unknown): void {
    handleAccountTableChange(paginationInfo)
  }

  async function handleAccountSortChange(sorts: ResponsiveDataListSort[]) {
    accountSorts.value = normalizeAccountTableSorts(sorts)
    resetAccountPagination()
    await loadData()
  }

  function handleSystemAccountFilterChange() {
    resetSystemAccountOptionsSearch()
    resetAccountPagination()
    void loadData({ forceOptions: true })
  }

  function resetFilters() {
    const defaults = defaultAccountsPageState()
    Object.assign(filters, defaults.filters)
    accountSorts.value = defaults.sorts
    resetSystemAccountOptionsSearch()
    resetAccountListPagination()
    pageStateCache.clear()
    void loadData()
  }

  function resetAccountPagination() {
    accountPagination.current = 1
    resetAccountListPagination()
  }

  function focusCreatedAccount(account: AccountSummary): void {
    filters.keyword = account.name
    filters.modelPrefix = ''
    filters.groupId = ''
    filters.group = undefined
    filters.tagIds = []
    filters.tagSelections = []
    filters.status = []
    resetAccountPagination()
  }

  function removeLoadedAccount(accountId: string): boolean {
    if (!accounts.value.some((account) => account.id === accountId)) return false
    listMutationRevision += 1
    return removeAccountItems((account) => account.id === accountId) > 0
  }

  function updateLoadedAccountBalance(accountId: string, snapshot: AccountBalanceSnapshot | undefined): boolean {
    const nextAccounts = replaceAccountBalanceSnapshot(accounts.value, accountId, snapshot)
    if (nextAccounts === accounts.value) return false
    listMutationRevision += 1
    accounts.value = nextAccounts
    return true
  }

  function updateLoadedAccountRevision(accountId: string, configRevision: number): boolean {
    const accountIndex = accounts.value.findIndex((account) => account.id === accountId)
    if (accountIndex < 0) return false
    const current = accounts.value[accountIndex]
    if (Number.isInteger(current.configRevision) && Number(current.configRevision) >= configRevision) return false
    listMutationRevision += 1
    const nextAccounts = [...accounts.value]
    const updated = { ...current, configRevision }
    nextAccounts[accountIndex] = updated
    accounts.value = nextAccounts
    listRevisionOverlays.set(accountId, { configRevision, row: updated })
    return true
  }

  function markAccountMutation(mutation: AccountMutationResult): boolean {
    const current = accounts.value.find((account) => account.id === mutation.id)
    const revision = Number(mutation.configRevision)
    const currentRevision = Number(current?.configRevision)
    const advancesRevision = Number.isInteger(revision)
      && revision >= 1
      && (!Number.isInteger(currentRevision) || revision > currentRevision)
    if (!mutation.authorizationInstancesAffected && mutation.changedFields.length === 0 && !advancesRevision) return false
    listMutationRevision += 1
    if (!current || !Number.isInteger(revision) || revision < 1) return true
    const overlayRow = advancesRevision ? { ...current, configRevision: revision } : current
    if (advancesRevision) {
      const nextAccounts = [...accounts.value]
      nextAccounts[nextAccounts.findIndex((account) => account.id === mutation.id)] = overlayRow
      accounts.value = nextAccounts
    }
    listRevisionOverlays.set(mutation.id, { configRevision: revision, row: overlayRow })
    return true
  }

  function accountUpdateAffectsPageWindow(account: AccountListItem): boolean {
    const current = accounts.value.find((item) => item.id === account.id)
    return Boolean(current && accountListPageWindowChanged(current, account, {
      filters,
      isManagementView: options.isManagementView.value,
      sorts: accountSorts.value
    }))
  }

  async function reloadAccountPageAfterMutation(): Promise<boolean> {
    if (accountListHasAccumulatedPageWindow(
      accounts.value.length,
      accountPagination.current,
      accountPagination.pageSize
    )) {
      resetAccountPagination()
    }
    return loadData({ forceData: true, quiet: true, requestIdentity: listMutationRevision })
  }

  function updateLoadedAccount(account: AccountListItem): boolean {
    const current = accounts.value.find((item) => item.id === account.id)
    if (!current) return false
    const nextAccounts = replaceAccountListRow(accounts.value, account)
    if (nextAccounts === accounts.value) return false
    const updated = nextAccounts.find((item) => item.id === account.id)
    if (!updated) return false
    const pageWindowChanged = accountListPageWindowChanged(current, updated, {
      filters,
      isManagementView: options.isManagementView.value,
      sorts: accountSorts.value
    })
    listMutationRevision += 1
    accounts.value = nextAccounts
    const updatedRevision = Number(updated.configRevision)
    if (Number.isInteger(updatedRevision) && updatedRevision >= 1) {
      listRevisionOverlays.set(account.id, { configRevision: updatedRevision, row: updated })
    }
    if (pageWindowChanged) void reloadAccountPageAfterMutation()
    return true
  }

  function snapshotPageState(): AccountsPageState {
    return {
      filters: { ...filters, tagIds: [...filters.tagIds], tagSelections: filters.tagSelections.map((tag) => ({ id: tag.id, name: tag.name })), status: [...filters.status] },
      pagination: { current: accountPagination.current, pageSize: accountPagination.pageSize },
      sorts: accountSorts.value
    }
  }

  async function loadAccountOptions(systemAccountId: string | undefined, force = false): Promise<void> {
    const scopeKey = accountProviderScopeKey(systemAccountId)
    if (!force && accountOptionsLoaded.value && accountOptionsScopeKey.value === scopeKey) {
      return
    }
    const existingRequest = !force ? accountOptionsInFlight.get(scopeKey) : undefined
    if (existingRequest?.requestId === accountOptionsRequestId) return existingRequest.promise

    if (accountOptionsScopeKey.value !== scopeKey) {
      providers.value = []
      accountOptionsLoaded.value = false
      accountOptionsScopeKey.value = ''
      // 作用域切换：投影状态随 providers 一起作废，避免旧 scope 的错误/加载态
      // 残留到新 scope。
      connectorCatalogError.value = undefined
      connectorCatalogLoading.value = false
    }

    const requestId = ++accountOptionsRequestId
    providerOptionsLoading.value = true
    const request = (async () => {
      let providerApplied = false
      try {
        let nextProviders: ProviderDefinition[] | undefined
        await loadProviderOptionsResource({
          apply: (options) => {
            nextProviders = options
          },
          force,
          includeDefinitions: false,
          isCurrent: () => isCurrentAccountOptionsRequest(requestId, scopeKey),
          isManagementView: options.isManagementView.value,
          systemAccountId
        })
        if (!isCurrentAccountOptionsRequest(requestId, scopeKey)) return
        if (!nextProviders) {
          accountOptionsLoaded.value = false
          accountOptionsScopeKey.value = ''
          return
        }
        providerApplied = true
        // 投影装配（P5c2）：身份清单拿到后再 enrich，装配成功才写入 providers。
        connectorCatalogLoading.value = true
        try {
          const enriched = await enrichProviderDefinitionsWithConnectors(nextProviders)
          if (!isCurrentAccountOptionsRequest(requestId, scopeKey)) return
          providers.value = enriched
          connectorCatalogError.value = undefined
        } catch (error) {
          if (!isCurrentAccountOptionsRequest(requestId, scopeKey)) return
          console.error(error)
          connectorCatalogError.value = error
          // 失败不得当作空投影清空已有档案：已装配过的 providers 保留；否则
          // 保留 identity-only 清单（筛选/展示可用，创建/编辑由页面错误态阻止）。
          if (!providers.value.some((provider) => provider.protocolProfiles.length > 0)) {
            providers.value = nextProviders
          }
        } finally {
          if (isCurrentAccountOptionsRequest(requestId, scopeKey)) connectorCatalogLoading.value = false
        }
        accountOptionsLoaded.value = providerApplied
        accountOptionsScopeKey.value = providerApplied ? scopeKey : ''
      } catch (error) {
        if (!isCurrentAccountOptionsRequest(requestId, scopeKey)) return
        // provider options 失败同样让表单不可用：置可观察错误态，创建/编辑入口
        // 据此阻止打开空档案表单，页面重试按钮重新走完整装载。
        console.error(error)
        connectorCatalogError.value = error
        throw error
      }
    })().finally(() => {
      const activeRequest = accountOptionsInFlight.get(scopeKey)
      if (activeRequest?.requestId === requestId) accountOptionsInFlight.delete(scopeKey)
      if (requestId === accountOptionsRequestId) providerOptionsLoading.value = false
    })
    accountOptionsInFlight.set(scopeKey, { requestId, promise: request })
    return request
  }

  /**
   * 确保 connector-options 投影已装配（P5c2）：创建/编辑入口在打开表单前调用。
   * 保持供应商 options 的按需加载语义——只有用户触发表单动作才发请求。已有
   * 失败态时不自动重试（由页面重试按钮驱动），避免每次点击都打网络。
   */
  async function ensureConnectorCatalog(): Promise<void> {
    if (providers.value.some((provider) => provider.protocolProfiles.length > 0)) return
    if (connectorCatalogError.value) return
    const systemAccountId = options.isManagementView.value
      ? accountScopeParams.value?.systemAccountId
      : undefined
    // loadAccountOptions 自带 scope 与 in-flight 去重：装载进行中时复用同一
    // promise，调用方 await 到真正完成（不留「loading 中立即返回」的假就绪）。
    // 错误态与竞态保护同样由它统一承担（含过期请求不写回）。
    await loadAccountOptions(systemAccountId, false).catch(() => undefined)
  }

  /**
   * 页面错误态重试（P5c2）：投影失败后重新装配当前 providers；options 本身
   * 未取得时走完整装载（options + enrich）。成功后更新 providers 并清除错误。
   */
  async function retryConnectorCatalog(): Promise<void> {
    const scopeKey = currentAccountProviderScopeKey()
    connectorCatalogError.value = undefined
    if (!providers.value.length) {
      const systemAccountId = options.isManagementView.value
        ? accountScopeParams.value?.systemAccountId
        : undefined
      await loadAccountOptions(systemAccountId, true).catch((error) => {
        // 失败已由 loadAccountOptions 置错误态（含代次判断），这里只保留日志。
        console.error(error)
      })
      return
    }
    connectorCatalogLoading.value = true
    try {
      const enriched = await enrichProviderDefinitionsWithConnectors(providers.value)
      if (scopeKey !== currentAccountProviderScopeKey()) return
      providers.value = enriched
    } catch (error) {
      if (scopeKey !== currentAccountProviderScopeKey()) return
      console.error(error)
      connectorCatalogError.value = error
    } finally {
      if (scopeKey === currentAccountProviderScopeKey()) connectorCatalogLoading.value = false
    }
  }

  async function ensureProviderDefinition(
    providerCode: string,
    systemAccountId?: string,
    force = false
  ): Promise<ProviderDefinition | undefined> {
    const code = providerCode.trim()
    if (!code) return undefined
    const usesCurrentListScope = options.isManagementView.value && systemAccountId === undefined
    const targetSystemAccountId = options.isManagementView.value
      ? systemAccountId ?? accountScopeParams.value?.systemAccountId
      : undefined
    const scopeKey = accountProviderScopeKey(targetSystemAccountId)
    const requestKey = JSON.stringify([scopeKey, code])
    const listScopeAnchorKey = usesCurrentListScope ? currentAccountProviderScopeKey() : undefined
    if (!force && providerDefinitionsScopeKey.value === scopeKey) {
      const cached = providerDefinitions.value.find((provider) => provider.code === code)
      if (cached) return cached
    }
    const existingRequest = !force ? providerDefinitionsInFlight.get(requestKey) : undefined
    if (existingRequest?.requestId === providerDefinitionsRequestId) return existingRequest.promise

    if (providerDefinitionsScopeKey.value !== scopeKey) {
      providerDefinitions.value = []
      providerDefinitionsLoaded.value = false
      providerDefinitionsScopeKey.value = ''
    }
    const requestId = ++providerDefinitionsRequestId
    providerDefinitionsLoading.value = true
    const request = (async () => {
      try {
        const definition = await api.providers.detail(
          code,
          options.isManagementView.value && targetSystemAccountId
            ? { systemAccountId: targetSystemAccountId }
            : undefined
        )
        if (!isCurrentProviderDefinitionsRequest(requestId, scopeKey, targetSystemAccountId, listScopeAnchorKey)) return undefined
        providerDefinitions.value = [
          ...providerDefinitions.value.filter((provider) => provider.code !== definition.code),
          definition
        ]
        providerDefinitionsLoaded.value = true
        providerDefinitionsScopeKey.value = scopeKey
        return definition
      } catch (error) {
        if (!isCurrentProviderDefinitionsRequest(requestId, scopeKey, targetSystemAccountId, listScopeAnchorKey)) return undefined
        throw error
      } finally {
        const activeRequest = providerDefinitionsInFlight.get(requestKey)
        if (activeRequest?.requestId === requestId) providerDefinitionsInFlight.delete(requestKey)
        if (requestId === providerDefinitionsRequestId) providerDefinitionsLoading.value = false
      }
    })()
    providerDefinitionsInFlight.set(requestKey, { requestId, promise: request })
    return request
  }

  function isCurrentAccountOptionsRequest(requestId: number, scopeKey: string): boolean {
    return requestId === accountOptionsRequestId && scopeKey === currentAccountProviderScopeKey()
  }

  function isCurrentProviderDefinitionsRequest(
    requestId: number,
    scopeKey: string,
    systemAccountId: string | undefined,
    listScopeAnchorKey?: string
  ): boolean {
    return requestId === providerDefinitionsRequestId
      && scopeKey === accountProviderScopeKey(systemAccountId)
      && (!listScopeAnchorKey || listScopeAnchorKey === currentAccountProviderScopeKey())
  }

  function currentAccountProviderScopeKey(): string {
    const systemAccountId = options.isManagementView.value
      ? accountScopeParams.value?.systemAccountId
      : undefined
    return accountProviderScopeKey(systemAccountId)
  }

  function accountProviderScopeKey(systemAccountId: string | undefined): string {
    const viewer = authState.currentUser.value
    return JSON.stringify([
      authState.revision.value,
      viewer?.id ?? 'anonymous',
      viewer?.role ?? 'anonymous',
      options.isManagementView.value ? 'management' : 'self',
      options.isManagementView.value ? systemAccountId ?? 'all' : 'self'
    ])
  }

  function accountListParams(systemAccountId: string | undefined, pageState: { current: number; pageSize: number }): AccountListParams {
    // 状态筛选直接映射 status 多值参数；时段外并入 active（时间计划闸门设计 §5.4，2026-11-07 裁决）。
    const statusQuery = accountStatusFilterQuery(filters.status)
    return {
      systemAccountId,
      sorts: accountSorts.value,
      page: pageState.current,
      pageSize: pageState.pageSize,
      domain: capabilityDomain.value,
      keyword: filters.keyword.trim() || undefined,
      // 模型系列筛选（模型系列筛选设计 §3.4）：空串 = 不过滤，不下发参数；
      // 不足 3 字的短值同样视同不过滤（T338 请求层守卫）。
      modelPrefix: sanitizedModelPrefix(filters.modelPrefix) || undefined,
      groupId: filters.groupId || undefined,
      tagIds: filters.tagIds,
      status: statusQuery.status
    }
  }

  watch(snapshotPageState, () => pageStateCache.scheduleWrite(snapshotPageState), { deep: true })
  watch(() => authState.revision.value, () => {
    listRequestController?.abort()
    listRequestController = undefined
    invalidatePendingLoads()
    invalidateSystemAccountOptions()
    listMutationRevision += 1
    listRevisionOverlays.clear()
    accounts.value = []
    resetAccountListPagination()
    accountPagination.total = 0
    const defaults = defaultAccountsPageState()
    Object.assign(filters, defaults.filters)
    accountSorts.value = defaults.sorts
    pageStateCache.clear()
    systemAccounts.value = []
    providers.value = []
    providerOptionsLoading.value = false
    accountOptionsRequestId += 1
    accountOptionsInFlight.clear()
    accountOptionsLoaded.value = false
    accountOptionsScopeKey.value = ''
    // 身份切换：投影缓存可能反映上一身份的权限/租户事实，一并清除并等待
    // 下次表单动作重新装载。
    resetAccountConnectorCatalogCache()
    connectorCatalogLoading.value = false
    connectorCatalogError.value = undefined
    providerDefinitions.value = []
    providerDefinitionsRequestId += 1
    providerDefinitionsInFlight.clear()
    providerDefinitionsLoading.value = false
    providerDefinitionsLoaded.value = false
    providerDefinitionsScopeKey.value = ''
  })
  onBeforeUnmount(() => {
    listRequestController?.abort()
    listRequestController = undefined
  })
  watch(() => filters.group, (group) => rememberGroupSelection(group), { deep: true, immediate: true })
  watch(() => filters.systemAccount, (account) => rememberPrincipalSelection(account), { deep: true, immediate: true })

  return {
    loading,
    accounts,
    providers,
    providerOptionsLoading,
    providerDefinitions,
    providerDefinitionsLoading,
    providerDefinitionsLoaded,
    systemAccounts,
    filters,
    accountSorts,
    accountPagination,
    accountScopeParams,
    filteredAccounts,
    activeAdvancedFilterCount,
    mobileHasMoreAccounts,
    mobileLoadingMore,
    mobileRefreshing,
    mobileVisibleAccounts,
    accountTablePagination,
    systemAccountOptionsLoading,
    connectorCatalogLoading,
    connectorCatalogError,
    retryConnectorCatalog,
    ensureConnectorCatalog,
    handleSystemAccountOptionsDropdown,
    handleSystemAccountOptionsSearch,
    loadMoreMobileAccounts,
    refreshMobileAccounts,
    loadData,
    loadAccountOptions,
    ensureProviderDefinition,
    refreshData,
    applyFilters,
    handleAccountTableChangeAndLoad,
    handleAccountSortChange,
    handleSystemAccountFilterChange,
    focusCreatedAccount,
    removeLoadedAccount,
    accountUpdateAffectsPageWindow,
    markAccountMutation,
    reloadAccountPageAfterMutation,
    updateLoadedAccount,
    updateLoadedAccountBalance,
    updateLoadedAccountRevision,
    resetAccountPagination,
    resetFilters
  }
}
