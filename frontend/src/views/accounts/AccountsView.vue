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
      v-if="!familyManageDetail"
      v-model:filter-drawer-open="filterDrawerOpen"
      :active-filter-count="activeAdvancedFilterCount"
      :export-loading="exportLoading"
      :filters="filters"
      :group-filter-disabled="false"
      :group-options="filterGroupOptions"
      :group-options-loading="filterGroupOptionsLoading"
      :is-management-view="isManagementView"
      :providers="providers"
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
      @update:model-prefix="handleModelPrefixFilterChange"
      @update:status="filters.status = $event"
      @update:system-account-id="filters.systemAccountId = $event"
      @update:system-account-selection="filters.systemAccount = $event"
      @update:tag-ids="filters.tagIds = $event"
      @update:tag-selections="filters.tagSelections = $event"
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
      v-if="!familyManageDetail"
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
      :accounts="batchEditTargets"
      :capability-domain="capabilityDomain"
      :is-management-view="isManagementView"
      :providers="availableProviders"
      :proxy-pools="proxyOptionPools"
      :proxy-options-loading="proxyOptionsLoading"
      @proxy-options-dropdown="handleProxyOptionsDropdown"
      @proxy-options-search="handleProxyOptionsSearch"
      :scope-params="accountScopeParams"
      :tags="accountTagOptions"
      @saved="handleBatchEditSaved"
    />

    <AccountFamilyEditModal
      v-if="familyBatchOpen"
      :open="familyBatchOpen"
      :batch-count="familyBatchTargets.length"
      :family="familyBatchDetail"
      :saving="familyBatchSaving"
      :group-options="groupOptions"
      :providers="availableProviders"
      :is-management-view="isManagementView"
      :system-account-id="familyBatchTargets[0]
        ? accountOperationSystemAccountId(familyBatchTargets[0], accountScopeParams)
        : undefined"
      @close="familyBatchOpen = false"
      @batch-save="saveFamilyBatch"
      @group-options-dropdown="openFamilyGroupOptions"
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

    <div v-if="familyManageDetail" class="family-manage">
      <div class="family-manage-header">
        <div class="family-manage-heading">
          <a-button type="text" @click="closeFamilyManage">
            <ArrowLeftOutlined />
            返回账户列表
          </a-button>
          <div class="family-manage-title">
            <TeamOutlined />
            <span>{{ familyManageDetail.name }}</span>
            <AccountFamilyStatusTag v-if="familyManageRow" :account="familyManageRow" />
          </div>
        </div>
        <a-button type="primary" @click="openFamilyMemberAdd">
          <PlusOutlined />
          添加账户
        </a-button>
      </div>
      <AccountList
        :accounts="familyMemberAccounts"
        :balance-refreshing-ids="balanceRefreshingIds"
        :can-clone="canCloneAccount"
        :can-delete="canDeleteAccount"
        :can-edit="canEditAccount"
        :can-select="canSelectFamilyMember"
        :columns="familyMemberColumns"
        :editing-concurrency-account-id="editingConcurrencyAccountId"
        :editing-priority-account-id="editingPriorityAccountId"
        :empty-description="familyMemberEmptyDescription"
        :group-name="accountGroupNameForRow"
        :has-active-filters="false"
        :is-management-view="isManagementView"
        :is-selected="isAccountSelected"
        :loading="familyMembersLoading"
        :loading-more="false"
        :menu-items="accountMenuItemsForRow"
        :mobile-accounts="familyMemberAccounts"
        :mobile-has-more="false"
        :pagination="familyMemberPagination"
        :refreshing="false"
        :save-concurrency="saveFamilyMemberConcurrency"
        :save-priority="saveFamilyMemberPriority"
        :table-scroll-x="tableScrollX"
        :table-scroll-y="tableScrollY"
        @cancel-priority-edit="closePriorityEditor"
        @cancel-concurrency-edit="closeConcurrencyEditor"
        @delete="handleFamilyMemberDelete"
        @edit="handleAccountEdit"
        @menu-click="handleFamilyMemberMenuClick"
        @refresh-balance="refreshAccountBalance"
        @sort-change="handleFamilyMemberSortChange"
        @start-priority-edit="startPriorityEditor"
        @start-concurrency-edit="startConcurrencyEditor"
        @test="openTestModal"
      />
    </div>

    <AccountList
      v-if="!familyManageDetail"
      :accounts="displayAccounts"
      :can-clone="canCloneAccount"
      :can-delete="canDeleteAccount"
      :can-edit="canEditAccount"
      :can-select="canSelectAccountForBatch"
      :columns="accountListLayout.columns"
      :editing-concurrency-account-id="editingConcurrencyAccountId"
      :editing-priority-account-id="editingPriorityAccountId"
      :group-name="accountGroupNameForRow"
      :has-active-filters="Boolean(filters.keyword.trim()) || activeAdvancedFilterCount > 0"
      :is-management-view="isManagementView"
      :is-selected="isAccountSelected"
      :loading="loading"
      :loading-more="mobileLoadingMore"
      :menu-items="accountMenuItemsForRow"
      :mobile-accounts="displayMobileAccounts"
      :mobile-has-more="mobileHasMoreAccounts"
      :pagination="accountTablePagination"
      :refreshing="mobileRefreshing"
      :row-selection="rowSelection"
      :save-concurrency="saveAccountConcurrency"
      :save-priority="saveAccountPriority"
      :table-scroll-x="accountListLayout.scrollX"
      :table-scroll-y="tableScrollY"
      :balance-refreshing-ids="balanceRefreshingIds"
      @change="handleAccountTableChange"
      @cancel-priority-edit="closePriorityEditor"
      @cancel-concurrency-edit="closeConcurrencyEditor"
      @clone="openClone"
      @delete="handleAccountDelete"
      @edit="handleAccountEdit"
      @members="openFamilyManage"
      @menu-click="handleAccountMenuClickWithFamily"
      @mobile-load-more="loadMoreMobileAccounts"
      @mobile-refresh="refreshMobileAccounts"
      @health-updated="updateLoadedAccount"
      @refresh-balance="refreshAccountBalance"
      @sort-change="handleAccountSortChange"
      @start-priority-edit="startPriorityEditor"
      @start-concurrency-edit="startConcurrencyEditor"
      @test="openTestModal"
      @toggle-selection="toggleAccountSelection"
    />
    <AccountFamilyEditModal
      :open="familyEditOpen"
      :family="familyEditDetail"
      :saving="familyEditSaving"
      :group-options="familyEditGroupOptions"
      :providers="availableProviders"
      :is-management-view="isManagementView"
      :system-account-id="familyEditSystemAccountId"
      @close="familyEditOpen = false"
      @save="saveFamilyEdit"
      @group-options-dropdown="openFamilyGroupOptions"
    />
    <AccountFamilyMemberAddModal
      :open="familyMemberAddOpen"
      :saving="familyMemberAddSaving"
      @close="familyMemberAddOpen = false"
      @submit="submitFamilyMemberAdd"
    />
    <AccountFamilyTrafficMigrationModal
      :open="familyMigrateOpen"
      :family="familyMigrateFamily"
      :target-options="familyMigrateTargetOptions"
      :target-searching="familyMigrateTargetSearching"
      @close="closeFamilyMigrate"
      @search="handleFamilyMigrateTargetSearch"
      @submit="submitFamilyMigrate"
    />

    <AccountTestModal
      v-if="testModalOpen"
      v-model:open="testModalOpen"
      :chat-targets="chatTargets"
      :model="testForm.model"
      :account="testingAccount"
      :active-task="activeSingleTestTask"
      :run-observed-running-at-ms="activeRunObservedRunningAtMs"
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
      v-model:account-enabled="accountEnabled"
      v-model:error-policy-rules="accountErrorPolicyRules"
      :inherited-error-policy-rules="inheritedErrorPolicyRules"
      v-model:response-inspection-rules="accountResponseInspectionRules"
      :protocol-choices="protocolChoices"
      :capability-domain="capabilityDomain"
      :validation-failure="lastValidationFailure"
      :authorized-editing="editingAuthorizedAccount"
      :base-url-placeholder="accountBaseUrlPlaceholder"
      :balance-query-can-run="form.balanceQueryEnabled"
      :balance-query-loading="balanceQueryTesting"
      :confirm-loading="modalConfirmLoading"
      :credential-title="selectedProtocolTitle"
      :editing="Boolean(editingId)"
      :family-member="editingFamilyMember"
      :cloning="Boolean(cloningSourceId)"
      :ordinary-chat-form="ordinaryChatForm"
      :account-detail="editingAccountDetail"
      :account-advanced-detail="editingAccountAdvancedDetail"
      :advanced-loaded="accountAdvancedDetailLoaded"
      :advanced-loading="accountAdvancedDetailLoading"
      :batch-create-supported="!editingId && !cloningSourceId && isManagementView"
      :form="form"
      :group-options="groupOptions"
      :group-options-loading="groupOptionsLoading"
      :tag-options="accountTagOptions"
      :tag-options-loading="accountTagOptionsLoading"
      :deleting-tag-id="deletingAccountTagId"
      :has-account-identity="hasAccountIdentity"
      :is-api-key-form="isApiKeyForm"
      :is-management-view="isManagementView"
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
      :proxy-pools="proxyOptionPools"
      :proxy-options-loading="proxyOptionsLoading"
      :protocol-face-options="accountProtocolFaceOptions"
      :domain-protocol-options="domainProtocolOptions"
      :domain-protocol-locked="domainProtocolLocked"
      :domain-protocol-loading="domainProtocolLoading"
      :domain-protocol-value="currentDomainProtocolCode"
      :base-url-kept-by-protocol-switch="baseUrlKeptByProtocolSwitch"
      :selected-protocol-profile="selectedProtocolProfile"
      :selected-provider="selectedProvider"
      :test-button-disabled="accountEditTestButtonDisabled"
      :test-loading="accountEditTestLoading"
      :title="modalTitle"
      @proxy-options-dropdown="handleProxyOptionsDropdown"
      @proxy-options-search="handleProxyOptionsSearch"
      @cancel="handleModalCancel"
      @delete-tag="deleteAccountTag"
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
      @select-protocol-choice="selectProtocolChoice"
      @select-domain-protocol="selectDomainProtocol"
      @update-protocols="updateAccountProtocols"
      @update-test-protocol="updateAccountTestProtocol"
      @test="testAccountFromEditModal"
      @tag-options-dropdown="handleAccountTagOptionsDropdown"
    />

    <AccountTrafficMigrationModal
      v-if="trafficMigrationModalOpen"
      v-model:open="trafficMigrationModalOpen"
      v-model:mode="trafficMigrationMode"
      v-model:source-status="trafficMigrationForm.sourceStatus"
      v-model:target-account-id="trafficMigrationForm.targetAccountId"
      v-model:target-account="trafficMigrationForm.targetAccount"
      :inbound-available="trafficInboundAvailable"
      :saving="trafficMigrationSaving"
      :source-account="trafficMigrationSourceAccount"
      :target-options="trafficMigrationTargetOptions"
      :target-searching="trafficMigrationTargetSearching"
      @search="handleTrafficMigrationTargetSearch"
      @save="submitTrafficMigration"
    />
  </a-card>
