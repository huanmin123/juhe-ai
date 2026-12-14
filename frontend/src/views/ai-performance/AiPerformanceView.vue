<template>
  <div class="ai-performance-page">
    <AiPerformanceFilterToolbar
      v-model:date-range="dateRange"
      v-model:selected-system-account="selectedSystemAccount"
      v-model:selected-system-account-id="selectedSystemAccountId"
      v-model:capability-domain="selectedCapabilityDomain"
      :account-filter-items="accountFilterItems"
      :account-options="panelAccountOptions"
      :accounts-loading="accountsLoading"
      :disabled-date="disabledDate"
      :has-active-account-filter="hasActiveAccountFilter"
      :is-management-view="isManagementView"
      :loading="initialLoading"
      :system-account-options-loading="systemAccountOptionsLoading"
      :system-accounts="systemAccounts"
      @account-open-change="handleAccountDropdownVisibleChange"
      @account-search="handleAccountSearch"
      @add-account="addAccount"
      @calendar-change="handleCalendarChange"
      @capability-domain-change="handleCapabilityDomainChange"
      @date-range-change="handleDateRangeChange"
      @date-range-open-change="handleDateRangeOpenChange"
      @refresh="refreshPerformance"
      @remove-account="removeAddedAccount"
      @reset="resetFilters"
      @reset-accounts="clearAccountState"
      @system-account-change="handleSystemAccountChange"
      @system-account-dropdown-visible-change="handleSystemAccountOptionsDropdown"
      @system-account-search="handleSystemAccountOptionsSearch"
      @toggle-account="toggleAccountFilter"
    />

    <a-alert v-if="baseError" :message="baseError" show-icon type="error">
      <template #action>
        <a-button size="small" @click="retryBase">重试</a-button>
      </template>
    </a-alert>
    <a-alert v-else-if="seriesError" :message="seriesError" show-icon type="warning">
      <template #action>
        <a-button size="small" @click="retrySeries">重试</a-button>
      </template>
    </a-alert>

    <StatsSummaryCards :cards="summaryCards" :loading="initialLoading" compact />

    <div class="ai-performance-charts">
      <StatsChartCard
        v-for="chart in performanceCharts"
        :key="chart.metric"
        :title="chart.title"
        :loading="initialLoading"
        :has-data="chart.hasData"
        :empty-description="chart.emptyDescription"
        compact
      >
        <div :ref="chart.setRef" class="chart-panel" />
      </StatsChartCard>
    </div>
  </div>
</template>

<script setup lang="ts">
defineOptions({ name: 'AiPerformanceView' })

import { computed, nextTick, onActivated, ref, shallowRef, watch } from 'vue'
import type { Ref, ShallowRef } from 'vue'
import dayjs, { type Dayjs } from 'dayjs'

import { api } from '@/api/client'
import { authState } from '@/composables/useAuth'
import { disposeChart, ensureChart, resizeEcharts, useEchartsPageLifecycle, type ECharts } from '@/composables/useEcharts'
import { usePageStateCache } from '@/composables/usePageStateCache'
import { useRemoteSystemAccountOptions } from '@/composables/useRemoteSystemAccountOptions'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { useUsageStatsWindow } from '@/composables/useUsageStatsWindow'
import { message } from '@/lib/antd'
import { extractApiErrorMessage } from '@/shared/apiError'
import { formatDateKey, formatDateLabel, isRecentWindowDateDisabled, normalizeDateRangeKeys, parseDateKey, parseDateRangeKeys } from '@/shared/dateRange'
import { providerDisplayName } from '@/shared/providerDisplay'
import { rememberPrincipalSelection, type PrincipalSelection } from '@/shared/principalLabelCache'
import { stringOrFallback } from '@/shared/pageStateSanitizers'
import { useTheme } from '@/theme'
import type { AiPerformanceBaseResult, AiPerformanceSeriesResult } from '@/types/domain'
import type { AccountCapabilityDomain } from '@/views/accounts/accountCapabilityDomains'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import StatsChartCard from '@/views/stats/StatsChartCard.vue'
import StatsSummaryCards from '@/views/stats/StatsSummaryCards.vue'
import { useStatsWorkspaceFilters } from '@/views/stats/useStatsWorkspaceFilters'
import { useStatsPageLifecycle } from '@/views/stats/useStatsPageLifecycle'
import { formatDuration } from '@/views/stats/statsFormatters'
import { buildAiPerformanceOption, type AiPerformanceMetric } from './aiPerformanceChartOptions'
import AiPerformanceFilterToolbar, { type CapabilityDomainFilterValue } from './AiPerformanceFilterToolbar.vue'
import { buildAiPerformanceRequestSignature, createAiPerformanceRequestGate } from './aiPerformanceRequestGate'
import { useAiPerformanceAccountSelection } from './useAiPerformanceAccountSelection'

