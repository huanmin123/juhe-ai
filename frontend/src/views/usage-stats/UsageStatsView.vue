<template>
  <div class="usage-stats-page">
    <a-card class="page-card usage-stats-header-card">
      <div class="page-toolbar usage-stats-toolbar usage-stats-toolbar-desktop">
        <div class="usage-stats-filters">
          <SystemPrincipalSelect
            v-if="isManagementView"
            v-model:value="filters.systemAccountId"
            :accounts="systemAccounts"
            :active-only="false"
            :disabled="loading"
            :filter-option="false"
            :loading="systemAccountOptionsLoading"
            v-model:selected-principal="filters.systemAccount"
            all-label="全部用户"
            class="usage-stats-system-account-select"
            include-all
            placeholder="筛选用户"
            @change="handleSystemAccountFilterChange"
            @dropdown-visible-change="handleSystemAccountOptionsDropdown"
            @search="handleSystemAccountOptionsSearch"
          />
          <a-range-picker
            v-model:value="dateRange"
            :allow-clear="false"
            :disabled="loading"
            :disabled-date="disabledDate"
            class="usage-stats-range-picker"
            format="YYYY-MM-DD"
            @calendar-change="handleCalendarChange"
            @change="handleDateRangeChange"
            @open-change="handleDateRangeOpenChange"
          />
          <div class="page-toolbar-actions usage-stats-inline-actions">
            <a-button @click="resetFilters">重置</a-button>
            <a-button :loading="loading" @click="refreshUsageStats">
              <template #icon>
                <ReloadOutlined />
              </template>
              刷新
            </a-button>
          </div>
        </div>
      </div>
      <!-- 手机端紧凑条：指标切换常驻，用户/日期/添加账户收进底部抽屉 -->
      <div class="usage-stats-mobile-bar">
        <a-segmented v-model:value="selectedMetric" class="usage-stats-mobile-metric" :disabled="loading" :options="metricOptions" @change="handleMetricChange" />
        <a-button class="usage-stats-mobile-filter-button" @click="mobileFilterOpen = true">
          <template #icon>
            <FilterOutlined />
          </template>
          筛选
          <span v-if="mobileFilterActive" class="usage-stats-mobile-filter-dot" />
        </a-button>
      </div>
    </a-card>

    <a-drawer
      v-model:open="mobileFilterOpen"
      title="筛选统计"
      placement="bottom"
      height="min(66vh, 520px)"
      class="usage-stats-mobile-filter-drawer"
      :body-style="{ padding: '14px 16px 16px' }"
    >
      <div class="stats-mobile-filter-body">
        <div v-if="isManagementView" class="stats-mobile-filter-field">
          <span class="stats-mobile-filter-label">用户</span>
          <SystemPrincipalSelect
            v-model:value="filters.systemAccountId"
            :accounts="systemAccounts"
            :active-only="false"
            :disabled="loading"
            :filter-option="false"
            :loading="systemAccountOptionsLoading"
            v-model:selected-principal="filters.systemAccount"
            all-label="全部用户"
            class="stats-mobile-filter-control"
            include-all
            placeholder="筛选用户"
            @change="handleSystemAccountFilterChange"
            @dropdown-visible-change="handleSystemAccountOptionsDropdown"
            @search="handleSystemAccountOptionsSearch"
          />
        </div>
        <div class="stats-mobile-filter-field">
          <span class="stats-mobile-filter-label">时间范围</span>
          <a-range-picker
            v-model:value="dateRange"
            :allow-clear="false"
            :disabled="loading"
            :disabled-date="disabledDate"
            class="stats-mobile-filter-control"
            format="YYYY-MM-DD"
            @calendar-change="handleCalendarChange"
            @change="handleDateRangeChange"
            @open-change="handleDateRangeOpenChange"
          />
        </div>
        <div class="stats-mobile-filter-field">
          <span class="stats-mobile-filter-label">趋势账户（{{ accountFilterItems.length }}/{{ maxTrendAccounts }}）</span>
          <AccountManagePanel
            class="usage-stats-account-panel-inline"
            :collection-items="panelCollectionItems"
            :options="accountOptionRows"
            :collection-max="maxTrendAccounts"
            :max-added-accounts="maxTrendAccounts"
            :loading="accountOptionsLoading"
            :disabled="loading"
            @add="addTrendAccount"
            @remove="removeAddedTrendAccount"
            @toggle="toggleTrendAccount"
            @search="handleAccountOptionsSearch"
            @reset-defaults="resetTrendAccountDefaults"
          />
        </div>
        <div class="stats-mobile-filter-actions">
          <a-button :disabled="loading" @click="resetFilters">重置</a-button>
          <a-button type="primary" :loading="loading" @click="refreshUsageStats">
            <template #icon>
              <ReloadOutlined />
            </template>
            刷新
          </a-button>
        </div>
      </div>
    </a-drawer>

    <StatsSummaryCards
      :cards="summaryCards"
      :loading="rangeSummaryLoading"
      :error="rangeSummaryError"
      :on-retry="retryRangeSummary"
      compact
    />

    <StatsChartCard
      :title="`账户每日消耗趋势（${rangeLabel}）`"
      :loading="initialLoading"
      :has-data="hasTrendData"
      :empty-description="trendEmptyDescription"
    >
      <template #title-extra>
        <div class="usage-trend-card-controls">
          <StatsPerspectiveSwitch value="account" :disabled="loading" />
          <a-segmented v-model:value="selectedMetric" class="usage-stats-metric-segmented" :disabled="loading" :options="metricOptions" @change="handleMetricChange" />
          <AccountManagePanelPopover
            :collection-items="panelCollectionItems"
            :options="accountOptionRows"
            :collection-max="maxTrendAccounts"
            :max-added-accounts="maxTrendAccounts"
            :loading="accountOptionsLoading"
            :disabled="loading"
            :count-text="`${accountFilterItems.length}/${maxTrendAccounts}`"
            @open-change="handleAccountPanelOpenChange"
            @add="addTrendAccount"
            @remove="removeAddedTrendAccount"
            @toggle="toggleTrendAccount"
            @search="handleAccountOptionsSearch"
            @reset-defaults="resetTrendAccountDefaults"
          />
        </div>
      </template>
      <div ref="trendChartRef" class="chart-panel" />
    </StatsChartCard>

    <div v-if="selectedAccountSummary" class="usage-stats-scope-comparison">
      所选 {{ selectedTrendAccountCount }} 个账户小计
      · {{ formatInteger(selectedAccountSummary.requestCount) }} 次请求
      · {{ formatCompactInteger(selectedAccountSummary.totalTokens) }} Token
      · {{ formatCost(selectedAccountSummary.totalCost) }}
    </div>
    <AccountUsageStatsTable
      :authorization-account-tag-text="authorizationAccountTagText"
      :cache-read-rate="cacheReadRate"
      :columns="columns"
      :empty-description="accountUsageEmptyDescription"
      :has-selected-trend-accounts="hasSelectedTrendAccounts"
      :initial-loading="initialLoading"
      :loading="loading"
      :mobile-has-more="displayMobileHasMore"
      :mobile-loading-more="displayMobileLoadingMore"
      :pagination="displayTablePagination"
      :provider-name="providerName"
      :rows="displayRows"
      :scroll-x="tableScrollX"
      @change="handleTableChange"
      @mobile-load-more="loadMoreMobileRows"
      @mobile-refresh="refreshMobileRows"
    />
  </div>
