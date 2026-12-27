<template>
  <div class="model-checks-page">
    <ModelCheckRunPanel
      :account-select-disabled="accountSelectDisabled"
      :account-select-placeholder="accountSelectPlaceholder"
      :is-management-view="isManagementView"
      :model="runModelSelectValue"
      :model-options="runModelOptions"
      :model-options-loading="runModelSelectLoading"
      :options-loading="optionsLoading"
      :quality-scope-locked="qualityScopeLocked"
      :quality-policy="qualityPolicy"
      :quality-policy-loading="qualityPolicyLoading"
      :quality-policy-saving="qualityPolicySaving"
      :selected-target-account="selectedTargetAccount"
      :submitting="submitting"
      :system-account-filter="systemAccountFilter"
      :system-account-filter-selection="systemAccountFilterSelection"
      :system-account-options-loading="systemAccountOptionsLoading"
      :system-accounts="systemAccounts"
      :target-id="selectValueOrUndefined(form.targetId)"
      :target-options="targetOptions"
      :target-options-loading="targetOptionsLoading"
      :terminal-lines="terminalLines"
      :terminal-status-color="terminalStatusColor"
      :terminal-status-text="terminalStatusText"
      :terminal-visible="terminalVisible"
      :terminal-waiting-text="terminalWaitingText"
      @model-dropdown-visible-change="handleRunModelOptionsDropdown"
      @question-bank-open="openQuestionBank"
      @refresh="loadOptions"
      @quality-policy-open="loadQualityPolicy"
      @reset="resetRunForm"
      @stop="stopCurrentModelCheck()"
      @submit="submitRun"
      @schedules-open="openSchedules"
      @system-account-change="handleSystemAccountFilterChange"
      @system-account-dropdown-visible-change="handleSystemAccountOptionsDropdown"
      @system-account-search="handleSystemAccountOptionsSearch"
      @target-change="handleTargetChange"
      @target-dropdown-visible-change="handleTargetDropdownVisibleChange"
      @target-search="handleTargetSearch"
      @target-value-update="handleTargetValueUpdate"
      @update:model="handleModelUpdate"
      @update:selected-target-account="selectedTargetAccount = $event"
      @update:system-account-filter="systemAccountFilter = $event || allSystemAccountsValue"
      @update:system-account-filter-selection="systemAccountFilterSelection = $event"
    />

    <ModelCheckRunHistoryList
      :filters="filters"
      :history-target-options="historyTargetOptions"
      :history-target-options-loading="historyTargetOptionsLoading"
      :is-management-view="isManagementView"
      :loading="runsLoading"
      :mobile-has-more="runsMobileHasMore"
      :mobile-loading-more="runsMobileLoadingMore"
      :model-options="historyModelOptions"
      :runs="runs"
      :selected-history-target-account="selectedHistoryTargetAccount"
      :submitting="submitting"
      :system-account-filter="systemAccountFilter"
      :system-account-filter-selection="systemAccountFilterSelection"
      :system-account-options-loading="systemAccountOptionsLoading"
      :system-accounts="systemAccounts"
      :table-pagination="runsTablePagination"
      :target-display-name="targetDisplayName"
      @history-target-dropdown-visible-change="handleHistoryTargetDropdownVisibleChange"
      @history-target-search="handleHistoryTargetSearch"
      @mobile-load-more="loadMoreMobileRuns"
      @mobile-refresh="refreshMobileRuns"
      @reload="reloadRuns"
      @system-account-change="handleSystemAccountFilterChange"
      @system-account-dropdown-visible-change="handleSystemAccountOptionsDropdown"
      @system-account-search="handleSystemAccountOptionsSearch"
      @table-change="handleRunsTableChange"
      @update:level="filters.level = $event"
      @update:model="filters.model = $event"
      @update:selected-history-target-account="selectedHistoryTargetAccount = $event"
      @update:status="filters.status = $event"
      @update:trigger-kind="filters.triggerKind = $event"
      @update:system-account-filter="systemAccountFilter = $event || allSystemAccountsValue"
      @update:system-account-filter-selection="systemAccountFilterSelection = $event"
      @update:target-id="filters.targetId = $event"
      @view-detail="loadRunDetail"
    />

    <ModelCheckRunDetailDrawer
      v-model:open="detailOpen"
      :description-columns="detailDescriptionColumns"
      :loading="detailLoading"
      :run="currentRun"
      :target-display-name="targetDisplayName"
    />

    <ModelQualitySchedulesModal
      v-model:open="schedulesOpen"
      :account-options="scheduleAccountOptions"
      :account-options-loading="scheduleAccountOptionsLoading"
      :outcomes="scheduleOutcomes"
      :is-management-view="isManagementView"
      :loading="schedulesLoading"
      :page="schedulesPage"
      :page-size="schedulesPageSize"
      :reset-token="scheduleFormResetToken"
      :saving="scheduleSaving"
      :schedules="schedules"
      :total="schedulesTotal"
      @account-change="handleScheduleAccountChange"
      @account-dropdown-visible-change="handleScheduleAccountOptionsDropdown"
      @account-search="handleScheduleAccountSearch"
      @model-dropdown-visible-change="handleScheduleModelOptionsDropdown"
      @delete="deleteSchedule"
      @page-change="handleSchedulePageChange"
      @run-now="runScheduleNow"
      @run-now-batch="runSchedulesNowBatch"
      @save="saveSchedule"
      @create="createSchedules"
    />

    <QuestionBankModal v-model:open="questionBankOpen" :is-management-view="isManagementView" :model-check-scope-params="modelCheckScopeParams" :external-test-target="questionBankExternalTarget" />
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from 'vue'
import axios from 'axios'
import { message } from '@/lib/antd'

import { usePageStateCache } from '@/composables/usePageStateCache'
import { useResponsivePagedList } from '@/composables/useResponsivePagedList'
import { useRemoteSystemAccountOptions } from '@/composables/useRemoteSystemAccountOptions'
import { useScopedModelCheckAccountOptionsApi, useScopedModelChecksApi } from '@/composables/useScopedDomainApi'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { authState } from '@/composables/useAuth'
import {
  accountLabelForId,
  rememberAccountLabel,
  type AccountSelection
} from '@/shared/accountLabelCache'
import { extractApiErrorMessage } from '@/shared/apiError'
import { formatNumber } from '@/shared/formatters'
import { sanitizePaginationState, stringOrFallback, type PagePaginationState } from '@/shared/pageStateSanitizers'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import type {
  ModelCheckLevel,
  ModelCheckModel,
  ModelCheckOptions,
  ModelCheckProgressEvent,
  ModelCheckQuizSkipReason,
  ModelCheckRunDetail,
  ModelCheckRunPayload,
  ModelCheckRunListItem,
  ModelCheckRunSummary,
  ModelCheckStatus,
  ModelCheckTriggerKind,
  ModelQualityPolicy,
  ModelQualityPolicyUpdateInput,
  ModelQualitySchedule,
  ModelQualityScheduleMutationInput,
  ModelQualitySchedulePatchInput,
  ModelQualityScheduleRunNowBatchItem,
  ModelQualityScheduleRunNowBatchItemResult
} from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import {
  auxiliaryDeductionDetailText,
  checkStatusText,
  compositeScoreText,
  formatModelCheckDuration as formatDuration,
  isCompositeScoreRunDetail,
  levelText,
  modelCheckAuxiliaryScore,
  modelCheckCheckHasScore,
  modelCheckQuizJudgedCount,
  modelCheckQuizPassedCount,
  modelCheckQuizState,
  quizSkipLabel,
  quizUnconfigured,
  modelCheckQuizPenalizedUnjudgedCount,
  modelCheckQuizSummary,
  modelCheckQuizUnjudgedCount,
  modelCheckRunScoreMeta,
  progressItemTitle,
  runConclusionMessage,
  runModelCheckUnverified,
  runStoppingTerminalType,
  statusText,
  terminalLevelForCheckStatus,
  translateProbeMessage,
  visibleModelCheckChecks
} from './modelCheckFormatters'
import { modelCheckRunScoreAvailable, modelCheckRunScoreText } from './modelCheckDisplay'
import { modelCheckFallbackOptions, modelCheckPageSize } from './modelCheckPageConfig'
import {
  canUseModelCheckModelForAccount,
  modelCheckRunModelOptions
} from './modelCheckProviderCapabilities'
import {
  appendModelCheckTerminalLine,
  ModelCheckSessionBusyError,
  modelCheckRunSession,
  reconcileModelCheckRunSessionWithActiveRun,
  startModelCheckRunSession,
  stopModelCheckRunSession
} from './modelCheckRunSession'
import type { ModelCheckTerminalLine } from './ModelCheckTerminal.vue'
import ModelCheckRunPanel, { type ModelCheckSubmitOptions } from './ModelCheckRunPanel.vue'
import ModelCheckRunHistoryList from './ModelCheckRunHistoryList.vue'
import ModelCheckRunDetailDrawer from './ModelCheckRunDetailDrawer.vue'
import ModelQualitySchedulesModal from './ModelQualitySchedulesModal.vue'
import {
  createScheduleTargets,
  loadAccountSchedules,
  reconcileSchedulePage,
  schedulePageAfterDelete,
  type ScheduleAccountOption,
  type ScheduleCreationOutcome
} from './qualityScheduleTargets'
import QuestionBankModal from './QuestionBankModal.vue'
import { useModelCheckAccountOptions } from './useModelCheckAccountOptions'
import { createModelCheckDemandRequestCoordinator } from './modelCheckDemandRequestCoordinator'

