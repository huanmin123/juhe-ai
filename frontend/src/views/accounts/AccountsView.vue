<template>
  <a-card class="page-card accounts-page-card responsive-page-card">
    <a-alert
      v-if="connectorCatalogError"
      class="accounts-connector-catalog-alert"
      type="error"
      show-icon
      message="连接器目录加载失败，账户创建/编辑暂不可用"
    >
      <template #action>
        <a-button size="small" :loading="connectorCatalogLoading" @click="retryConnectorCatalog">重试</a-button>
      </template>
    </a-alert>
    <a-alert
      v-else-if="connectorCatalogLoading"
      class="accounts-connector-catalog-alert"
      type="info"
      show-icon
      message="正在加载连接器目录…"
    />
    <AccountFilterToolbar
      v-model:filter-drawer-open="filterDrawerOpen"
      :active-filter-count="activeAdvancedFilterCount"
      :export-loading="exportLoading"
      :filters="filters"
      :group-filter-disabled="false"
      :group-options="filterGroupOptions"
      :group-options-loading="filterGroupOptionsLoading"
      :is-management-view="isManagementView"
      :providers="providers"
      :provider-options-loading="providerOptionsLoading"
      :type-providers="availableProviders"
      :refresh-loading="loading"
      :all-loaded-selected="allLoadedAccountsSelected"
      :selected-count="selectedAccounts.length"
      :status-options="statusOptions"
      :system-accounts="systemAccounts"
      :system-accounts-loading="systemAccountOptionsLoading"
      :tag-filter-disabled="tagFilterDisabled"
      :tag-options="filterAccountTagOptions"
      :tag-options-loading="filterAccountTagOptionsLoading"
      @create="openCreate"
      @export="exportAccounts"
      @group-dropdown="handleFilterGroupOptionsDropdown"
      @group-search="handleFilterGroupOptionsSearch"
      @import="openImportModal"
      @provider-dropdown="handleProviderFilterDropdown"
      @refresh="refreshData"
      @reset="resetFilters"
      @search="applyFilters"
      @system-account-change="handleSystemAccountFilterChange"
      @system-account-dropdown="handleSystemAccountOptionsDropdown"
      @system-account-search="handleSystemAccountOptionsSearch"
      @tag-dropdown="handleFilterAccountTagDropdown"
      @update:group-id="filters.groupId = $event"
      @update:group-selection="filters.group = $event"
      @update:keyword="filters.keyword = $event"
      @update:provider-code="handleProviderFilterChange"
      @update:status="filters.status = $event"
      @update:system-account-id="filters.systemAccountId = $event"
      @update:system-account-selection="filters.systemAccount = $event"
      @update:tag-ids="filters.tagIds = $event"
      @update:type="handleAccountTypeFilterChange"
    >
      <template #actions>
        <TableColumnManager
          :columns="rawColumns"
          :settings="columnSettings"
          :required-keys="['name']"
          @reset="resetColumnSettings"
          @update:settings="updateColumnSettings"
        />
      </template>
    </AccountFilterToolbar>

    <AccountBatchToolbar
      :all-loaded-selected="allLoadedAccountsSelected"
      :deletable-count="selectedDeletableAccountCount"
      :edit-disabled="batchEditDisabled"
      :edit-disabled-reason="batchEditDisabledReason"
      :selected-count="selectedAccounts.length"
      @clear="clearSelection"
      @delete="openBatchDeleteConfirm"
      @disable="openBatchDisableConfirm"
      @edit="openBatchEdit"
      @enable="batchSetStatus('active')"
      @restore="batchRestoreSelected"
    />

    <AccountBatchEditModal
      v-if="batchEditOpen"
      v-model:open="batchEditOpen"
      :accounts="selectedAccounts"
      :capability-domain="capabilityDomain"
      :is-management-view="isManagementView"
      :providers="availableProviders"
      :proxy-options="proxyOptions"
      :proxy-pools="proxyOptionPools"
      :proxy-options-loading="proxyOptionsLoading"
      @proxy-options-dropdown="handleProxyOptionsDropdown"
      @proxy-options-search="handleProxyOptionsSearch"
      :scope-params="accountScopeParams"
      :tags="accountTagOptions"
      @saved="handleBatchEditSaved"
    />

    <AccountBatchDisableConfirmModal
      v-model:open="batchDisableConfirmOpen"
      :accounts="batchDisableTargets"
      :loading="batchDisableConfirmLoading"
      @cancel="batchDisableConfirmOpen = false"
      @ok="confirmBatchDisable"
    />

    <AccountBatchDeleteConfirmModal
      v-model:open="batchDeleteConfirmOpen"
      :accounts="batchDeleteTargets"
      :is-management-view="isManagementView"
      :loading="batchDeleteConfirmLoading"
      :provider-name="providerName"
      @cancel="closeBatchDeleteConfirm"
      @ok="confirmBatchDelete"
    />

    <AccountImportModal
      v-if="importModalOpen"
      v-model:open="importModalOpen"
      :capability-domain="capabilityDomain"
      :is-management-view="isManagementView"
      :scope-params="accountScopeParams"
      :target-system-account-label="targetSystemAccountLabel"
      @imported="handleImportCompleted"
    />

    <AccountList
      :accounts="filteredAccounts"
      :can-clone="canCloneAccount"
      :can-delete="canDeleteAccount"
      :can-edit="canEditAccount"
      :can-select="canSelectAccountForBatch"
      :columns="managedColumns"
      :editing-concurrency-account-id="editingConcurrencyAccountId"
      :editing-priority-account-id="editingPriorityAccountId"
      :group-name="groupNameForAccount"
      :has-active-filters="Boolean(filters.keyword.trim()) || activeAdvancedFilterCount > 0"
      :is-management-view="isManagementView"
      :is-selected="isAccountSelected"
      :loading="loading"
      :loading-more="mobileLoadingMore"
      :menu-items="accountMenuItems"
      :mobile-accounts="mobileVisibleAccounts"
      :mobile-has-more="mobileHasMoreAccounts"
      :pagination="accountTablePagination"
      :provider-name="providerName"
      :proxy="proxyById"
      :refreshing="mobileRefreshing"
      :row-selection="rowSelection"
      :save-concurrency="saveAccountConcurrency"
      :save-priority="saveAccountPriority"
      :table-scroll-x="tableScrollX"
      :table-scroll-y="tableScrollY"
      :balance-refreshing-ids="balanceRefreshingIds"
      :balance-details="balanceDetails"
      :balance-details-loading-ids="balanceDetailsLoadingIds"
      :balance-details-errors="balanceDetailsErrors"
      :load-balance-details="loadBalanceDetails"
      @change="handleAccountTableChange"
      @cancel-priority-edit="closePriorityEditor"
      @cancel-concurrency-edit="closeConcurrencyEditor"
      @clone="openClone"
      @delete="removeAccount"
      @edit="openEdit"
      @balance-details-request="handleBalanceDetailsRequest"
      @menu-click="handleAccountMenuClick"
      @mobile-load-more="loadMoreMobileAccounts"
      @mobile-refresh="refreshMobileAccounts"
      @refresh-balance="refreshAccountBalance"
      @sort-change="handleAccountSortChange"
      @start-priority-edit="startPriorityEditor"
      @start-concurrency-edit="startConcurrencyEditor"
      @test="openTestModal"
      @toggle-selection="toggleAccountSelection"
    />

    <AccountTestModal
      v-if="testModalOpen"
      v-model:open="testModalOpen"
      :model="testForm.model"
      :account="testingAccount"
      :active-task="activeSingleTestTask"
      :model-options="testModelOptions"
      :models-error="testModelsError"
      :models-loading="testModelsLoading"
      :models-optional="Boolean(draftTestingAccountPayload)"
      :models-ready="testModelsReady"
      :models-truncated="testModelOptionsTruncated"
      :provider-name="providerName"
      :result="testResult"
      :running="testRunning"
      :test-endpoint-modes="testEndpointModes"
      :test-kind="testKind"
      v-model:test-endpoint-mode="testForm.testEndpointMode"
      @close="closeTestModal"
      @copy-result="copyText"
      @load-model-options="loadAccountTestModelOptions"
      @search-model-options="loadAccountTestModelOptions(true, $event)"
      @run="runAccountTest"
      @stop="stopAccountTest"
      @update:model="updateAccountTestModel"
    />

    <AccountEditModal
      v-model:open="modalOpen"
      v-model:error-policy-rules="accountErrorPolicyRules"
      :inherited-error-policy-rules="inheritedErrorPolicyRules"
      v-model:response-inspection-rules="accountResponseInspectionRules"
      :account-type-choices="accountTypeChoices"
      :account-counts="providerAccountCounts"
      :capability-domain="capabilityDomain"
      :validation-failure="lastValidationFailure"
      :api-key-runtime-details="accountApiKeyRuntimeDetails"
      :api-key-runtime-loading="accountApiKeyRuntimeLoading"
      :api-key-test-details="apiKeyTestDetails"
      :authorized-editing="editingAuthorizedAccount"
      :auth-loading="authLoading"
      :auth-result="authResult"
      :base-url-placeholder="accountBaseUrlPlaceholder"
      :balance-query-can-run="form.balanceQueryEnabled"
      :balance-query-loading="balanceQueryTesting"
      :confirm-loading="modalConfirmLoading"
      :connector-credential-fields="connectorCredentialFields"
      :connector-credential-fields-error="connectorCredentialFieldsError"
      :connector-credential-fields-loaded="connectorCredentialFieldsLoaded"
      :connector-credential-fields-loading="connectorCredentialFieldsLoading"
      :retry-connector-credential-fields="retryConnectorCredentialFields"
      :credential-title="selectedAccountTypeTitle"
      :editing="Boolean(editingId)"
      :cloning="Boolean(cloningSourceId)"
      :account-detail="editingAccountDetail"
      :account-advanced-detail="editingAccountAdvancedDetail"
      :advanced-loaded="accountAdvancedDetailLoaded"
      :advanced-loading="accountAdvancedDetailLoading"
      :form="form"
      :group-options="groupOptions"
      :group-options-loading="groupOptionsLoading"
      :tag-options="accountTagOptions"
      :tag-options-loading="accountTagOptionsLoading"
      :deleting-tag-id="deletingAccountTagId"
      :has-account-type="hasAccountType"
      :is-api-key-form="isApiKeyForm"
      :is-management-view="isManagementView"
      :is-anthropic-o-auth-form="isAnthropicOAuthForm"
      :is-o-auth-form="isOAuthForm"
      :is-token-credential-form="isTokenCredentialForm"
      :is-open-a-i-o-auth-form="isOpenAIOAuthForm"
      :loading="accountEditDetailLoading"
      :mapping-source-model-options="mappingSourceModelOptions"
      :mapping-source-model-options-truncated="mappingSourceModelOptionsTruncated"
      :model-options="providerModelOptions"
      :models-loading="strategyModelsLoading"
      :models-settled="providerModelOptionsSettled"
      :models-truncated="providerModelOptionsTruncated"
      :model-syncing="modelCatalogSyncing"
      :ok-button-props="modalOkButtonProps"
      :providers="availableProviders"
      :proxy-options="proxyOptions"
      :proxy-pools="proxyOptionPools"
      :proxy-options-loading="proxyOptionsLoading"
      @proxy-options-dropdown="handleProxyOptionsDropdown"
      @proxy-options-search="handleProxyOptionsSearch"
      :selected-protocol-profile="selectedProtocolProfile"
      :selected-provider="selectedProvider"
      :test-button-disabled="accountEditTestButtonDisabled"
      :test-loading="accountEditTestLoading"
      :title="modalTitle"
      @cancel="handleModalCancel"
      @copy-auth-url="copyText"
      @delete-tag="deleteAccountTag"
      @load-api-key-runtime="loadAccountApiKeyRuntimeDetails"
      @generate-auth-url="generateOAuthUrl"
      @group-options-dropdown="handleGroupOptionsDropdown"
      @group-options-search="handleGroupOptionsSearch"
      @model-options-open="handleAccountModelOptionsOpen"
      @model-options-search="handleAccountModelOptionsSearch"
      @refresh-models="refreshAccountModelCatalog"
      @mapping-model-options-open="handleMappingModelOptionsOpen"
      @mapping-model-options-search="handleMappingModelOptionsSearch"
      @advanced-open="loadAdvancedAccountDetail"
      @balance-query="queryBalanceFromEdit"
      @ok="saveAccount"
      @open-auth-url="openAuthUrl"
      @select-provider="selectProvider"
      @test="testAccountFromEditModal"
      @select-type-choice="selectAccountTypeChoice"
      @tag-options-dropdown="handleAccountTagOptionsDropdown"
    />

    <AccountTrafficMigrationModal
      v-if="trafficMigrationModalOpen"
      v-model:open="trafficMigrationModalOpen"
      v-model:source-status="trafficMigrationForm.sourceStatus"
      v-model:target-account-id="trafficMigrationForm.targetAccountId"
      v-model:target-account="trafficMigrationForm.targetAccount"
      :saving="trafficMigrationSaving"
      :source-account="trafficMigrationSourceAccount"
      :target-options="trafficMigrationTargetOptions"
      @save="saveTrafficMigration"
    />

    <AccountReauthorizeModal
      v-if="reauthorizeModalOpen"
      v-model:open="reauthorizeModalOpen"
      :account="reauthorizingAccount"
      :auth-loading="reauthorizeAuthLoading"
      :auth-result="reauthorizeAuthResult"
      :is-management-view="isManagementView"
      :form="reauthorizeForm"
      :saving="reauthorizeSaving"
      @cancel="closeReauthorizeModal"
      @copy-auth-url="copyText"
      @generate-auth-url="generateReauthorizeOAuthUrl"
      @open-auth-url="openReauthorizeAuthUrl"
      @save="saveReauthorize"
    />
  </a-card>
