<template>
  <div class="authorization-usage-page">
    <a-card class="page-card authorization-usage-header-card">
      <ResponsiveListToolbar
        :show-search="false"
        filter-title="筛选用户消耗"
        :active-filter-count="activeFilterCount"
        :advanced-filter-count="advancedFilterCount"
        :refresh-loading="loading || summaryLoading"
        @reset="resetFilters"
        @refresh="refreshUsage"
        @search="loadData"
      >
        <template #inline-filters>
          <a-range-picker
            v-model:value="dateRange"
            :allow-clear="false"
            :disabled="loading"
            :disabled-date="disabledDate"
            class="authorization-usage-range responsive-list-inline-filter"
            format="YYYY-MM-DD"
            @calendar-change="handleCalendarChange"
            @change="handleDateRangeChange"
            @open-change="handleDateRangeOpenChange"
          />
          <SystemPrincipalSelect
            v-if="isManagementView"
            v-model:value="filters.resourceOwnerSystemAccountId"
            v-model:selected-principal="filters.resourceOwnerSystemAccount"
            :accounts="resourceOwnerUsers"
            :active-only="false"
            :filter-option="false"
            :loading="resourceOwnerUserOptionsLoading"
            include-all
            all-label="全部资源归属用户"
            class="authorization-usage-select responsive-list-inline-filter"
            placeholder="筛选资源归属用户"
            @change="handleResourceOwnerChange"
            @dropdown-visible-change="handleResourceOwnerUserOptionsDropdown"
            @search="handleResourceOwnerUserOptionsSearch"
          />
          <SystemPrincipalSelect
            v-model:value="filters.teamId"
            v-model:selected-principal="filters.team"
            :teams="teams"
            :active-only="false"
            :filter-option="false"
            :loading="teamOptionsLoading"
            allow-clear
            class="authorization-usage-select responsive-list-inline-filter"
            placeholder="筛选所属团队"
            scope="team"
            @change="handleTeamChange"
            @dropdown-visible-change="handleTeamOptionsDropdown"
            @search="handleTeamOptionsSearch"
          />
          <SystemPrincipalSelect
            v-model:value="filters.granteeSystemAccountId"
            v-model:selected-principal="filters.granteeSystemAccount"
            :accounts="granteeUsers"
            :active-only="false"
            :filter-option="false"
            :loading="granteeUserOptionsLoading"
            allow-clear
            class="authorization-usage-select responsive-list-inline-filter"
            placeholder="筛选被授权用户"
            @change="handleUserChange"
            @dropdown-visible-change="handleGranteeUserOptionsDropdown"
            @search="handleGranteeUserOptionsSearch"
          />
        </template>
        <template #advanced-filters>
          <a-form layout="vertical" class="advanced-filter-form">
            <AuthorizationUsageResourceFilterFields
              v-model:resource-type="filters.resourceType"
              v-model:resource-id="filters.resourceId"
              v-model:resource-account="filters.resourceAccount"
              v-model:resource-group="filters.resourceGroup"
              variant="advanced"
              type-label="授权内容"
              resource-label="授权资源"
              resource-placeholder="筛选授权资源"
              empty-type-placeholder="先选择授权内容"
              :resource-type-options="resourceTypeOptions"
              :resource-options="resourceOptions"
              :resource-options-loading="resourceOptionsLoading"
              :resource-group-disabled="resourceGroupDisabled"
              @resource-type-change="handleResourceTypeChange"
              @resource-change="handleResourceChange"
              @resource-options-dropdown="handleResourceOptionsDropdown"
              @resource-options-search="handleResourceOptionsSearch"
            />
          </a-form>
        </template>
        <template #filters>
          <label class="mobile-filter-field">
            <span>用量日期</span>
            <a-range-picker
              v-model:value="dateRange"
              :allow-clear="false"
              :disabled="loading"
              :disabled-date="disabledDate"
              format="YYYY-MM-DD"
              @calendar-change="handleCalendarChange"
              @change="handleDateRangeChange"
              @open-change="handleDateRangeOpenChange"
            />
          </label>
          <label class="mobile-filter-field">
            <span>所属团队</span>
            <SystemPrincipalSelect
              v-model:value="filters.teamId"
              v-model:selected-principal="filters.team"
              :teams="teams"
              :active-only="false"
              :filter-option="false"
              :loading="teamOptionsLoading"
              allow-clear
              scope="team"
              placeholder="筛选所属团队"
              @change="handleTeamChange"
              @dropdown-visible-change="handleTeamOptionsDropdown"
              @search="handleTeamOptionsSearch"
            />
          </label>
          <label class="mobile-filter-field">
            <span>被授权用户</span>
            <SystemPrincipalSelect
              v-model:value="filters.granteeSystemAccountId"
              v-model:selected-principal="filters.granteeSystemAccount"
              :accounts="granteeUsers"
              :active-only="false"
              :filter-option="false"
              :loading="granteeUserOptionsLoading"
              allow-clear
              placeholder="筛选被授权用户"
              @change="handleUserChange"
              @dropdown-visible-change="handleGranteeUserOptionsDropdown"
              @search="handleGranteeUserOptionsSearch"
            />
          </label>
          <AuthorizationUsageResourceFilterFields
            v-model:resource-type="filters.resourceType"
            v-model:resource-id="filters.resourceId"
            v-model:resource-account="filters.resourceAccount"
            v-model:resource-group="filters.resourceGroup"
            variant="mobile"
            type-label="授权内容"
            resource-label="授权资源"
            resource-placeholder="筛选授权资源"
            empty-type-placeholder="先选择授权内容"
            :resource-type-options="resourceTypeOptions"
            :resource-options="resourceOptions"
            :resource-options-loading="resourceOptionsLoading"
            :resource-group-disabled="resourceGroupDisabled"
            @resource-type-change="handleResourceTypeChange"
            @resource-change="handleResourceChange"
            @resource-options-dropdown="handleResourceOptionsDropdown"
            @resource-options-search="handleResourceOptionsSearch"
          >
            <template #between>
              <label v-if="isManagementView" class="mobile-filter-field">
                <span>资源归属用户</span>
                <SystemPrincipalSelect
                  v-model:value="filters.resourceOwnerSystemAccountId"
                  v-model:selected-principal="filters.resourceOwnerSystemAccount"
                  :accounts="resourceOwnerUsers"
                  :active-only="false"
                  :filter-option="false"
                  :loading="resourceOwnerUserOptionsLoading"
                  include-all
                  all-label="全部资源归属用户"
                  placeholder="筛选资源归属用户"
                  @change="handleResourceOwnerChange"
                  @dropdown-visible-change="handleResourceOwnerUserOptionsDropdown"
                  @search="handleResourceOwnerUserOptionsSearch"
                />
              </label>
            </template>
          </AuthorizationUsageResourceFilterFields>
        </template>
      </ResponsiveListToolbar>
    </a-card>

    <StatsSummaryCards :cards="summaryCards" :loading="summaryLoading" />

    <a-alert v-if="summaryError" class="authorization-usage-error-alert" type="error" show-icon>
      <template #message>
        <div class="authorization-usage-error-body">
          <span class="authorization-usage-error-text">{{ summaryError }}</span>
          <a-button size="small" :loading="summaryLoading" @click="refreshUsage">重试</a-button>
        </div>
      </template>
    </a-alert>

    <a-card class="page-card authorization-usage-table-card" :loading="rowsInitialLoading">
      <div class="authorization-usage-table-head">
        <h3>用户消耗明细</h3>
      </div>
      <a-alert v-if="rowsError" class="authorization-usage-error-alert" type="error" show-icon>
        <template #message>
          <div class="authorization-usage-error-body">
            <span class="authorization-usage-error-text">{{ rowsError }}</span>
            <a-button size="small" :loading="loading" @click="refreshUsage">重试</a-button>
          </div>
        </template>
      </a-alert>
      <ResponsiveDataList
        class="authorization-usage-responsive-list"
        table-class="page-table authorization-usage-table"
        :columns="columns"
        :data-source="visibleUserRows"
        row-key="id"
        :loading="loading"
        :pagination="tablePagination"
        :scroll-x="1440"
        mobile-pagination
        :mobile-has-more="mobileHasMore"
        :loading-more="mobileLoadingMore"
        pull-refresh-enabled
        :refreshing="loading"
        @change="handleTableChange"
        @mobile-load-more="loadMoreMobileUserRows"
        @mobile-refresh="refreshMobileUsage"
      >
        <template #emptyText>
          <a-empty class="page-empty-card" description="当前筛选范围暂无用户授权消耗。" />
        </template>
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'user'">
            <div class="authorization-usage-user-cell">
              <span class="authorization-usage-name">{{ record.userName }}</span>
            </div>
          </template>
          <template v-else-if="column.key === 'teams'">
            <div class="authorization-usage-resource-cell">
              <span class="authorization-usage-name">{{ teamDisplayName(record) }}</span>
              <a-tag v-if="authorizationSourceTag(record)" :color="authorizationSourceTag(record)!.color">{{ authorizationSourceTag(record)!.text }}</a-tag>
            </div>
          </template>
          <template v-else-if="column.key === 'account'">
            <div class="authorization-usage-resource-cell">
              <span class="authorization-usage-name">{{ resourceDisplayName(record) }}</span>
              <a-tag v-if="record.resourceType" :color="resourceTypeTag(record.resourceType).color">{{ resourceTypeTag(record.resourceType).text }}</a-tag>
            </div>
          </template>
          <template v-else-if="column.key === 'accountOwner'">
            <div class="authorization-usage-user-cell">
              <span class="authorization-usage-name">{{ record.accountOwnerSystemAccountName || '-' }}</span>
            </div>
          </template>
          <template v-else-if="column.key === 'usage'">
            <UsageSummaryTags :usage="record.usage" />
          </template>
          <template v-else-if="column.key === 'lastUsedAt'">
            {{ formatDateTime(record.lastUsedAt) }}
          </template>
        </template>
        <template #card="{ record }">
          <article class="mobile-list-card">
            <div class="mobile-list-card-head">
              <div>
                <div class="mobile-list-card-title">{{ record.userName }}</div>
              </div>
            </div>
            <div class="mobile-list-meta-grid">
              <div class="mobile-list-meta-item mobile-list-meta-wide">
                <span>范围消耗</span>
                <strong><UsageSummaryTags :usage="record.usage" /></strong>
              </div>
              <div class="mobile-list-meta-item">
                <span>所属团队</span>
                <strong class="authorization-usage-resource-cell">
                  <span>{{ teamDisplayName(record) }}</span>
                  <a-tag v-if="authorizationSourceTag(record)" :color="authorizationSourceTag(record)!.color">{{ authorizationSourceTag(record)!.text }}</a-tag>
                </strong>
              </div>
              <div class="mobile-list-meta-item">
                <span>资源名称</span>
                <strong class="authorization-usage-resource-cell">
                  <span>{{ resourceDisplayName(record) }}</span>
                  <a-tag v-if="record.resourceType" :color="resourceTypeTag(record.resourceType).color">{{ resourceTypeTag(record.resourceType).text }}</a-tag>
                </strong>
              </div>
              <div class="mobile-list-meta-item">
                <span>资源归属人</span>
                <strong>{{ record.accountOwnerSystemAccountName || '-' }}</strong>
              </div>
              <div class="mobile-list-meta-item mobile-list-meta-wide">
                <span>最后使用</span>
                <strong>{{ formatDateTime(record.lastUsedAt) }}</strong>
              </div>
            </div>
          </article>
        </template>
      </ResponsiveDataList>
    </a-card>
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import { api } from '@/api/client'
import ResponsiveDataList from '@/components/ResponsiveDataList.vue'
import ResponsiveListToolbar from '@/components/ResponsiveListToolbar.vue'
import SystemPrincipalSelect from '@/components/SystemPrincipalSelect.vue'
import UsageSummaryTags from '@/components/UsageSummaryTags.vue'
import { usePageStateCache } from '@/composables/usePageStateCache'
import { authState } from '@/composables/useAuth'
import { useRemoteAuthorizationPrincipalOptions } from '@/composables/useRemoteAuthorizationPrincipalOptions'
import { useResponsivePagedList, type ResponsivePagedListLoadOptions } from '@/composables/useResponsivePagedList'
import { isDateKey } from '@/shared/dateRange'
import { sanitizePaginationState, type PagePaginationState } from '@/shared/pageStateSanitizers'
import type { AuthorizationUserUsageRowsResult, AuthorizationUserUsageRow, AuthorizationUserUsageSummary, SystemAccountPrincipalSummary, SystemTeamPrincipalSummary } from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import StatsSummaryCards from '@/views/stats/StatsSummaryCards.vue'
import { extractApiErrorMessage, formatDateTime } from './authorizationFormatters'
import {
  authorizationSourceTag,
  buildAuthorizationUserUsageSummaryCards,
  createAuthorizationUsageShowTotal,
  resourceDisplayName,
  resourceTypeTag,
  teamDisplayName
} from './authorizationUsageDisplay'
import {
  countAuthorizationUsageAdvancedFilters,
  countAuthorizationUserUsageActiveFilters,
  defaultAuthorizationUserUsageFilters,
  type AuthorizationUserUsageFilters
} from './authorizationUsageFilters'
import AuthorizationUsageResourceFilterFields from './AuthorizationUsageResourceFilterFields.vue'
import { authorizationUserUsageColumns } from './authorizationUsageTableConfig'
import { authorizationResourceTypeOptions } from './authorizationTableColumns'
import { useAuthorizationUsageDateRange } from './useAuthorizationUsageDateRange'
import { useAuthorizationUsageResourceFilters } from './useAuthorizationUsageResourceFilters'
import { buildAuthorizationUsageSignature, createAuthorizationUsageRequestGate } from './authorizationUsageRequestGate'
import {
  authorizationUserUsageRouteFiltersFromQuery,
  hasAuthorizationUserUsageRouteFilters,
  isAuthorizationUserUsageRoutePath
} from './authorizationUserUsageRouteFilters'