interface ModelChecksPageState {
  filters: {
    targetId?: string
    model?: ModelCheckModel
    level?: ModelCheckLevel
    status?: ModelCheckStatus
    triggerKind?: ModelCheckTriggerKind
  }
  historyTargetAccount?: AccountSelection
  pagination: PagePaginationState
  systemAccountFilter: string
  systemAccountFilterSelection?: PrincipalSelection
}

let cachedModelCheckOptions: ModelCheckOptions | undefined

const { isManagementView, scopedSystemAccountId } = useScopedMenuView()
const modelChecksApi = useScopedModelChecksApi(isManagementView)
const accountsApi = useScopedModelCheckAccountOptionsApi(isManagementView)
const pageStateCache = usePageStateCache<ModelChecksPageState>(undefined, defaultModelChecksPageState, {
  sanitize: sanitizeModelChecksPageState,
  version: 1
})
const initialPageState = pageStateCache.read()
const systemAccountFilter = ref<string>(initialPageState.systemAccountFilter)
const systemAccountFilterSelection = ref<PrincipalSelection | undefined>(initialPageState.systemAccountFilterSelection)
const {
  handleDropdown: handleSystemAccountOptionsDropdown,
  handleSearch: handleSystemAccountOptionsSearch,
  loading: systemAccountOptionsLoading,
  resetSearch: resetSystemAccountOptionsSearch,
  systemAccounts
} = useRemoteSystemAccountOptions({
  enabled: () => isManagementView.value,
  onMissingSelectedIds: (ids) => {
    if (!systemAccountFilter.value || !ids.includes(systemAccountFilter.value)) return
    systemAccountFilter.value = allSystemAccountsValue
    systemAccountFilterSelection.value = undefined
    resetModelCheckScopedState()
    void loadOptions()
    void reloadRuns()
  },
  selectedIds: () => [systemAccountFilter.value]
})
const optionsLoading = ref(false)
const qualityPolicyLoading = ref(false)
const qualityPolicySaving = ref(false)
let qualityPolicyRequestId = 0
const questionBankOpen = ref(false)
const schedulesOpen = ref(false)
const schedulesLoading = ref(false)
const scheduleSaving = ref(false)
const scheduleOutcomes = ref<ScheduleCreationOutcome[]>([])
const scheduleFormResetToken = ref(0)
const scheduleAccountOptionsSearchLoading = ref(false)
const scheduleAccountModelOptionsLoading = ref(false)
const scheduleAccountOptionsLoading = computed(() => scheduleAccountOptionsSearchLoading.value || scheduleAccountModelOptionsLoading.value)
const schedules = ref<ModelQualitySchedule[]>([])
const schedulesTotal = ref(0)
const schedulesPage = ref(1)
const schedulesPageSize = 10
const scheduleAccountOptions = ref<ScheduleAccountOption[]>([])
let scheduleAccountOptionsRequestId = 0
let scheduleAccountSearchTimer: ReturnType<typeof setTimeout> | undefined
let scheduleAccountOptionsAbortController: AbortController | undefined
let scheduleAccountOptionsLoadingKeyword: string | undefined
let scheduleAccountOptionsLoadedKeyword: string | undefined
let scheduleAccountModelOptionsLoadingKey: string | undefined
let scheduleAccountOptionsGeneration = 0
let schedulesRequestId = 0
let scheduleRunNowRequestId = 0
let pageActive = true
const scheduleAccountModelRequestCoordinator = createModelCheckDemandRequestCoordinator()
const scheduleAccountModelOptionsLoadedIds = new Set<string>()
const scheduleAccountModelOptionsById = new Map<string, ScheduleAccountOption>()
const qualityPolicy = ref<ModelQualityPolicy>(defaultQualityPolicy())
const submitting = computed(() => modelCheckRunSession.submitting)
const detailLoading = ref(false)
const detailOpen = ref(false)
let runDetailRequestId = 0
const terminalVisible = computed(() => modelCheckRunSession.terminalVisible)
const terminalLines = computed(() => modelCheckRunSession.terminalLines)
const options = ref<ModelCheckOptions>(modelCheckFallbackOptions)
const currentRun = ref<ModelCheckRunDetail>()
// run_completed 事件与 submitRun 返回的详情是同一终点的两条通知；只保留
// 事件那条作为终端结论行，避免完成时终端出现两行近似的“检测结束”。
let progressRunCompletedSeen = false
const form = reactive<ModelCheckRunPayload>({
  targetType: 'account',
  targetId: '',
  model: ''
})
const filters = reactive<{
  targetId?: string
  model?: ModelCheckModel
  level?: ModelCheckLevel
  status?: ModelCheckStatus
  triggerKind?: ModelCheckTriggerKind
}>({ ...initialPageState.filters })
const {
  items: runs,
  loading: runsLoading,
  mobileHasMore: runsMobileHasMore,
  mobileLoadingMore: runsMobileLoadingMore,
  pagination: runsPagination,
  tablePagination: runsTablePagination,
  handleTableChange: handleRunsTableChange,
  loadData: loadRuns,
  loadMoreMobile: loadMoreMobileRuns,
  refreshMobile: refreshMobileRuns,
  resetPagination: resetRunsPagination
} = useResponsivePagedList<ModelCheckRunListItem>({
  pageSize: modelCheckPageSize,
  initialPagination: initialPageState.pagination,
  showTotal: (total, range, context) => context?.hasMore
    ? `已加载到第 ${formatNumber(range?.[1] ?? Math.max(0, total - 1))} 条检测记录，还有更多`
    : `共 ${formatNumber(total)} 条检测记录`,
  fetchPage: (_options, pageState) => {
    return modelChecksApi.list(modelCheckRunListParams(pageState)).then((page) => {
      rememberRunAccountLabels(page.items)
      return page
    })
  },
  requestSignature: (_options, pageState) => modelCheckRunListParams(pageState),
  onError: (error) => {
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载模型检测历史失败'))
  }
})

const selectedManagementSystemAccountId = computed(() => isManagementView.value
  ? scopedSystemAccountId(systemAccountFilter.value || allSystemAccountsValue)
  : undefined)
const modelCheckScopeParams = computed(() => {
  const systemAccountId = selectedManagementSystemAccountId.value
  return isManagementView.value && systemAccountId ? { systemAccountId } : undefined
})
const qualityScopeLocked = computed(() => isManagementView.value && !selectedManagementSystemAccountId.value)