const MAX_RANGE_DAYS = 31
const DEFAULT_RANGE_DAYS = 3
const { isManagementView, scopedSystemAccountId } = useScopedMenuView()
const { usageStatsWindowEndDate, usageStatsWindowMaxDays, loadUsageStatsWindow } = useUsageStatsWindow()
const defaultDateRange = (): [Dayjs, Dayjs] => {
  const today = (usageStatsWindowEndDate.value?.isValid() ? usageStatsWindowEndDate.value : dayjs()).startOf('day')
  return [today.subtract(DEFAULT_RANGE_DAYS - 1, 'day'), today]
}

interface AiPerformancePageState {
  dateRange?: [string, string]
  selectedSystemAccount?: PrincipalSelection
  selectedSystemAccountId: string
}

const pageStateCache = usePageStateCache<AiPerformancePageState>(undefined, defaultAiPerformancePageState, {
  sanitize: sanitizeAiPerformancePageState,
  // v4：主视图切换不再同步日期。旧缓存里的 dateRange 可能来自用量分析的
  // 近 1 月，升级一次以清除被污染的日期，回到本页自己的默认窗口。
  version: 4
})
const { clear: clearWorkspaceFilters, incoming, persist: persistWorkspaceFilters, register } = useStatsWorkspaceFilters()
const initialFilters = incoming()
const initialPageState = pageStateCache.read()
const initialDateRange: [string, string] | undefined = initialFilters?.startDate && initialFilters.endDate
  ? [initialFilters.startDate, initialFilters.endDate]
  : initialPageState.dateRange
const dateRange = ref<[Dayjs, Dayjs]>(parseDateRange(initialDateRange
  ? {
      startDate: initialDateRange[0],
      endDate: initialDateRange[1]
    }
  : undefined))
const dateRangeExplicit = ref(Boolean(initialDateRange))
const calendarRange = ref<[Dayjs | null, Dayjs | null]>([null, null])
const overview = ref<AiPerformanceBaseResult>()
const additionalSeries = ref<AiPerformanceSeriesResult>()
const selectedSystemAccountId = ref(initialFilters?.systemAccountId ?? initialPageState.selectedSystemAccountId)
const selectedSystemAccount = ref<PrincipalSelection | undefined>(
  initialFilters ? initialFilters.systemAccount : initialPageState.selectedSystemAccount
)
register(() => ({
  startDate: formatDateKey(dateRange.value[0]),
  endDate: formatDateKey(dateRange.value[1]),
  systemAccountId: selectedSystemAccountId.value,
  systemAccount: selectedSystemAccount.value
}))
// 能力域筛选（'all' = 全部 = 不下发 domain，默认与既有行为一致；不进页状态缓存，重进页面回落全部）。
const selectedCapabilityDomain = ref<CapabilityDomainFilterValue>('all')
const baseLoading = ref(false)
const seriesLoading = ref(false)
const contextLoading = ref(false)
const baseError = ref('')
const seriesError = ref('')
const resolvedSeriesAccountIds = new Set<string>()
const performanceRequestGate = createAiPerformanceRequestGate()
let contextRequestSeq = 0
let needsReloadAfterActivation = false
const {
  handleDropdown: handleSystemAccountOptionsDropdown,
  handleSearch: handleSystemAccountOptionsSearch,
  invalidate: invalidateSystemAccountOptions,
  loading: systemAccountOptionsLoading,
  resetSearch: resetSystemAccountOptionsSearch,
  systemAccounts
} = useRemoteSystemAccountOptions({
  enabled: () => isManagementView.value,
  selectedIds: () => [selectedSystemAccountId.value]
})