</template>

<script setup lang="ts">
import { ArrowLeftOutlined, PlusOutlined, TeamOutlined } from '@ant-design/icons-vue'
import { Modal } from 'ant-design-vue'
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
import { accountOperationScopeParams, accountOperationSystemAccountId } from './accountOperationScope'
import type {
  AccountBatchEditResult,
  AccountFamilyBatchUpdatePayload,
  AccountFamilyDetail,
  AccountFamilyUpdatePayload,
  AccountListItem,
  AccountMutationResult,
  AccountSummary
} from '@/types/domain'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountSavePayload } from './accountSavePayload'
import AccountBatchDisableConfirmModal from './AccountBatchDisableConfirmModal.vue'
import AccountBatchDeleteConfirmModal from './AccountBatchDeleteConfirmModal.vue'
import AccountBatchToolbar from './AccountBatchToolbar.vue'
import AccountEditModal from './AccountEditModal.vue'
import AccountFamilyEditModal from './AccountFamilyEditModal.vue'
import AccountFamilyMemberAddModal from './AccountFamilyMemberAddModal.vue'
import AccountFamilyStatusTag from './AccountFamilyStatusTag.vue'
import AccountFamilyTrafficMigrationModal from './AccountFamilyTrafficMigrationModal.vue'
import AccountFilterToolbar from './AccountFilterToolbar.vue'
import AccountList from './AccountList.vue'
import {
  accountByIdMap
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
  normalizeAccountTableSorts,
  withAccountTableSortOrder
} from './accountTableColumns'
import { ACCOUNT_CAPABILITY_DOMAINS, DOMAIN_MODEL_MODES, accountUsesConnectionTest, type AccountCapabilityDomain } from './accountCapabilityDomains'
import { extractApiKeysFromText } from './apiKeyPaste'
import { profileDefaultBaseUrlForDomain } from './accountConnectorProviderDefinitions'
import { providerModelsForProtocolProfile } from './accountEditFormPayload'
import { exactSupportedModelNames, normalizeSupportedModelInputs } from './accountSupportedModels'
import { loadAccountProviderModelOptionsResource } from './useAccountProviderModelOptions'
import {
  accountFamilyMenuItems,
  accountMenuItems,
  canBatchEditAccount,
  canToggleAccountStatus,
  canCloneAccount,
  canDeleteAccount,
  canEditAccount,
  canSelectAccountForBatch,
  isFamilyAccount
} from './accountRules'
import { sortFamilyMemberRows } from './accountFamilyMemberSort'
import { rememberAccountProxyLabel } from './accountProxyDisplay'
import {
  ACCOUNT_FAMILY_FALLBACK_CONFIRMATION
} from './accountFamilySharedConfig'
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
import { mergeAuthorizedDispatchMutation, replaceAccountBalanceSnapshot } from './accountListMutations'
import type { AuthorizedAccountDispatchPayload } from '@/api/domains/accounts'
import type { AccountListSortParam } from '@/api/client'
import { buildAccountBalancePayload, formatAccountBalance } from './accountBalanceQuery'
import { accountHistoryNotice, accountRemovalNotice } from './accountRemovalMessages'
import { useAccountRemovalActions } from './useAccountRemovalActions'
import { useAccountSelectionActions } from './useAccountSelectionActions'
import { useAccountTestModal } from './useAccountTestModal'
import { useAccountTrafficMigration } from './useAccountTrafficMigration'
import { accountTestEndpointModesForModel } from './accountEndpointModes'
import { statusAfterDraftTestSuccess } from './accountDraftTestStatus'
import { buildAccountCredentials } from './accountCredentials'

const AccountImportModal = defineAsyncComponent(() => import('./AccountImportModal.vue'))
const AccountBatchEditModal = defineAsyncComponent(() => import('./AccountBatchEditModal.vue'))
const AccountTestModal = defineAsyncComponent(() => import('./AccountTestModal.vue'))
const AccountTrafficMigrationModal = defineAsyncComponent(() => import('./AccountTrafficMigrationModal.vue'))

