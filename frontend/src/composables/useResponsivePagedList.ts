import type { UnwrapNestedRefs } from 'vue'
import { computed, reactive, ref, shallowRef } from 'vue'

export type ResponsivePagedListResult<T> = {
  items: T[]
  page: number
  pageSize: number
  total: number
  hasMore?: boolean
  currentPageCount?: number
  superseded?: boolean
}

export type ResponsivePagedListLoadOptions = {
  append?: boolean
  quiet?: boolean
  shouldApply?: () => boolean
}

type PaginationState = UnwrapNestedRefs<{ current: number; pageSize: number; total: number }>
type TableShowTotalRange = [number, number]
type TableShowTotalContext = {
  current: number
  currentPageCount: number
  hasMore: boolean
  loadedCount: number
  pageSize: number
}

type UseResponsivePagedListOptions<T, ExtraOptions extends Record<string, unknown>> = {
  pageSize: number
  initialPagination?: { current?: number; pageSize?: number; total?: number }
  showTotal: (total: number, range?: TableShowTotalRange, context?: TableShowTotalContext) => string
  fetchPage: (options: ResponsivePagedListLoadOptions & ExtraOptions, pagination: PaginationState) => Promise<ResponsivePagedListResult<T>>
  transformItems?: (
    nextItems: T[],
    options: ResponsivePagedListLoadOptions & ExtraOptions,
    result: ResponsivePagedListResult<T>,
    currentItems: T[]
  ) => T[]
  mergeItems?: (currentItems: T[], nextItems: T[], options: ResponsivePagedListLoadOptions & ExtraOptions) => T[]
  onLoaded?: (result: ResponsivePagedListResult<T>, options: ResponsivePagedListLoadOptions & ExtraOptions) => void
  onError?: (error: unknown, options: ResponsivePagedListLoadOptions & ExtraOptions) => void
  requestSignature?: (options: ResponsivePagedListLoadOptions & ExtraOptions, pagination: PaginationState) => unknown
}

