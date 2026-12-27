<template>
  <a-card class="page-card responsive-page-card ai-health-page-card">
    <ResponsiveListToolbar
      v-model:keyword="keyword"
      search-placeholder="搜索账户名"
      :show-filters="false"
      :show-reset="hasActiveFilters"
      :refresh-loading="loading"
      :mobile-action-count="1"
      @search="searchAccounts"
      @reset="resetFilters"
      @refresh="refreshData"
    >
      <template #inline-filters>
        <a-select v-model:value="rangeHours" class="ai-health-range-select" :options="rangeOptions" @change="searchAccounts" />
        <a-select v-model:value="capabilityDomainFilter" class="ai-health-domain-select" :options="capabilityDomainOptions" @change="changeCapabilityDomain" />
        <ModelFilterSelect
          v-if="canFilterModel"
          class="ai-health-model-select"
          aria-label="按对话模型筛选"
          placeholder="账户汇总 · 筛选模型"
          :value="selectedModel"
          :options="modelOptions"
          :models-truncated="modelsTruncated"
          :loading="loadingModels"
          :filter-option="false"
          @dropdown-visible-change="setModelsOpen"
          @search="searchModels"
          @change="changeModel"
        />
      </template>
      <template #actions>
        <span class="ai-health-scope">{{ isManagementView ? '全部账户' : '我的账户' }}</span>
        <div class="ai-health-legend" aria-label="状态图例">
          <span><i class="success" />可用</span>
          <span><i class="failure" />不可用</span>
          <span><i class="unknown" />无记录</span>
        </div>
      </template>
    </ResponsiveListToolbar>

    <div ref="contentRef" class="ai-health-content">
      <a-spin :spinning="loading">
        <div v-if="accounts.length" class="ai-health-list">
          <article v-for="account in accounts" :key="account.id" class="ai-health-account">
            <header class="ai-health-account-header">
              <div class="ai-health-account-title">
                <strong>{{ account.name }}</strong>
                <a-tag><ProviderIcon :provider-code="account.providerCode" :name="providerDisplayName(account.providerCode)" :size="14" /> {{ providerDisplayName(account.providerCode) }}</a-tag>
                <a-tag v-if="account.capabilityDomain" color="geekblue" title="账户能力域">{{ capabilityDomainLabel(account.capabilityDomain) }}</a-tag>
                <a-tag :color="accountStatusColor(account)">{{ accountStatusLabel(account) }}</a-tag>
                <a-tag v-if="probeDisabled(account)" color="default">手动</a-tag>
                <template v-if="selectedModel">
                  <a-tag v-if="account.availabilityStatus" :color="availabilityColors[account.availabilityStatus]">模型{{ modelHealthLabels[account.availabilityStatus] }}</a-tag>
                  <a-tag v-if="account.qualityIsolated" color="orange" title="此模型存在被质量隔离的检测目标">存在质量隔离</a-tag>
                </template>
                <a-tag v-else :color="healthStatusColor(account.latestStatus)">{{ healthStatusLabel(account.latestStatus) }}</a-tag>
                <a-popover
                  placement="bottomLeft"
                  :open="openMetaAccountId === account.id"
                  :trigger="['hover', 'click']"
                  @update:open="setMetaOpen(account.id, $event)"
                >
                  <template #content>
                    <div role="dialog" aria-label="账户检查信息">
                      <a-descriptions class="ai-health-meta-descriptions" size="small" :column="1">
                        <a-descriptions-item v-if="isManagementView && account.systemAccountName" label="所属用户">{{ account.systemAccountName }}</a-descriptions-item>
                        <a-descriptions-item v-if="selectedModel" label="模型"><span class="ai-health-model-name">{{ selectedModel }}</span></a-descriptions-item>
                        <a-descriptions-item v-if="account.lastHealthCheckAt" :label="selectedModel ? '最近模型验证' : probeDisabled(account) ? '最近独立检查（关闭前）' : '最近独立检查'">{{ formatDateTime(account.lastHealthCheckAt) }}</a-descriptions-item>
                        <a-descriptions-item v-if="account.lastHealthSuccessAt" :label="selectedModel ? '最近模型成功' : '最近健康成功信号'">{{ formatDateTime(account.lastHealthSuccessAt) }}</a-descriptions-item>
                        <a-descriptions-item v-if="!selectedModel && (probeDisabled(account) || account.nextHealthCheckAt)" :label="probeDisabled(account) ? '主动探测' : '下次独立检查'">{{ probeDisabled(account) ? '已关闭' : formatDateTime(account.nextHealthCheckAt) }}</a-descriptions-item>
                        <a-descriptions-item label="小时统计">
                          <span class="ai-health-meta-counts">
                            <span class="success-text">可用 {{ account.successHours }}</span>
                            <span class="failure-text">不可用 {{ account.failureHours }}</span>
                            <span class="unknown-text">无记录 {{ account.unknownHours }}</span>
                          </span>
                        </a-descriptions-item>
                      </a-descriptions>
                      <div v-if="selectedModel" class="ai-health-meta-notes">
                        <p>每格 1 小时，优先显示该模型最后一次验证结果。没有验证时，真实请求成功显示绿色，缺少记录显示灰色。灰色小时不计入可用率。</p>
                        <p>最近验证和成功时间仅统计所选时段。当前模型状态和质量隔离单独显示。</p>
                      </div>
                      <div v-else class="ai-health-meta-notes">
                        <p><strong>小时条带：</strong>每格 1 小时，绿色表示该小时有成功信号（模型独立检查成功、连通性检查成功，或该小时无健康检查结果但存在成功用量记录），红色表示健康检查失败，灰色表示既无健康检查结果也无成功用量记录；同一小时已有健康检查结果时以该小时最终健康检查结果为准，检查失败不被成功用量记录覆盖；成功用量记录按分钟聚合，当前小时聚合前可能短暂显示灰色；可用率只按可用 / 不可用小时计算。</p>
                        <p><strong>活跃度策略：</strong>正常启用账户按活跃度分档主动检查（基础间隔默认 1 小时；1–3 / 3–7 / 7–14 / 14–30 / 30–90 天依次为 2 / 4 / 8 / 12 / 24 小时且不低于基础间隔；超过 90 天停止主动检查），最近 1 小时有真实请求成功或连通性检查成功时跳过本轮检查。</p>
                        <p><strong>连通性检查：</strong>向量、重排、视频、音频、图像等非对话账户走连通性检查，同样适用活跃度策略，检查结果写入小时条带（成功绿色、失败红色）。</p>
                      </div>
                    </div>
                  </template>
                  <button
                    type="button"
                    class="ai-health-meta-button"
                    aria-label="查看账户检查信息"
                    aria-haspopup="dialog"
                    :aria-expanded="openMetaAccountId === account.id"
                  >
                    <ExclamationCircleOutlined />
                  </button>
                </a-popover>
              </div>
              <div class="ai-health-account-rate">
                <strong>{{ formatHealthRate(account.healthRate) }}</strong>
                <span>{{ selectedModel ? '模型可用率' : '可用率' }}</span>
              </div>
            </header>

            <AiHealthStatusBar class="ai-health-account-status" :account-name="account.name" :model="selectedModel" :hours="account.hours" @select="openHourDetail(account, $event)" />
          </article>
        </div>
        <a-empty v-else-if="!loading" class="page-empty-card" description="没有匹配的 AI 账户" />
      </a-spin>
    </div>

    <div v-if="pagination.current > 1 || hasMore" class="ai-health-pagination">
      <span>第 {{ pagination.current }} 页</span>
      <a-space>
        <a-button :disabled="loading || pagination.current <= 1" @click="changePage(pagination.current - 1)">上一页</a-button>
        <a-button :disabled="loading || !hasMore" @click="changePage(pagination.current + 1)">下一页</a-button>
      </a-space>
    </div>

    <a-drawer :open="detailOpen" title="检查详情" width="min(420px, 100vw)" @update:open="setDetailOpen">
      <a-alert v-if="detailError" class="ai-health-detail-error" type="error" show-icon :message="detailError" />
      <a-spin :spinning="detailLoading">
        <a-descriptions v-if="selectedDetail" bordered size="small" :column="1">
          <a-descriptions-item label="账户">{{ selectedDetail.accountName }}</a-descriptions-item>
          <a-descriptions-item v-if="selectedDetail.model" label="模型"><span class="ai-health-model-name">{{ selectedDetail.model }}</span></a-descriptions-item>
          <a-descriptions-item label="状态">
            <a-tag :color="healthStatusColor(selectedDetail.point.status)">{{ pointStatusLabel(selectedDetail.point.status) }}</a-tag>
          </a-descriptions-item>
          <a-descriptions-item label="统计小时">{{ formatHour(selectedDetail.point.statHour) }}</a-descriptions-item>
          <a-descriptions-item label="来源">{{ healthSourceLabel(selectedDetail.point.source, selectedDetail.model) }}</a-descriptions-item>
          <a-descriptions-item :label="detailTimeLabel(selectedDetail.point.source)">{{ formatDateTime(selectedDetail.point.lastObservedAt) }}</a-descriptions-item>
          <a-descriptions-item label="HTTP 状态">{{ selectedDetail.point.statusCode ?? '-' }}</a-descriptions-item>
          <a-descriptions-item label="错误码">{{ selectedDetail.point.errorCode || '-' }}</a-descriptions-item>
          <a-descriptions-item label="原因">{{ detailReason(selectedDetail.point) }}</a-descriptions-item>
        </a-descriptions>
      </a-spin>
    </a-drawer>
  </a-card>