function modelCheckRunListParams(pageState: { current: number; pageSize: number }) {
  return {
    ...modelCheckScopeParams.value,
    page: pageState.current,
    pageSize: pageState.pageSize,
    targetType: 'account' as const,
    targetId: filters.targetId?.trim() || undefined,
    model: filters.model,
    level: filters.level,
    status: filters.status,
    triggerKind: filters.triggerKind
  }
}
const accountSelectDisabled = computed(() => submitting.value)
const accountSelectPlaceholder = computed(() => '输入账户名称搜索')
const {
  accountCachedModels,
  historyTargetOptions,
  historyTargetOptionsLoading,
  selectedHistoryTargetAccount,
  selectedTargetAccount,
  selectedTargetAccountProfile,
  targetOptions,
  targetOptionsLoading,
  targetModelOptionsLoading,
  handleHistoryTargetDropdownVisibleChange,
  handleHistoryTargetSearch,
  handleTargetDropdownVisibleChange,
  handleTargetSearch,
  handleTargetValueUpdate,
  loadTargetModelOptions,
  resetAccountOptionsState,
  resetRunAccountSelection,
  selectValueOrUndefined,
  targetOptionText
} = useModelCheckAccountOptions({
  accountsApi,
  form,
  modelCheckScopeParams,
  knownTargetName,
  identityKey: computed(() => JSON.stringify([
    isManagementView.value ? 'management' : 'self',
    authState.currentUser.value?.id ?? '',
    authState.currentUser.value?.role ?? '',
    authState.revision.value,
    modelCheckScopeParams.value?.systemAccountId ?? ''
  ]))
})
selectedHistoryTargetAccount.value = initialPageState.historyTargetAccount
// 历史模型筛选不使用任何目录全集（目录已退役）：选项由已加载历史记录的模型
// 与已定点补拉的账户缓存模型派生；当前筛选值始终保留在选项中，避免筛选中看不到当前值。
const historyModelOptions = computed(() => {
  const models = new Set<string>()
  const current = filters.model?.trim()
  if (current) models.add(current)
  for (const run of runs.value) {
    const model = run.model?.trim()
    if (model) models.add(model)
  }
  for (const model of accountCachedModels.value) models.add(model)
  return [...models].sort().map((model) => ({ label: model, value: model }))
})
// 发起检测的模型候选只来自当前账户定点补拉的 modelCheckModels：未选账户时
// 不回退全局目录（下拉禁用、选项为空），已选账户但候选尚未按需加载时保持
// 空候选 + 加载提示（打开下拉触发补拉）。
const runModelOptions = computed(() => {
  const accountProfile = selectedTargetAccountProfile.value
  if (!accountProfile || accountProfile.modelCheckModels === undefined) return []
  return modelCheckRunModelOptions(accountProfile)
})
const runTargetSelected = computed(() => Boolean(form.targetId.trim()))
const runModelSelectLoading = computed(() => runTargetSelected.value
  && (targetModelOptionsLoading.value || selectedTargetAccountProfile.value?.modelCheckModels === undefined))
// 展示值收敛：form.model 不在当前账户候选内（未选账户/能力未加载/残留旧模型）时
// 不回显，让占位文案说明状态，避免诱导提交目录外模型。
const runModelSelectValue = computed<ModelCheckModel | undefined>(() => {
  const currentModel = form.model?.trim()
  if (currentModel && runModelOptions.value.some((item) => item.value === currentModel)) return form.model
  return undefined
})
const viewportWidth = ref(window.innerWidth)
const detailDescriptionColumns = computed(() => (viewportWidth.value < 900 ? 1 : 2))
const terminalStatusText = computed(() => submitting.value ? modelCheckRunSession.detached ? '后台运行' : '运行中' : terminalLines.value.length ? '最近一次' : '待开始')
const terminalStatusColor = computed(() => submitting.value ? 'blue' : terminalLines.value.length ? 'green' : 'default')
const terminalWaitingText = computed(() => modelCheckRunSession.detached ? '后端检测继续运行，旧进度流不会回放' : '等待下一个检测事件')

async function loadOptions(force = false) {
  if (!force && cachedModelCheckOptions) {
    options.value = cachedModelCheckOptions
    // 无目录契约：/options 当前为空契约（r6 单档检测），表单模型保持为空，
    // 由目标账户定点补拉候选后按账户收敛。
    ensureRunModelMatchesTarget()
    return
  }
  optionsLoading.value = true
  try {
    const nextOptions = await modelChecksApi.options(modelCheckScopeParams.value)
    cachedModelCheckOptions = nextOptions
    options.value = nextOptions
    ensureRunModelMatchesTarget()
  } catch (error) {
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载模型检测选项失败'))
  } finally {
    optionsLoading.value = false
  }
}

function handleModelUpdate(model: ModelCheckModel) {
  form.model = model
}

async function handleRunModelOptionsDropdown(open: boolean): Promise<void> {
  if (!open) return
  await loadTargetModelOptions()
  ensureRunModelMatchesTarget()
}

async function loadQualityPolicy() {
  if (isManagementView.value && !selectedManagementSystemAccountId.value) return
  const requestId = ++qualityPolicyRequestId
  const systemAccountId = modelCheckScopeParams.value?.systemAccountId
  qualityPolicyLoading.value = true
  try {
    const loaded = await modelChecksApi.qualityPolicy(modelCheckScopeParams.value)
    if (requestId !== qualityPolicyRequestId || systemAccountId !== modelCheckScopeParams.value?.systemAccountId) return
    qualityPolicy.value = loaded
  } catch (error) {
    if (requestId !== qualityPolicyRequestId || systemAccountId !== modelCheckScopeParams.value?.systemAccountId) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载模型质量检测配置失败'))
  } finally {
    if (requestId === qualityPolicyRequestId) {
      qualityPolicyLoading.value = false
    }
  }
}

async function saveQualityPolicy(input: ModelQualityPolicyUpdateInput): Promise<boolean> {
  const patch = qualityPolicyPatch(qualityPolicy.value, input)
  if (Object.keys(patch).length === 1) return true
  const systemAccountId = modelCheckScopeParams.value?.systemAccountId
  qualityPolicySaving.value = true
  try {
    const saved = await modelChecksApi.saveQualityPolicy(patch, modelCheckScopeParams.value)
    if (systemAccountId !== modelCheckScopeParams.value?.systemAccountId) return false
    qualityPolicy.value = saved
    message.success('手动检测质量配置已保存')
    return true
  } catch (error) {
    if (systemAccountId !== modelCheckScopeParams.value?.systemAccountId) return false
    console.error(error)
    message.error(extractApiErrorMessage(error, '保存手动检测质量配置失败'))
    await loadQualityPolicy()
    return false
  } finally {
    qualityPolicySaving.value = false
  }
}

async function openSchedules() {
  if (submitting.value) return
  if (qualityScopeLocked.value) {
    message.warning('请先在顶部选择具体系统账户，再管理定时检查')
    return
  }
  schedulesPage.value = 1
  resetScheduleAccountOptionsState()
  schedulesOpen.value = true
  await loadSchedules()
}

function openQuestionBank() {
  questionBankOpen.value = true
}