const averageFirstTokenChartRef = ref<HTMLDivElement>()
const maxFirstTokenChartRef = ref<HTMLDivElement>()
const averageDurationChartRef = ref<HTMLDivElement>()
const maxDurationChartRef = ref<HTMLDivElement>()
const averageFirstTokenChart = shallowRef<ECharts>()
const maxFirstTokenChart = shallowRef<ECharts>()
const averageDurationChart = shallowRef<ECharts>()
const maxDurationChart = shallowRef<ECharts>()
const visibleChartMetrics = new Set<AiPerformanceMetric>()
let chartObserver: IntersectionObserver | undefined
let clearAccountSearchTimerFromSelection = () => {}

function clearAccountSearchTimer() {
  clearAccountSearchTimerFromSelection()
}

const { pageActive, requestRender: renderCharts } = useEchartsPageLifecycle({
  renderCharts: renderPerformanceCharts,
  resizeCharts,
  disposeCharts,
  onMounted: () => {
    void loadPerformanceContext()
    void nextTick(setupChartObserver)
  },
  onDeactivate: () => {
    clearAccountSearchTimer()
    invalidateAccountOptions()
    invalidateSystemAccountOptions()
    disconnectChartObserver()
    visibleChartMetrics.clear()
    deactivatePerformanceRequests()
  },
  onBeforeUnmount: () => {
    clearAccountSearchTimer()
    invalidateSystemAccountOptions()
    disconnectChartObserver()
    deactivatePerformanceRequests()
  }
})

// 图表 builder 的主题入参在 render 函数内读取 chartTheme.value，不在 setup 阶段解构成普通对象。
const { chartTheme } = useTheme()

const accountSelection = useAiPerformanceAccountSelection({
  isManagementView,
  isPageActive: () => pageActive.value,
  base: overview,
  series: additionalSeries,
  loadMissingSeries: (accountIds) => {
    void loadAdditionalSeries(accountIds)
  },
  clearSeries: clearAdditionalSeries,
  requestRender: renderCharts,
  selectedSystemAccountId: selectedPerformanceSystemAccountId,
  capabilityDomain: capabilityDomainParam
})
clearAccountSearchTimerFromSelection = accountSelection.clearAccountSearchTimer

const {
  accounts,
  accountsLoading,
  accountFilterItems,
  addedAccountIds,
  clearAccountState,
  handleAccountDropdownVisibleChange,
  handleAccountSearch,
  handleAddedAccountsChange,
  hasActiveAccountFilter,
  invalidateAccountOptions,
  pruneAccountState,
  removeAddedAccount,
  seriesColorByAccountId,
  toggleAccountFilter,
  visibleAccounts,
  visibleHourlySeries,
  visibleOverview
} = accountSelection
// 管理面板候选：补齐面板次行供应商展示名，面板组件不感知供应商编码。
const panelAccountOptions = computed(() => accounts.value.map((option) => ({
  id: option.id,
  name: option.name,
  providerCode: option.providerCode,
  providerName: providerDisplayName(option.providerCode)
})))
const hasOverview = computed(() => Boolean(overview.value))
const initialLoading = computed(() => (contextLoading.value || baseLoading.value) && !hasOverview.value)
const selectedRange = computed(() => normalizedDateRange(dateRange.value))
const displayRange = computed(() => [formatDateKey(dateRange.value[0]), formatDateKey(dateRange.value[1])] as const)
const currentWindowLabel = computed(() => `${formatDateLabel(displayRange.value[0])} 至 ${formatDateLabel(displayRange.value[1])}`)
const hasAccounts = computed(() => visibleAccounts.value.length > 0)
const hasAverageFirstTokenData = computed(() => hasMetricData('averageFirstTokenMs'))
const hasMaxFirstTokenData = computed(() => hasMetricData('maxFirstTokenMs'))
const hasAverageDurationData = computed(() => hasMetricData('averageDurationMs'))
const hasMaxDurationData = computed(() => hasMetricData('maxDurationMs'))
const firstTokenEmptyDescription = computed(() => hasAccounts.value ? `${currentWindowLabel.value}暂无首 token 数据` : '最近 7 天暂无活跃 AI 账户')
const durationEmptyDescription = computed(() => hasAccounts.value ? `${currentWindowLabel.value}暂无总耗时数据` : '最近 7 天暂无活跃 AI 账户')