</template>

<script setup lang="ts">
defineOptions({ name: 'AiHealthView' })

import { ExclamationCircleOutlined } from '@ant-design/icons-vue'
import { message } from '@/lib/antd'
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'

import { api } from '@/api/client'
import ModelFilterSelect from '@/components/ModelFilterSelect.vue'
import ProviderIcon from '@/components/ProviderIcon.vue'
import ResponsiveListToolbar from '@/components/ResponsiveListToolbar.vue'
import { authState } from '@/composables/useAuth'
import { useResponsivePagedList } from '@/composables/useResponsivePagedList'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { useStatsPageLifecycle } from '@/views/stats/useStatsPageLifecycle'
import { extractApiErrorMessage } from '@/shared/apiError'
import { formatDateTime } from '@/shared/formatters'
import { providerDisplayName } from '@/shared/providerDisplay'
import type { AiHealthAccountRow, AiHealthHourDetail, AiHealthHourPoint, AiHealthHourStatus } from '@/types/domain'
import { ACCOUNT_CAPABILITY_DOMAINS, ACCOUNT_CAPABILITY_DOMAIN_LABELS, type AccountCapabilityDomain } from '@/views/accounts/accountCapabilityDomains'
import { modelHealthLabels } from '@/views/accounts/accountModelHealth'
import AiHealthStatusBar from './AiHealthStatusBar.vue'
import { createAiHealthRequestCoordinator, isAiHealthCanceledRequest } from './aiHealthRequestCoordinator'
import { healthSourceLabel } from './aiHealthSource'
import { useAiHealthModelOptions } from './useAiHealthModelOptions'