async function loadSchedules() {
  const requestId = ++schedulesRequestId
  const requestSignature = schedulesRequestSignature(schedulesPage.value)
  schedulesLoading.value = true
  try {
    const page = await modelChecksApi.qualitySchedules({ ...modelCheckScopeParams.value, includeModelTargets: 1, page: schedulesPage.value, pageSize: schedulesPageSize })
    if (!isCurrentSchedulesRequest(requestId, requestSignature, schedulesPage.value)) return
    const lastPage = Math.max(1, Math.ceil(page.total / schedulesPageSize))
    if (schedulesPage.value > lastPage) {
      schedulesPage.value = lastPage
      await loadSchedules()
      return
    }
    schedules.value = reconcileSchedulePage(schedules.value, page.items)
    schedulesTotal.value = page.total
  } catch (error) {
    if (!isCurrentSchedulesRequest(requestId, requestSignature, schedulesPage.value)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载定时检查计划失败'))
  } finally {
    if (requestId === schedulesRequestId) schedulesLoading.value = false
  }
}

function invalidateSchedulesRequest(): void {
  schedulesRequestId += 1
  schedulesLoading.value = false
}

function schedulesRequestSignature(page: number): string {
  return JSON.stringify([scheduleRequestContextKey(), page])
}

function isCurrentSchedulesRequest(requestId: number, signature: string, page: number): boolean {
  return pageActive
    && schedulesOpen.value
    && requestId === schedulesRequestId
    && signature === schedulesRequestSignature(page)
}

async function loadScheduleAccountOptions(keyword: string, selectedAccountId = '') {
  const normalizedKeyword = keyword.trim()
  const normalizedSelectedAccountId = selectedAccountId.trim()
  const requestKey = JSON.stringify([normalizedKeyword, normalizedSelectedAccountId])
  if (scheduleAccountOptionsLoadingKeyword === requestKey || scheduleAccountOptionsLoadedKeyword === requestKey) return
  const requestId = ++scheduleAccountOptionsRequestId
  scheduleAccountOptionsAbortController?.abort()
  const controller = new AbortController()
  scheduleAccountOptionsAbortController = controller
  const generation = scheduleAccountOptionsGeneration
  const requestContextKey = scheduleRequestContextKey()
  scheduleAccountOptionsLoadingKeyword = requestKey
  scheduleAccountOptionsSearchLoading.value = true
  try {
    const items = await accountsApi.options({
      ...modelCheckScopeParams.value,
      purpose: 'schedule',
      keyword: normalizedKeyword || undefined,
      selectedIds: normalizedSelectedAccountId ? [normalizedSelectedAccountId] : undefined,
      limit: 50
    }, { signal: controller.signal })
    if (!isCurrentScheduleAccountOptionsRequest(requestId, generation, requestContextKey)) return
    const nextOptions = items.map((item) => ({
      label: item.name,
      value: item.id,
      modelCheckModels: []
    }))
    scheduleAccountOptions.value = mergeScheduleAccountOptions(nextOptions)
    scheduleAccountOptionsLoadedKeyword = requestKey
  } catch (error) {
    if (!isCurrentScheduleAccountOptionsRequest(requestId, generation, requestContextKey)) return
    if (controller.signal.aborted) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载检查账户选项失败'))
  } finally {
    if (generation === scheduleAccountOptionsGeneration && requestId === scheduleAccountOptionsRequestId) {
      scheduleAccountOptionsLoadingKeyword = undefined
      scheduleAccountOptionsSearchLoading.value = false
      if (scheduleAccountOptionsAbortController === controller) scheduleAccountOptionsAbortController = undefined
    }
  }
}

function handleScheduleAccountOptionsDropdown(open: boolean, accountId: string) {
  if (!open) return
  clearTimeout(scheduleAccountSearchTimer)
  void loadScheduleAccountOptions('', accountId)
}

function handleScheduleAccountSearch(value: string, accountId: string): void {
  clearTimeout(scheduleAccountSearchTimer)
  scheduleAccountSearchTimer = setTimeout(() => void loadScheduleAccountOptions(value, accountId), 250)
}

function handleScheduleAccountChange(): void {
  scheduleOutcomes.value = []
  scheduleAccountModelRequestCoordinator.invalidate()
  scheduleAccountModelOptionsLoadingKey = undefined
  scheduleAccountModelOptionsLoading.value = false
}

function handleScheduleModelOptionsDropdown(open: boolean, accountId: string) {
  if (!open || !accountId.trim()) return
  void loadScheduleAccountModelOptions(accountId)
}

async function loadScheduleAccountModelOptions(accountId: string): Promise<void> {
  const selectedId = accountId.trim()
  if (!selectedId || scheduleAccountModelOptionsLoadedIds.has(selectedId)) return
  const generation = scheduleAccountOptionsGeneration
  const requestContextKey = scheduleRequestContextKey()
  const requestKey = JSON.stringify([requestContextKey, generation, 'schedule', selectedId])
  scheduleAccountModelOptionsLoadingKey = requestKey
  scheduleAccountModelOptionsLoading.value = true
  try {
    const scope = modelCheckScopeParams.value
    const result = await scheduleAccountModelRequestCoordinator.run(requestKey, (signal) => Promise.all([
      accountsApi.options({
        ...scope,
        purpose: 'schedule',
        accountId: selectedId,
        limit: 1
      }, { signal }),
      loadAccountSchedules((page) => modelChecksApi.qualitySchedules({
        ...scope, includeModelTargets: 1, accountId: selectedId, page, pageSize: 50
      }, { signal }), signal)
    ]))
    if (!result || !isCurrentScheduleAccountModelOptionsRequest(generation, requestContextKey)) return
    const [items, accountSchedules] = result
    const item = items.find((option) => option.id === selectedId)
    if (!item) throw new Error('当前检查账户不可用')
    scheduleAccountModelOptionsById.set(selectedId, {
      label: item.name,
      value: item.id,
      modelCheckModels: [...(item.modelCheckModels ?? [])],
      modelCheckProtocols: item.modelCheckProtocols ?? [],
      schedules: accountSchedules
    })
    scheduleAccountModelOptionsLoadedIds.add(selectedId)
    scheduleAccountOptions.value = mergeScheduleAccountOptions(scheduleAccountOptions.value)
  } catch (error) {
    if (!isCurrentScheduleAccountModelOptionsRequest(generation, requestContextKey)) return
    if (isAbortError(error)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载检查模型失败'))
  } finally {
    if (scheduleAccountModelOptionsLoadingKey === requestKey) {
      scheduleAccountModelOptionsLoadingKey = undefined
      scheduleAccountModelOptionsLoading.value = false
    }
  }
}

function scheduleRequestContextKey(): string {
  const viewer = authState.currentUser.value
  return JSON.stringify([
    authState.revision.value,
    viewer?.id ?? 'anonymous',
    viewer?.role ?? 'anonymous',
    isManagementView.value ? 'management' : 'self',
    modelCheckScopeParams.value?.systemAccountId ?? ''
  ])
}

function isCurrentScheduleAccountOptionsRequest(requestId: number, generation: number, contextKey: string): boolean {
  return pageActive
    && schedulesOpen.value
    && generation === scheduleAccountOptionsGeneration
    && requestId === scheduleAccountOptionsRequestId
    && contextKey === scheduleRequestContextKey()
}

function isCurrentScheduleAccountModelOptionsRequest(generation: number, contextKey: string): boolean {
  return pageActive
    && schedulesOpen.value
    && generation === scheduleAccountOptionsGeneration
    && contextKey === scheduleRequestContextKey()
}

function mergeScheduleAccountOptions(options: ScheduleAccountOption[]): ScheduleAccountOption[] {
  const optionsById = new Map(options.map((option) => [option.value, option]))
  for (const [id, option] of scheduleAccountModelOptionsById) optionsById.set(id, option)
  return [...optionsById.values()]
}

function resetScheduleAccountOptionsState() {
  scheduleOutcomes.value = []
  clearTimeout(scheduleAccountSearchTimer)
  scheduleAccountSearchTimer = undefined
  scheduleAccountOptionsAbortController?.abort()
  scheduleAccountModelRequestCoordinator.invalidate()
  scheduleAccountOptionsAbortController = undefined
  scheduleAccountOptionsGeneration += 1
  scheduleAccountOptionsRequestId += 1
  scheduleAccountOptionsLoadingKeyword = undefined
  scheduleAccountOptionsLoadedKeyword = undefined
  scheduleAccountModelOptionsLoadingKey = undefined
  scheduleAccountOptionsSearchLoading.value = false
  scheduleAccountModelOptionsLoading.value = false
  scheduleAccountOptions.value = []
  scheduleAccountModelOptionsLoadedIds.clear()
  scheduleAccountModelOptionsById.clear()
}

async function createSchedules(inputs: ModelQualityScheduleMutationInput[]) {
  if (!inputs.length || scheduleSaving.value) return
  const scope = modelCheckScopeParams.value
  const generation = scheduleAccountOptionsGeneration
  const context = scheduleRequestContextKey()
  const current = () => isCurrentScheduleAccountModelOptionsRequest(generation, context)
  scheduleSaving.value = true
  scheduleOutcomes.value = []
  try {
    const outcomes = await createScheduleTargets(inputs, (input) => modelChecksApi.saveQualitySchedule(input, scope), current)
    if (!current()) return
    const failed = outcomes.filter((item) => item.error).length
    const created = outcomes.length - failed
    resetScheduleAccountOptionsState()
    scheduleOutcomes.value = outcomes
    scheduleFormResetToken.value += 1
    if (failed) message.warning(`已创建 ${created} 条，失败 ${failed} 条`)
    else message.success(`已创建 ${created} 条定时检查计划`)
    schedulesPage.value = 1
    await loadSchedules()
  } finally {
    scheduleSaving.value = false
  }
}

async function saveSchedule(input: ModelQualityScheduleMutationInput, existing: ModelQualitySchedule) {
  if (scheduleSaving.value) return
  const patch = qualitySchedulePatch(existing, input)
  if (Object.keys(patch).length === 1) {
    message.info('定时检查计划没有变化')
    scheduleFormResetToken.value += 1
    return
  }
  const generation = scheduleAccountOptionsGeneration
  const context = scheduleRequestContextKey()
  scheduleSaving.value = true
  try {
    const saved = await modelChecksApi.patchQualitySchedule(existing.id, patch, modelCheckScopeParams.value)
    if (!isCurrentScheduleAccountModelOptionsRequest(generation, context)) return
    message.success('定时检查计划已保存')
    resetScheduleAccountOptionsState()
    scheduleFormResetToken.value += 1
    const index = schedules.value.findIndex((item) => item.id === saved.id)
    if (index >= 0) schedules.value.splice(index, 1, saved)
    else await loadSchedules()
  } catch (error) {
    if (!isCurrentScheduleAccountModelOptionsRequest(generation, context)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '保存定时检查计划失败'))
  } finally {
    scheduleSaving.value = false
  }
}

async function deleteSchedule(id: string) {
  if (scheduleSaving.value) return
  const generation = scheduleAccountOptionsGeneration
  const context = scheduleRequestContextKey()
  scheduleSaving.value = true
  try {
    await modelChecksApi.deleteQualitySchedule(id, modelCheckScopeParams.value)
    if (!isCurrentScheduleAccountModelOptionsRequest(generation, context)) return
    const next = schedulePageAfterDelete(schedules.value, id, schedulesTotal.value, schedulesPage.value, schedulesPageSize)
    const refreshing = schedulesLoading.value
    invalidateSchedulesRequest()
    schedules.value = next.items
    schedulesPage.value = next.page
    schedulesTotal.value = next.total
    message.success('定时检查计划已删除')
    resetScheduleAccountOptionsState()
    scheduleFormResetToken.value += 1
    if (next.reload || refreshing) await loadSchedules()
  } catch (error) {
    if (!isCurrentScheduleAccountModelOptionsRequest(generation, context)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '删除定时检查计划失败'))
  } finally {
    scheduleSaving.value = false
  }
}