interface AuthorizationUserUsagePageState {
  dateRange: {
    explicit: boolean
    startDate?: string
    endDate?: string
  }
  filters: AuthorizationUserUsageFilters
  pagination: PagePaginationState
}

const route = useRoute()
const authorizationUsagePageSize = 20
const pageStateCache = usePageStateCache<AuthorizationUserUsagePageState>(undefined, defaultAuthorizationUserUsagePageState, {
  sanitize: sanitizeAuthorizationUserUsagePageState,
  version: 2
})
const initialPageState = pageStateCache.read()
const overview = ref<AuthorizationUserUsageRowsResult>()
const usageSummary = ref<AuthorizationUserUsageSummary>()
const summaryLoading = ref(false)
const summaryError = ref('')
const rowsError = ref('')
const summaryResolvedSignature = ref('')
const rowsResolvedSignature = ref('')
const requestGate = createAuthorizationUsageRequestGate()
let pageActive = true
const requestEpoch = ref(0)
let routeHadUsageFilters = false

const filters = reactive<AuthorizationUserUsageFilters>({ ...defaultAuthorizationUserUsageFilters(), ...initialPageState.filters })
const {
  isManagementView,
  selectedResourceOwnerSystemAccountId,
  resourceGroupDisabled,
  resourceOptions,
  resourceOptionsLoading,
  handleResourceOptionsDropdown,
  handleResourceOptionsSearch,
  invalidate: invalidateResourceOptions,
  loadSelectedResourceOption,
  resetResourceId,
  resetResourceOptionsSearch
} = useAuthorizationUsageResourceFilters(filters, {
  onMissingSelectedResourceId: () => reloadFromFirstPage()
})
const {
  handleDropdown: handleTeamOptionsDropdown,
  handleSearch: handleTeamOptionsSearch,
  invalidate: invalidateTeamOptions,
  loadSelected: loadSelectedTeamOptions,
  loading: teamOptionsLoading,
  options: teams,
  resetSearch: resetTeamOptionsSearch
} = useRemoteAuthorizationPrincipalOptions<SystemTeamPrincipalSummary>({
  errorMessage: '加载授权团队失败',
  isManagementView: () => isManagementView.value,
  kind: 'team',
  onMissingSelectedIds: (ids) => {
    if (!filters.teamId || !ids.includes(filters.teamId)) return
    filters.teamId = undefined
    filters.team = undefined
    reloadFromFirstPage()
  },
  selectedIds: () => [filters.teamId]
})
const {
  handleDropdown: handleGranteeUserOptionsDropdown,
  handleSearch: handleGranteeUserOptionsSearch,
  invalidate: invalidateGranteeUserOptions,
  loadSelected: loadSelectedGranteeUserOptions,
  loading: granteeUserOptionsLoading,
  options: granteeUsers,
  resetSearch: resetGranteeUserOptionsSearch
} = useRemoteAuthorizationPrincipalOptions<SystemAccountPrincipalSummary>({
  errorMessage: '加载被授权用户列表失败',
  isManagementView: () => isManagementView.value,
  kind: 'account',
  onMissingSelectedIds: (ids) => {
    if (!filters.granteeSystemAccountId || !ids.includes(filters.granteeSystemAccountId)) return
    filters.granteeSystemAccountId = undefined
    filters.granteeSystemAccount = undefined
    reloadFromFirstPage()
  },
  selectedIds: () => [filters.granteeSystemAccountId]
})
const {
  handleDropdown: handleResourceOwnerUserOptionsDropdown,
  handleSearch: handleResourceOwnerUserOptionsSearch,
  invalidate: invalidateResourceOwnerUserOptions,
  loadSelected: loadSelectedResourceOwnerUserOptions,
  loading: resourceOwnerUserOptionsLoading,
  options: resourceOwnerUsers,
  resetSearch: resetResourceOwnerUserOptionsSearch
} = useRemoteAuthorizationPrincipalOptions<SystemAccountPrincipalSummary>({
  enabled: () => isManagementView.value,
  errorMessage: '加载资源归属用户列表失败',
  isManagementView: () => true,
  kind: 'account',
  onMissingSelectedIds: (ids) => {
    const current = filters.resourceOwnerSystemAccountId
    if (!current || current === allSystemAccountsValue || !ids.includes(current)) return
    filters.resourceOwnerSystemAccountId = allSystemAccountsValue
    filters.resourceOwnerSystemAccount = undefined
    resetResourceId()
    resetResourceOwnerUserOptionsSearch()
    resetResourceOptionsSearch()
    reloadFromFirstPage({ forceOptions: true })
  },
  selectedIds: () => [filters.resourceOwnerSystemAccountId]
})
const {
  dateRange,
  dateRangeExplicit,
  displayRange,
  handleDateRangeChange,
  selectedRangeParams,
  handleCalendarChange,
  handleDateRangeOpenChange,
  disabledDate,
  resetDateRange,
  setExplicitDateRange,
  syncDateRangeFromResponse
} = useAuthorizationUsageDateRange({
  viewScope: isManagementView.value ? 'admin' : 'self',
  onChange: reloadFromFirstPage
})
if (initialPageState.dateRange.explicit) {
  setExplicitDateRange({
    startDate: initialPageState.dateRange.startDate,
    endDate: initialPageState.dateRange.endDate
  })
}
const {
  items: userRows,
  loading,
  mobileHasMore,
  mobileLoadingMore,
  pagination,
  tablePagination,
  handleTableChange,
  invalidatePendingLoads,
  loadData,
  loadMoreMobile: loadMoreMobileUserRows,
  resetPagination
} = useResponsivePagedList<AuthorizationUserUsageRow, { forceOptions?: boolean }>({
  pageSize: authorizationUsagePageSize,
  initialPagination: initialPageState.pagination,
  showTotal: createAuthorizationUsageShowTotal('用户消耗'),
  fetchPage: fetchUserUsagePage,
  onError: (error) => {
    console.error(error)
    rowsError.value = extractApiErrorMessage(error, '加载用户消耗明细失败')
  },
  requestSignature: () => [currentUsageSignature(), requestEpoch.value]
})
const resourceTypeOptions = authorizationResourceTypeOptions
const columns = authorizationUserUsageColumns