// Keep the first viewport responsive by limiting the initial account batch.
const pageSize = 10
const keyword = ref('')
const rangeHours = ref(7 * 24)
// 能力域筛选（'all' = 全部 = 不下发 domain，默认与既有行为一致）。
const capabilityDomainFilter = ref<AccountCapabilityDomain | 'all'>('all')
const canFilterModel = computed(() => capabilityDomainFilter.value === 'all' || capabilityDomainFilter.value === 'chat')
const selectedModel = ref('')
const availabilityColors = { normal: 'green', partial: 'orange', isolated: 'red', unverified: 'default' }
const capabilityDomainOptions: Array<{ label: string; value: AccountCapabilityDomain | 'all' }> = [
  { label: '全部', value: 'all' },
  ...ACCOUNT_CAPABILITY_DOMAINS.map((domain) => ({ label: ACCOUNT_CAPABILITY_DOMAIN_LABELS[domain], value: domain }))
]
const contentRef = ref<HTMLElement>()
const selectedDetail = ref<{ accountId: string; accountName: string; model?: string; point: AiHealthHourDetail }>()
const detailOpen = ref(false)
const detailLoading = ref(false)
const detailError = ref('')
// 账户检查明细悬浮描述的当前账户（同屏只保留一个），用于 aria-expanded。
const openMetaAccountId = ref('')
const requestCoordinator = createAiHealthRequestCoordinator()
let initialVisibleLoadStarted = false
let initialVisibleLoadCompleted = false
let initialVisibleLoadGeneration = 0
let pageActive = true
const { isManagementView, scopedSystemAccountId } = useScopedMenuView()
const { options: modelOptions, loading: loadingModels, truncated: modelsTruncated, search: searchModels, setOpen: setModelsOpen } = useAiHealthModelOptions(
  (keyword, signal) => {
    const request = isManagementView.value ? api.stats.aiHealthModelOptions : api.myStats.aiHealthModelOptions
    return request({ keyword: keyword || undefined, systemAccountId: scopedSystemAccountId() }, { signal })
  },
  error => message.error(extractApiErrorMessage(error, '加载对话模型失败'))
)
const rangeOptions = [
  { label: '最近一天', value: 24 },
  { label: '最近 7 天', value: 7 * 24 },
  { label: '最近 14 天', value: 14 * 24 },
  { label: '最近 31 天', value: 31 * 24 }
]
const hasActiveFilters = computed(() => Boolean(keyword.value.trim() || selectedModel.value) || rangeHours.value !== 7 * 24 || capabilityDomainFilter.value !== 'all')