async function handleSchedulePageChange(page: number) {
  schedulesPage.value = page
  await loadSchedules()
}

async function runScheduleNow(item: ModelQualitySchedule) {
  if (item.executionState === 'running') {
    message.warning('该账户正在执行检测')
    return
  }
  const requestId = ++scheduleRunNowRequestId
  const contextKey = scheduleRequestContextKey()
  try {
    await modelChecksApi.runNowQualitySchedule(item.id, { revision: item.revision }, modelCheckScopeParams.value)
    if (!isCurrentScheduleRunNowRequest(requestId, contextKey)) return
    message.success('已发起立即执行')
    await loadSchedules()
  } catch (error) {
    if (!isCurrentScheduleRunNowRequest(requestId, contextKey)) return
    if (isQualityScheduleRunConflict(error)) {
      message.warning('该账户正在执行检测')
      return
    }
    console.error(error)
    message.error(extractApiErrorMessage(error, '发起立即执行失败'))
  }
}

async function runSchedulesNowBatch(items: ModelQualityScheduleRunNowBatchItem[]) {
  if (!items.length) return
  const requestId = ++scheduleRunNowRequestId
  const contextKey = scheduleRequestContextKey()
  try {
    const result = await modelChecksApi.runNowQualitySchedulesBatch(items, modelCheckScopeParams.value)
    if (!isCurrentScheduleRunNowRequest(requestId, contextKey)) return
    summarizeScheduleRunNowBatch(result.results)
    await loadSchedules()
  } catch (error) {
    if (!isCurrentScheduleRunNowRequest(requestId, contextKey)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '发起批量立即执行失败'))
  }
}

function summarizeScheduleRunNowBatch(results: ModelQualityScheduleRunNowBatchItemResult[]): void {
  const accepted = results.filter((item) => item.accepted).length
  const skippedByStatus = new Map<ModelQualityScheduleRunNowBatchItemResult['status'], number>()
  for (const item of results) {
    if (item.accepted) continue
    skippedByStatus.set(item.status, (skippedByStatus.get(item.status) ?? 0) + 1)
  }
  const skipped = results.length - accepted
  if (!skipped) {
    message.success(`受理 ${accepted} 条，跳过 0 条`)
    return
  }
  const reasonSummary = [...skippedByStatus.entries()]
    .map(([status, count]) => `${scheduleRunNowSkipReasonText(status)} ${count}`)
    .join('，')
  message.warning(`受理 ${accepted} 条，跳过 ${skipped} 条：${reasonSummary}`)
}

function scheduleRunNowSkipReasonText(status: ModelQualityScheduleRunNowBatchItemResult['status']): string {
  if (status === 'already_running') return '执行中'
  if (status === 'stale_revision') return '配置已更新'
  if (status === 'not_found') return '计划不存在'
  if (status === 'invalid') return '无效计划'
  return status
}

function isQualityScheduleRunConflict(error: unknown): boolean {
  return axios.isAxiosError(error) && error.response?.status === 409
}

function isCurrentScheduleRunNowRequest(requestId: number, contextKey: string): boolean {
  return pageActive
    && schedulesOpen.value
    && requestId === scheduleRunNowRequestId
    && contextKey === scheduleRequestContextKey()
}

function handleTargetChange() {
  ensureRunModelMatchesTarget()
}

function ensureRunModelMatchesTarget() {
  const currentModel = form.model?.trim()
  const nextModel = runModelOptions.value[0]?.value
  if (nextModel && !runModelOptions.value.some((item) => item.value === currentModel)) {
    form.model = nextModel
  }
}

// 题库弹窗的测试目标：统一复用 run 面板上方已选定的检测账户与模型；
// 未选齐时弹窗内点击测试会给出提示，不发起请求。
const questionBankExternalTarget = computed(() => {
  const accountId = form.targetId.trim()
  const model = form.model
  if (!accountId || !model) return undefined
  return { accountId, accountName: selectedTargetAccount.value?.name ?? accountId, model }
})

async function submitRun(submitOptions?: ModelCheckSubmitOptions) {
  if (qualityPolicySaving.value) return
  if (modelCheckRunSession.submitting) {
    message.warning('当前已有模型检测正在运行，请等待完成或先手动停止')
    return
  }
  const targetId = form.targetId.trim()
  const selectedModel = form.model
  if (!targetId) {
    message.warning('请选择 AI 账户')
    return
  }
  if (selectedTargetAccountProfile.value && !canUseModelCheckModelForAccount(selectedTargetAccountProfile.value, selectedModel)) {
    message.warning('请选择该账户支持的完整模型 ID')
    ensureRunModelMatchesTarget()
    return
  }
  if (submitOptions?.qualityPolicyInput && !qualityScopeLocked.value) {
    const saved = await saveQualityPolicy(submitOptions.qualityPolicyInput)
    if (!saved) return
    if (modelCheckRunSession.submitting) {
      message.warning('当前已有模型检测正在运行，请等待完成或先手动停止')
      return
    }
  }
  submitOptions?.onStarted?.()
  detailOpen.value = false
  currentRun.value = undefined
  progressRunCompletedSeen = false
  try {
    const payload: ModelCheckRunPayload = {
      targetType: form.targetType,
      targetId,
      model: selectedModel
    }
    currentRun.value = await startModelCheckRunSession({
      commandText: `juhe-ai model-check --account "${targetOptionText(targetId)}" --model ${selectedModel}`,
      onProgress: handleModelCheckProgress,
      run: (signal, onProgress) => modelChecksApi.runStream(payload, {
        signal,
        onProgress
      }, modelCheckScopeParams.value)
    })
    if (currentRun.value.status === 'completed') {
      // 结论行由 run_completed 事件写出；composite 运行的综合质量分行与逐项
      // 扣分行依赖详情数据（事件不携带题库分数值与明细），事件缺失（例如旧
      // 进度流或事件帧写失败后仍拿到 complete）时由详情兜底完整行，避免重复。
      if (progressRunCompletedSeen) appendCompositeResultLine(currentRun.value)
      else appendModelCheckRunResult(currentRun.value)
      if (modelCheckRunIncomplete(currentRun.value)) {
        message.warning('模型检测结束，结果未完整')
      } else {
        message.success('模型检测完成')
      }
    } else if (currentRun.value.status === 'canceled') {
      if (!progressRunCompletedSeen) appendTerminalLine('warning', '检测已停止')
      message.info('模型检测已停止')
    } else {
      if (!progressRunCompletedSeen) {
        appendTerminalLine('error', `检测结束：${statusText(currentRun.value.status)}，${currentRun.value.errorMessage || currentRun.value.message || '-'}`)
      }
      message.error('模型检测未完成')
    }
    await reloadRuns()
  } catch (error) {
    console.error(error)
    if (error instanceof ModelCheckSessionBusyError) {
      message.warning(error.message)
      return
    }
    const errorMessage = extractApiErrorMessage(error, '模型检测提交失败')
    if (isAbortError(error)) {
      appendTerminalLine('warning', '检测已停止')
      message.info('模型检测已停止')
    } else {
      appendTerminalLine('error', errorMessage)
      message.error(errorMessage)
    }
    if (!isAbortError(error)) {
      await loadRuns()
    }
  }
}