const performanceCharts = computed(() => [
  {
    title: '平均首 Token 耗时',
    metric: 'averageFirstToken',
    chartRef: averageFirstTokenChart,
    hasData: hasAverageFirstTokenData.value,
    emptyDescription: firstTokenEmptyDescription.value,
    setRef: setAverageFirstTokenChartRef
  },
  {
    title: '最大首 Token 耗时',
    metric: 'maxFirstToken',
    chartRef: maxFirstTokenChart,
    hasData: hasMaxFirstTokenData.value,
    emptyDescription: firstTokenEmptyDescription.value,
    setRef: setMaxFirstTokenChartRef
  },
  {
    title: '平均总耗时',
    metric: 'averageDuration',
    chartRef: averageDurationChart,
    hasData: hasAverageDurationData.value,
    emptyDescription: durationEmptyDescription.value,
    setRef: setAverageDurationChartRef
  },
  {
    title: '最大总耗时',
    metric: 'maxDuration',
    chartRef: maxDurationChart,
    hasData: hasMaxDurationData.value,
    emptyDescription: durationEmptyDescription.value,
    setRef: setMaxDurationChartRef
  }
] as const)

const summaryCards = computed(() => {
  const summary = overview.value?.summary
  return [
    { key: 'firstToken', label: '平均首 token', value: formatDuration(summary?.averageFirstTokenMs), extra: `最大首 token ${formatDuration(summary?.maxFirstTokenMs)}` },
    { key: 'maxFirstToken', label: '最大首 token', value: formatDuration(summary?.maxFirstTokenMs), extra: `平均首 token ${formatDuration(summary?.averageFirstTokenMs)}` },
    { key: 'duration', label: '平均总耗时', value: formatDuration(summary?.averageDurationMs), extra: `最大总耗时 ${formatDuration(summary?.maxDurationMs)}` },
    { key: 'maxDuration', label: '最大总耗时', value: formatDuration(summary?.maxDurationMs), extra: `平均总耗时 ${formatDuration(summary?.averageDurationMs)}` }
  ]
})

async function loadPerformanceContext(options: { quiet?: boolean } = {}) {
  const quiet = options.quiet === true
  const contextSeq = ++contextRequestSeq
  if (quiet) {
    // 静默刷新只作废旧在途请求，不清空已展示数据、不切整页 loading。
    performanceRequestGate.invalidate()
  } else {
    invalidatePerformanceRequests()
  }
  if (!quiet) contextLoading.value = true
  let succeeded = false
  try {
    const windowScope = isManagementView.value ? 'admin' : 'self'
    const windowLoad = loadUsageStatsWindow({
      viewScope: windowScope
    })
    const baseLoaded = await loadPerformanceBase({ quiet })
    if (contextSeq !== contextRequestSeq || !pageActive.value) return
    if (!baseLoaded) {
      void windowLoad.catch(() => undefined)
      return
    }
    await Promise.all([
      windowLoad,
      overview.value ? loadAdditionalSeries(addedAccountIds.value, { quiet }) : Promise.resolve()
    ])
    succeeded = true
  } catch (error) {
    if (contextSeq !== contextRequestSeq || !pageActive.value) return
    console.error(error)
    if (!quiet) {
      baseError.value = extractApiErrorMessage(error, '统计窗口加载失败')
      seriesError.value = baseError.value
    }
  } finally {
    if (contextSeq === contextRequestSeq) {
      contextLoading.value = false
      if (succeeded) statsPageLifecycle.markLoaded()
    }
  }
}

function refreshPerformance() {
  void loadPerformanceContext()
}

async function loadPerformanceBase(options: { quiet?: boolean } = {}): Promise<boolean> {
  const quiet = options.quiet === true
  const request = currentPerformanceRequest('base')
  const token = performanceRequestGate.begin('base', request.signature)
  if (!quiet) {
    baseLoading.value = true
    baseError.value = ''
  }
  try {
    const result = isManagementView.value
      ? await api.stats.aiPerformance(request.params)
      : await api.myStats.aiPerformance(request.params)
    if (!performanceRequestGate.acceptsRange(token, currentPerformanceRequest('base').signature, result.range, request.params)) return false
    overview.value = result
    syncDateRangeFromResponse(result.range)
    pruneAccountState()
    observeAndRenderPerformanceCharts()
    return true
  } catch (error) {
    if (!performanceRequestGate.isCurrent(token, currentPerformanceRequest('base').signature)) return false
    console.error(error)
    if (!quiet) baseError.value = extractApiErrorMessage(error, 'AI 性能基础数据加载失败')
    return false
  } finally {
    if (performanceRequestGate.isCurrent(token, currentPerformanceRequest('base').signature)) {
      baseLoading.value = false
      renderCharts()
    }
  }
}