const { hasMore, items: accounts, loading, pagination, handleTableChange, invalidatePendingLoads, loadData, resetPagination } = useResponsivePagedList<AiHealthAccountRow>({
  pageSize,
  showTotal: (_total, _range, context) => context ? `当前页 ${context.currentPageCount} 个账户` : '',
  fetchPage: async (_options, page) => {
    const token = requestCoordinator.beginList()
    const request = isManagementView.value ? api.stats.aiHealth : api.myStats.aiHealth
    try {
      const result = await request({
        hours: rangeHours.value,
        keyword: keyword.value.trim() || undefined,
        model: selectedModel.value || undefined,
        page: page.current,
        pageSize: page.pageSize,
        systemAccountId: scopedSystemAccountId(),
        domain: capabilityDomainFilter.value === 'all' ? undefined : capabilityDomainFilter.value
      }, { signal: token.signal })
      if (!token.isCurrent()) return supersededPage(page.current, page.pageSize)
      statsPageLifecycle.markLoaded()
      return {
        ...result,
        total: knownPageLowerBound(result.page, result.pageSize, result.items.length, result.hasMore)
      }
    } catch (error) {
      if (isAiHealthCanceledRequest(error) || !token.isCurrent()) {
        return supersededPage(page.current, page.pageSize)
      }
      throw error
    }
  },
  onError: (error, options) => {
    if (options.quiet === true) return
    message.error(extractApiErrorMessage(error, '加载 AI 健康监控失败'))
  },
  requestSignature: () => ({
    scope: isManagementView.value ? 'admin' : 'self',
    systemAccountId: scopedSystemAccountId(),
    hours: rangeHours.value,
    keyword: keyword.value.trim(),
    model: selectedModel.value,
    domain: capabilityDomainFilter.value
  })
})

function searchAccounts(): void {
  closeDetail()
  openMetaAccountId.value = ''
  // 切换口径时不能把旧账户汇总或其他模型的小时条带显示在新筛选下。
  accounts.value = []
  scrollContentToTop()
  resetPagination()
  hasMore.value = false
  void loadData()
}

function resetFilters(): void {
  keyword.value = ''
  rangeHours.value = 7 * 24
  capabilityDomainFilter.value = 'all'
  changeModel('')
}

function changeModel(model: string): void {
  selectedModel.value = model
  setModelsOpen(false)
  searchAccounts()
}

function changeCapabilityDomain(): void {
  changeModel(canFilterModel.value ? selectedModel.value : '')
}

function changePage(page: number): void {
  closeDetail()
  scrollContentToTop()
  handleTableChange({ current: page, pageSize: pagination.pageSize })
}

function scrollContentToTop(): void {
  contentRef.value?.scrollTo({ top: 0 })
}

function refreshData(): void {
  closeDetail()
  if (pageActive && document.visibilityState === 'visible') void loadData()
}