async function reloadRuns() {
  resetRunsPagination()
  await loadRuns()
}

async function loadRunDetail(id: string) {
  const requestId = ++runDetailRequestId
  const systemAccountId = modelCheckScopeParams.value?.systemAccountId
  detailOpen.value = true
  detailLoading.value = true
  currentRun.value = undefined
  try {
    const nextRun = await modelChecksApi.detail(id, modelCheckScopeParams.value)
    if (!isCurrentRunDetailRequest(requestId, systemAccountId)) return
    currentRun.value = nextRun
    rememberRunAccountLabels([nextRun])
  } catch (error) {
    if (!isCurrentRunDetailRequest(requestId, systemAccountId)) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载模型检测详情失败'))
  } finally {
    if (requestId === runDetailRequestId) {
      detailLoading.value = false
    }
  }
}

function isCurrentRunDetailRequest(requestId: number, systemAccountId: string | undefined): boolean {
  return requestId === runDetailRequestId
    && systemAccountId === modelCheckScopeParams.value?.systemAccountId
}

function handleSystemAccountFilterChange() {
  if (!systemAccountFilter.value) {
    systemAccountFilter.value = allSystemAccountsValue
    systemAccountFilterSelection.value = undefined
  }
  resetSystemAccountOptionsSearch()
  resetModelCheckScopedState()
  void loadOptions()
  void reloadRuns()
}

function resetModelCheckScopedState() {
  runDetailRequestId += 1
  qualityPolicyRequestId += 1
  invalidateSchedulesRequest()
  detailLoading.value = false
  qualityPolicyLoading.value = false
  resetAccountOptionsState()
  resetScheduleAccountOptionsState()
  filters.targetId = undefined
  selectedHistoryTargetAccount.value = undefined
  currentRun.value = undefined
  detailOpen.value = false
  schedulesOpen.value = false
  questionBankOpen.value = false
  schedules.value = []
  schedulesTotal.value = 0
  qualityPolicy.value = defaultQualityPolicy()
}

function defaultQualityPolicy(): ModelQualityPolicy {
  return {
    systemAccountId: '',
    revision: 0,
    manualEnforcementEnabled: true,
    penaltyThreshold: 70,
    penaltyAction: 'fallback',
    recoveryIntervalMinutes: 10
  }
}

function qualityPolicyPatch(policy: ModelQualityPolicy, input: ModelQualityPolicyUpdateInput): ModelQualityPolicyUpdateInput {
  const patch: ModelQualityPolicyUpdateInput = { expectedRevision: input.expectedRevision }
  if (input.manualEnforcementEnabled !== undefined && policy.manualEnforcementEnabled !== input.manualEnforcementEnabled) patch.manualEnforcementEnabled = input.manualEnforcementEnabled
  if (input.penaltyThreshold !== undefined && policy.penaltyThreshold !== input.penaltyThreshold) patch.penaltyThreshold = input.penaltyThreshold
  if (input.penaltyAction !== undefined && policy.penaltyAction !== input.penaltyAction) patch.penaltyAction = input.penaltyAction
  if (input.recoveryIntervalMinutes !== undefined && policy.recoveryIntervalMinutes !== input.recoveryIntervalMinutes) patch.recoveryIntervalMinutes = input.recoveryIntervalMinutes
  if (input.customQuestionIds !== undefined && !sameStringArray(policy.customQuestionIds, input.customQuestionIds)) patch.customQuestionIds = input.customQuestionIds
  return patch
}

function qualitySchedulePatch(schedule: ModelQualitySchedule, input: ModelQualityScheduleMutationInput): ModelQualitySchedulePatchInput {
  const patch: ModelQualitySchedulePatchInput = { expectedRevision: input.expectedRevision ?? schedule.revision }
  if (schedule.scope !== 'model' && schedule.model !== input.model) patch.model = input.model
  if (schedule.activeIntervalMinutes !== input.activeIntervalMinutes) patch.activeIntervalMinutes = input.activeIntervalMinutes
  if (schedule.idleIntervalMinutes !== input.idleIntervalMinutes) patch.idleIntervalMinutes = input.idleIntervalMinutes
  if (schedule.penaltyFailureThreshold !== input.penaltyFailureThreshold) patch.penaltyFailureThreshold = input.penaltyFailureThreshold
  if (schedule.penaltyThreshold !== input.penaltyThreshold) patch.penaltyThreshold = input.penaltyThreshold
  if (schedule.penaltyAction !== input.penaltyAction) patch.penaltyAction = input.penaltyAction
  if (schedule.recoveryIntervalMinutes !== input.recoveryIntervalMinutes) patch.recoveryIntervalMinutes = input.recoveryIntervalMinutes
  if (schedule.enabled !== (input.enabled !== false)) patch.enabled = input.enabled !== false
  if (input.customQuestionIds !== undefined && !sameStringArray(schedule.customQuestionIds, input.customQuestionIds)) patch.customQuestionIds = input.customQuestionIds
  return patch
}

function sameStringArray(left: string[] | undefined, right: string[] | undefined): boolean {
  const leftItems = left ?? []
  const rightItems = right ?? []
  return leftItems.length === rightItems.length && leftItems.every((item, index) => item === rightItems[index])
}

function resetRunForm() {
  resetRunAccountSelection()
  form.model = ''
  ensureRunModelMatchesTarget()
}

async function syncActiveModelCheckRun() {
  try {
    const active = await modelChecksApi.active(modelCheckScopeParams.value)
    reconcileModelCheckRunSessionWithActiveRun(active)
    if (!active && modelCheckRunSession.terminalLines.length) {
      await loadRuns()
    }
  } catch (error) {
    console.error(error)
  }
}

function stopCurrentModelCheck(appendLog = true) {
  void stopModelCheckRunSession({
    appendLog,
    stopRequest: () => modelChecksApi.stop(modelCheckScopeParams.value)
  })
}

function defaultModelChecksPageState(): ModelChecksPageState {
  return {
    filters: {},
    historyTargetAccount: undefined,
    pagination: { current: 1, pageSize: modelCheckPageSize },
    systemAccountFilter: allSystemAccountsValue,
    systemAccountFilterSelection: undefined
  }
}

function sanitizeModelChecksPageState(value: unknown, fallback: ModelChecksPageState): ModelChecksPageState {
  const source = value && typeof value === 'object' ? value as Partial<ModelChecksPageState> : {}
  const sourceFilters = source.filters && typeof source.filters === 'object'
    ? source.filters as Partial<ModelChecksPageState['filters']>
    : {}
  return {
    filters: {
      targetId: optionalString(sourceFilters.targetId),
      model: optionalString(sourceFilters.model),
      level: optionalUnion(sourceFilters.level, ['high_confidence', 'likely', 'uncertain', 'suspicious', 'unavailable']),
      status: optionalUnion(sourceFilters.status, ['running', 'completed', 'failed', 'canceled']),
      triggerKind: optionalUnion(sourceFilters.triggerKind, ['manual', 'scheduled', 'quality_recovery'])
    },
    historyTargetAccount: sanitizeAccountSelection(source.historyTargetAccount),
    pagination: sanitizePaginationState(source.pagination, fallback.pagination),
    systemAccountFilter: stringOrFallback(source.systemAccountFilter, fallback.systemAccountFilter) || fallback.systemAccountFilter,
    systemAccountFilterSelection: sanitizeSystemAccountSelection(source.systemAccountFilterSelection)
  }
}

function optionalString(value: unknown): string | undefined {
  const normalized = stringOrFallback(value).trim()
  return normalized || undefined
}

function optionalUnion<T extends string>(value: unknown, allowed: readonly T[]): T | undefined {
  return typeof value === 'string' && (allowed as readonly string[]).includes(value) ? value as T : undefined
}

function sanitizeSystemAccountSelection(value: unknown): PrincipalSelection | undefined {
  if (!value || typeof value !== 'object') return undefined
  const selection = value as Partial<PrincipalSelection>
  const id = stringOrFallback(selection.id).trim()
  const name = stringOrFallback(selection.name).trim()
  if (!id || !name || selection.kind !== 'system_account') return undefined
  return { id, name, kind: 'system_account' }
}