</template>

<script setup lang="ts">
import { message } from '@/lib/antd'
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import TableColumnManager from '@/components/TableColumnManager.vue'
import { useTableColumnSettings } from '@/components/tableColumnSettings'
import { authState } from '@/composables/useAuth'
import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { loadUserReferenceData } from '@/composables/useUserReferenceData'
import type { AccountDraftTestAccountPayload, AccountModelCatalogDiscoveryAccountPayload } from '@/api/client'
import { api } from '@/api/client'
import { extractApiErrorMessage } from '@/shared/apiError'
import { copyTextToClipboard } from '@/shared/clipboard'
import { groupLabelForId } from '@/shared/groupLabelCache'
import type { AccountBalanceDetails, AccountBatchEditResult, AccountListItem, AccountMutationResult, AccountSummary } from '@/types/domain'
import AccountBatchDisableConfirmModal from './AccountBatchDisableConfirmModal.vue'
import AccountBatchDeleteConfirmModal from './AccountBatchDeleteConfirmModal.vue'
import AccountBatchToolbar from './AccountBatchToolbar.vue'
import AccountEditModal from './AccountEditModal.vue'
import AccountFilterToolbar from './AccountFilterToolbar.vue'
import AccountList from './AccountList.vue'
import {
  accountByIdMap,
  buildProxyOptions,
  proxyByIdMap
} from './accountDerivedState'
import {
  statusOptions
} from './accountOptions'
import { isAuthorizedAccount } from './accountFormatters'
import {
  accountTableScrollX,
  accountTableScrollY,
  buildAccountTableColumns,
  accountColumnSortOrder as resolveAccountColumnSortOrder,
} from './accountTableColumns'
import { ACCOUNT_CAPABILITY_DOMAINS, DOMAIN_MODEL_MODES, capabilityDomainIsMedia, type AccountCapabilityDomain } from './accountCapabilityDomains'
import { prefetchMediaDomainModelAvailability } from './mediaDomainModelAvailability'
import { providerModelsForProtocolProfile } from './accountEditFormPayload'
import { exactSupportedModelNames, normalizeSupportedModelInputs } from './accountSupportedModels'
import { loadAccountProviderModelOptionsResource } from './useAccountProviderModelOptions'
import {
  accountMenuItems,
  canBatchEditAccount,
  canToggleAccountStatus,
  canCloneAccount,
  canDeleteAccount,
  canEditAccount,
  canSelectAccountForBatch
} from './accountRules'
import { useAccountBatchActions } from './useAccountBatchActions'
import { useAccountEditForm } from './useAccountEditForm'
import { useAccountEditTestAction } from './useAccountEditTestAction'
import { useAccountExportActions } from './useAccountExportActions'
import { useAccountFilterTagOptions } from './useAccountFilterTagOptions'
import { useAccountFilterInteractions } from './useAccountFilterInteractions'
import { useAccountGroupOptions } from './useAccountGroupOptions'
import { useAccountEditGroupOptions } from './useAccountEditGroupOptions'
import { useAccountListData } from './useAccountListData'
import { useAccountProxyOptions } from './useAccountProxyOptions'
import { useAccountMenuActions } from './useAccountMenuActions'
import { accountOperationScopeParams, accountOperationSystemAccountId } from './accountOperationScope'
import { mergeAuthorizedDispatchMutation } from './accountListMutations'
import type { AuthorizedAccountDispatchPayload } from '@/api/domains/accounts'
import { buildAccountBalancePayload, formatAccountBalance } from './accountBalanceQuery'
import { useAccountReauthorize } from './useAccountReauthorize'
import { useAccountRemovalActions } from './useAccountRemovalActions'
import { useAccountSelectionActions } from './useAccountSelectionActions'
import { useAccountTestModal } from './useAccountTestModal'
import type { DraftApiKeyTestSnapshot } from './accountDraftApiKeyTestRuntime'
import { useAccountTrafficMigration } from './useAccountTrafficMigration'
import { accountTestEndpointModesForModel } from './accountEndpointModes'
import { statusAfterDraftTestSuccess } from './accountDraftTestStatus'
import {
  buildAccountCredentials,
  normalizedAccountApiKeys
} from './accountCredentials'