async function loadAdditionalSeries(candidateIds: string[], options: { quiet?: boolean } = {}) {
  const quiet = options.quiet === true
  if (!overview.value) return
  const requestedIds = missingSeriesAccountIds(candidateIds)
  if (!requestedIds.length) return
  const request = currentPerformanceRequest('series', requestedIds)
  const token = performanceRequestGate.begin('series', request.signature)
  if (!quiet) {
    seriesLoading.value = true
    seriesError.value = ''
  }
  try {
    const params = { ...request.params, accountIds: requestedIds }
    const result = isManagementView.value
      ? await api.stats.aiPerformanceSeries(params)
      : await api.myStats.aiPerformanceSeries(params)
    if (!performanceRequestGate.acceptsRange(token, currentPerformanceRequest('series', requestedIds).signature, result.range, request.params)) return
    mergeAdditionalSeries(result, requestedIds)
    observeAndRenderPerformanceCharts()
  } catch (error) {
    if (!performanceRequestGate.isCurrent(token, currentPerformanceRequest('series', requestedIds).signature)) return
    console.error(error)
    if (!quiet) seriesError.value = extractApiErrorMessage(error, '追加账户性能序列加载失败')
  } finally {
    if (performanceRequestGate.isCurrent(token, currentPerformanceRequest('series', requestedIds).signature)) {
      seriesLoading.value = false
      renderCharts()
    }
  }
}

function currentPerformanceRequest(channel: 'base' | 'series', accountIds: string[] = []) {
  const user = authState.currentUser.value
  const rangeParams = channel === 'series' && overview.value
    ? {
        startDate: overview.value.range.startDate,
        endDate: overview.value.range.endDate
      }
    : selectedRangeParams()
  const params = {
    ...rangeParams,
    systemAccountId: selectedPerformanceSystemAccountId(),
    domain: capabilityDomainParam()
  }
  return {
    params,
    signature: buildAiPerformanceRequestSignature({
      channel,
      scope: isManagementView.value ? 'admin' : 'self',
      authRevision: authState.revision.value,
      viewerId: user?.id,
      viewerRole: user?.role,
      ownerSystemAccountId: params.systemAccountId,
      startDate: params.startDate,
      endDate: params.endDate,
      domain: params.domain,
      accountIds
    })
  }
}

function mergeAdditionalSeries(result: AiPerformanceSeriesResult, requestedIds: string[]) {
  const desiredIds = new Set(addedAccountIds.value)
  const previousAccounts = additionalSeries.value?.accounts ?? []
  const previousSeries = additionalSeries.value?.hourlySeries ?? []
  const accounts = dedupeById([...previousAccounts, ...result.accounts], (item) => item.id)
    .filter((account) => desiredIds.has(account.id))
  const hourlySeries = dedupeById([...previousSeries, ...result.hourlySeries], (item) => item.accountId)
    .filter((series) => desiredIds.has(series.accountId))
  additionalSeries.value = { range: result.range, accounts, hourlySeries }
  for (const id of requestedIds) {
    if (desiredIds.has(id)) resolvedSeriesAccountIds.add(id)
  }
}

function clearAdditionalSeries() {
  additionalSeries.value = undefined
  resolvedSeriesAccountIds.clear()
  seriesError.value = ''
  seriesLoading.value = false
  performanceRequestGate.invalidate('series')
}

function missingSeriesAccountIds(accountIds: string[]) {
  const defaultIds = new Set(overview.value?.accounts.map((account) => account.id) ?? [])
  return [...new Set(accountIds)]
    .filter((id) => id && !defaultIds.has(id) && !resolvedSeriesAccountIds.has(id))
    .slice(0, 20)
}