function sanitizeAccountSelection(value: unknown): AccountSelection | undefined {
  if (!value || typeof value !== 'object') return undefined
  const selection = value as Partial<AccountSelection>
  const id = stringOrFallback(selection.id).trim()
  const name = stringOrFallback(selection.name).trim()
  if (!id || !name) return undefined
  const accessType = optionalUnion(selection.accessType, ['owner', 'authorized'])
  const ownerSystemAccountName = optionalString(selection.ownerSystemAccountName)
  return ownerSystemAccountName
    ? { id, name, accessType, ownerSystemAccountName }
    : { id, name, accessType }
}

function snapshotPageState(): ModelChecksPageState {
  return {
    filters: { ...filters },
    historyTargetAccount: selectedHistoryTargetAccount.value,
    pagination: { current: runsPagination.current, pageSize: runsPagination.pageSize },
    systemAccountFilter: systemAccountFilter.value,
    systemAccountFilterSelection: systemAccountFilterSelection.value
  }
}

watch(snapshotPageState, () => pageStateCache.scheduleWrite(snapshotPageState), { deep: true })
watch(schedulesOpen, (open) => {
  if (open) return
  scheduleRunNowRequestId += 1
  invalidateSchedulesRequest()
  resetScheduleAccountOptionsState()
})

function appendTerminalLine(level: ModelCheckTerminalLine['level'], text: string) {
  appendModelCheckTerminalLine(level, text)
}

interface ModelCheckFinalSummary {
  status: ModelCheckStatus
  level: ModelCheckLevel
  score: number
  maxScore: number
  scoreAvailable?: boolean
  /** r6 综合计分：'composite' 时结束行不拼数字分数段，综合分行与逐项扣分由详情数据追加 */
  scoreBasis?: string
  message?: string
  modelCheckUnverified?: boolean
  customQuizEnabled?: boolean
  customQuizExecuted?: boolean
  customQuizJudgedCount?: number
  customQuizPassedCount?: number
  customQuizUnjudgedCount?: number
  /** 历史只读：超时处罚退役后新运行不再产出该计数，仅历史兜底数据可能携带 */
  customQuizPenalizedUnjudgedCount?: number
  customQuizSkipReason?: ModelCheckQuizSkipReason
}

// 终态行同时服务 run_completed 事件与详情兜底：两类数据源字段形状不同，
// 但结论口径必须一致（未完整/题库部分执行都要降为 warning，不能绿报完成）。
// composite 运行（r6）结束行不拼数字分数段：run_completed 事件不携带题库分数
// 值与辅助扣分明细，「综合质量分 X/100（题库分 A，辅助扣分 −B）」与逐项扣分
// 在详情到达后追加（appendCompositeResultLine）；事件缺失时由
// appendModelCheckRunResult 兜底同一组行。历史运行（custom_quiz/''）分数段走
// modelCheckRunScoreText：仅 scoreAvailable && maxScore>0 显示数字，无分显示
// “未计分”，绝不输出 `0 / 0`。
function modelCheckFinalLine(summary: ModelCheckFinalSummary): { level: ModelCheckTerminalLine['level']; text: string } {
  const hasResult = summary.status === 'completed'
  const unjudged = summary.customQuizUnjudgedCount ?? 0
  const penalized = summary.customQuizPenalizedUnjudgedCount ?? 0
  const quizIncomplete = summary.customQuizEnabled === true && (summary.customQuizExecuted !== true || unjudged > 0)
  const incomplete = hasResult && (summary.modelCheckUnverified === true || quizIncomplete)
  const composite = summary.scoreBasis === 'composite'
  // failed/canceled 的 level/score 是失败收尾占位值；结束行不得把它们当成
  // 检测结果输出，详情与终端保持同一口径。
  const parts = [hasResult
    ? composite
      ? `检测结束：${statusText(summary.status)}，${levelText(summary.level)}`
      : `检测结束：${statusText(summary.status)}，${levelText(summary.level)}，${modelCheckRunScoreText(summary)}`
    : `检测结束：${statusText(summary.status)}，本轮未形成检测结果（等级与分数为占位值）`]
  if (summary.modelCheckUnverified === true) {
    parts.push('检测未完整执行，分数仅覆盖已执行项')
  }
  if (summary.customQuizEnabled === true) {
    if (summary.customQuizExecuted === true && unjudged > 0) {
      parts.push(penalized > 0
        ? `题库测试部分执行（${unjudged} 题未获得判定，其中 ${penalized} 题按超时处罚计入未通过）`
        : `题库测试部分执行（${unjudged} 题未获得判定，未判定题不计入质量分）`)
    } else if (summary.customQuizExecuted === true) {
      const judged = summary.customQuizJudgedCount
      const passed = summary.customQuizPassedCount
      if (composite) {
        // 综合分行承载题库分与辅助扣分，此处只写通过计数，不把综合分误写为题库分。
        parts.push(judged !== undefined && passed !== undefined
          ? `题库测试已执行（${passed}/${judged} 题通过）`
          : '题库测试已执行')
      } else {
        const scored = hasResult && modelCheckRunScoreAvailable(summary)
        parts.push(judged !== undefined && passed !== undefined && scored
          ? `题库测试已执行（${passed}/${judged} 题通过，${summary.score} 分）`
          : '题库测试已执行')
      }
    } else if (summary.customQuizSkipReason) {
      parts.push(quizSkipLabel(summary.customQuizSkipReason))
    } else if (unjudged > 0) {
      parts.push(penalized > 0
        ? `题库测试未获得判定（${unjudged} 题未判定：题目失效或请求失败；其中 ${penalized} 题按超时处罚计入未通过）`
        : `题库测试未获得判定（${unjudged} 题未判定：题目失效或请求失败）`)
    } else {
      // 旧后端不区分“已到达但未判定”和“未到达”，不得二选一写成确定事实。
      parts.push('题库测试未获得判定（已到达但题目失效/请求失败，或未到达）')
    }
  } else if (hasResult && !modelCheckRunScoreAvailable(summary) && quizUnconfigured(summary.customQuizEnabled, composite)) {
    parts.push('未配置题库，本次无质量分')
  }
  const message = runConclusionMessage(summary.message, '', incomplete, summary.level)
  if (message) parts.push(translateProbeMessage(message))
  const level = summary.status === 'completed'
    ? (incomplete ? 'warning' : 'success')
    : summary.status === 'canceled' ? 'warning' : 'error'
  return { level, text: parts.join('；') }
}

function modelCheckRunIncomplete(detail: ModelCheckRunDetail): boolean {
  if (runModelCheckUnverified(detail.resultSummary, visibleModelCheckChecks(detail.checks ?? []))) return true
  const quizState = modelCheckQuizState(modelCheckQuizSummary(detail.resultSummary))
  return quizState !== undefined && quizState !== 'executed'
}

function appendModelCheckRunResult(detail: ModelCheckRunDetail): void {
  const quiz = modelCheckQuizSummary(detail.resultSummary)
  const meta = modelCheckRunScoreMeta(detail.resultSummary)
  const composite = isCompositeScoreRunDetail(meta, detail.qualityDecision?.scoreBasis)
  const line = modelCheckFinalLine({
    status: detail.status,
    level: detail.level,
    score: detail.score,
    maxScore: detail.maxScore,
    scoreAvailable: detail.scoreAvailable,
    scoreBasis: composite ? 'composite' : meta.scoreBasis,
    message: detail.message || detail.errorMessage,
    modelCheckUnverified: runModelCheckUnverified(detail.resultSummary, visibleModelCheckChecks(detail.checks ?? [])),
    customQuizEnabled: quiz?.enabled ?? (modelCheckAuxiliaryScore(detail.resultSummary) ? false : undefined),
    customQuizExecuted: quiz?.executed,
    customQuizJudgedCount: quiz ? modelCheckQuizJudgedCount(quiz) : undefined,
    customQuizPassedCount: quiz ? modelCheckQuizPassedCount(quiz) : undefined,
    customQuizUnjudgedCount: quiz ? modelCheckQuizUnjudgedCount(quiz) : undefined,
    customQuizPenalizedUnjudgedCount: quiz ? modelCheckQuizPenalizedUnjudgedCount(quiz) : undefined,
    customQuizSkipReason: quiz?.skipReason
  })
  appendTerminalLine(line.level, line.text)
  if (composite) appendCompositeResultLine(detail)
}