const AccountImportModal = defineAsyncComponent(() => import('./AccountImportModal.vue'))
const AccountBatchEditModal = defineAsyncComponent(() => import('./AccountBatchEditModal.vue'))
const AccountReauthorizeModal = defineAsyncComponent(() => import('./AccountReauthorizeModal.vue'))
const AccountTestModal = defineAsyncComponent(() => import('./AccountTestModal.vue'))
const AccountTrafficMigrationModal = defineAsyncComponent(() => import('./AccountTrafficMigrationModal.vue'))

const importModalOpen = ref(false)
const batchEditOpen = ref(false)
const balanceRefreshingIds = ref(new Set<string>())
const balanceDetails = ref(new Map<string, AccountBalanceDetails>())
const balanceDetailsLoadingIds = ref(new Set<string>())
const balanceDetailsErrors = ref(new Map<string, string>())
const balanceDetailsRequests = new Map<string, Promise<AccountBalanceDetails>>()
const editingPriorityAccountId = ref<string>()
const prioritySavingIds = ref(new Set<string>())
const editingConcurrencyAccountId = ref<string>()
const concurrencySavingIds = ref(new Set<string>())
const balanceQueryTesting = ref(false)
const modelCatalogSyncing = ref(false)
const batchDisableConfirmOpen = ref(false)
const batchDisableConfirmLoading = ref(false)
const route = useRoute()
const { isManagementView, scopedSystemAccountId } = useScopedMenuView()

// 当前能力域（M2 域拆分）：来自 route.meta.capabilityDomain，四域路由共用本视图；
// 兜底 'chat' 只防异常挂载，正常路由八条路径全部携带 meta。
const capabilityDomain = computed<AccountCapabilityDomain>(() => {
  const value = route.meta.capabilityDomain
  return typeof value === 'string' && (ACCOUNT_CAPABILITY_DOMAINS as readonly string[]).includes(value)
    ? value
    : 'chat'
})

const {
  loading,
  accounts,
  providers,
  providerDefinitions,
  providerOptionsLoading,
  connectorCatalogLoading,
  connectorCatalogError,
  retryConnectorCatalog,
  ensureConnectorCatalog,
  systemAccounts,
  filters,
  accountSorts,
  accountScopeParams,
  filteredAccounts,
  activeAdvancedFilterCount,
  mobileHasMoreAccounts,
  mobileLoadingMore,
  mobileRefreshing,
  mobileVisibleAccounts,
  accountTablePagination,
  systemAccountOptionsLoading,
  handleSystemAccountOptionsDropdown,
  handleSystemAccountOptionsSearch,
  loadMoreMobileAccounts,
  loadAccountOptions,
  refreshMobileAccounts: refreshMobileAccountList,
  ensureProviderDefinition,
  loadData: loadAccountListData,
  refreshData: refreshAccountList,
  applyFilters,
  handleAccountTableChangeAndLoad,
  handleAccountSortChange: handleAccountListSortChange,
  handleSystemAccountFilterChange: handleAccountListSystemAccountFilterChange,
  removeLoadedAccount,
  accountUpdateAffectsPageWindow,
  markAccountMutation,
  reloadAccountPageAfterMutation: reloadAccountPageAfterMutationInList,
  updateLoadedAccount,
  updateLoadedAccountBalance,
  updateLoadedAccountRevision: updateLoadedAccountRevisionInList,
  resetFilters: resetAccountListFilters
} = useAccountListData({
  isManagementView,
  capabilityDomain,
  scopedSystemAccountId,
  onLoaded: handleAccountListLoaded
})

watch(
  () => [isManagementView.value, accountScopeParams.value?.systemAccountId] as const,
  ([managementView, systemAccountId]) => {
    if (!managementView || !systemAccountId) return
    void loadUserReferenceData({ viewScope: 'admin', systemAccountId }).catch(() => undefined)
  },
  { immediate: true }
)

// v8-D 媒体域新建默认供应商收敛：列表页挂载/切域时预取域内在售目录供应商
// 聚合，打开新建弹窗时同步读取收敛默认供应商。失败只记录不提示——预取是
// 收敛的前置数据，失败时新建弹窗回退既有默认值（GPT 优先），行为退回 v8-D
// 之前，模型选择器自身的加载失败有各自的报错路径。
watch(
  capabilityDomain,
  (domain) => {
    if (!capabilityDomainIsMedia(domain)) return
    void prefetchMediaDomainModelAvailability({
      capabilityDomain: domain,
      isManagementView: isManagementView.value,
      systemAccountId: accountScopeParams.value?.systemAccountId
    }).catch((error) => { console.error(error) })
  },
  { immediate: true }
)

const {
  proxies,
  pools: proxyOptionPools,
  loading: proxyOptionsLoading,
  handleDropdown: handleProxyOptionsDropdown,
  handleSearch: handleProxyOptionsSearch
} = useAccountProxyOptions({
  errorMessage: '加载代理选项失败',
  // 账户表单代理字段 kind-aware（代理池设计 §8.2/§9.2）：同时拉取代理与代理池候选。
  kinds: ['profile', 'pool'],
  scope: () => ({
    // Only the currently edited form selection needs options backfill.
    // Account list rows already carry proxy display fields and must not
    // inflate selectedIds past the server cap of 20.
    selectedIds: [form.proxyProfileId],
    selectedPoolIds: [form.proxyPoolId]
  })
})
const {
  groups: filterGroupOptions,
  handleDropdown: handleFilterGroupOptionsDropdown,
  handleSearch: handleFilterGroupOptionsSearch,
  loading: filterGroupOptionsLoading,
  resetSearch: resetFilterGroupOptionsSearch
} = useAccountGroupOptions({
  allowGlobalManagement: true,
  errorMessage: '加载筛选分组选项失败',
  isManagementView: () => isManagementView.value,
  limit: 50,
  onMissingSelectedIds: (ids) => {
    const groupId = filters.groupId.trim()
    if (!groupId || !ids.includes(groupId)) return false
    filters.groupId = ''
    filters.group = undefined
    applyFilters()
    return true
  },
  scope: () => ({
    providerCode: filters.providerCode !== 'all' ? filters.providerCode : undefined,
    systemAccountId: isManagementView.value ? accountScopeParams.value?.systemAccountId : undefined,
    selectedIds: [filters.groupId]
  })
})
const {
  disabled: tagFilterDisabled,
  handleDropdown: handleFilterAccountTagDropdown,
  loading: filterAccountTagOptionsLoading,
  options: filterAccountTagOptions,
  reset: resetFilterAccountTagOptions
} = useAccountFilterTagOptions({
  accountScopeParams,
  isManagementView,
})