const rowsInitialLoading = computed(() => loading.value && !overview.value)
const activeFilterCount = computed(() => countAuthorizationUserUsageActiveFilters(filters, {
  dateRangeExplicit: dateRangeExplicit.value,
  resourceGroupDisabled: resourceGroupDisabled.value,
  selectedResourceOwnerSystemAccountId: selectedResourceOwnerSystemAccountId.value
}))
const advancedFilterCount = computed(() => countAuthorizationUsageAdvancedFilters(filters, resourceGroupDisabled.value))
const visibleUserRows = computed(() => rowsResolvedSignature.value === currentUsageSignature() ? userRows.value : [])
const summaryCards = computed(() => buildAuthorizationUserUsageSummaryCards({
  summary: summaryResolvedSignature.value === currentUsageSignature() ? usageSummary.value?.summary : undefined
}))

async function fetchUserUsagePage(loadPageOptions: ResponsivePagedListLoadOptions & { forceOptions?: boolean }, pageState: { current: number; pageSize: number }) {
  const signature = currentUsageSignature()
  const requestToken = requestGate.begin('rows', signature)
  rowsError.value = ''
  const ownerSystemAccountId = selectedResourceOwnerSystemAccountId.value
  const rangeParams = selectedRangeParams()
  const params = {
    systemAccountId: ownerSystemAccountId,
    resourceType: filters.resourceType === 'all' ? undefined : filters.resourceType,
    resourceId: filters.resourceType === 'all' || resourceGroupDisabled.value ? undefined : filters.resourceId,
    teamId: filters.teamId,
    granteeSystemAccountId: filters.granteeSystemAccountId,
    page: pageState.current,
    pageSize: pageState.pageSize,
    ...rangeParams
  }
  if (loadPageOptions.forceOptions === true) {
    resetTeamOptionsSearch()
    resetGranteeUserOptionsSearch()
    resetResourceOwnerUserOptionsSearch()
    resetResourceOptionsSearch()
  }
  const usageOverview = isManagementView.value ? await api.authorizationCenter.userUsage(params) : await api.myAuthorizationCenter.userUsage(params)
  if (!requestGate.isCurrent(requestToken, currentUsageSignature())) return { ...usageOverview, items: [], superseded: true }
  if (!requestGate.acceptRange(requestToken, currentUsageSignature(), usageOverview.range)) throw new Error('用户明细与汇总统计范围不一致')
  overview.value = usageOverview
  rowsResolvedSignature.value = signature
  syncDateRangeFromResponse(usageOverview.range)
  return {
    items: usageOverview.rows,
    page: usageOverview.page,
    pageSize: usageOverview.pageSize,
    total: usageOverview.total,
    hasMore: usageOverview.hasMore
  }
}