const importModalOpen = ref(false)
const batchEditOpen = ref(false)
// 父子混选批量编辑：父行与独立账户字段集不同，按先独立账户、后父账户两次提交，
// 两次都只写各自支持的字段并分别汇总成功/跳过（设计 §13.5）。
const familyBatchOpen = ref(false)
const familyBatchSaving = ref(false)
const familyEditSaving = ref(false)
const familyBatchDetail = ref<AccountFamilyDetail>()
const familyBatchTargets = ref<AccountListItem[]>([])
const pendingFamilyBatchTargets = ref<AccountListItem[]>([])
// 父子混选且独立账户只有 1 个时，账户批量编辑端点（最少 2 个）无法承接：
// 先完成父账户阶段，保存成功后再打开该独立账户的普通编辑弹窗。
const pendingFamilyBatchIndependentEdit = ref<AccountListItem[]>([])
watch(familyBatchOpen, (open) => {
  if (!open) pendingFamilyBatchIndependentEdit.value = []
})
// 取消账户批量编辑时放弃未执行的父账户阶段；保存成功后由 handleBatchEditSaved 先消费 pending。
watch(batchEditOpen, (open) => {
  if (!open) pendingFamilyBatchTargets.value = []
})
const balanceRefreshingIds = ref(new Set<string>())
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

// 当前能力域（M2 域拆分）：来自 route.meta.capabilityDomain，六域路由共用本视图；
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

// 父子账户（设计 §15 P5）：服务端主列表直接返回 rowType=family 父行与独立账户，
// 子账户默认不返回；成员页、父详情、父编辑与族级操作全部走 account-families 端点。
const displayAccounts = computed(() => filteredAccounts.value)
const displayMobileAccounts = computed(() => mobileVisibleAccounts.value)
const familyManageId = ref<string>()
const familyManageDetail = ref<AccountFamilyDetail>()
const familyMembers = ref<AccountListItem[]>([])
const familyMembersLoading = ref(false)
const familyManageRow = computed<AccountListItem | undefined>(() => (familyManageId.value
  ? accounts.value.find((item) => item.id === familyManageId.value && item.rowType === 'family')
  : undefined))
// 成员页的列排序在页面内完成（成员上限 20）：可排序字段与方向语义同主列表，但不改
// 主列表的服务端排序状态；每次进入成员页回到默认的优先级升序。
const familyMemberSorts = ref<AccountListSortParam[]>([{ field: 'priority', order: 'asc' }])
const familyMemberAccounts = computed<AccountListItem[]>(() => (
  sortFamilyMemberRows(familyMembers.value, familyMemberSorts.value)
))
const familyMemberPagination = computed(() => ({
  current: 1,
  pageSize: Math.max(1, familyMemberAccounts.value.length),
  total: familyMemberAccounts.value.length,
  showSizeChanger: false,
  showQuickJumper: false,
  hideOnSinglePage: true
}))
// 成员页右上角提供新增入口（2026-12-12 用户裁决）：只填 API Key 与调度参数，
// 其余共享配置由父层自动继承；最少保留一个子账户，最后一个删除时父账户一并删除。
const familyMemberEmptyDescription = '该父账户下还没有子账户。'
const familyMemberAddOpen = ref(false)
const familyMemberAddSaving = ref(false)
const familyEditOpen = ref(false)
const familyEditId = ref<string>()
const familyEditDetail = ref<AccountFamilyDetail>()
const familyEditRow = computed<AccountListItem | undefined>(() => (familyEditId.value
  ? accounts.value.find((item) => item.id === familyEditId.value)
  : undefined))
// 父编辑沿用账户编辑的分组选项（懒加载）：打开下拉前按当前系统账户作用域加载；
// 选项未加载时用列表行回填的分组标签补位，避免下拉显示裸 ID。
const familyEditGroupOptions = computed(() => {
  const base = groupOptions.value
  const groupId = familyEditDetail.value?.groupId
  if (!groupId || base.some((item) => item.value === groupId)) return base
  return [{ label: groupLabelForId(groupId) ?? groupId, value: groupId }, ...base]
})

function openFamilyGroupOptions(open: boolean): void {
  if (!open) return
  setEditGroupOptionScope({
    systemAccountId: isManagementView.value ? accountScopeParams.value?.systemAccountId ?? '' : undefined,
    selectedIds: familyEditDetail.value?.groupId ? [familyEditDetail.value.groupId] : []
  })
  void loadGroupOptions()
}

// 父编辑共享配置的选项作用域：取族行自身绑定的归属系统账户；列表行缺失时回退
// 到页面级作用域（与普通账户编辑一致）。
const familyEditSystemAccountId = computed<string | undefined>(() => (
  familyEditRow.value
    ? accountOperationSystemAccountId(familyEditRow.value, accountScopeParams.value)
    : accountScopeParams.value?.systemAccountId
))

const familyMigrateOpen = ref(false)
const familyMigrateId = ref<string>()
const familyMigrateFamily = ref<AccountFamilyDetail>()
const familyMigrateSearchRows = ref<AccountListItem[]>([])
const familyMigrateTargetSearching = ref(false)
let familyMigrateSearchSeq = 0
let familyMigrateSearchTimer: number | undefined
// 整族迁出的目标是同分组的真实可调度独立账户：迁入的是真实会话，目标必须真实存在。
// 当前已加载页 + 关键字跨页搜索结果合并去重，避免要求用户先翻到目标所在页。
const familyMigrateCandidateRows = computed(() => {
  const seen = new Set(accounts.value.map((row) => row.id))
  return [
    ...accounts.value,
    ...familyMigrateSearchRows.value.filter((row) => !seen.has(row.id))
  ]
})
const familyMigrateTargetOptions = computed(() => {
  const family = familyMigrateFamily.value
  if (!family?.groupId) return []
  return familyMigrateCandidateRows.value
    .filter((row) => !isFamilyAccount(row)
      && row.status === 'active'
      && row.schedulable
      && row.boundGroupId === family.groupId)
    .map((row) => ({ label: row.name, value: row.id }))
})

async function searchFamilyMigrateTargets(keyword = ''): Promise<void> {
  const family = familyMigrateFamily.value
  if (!family?.groupId) return
  const seq = ++familyMigrateSearchSeq
  familyMigrateTargetSearching.value = true
  try {
    const params = {
      keyword: keyword.trim() || undefined,
      groupId: family.groupId,
      schedulable: 'enabled' as const,
      page: 1,
      pageSize: 50
    }
    const result = isManagementView.value
      ? await api.accounts.list({ ...accountScopeParams.value, ...params })
      : await api.myAccounts.list(params)
    if (seq !== familyMigrateSearchSeq) return
    familyMigrateSearchRows.value = result.items.filter((row) => !isFamilyAccount(row))
  } catch (error) {
    if (seq !== familyMigrateSearchSeq) return
    console.error(error)
    message.error('目标账户加载失败')
  } finally {
    if (seq === familyMigrateSearchSeq) familyMigrateTargetSearching.value = false
  }
}

function handleFamilyMigrateTargetSearch(keyword: string): void {
  clearFamilyMigrateSearchTimer()
  familyMigrateSearchTimer = window.setTimeout(() => {
    familyMigrateSearchTimer = undefined
    void searchFamilyMigrateTargets(keyword)
  }, 250)
}

function clearFamilyMigrateSearchTimer(): void {
  if (familyMigrateSearchTimer !== undefined) {
    window.clearTimeout(familyMigrateSearchTimer)
    familyMigrateSearchTimer = undefined
  }
}

function resetFamilyMigrateSearch(): void {
  familyMigrateSearchSeq += 1
  familyMigrateSearchRows.value = []
  familyMigrateTargetSearching.value = false
  clearFamilyMigrateSearchTimer()
}

function closeFamilyMigrate(): void {
  familyMigrateOpen.value = false
  resetFamilyMigrateSearch()
}