</template>

<script setup lang="ts">
defineOptions({ name: 'UsageStatsView' })

import { message } from '@/lib/antd'
import { FilterOutlined, ReloadOutlined } from '@ant-design/icons-vue'
import type { Dayjs } from 'dayjs'
import { computed, onActivated, onDeactivated, reactive, ref, shallowRef, watch } from 'vue'

import { api } from '@/api/client'
import AccountManagePanel from '@/components/AccountManagePanel.vue'
import AccountManagePanelPopover from '@/components/AccountManagePanelPopover.vue'
import SystemPrincipalSelect from '@/components/SystemPrincipalSelect.vue'
import { disposeChart, ensureChart, resizeEcharts, useEchartsPageLifecycle, type ECharts } from '@/composables/useEcharts'
import { usePageStateCache } from '@/composables/usePageStateCache'
import { useRemoteSystemAccountOptions } from '@/composables/useRemoteSystemAccountOptions'
import { useResponsivePagedList, type ResponsivePagedListResult } from '@/composables/useResponsivePagedList'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { useStatsWorkspaceFilters } from '@/views/stats/useStatsWorkspaceFilters'
import { useStatsPageLifecycle } from '@/views/stats/useStatsPageLifecycle'
import { useUsageStatsWindow } from '@/composables/useUsageStatsWindow'
import { formatDateKey, formatDateLabel } from '@/shared/dateRange'
import { rememberPrincipalSelection } from '@/shared/principalLabelCache'
import { providerDisplayName } from '@/shared/providerDisplay'
import { useTheme } from '@/theme'
import type { AccountUsageStatsListResult, AccountUsageStatsRow, AccountUsageStatsTrendOverview, AccountUsageSummary } from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import StatsChartCard from '@/views/stats/StatsChartCard.vue'
import StatsSummaryCards from '@/views/stats/StatsSummaryCards.vue'
import StatsPerspectiveSwitch from '@/views/stats/StatsPerspectiveSwitch.vue'
import { formatCompactInteger, formatCost, formatInteger } from '@/views/stats/statsFormatters'
import AccountUsageStatsTable from './AccountUsageStatsTable.vue'
import {
  aggregateUsageSummaries,
  authorizationAccountTagText,
  buildAccountUsageSummaryCards,
  cacheReadRate,
  dedupeRowsById
} from './usageStatsHelpers'
import {
  accountUsageStatsParams as buildAccountUsageStatsParams,
  accountUsageStatsTableColumns,
  accountUsageStatsTableScrollX,
  type AccountUsagePageState
} from './usageStatsPageConfig'
import {
  accountUsagePageSize,
  defaultUsageStatsPageState,
  initialUsageStatsMetric,
  isUsageStatsDateDisabled,
  maxTrendAccounts,
  normalizeUsageStatsDateRange,
  parseUsageStatsDateRange,
  responseUsageStatsDateRange,
  usageStatsMetricOptions,
  type UsageStatsFilters,
  type UsageStatsPageState
} from './usageStatsPageState'
import { useUsageStatsAccountOptions } from './useUsageStatsAccountOptions'
import { useUsageStatsTrendAccountSelection } from './useUsageStatsTrendAccountSelection'
import { buildAccountUsageTrendOption, orderedUsageRows, type UsageTrendMetric } from './usageTrendChartOptions'