async function loadUsageSummary() {
  const signature = currentUsageSignature()
  const requestToken = requestGate.begin('summary', signature)
  if (summaryResolvedSignature.value !== signature) usageSummary.value = undefined
  summaryError.value = ''
  summaryLoading.value = true
  try {
    const params = {
      systemAccountId: selectedResourceOwnerSystemAccountId.value,
      resourceType: filters.resourceType === 'all' ? undefined : filters.resourceType,
      resourceId: filters.resourceType === 'all' || resourceGroupDisabled.value ? undefined : filters.resourceId,
      teamId: filters.teamId,
      granteeSystemAccountId: filters.granteeSystemAccountId,
      ...selectedRangeParams()
    }
    const result = isManagementView.value ? await api.authorizationCenter.userUsageSummary(params) : await api.myAuthorizationCenter.userUsageSummary(params)
    if (!requestGate.isCurrent(requestToken, currentUsageSignature())) return
    if (!requestGate.acceptRange(requestToken, currentUsageSignature(), result.range)) throw new Error('用户明细与汇总统计范围不一致')
    usageSummary.value = result
    summaryResolvedSignature.value = signature
  } catch (error) {
    if (requestGate.isCurrent(requestToken, currentUsageSignature())) {
      console.error(error)
      summaryError.value = extractApiErrorMessage(error, '加载用户消耗汇总失败')
    }
  } finally {
    if (requestGate.isCurrent(requestToken, currentUsageSignature())) summaryLoading.value = false
  }
}