function familyScopeFor(familyId: string) {
  const row = accounts.value.find((item) => item.id === familyId)
  return row
    ? accountOperationScopeParams(row, accountScopeParams.value)
    : accountScopeParams.value
}

async function fetchFamilyDetail(familyId: string): Promise<AccountFamilyDetail | undefined> {
  try {
    return await api.accounts.familyDetail(familyId, familyScopeFor(familyId))
  } catch (error) {
    message.error(extractApiErrorMessage(error, '读取父账户失败'))
    return undefined
  }
}

async function loadFamilyMembers(familyId: string): Promise<void> {
  familyMembersLoading.value = true
  try {
    const result = await api.accounts.familyMembers(familyId, familyScopeFor(familyId))
    // 成员页已关闭或切换到其他父账户时，丢弃迟到的成员响应。
    if (familyManageId.value !== familyId) return
    familyMembers.value = result.items
  } catch (error) {
    message.error(extractApiErrorMessage(error, '读取子账户失败'))
  } finally {
    familyMembersLoading.value = false
  }
}

async function refreshFamilyManage(id = familyManageId.value): Promise<void> {
  if (!id) return
  const detail = await fetchFamilyDetail(id)
  if (!detail) return
  familyManageDetail.value = detail
  await loadFamilyMembers(id)
}

function updateFamilyMemberRow(accountId: string, patch: Partial<AccountListItem>): void {
  familyMembers.value = familyMembers.value.map((item) => (
    item.id === accountId ? { ...item, ...patch } : item
  ))
}

// 成员页不提供行选择（2026-12-12 用户裁决）：子账户不参与批量动作，成员列表不传行选择，
// 表格选择列与移动端选择框都不渲染；这里保留恒假的判定供列表组件入参使用。
function canSelectFamilyMember(): boolean {
  return false
}

function accountGroupNameForRow(accountId: string): string | undefined {
  const memberRow = familyMemberAccounts.value.find((item) => item.id === accountId)
  return memberRow?.boundGroupName ?? groupNameForAccount(accountId)
}

function accountMenuItemsForRow(account: AccountListItem) {
  if (isFamilyAccount(account)) return accountFamilyMenuItems(account)
  return accountMenuItems(account)
}

async function openFamilyManage(account: AccountListItem): Promise<void> {
  if (!isFamilyAccount(account)) return
  const detail = await fetchFamilyDetail(account.id)
  if (!detail) return
  familyMemberSorts.value = [{ field: 'priority', order: 'asc' }]
  familyManageId.value = account.id
  familyManageDetail.value = detail
  familyMembers.value = []
  await loadFamilyMembers(account.id)
}

function closeFamilyManage(): void {
  familyManageId.value = undefined
  familyManageDetail.value = undefined
  familyMembers.value = []
}

// 最近一次点开编辑的子账户（成员行带 familyId）；是否处于子账户形态由 editingFamilyMember
// 按账户 id 推导，普通账户再次打开时自然失效。
const editingFamilyMemberId = ref<string>()

async function handleAccountEdit(account: AccountListItem): Promise<void> {
  if (isFamilyAccount(account)) {
    // 代理池候选是懒加载的（前端通用组件规范 §3.5）：冷会话直接打开父编辑时下拉
    // 无候选，先用族行的代理池名称投影回填标签缓存（T358：父行列表带
    // proxyPool* 名称字段后此回填才有效），避免代理字段显示裸池 id。
    // 与 openEdit / openClone 同口径。
    rememberAccountProxyLabel(account)
    const detail = await fetchFamilyDetail(account.id)
    if (!detail) return
    // 详情回包同样带池名投影：列表行可能是旧快照（行内名称缺失或改名未刷新），
    // 以详情为准再回填一次，保证冷会话打开弹窗时代理池字段稳定显示名称。
    rememberAccountProxyLabel({
      ...account,
      proxyPoolId: detail.shared.proxyPoolId ?? account.proxyPoolId,
      proxyPoolName: detail.shared.proxyPoolName ?? account.proxyPoolName
    })
    familyEditId.value = account.id
    familyEditDetail.value = detail
    familyEditOpen.value = true
    // 父编辑按父表连接身份的厂商/协议档案解析协议候选：连接器目录投影按需装载，
    // 未打开过普通账户编辑时还没有拉取（失败由列表数据层统一置错误态）。
    void ensureConnectorCatalog()
    return
  }
  // 成员行的父基线字段在编辑弹窗里只读（设计 §13.3）。
  editingFamilyMemberId.value = account.familyId ? account.id : undefined
  void openEdit(account)
}

async function handleAccountDelete(accountId: string): Promise<void> {
  const account = displayAccounts.value.find((item) => item.id === accountId)
    ?? accounts.value.find((item) => item.id === accountId)
  if (!account || !isFamilyAccount(account)) {
    void removeAccount(accountId)
    return
  }
  // 父删除是整族删除（设计 §5.3/§13.5）：先确认，再软删父容器 + 全部子账户。
  Modal.confirm({
    title: '删除父账户及全部子账户？',
    content: `父账户「${account.name}」及其 ${account.memberCount ?? 0} 个子账户将一并删除，且不可恢复。${accountRemovalNotice}`,
    okText: '删除父账户及子账户',
    okType: 'danger',
    cancelText: '取消',
    onOk: async () => {
      try {
        await api.accounts.deleteFamily(account.id, familyScopeFor(account.id))
        if (familyManageId.value === account.id) closeFamilyManage()
        if (familyEditId.value === account.id) familyEditOpen.value = false
        await loadData({ quiet: true })
        message.success(`已删除父账户「${account.name}」及其子账户，${accountHistoryNotice}`)
      } catch (error) {
        message.error(extractApiErrorMessage(error, '删除父账户失败'))
        throw error
      }
    }
  })
}

// 子账户是普通账户：成员页复用主列表的编辑 / 测试 / 余额查询入口与弹窗，
// 这里只保留成员新增、删除、限频/优先级与菜单分发。
function openFamilyMemberAdd(): void {
  if (!familyManageId.value) return
  familyMemberAddOpen.value = true
}

async function submitFamilyMemberAdd(payload: {
  apiKey: string
  priority: number
  concurrencyLimit: number
  rpmLimit: number
}): Promise<void> {
  const familyId = familyManageId.value
  if (!familyId) return
  familyMemberAddSaving.value = true
  try {
    await api.accounts.addFamilyMember(familyId, payload, familyScopeFor(familyId))
    familyMemberAddOpen.value = false
    message.success('子账户已添加')
    await refreshFamilyManage(familyId)
    void loadData({ quiet: true })
  } catch (error) {
    message.error(extractApiErrorMessage(error, '添加子账户失败'))
  } finally {
    familyMemberAddSaving.value = false
  }
}

async function deleteFamilyMember(accountId: string): Promise<boolean> {
  try {
    const response = await api.accounts.delete(accountId, accountOperationScopeParams(
      familyMembers.value.find((item) => item.id === accountId) ?? ({} as AccountListItem),
      accountScopeParams.value
    ))
    const outcome = (response?.data as { data?: { familyDeleted?: boolean; familyId?: string } } | undefined)?.data
    return Boolean(outcome?.familyDeleted)
  } catch (error) {
    message.error(extractApiErrorMessage(error, '删除子账户失败'))
    return false
  }
}