function handleAccountListLoaded(selectableAccountIds: Set<string>) {
  pruneSelection(selectableAccountIds)
  rememberAccountGroupLabels(accounts.value)
  syncFilterGroupSelection()
  if (modalOpen.value && !editingId.value) {
    ensureDefaultGroupSelected()
  }
}

async function loadData(options?: { append?: boolean; quiet?: boolean; forceOptions?: boolean; shouldApply?: () => boolean }) {
  closePriorityEditor()
  closeConcurrencyEditor()
  if (!options?.append) {
    clearBalanceDetailsCache()
  }
  await loadAccountListData(options)
}

function clearBalanceDetailsCache(accountId?: string): void {
  if (accountId) {
    const nextDetails = new Map(balanceDetails.value)
    nextDetails.delete(accountId)
    balanceDetails.value = nextDetails
    const nextErrors = new Map(balanceDetailsErrors.value)
    nextErrors.delete(accountId)
    balanceDetailsErrors.value = nextErrors
    const nextLoading = new Set(balanceDetailsLoadingIds.value)
    nextLoading.delete(accountId)
    balanceDetailsLoadingIds.value = nextLoading
    balanceDetailsRequests.delete(accountId)
    return
  }
  balanceDetails.value = new Map()
  balanceDetailsErrors.value = new Map()
  balanceDetailsLoadingIds.value = new Set()
  balanceDetailsRequests.clear()
}

async function reloadAccountPageAfterMutation(): Promise<boolean> {
  clearBalanceDetailsCache()
  return await reloadAccountPageAfterMutationInList()
}

function updateLoadedAccountRevision(accountId: string, configRevision: number): boolean {
  const changed = updateLoadedAccountRevisionInList(accountId, configRevision)
  if (changed) clearBalanceDetailsCache(accountId)
  return changed
}

async function refreshAccountMutationRows(mutation: AccountMutationResult): Promise<void> {
  markAccountMutation(mutation)
  if (mutation.authorizationInstancesAffected) {
    await reloadAccountPageAfterMutation()
    return
  }
  const ids = [mutation.id]
  let pageReloadRequired = false
  for (let offset = 0; offset < ids.length; offset += 200) {
    const chunk = ids.slice(offset, offset + 200)
    const result = isManagementView.value
      ? await api.accounts.list({ ...accountScopeParams.value, ids: chunk, page: 1, pageSize: chunk.length })
      : await api.myAccounts.list({ ids: chunk, page: 1, pageSize: chunk.length })
    if (result.items.length !== chunk.length) pageReloadRequired = true
    for (const account of result.items) {
      clearBalanceDetailsCache(account.id)
      pageReloadRequired = accountUpdateAffectsPageWindow(account) || pageReloadRequired
      if (!updateLoadedAccount(account)) pageReloadRequired = true
    }
  }
  if (pageReloadRequired) await reloadAccountPageAfterMutation()
}

function handleProviderFilterDropdown(open: boolean): void {
  if (!open) return
  void loadAccountOptions(accountScopeParams.value?.systemAccountId).catch((error) => {
    console.error(error)
    message.error('加载供应商筛选选项失败')
  })
}

function startPriorityEditor(accountId: string): void {
  closeConcurrencyEditor()
  editingPriorityAccountId.value = accountId
}

function closePriorityEditor(accountId?: string): void {
  if (accountId && editingPriorityAccountId.value !== accountId) return
  editingPriorityAccountId.value = undefined
}

function startConcurrencyEditor(accountId: string): void {
  closePriorityEditor()
  editingConcurrencyAccountId.value = accountId
}

function closeConcurrencyEditor(accountId?: string): void {
  if (accountId && editingConcurrencyAccountId.value !== accountId) return
  editingConcurrencyAccountId.value = undefined
}

function refreshData(): void {
  closePriorityEditor()
  closeConcurrencyEditor()
  refreshAccountList()
}

async function refreshMobileAccounts(): Promise<void> {
  closePriorityEditor()
  closeConcurrencyEditor()
  await refreshMobileAccountList()
}

async function refreshAccountBalance(accountId: string) {
  if (balanceRefreshingIds.value.has(accountId)) return
  balanceRefreshingIds.value = new Set(balanceRefreshingIds.value).add(accountId)
  try {
    const snapshot = isManagementView.value
      ? await api.accounts.refreshBalance(accountId, accountScopeParams.value)
      : await api.myAccounts.refreshBalance(accountId)
    updateLoadedAccountBalance(accountId, snapshot)
    const nextDetails = new Map(balanceDetails.value)
    nextDetails.delete(accountId)
    balanceDetails.value = nextDetails
    balanceDetailsRequests.delete(accountId)
    const detailLoading = new Set(balanceDetailsLoadingIds.value)
    detailLoading.delete(accountId)
    balanceDetailsLoadingIds.value = detailLoading
    const detailErrors = new Map(balanceDetailsErrors.value)
    detailErrors.delete(accountId)
    balanceDetailsErrors.value = detailErrors
    if (snapshot?.status === 'failed' || snapshot?.status === 'unsupported') {
      if (snapshot.status === 'unsupported') {
        message.warning(snapshot.errorMessage || '当前配置未找到可用余额接口')
      } else {
        message.error(snapshot.errorMessage || '余额查询失败')
      }
      return
    }
    message.success('余额已更新')
  } catch (error) {
    message.error(extractApiErrorMessage(error, '刷新上游余额失败'))
  } finally {
    const next = new Set(balanceRefreshingIds.value)
    next.delete(accountId)
    balanceRefreshingIds.value = next
  }
}

async function loadBalanceDetails(accountId: string): Promise<AccountBalanceDetails> {
  const cached = balanceDetails.value.get(accountId)
  if (cached) return cached
  const inFlight = balanceDetailsRequests.get(accountId)
  if (inFlight) return inFlight
  balanceDetailsLoadingIds.value = new Set(balanceDetailsLoadingIds.value).add(accountId)
  const nextErrors = new Map(balanceDetailsErrors.value)
  nextErrors.delete(accountId)
  balanceDetailsErrors.value = nextErrors
  const requestRef: { value?: Promise<AccountBalanceDetails> } = {}
  const request = (async (): Promise<AccountBalanceDetails> => {
    const isCurrentRequest = (): boolean => balanceDetailsRequests.get(accountId) === requestRef.value
    try {
      const details = isManagementView.value
        ? await api.accounts.balanceDetails(accountId, accountScopeParams.value)
        : await api.myAccounts.balanceDetails(accountId)
      if (isCurrentRequest()) {
        const nextDetails = new Map(balanceDetails.value)
        nextDetails.set(accountId, details)
        balanceDetails.value = nextDetails
        const errors = new Map(balanceDetailsErrors.value)
        errors.delete(accountId)
        balanceDetailsErrors.value = errors
      }
      return details
    } catch (error) {
      if (isCurrentRequest()) {
        const errors = new Map(balanceDetailsErrors.value)
        errors.set(accountId, extractApiErrorMessage(error, '余额明细加载失败'))
        balanceDetailsErrors.value = errors
      }
      throw error
    } finally {
      if (isCurrentRequest()) {
        const loading = new Set(balanceDetailsLoadingIds.value)
        loading.delete(accountId)
        balanceDetailsLoadingIds.value = loading
        balanceDetailsRequests.delete(accountId)
      }
    }
  })()
  requestRef.value = request
  balanceDetailsRequests.set(accountId, request)
  return request
}

function handleBalanceDetailsRequest(accountId: string): void {
  void loadBalanceDetails(accountId).catch(() => undefined)
}