function currentUsageSignature(): string {
  const range = selectedRangeParams()
  const user = authState.currentUser.value
  return buildAuthorizationUsageSignature({
    kind: 'user',
    scope: isManagementView.value ? 'admin' : 'self',
    authRevision: authState.revision.value,
    viewerId: user?.id,
    viewerRole: user?.role,
    ownerSystemAccountId: isManagementView.value ? selectedResourceOwnerSystemAccountId.value : user?.id,
    startDate: range.startDate,
    endDate: range.endDate,
    resourceType: filters.resourceType === 'all' ? undefined : filters.resourceType,
    resourceId: filters.resourceType === 'all' || resourceGroupDisabled.value ? undefined : filters.resourceId,
    teamId: filters.teamId,
    granteeSystemAccountId: filters.granteeSystemAccountId
  })
}

function reloadFromFirstPage(options: { forceOptions?: boolean } = {}) {
  resetPagination()
  if (!pageActive) return
  requestGate.beginBatch(currentUsageSignature())
  void loadUsageSummary()
  void loadData(options)
}

function refreshUsage() {
  requestGate.beginBatch(currentUsageSignature())
  void loadUsageSummary()
  void loadData()
}

function refreshMobileUsage() {
  resetPagination()
  refreshUsage()
}

function handleTeamChange() {
  resetTeamOptionsSearch()
  reloadFromFirstPage()
}