const { isManagementView, scopedSystemAccountId } = useScopedMenuView()
const { usageStatsWindowEndDate, usageStatsWindowMaxDays, loadUsageStatsWindow } = useUsageStatsWindow()
const statsWorkspace = useStatsWorkspaceFilters()
const incomingWorkspace = statsWorkspace.incoming()
const incomingRange = incomingWorkspace?.startDate && incomingWorkspace.endDate
  ? { startDate: incomingWorkspace.startDate, endDate: incomingWorkspace.endDate }
  : undefined

const overview = ref<AccountUsageStatsListResult>()
const rangeSummary = ref<AccountUsageSummary>()
const rangeSummaryLoading = ref(true)
const rangeSummaryError = ref('')
const rangeRowsLoaded = ref(false)
let retryFailedRangeSummary: (() => void) | undefined
let rangeSummaryAwaitingList = true
const pageStateCache = usePageStateCache<UsageStatsPageState>(undefined, defaultUsageStatsPageState, { version: 6 })
const initialPageState = pageStateCache.read()
const filters = reactive<UsageStatsFilters>({
  ...initialPageState.filters,
  ...(incomingWorkspace ? {
    systemAccountId: incomingWorkspace.systemAccountId,
    systemAccount: incomingWorkspace.systemAccount
  } : {})
})
const {
  handleDropdown: handleSystemAccountOptionsDropdown,
  handleSearch: handleSystemAccountOptionsSearch,
  loading: systemAccountOptionsLoading,
  resetSearch: resetSystemAccountOptionsSearch,
  systemAccounts
} = useRemoteSystemAccountOptions({
  enabled: () => isManagementView.value,
  selectedIds: () => [filters.systemAccountId]
})
const metricOptions = usageStatsMetricOptions
const selectedMetric = ref<UsageTrendMetric>(initialUsageStatsMetric(initialPageState.metric))
const dateRange = ref<[Dayjs, Dayjs]>(parseUsageStatsDateRange(incomingRange ?? initialPageState.range))
const dateRangeExplicit = ref(Boolean(incomingRange || initialPageState.range?.startDate || initialPageState.range?.endDate))
const calendarRange = ref<[Dayjs | null, Dayjs | null]>([null, null])
const addedTrendAccountIds = ref<string[]>([])
let usageStatsResourceRequestSeq = 0
let usageStatsTrendRequestSeq = 0
let usageStatsSummaryRequestSeq = 0
let needsReloadAfterActivation = false
let trendLoading = false
let needsTrendReloadAfterActivation = false
const {
  items: accountUsageRows,
  loading,
  mobileHasMore: accountUsageMobileHasMore,
  mobileLoadingMore: accountUsageMobileLoadingMore,
  tablePagination,
  handleTableChange,
  invalidatePendingLoads,
  loadData,
  refreshLoadedPages,
  loadMoreMobile: loadMoreMobileRows,
  resetPagination: resetAccountUsagePagination
} = useResponsivePagedList<AccountUsageStatsRow, { forceOptions?: boolean; forceCache?: boolean }>({
  pageSize: accountUsagePageSize,
  showTotal: (total, range, context) => context?.hasMore
    ? `已加载到第 ${formatInteger(range?.[1] ?? Math.max(0, total - 1))} 条账户消耗，还有更多`
    : `共 ${formatInteger(total)} 条账户消耗`,
  fetchPage: async (options, pageState): Promise<ResponsivePagedListResult<AccountUsageStatsRow>> => {
    const quiet = options.quiet === true
    const resourceRequestSeq = ++usageStatsResourceRequestSeq
    if (pageState.current === 1 && !quiet) {
      rangeRowsLoaded.value = false
      usageStatsSummaryRequestSeq += 1
      usageStatsTrendRequestSeq += 1
      rangeSummary.value = undefined
      rangeSummaryLoading.value = true
      rangeSummaryError.value = ''
      retryFailedRangeSummary = undefined
      rangeSummaryAwaitingList = true
    }
    const systemAccountId = isManagementView.value ? scopedSystemAccountId(filters.systemAccountId) : undefined
    const query = accountUsageParams(isManagementView.value ? systemAccountId : undefined, pageState)
    let usageOverview: AccountUsageStatsListResult | undefined
    await Promise.all([
      (async () => {
        const nextOverview = isManagementView.value
          ? await api.stats.accountUsage(query)
          : await api.myStats.accountUsage(query)
        if (resourceRequestSeq !== usageStatsResourceRequestSeq) return
        const normalizedOverview = normalizeAccountUsageListOverview(nextOverview)
        usageOverview = normalizedOverview
        overview.value = normalizedOverview
        syncDateRangeFromResponse(normalizedOverview.range)
        pruneLoadedTrendAccounts(normalizedOverview.rows)
        if (pageState.current === 1) {
          void loadAccountUsageSummary(normalizedOverview.range, systemAccountId, { quiet })
        }
      })(),
      loadUsageStatsWindow({
        force: options?.forceCache === true,
        viewScope: isManagementView.value ? 'admin' : 'self'
      })
    ])
    if (!usageOverview) {
      if (resourceRequestSeq !== usageStatsResourceRequestSeq) {
        return {
          items: [],
          page: pageState.current,
          pageSize: pageState.pageSize,
          total: 0,
          hasMore: false
        }
      }
      throw new Error('账户用量统计接口未返回数据')
    }
    if (pageState.current === 1) void loadAccountUsageTrend(usageOverview, systemAccountId, { quiet })
    return accountUsagePageResult(usageOverview)
  },
  requestSignature: (_options, pageState) => {
    const systemAccountId = isManagementView.value ? scopedSystemAccountId(filters.systemAccountId) : undefined
    return [
      isManagementView.value ? 'management' : 'self',
      accountUsageParams(isManagementView.value ? systemAccountId : undefined, pageState)
    ]
  },
  mergeItems: (currentRows, nextRows) => dedupeRowsById([...currentRows, ...nextRows]),
  onLoaded: () => {
    rangeRowsLoaded.value = true
    statsPageLifecycle.markLoaded()
    renderChart()
  },
  onError: (error, options) => {
    const quiet = options.quiet === true
    console.error(error)
    if (rangeSummaryAwaitingList) {
      rangeSummaryAwaitingList = false
      rangeSummaryLoading.value = false
      if (!quiet) rangeSummaryError.value = '用量汇总未加载，请重试'
    }
    if (!quiet) message.error('用量统计加载失败')
    renderChart()
  }
})