function retryBase() {
  void loadPerformanceContext()
}

function retrySeries() {
  resolvedSeriesAccountIds.clear()
  void loadAdditionalSeries(addedAccountIds.value)
}

function handleDateRangeChange() {
  dateRange.value = parseDateRange({
    startDate: formatDateKey(dateRange.value[0]),
    endDate: formatDateKey(dateRange.value[1])
  })
  dateRangeExplicit.value = true
  persistWorkspaceFilters()
  void loadPerformanceContext()
}

function selectedRangeParams(): { startDate?: string; endDate?: string } {
  if (!dateRangeExplicit.value) return {}
  const [startDate, endDate] = selectedRange.value
  return { startDate, endDate }
}

function selectedPerformanceSystemAccountId(): string | undefined {
  return isManagementView.value ? scopedSystemAccountId(selectedSystemAccountId.value) : undefined
}

function capabilityDomainParam(): AccountCapabilityDomain | undefined {
  return selectedCapabilityDomain.value === 'all' ? undefined : selectedCapabilityDomain.value
}

function handleCapabilityDomainChange() {
  // 跨域切换：清空已选/追加账户与账户候选等跨域残留，再按新域重建 base + series。
  invalidateAccountOptions()
  clearAccountState()
  void loadPerformanceContext()
}

function handleSystemAccountChange() {
  if (selectedSystemAccountId.value === allSystemAccountsValue) {
    selectedSystemAccount.value = undefined
  }
  invalidateAccountOptions()
  clearAdditionalSeries()
  persistWorkspaceFilters()
  void loadPerformanceContext()
}

function addAccount(id: string) {
  if (accountFilterItems.value.some((item) => item.account.id === id)) return
  if (addedAccountIds.value.length >= 20) {
    message.warning('最多添加 20 个账户')
    return
  }
  handleAddedAccountsChange([...addedAccountIds.value, id], addedAccountIds.value)
}

function handleCalendarChange(value: Array<Dayjs | null> | null) {
  calendarRange.value = [value?.[0] ?? null, value?.[1] ?? null]
}

function handleDateRangeOpenChange(open: boolean) {
  if (!open) {
    calendarRange.value = [null, null]
  }
}

function resetFilters() {
  dateRange.value = parseDateRange()
  dateRangeExplicit.value = false
  calendarRange.value = [null, null]
  selectedSystemAccountId.value = allSystemAccountsValue
  selectedSystemAccount.value = undefined
  selectedCapabilityDomain.value = 'all'
  resetSystemAccountOptionsSearch()
  clearAccountState()
  pageStateCache.clear()
  clearWorkspaceFilters()
  void loadPerformanceContext()
}

function defaultAiPerformancePageState(): AiPerformancePageState {
  return {
    dateRange: undefined,
    selectedSystemAccount: undefined,
    selectedSystemAccountId: allSystemAccountsValue
  }
}

function sanitizeAiPerformancePageState(value: unknown, fallback: AiPerformancePageState): AiPerformancePageState {
  const source = value && typeof value === 'object' ? value as Partial<AiPerformancePageState> : {}
  return {
    dateRange: sanitizeDateRange(source.dateRange),
    selectedSystemAccount: sanitizeSystemAccountSelection(source.selectedSystemAccount),
    selectedSystemAccountId: stringOrFallback(source.selectedSystemAccountId, fallback.selectedSystemAccountId) || fallback.selectedSystemAccountId
  }
}

function sanitizeDateRange(value: unknown): [string, string] | undefined {
  if (!Array.isArray(value) || value.length !== 2) return undefined
  const [startDate, endDate] = value
  if (typeof startDate !== 'string' || typeof endDate !== 'string') return undefined
  const parsed = parseDateRange({ startDate, endDate })
  return [formatDateKey(parsed[0]), formatDateKey(parsed[1])]
}

function sanitizeSystemAccountSelection(value: unknown): PrincipalSelection | undefined {
  if (!value || typeof value !== 'object') return undefined
  const selection = value as Partial<PrincipalSelection>
  const id = stringOrFallback(selection.id).trim()
  const name = stringOrFallback(selection.name).trim()
  if (!id || !name || selection.kind !== 'system_account') return undefined
  return { id, name, kind: 'system_account' }
}