function handleUserChange() {
  resetGranteeUserOptionsSearch()
  reloadFromFirstPage()
}

function handleResourceChange() {
  resetResourceOptionsSearch()
  reloadFromFirstPage()
}

function handleResourceTypeChange() {
  resetResourceId()
  resetResourceOptionsSearch()
  reloadFromFirstPage({ forceOptions: true })
}

function handleResourceOwnerChange() {
  resetResourceId()
  resetResourceOwnerUserOptionsSearch()
  resetResourceOptionsSearch()
  reloadFromFirstPage({ forceOptions: true })
}

function resetFilters() {
  Object.assign(filters, defaultAuthorizationUserUsageFilters())
  resetTeamOptionsSearch()
  resetGranteeUserOptionsSearch()
  resetResourceOwnerUserOptionsSearch()
  resetResourceOptionsSearch()
  resetDateRange()
  pageStateCache.clear()
  reloadFromFirstPage({ forceOptions: true })
}

function defaultAuthorizationUserUsagePageState(): AuthorizationUserUsagePageState {
  return {
    dateRange: { explicit: false },
    filters: defaultAuthorizationUserUsageFilters(),
    pagination: { current: 1, pageSize: authorizationUsagePageSize }
  }
}

function sanitizeAuthorizationUserUsagePageState(value: unknown, fallback: AuthorizationUserUsagePageState): AuthorizationUserUsagePageState {
  const source = value && typeof value === 'object' ? value as Partial<AuthorizationUserUsagePageState> : {}
  const dateRange = source.dateRange && typeof source.dateRange === 'object'
    ? source.dateRange as Partial<AuthorizationUserUsagePageState['dateRange']>
    : {}
  return {
    dateRange: {
      explicit: dateRange.explicit === true,
      startDate: typeof dateRange.startDate === 'string' ? dateRange.startDate : undefined,
      endDate: typeof dateRange.endDate === 'string' ? dateRange.endDate : undefined
    },
    filters: { ...fallback.filters, ...(source.filters && typeof source.filters === 'object' ? source.filters : {}) },
    pagination: sanitizePaginationState(source.pagination, fallback.pagination)
  }
}