const trendChartRef = ref<HTMLDivElement>()
const trendChart = shallowRef<ECharts>()
const { pageActive, requestRender: renderChart } = useEchartsPageLifecycle({
  renderCharts: renderUsageTrendChart,
  resizeCharts,
  disposeCharts,
  onMounted: () => {
    void loadData()
  },
  onDeactivate: () => clearAccountOptionsSearchTimer(),
  onBeforeUnmount: () => clearAccountOptionsSearchTimer()
})
// 图表 builder 的主题入参在 render 函数内读取 chartTheme.value，不在 setup 阶段解构成普通对象。
const { chartTheme } = useTheme()

onActivated(() => {
  const next = statsWorkspace.incoming()
  if (next) {
    const hasRange = Boolean(next.startDate && next.endDate)
    const rangeChanged = hasRange && (
      displayRange.value[0] !== next.startDate
      || displayRange.value[1] !== next.endDate
    )
    const accountChanged = filters.systemAccountId !== next.systemAccountId
    if (rangeChanged || accountChanged) {
      if (accountChanged) {
        Object.assign(filters, {
          systemAccountId: next.systemAccountId,
          systemAccount: next.systemAccount
        })
      }
      if (hasRange) {
        dateRange.value = parseUsageStatsDateRange({ startDate: next.startDate!, endDate: next.endDate! })
        dateRangeExplicit.value = true
        calendarRange.value = [null, null]
      }
      clearTrendAccountState()
      resetAccountUsagePagination()
      needsReloadAfterActivation = false
      void loadData()
      return
    }
  }
  // KeepAlive 下首次加载/刷新可能在切页时被作废；返回时恢复一次，避免空页
  // 因 canRefresh 的旧数据门禁永远不再加载。移动端已追加多页时必须按已加载
  // 页重建列表，不能只拉当前页把前页数据替换掉。
  if (needsReloadAfterActivation || !overview.value) {
    needsReloadAfterActivation = false
    void refreshLoadedPages()
    return
  }
  if (needsTrendReloadAfterActivation && overview.value) {
    needsTrendReloadAfterActivation = false
    void loadAccountUsageTrend(
      overview.value,
      isManagementView.value ? scopedSystemAccountId(filters.systemAccountId) : undefined,
      { quiet: true }
    )
  }
})
onDeactivated(() => {
  if (loading.value || rangeSummaryLoading.value) needsReloadAfterActivation = true
  if (trendLoading) needsTrendReloadAfterActivation = true
  trendLoading = false
  invalidatePendingLoads()
  loading.value = false
  usageStatsResourceRequestSeq += 1
  usageStatsTrendRequestSeq += 1
  usageStatsSummaryRequestSeq += 1
  rangeSummaryLoading.value = false
})
const statsPageLifecycle = useStatsPageLifecycle({
  canRefresh: () => !loading.value && !rangeSummaryLoading.value,
  refresh: () => refreshLoadedPages({ quiet: true }),
  onLeaveWorkspace: () => {
    clearTrendAccountState()
    renderChart()
  }
})
const {
  accountOptionRows,
  accountOptionsLoading,
  accountOptionsKeyword,
  clearAccountOptionsSearchTimer,
  handleAccountOptionsDropdown,
  handleAccountOptionsSearch
} = useUsageStatsAccountOptions({
  isManagementView: () => isManagementView.value,
  systemAccountId: () => scopedSystemAccountId(filters.systemAccountId),
  selectedIds: () => addedTrendAccountIds.value,
  pageActive
})