async function saveAccountPriority(account: AccountListItem, priority: number): Promise<boolean> {
  if (!canEditAccount(account)) {
    message.warning('当前账户无权修改调度优先级')
    return false
  }
  if (!Number.isInteger(priority) || priority < 0) {
    message.warning('优先级必须是大于等于 0 的整数')
    return false
  }
  if (priority === account.priority) return true
  if (prioritySavingIds.value.has(account.id)) return false

  prioritySavingIds.value = new Set(prioritySavingIds.value).add(account.id)
  const scopeParams = accountOperationScopeParams(account, accountScopeParams.value)
  try {
    if (isAuthorizedAccount(account)) {
      const configRevision = Number(account.configRevision)
      if (!Number.isInteger(configRevision) || configRevision < 1) {
        message.warning('账户配置版本缺失，请刷新列表后重试')
        return false
      }
      const updated = isManagementView.value
        ? await api.accounts.updateAuthorizedDispatch(account.id, { priority, expectedConfigRevision: configRevision }, scopeParams)
        : await api.myAccounts.updateAuthorizedDispatch(account.id, { priority, expectedConfigRevision: configRevision })
      updateLoadedAccount(mergeAuthorizedDispatchMutation(account, updated))
    } else {
      const configRevision = Number(account.configRevision)
      if (!Number.isInteger(configRevision) || configRevision < 1) {
        message.warning('账户配置版本缺失，请刷新列表后重试')
        return false
      }
      const updated = isManagementView.value
        ? await api.accounts.update(account.id, { priority, expectedConfigRevision: configRevision }, scopeParams)
        : await api.myAccounts.update(account.id, { priority, expectedConfigRevision: configRevision })
      updateLoadedAccount({ ...account, priority, configRevision: updated.configRevision })
    }
    message.success('调度优先级已更新')
    return true
  } catch (error) {
    message.error(extractApiErrorMessage(error, '更新调度优先级失败'))
    return false
  } finally {
    const next = new Set(prioritySavingIds.value)
    next.delete(account.id)
    prioritySavingIds.value = next
  }
}

async function saveAccountConcurrency(
  account: AccountListItem,
  limits: { concurrencyLimit: number; rpmLimit: number }
): Promise<boolean> {
  if (!canEditAccount(account)) {
    message.warning('当前账户无权修改限频')
    return false
  }
  if (!Number.isInteger(limits.concurrencyLimit) || limits.concurrencyLimit < 1) {
    message.warning('并发上限必须是大于等于 1 的整数')
    return false
  }
  if (limits.concurrencyLimit > 9999) {
    message.warning('并发上限最大为 9999')
    return false
  }
  if (!Number.isInteger(limits.rpmLimit) || limits.rpmLimit < 0) {
    message.warning('每分钟请求上限必须是大于等于 0 的整数')
    return false
  }
  if (limits.rpmLimit > 9999) {
    message.warning('每分钟请求上限最大为 9999')
    return false
  }
  const concurrencyChanged = limits.concurrencyLimit !== account.concurrencyLimit
  const rpmChanged = limits.rpmLimit !== (account.rpmLimit ?? 0)
  if (!concurrencyChanged && !rpmChanged) return true
  if (concurrencySavingIds.value.has(account.id)) return false

  concurrencySavingIds.value = new Set(concurrencySavingIds.value).add(account.id)
  const scopeParams = accountOperationScopeParams(account, accountScopeParams.value)
  try {
    const configRevision = Number(account.configRevision)
    if (!Number.isInteger(configRevision) || configRevision < 1) {
      message.warning('账户配置版本缺失，请刷新列表后重试')
      return false
    }
    // 两个上限是一个整体控件，但 PATCH 只提交实际变化的字段；后端同时支持
    // concurrencyLimit 与 rpmLimit 的差量更新。授权实例走 authorized-dispatch
    // 白名单通道，后端校验不能超过源账户上限。
    if (isAuthorizedAccount(account)) {
      const payload: AuthorizedAccountDispatchPayload = { expectedConfigRevision: configRevision }
      if (concurrencyChanged) payload.concurrencyLimit = limits.concurrencyLimit
      if (rpmChanged) payload.rpmLimit = limits.rpmLimit
      const updated = isManagementView.value
        ? await api.accounts.updateAuthorizedDispatch(account.id, payload, scopeParams)
        : await api.myAccounts.updateAuthorizedDispatch(account.id, payload)
      updateLoadedAccount(mergeAuthorizedDispatchMutation(
        { ...account, concurrencyLimit: limits.concurrencyLimit, rpmLimit: limits.rpmLimit },
        updated
      ))
      message.success('限频已更新')
      return true
    }
    const payload: { expectedConfigRevision: number; concurrencyLimit?: number; rpmLimit?: number } = {
      expectedConfigRevision: configRevision
    }
    if (concurrencyChanged) payload.concurrencyLimit = limits.concurrencyLimit
    if (rpmChanged) payload.rpmLimit = limits.rpmLimit
    const updated = isManagementView.value
      ? await api.accounts.update(account.id, payload, scopeParams)
      : await api.myAccounts.update(account.id, payload)
    updateLoadedAccount({
      ...account,
      concurrencyLimit: limits.concurrencyLimit,
      rpmLimit: limits.rpmLimit,
      configRevision: updated.configRevision
    })
    message.success('限频已更新')
    return true
  } catch (error) {
    message.error(extractApiErrorMessage(error, '更新限频失败'))
    return false
  } finally {
    const next = new Set(concurrencySavingIds.value)
    next.delete(account.id)
    concurrencySavingIds.value = next
  }
}

async function queryBalanceFromEdit(): Promise<void> {
  if (balanceQueryTesting.value) return
  const balancePayload = buildAccountBalancePayload(form)
  if (!balancePayload?.balanceQueryConfig) return
  const account = currentDraftTestPayload()
  if (!account) {
    message.error('请先完善并检查当前账户配置')
    return
  }
  balanceQueryTesting.value = true
  try {
    const snapshot = isManagementView.value
      ? await api.accounts.testBalanceDraft({ account, balanceQueryConfig: balancePayload.balanceQueryConfig }, accountScopeParams.value)
      : await api.myAccounts.testBalanceDraft({ account, balanceQueryConfig: balancePayload.balanceQueryConfig })
    if (snapshot?.status === 'failed') {
      message.error(snapshot.errorMessage || '余额查询失败')
    } else if (snapshot) {
      const result = formatAccountBalance(snapshot)
      if (snapshot.status === 'unsupported') {
        message.warning(`余额查询完成：${result.text}`)
      } else {
        message.success(`余额查询成功：${result.text}`)
      }
    } else {
      message.error('余额查询没有返回结果')
    }
  } catch (error) {
    message.error(extractApiErrorMessage(error, '查询上游余额失败'))
  } finally {
    balanceQueryTesting.value = false
  }
}

const rawColumns = computed(() => buildAccountTableColumns(
  isManagementView.value,
  (field) => resolveAccountColumnSortOrder(accountSorts.value, field)
))
const columnStorageKey = computed(() => (isManagementView.value ? 'accounts:management' : 'accounts:self'))
const {
  managedColumns,
  columnSettings,
  updateColumnSettings,
  resetColumnSettings
} = useTableColumnSettings(columnStorageKey, rawColumns, {
  requiredKeys: ['name'],
  minVisible: 1
})
const tableScrollX = computed(() => accountTableScrollX(isManagementView.value))
const tableScrollY = computed(accountTableScrollY)

function handleAccountTableChange(...args: unknown[]): void {
  closePriorityEditor()
  closeConcurrencyEditor()
  if (tableChangeAction(args[3]) === 'sort') return
  void handleAccountTableChangeAndLoad(args[0])
}

function handleAccountSortChange(sorts: Parameters<typeof handleAccountListSortChange>[0]): void {
  closePriorityEditor()
  closeConcurrencyEditor()
  handleAccountListSortChange(sorts)
}

function tableChangeAction(value: unknown): string | undefined {
  return value && typeof value === 'object' && typeof (value as { action?: unknown }).action === 'string'
    ? (value as { action: string }).action
    : undefined
}

const accountById = computed(() => accountByIdMap(accounts.value))
const {
  batchDeleteConfirmLoading,
  batchDeleteConfirmOpen,
  batchDeleteTargets,
  clearSelectedAccountIds,
  clearSelection,
  closeBatchDeleteConfirm,
  confirmBatchDeleteWith,
  isAccountSelected,
  openBatchDeleteConfirm,
  pruneSelection,
  rowSelection,
  selectedAccounts,
  selectedDeletableAccountCount,
  toggleAccountSelection
} = useAccountSelectionActions({
  accounts
})
watch(() => authState.revision.value, () => {
  clearSelection()
})
const batchEditableAccounts = computed(() => selectedAccounts.value.filter(canBatchEditAccount))
const batchDisableTargets = computed(() => selectedAccounts.value
  .filter(canToggleAccountStatus)
  .filter((account) => account.status !== 'disabled'))