function snapshotPageState(): AuthorizationUserUsagePageState {
  const [startDate, endDate] = displayRange.value
  return {
    dateRange: {
      explicit: dateRangeExplicit.value,
      startDate: dateRangeExplicit.value ? startDate : undefined,
      endDate: dateRangeExplicit.value ? endDate : undefined
    },
    filters: { ...filters },
    pagination: { current: pagination.current, pageSize: pagination.pageSize }
  }
}

function shouldWritePageState(): boolean {
  return !hasAuthorizationUserUsageRouteFilters(route.query)
}

function applyRouteFilters() {
  if (!hasAuthorizationUserUsageRouteFilters(route.query)) return
  const routeFilters = authorizationUserUsageRouteFiltersFromQuery(route.query)
  Object.assign(filters, defaultAuthorizationUserUsageFilters())
  resetDateRange()
  filters.teamId = routeFilters.teamId
  filters.granteeSystemAccountId = routeFilters.granteeSystemAccountId
  if (isManagementView.value && routeFilters.resourceOwnerSystemAccountId) {
    filters.resourceOwnerSystemAccountId = routeFilters.resourceOwnerSystemAccountId
  }
  if (routeFilters.resourceType) {
    filters.resourceType = routeFilters.resourceType
    filters.resourceId = routeFilters.resourceId
  }
  if (isDateKey(routeFilters.startDate) || isDateKey(routeFilters.endDate)) {
    setExplicitDateRange({
      startDate: routeFilters.startDate,
      endDate: routeFilters.endDate
    })
  }
  resetTeamOptionsSearch()
  resetGranteeUserOptionsSearch()
  resetResourceOwnerUserOptionsSearch()
  resetResourceOptionsSearch()
  resolveRouteFilterSelections()
}