// 能力域标签与筛选器同源：默认「全部」筛选下仍可直接区分账户类型。
function capabilityDomainLabel(domain?: AccountCapabilityDomain): string {
  return domain ? ACCOUNT_CAPABILITY_DOMAIN_LABELS[domain] : ''
}

function setMetaOpen(accountId: string, open: boolean): void {
  if (open) {
    openMetaAccountId.value = accountId
  } else if (openMetaAccountId.value === accountId) {
    openMetaAccountId.value = ''
  }
}

function healthStatusLabel(status: AiHealthHourStatus): string {
  if (status === 'success') return '最近可用'
  if (status === 'failure') return '最近不可用'
  return '暂无记录'
}

function pointStatusLabel(status: AiHealthHourStatus): string {
  if (status === 'success') return '可用'
  if (status === 'failure') return '不可用'
  return '无记录'
}

function detailTimeLabel(source?: AiHealthHourDetail['source']): string {
  return source === 'usage_success' ? '最近使用时间' : '检查时间'
}

function healthStatusColor(status: AiHealthHourStatus): string {
  if (status === 'success') return 'green'
  if (status === 'failure') return 'red'
  return 'default'
}

// 后台自动探测总开关（总开关设计 §9 健康页）：缺省（旧数据未返回）按开启处理。
function probeDisabled(account: AiHealthAccountRow): boolean {
  return account.backgroundProbeEnabled === false
}

function accountStatusLabel(account: AiHealthAccountRow): string {
  const status = account.status
  // 手动模式二态健康状态（总开关设计 §4/§9）：只显示正常/异常/停用。
  if (probeDisabled(account)) {
    if (status === 'active') return '正常'
    if (status === 'disabled') return '已停用'
    return '异常'
  }
  if (status === 'active') return '已启用'
  if (status === 'pending_test') return '待检查'
  if (status === 'disabled') return '已停用'
  if (status === 'error') return '异常'
  if (status === 'rate_limited') return '限流中'
  if (status === 'quality_isolated') return '质量隔离'
  return '临时不可用'
}

function accountStatusColor(account: AiHealthAccountRow): string {
  const status = account.status
  if (probeDisabled(account)) {
    if (status === 'active') return 'green'
    if (status === 'disabled') return 'default'
    return 'red'
  }
  if (status === 'active') return 'green'
  if (status === 'pending_test') return 'blue'
  if (status === 'disabled') return 'default'
  if (status === 'rate_limited') return 'orange'
  return 'red'
}

function formatHealthRate(value?: number): string {
  return typeof value === 'number' ? `${value.toFixed(value % 1 === 0 ? 0 : 1)}%` : '--'
}

function formatHour(value?: string): string {
  return value ? value.replace('T', ' ') : '-'
}

async function openHourDetail(account: AiHealthAccountRow, point: AiHealthHourPoint): Promise<void> {
  requestCoordinator.cancelDetail()
  detailOpen.value = true
  detailLoading.value = false
  detailError.value = ''
  const model = selectedModel.value || undefined
  selectedDetail.value = { accountId: account.id, accountName: account.name, model, point }
  if (point.status === 'unknown') return

  const token = requestCoordinator.beginDetail()
  detailLoading.value = true
  try {
    const request = isManagementView.value ? api.stats.aiHealthHourDetail : api.myStats.aiHealthHourDetail
    const detail = await request({
      accountId: account.id,
      statHour: point.statHour,
      model,
      systemAccountId: scopedSystemAccountId()
    }, { signal: token.signal })
    if (!token.isCurrent() || !selectedDetailMatches(account.id, point.statHour)) return
    selectedDetail.value = { accountId: account.id, accountName: account.name, model, point: detail }
  } catch (error) {
    if (isAiHealthCanceledRequest(error) || !token.isCurrent() || !selectedDetailMatches(account.id, point.statHour)) return
    detailError.value = extractApiErrorMessage(error, '加载检查详情失败')
  } finally {
    if (token.isCurrent() && selectedDetailMatches(account.id, point.statHour)) detailLoading.value = false
  }
}

function setDetailOpen(open: boolean): void {
  if (open) detailOpen.value = true
  else closeDetail()
}