const rows = computed(() => orderedUsageRows(accountUsageRows.value))
const providerNamesByCode = computed(() => new Map(accountOptionRows.value.map((account) => [account.providerCode, account.providerName])))
const hasOverview = computed(() => Boolean(overview.value))
const initialLoading = computed(() => loading.value && !hasOverview.value)
const selectedRange = computed(() => normalizeUsageStatsDateRange(dateRange.value))
const displayRange = computed(() => [formatDateKey(dateRange.value[0]), formatDateKey(dateRange.value[1])] as const)
const rangeLabel = computed(() => `${formatDateLabel(displayRange.value[0])} 至 ${formatDateLabel(displayRange.value[1])}`)
statsWorkspace.register(() => ({
  startDate: displayRange.value[0],
  endDate: displayRange.value[1],
  systemAccountId: filters.systemAccountId,
  systemAccount: filters.systemAccount
}))
// 手机端：筛选抽屉开合。
// 筛选打点：指定到具体用户时提示（'all' 是全部用户哨兵；日期为必选无「非默认」态）。
const mobileFilterOpen = ref(false)
const mobileFilterActive = computed(() => Boolean(filters.systemAccountId) && filters.systemAccountId !== 'all')
const {
  accountFilterItems,
  accountUsageEmptyDescription,
  displayRows,
  hasSelectedTrendAccounts,
  hasTrendData,
  trendEmptyDescription,
  visibleTrendRows,
  clearTrendAccountState: clearTrendAccountSelectionState,
  pruneSelectedTrendAccounts,
  removeAddedTrendAccount: removeAddedTrendAccountSelection,
  toggleTrendAccount: toggleTrendAccountSelection,
  updateAddedTrendAccounts
} = useUsageStatsTrendAccountSelection({
  overview,
  rows,
  accountOptionRows,
  addedTrendAccountIds,
  selectedRange,
  selectedMetric,
  rangeLabel,
  isManagementView: () => isManagementView.value,
  providerName
})
// 账户管理面板：桌面 Popover 与移动抽屉共用，展开时才懒加载账户候选。
// 共享管理面板条目：accountFilterItems 的 selected 字段语义即真实可见性，映射为面板的 visible。
const panelCollectionItems = computed(() => accountFilterItems.value.map((item) => ({
  id: item.account.id,
  label: item.label,
  color: item.color,
  visible: item.selected,
  removable: item.removable,
  isDefault: item.isDefault
})))
const selectedTrendAccountCount = computed(() => accountFilterItems.value.filter((item) => item.selected).length)
const displayTablePagination = computed(() => hasSelectedTrendAccounts.value ? false : tablePagination.value)
const displayMobileHasMore = computed(() => hasSelectedTrendAccounts.value ? false : accountUsageMobileHasMore.value)
const displayMobileLoadingMore = computed(() => hasSelectedTrendAccounts.value ? false : accountUsageMobileLoadingMore.value)
const tableScrollX = computed(() => accountUsageStatsTableScrollX(isManagementView.value))
const columns = computed(() => accountUsageStatsTableColumns(isManagementView.value))
const selectedAccountSummary = computed(() => hasSelectedTrendAccounts.value
  && !loading.value
  && rangeRowsLoaded.value
  && displayRows.value.length === selectedTrendAccountCount.value
  ? aggregateUsageSummaries(displayRows.value.map((row) => row.rangeUsage))
  : undefined)