// 批量编辑对全部能力域开放：批量弹窗按域裁剪对话专属字段（检查模型/检查形态、
// 响应检查、请求覆盖），媒体域保留通用调度与模型配置。连接器目录投影失败时
// 批量弹窗同样不允许打开——域内可编辑字段与凭据规则都来自该投影（T258）。
const batchEditDisabled = computed(() => (
  selectedAccounts.value.length < 2
  || selectedAccounts.value.length > 100
  || batchEditableAccounts.value.length !== selectedAccounts.value.length
  || Boolean(connectorCatalogError.value)
))
const batchEditDisabledReason = computed(() => {
  if (selectedAccounts.value.length < 2) return '至少选择 2 个账户'
  if (selectedAccounts.value.length > 100) return '一次最多编辑 100 个账户'
  if (batchEditableAccounts.value.length !== selectedAccounts.value.length) {
    return '授权实例或无编辑权限账户不能批量编辑'
  }
  if (connectorCatalogError.value) return '连接器目录未就绪，暂不能批量编辑'
  return ''
})
const allLoadedAccountsSelected = computed(() => {
  const loadedSelectableCount = accounts.value.filter(canSelectAccountForBatch).length
  return loadedSelectableCount > 0 && selectedAccounts.value.length === loadedSelectableCount
})
const {
  exportAccounts,
  exportLoading
} = useAccountExportActions({
  accountScopeParams,
  accountSorts,
  capabilityDomain,
  filters,
  isManagementView,
  allLoadedAccountsSelected,
  selectedAccounts,
  systemAccounts
})
const draftApiKeyTestSnapshot = ref<DraftApiKeyTestSnapshot>()
const {
  groups,
  handleDropdown: handleGroupOptionsDropdown,
  handleSearch: handleGroupOptionsSearch,
  load: loadGroupOptions,
  loading: groupOptionsLoading,
  resetEditGroupOptions,
  resetSearch: resetGroupOptionsSearch,
  setEditGroupOptionScope
} = useAccountEditGroupOptions({
  accountScopeParams,
  isManagementView
})
const {
  accountErrorPolicyRules,
  inheritedErrorPolicyRules,
  accountResponseInspectionRules,
  accountAdvancedDetailLoaded,
  accountAdvancedDetailLoading,
  accountEditDetailLoading,
  accountApiKeyRuntimeDetails,
  accountApiKeyRuntimeLoading,
  apiKeyTestDetails,
  accountTagOptions,
  accountTagOptionsLoading,
  accountTypeChoices,
  authLoading,
  authResult,
  availableProviders,
  cloningSourceId,
  connectorCredentialFields,
  connectorCredentialFieldsError,
  connectorCredentialFieldsLoaded,
  connectorCredentialFieldsLoading,
  createScopeParams,
  lastValidationFailure,
  editingAccountDetail,
  editingAccountAdvancedDetail,
  editingId,
  editingAuthorizedAccount,
  ensureDefaultGroupSelected,
  form,
  generateOAuthUrl,
  deleteAccountTag,
  deletingAccountTagId,
  groupOptions,
  handleModalCancel,
  handleAccountTagOptionsDropdown,
  hasAccountType,
  isApiKeyForm,
  isAnthropicOAuthForm,
  isOAuthForm,
  isTokenCredentialForm,
  isOpenAIOAuthForm,
  mappingSourceModelOptions,
  mappingSourceModelOptionsTruncated,
  modalConfirmLoading,
  modalOkButtonProps,
  modalOpen,
  modalTitle,
  openAuthUrl,
  openClone,
  openCreate,
  openEdit,
  ensureAccountEditDetailLoaded,
  loadAdvancedAccountDetail,
  loadAccountApiKeyRuntimeDetails,
  loadCurrentProviderModelOptions,
  loadMappingSourceModelOptions,
  allProviderModelScopeParams,
  providerName,
  providerModelOptions,
  providerModelOptionsSettled,
  providerModelOptionsTruncated,
  strategyModelsLoading,
  currentDraftTestPayload,
  retryConnectorCredentialFields,
  saveAccount,
  selectAccountTypeChoice,
  selectedAccountTypeTitle,
  selectedProtocolProfile,
  selectedProvider,
  selectProvider,
  targetSystemAccountLabel
} = useAccountEditForm({
  accountScopeParams,
  accounts,
  capabilityDomain,
  connectorCatalogError,
  connectorCatalogLoading,
  ensureConnectorCatalog,
  extractApiErrorMessage,
  groupIdForAccount,
  groups,
  isManagementView,
  onCreateGuardSystemAccount: () => openFilterDrawerForSystemAccount('create'),
  ensureProviderDefinition,
  loadGroupOptions,
  loadData,
  refreshAccountMutationRows,
  providerDefinitions,
  providers,
  draftApiKeyTestSnapshot,
  systemAccountSelection: computed(() => filters.systemAccount),
  systemAccounts
})

function handleAccountModelOptionsOpen(open: boolean): void {
  if (!open) {
    clearAccountModelOptionsSearchTimer()
    return
  }
  void loadCurrentProviderModelOptions()
}

let modelCatalogSyncController: AbortController | undefined
let modelCatalogSyncRequestId = 0

function cancelAccountModelCatalogSync(): void {
  modelCatalogSyncRequestId += 1
  modelCatalogSyncController?.abort()
  modelCatalogSyncController = undefined
  modelCatalogSyncing.value = false
}

function currentModelCatalogDiscoveryPayload(): { account: AccountModelCatalogDiscoveryAccountPayload } | undefined {
  // revision 38 过渡入参收口：目录同步草稿改发 connectionPresetCode（registry
  // 唯一推导协议上下文）；后端严格拒绝 providerProtocolProfileId。表单默认值
  // 把 presetCode 与协议档案一并写入，guard 校验 preset 非空。
  if (!form.providerCode || !form.connectionPresetCode || !form.type) return undefined
  if (form.type === 'api_key' && (!form.baseUrl.trim() || !normalizedAccountApiKeys(form).length)) return undefined
  const credentials = buildAccountCredentials({
    form,
    currentCredentials: editingAccountDetail.value?.credentials ?? {},
    errorPolicyRules: accountErrorPolicyRules.value,
    responseInspectionRules: accountResponseInspectionRules.value
  })
  return {
    account: {
      providerCode: form.providerCode,
      connectionPresetCode: form.connectionPresetCode,
      type: form.type,
      credentials,
      name: form.name.trim() || undefined,
      groupId: form.groupId,
      proxyProfileId: form.proxyProfileId,
      // 目录同步载荷只接受具体名：通配支持项不是单条上游目录行，不参与同步种子。
      supportedModels: exactSupportedModelNames(form.supportedModels),
      healthCheckModel: form.healthCheckModel.trim() || undefined,
      healthCheckEndpointMode: form.healthCheckEndpointMode
    }
  }
}

function modelCatalogDiscoveryRequestKey(payload: { account: AccountModelCatalogDiscoveryAccountPayload } | undefined): string {
  return payload ? JSON.stringify(payload.account) : ''
}

function currentModelCatalogDiscoveryRequestKey(): string {
  return modelCatalogDiscoveryRequestKey(currentModelCatalogDiscoveryPayload())
}