async function handleFamilyMemberDelete(accountId: string): Promise<void> {
  const family = familyManageDetail.value
  if (!family || !familyManageId.value) return
  const member = familyMemberAccounts.value.find((item) => item.id === accountId)
  if (family.memberCount <= 1) {
    // 最少保留一个子账户：删除最后一个子账户等同于删除整族，必须先提示父账户
    // 也会一并删除（2026-12-12 用户裁决）。
    Modal.confirm({
      title: '删除最后一个子账户？',
      content: `「${member?.apiKeyPreview || '该子账户'}」是最后一个子账户。删除后父账户「${family.name}」也会一并删除，且不可恢复。${accountRemovalNotice}`,
      okText: '删除父账户及子账户',
      okType: 'danger',
      cancelText: '取消',
      onOk: async () => {
        const familyDeleted = await deleteFamilyMember(accountId)
        if (!familyDeleted) {
          // 其他客户端抢先把父账户删除/最后成员变化时，按实际结果刷新而不是假装成功。
          await refreshFamilyManage(family.id)
          return
        }
        closeFamilyManage()
        if (familyEditId.value === family.id) familyEditOpen.value = false
        await loadData({ quiet: true })
        message.success(`已删除父账户「${family.name}」及其最后一个子账户，${accountHistoryNotice}`)
      }
    })
    return
  }
  const familyDeleted = await deleteFamilyMember(accountId)
  if (familyDeleted) {
    closeFamilyManage()
    message.success(`已删除最后一个子账户和父账户「${family.name}」，${accountHistoryNotice}`)
  } else {
    message.success(`子账户已删除，${accountHistoryNotice}`)
    await refreshFamilyManage(familyManageId.value)
  }
  void loadData({ quiet: true })
}

async function handleFamilyMemberMenuClick(event: { key: string | number }, account: AccountListItem): Promise<void> {
  // 子账户是真实 accounts 行：编辑/测试/余额/迁移/锁死/状态等操作全部走普通账户链路，
  // 操作结束后刷新成员页与父行聚合。
  await handleAccountMenuClick(event, account)
  await refreshFamilyManage()
  void loadData({ quiet: true })
}

async function saveFamilyMemberConcurrency(
  account: AccountListItem,
  limits: { concurrencyLimit: number; rpmLimit: number }
): Promise<boolean> {
  if (!familyManageId.value) return false
  if (!canEditAccount(account)) {
    message.warning('当前子账户无权修改限频')
    return false
  }
  const configRevision = Number(account.configRevision)
  if (!Number.isInteger(configRevision) || configRevision < 1) {
    message.warning('子账户配置版本缺失，请刷新后重试')
    return false
  }
  try {
    const updated = await api.accounts.update(
      account.id,
      { ...limits, expectedConfigRevision: configRevision },
      accountOperationScopeParams(account, accountScopeParams.value)
    )
    updateFamilyMemberRow(account.id, { ...limits, configRevision: updated.configRevision })
    message.success('子账户限频已保存')
    await refreshFamilyManage()
    void loadData({ quiet: true })
    return true
  } catch (error) {
    message.error(extractApiErrorMessage(error, '保存子账户限频失败'))
    return false
  }
}

async function saveFamilyMemberPriority(account: AccountListItem, priority: number): Promise<boolean> {
  if (!familyManageId.value) return false
  if (!canEditAccount(account)) {
    message.warning('当前子账户无权修改优先级')
    return false
  }
  if (priority === account.priority) return true
  const configRevision = Number(account.configRevision)
  if (!Number.isInteger(configRevision) || configRevision < 1) {
    message.warning('子账户配置版本缺失，请刷新后重试')
    return false
  }
  try {
    const updated = await api.accounts.update(
      account.id,
      { priority, expectedConfigRevision: configRevision },
      accountOperationScopeParams(account, accountScopeParams.value)
    )
    updateFamilyMemberRow(account.id, { priority, configRevision: updated.configRevision })
    message.success('子账户优先级已保存')
    await refreshFamilyManage()
    void loadData({ quiet: true })
    return true
  } catch (error) {
    message.error(extractApiErrorMessage(error, '保存子账户优先级失败'))
    return false
  }
}

async function saveFamilyEdit(payload: AccountFamilyUpdatePayload): Promise<void> {
  const familyId = familyEditId.value
  if (!familyId) return
  familyEditSaving.value = true
  try {
    const detail = await api.accounts.updateFamily(familyId, payload, familyScopeFor(familyId))
    familyEditOpen.value = false
    familyEditDetail.value = detail
    message.success(payload.shared
      ? `父账户已保存，共享配置已同步到 ${detail.memberCount} 个子账户`
      : '父账户已保存')
    if (familyManageId.value === familyId) {
      familyManageDetail.value = detail
      await loadFamilyMembers(familyId)
    }
    await loadData({ quiet: true })
  } catch (error) {
    message.error(extractApiErrorMessage(error, '保存父账户失败'))
  } finally {
    familyEditSaving.value = false
  }
}

function handleAccountMenuClickWithFamily(event: { key: string | number }, account: AccountListItem): void {
  if (isFamilyAccount(account)) {
    void handleFamilyMenuAction(String(event.key), account)
    return
  }
  handleAccountMenuClick(event, account)
}

async function handleFamilyMenuAction(key: string, account: AccountListItem): Promise<void> {
  const familyId = account.id
  const revision = Number(account.configRevision)
  if (!Number.isInteger(revision) || revision < 1) {
    message.warning('父账户配置版本缺失，请刷新列表后重试')
    return
  }
  try {
    if (key === 'family-super-priority-on' || key === 'family-super-priority-off') {
      const enabled = key === 'family-super-priority-on'
      await api.accounts.updateFamily(familyId, {
        expectedConfigRevision: revision,
        superPriorityEnabled: enabled,
        fallbackEnabled: false
      }, familyScopeFor(familyId))
      message.success(enabled ? '整族已设为超级优先' : '已取消整族超级优先')
      await refreshFamilyAfterParentMutation(familyId)
      return
    }
    if (key === 'family-fallback-on' || key === 'family-fallback-off') {
      const enabled = key === 'family-fallback-on'
      const applyFallback = async (): Promise<void> => {
        await api.accounts.updateFamily(familyId, {
          expectedConfigRevision: revision,
          superPriorityEnabled: false,
          fallbackEnabled: enabled
        }, familyScopeFor(familyId))
        message.success(enabled ? '整族已设为降级备用' : '已取消整族降级备用')
        await refreshFamilyAfterParentMutation(familyId)
      }
      if (!enabled) {
        await applyFallback()
        return
      }
      // 开启降级备用与父编辑保存同口径：执行前说明整族只在主池不可用后才尝试。
      Modal.confirm({
        ...ACCOUNT_FAMILY_FALLBACK_CONFIRMATION,
        cancelText: '取消',
        onOk: () => applyFallback().catch((error) => {
          message.error(extractApiErrorMessage(error, '父账户操作失败'))
        })
      })
      return
    }
    if (key === 'family-migrate-traffic') {
      const detail = await fetchFamilyDetail(familyId)
      if (!detail) return
      resetFamilyMigrateSearch()
      familyMigrateId.value = familyId
      familyMigrateFamily.value = detail
      familyMigrateOpen.value = true
      void searchFamilyMigrateTargets()
      return
    }
    if (key === 'family-lock' || key === 'family-unlock') {
      const enabled = key === 'family-lock'
      await api.accounts.setFamilyLock(familyId, enabled, familyScopeFor(familyId))
      message.success(enabled
        ? '整族已锁死：请求只在族内子账户之间切换'
        : '已解除整族锁死')
      await refreshFamilyAfterParentMutation(familyId)
      return
    }
    if (key === 'family-toggle-status') {
      const enable = account.status === 'disabled'
      const result = await api.accounts.setFamilyStatus(
        familyId,
        enable ? 'active' : 'disabled',
        familyScopeFor(familyId)
      )
      // 批量动作按成功/跳过汇总（设计 §13.5）：状态无需变更的成员计入跳过。
      message.success(`已${enable ? '启用' : '停用'} ${result.changedCount} 个子账户${result.skippedCount > 0 ? `，跳过 ${result.skippedCount} 个` : ''}`)
      await refreshFamilyAfterParentMutation(familyId)
    }
  } catch (error) {
    message.error(extractApiErrorMessage(error, '父账户操作失败'))
  }
}