function snapshotPageState(): AiPerformancePageState {
  return {
    dateRange: dateRangeExplicit.value ? [displayRange.value[0], displayRange.value[1]] : undefined,
    selectedSystemAccount: selectedSystemAccount.value,
    selectedSystemAccountId: selectedSystemAccountId.value
  }
}

async function renderPerformanceCharts() {
  await Promise.all(performanceCharts.value
    .filter((chart) => visibleChartMetrics.has(chart.metric))
    .map((chart) => renderPerformanceChart(chart.metric, chart.chartRef, chart.hasData)))
}

function observeAndRenderPerformanceCharts(): void {
  void nextTick(() => {
    if (!pageActive.value) return
    setupChartObserver()
    renderCharts()
  })
}

function setupChartObserver(): void {
  disconnectChartObserver()
  if (!pageActive.value) return
  const pendingCharts = performanceCharts.value.filter((chart) => !visibleChartMetrics.has(chart.metric))
  if (!pendingCharts.length) {
    renderCharts()
    return
  }
  if (typeof IntersectionObserver === 'undefined') {
    for (const chart of pendingCharts) visibleChartMetrics.add(chart.metric)
    renderCharts()
    return
  }
  chartObserver = new IntersectionObserver((entries, observer) => {
    if (observer !== chartObserver || !pageActive.value) return
    let changed = false
    for (const entry of entries) {
      if (!entry.isIntersecting) continue
      const chart = pendingCharts.find((candidate) => metricElementRef(candidate.metric).value === entry.target)
      if (!chart) continue
      visibleChartMetrics.add(chart.metric)
      observer.unobserve(entry.target)
      changed = true
    }
    if (changed) renderCharts()
  }, { rootMargin: '160px 0px' })
  for (const chart of pendingCharts) {
    const element = metricElementRef(chart.metric).value
    if (element) chartObserver.observe(element)
  }
}

function disconnectChartObserver(): void {
  chartObserver?.disconnect()
  chartObserver = undefined
}

async function renderPerformanceChart(metric: AiPerformanceMetric, chartRef: ShallowRef<ECharts | undefined>, hasData: boolean) {
  if (!visibleOverview.value || !hasData) {
    disposeChart(chartRef)
    return
  }
  const chart = await ensureChart(metricElementRef(metric), chartRef, () => pageActive.value)
  if (!chart || !visibleOverview.value || !pageActive.value) return
  chart.setOption(buildAiPerformanceOption(visibleOverview.value, metric, chartTheme.value, { colorByAccountId: seriesColorByAccountId.value }), { notMerge: true })
}

function resizeCharts() {
  resizeEcharts(performanceCharts.value.map((chart) => chart.chartRef.value))
}

function disposeCharts() {
  for (const chart of performanceCharts.value) {
    disposeChart(chart.chartRef)
  }
}

function hasMetricData(metricKey: 'averageFirstTokenMs' | 'maxFirstTokenMs' | 'averageDurationMs' | 'maxDurationMs') {
  return visibleHourlySeries.value.some((series) => series.points.some((point) => point[metricKey] !== undefined))
}

function setAverageFirstTokenChartRef(element: unknown) {
  averageFirstTokenChartRef.value = element instanceof HTMLDivElement ? element : undefined
}

function setMaxFirstTokenChartRef(element: unknown) {
  maxFirstTokenChartRef.value = element instanceof HTMLDivElement ? element : undefined
}

function setAverageDurationChartRef(element: unknown) {
  averageDurationChartRef.value = element instanceof HTMLDivElement ? element : undefined
}

function setMaxDurationChartRef(element: unknown) {
  maxDurationChartRef.value = element instanceof HTMLDivElement ? element : undefined
}

function metricElementRef(metric: AiPerformanceMetric): Ref<HTMLDivElement | undefined> {
  switch (metric) {
    case 'averageFirstToken':
      return averageFirstTokenChartRef
    case 'maxFirstToken':
      return maxFirstTokenChartRef
    case 'averageDuration':
      return averageDurationChartRef
    case 'maxDuration':
      return maxDurationChartRef
  }
}

function disabledDate(current: Dayjs) {
  return isRecentWindowDateDisabled(current, calendarRange.value, usageStatsWindowMaxDays.value, usageStatsWindowEndDate.value)
}