async function refreshAccountModelCatalog(): Promise<void> {
  const payload = currentModelCatalogDiscoveryPayload()
  if (!payload) {
    message.error('请先填写 Base URL 和 API Key 后再同步')
    return
  }
  const requestKey = modelCatalogDiscoveryRequestKey(payload)
  const requestId = ++modelCatalogSyncRequestId
  modelCatalogSyncController?.abort()
  const controller = new AbortController()
  modelCatalogSyncController = controller
  modelCatalogSyncing.value = true
  try {
    const result = isManagementView.value
      ? await api.accounts.refreshModelCatalog(payload, accountScopeParams.value, { signal: controller.signal })
      : await api.myAccounts.refreshModelCatalog(payload, { signal: controller.signal })
    if (requestId !== modelCatalogSyncRequestId || requestKey !== currentModelCatalogDiscoveryRequestKey()) return
    // v8-C：新增模型合并前过域过滤（mode + 协议双层）——服务端按账户域目录
    // mode 过滤取回新增行的候选（selectedIds 携带 addedModels 以穿透 50 条
    // 窗口），再按当前协议档案过滤协议层；不在过滤后集合内的新增模型不合并。
    const allowedDomainOptions = await loadAccountProviderModelOptionsResource({
      isManagementView: isManagementView.value,
      providerCode: form.providerCode,
      scopeParams: allProviderModelScopeParams.value,
      modes: [...DOMAIN_MODEL_MODES[form.capabilityDomain]],
      selectedIds: result.addedModels
    })
    const allowedProtocolModels = new Set(providerModelsForProtocolProfile(
      allowedDomainOptions.data,
      selectedProtocolProfile.value,
      form.type,
      form.capabilityDomain
    ).map((option) => option.value))
    const allowedAddedModels = result.addedModels.filter((model) => allowedProtocolModels.has(model))
    // 新增目录模型按 exact 支持项合并；已有 prefix 通配声明保持原样。
    form.supportedModels = normalizeSupportedModelInputs([
      ...form.supportedModels,
      ...allowedAddedModels.map((model) => ({ model, matchMode: 'exact' as const }))
    ])
    // 推荐检查模型不在过滤后集合内时不自动选中（保持现有值）。
    if (!form.healthCheckModel.trim() && result.recommendedHealthCheckModel && allowedProtocolModels.has(result.recommendedHealthCheckModel)) {
      form.healthCheckModel = result.recommendedHealthCheckModel
    }
    message.success(allowedAddedModels.length
      ? `已新增 ${allowedAddedModels.length} 个上游支持模型，手动选择已保留`
      : '上游目录已同步，手动选择已保留')
  } catch (error) {
    if (requestId === modelCatalogSyncRequestId && !controller.signal.aborted) {
      message.error(extractApiErrorMessage(error, '同步上游模型失败'))
    }
  } finally {
    if (requestId === modelCatalogSyncRequestId) modelCatalogSyncing.value = false
  }
}

let accountModelOptionsSearchTimer: ReturnType<typeof setTimeout> | undefined

function clearAccountModelOptionsSearchTimer(): void {
  if (!accountModelOptionsSearchTimer) return
  clearTimeout(accountModelOptionsSearchTimer)
  accountModelOptionsSearchTimer = undefined
}

function handleAccountModelOptionsSearch(value: string): void {
  clearAccountModelOptionsSearchTimer()
  accountModelOptionsSearchTimer = setTimeout(() => {
    accountModelOptionsSearchTimer = undefined
    void loadCurrentProviderModelOptions(value)
  }, 250)
}

function handleMappingModelOptionsOpen(open: boolean): void {
  if (!open) {
    clearAccountModelOptionsSearchTimer()
    return
  }
  void loadMappingSourceModelOptions()
}

function handleMappingModelOptionsSearch(value: string): void {
  clearAccountModelOptionsSearchTimer()
  accountModelOptionsSearchTimer = setTimeout(() => {
    accountModelOptionsSearchTimer = undefined
    void loadMappingSourceModelOptions(value)
  }, 250)
}

// 供应商卡片墙全量计数（读时聚合）：打开创建弹窗时按当前域与可见范围拉取一次，
// 不再从已加载列表行归并（列表每页 20 行、受筛选影响，会少算）。
const providerAccountCounts = ref<Record<string, number>>({})
const providerAccountCountsLoading = ref(false)

async function loadProviderAccountCounts() {
  providerAccountCountsLoading.value = true
  try {
    const scope = isManagementView.value ? accountScopeParams.value : undefined
    const params = {
      domain: capabilityDomain.value,
      ...(scope?.systemAccountId ? { systemAccountId: scope.systemAccountId } : {})
    }
    providerAccountCounts.value = isManagementView.value
      ? await api.accounts.providerCounts(params)
      : await api.myAccounts.providerCounts(params)
  } catch (error) {
    message.error(extractApiErrorMessage(error, '加载供应商账户计数失败'))
  } finally {
    providerAccountCountsLoading.value = false
  }
}

watch(modalOpen, (open) => {
  if (open) {
    // 模型目录加载已移至 useAccountEditForm 的供应商 watch：此处按上一次表单
    // 残留的 providerCode 加载，会在编辑既有账户时多发一次错误请求。
    if (!editingId.value) void loadProviderAccountCounts()
    return
  }
  clearAccountModelOptionsSearchTimer()
  cancelAccountModelCatalogSync()
  resetEditGroupOptions()
})

watch(
  [
    () => modalOpen.value,
    () => editingId.value,
    currentModelCatalogDiscoveryRequestKey
  ],
  () => {
    if (!modalOpen.value) return
    cancelAccountModelCatalogSync()
  }
)

onBeforeUnmount(() => {
  clearAccountModelOptionsSearchTimer()
  cancelAccountModelCatalogSync()
})

watch(
  [
    () => modalOpen.value,
    () => form.providerCode,
    () => form.providerProtocolProfileId,
    () => form.groupId,
    () => createScopeParams.value?.systemAccountId,
    () => editingId.value,
    () => accountScopeParams.value?.systemAccountId
  ],
  () => {
    const activeAccount = editingId.value
      ? accountById.value.get(editingId.value)
      : undefined
    setEditGroupOptionScope({
      systemAccountId: isManagementView.value
        ? accountOperationSystemAccountId(activeAccount, createScopeParams.value) ?? ''
        : undefined,
      selectedIds: [form.groupId]
    })
    loadCreateWizardGroupOptions()
  },
  { immediate: true }
)

// 创建向导主动加载分组选项（编辑态仍按下拉打开时按需加载）：分组选项已无供应商
// 维度（W18），弹窗开启即拉取当前作用域可管理分组，配合 ensureDefaultGroupSelected
// 把默认/首个可用分组预选进表单，用户不必先点开下拉才能看到候选。groups 非空
// 说明当前作用域已加载（作用域切换会同步清空后重触发本 watch），跳过避免选后回填引发重复请求。
function loadCreateWizardGroupOptions(): void {
  if (!modalOpen.value || editingId.value) return
  if (groups.value.length) return
  void loadGroupOptions()
}
const {
  handleAccountTypeFilterChange,
  handleProviderFilterChange,
  handleSystemAccountFilterChange,
  rememberAccountGroupLabels,
  resetFilters,
  syncFilterGroupSelection
} = useAccountFilterInteractions({
  accounts,
  applyFilters,
  availableProviders,
  clearSelection,
  filterGroupOptions,
  filters,
  handleAccountListSystemAccountFilterChange,
  resetAccountListFilters,
  resetFilterAccountTagOptions,
  resetFilterGroupOptionsSearch,
  resetGroupOptionsSearch
})
const {
  activeSingleTestTask,
  closeTestModal,
  draftTestingAccountPayload,
  loadAccountTestModelOptions,
  openDraftTestModal: openDraftTestModalWithHealthCheckModel,
  openSavedDraftTestModal: openSavedDraftTestModalWithHealthCheckModel,
  openTestModal,
  runAccountTest,
  stopAccountTest,
  testEndpointModes,
  testForm,
  testKind,
  testModalOpen,
  testModelOptions,
  testModelOptionsTruncated,
  testModelsError,
  testModelsLoading,
  testModelsReady,
  testResult,
  testRunning,
  testingAccount,
  updateAccountTestModel
} = useAccountTestModal({
  accountScopeParams,
  isManagementView,
  draftApiKeyTestSnapshot,
  onDraftTestSuccess: (testedDraftPayload) => {
    const currentDraftPayload = currentDraftTestPayload()
    if (!currentDraftPayload || !sameDraftTestPayload(currentDraftPayload, testedDraftPayload)) return
    const nextStatus = statusAfterDraftTestSuccess(form.status)
    if (nextStatus === 'disabled') return
    form.status = nextStatus
    form.statusSelectionExplicit = true
  }
})
function openDraftTestModal(
  account: AccountSummary,
  draftPayload: AccountDraftTestAccountPayload
): void {
  const model = draftHealthCheckModel(draftPayload)
  openDraftTestModalWithHealthCheckModel(
    account,
    draftPayload,
    model,
    accountTestEndpointModesForModel(
      account,
      draftPayload,
      providerModelOptions.value.find((option) => option.value === model)
    )
  )
}
function openSavedDraftTestModal(
  account: AccountSummary,
  draftPayload: AccountDraftTestAccountPayload
): void {
  const model = draftHealthCheckModel(draftPayload)
  openSavedDraftTestModalWithHealthCheckModel(
    account,
    draftPayload,
    model,
    accountTestEndpointModesForModel(
      account,
      draftPayload,
      providerModelOptions.value.find((option) => option.value === model)
    )
  )
}
function draftHealthCheckModel(draftPayload: AccountDraftTestAccountPayload): string {
  const value = (draftPayload as AccountDraftTestAccountPayload & { healthCheckModel?: unknown }).healthCheckModel
  return typeof value === 'string' ? value.trim() : ''
}