// composite 运行（r6 综合计分）的分数行：run_completed 事件不携带题库分数值与
// 辅助扣分明细，详情到达后追加「综合质量分 X/100（题库分 A，辅助扣分 −B）」与
// 逐项扣分行；scoreBasis 以 resultSummary 为准、qualityDecision 兜底（与
// appendModelCheckRunResult 同一判定）；无分运行不显示数字（S4），辅助扣分行照常输出。
function appendCompositeResultLine(detail: ModelCheckRunDetail): void {
  const meta = modelCheckRunScoreMeta(detail.resultSummary)
  if (!isCompositeScoreRunDetail(meta, detail.qualityDecision?.scoreBasis) || detail.status !== 'completed') return
  const auxiliary = modelCheckAuxiliaryScore(detail.resultSummary)
  const auxDeduction = meta.auxDeduction ?? auxiliary?.deduction ?? detail.qualityDecision?.auxDeduction
  const quizScore = meta.quizScore !== undefined
    ? meta.quizScore
    : modelCheckQuizSummary(detail.resultSummary)?.score ?? null
  const scored = modelCheckRunScoreAvailable(detail)
  appendTerminalLine(scored ? 'success' : 'muted', compositeScoreText(scored ? detail.score : null, quizScore, auxDeduction))
  if (auxiliary) {
    const deductionDetail = auxiliaryDeductionDetailText(auxiliary.items)
    if (deductionDetail) appendTerminalLine('info', `辅助扣分明细：${deductionDetail}`)
  }
}

function handleModelCheckProgress(event: ModelCheckProgressEvent) {
  if (event.type === 'run_started') {
    rememberAccountLabelIfUnknown(event.targetId, event.targetName)
    const targetLabel = event.targetName?.trim() || targetOptionText(event.targetId)
    appendTerminalLine('info', `检测启动：目标 AI 账户 ${targetLabel}，模型 ${event.model}`)
    return
  }
  if (event.type === 'run_created') {
    appendTerminalLine('success', `检测记录已创建：${event.runId}，Trace ${event.traceId}`)
    return
  }
  if (event.type === 'probe_started') {
    appendTerminalLine('info', `AI 请求 -> ${progressItemTitle(event.itemKey)} (${event.method} ${event.path})`)
    return
  }
  if (event.type === 'probe_completed') {
    const output = event.outputPreview ? `，输出 "${event.outputPreview}"` : ''
    const responseModel = event.responseModel ? `，返回模型 ${event.responseModel}` : ''
    const mappingDetails = modelCheckMappingProgressText(event)
    appendTerminalLine(event.success ? 'success' : 'warning', `${progressItemTitle(event.itemKey)} 响应完成：HTTP ${event.statusCode}，${formatDuration(event.durationMs)}，Trace ${event.traceId}${mappingDetails}${responseModel}${output}`)
    return
  }
  if (event.type === 'item_completed') {
    const hasScore = modelCheckCheckHasScore({
      status: event.status,
      maxScore: event.maxScore,
      familyTerminal: event.familyTerminal === true
    })
    const score = hasScore ? `，${event.score}/${event.maxScore}` : ''
    const attempts = event.attemptCount ? `，${event.attemptCount} 次尝试` : ''
    // terminalFailure 是家族级标志；只有真正终止目标套件的项才写“检测在此
    // 终止”。旧后端缺 terminalStopsRun 时按 itemType 回退，避免 token /
    // 可信对照家族失败被误报为整轮终止。
    const terminalStops = event.terminalFailure === true &&
      (event.terminalStopsRun ?? runStoppingTerminalType(event.itemType))
    const terminal = terminalStops
      ? '，检测在此终止'
      : event.terminalFailure === true ? '，该项未完成（检测继续）' : ''
    const family = event.familyTerminal === true && !event.terminalFailure ? '，题库未完整评分' : ''
    const message = translateProbeMessage(event.message)
    const title = event.questionTitle
      ? `${progressItemTitle(event.itemKey, event.itemType)}（${event.questionTitle}）`
      : progressItemTitle(event.itemKey, event.itemType)
    const level = terminalStops
      ? 'error'
      : event.terminalFailure === true || event.familyTerminal === true ? 'warning' : terminalLevelForCheckStatus(event.status)
    appendTerminalLine(
      level,
      `${title}：${checkStatusText(event.status)}${score}${attempts}${terminal}${family}。${message}`
    )
    return
  }
  if (event.type === 'quality_decision') {
    appendTerminalLine(event.triggered ? 'warning' : 'success', event.message)
    return
  }
  if (event.type === 'quality_enforcement_started') {
    appendTerminalLine('warning', event.message)
    return
  }
  if (event.type === 'quality_enforcement_completed') {
    appendTerminalLine(event.result === 'failed' ? 'error' : event.result === 'applied' ? 'success' : 'warning', event.message)
    return
  }
  if (event.type === 'quality_health_sync') {
    appendTerminalLine(event.result === 'applied' ? 'success' : 'error', event.message)
    return
  }
  if (event.type === 'run_completed') {
    progressRunCompletedSeen = true
    // 事件不携带题库分数值与辅助扣分明细：结束行写状态与等级，综合质量分行与
    // 逐项扣分行由详情到达后追加（appendCompositeResultLine）。
    const line = modelCheckFinalLine({
      ...event,
      scoreBasis: event.auxDeduction === undefined ? undefined : 'composite'
    })
    appendTerminalLine(line.level, line.text)
  }
}

function modelCheckMappingProgressText(event: Extract<ModelCheckProgressEvent, { type: 'probe_completed' }>): string {
  const requestModel = event.requestModel || '未记录'
  const upstreamModel = event.upstreamModel || event.expectedModel
  if (event.modelMappingApplied) {
    const sourceFamily = modelCheckEndpointFamilyText(event.sourceEndpointFamily) || '当前请求'
    const upstreamFamily = modelCheckEndpointFamilyText(event.upstreamEndpointFamily) || '上游'
    const mappingSource = event.modelMappingSource ? `，来源 ${event.modelMappingSource}` : ''
    return `，模型映射 ${sourceFamily} / ${requestModel} -> ${upstreamFamily} / ${upstreamModel || requestModel}${mappingSource}`
  }
  return upstreamModel ? `，实际上游模型 ${upstreamModel}` : ''
}

function modelCheckEndpointFamilyText(value?: string): string {
  if (value === 'responses') return 'Responses'
  if (value === 'chat_completions') return 'Chat Completions'
  if (value === 'messages') return 'Messages'
  if (value === 'generate_content') return 'Gemini GenerateContent'
  if (value === 'stream_generate_content') return 'Gemini StreamGenerateContent'
  if (value === 'video_generation') return '视频生成'
  if (value === 'tts') return '语音合成'
  return value?.trim() || ''
}

function knownTargetName(id: string) {
  const targetName = runs.value.find((item) => item.targetId === id)?.targetName?.trim()
  if (targetName) return targetName
  if (currentRun.value?.targetId === id) {
    return currentRun.value.targetName?.trim() || undefined
  }
  return undefined
}

function rememberRunAccountLabels(items: Array<Pick<ModelCheckRunListItem, 'targetId' | 'targetName'>>) {
  for (const item of items) {
    rememberAccountLabelIfUnknown(item.targetId, item.targetName)
  }
}

function rememberAccountLabelIfUnknown(id: string | undefined, name: string | undefined) {
  if (!accountLabelForId(id)) {
    rememberAccountLabel(id, name)
  }
}

function targetDisplayName(run: Pick<ModelCheckRunSummary, 'targetName' | 'targetId'>) {
  const name = accountLabelForId(run.targetId) || run.targetName?.trim() || knownTargetName(run.targetId)
  return name || '未记录账户名称'
}

function updateViewportWidth() {
  viewportWidth.value = window.innerWidth
}

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
}

onMounted(async () => {
  pageActive = true
  updateViewportWidth()
  window.addEventListener('resize', updateViewportWidth)
  await Promise.all([loadOptions(), loadRuns()])
  await syncActiveModelCheckRun()
})

onActivated(() => {
  pageActive = true
})

onDeactivated(() => {
  pageActive = false
  invalidateSchedulesRequest()
  schedulesOpen.value = false
  questionBankOpen.value = false
  resetScheduleAccountOptionsState()
})

onBeforeUnmount(() => {
  pageActive = false
  runDetailRequestId += 1
  invalidateSchedulesRequest()
  resetScheduleAccountOptionsState()
  questionBankOpen.value = false
  window.removeEventListener('resize', updateViewportWidth)
})
</script>

<style scoped>
.model-checks-page {
  display: flex;
  height: calc(100dvh - 154px);
  min-height: 0;
  flex-direction: column;
  gap: 16px;
}

@media (max-width: 900px) {
  .model-checks-page {
    height: auto;
    min-height: calc(100dvh - 108px);
  }
}
</style>