export function useResponsivePagedList<T, ExtraOptions extends Record<string, unknown> = Record<never, never>>(
  options: UseResponsivePagedListOptions<T, ExtraOptions>
) {
  const loading = ref(false)
  const mobileLoadingMore = ref(false)
  const hasMore = ref(false)
  const currentPageCount = ref(0)
  const items = shallowRef<T[]>([])
  let loadRequestId = 0
  let loadingRequestId = 0
  let mobileLoadingRequestId = 0
  let mobileLoadingPreviousPage = 0
  let inflightLoadKey = ''
  let inflightLoadPromise: Promise<boolean> | undefined
  const pagination = reactive({
    current: options.initialPagination?.current ?? 1,
    pageSize: options.initialPagination?.pageSize ?? options.pageSize,
    total: options.initialPagination?.total ?? 0
  })

  const paginationTotal = computed(() => {
    const minimumTotal = (pagination.current - 1) * pagination.pageSize + currentPageCount.value + (hasMore.value ? 1 : 0)
    return Math.max(pagination.total, minimumTotal)
  })
  const mobileHasMore = computed(() => hasMore.value)
  const tablePagination = computed(() => ({
    current: pagination.current,
    pageSize: pagination.pageSize,
    total: paginationTotal.value,
    hideOnSinglePage: true,
    showSizeChanger: false,
    showTotal: (total: number, range?: TableShowTotalRange) => options.showTotal(total, range, {
      current: pagination.current,
      currentPageCount: currentPageCount.value,
      hasMore: hasMore.value,
      loadedCount: items.value.length,
      pageSize: pagination.pageSize
    })
  }))

  function resetPagination(): void {
    pagination.current = 1
    pagination.pageSize = options.pageSize
  }

  function invalidatePendingLoads(): void {
    loadRequestId += 1
    // loadMoreMobile 在请求前先把 current 加一；请求被作废时若只清状态不回
    // 退页码，下一次加载会直接跳过被中断的那一页。
    if (mobileLoadingMore.value && mobileLoadingPreviousPage > 0) {
      pagination.current = mobileLoadingPreviousPage
    }
    mobileLoadingPreviousPage = 0
    mobileLoadingRequestId = 0
    mobileLoadingMore.value = false
    inflightLoadKey = ''
    inflightLoadPromise = undefined
  }

  async function loadData(loadOptions = {} as ResponsivePagedListLoadOptions & ExtraOptions): Promise<boolean> {
    const loadKey = requestKey(loadOptions)
    if (loadKey && inflightLoadPromise && inflightLoadKey === loadKey) {
      return inflightLoadPromise
    }
    inflightLoadKey = ''
    inflightLoadPromise = undefined
    const requestId = loadRequestId + 1
    loadRequestId = requestId
    if (!loadOptions.quiet) {
      loading.value = true
      loadingRequestId = requestId
    }
    const promise = executeLoadData(requestId, loadOptions)
    if (loadKey) {
      inflightLoadKey = loadKey
      inflightLoadPromise = promise
    }
    try {
      return await promise
    } finally {
      if (loadKey && inflightLoadPromise === promise) {
        inflightLoadPromise = undefined
        inflightLoadKey = ''
      }
    }
  }

  async function executeLoadData(requestId: number, loadOptions: ResponsivePagedListLoadOptions & ExtraOptions): Promise<boolean> {
    try {
      const result = await options.fetchPage(loadOptions, pagination)
      if (result.superseded || requestId !== loadRequestId || loadOptions.shouldApply?.() === false) return false
      if (!loadOptions.append && result.page > 1 && result.items.length === 0 && result.hasMore === false) {
        pagination.current = 1
        const fallbackResult = await options.fetchPage(loadOptions, pagination)
        if (fallbackResult.superseded || requestId !== loadRequestId || loadOptions.shouldApply?.() === false) return false
        applyPageResult(fallbackResult, loadOptions)
      } else {
        applyPageResult(result, loadOptions)
      }
      return true
    } catch (error) {
      if (requestId !== loadRequestId || loadOptions.shouldApply?.() === false) return false
      options.onError?.(error, loadOptions)
      return false
    } finally {
      if (!loadOptions.quiet && loadingRequestId === requestId) {
        loading.value = false
      }
    }
  }

  // refreshLoadedPages 静默重取当前已加载的全部页并一次性合并，避免在移动端
  // 已追加多页后只刷新当前页导致前页数据被替换、或跳页。只读快照传入
  // fetchPage，不在循环中改写共享 pagination，避免并发 loadData 取到中间页。
  async function refreshLoadedPages(loadOptions = {} as ResponsivePagedListLoadOptions & ExtraOptions): Promise<boolean> {
    const targetPage = Math.max(1, pagination.current)
    if (targetPage === 1) return loadData(loadOptions)
    const quiet = loadOptions.quiet === true
    const requestId = loadRequestId + 1
    loadRequestId = requestId
    if (!quiet) {
      loading.value = true
      loadingRequestId = requestId
    }
    let lastResult: ResponsivePagedListResult<T> | undefined
    let lastNonEmptyPage = 1
    let combined: T[] = []
    try {
      for (let pageNumber = 1; pageNumber <= targetPage; pageNumber++) {
        const pageState = { current: pageNumber, pageSize: pagination.pageSize, total: pagination.total }
        const result = await options.fetchPage({ ...loadOptions, append: false, quiet: true }, pageState)
        if (requestId !== loadRequestId || result.superseded || loadOptions.shouldApply?.() === false) return false
        lastResult = result
        if (result.items.length > 0) lastNonEmptyPage = pageNumber
        const transformedItems = options.transformItems?.(result.items, loadOptions, result, combined) ?? result.items
        combined = pageNumber === 1
          ? transformedItems
          : options.mergeItems?.(combined, transformedItems, loadOptions) ?? [...combined, ...transformedItems]
        if (result.items.length === 0 || result.hasMore === false) break
      }
      if (!lastResult || requestId !== loadRequestId) return false
      pagination.pageSize = lastResult.pageSize
      pagination.total = lastResult.total
      hasMore.value = typeof lastResult.hasMore === 'boolean' ? lastResult.hasMore : combined.length < lastResult.total
      currentPageCount.value = lastResult.currentPageCount ?? lastResult.items.length
      items.value = combined
      // 数据缩水时停在上一个仍有数据的页；不能用 combined.length/pageSize
      // 推算，页大小与返回条数不保证整除（也兼容测试/接口的短页）。
      pagination.current = Math.min(targetPage, Math.max(1, lastNonEmptyPage))
      options.onLoaded?.(lastResult, loadOptions)
      return true
    } catch (error) {
      if (requestId !== loadRequestId || loadOptions.shouldApply?.() === false) return false
      options.onError?.(error, loadOptions)
      return false
    } finally {
      if (!quiet && loadingRequestId === requestId) {
        loading.value = false
      }
    }
  }

  function applyPageResult(result: ResponsivePagedListResult<T>, loadOptions: ResponsivePagedListLoadOptions & ExtraOptions): void {
    const transformedItems = options.transformItems?.(result.items, loadOptions, result, items.value) ?? result.items
    const nextItems = loadOptions.append
      ? options.mergeItems?.(items.value, transformedItems, loadOptions) ?? [...items.value, ...transformedItems]
      : transformedItems
    const loadedCount = nextItems.length
    pagination.current = result.page
    pagination.pageSize = result.pageSize
    pagination.total = result.total
    hasMore.value = typeof result.hasMore === 'boolean' ? result.hasMore : loadedCount < result.total
    currentPageCount.value = result.currentPageCount ?? transformedItems.length
    items.value = nextItems
    options.onLoaded?.(result, loadOptions)
  }

  function removeItems(predicate: (item: T) => boolean): number {
    const previousItems = items.value
    const nextItems = previousItems.filter((item) => !predicate(item))
    const removedCount = previousItems.length - nextItems.length
    if (removedCount <= 0) {
      return 0
    }
    items.value = nextItems
    pagination.total = Math.max(0, pagination.total - removedCount)
    currentPageCount.value = Math.max(0, currentPageCount.value - removedCount)
    return removedCount
  }

  function updateItems(predicate: (item: T) => boolean, updater: (item: T) => T): number {
    let updatedCount = 0
    const nextItems = items.value.map((item) => {
      if (!predicate(item)) {
        return item
      }
      updatedCount += 1
      return updater(item)
    })
    if (updatedCount > 0) {
      items.value = nextItems
    }
    return updatedCount
  }

  function handleTableChange(paginationInfo: unknown): void {
    if (!paginationInfo || typeof paginationInfo !== 'object') return
    const next = paginationInfo as { current?: unknown; pageSize?: unknown }
    const nextCurrent = Number(next.current)
    const nextPageSize = Number(next.pageSize)
    const current = Number.isFinite(nextCurrent) && nextCurrent > 0 ? nextCurrent : 1
    const pageSize = Number.isFinite(nextPageSize) && nextPageSize > 0 ? nextPageSize : options.pageSize
    if (pagination.current === current && pagination.pageSize === pageSize) return
    pagination.current = current
    pagination.pageSize = pageSize
    void loadData()
  }

  async function loadMoreMobile(loadOptions = {} as ExtraOptions): Promise<void> {
    if (!mobileHasMore.value || mobileLoadingMore.value) return
    const previousPage = pagination.current
    const requestId = loadRequestId + 1
    mobileLoadingRequestId = requestId
    mobileLoadingPreviousPage = previousPage
    mobileLoadingMore.value = true
    pagination.current += 1
    try {
      const loaded = await loadData({ ...loadOptions, append: true, quiet: true })
      if (!loaded && mobileLoadingRequestId === requestId && pagination.current === previousPage + 1) {
        pagination.current = previousPage
      }
    } finally {
      if (mobileLoadingRequestId === requestId) {
        mobileLoadingMore.value = false
        mobileLoadingPreviousPage = 0
      }
    }
  }

  async function refreshMobile(loadOptions = {} as ExtraOptions): Promise<void> {
    resetPagination()
    await loadData(loadOptions as ResponsivePagedListLoadOptions & ExtraOptions)
  }

  function requestKey(loadOptions: ResponsivePagedListLoadOptions & ExtraOptions): string | undefined {
    if (!options.requestSignature || loadOptions.shouldApply) return undefined
    return stableKey({
      options: loadOptions,
      page: pagination.current,
      pageSize: pagination.pageSize,
      signature: options.requestSignature(loadOptions, pagination)
    })
  }

  return {
    hasMore,
    items,
    loading,
    mobileHasMore,
    mobileLoadingMore,
    pagination,
    tablePagination,
    handleTableChange,
    loadData,
    refreshLoadedPages,
    loadMoreMobile,
    invalidatePendingLoads,
    removeItems,
    refreshMobile,
    resetPagination,
    updateItems,
    applyResult: (result: ResponsivePagedListResult<T>, loadOptions = {} as ResponsivePagedListLoadOptions & ExtraOptions) => applyPageResult(result, loadOptions)
  }
}

function stableKey(value: unknown): string {
  if (value === null || typeof value !== 'object') return JSON.stringify(value) ?? String(value)
  if (Array.isArray(value)) return `[${value.map((item) => stableKey(item)).join(',')}]`
  const record = value as Record<string, unknown>
  return `{${Object.keys(record).sort().map((key) => `${JSON.stringify(key)}:${stableKey(record[key])}`).join(',')}}`
}