function sameDraftTestPayload(left: AccountDraftTestAccountPayload, right: AccountDraftTestAccountPayload): boolean {
  return JSON.stringify(left) === JSON.stringify(right)
}
const {
  accountEditTestPreparing,
  testAccountFromEditModal
} = useAccountEditTestAction({
  accountAdvancedDetailLoaded,
  accountDetail: editingAccountDetail,
  accountScopeParams,
  accounts,
  authSessionId: computed(() => authResult.value?.sessionId),
  createScopeParams,
  editingAuthorizedAccount,
  editingId,
  ensureAccountEditDetailLoaded,
  ensureAdvancedAccountDetailLoaded: loadAdvancedAccountDetail,
  errorPolicyRules: accountErrorPolicyRules,
  form,
  mappingSourceModelOptions,
  mappingUpstreamModelOptions: providerModelOptions,
  openDraftTestModal,
  openSavedDraftTestModal,
  openTestModal,
  providers: availableProviders,
  responseInspectionRules: accountResponseInspectionRules,
  selectedProtocolProfile
})
const accountEditTestLoading = computed(() => accountEditTestPreparing.value || testRunning.value)
const accountEditTestButtonDisabled = computed(() => accountEditTestLoading.value)
const {
  openTrafficMigration,
  saveTrafficMigration,
  trafficMigrationForm,
  trafficMigrationModalOpen,
  trafficMigrationSaving,
  trafficMigrationSourceAccount,
  trafficMigrationTargetOptions
} = useAccountTrafficMigration({
  accountScopeParams,
  accounts,
  extractApiErrorMessage,
  groupIdForAccount,
  groupNameForAccount,
  isManagementView,
  loadData
})
const {
  closeReauthorizeModal,
  generateReauthorizeOAuthUrl,
  openReauthorizeAuthUrl,
  openReauthorizeModal,
  reauthorizeAuthLoading,
  reauthorizeAuthResult,
  reauthorizeForm,
  reauthorizeModalOpen,
  reauthorizeSaving,
  reauthorizingAccount,
  saveReauthorize
} = useAccountReauthorize({
  accountScopeParams,
  extractApiErrorMessage,
  isManagementView,
  loadData,
  updateLoadedAccountRevision
})
const {
  batchRestoreSelected,
  batchSetStatus
} = useAccountBatchActions({
  accountScopeParams,
  clearSelection,
  isManagementView,
  reloadAccountPageAfterMutation,
  selectedAccounts,
  updateLoadedAccountRevision
})
const {
  handleAccountMenuClick
} = useAccountMenuActions({
  accountScopeParams,
  extractApiErrorMessage,
  isManagementView,
  loadData,
  markAccountMutation,
  reloadAccountPageAfterMutation,
  openReauthorizeModal,
  openTestModal,
  openTrafficMigration,
  updateLoadedAccount,
  updateLoadedAccountRevision
})
const {
  batchDeleteSelected,
  removeAccount
} = useAccountRemovalActions({
  accountById,
  accounts,
  accountScopeParams,
  clearSelection,
  extractApiErrorMessage,
  isManagementView,
  loadData,
  pruneSelection,
  removeLoadedAccount
})
const proxyByIdMapRef = computed(() => proxyByIdMap(proxies.value))

const proxyOptions = computed(() => buildProxyOptions(proxies.value))
const proxyById = (proxyProfileId?: string) => proxyProfileId ? proxyByIdMapRef.value.get(proxyProfileId) : undefined
const accountBaseUrlPlaceholder = computed(() => (
  selectedProtocolProfile.value?.baseUrl || selectedProvider.value?.baseUrl || 'https://api.openai.com/v1'
))

function groupIdForAccount(accountId: string) {
  return accountById.value.get(accountId)?.boundGroupId
}

function groupNameForAccount(accountId: string) {
  const account = accountById.value.get(accountId)
  if (!account) return undefined
  return account.boundGroupName ?? groupLabelForId(account.boundGroupId)
}

async function copyText(value: string) {
  await copyTextToClipboard(value)
}

async function confirmBatchDelete() {
  await confirmBatchDeleteWith(batchDeleteSelected)
}

function openBatchDisableConfirm(): void {
  if (!batchDisableTargets.value.length) {
    message.warning('所选账户里没有可停用的账户')
    return
  }
  batchDisableConfirmOpen.value = true
}

async function confirmBatchDisable(): Promise<void> {
  if (batchDisableConfirmLoading.value) return
  batchDisableConfirmLoading.value = true
  try {
    await batchSetStatus('disabled')
    batchDisableConfirmOpen.value = false
  } finally {
    batchDisableConfirmLoading.value = false
  }
}

// 「未选系统账户」guard 拦截创建/导入时，直接打开筛选抽屉引导用户选择系统账户
//（手机端系统账户选择藏在筛选抽屉里，光靠 toast 无法指路）。
// 记住拦截意图：抽屉关闭且已选出系统账户时自动继续创建/导入，避免“选完还要再点一次”的断头流程；
// 用户手动打开抽屉（无意图）或未选账户就关闭时均不接续。
const filterDrawerOpen = ref<boolean | undefined>(undefined)
const pendingGuardIntent = ref<'create' | 'import' | undefined>(undefined)

function openFilterDrawerForSystemAccount(intent: 'create' | 'import') {
  pendingGuardIntent.value = intent
  filterDrawerOpen.value = true
}

watch(filterDrawerOpen, (next) => {
  if (next !== false || !pendingGuardIntent.value) return
  const intent = pendingGuardIntent.value
  pendingGuardIntent.value = undefined
  if (!accountScopeParams.value?.systemAccountId) return
  if (intent === 'create') openCreate()
  else importModalOpen.value = true
})

function openImportModal() {
  if (isManagementView.value && !accountScopeParams.value?.systemAccountId) {
    message.warning('请先选择目标系统账户，再导入 AI 账户')
    openFilterDrawerForSystemAccount('import')
    return
  }
  importModalOpen.value = true
}

async function handleImportCompleted() {
  clearSelectedAccountIds()
  await loadData({ forceOptions: true })
}

function openBatchEdit(): void {
  if (batchEditDisabled.value) {
    message.warning(batchEditDisabledReason.value)
    return
  }
  batchEditOpen.value = true
}

async function handleBatchEditSaved(result: AccountBatchEditResult): Promise<void> {
  for (const item of result.items) updateLoadedAccountRevision(item.id, item.configRevision)
  clearSelection()
  await reloadAccountPageAfterMutation()
}

onMounted(() => {
  void loadData()
})
</script>

<style scoped>
.accounts-page-card {
  border: 1px solid var(--juhe-border);
  border-radius: 16px;
  box-shadow: 0 10px 28px rgba(34, 40, 43, 0.04);
}

.accounts-connector-catalog-alert {
  margin-bottom: 16px;
}

.credential-cell {
  display: inline-block;
  max-width: 240px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: bottom;
}

.secret-cell {
  width: 100%;
}

.secret-input {
  width: calc(100% - 64px);
  font-family: Consolas, 'Courier New', monospace;
}

.form-help {
  margin-top: 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.notes-cell {
  display: inline-block;
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: bottom;
}

.account-form {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.form-section {
  padding: 16px;
  border: 1px solid var(--juhe-border);
  border-radius: 16px;
  background: var(--juhe-surface);
}

.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

.form-alert {
  border-radius: 12px;
}

@media (max-width: 992px) {
  .form-grid {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 900px) {
  .form-grid {
    grid-template-columns: 1fr;
  }
}
</style>