// 深链接进入（query 只带 ID）后按已选 ID 补拉已选项用于回显，不预载首页候选；
// 只在 applyRouteFilters 命中路由筛选时被调用，无 query 的常规进入不发请求。
function resolveRouteFilterSelections(): void {
  if (filters.teamId) void loadSelectedTeamOptions()
  if (filters.granteeSystemAccountId) void loadSelectedGranteeUserOptions()
  if (isManagementView.value && filters.resourceOwnerSystemAccountId !== allSystemAccountsValue) {
    void loadSelectedResourceOwnerUserOptions()
  }
  if (filters.resourceType !== 'all' && filters.resourceId && !resourceGroupDisabled.value) {
    void loadSelectedResourceOption()
  }
}

onMounted(() => {
  routeHadUsageFilters = hasAuthorizationUserUsageRouteFilters(route.query)
  applyRouteFilters()
  reloadFromFirstPage()
})

watch(() => route.fullPath, () => {
  if (!isAuthorizationUserUsageRoutePath(route.path)) return
  const hasRouteFilters = hasAuthorizationUserUsageRouteFilters(route.query)
  if (!hasRouteFilters) {
    if (!routeHadUsageFilters) return
    routeHadUsageFilters = false
    Object.assign(filters, defaultAuthorizationUserUsageFilters())
    resetDateRange()
    resetTeamOptionsSearch()
    resetGranteeUserOptionsSearch()
    resetResourceOwnerUserOptionsSearch()
    resetResourceOptionsSearch()
  } else {
    routeHadUsageFilters = true
    applyRouteFilters()
  }
  reloadFromFirstPage()
})

watch(snapshotPageState, () => {
  if (shouldWritePageState()) {
    pageStateCache.scheduleWrite(snapshotPageState)
  }
}, { deep: true })
watch(() => authState.revision.value, () => {
  requestEpoch.value += 1
  requestGate.deactivate()
  invalidatePendingLoads()
  invalidateTeamOptions()
  invalidateGranteeUserOptions()
  invalidateResourceOwnerUserOptions()
  invalidateResourceOptions()
  Object.assign(filters, defaultAuthorizationUserUsageFilters())
  teams.value = []
  granteeUsers.value = []
  resourceOwnerUsers.value = []
  resetTeamOptionsSearch()
  resetGranteeUserOptionsSearch()
  resetResourceOwnerUserOptionsSearch()
  resetResourceOptionsSearch()
  if (pageActive) requestGate.activate()
  overview.value = undefined
  usageSummary.value = undefined
  summaryLoading.value = false
  summaryError.value = ''
  rowsError.value = ''
  summaryResolvedSignature.value = ''
  rowsResolvedSignature.value = ''
  userRows.value = []
  resetPagination()
})
onDeactivated(() => {
  pageActive = false
  requestGate.deactivate()
  summaryLoading.value = false
})
onActivated(() => {
  pageActive = true
  requestGate.activate()
})
onBeforeUnmount(() => requestGate.deactivate())
</script>

<style scoped src="./authorization-usage.css"></style>

<style scoped>
.authorization-usage-user-cell {
  display: grid;
  gap: 3px;
  min-width: 0;
}

.authorization-usage-subtext {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.authorization-usage-error-alert {
  margin-bottom: 12px;
}

.authorization-usage-error-body {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.authorization-usage-error-text {
  min-width: 0;
}
</style>