const summaryCards = computed(() => {
  return buildAccountUsageSummaryCards({
    summary: rangeSummary.value
  })
})

function refreshUsageStats() {
  resetAccountUsagePagination()
  void loadData({ forceCache: true })
}

function retryRangeSummary() {
  if (retryFailedRangeSummary) retryFailedRangeSummary()
  else refreshUsageStats()
}

function resetFilters() {
  const defaults = defaultUsageStatsPageState()
  Object.assign(filters, defaults.filters)
  selectedMetric.value = defaults.metric
  dateRange.value = parseUsageStatsDateRange(defaults.range)
  dateRangeExplicit.value = false
  clearTrendAccountState()
  resetAccountUsagePagination()
  resetSystemAccountOptionsSearch()
  pageStateCache.clear()
  statsWorkspace.clear()
  void loadData()
}

function handleSystemAccountFilterChange() {
  if (filters.systemAccountId === allSystemAccountsValue) {
    filters.systemAccount = undefined
  }
  statsWorkspace.persist()
  resetAccountUsagePagination()
  clearTrendAccountState()
  void loadData()
}

async function refreshMobileRows() {
  resetAccountUsagePagination()
  await loadData({ forceCache: true })
}

function accountUsagePageResult(usageOverview: AccountUsageStatsListResult): ResponsivePagedListResult<AccountUsageStatsRow> {
  return {
    items: usageOverview.rows,
    page: usageOverview.page,
    pageSize: usageOverview.pageSize || accountUsagePageSize,
    total: usageOverview.total,
    hasMore: usageOverview.hasMore
  }
}

function normalizeAccountUsageListOverview(nextOverview: AccountUsageStatsListResult): AccountUsageStatsListResult {
  const previousDailyUsageById = new Map((overview.value?.rows ?? []).map((row) => [row.id, row.dailyUsage]))
  const defaultTrendAccountIds = nextOverview.rows
    .map((row) => row.id)
    .filter((id) => !addedTrendAccountIds.value.includes(id))
    .slice(0, Math.max(0, maxTrendAccounts - addedTrendAccountIds.value.length))
  return {
    ...nextOverview,
    defaultTrendAccountIds,
    rows: nextOverview.rows.map((row) => ({
      ...row,
      dailyUsage: previousDailyUsageById.get(row.id) ?? []
    }))
  }
}

async function loadAccountUsageTrend(
  usageOverview: AccountUsageStatsListResult,
  systemAccountId?: string,
  options: { quiet?: boolean } = {}
): Promise<void> {
  const quiet = options.quiet === true
  const requestSeq = ++usageStatsTrendRequestSeq
  const accountIds = [...new Set([
    ...addedTrendAccountIds.value,
    ...usageOverview.defaultTrendAccountIds
  ])].slice(0, maxTrendAccounts)
  if (!accountIds.length) {
    needsTrendReloadAfterActivation = false
    renderChart()
    return
  }
  trendLoading = true
  needsTrendReloadAfterActivation = false
  try {
    const params = {
      systemAccountId,
      startDate: usageOverview.range.startDate,
      endDate: usageOverview.range.endDate,
      accountIds
    }
    const trend = isManagementView.value
      ? await api.stats.accountUsageTrend(params)
      : await api.myStats.accountUsageTrend(params)
    if (requestSeq !== usageStatsTrendRequestSeq) return
    applyAccountUsageTrend(trend)
  } catch (error) {
    if (requestSeq !== usageStatsTrendRequestSeq) return
    console.error(error)
    needsTrendReloadAfterActivation = true
    if (!quiet) message.error('账户趋势加载失败')
  } finally {
    if (requestSeq === usageStatsTrendRequestSeq) trendLoading = false
  }
}