async function refreshFamilyAfterParentMutation(familyId: string): Promise<void> {
  await loadData({ quiet: true })
  if (familyManageId.value === familyId) await refreshFamilyManage(familyId)
}

async function submitFamilyMigrate(payload: {
  targetAccountId: string
  sourceStatus: 'unchanged' | 'temporary_unavailable' | 'disabled'
}): Promise<void> {
  const familyId = familyMigrateId.value
  if (!familyId) return
  const target = familyMigrateCandidateRows.value.find((row) => row.id === payload.targetAccountId)
  if (!target) {
    message.warning('请选择有效的目标账户')
    return
  }
  try {
    const result = await api.accounts.migrateFamilyTraffic(familyId, payload, familyScopeFor(familyId))
    familyMigrateOpen.value = false
    if (result.migratedCount === 0) {
      message.warning('当前没有可迁移的子账户')
    } else {
      const statusText = payload.sourceStatus === 'unchanged'
        ? '子账户状态不变'
        : payload.sourceStatus === 'disabled'
          ? '子账户已停用'
          : '子账户已设为临时不可调用'
      message.success(`已迁移整族 ${result.migratedCount} 个子账户的会话到「${target.name}」；${statusText}${result.skippedCount ? `，${result.skippedCount} 个不可调度子账户跳过` : ''}`)
    }
    await refreshFamilyAfterParentMutation(familyId)
  } catch (error) {
    message.error(extractApiErrorMessage(error, '迁移整族流量失败'))
  }
}

/**
 * 父子账户创建的数据层入口：保存流程只依赖这里。走真实批量创建接口并携带
 * `relationMode=family`，服务端单事务创建父容器 + N 个子账户。
 */
async function createAccountFamily(context: {
  payload: AccountSavePayload
  apiKeys: string[]
  form: AccountFormModel
}): Promise<void> {
  await api.accounts.createBatch({
    ...context.payload,
    apiKeys: context.apiKeys,
    relationMode: 'family'
  }, createScopeParams.value)
}