function parseDateRange(value?: { startDate?: string; endDate?: string }): [Dayjs, Dayjs] {
  return parseDateRangeKeys(value, { defaultRange: defaultDateRange, maxDays: MAX_RANGE_DAYS })
}

function syncDateRangeFromResponse(value?: { startDate?: string; endDate?: string }) {
  const start = parseDateKey(value?.startDate)
  const end = parseDateKey(value?.endDate)
  if (!start || !end || start.isAfter(end, 'day')) return
  dateRange.value = [start.startOf('day'), end.startOf('day')]
}

function normalizedDateRange(value: [Dayjs, Dayjs]): [string, string] {
  return normalizeDateRangeKeys(value, { defaultRange: defaultDateRange, maxDays: MAX_RANGE_DAYS })
}

function invalidatePerformanceRequests() {
  performanceRequestGate.invalidate()
  overview.value = undefined
  additionalSeries.value = undefined
  resolvedSeriesAccountIds.clear()
  baseLoading.value = false
  seriesLoading.value = false
  baseError.value = ''
  seriesError.value = ''
  renderCharts()
}

function deactivatePerformanceRequests() {
  if (contextLoading.value || baseLoading.value || seriesLoading.value) {
    needsReloadAfterActivation = true
  }
  contextRequestSeq += 1
  performanceRequestGate.deactivate()
  contextLoading.value = false
  baseLoading.value = false
  seriesLoading.value = false
}

function dedupeById<T>(items: T[], idFor: (item: T) => string): T[] {
  const byId = new Map<string, T>()
  for (const item of items) byId.set(idFor(item), item)
  return [...byId.values()]
}

onActivated(() => {
  performanceRequestGate.activate()
  let reloaded = false
  const filters = incoming()
  if (filters) {
    const hasRange = Boolean(filters.startDate && filters.endDate)
    const rangeChanged = hasRange && (
      filters.startDate !== formatDateKey(dateRange.value[0])
      || filters.endDate !== formatDateKey(dateRange.value[1])
    )
    const accountChanged = filters.systemAccountId !== selectedSystemAccountId.value
    if (rangeChanged || accountChanged) {
      if (hasRange) {
        dateRange.value = parseDateRange({ startDate: filters.startDate!, endDate: filters.endDate! })
        dateRangeExplicit.value = true
      }
      selectedSystemAccountId.value = filters.systemAccountId
      selectedSystemAccount.value = filters.systemAccount
      if (accountChanged) {
        invalidateAccountOptions()
        clearAccountState()
      }
      needsReloadAfterActivation = false
      void loadPerformanceContext()
      reloaded = true
    }
  }
  // 首次加载或刷新被切页中断/失败后，返回时恢复一次；否则 KeepAlive 会
  // 停在空态且 canRefresh 的旧数据门禁永远不会再触发加载。
  if (!reloaded && !contextLoading.value && !baseLoading.value
    && (needsReloadAfterActivation || !overview.value)) {
    needsReloadAfterActivation = false
    void loadPerformanceContext()
  }
  void nextTick(setupChartObserver)
})
const statsPageLifecycle = useStatsPageLifecycle({
  canRefresh: () => !contextLoading.value && !baseLoading.value,
  refresh: () => loadPerformanceContext({ quiet: true }),
  onLeaveWorkspace: () => {
    clearAccountSearchTimer()
    clearAccountState()
  }
})

watch(selectedSystemAccount, (selection) => rememberPrincipalSelection(selection), { deep: true, immediate: true })
watch(snapshotPageState, () => pageStateCache.scheduleWrite(snapshotPageState), { deep: true })
watch(() => authState.revision.value, () => {
  invalidateAccountOptions()
  invalidateSystemAccountOptions()
  contextRequestSeq += 1
  contextLoading.value = false
  invalidatePerformanceRequests()
  systemAccounts.value = []
  selectedSystemAccountId.value = allSystemAccountsValue
  selectedSystemAccount.value = undefined
  selectedCapabilityDomain.value = 'all'
  resetSystemAccountOptionsSearch()
})
</script>

<style scoped>
.ai-performance-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.ai-performance-charts {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
}

.chart-panel {
  width: 100%;
  height: 270px;
}

@media (max-width: 900px) {
  .ai-performance-charts {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