async function loadAccountUsageSummary(
  range: AccountUsageStatsListResult['range'],
  systemAccountId?: string,
  options: { quiet?: boolean } = {}
): Promise<void> {
  // 没有旧摘要时不能静默：首次仍要显示加载态和错误。
  const quiet = options.quiet === true && Boolean(rangeSummary.value)
  const requestSeq = ++usageStatsSummaryRequestSeq
  rangeSummaryAwaitingList = false
  if (!quiet) {
    rangeSummaryLoading.value = true
    rangeSummaryError.value = ''
    retryFailedRangeSummary = undefined
  }
  try {
    const params = { systemAccountId, startDate: range.startDate, endDate: range.endDate }
    const result = isManagementView.value
      ? await api.stats.accountUsageSummary(params)
      : await api.myStats.accountUsageSummary(params)
    if (requestSeq !== usageStatsSummaryRequestSeq) return
    rangeSummary.value = result.summary
    rangeSummaryError.value = ''
  } catch (error) {
    if (requestSeq !== usageStatsSummaryRequestSeq) return
    console.error(error)
    if (!quiet) {
      rangeSummary.value = undefined
      rangeSummaryError.value = '用量汇总加载失败，请重试'
      retryFailedRangeSummary = () => void loadAccountUsageSummary(range, systemAccountId)
    }
  } finally {
    if (requestSeq === usageStatsSummaryRequestSeq && !quiet) rangeSummaryLoading.value = false
  }
}

function applyAccountUsageTrend(trend: AccountUsageStatsTrendOverview): void {
  const dailyUsageById = new Map(trend.rows.map((row) => [row.id, row.dailyUsage]))
  const mergeDailyUsage = (row: AccountUsageStatsRow): AccountUsageStatsRow => ({
    ...row,
    dailyUsage: dailyUsageById.get(row.id) ?? row.dailyUsage
  })
  accountUsageRows.value = accountUsageRows.value.map(mergeDailyUsage)
  if (overview.value) {
    overview.value = {
      ...overview.value,
      rows: overview.value.rows.map(mergeDailyUsage)
    }
  }
  renderChart()
}

function accountUsageParams(systemAccountId: string | undefined, pageState: AccountUsagePageState) {
  return buildAccountUsageStatsParams({
    systemAccountId,
    dateRange: dateRangeExplicit.value ? selectedRange.value : undefined,
    accountIds: addedTrendAccountIds.value,
    pageState
  })
}

function handleDateRangeChange() {
  dateRange.value = parseUsageStatsDateRange({
    startDate: formatDateKey(dateRange.value[0]),
    endDate: formatDateKey(dateRange.value[1])
  })
  dateRangeExplicit.value = true
  statsWorkspace.persist()
  resetAccountUsagePagination()
  void loadData()
}

function handleCalendarChange(value: Array<Dayjs | null> | null) {
  calendarRange.value = [value?.[0] ?? null, value?.[1] ?? null]
}

function handleDateRangeOpenChange(open: boolean) {
  if (!open) {
    calendarRange.value = [null, null]
  }
}

function handleMetricChange() {
  renderChart()
}

function toggleTrendAccount(id: string) {
  if (toggleTrendAccountSelection(id)) {
    renderChart()
  }
}

function handleAddedTrendAccountsChange(value: string[], previousValue: string[]) {
  accountOptionsKeyword.value = ''
  updateAddedTrendAccounts(value, previousValue)
  void loadData({ quiet: true })
}

function removeAddedTrendAccount(id: string) {
  if (!removeAddedTrendAccountSelection(id)) return
  void loadData({ quiet: true })
  renderChart()
}

function clearTrendAccountState() {
  clearTrendAccountSelectionState()
  accountOptionRows.value = []
  accountOptionsKeyword.value = ''
  clearAccountOptionsSearchTimer()
}

function handleAccountPanelOpenChange(open: boolean) {
  handleAccountOptionsDropdown(open)
}

function addTrendAccount(id: string) {
  if (accountFilterItems.value.some((item) => item.account.id === id)) return
  if (addedTrendAccountIds.value.length >= maxTrendAccounts) {
    message.warning(`最多添加 ${maxTrendAccounts} 个账户`)
    return
  }
  handleAddedTrendAccountsChange([...addedTrendAccountIds.value, id], addedTrendAccountIds.value)
}

function resetTrendAccountDefaults() {
  clearTrendAccountState()
  resetAccountUsagePagination()
  void loadData({ quiet: true })
}

function disabledDate(current: Dayjs) {
  return isUsageStatsDateDisabled(current, calendarRange.value, usageStatsWindowEndDate.value, usageStatsWindowMaxDays.value)
}