const {
  pools: proxyOptionPools,
  loading: proxyOptionsLoading,
  handleDropdown: handleProxyOptionsDropdown,
  handleSearch: handleProxyOptionsSearch
} = useAccountProxyOptions({
  errorMessage: '加载代理池选项失败',
  // 账户表单代理字段池-only（代理池设计 §8.2/§9.2）：选项端点仅返回代理池；
  // 只回填当前编辑表单已选池，selectedPoolIds 服务端上限 50（含停用池回填）。
  scope: () => ({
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
  // 已选标签被删除后，候选加载确认缺失即同步移除并提示（通用组件规范 §3.5，待办 T356）。
  selectedTagIds: () => filters.tagIds,
  onMissingSelectedIds: (ids) => {
    const missingIds = new Set(ids)
    filters.tagIds = filters.tagIds.filter((id) => !missingIds.has(id))
    filters.tagSelections = filters.tagSelections.filter((tag) => !missingIds.has(tag.id))
    applyFilters()
  }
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
  await loadAccountListData(options)
}

async function reloadAccountPageAfterMutation(): Promise<boolean> {
  return await reloadAccountPageAfterMutationInList()
}

function updateLoadedAccountRevision(accountId: string, configRevision: number): boolean {
  return updateLoadedAccountRevisionInList(accountId, configRevision)
}

async function refreshAccountMutationRows(mutation: AccountMutationResult): Promise<void> {
  // 成员页的子账户不在主列表里：保存/行内操作后刷新成员列表与父行聚合，不按子账户
  // ID 回查主列表（列表接口默认排除子账户）。
  if (familyMembers.value.some((item) => item.id === mutation.id)) {
    await refreshFamilyManage()
    void loadData({ quiet: true })
    return
  }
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
      pageReloadRequired = accountUpdateAffectsPageWindow(account) || pageReloadRequired
      if (!updateLoadedAccount(account)) pageReloadRequired = true
    }
  }
  if (pageReloadRequired) await reloadAccountPageAfterMutation()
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
    // 成员页的子账户不在主列表：余额快照同步写回成员行，避免刷新后列仍显示旧值。
    familyMembers.value = replaceAccountBalanceSnapshot(familyMembers.value, accountId, snapshot)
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

async function saveAccountPriority(account: AccountListItem, priority: number): Promise<boolean> {
  if (!canEditAccount(account)) {
    message.warning('当前账户无权修改调度优先级')
    return false
  }
  if (!Number.isInteger(priority) || priority < 0) {
    message.warning('优先级必须是大于等于 0 的整数')
    return false
  }
  // 父行的“优先级”就是族档位：展示与编辑形态同普通账户一致，但只写父层。
  if (account.rowType === 'family') {
    if (priority === (account.familyTier ?? 0)) return true
    const configRevision = Number(account.configRevision)
    if (!Number.isInteger(configRevision) || configRevision < 1) {
      message.warning('父账户配置版本缺失，请刷新列表后重试')
      return false
    }
    try {
      const detail = await api.accounts.updateFamily(account.id, {
        expectedConfigRevision: configRevision,
        familyTier: priority
      }, familyScopeFor(account.id))
      updateLoadedAccount({
        ...account,
        familyTier: detail.familyTier,
        configRevision: detail.configRevision
      })
      message.success('族档位已更新')
      return true
    } catch (error) {
      message.error(extractApiErrorMessage(error, '更新族档位失败'))
      return false
    }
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
// 成员页复用主列表的列设置，只把表头的排序方向换成成员页自己的排序状态。
// 子账户没有展示名称：成员页首列改为「API Key」，单元格由 accountDisplayName 统一
// 渲染 Key 掩码；列宽、排序与主列表名称列保持一致。
const familyMemberColumns = computed(() => withAccountTableSortOrder(
  managedColumns.value.map((column) => (column.key === 'name' ? { ...column, title: 'API Key' } : column)),
  familyMemberSorts.value
))
const tableScrollX = computed(() => accountTableScrollX(isManagementView.value))
// 仅本地对话账户主列表为单行模型摘要预留宽度，成员页仍使用原列设置。
const accountListLayout = computed(() => {
  const columns = managedColumns.value
  const scrollX = tableScrollX.value
  const preview = import.meta.env.DEV && import.meta.env.MODE === 'chat-accounts-mock'
    && !isManagementView.value && capabilityDomain.value === 'chat'
  const status = preview && columns.find(column => column.key === 'status')
  if (!status) return { columns, scrollX }
  const width = 210
  return {
    columns: columns.map(column => column === status ? { ...column, width } : column),
    scrollX: scrollX + width - status.width
  }
})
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

function handleFamilyMemberSortChange(sorts: Parameters<typeof handleAccountListSortChange>[0]): void {
  closePriorityEditor()
  closeConcurrencyEditor()
  familyMemberSorts.value = normalizeAccountTableSorts(sorts)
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
// 父行与独立账户字段集不同：账户批量编辑弹窗只接收独立账户，父行由父批量弹窗处理。
const batchEditTargets = computed(() => selectedAccounts.value.filter((account) => !isFamilyAccount(account)))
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
  accountProtocolFaceOptions,
  accountTagOptions,
  accountTagOptionsLoading,
  baseUrlKeptByProtocolSwitch,
  protocolChoices,
  availableProviders,
  cloningSourceId,
  createScopeParams,
  currentDomainProtocolCode,
  domainProtocolLoading,
  domainProtocolLocked,
  domainProtocolOptions,
  lastValidationFailure,
  editingAccountDetail,
  editingAccountAdvancedDetail,
  editingId,
  editingAuthorizedAccount,
  ensureDefaultGroupSelected,
  form,
  deleteAccountTag,
  deletingAccountTagId,
  groupOptions,
  handleModalCancel,
  handleAccountTagOptionsDropdown,
  hasAccountIdentity,
  isApiKeyForm,
  mappingSourceModelOptions,
  mappingSourceModelOptionsTruncated,
  modalConfirmLoading,
  modalOkButtonProps,
  modalOpen,
  modalTitle,
  openClone,
  openCreate,
  openEdit,
  ensureAccountEditDetailLoaded,
  loadAdvancedAccountDetail,
  loadCurrentProviderModelOptions,
  loadMappingSourceModelOptions,
  allProviderModelScopeParams,
  providerName,
  providerModelOptions,
  providerModelOptionsSettled,
  providerModelOptionsTruncated,
  strategyModelsLoading,
  currentDraftTestPayload,
  saveAccount,
  selectDomainProtocol,
  selectProtocolChoice,
  updateAccountProtocols,
  updateAccountTestProtocol,
  selectedProtocolTitle,
  selectedProtocolProfile,
  selectedProvider,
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
  createAccountFamily,
  canCreateAccountFamily: () => isManagementView.value,
  refreshAccountMutationRows,
  providerDefinitions,
  providers,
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

// 只有正在编辑的就是那个示例成员时才进入子账户形态：弹窗没打开成、换成新建或
// 编辑别的账户都不残留上一次的标记。
const editingFamilyMember = computed(() => Boolean(editingId.value
  && editingFamilyMemberId.value === editingId.value))

// 普通对话生成账户使用启停开关。多 Key、克隆和成员等专用流程沿用各自的状态规则。
const ordinaryChatForm = computed(() =>
  capabilityDomain.value === 'chat'
  && !cloningSourceId.value
  && !editingAuthorizedAccount.value
  && !editingFamilyMember.value
  && !accountUsesConnectionTest(capabilityDomain.value, form.supportedEndpointModes)
  && (Boolean(editingId.value) || !isManagementView.value || extractApiKeysFromText(form.apiKey).length < 2)
)

// 第一步也能直接创建。单 Key 与批量创建之间切换时只更新缺省值，保留明确的启停选择。
watch([modalOpen, ordinaryChatForm], ([open, ordinary]) => {
  if (!open || editingId.value || cloningSourceId.value || capabilityDomain.value !== 'chat') return
  if (form.statusSelectionExplicit && form.status !== 'pending_test') return
  form.status = ordinary || !form.backgroundProbeEnabled ? 'active' : 'pending_test'
  form.statusSelectionExplicit = false
})

// 编辑加载会把限流、异常等运行态也投影为 pending_test。开关单独反映用户启停意图。
const savedAccountEnabled = computed(() => {
  const status = editingAccountDetail.value?.status
  return Boolean(status && status !== 'disabled' && status !== 'pending_test')
})
const accountEnabled = computed({
  get: () => form.status === 'pending_test' ? savedAccountEnabled.value : form.status === 'active',
  set(enabled: boolean) {
    const saved = editingAccountDetail.value?.status
    if (editingId.value && saved && enabled === savedAccountEnabled.value) {
      // 撤回选择后不提交 status，避免覆盖旧待检查、限流或隔离。
      form.status = saved === 'active' || saved === 'disabled' ? saved : 'pending_test'
      form.statusSelectionExplicit = false
      return
    }
    form.status = enabled ? 'active' : 'disabled'
    form.statusSelectionExplicit = true
  }
})

let modelCatalogSyncController: AbortController | undefined
let modelCatalogSyncRequestId = 0

function cancelAccountModelCatalogSync(): void {
  modelCatalogSyncRequestId += 1
  modelCatalogSyncController?.abort()
  modelCatalogSyncController = undefined
  modelCatalogSyncing.value = false
}

// 目录同步草稿入参与账户测试草稿同源：后端 prepareBalanceDraft 读取裸 proxyPoolId
// 选池成员（无绑定=直连）。
function currentModelCatalogDiscoveryPayload(): { account: AccountModelCatalogDiscoveryAccountPayload } | undefined {
  // revision 38 过渡入参收口：目录同步草稿改发 connectionPresetCode（registry
  // 唯一推导协议上下文）；后端严格拒绝 providerProtocolProfileId。表单默认值
  // 把 presetCode 与协议档案一并写入，guard 校验 preset 非空。
  if (!form.providerCode || !form.connectionPresetCode || !form.protocolFamily) return undefined
  if (!form.baseUrl.trim() || !form.apiKey.trim()) return undefined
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
      // 通用中转账户的目录同步按草稿能力域过滤全局目录（厂商草稿透传，
      // 后端仅按 vendor 窗口对齐）。
      capabilityDomain: form.capabilityDomain,
      // 目录同步草稿与保存同源：自定义 Base URL 必须进草稿，否则后端回退
      // preset 默认域名会拉错上游模型目录。
      baseUrl: form.baseUrl.trim(),
      // 目录同步草稿 wire 仍以 type 标记形态（已保存账户均 API Key）；
      // 该键仅用于草稿信封兼容，不进入保存载荷。
      type: 'api_key',
      credentials,
      name: form.name.trim() || undefined,
      groupId: form.groupId,
      proxyPoolId: form.proxyPoolId,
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
    // 通用中转账户：目录不传 providerCode（全供应商按域过滤），且不按测试
    // 协议档案收窄（账户支持多协议，候选 = 域目录全集）。
    const genericAccount = form.providerCode === 'generic'
    const allowedDomainOptions = await loadAccountProviderModelOptionsResource({
      isManagementView: isManagementView.value,
      providerCode: genericAccount ? '' : form.providerCode,
      scopeParams: allProviderModelScopeParams.value,
      modes: [...DOMAIN_MODEL_MODES[form.capabilityDomain]],
      selectedIds: result.addedModels
    })
    const allowedProtocolModels = new Set((genericAccount
      ? allowedDomainOptions.data
      : providerModelsForProtocolProfile(
          allowedDomainOptions.data,
          selectedProtocolProfile.value,
          form.capabilityDomain
        )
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

watch(modalOpen, (open) => {
  if (open) return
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
  handleModelPrefixFilterChange,
  handleSystemAccountFilterChange,
  rememberAccountGroupLabels,
  resetFilters,
  syncFilterGroupSelection
} = useAccountFilterInteractions({
  accounts,
  applyFilters,
  clearSelection,
  filterGroupOptions,
  filters,
  handleAccountListSystemAccountFilterChange,
  resetAccountListFilters,
  resetFilterAccountTagOptions,
  resetFilterGroupOptionsSearch,
  resetGroupOptionsSearch
})

// 供应商筛选下拉按需装载（2026-12-02 走查裁决恢复筛选）：首次展开下拉才请求
// 轻量 provider options，列表首屏不预取；loadAccountOptions 自带 scope 去重。
function handleProviderFilterDropdown(open: boolean): void {
  if (!open) return
  void loadAccountOptions(accountScopeParams.value?.systemAccountId).catch((error) => {
    console.error(error)
    message.error('加载供应商筛选选项失败')
  })
}
const {
  activeRunObservedRunningAtMs,
  activeSingleTestTask,
  chatTargets,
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
  chatDraftForm: computed(() => modalOpen.value && ordinaryChatForm.value
    ? { key: editingId.value ?? 'create', catalog: providerModelOptions.value }
    : undefined),
  isManagementView,
  onDraftTestSuccess: (testedDraftPayload) => {
    if (ordinaryChatForm.value) return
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
  submitTrafficMigration,
  trafficInboundAvailable,
  trafficMigrationForm,
  trafficMigrationMode,
  trafficMigrationModalOpen,
  trafficMigrationSaving,
  trafficMigrationSourceAccount,
  trafficMigrationTargetOptions,
  trafficMigrationTargetSearching,
  handleTrafficMigrationTargetSearch
} = useAccountTrafficMigration({
  accountScopeParams,
  accounts,
  // 子账户做迁移来源时，候选池 = 同族兄弟 + 主列表独立账户：真实目标都必须在
  // accounts 行里存在；父容器不是账户，不进入候选。
  candidateAccountsForSource: (source) => (source.familyId
    ? [...familyMembers.value, ...accounts.value.filter((row) => row.rowType !== 'family')]
    : undefined),
  searchCandidateAccounts: async (source, keyword) => {
    const groupId = groupIdForAccount(source.id)
    if (!groupId) return []
    const params = {
      keyword: keyword || undefined,
      groupId,
      schedulable: 'enabled' as const,
      page: 1,
      pageSize: 50
    }
    const result = isManagementView.value
      ? await api.accounts.list({ ...accountScopeParams.value, ...params })
      : await api.myAccounts.list(params)
    return result.items.filter((row) => !isFamilyAccount(row))
  },
  extractApiErrorMessage,
  groupIdForAccount,
  groupNameForAccount,
  isManagementView,
  loadData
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
  removeLoadedAccount,
  onAccountRemoved: async (accountId: string) => {
    if (!familyMembers.value.some((item) => item.id === accountId)) return
    // 成员页子账户不在主列表：删除成功后立即移除成员行并重算父行聚合；最后
    // 一个子账户删除会连带删除父容器，此时成员页退回列表。
    familyMembers.value = familyMembers.value.filter((item) => item.id !== accountId)
    const familyId = familyManageId.value
    if (!familyId) return
    try {
      familyManageDetail.value = await api.accounts.familyDetail(familyId, familyScopeFor(familyId))
    } catch {
      closeFamilyManage()
      await loadData({ quiet: true })
      return
    }
    await loadFamilyMembers(familyId)
  }
})
const accountBaseUrlPlaceholder = computed(() => {
  // 通用中转账户 Base URL 由用户填写站点根（写面按协议族派生 /v1 或 /v1beta）；
  // 不展示某家厂商的默认地址。
  if (form.providerCode === 'generic') return 'https://your-relay.example.com'
  return profileDefaultBaseUrlForDomain(selectedProtocolProfile.value, capabilityDomain.value) || selectedProvider.value?.baseUrl || 'https://api.openai.com/v1'
})

function groupIdForAccount(accountId: string) {
  // 子账户不在主列表 accountById 里：回退到成员行或当前父详情的分组，让流量迁移
  // 候选的「同分组」规则对成员行成立。
  return accountById.value.get(accountId)?.boundGroupId
    ?? familyMembers.value.find((item) => item.id === accountId)?.boundGroupId
    ?? familyManageDetail.value?.groupId
}

function groupNameForAccount(accountId: string) {
  const account = accountById.value.get(accountId)
  if (account) return account.boundGroupName ?? groupLabelForId(account.boundGroupId)
  return familyMembers.value.find((item) => item.id === accountId)?.boundGroupName
    ?? familyManageDetail.value?.groupName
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

async function openFamilyBatch(targets: AccountListItem[]): Promise<void> {
  if (!targets.length) return
  const detail = await fetchFamilyDetail(targets[0].id)
  if (!detail) return
  familyBatchTargets.value = [...targets]
  familyBatchDetail.value = detail
  familyBatchOpen.value = true
}

async function openBatchEdit(): Promise<void> {
  if (batchEditDisabled.value) {
    message.warning(batchEditDisabledReason.value)
    return
  }
  const familyTargets = selectedAccounts.value.filter(isFamilyAccount)
  const independentTargets = selectedAccounts.value.filter((account) => !isFamilyAccount(account))
  if (independentTargets.length === 1 && familyTargets.length) {
    // 账户批量编辑要求至少 2 个独立账户：单独立账户 + 父账户混选先完成父账户
    // 阶段，保存后再打开该独立账户的普通编辑弹窗，避免批量弹窗直接拒绝提交。
    pendingFamilyBatchIndependentEdit.value = [...independentTargets]
    message.info(`父子混选：先编辑 ${familyTargets.length} 个父账户，保存后继续编辑 1 个独立账户`)
    await openFamilyBatch(familyTargets)
    return
  }
  if (independentTargets.length) {
    // 父子混选：先按账户字段编辑独立账户，保存后接着打开父账户批量编辑。
    pendingFamilyBatchTargets.value = familyTargets
    if (familyTargets.length) {
      message.info(`父子混选：先编辑 ${independentTargets.length} 个独立账户，保存后再编辑 ${familyTargets.length} 个父账户`)
    }
    batchEditOpen.value = true
    return
  }
  if (familyTargets.length) {
    await openFamilyBatch(familyTargets)
    return
  }
  batchEditOpen.value = true
}

async function saveFamilyBatch(updates: AccountFamilyBatchUpdatePayload['updates']): Promise<void> {
  const pendingIndependent = pendingFamilyBatchIndependentEdit.value
  const targets = familyBatchTargets.value.map((account) => ({
    familyId: account.id,
    configRevision: Number(account.configRevision)
  }))
  if (!targets.length) return
  familyBatchSaving.value = true
  try {
    const result = await api.accounts.batchUpdateFamilies({ targets, updates }, accountScopeParams.value)
    familyBatchOpen.value = false
    for (const item of result.items) updateLoadedAccountRevision(item.familyId, item.configRevision)
    const skipped = result.skipped.length
    const skippedDetail = result.skipped.slice(0, 3).map((item) => {
      const name = familyBatchTargets.value.find((account) => account.id === item.familyId)?.name ?? item.familyId
      return `${name}：${item.reason}`
    }).join('；')
    if (result.items.length === 0) {
      message.error(`父账户批量编辑失败：${skippedDetail || '没有可更新的父账户'}`)
    } else if (skipped > 0) {
      message.warning(`父账户批量编辑完成：成功 ${result.items.length} 个，跳过 ${skipped} 个（${skippedDetail}）`)
    } else {
      message.success(`父账户批量编辑完成：成功 ${result.items.length} 个`)
    }
    clearSelection()
    await reloadAccountPageAfterMutation()
    // 单独立账户 + 父账户混选：父账户阶段全部成功后继续普通编辑该独立账户；
    // 有跳过时先让用户处理父账户结果，不把一个被跳过的批次带到下一步。
    if (skipped === 0 && result.items.length > 0 && pendingIndependent.length) {
      message.info('父账户已保存，继续编辑独立账户')
      await openEdit(pendingIndependent[0])
    }
  } catch (error) {
    message.error(extractApiErrorMessage(error, '父账户批量编辑失败'))
  } finally {
    familyBatchSaving.value = false
  }
}

async function handleBatchEditSaved(result: AccountBatchEditResult): Promise<void> {
  for (const item of result.items) updateLoadedAccountRevision(item.id, item.configRevision)
  const pendingFamilyTargets = pendingFamilyBatchTargets.value
  pendingFamilyBatchTargets.value = []
  clearSelection()
  await reloadAccountPageAfterMutation()
  if (pendingFamilyTargets.length) {
    message.info(`独立账户已保存，继续编辑 ${pendingFamilyTargets.length} 个父账户`)
    await openFamilyBatch(pendingFamilyTargets)
  }
}

onMounted(() => {
  void loadData()
})
</script>

<style scoped>
.accounts-page-card {
  border: 1px solid var(--juhe-border);
  border-radius: 16px;
  box-shadow: var(--juhe-shadow-card);
}

.family-manage {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.family-manage-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
}

.family-manage-heading {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
}

.family-manage-title {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--juhe-fg);
  font-size: 16px;
  font-weight: 600;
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