function closeDetail(): void {
  requestCoordinator.cancelDetail()
  detailOpen.value = false
  detailLoading.value = false
  detailError.value = ''
  selectedDetail.value = undefined
}

function selectedDetailMatches(accountId: string, statHour: string): boolean {
  return detailOpen.value
    && selectedDetail.value?.accountId === accountId
    && selectedDetail.value.model === (selectedModel.value || undefined)
    && selectedDetail.value.point.statHour === statHour
}

function detailReason(point: AiHealthHourDetail): string {
  if (point.status === 'unknown' && selectedDetail.value?.model) return '该模型在此小时没有验证结果或成功请求'
  if (point.status === 'unknown') return '该小时既没有健康检查记录，也没有成功用量记录'
  if (point.status === 'success') return '-'
  return point.errorMessage || point.errorCode || '检查未成功，未返回具体原因'
}

function supersededPage(page: number, currentPageSize: number) {
  return { items: [], total: 0, hasMore: false, page, pageSize: currentPageSize, superseded: true }
}

function knownPageLowerBound(page: number, currentPageSize: number, itemCount: number, pageHasMore: boolean): number {
  return (page - 1) * currentPageSize + itemCount + (pageHasMore ? 1 : 0)
}

function handleVisibilityChange(): void {
  if (document.visibilityState === 'hidden') {
    invalidateInitialVisibleLoad()
    requestCoordinator.cancelList()
    requestCoordinator.cancelDetail()
    invalidatePendingLoads()
    return
  }
  loadInitialVisiblePage()
}

function loadInitialVisiblePage(): void {
  if (
    initialVisibleLoadStarted
    || initialVisibleLoadCompleted
    || accounts.value.length > 0
    || !pageActive
    || document.visibilityState !== 'visible'
  ) return
  initialVisibleLoadStarted = true
  const generation = initialVisibleLoadGeneration
  void loadData().then((loaded) => {
    if (generation !== initialVisibleLoadGeneration) return
    initialVisibleLoadStarted = false
    if (loaded && pageActive && document.visibilityState === 'visible') initialVisibleLoadCompleted = true
  }).catch(() => {
    if (generation === initialVisibleLoadGeneration) initialVisibleLoadStarted = false
  })
}

function invalidateInitialVisibleLoad(): void {
  if (loading.value && !accounts.value.length) initialVisibleLoadCompleted = false
  setModelsOpen(false)
  initialVisibleLoadGeneration += 1
  initialVisibleLoadStarted = false
}

onMounted(() => {
  pageActive = true
  document.addEventListener('visibilitychange', handleVisibilityChange)
  loadInitialVisiblePage()
})

onDeactivated(() => {
  pageActive = false
  invalidateInitialVisibleLoad()
  requestCoordinator.cancelList()
  requestCoordinator.cancelDetail()
  invalidatePendingLoads()
  // invalidatePendingLoads 只作废请求代次，不复位列表 loading；保活页失活后
  // 若停在 loading，返回时会被 canRefresh 永久挡住。
  loading.value = false
})

onActivated(() => {
  pageActive = true
  loadInitialVisiblePage()
})
const statsPageLifecycle = useStatsPageLifecycle({
  // 无数据时也允许激活重试：首次加载失败/被切页作废后不应永久停在空态。
  canRefresh: () => !loading.value,
  refresh: () => loadData({ quiet: true }),
  onLeaveWorkspace: () => {
    openMetaAccountId.value = ''
    closeDetail()
  }
})

watch(() => authState.revision.value, () => {
  invalidateInitialVisibleLoad()
  selectedModel.value = ''
  openMetaAccountId.value = ''
  requestCoordinator.cancelList()
  invalidatePendingLoads()
  closeDetail()
  accounts.value = []
  pagination.current = 1
  pagination.total = 0
  hasMore.value = false
})

onBeforeUnmount(() => {
  pageActive = false
  setModelsOpen(false)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  requestCoordinator.dispose()
  invalidatePendingLoads()
})
</script>