function providerName(providerCode?: string) {
  const normalizedCode = providerCode?.trim()
  return normalizedCode
    ? providerNamesByCode.value.get(normalizedCode) ?? providerDisplayName(normalizedCode)
    : providerDisplayName(providerCode)
}

async function renderUsageTrendChart() {
  if (!overview.value || !hasTrendData.value) {
    disposeChart(trendChart)
    return
  }
  const chart = await ensureChart(trendChartRef, trendChart, () => pageActive.value)
  if (!chart || !overview.value || !pageActive.value) return
  const labelById = new Map(accountFilterItems.value.map((item) => [item.account.id, item.label]))
  chart.setOption(
    buildAccountUsageTrendOption(overview.value, selectedMetric.value, chartTheme.value, visibleTrendRows.value, {
      labelFor: (row) => labelById.get(row.id) ?? row.name
    }),
    { notMerge: true }
  )
}

function resizeCharts() {
  resizeEcharts([trendChart.value])
}

function disposeCharts() {
  disposeChart(trendChart)
}

function snapshotPageState(): UsageStatsPageState {
  const [startDate, endDate] = selectedRange.value
  return {
    filters: { ...filters },
    metric: selectedMetric.value,
    range: dateRangeExplicit.value ? { startDate, endDate } : undefined
  }
}

function syncDateRangeFromResponse(value?: { startDate?: string; endDate?: string }) {
  const responseRange = responseUsageStatsDateRange(value)
  if (!responseRange) return
  dateRange.value = responseRange
}

function pruneLoadedTrendAccounts(currentRows: AccountUsageStatsRow[]) {
  pruneSelectedTrendAccounts(currentRows)
}

watch(snapshotPageState, () => pageStateCache.scheduleWrite(snapshotPageState), { deep: true })
watch(() => filters.systemAccount, (selection) => rememberPrincipalSelection(selection), { deep: true, immediate: true })
watch(mobileFilterOpen, (open) => {
  if (open) handleAccountOptionsDropdown(true)
})
</script>

<style scoped>
.usage-stats-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.usage-stats-header-card :deep(.ant-card-body) {
  padding: 16px 18px;
}

.usage-stats-toolbar {
  margin: 0;
  gap: 8px;
}

.usage-stats-filters {
  display: flex;
  flex: 1 1 auto;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.usage-stats-system-account-select {
  width: 220px;
}

.usage-stats-range-picker {
  flex: 0 1 240px;
  width: auto;
  min-width: 0;
  max-width: 100%;
}

.usage-stats-metric-segmented {
  width: max-content;
  max-width: 100%;
}

/* 趋势卡头部控件组：视角切换 + 指标切换 + 账户面板，均只作用于本卡 */
.usage-trend-card-controls {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 10px;
}

.usage-stats-account-panel-inline {
  width: 100%;
}

/* 按钮组并入筛选行尾：宽屏单行右贴，窄屏随筛选换行到行尾，不单独占行 */
.usage-stats-inline-actions {
  margin-left: auto;
  flex: 0 0 auto;
}

/* 手机端紧凑筛选条（桌面隐藏） */
.usage-stats-mobile-bar {
  display: none;
}

.usage-stats-mobile-metric {
  flex: 1 1 auto;
  min-width: 0;
  max-width: 100%;
}

.usage-stats-mobile-bar :deep(.ant-segmented-item-label) {
  padding: 6px 12px;
}

.usage-stats-mobile-filter-button {
  position: relative;
  flex: 0 0 auto;
}

.usage-stats-mobile-filter-dot {
  position: absolute;
  top: 6px;
  right: 6px;
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--juhe-coral, var(--juhe-coral));
}

.stats-mobile-filter-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.stats-mobile-filter-label {
  color: var(--juhe-muted);
  font-size: 12px;
}

.stats-mobile-filter-control {
  width: 100%;
}

.stats-mobile-filter-actions {
  display: flex;
  gap: 12px;
  margin-top: 4px;
}

.stats-mobile-filter-actions .ant-btn {
  flex: 1 1 0;
}

.chart-panel {
  width: 100%;
  height: 360px;
}

.usage-stats-scope-comparison {
  color: var(--juhe-muted);
  font-size: 12px;
}

@media (max-width: 900px) {
  .usage-stats-toolbar-desktop {
    display: none;
  }

  .usage-stats-mobile-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    min-width: 0;
  }

  .chart-panel {
    height: 300px;
  }
}

@media (min-width: 901px) {
  .usage-stats-mobile-filter-drawer {
    display: none;
  }
}
</style>