<style scoped>
.ai-health-range-select { width: 148px; }
.ai-health-scope { color: var(--juhe-muted); font-size: 12px; }
.ai-health-domain-select { width: 110px; }
.ai-health-model-select { width: 210px; min-width: 0; }
.ai-health-model-name { overflow-wrap: anywhere; }
.ai-health-legend { display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: 14px; color: var(--juhe-muted); font-size: 13px; white-space: nowrap; }
.ai-health-legend span { display: inline-flex; align-items: center; gap: 6px; }
.ai-health-legend i { width: 7px; height: 18px; border-radius: 2px; }
.ai-health-legend .success { background: var(--juhe-ok); }
.ai-health-legend .failure { background: var(--juhe-danger); }
.ai-health-legend .unknown { background: var(--juhe-faint); }
.ai-health-content { min-height: 0; flex: 1 1 auto; overflow-y: auto; overscroll-behavior: contain; padding-right: 4px; scrollbar-gutter: stable; display: flex; position: relative; flex-direction: column; }
.ai-health-content :deep(.ant-spin-nested-loading), .ai-health-content :deep(.ant-spin-container) { display: flex; flex: 1 1 auto; min-height: 0; flex-direction: column; }
.ai-health-list { display: grid; gap: 12px; }
.ai-health-account { min-width: 0; padding: 16px; border: 1px solid var(--juhe-border); border-radius: 8px; background: var(--juhe-surface); }
.ai-health-account-header { display: flex; align-items: flex-start; justify-content: space-between; gap: 18px; }
.ai-health-account-title { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; min-width: 0; }
.ai-health-account-title strong { max-width: min(480px, 55vw); overflow: hidden; color: var(--juhe-fg); font-size: 16px; text-overflow: ellipsis; white-space: nowrap; }
.ai-health-account-rate { display: grid; flex: 0 0 auto; justify-items: end; }
.ai-health-account-rate strong { color: var(--juhe-fg); font-size: 20px; line-height: 1.1; }
.ai-health-account-rate span { margin-top: 3px; color: var(--juhe-faint); font-size: 12px; }
.ai-health-account-status { margin-top: 10px; }
.ai-health-meta-button { display: inline-flex; align-items: center; justify-content: center; width: 28px; height: 28px; padding: 0; color: var(--juhe-faint); font-size: 15px; background: none; border: 0; border-radius: 4px; cursor: pointer; }
.ai-health-meta-button:hover { color: var(--juhe-fg); }
.ai-health-meta-descriptions { width: 320px; max-width: calc(100vw - 32px); }
.ai-health-meta-notes { width: 320px; max-width: calc(100vw - 32px); margin-top: 8px; padding-top: 8px; color: var(--juhe-muted); font-size: 12px; line-height: 1.55; border-top: 1px solid var(--juhe-border); }
.ai-health-meta-notes p { margin: 0; }
.ai-health-meta-notes p + p { margin-top: 6px; }
.ai-health-meta-notes strong { color: var(--juhe-fg); font-weight: 600; }
.ai-health-meta-counts { display: inline-flex; flex-wrap: wrap; gap: 4px 12px; }
.success-text { color: var(--juhe-ok); }
.failure-text { color: var(--juhe-danger); }
.unknown-text { color: var(--juhe-faint); }
.ai-health-detail-error { margin-bottom: 12px; }
.ai-health-pagination { display: flex; align-items: center; justify-content: space-between; flex: 0 0 auto; gap: 16px; margin-top: 14px; padding-top: 14px; color: var(--juhe-muted); border-top: 1px solid var(--juhe-border); }

@media (pointer: coarse) {
  .ai-health-meta-button { width: 44px; height: 44px; }
}

@media (max-width: 900px) {
  .ai-health-page-card :deep(.responsive-list-toolbar-main) { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .ai-health-page-card :deep(.responsive-list-search), .ai-health-model-select { grid-column: 1 / -1; }
  .ai-health-range-select, .ai-health-domain-select, .ai-health-model-select { width: 100%; }
}

@media (max-width: 720px) {
  .ai-health-account { padding: 13px; }
  .ai-health-account-header { display: block; }
  .ai-health-account-title strong { width: 100%; max-width: 100%; }
  .ai-health-account-rate { display: flex; align-items: baseline; justify-content: flex-start; gap: 8px; margin-top: 10px; }
  .ai-health-account-rate span { margin-top: 0; }
  .ai-health-pagination { align-items: flex-start; flex-direction: column; }
}
</style>
