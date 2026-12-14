<template>
  <ResponsiveListToolbar
    v-model:filter-drawer-open="filterDrawerOpenModel"
    :keyword="filters.keyword"
    search-placeholder="账户名称"
    filter-title="筛选账户"
    :active-filter-count="activeFilterCount"
    :advanced-filter-count="advancedFilterCount"
    :refresh-loading="refreshLoading"
    @update:keyword="emit('update:keyword', $event)"
    @search="emit('search')"
    @reset="emit('reset')"
    @refresh="emit('refresh')"
  >
    <template #advanced-filters>
      <a-form layout="vertical" class="advanced-filter-form">
        <a-form-item v-if="isManagementView" label="系统账户">
          <SystemPrincipalSelect
            :value="filters.systemAccountId"
            :accounts="systemAccounts"
            :active-only="false"
            :filter-option="false"
            :loading="systemAccountsLoading"
            :selected-principal="filters.systemAccount"
            include-all
            @update:value="handleSystemAccountUpdate"
            @update:selected-principal="emit('update:systemAccountSelection', $event)"
            @change="emit('system-account-change')"
            @dropdown-visible-change="emit('system-account-dropdown', $event)"
            @search="emit('system-account-search', $event)"
          />
        </a-form-item>
        <a-form-item label="模型系列">
          <a-auto-complete
            :value="filters.modelPrefix"
            :options="modelPrefixOptions"
            allow-clear
            placeholder="模型前缀，至少 3 字，如 deepseek"
            @update:value="handleModelPrefixUpdate"
            @dropdown-visible-change="emit('provider-dropdown', $event)"
          />
        </a-form-item>
        <a-form-item label="分组">
          <GroupSelect
            :value="filters.groupId || undefined"
            :selected-group="filters.group"
            allow-clear
            :disabled="groupFilterDisabled"
            :filter-option="false"
            :groups="groupOptions"
            :loading="groupOptionsLoading"
            :placeholder="groupFilterDisabled ? '请先选择系统账户' : '全部分组'"
            @dropdown-visible-change="emit('group-dropdown', $event)"
            @search="emit('group-search', $event)"
            @update:selected-group="handleGroupSelectionUpdate"
            @update:value="handleGroupUpdate"
          />
        </a-form-item>
        <a-form-item label="标签">
          <a-select
            :value="filters.tagIds"
            allow-clear
            :disabled="tagFilterDisabled"
            :loading="tagOptionsLoading"
            :max-tag-count="2"
            mode="multiple"
            :options="tagSelectOptions"
            :placeholder="tagFilterPlaceholder"
            @change="handleTagChange"
            @dropdown-visible-change="emit('tag-dropdown', $event)"
          />
        </a-form-item>
        <a-form-item label="账户状态">
          <a-select
            :value="filters.status"
            allow-clear
            :max-tag-count="1"
            mode="multiple"
            :options="statusOptions"
            placeholder="全部状态"
            @change="handleStatusChange"
          />
        </a-form-item>
      </a-form>
    </template>
    <template #actions>
      <slot name="actions" />
      <a-tooltip :title="exportTooltip">
        <a-button :disabled="exportDisabled" :loading="exportLoading" @click="emit('export')">
          <template #icon>
            <UploadOutlined />
          </template>
          导出
        </a-button>
      </a-tooltip>
      <a-button :disabled="importDisabled" @click="emit('import')">
        <template #icon>
          <DownloadOutlined />
        </template>
        导入
      </a-button>
      <a-button type="primary" @click="emit('create')">添加账户</a-button>
    </template>
    <template #filters>
      <label class="mobile-filter-field">
        <span>模型系列</span>
        <a-auto-complete
          :value="filters.modelPrefix"
          :options="modelPrefixOptions"
          allow-clear
          placeholder="模型前缀，如 deepseek"
          @update:value="handleModelPrefixUpdate"
          @dropdown-visible-change="emit('provider-dropdown', $event)"
        />
      </label>
      <label class="mobile-filter-field">
        <span>分组</span>
        <GroupSelect
          :value="filters.groupId || undefined"
          :selected-group="filters.group"
          allow-clear
          :disabled="groupFilterDisabled"
          :filter-option="false"
          :groups="groupOptions"
          :loading="groupOptionsLoading"
          :placeholder="groupFilterDisabled ? '请先选择系统账户' : '全部分组'"
          @dropdown-visible-change="emit('group-dropdown', $event)"
          @search="emit('group-search', $event)"
          @update:selected-group="handleGroupSelectionUpdate"
          @update:value="handleGroupUpdate"
        />
      </label>
      <label class="mobile-filter-field">
        <span>账户状态</span>
        <a-select
          :value="filters.status"
          allow-clear
          :max-tag-count="1"
          mode="multiple"
          :options="statusOptions"
          placeholder="全部状态"
          @change="handleStatusChange"
        />
      </label>
      <label class="mobile-filter-field">
        <span>标签</span>
        <a-select
          :value="filters.tagIds"
          allow-clear
          :disabled="tagFilterDisabled"
          :loading="tagOptionsLoading"
          :max-tag-count="2"
          mode="multiple"
          :options="tagSelectOptions"
          :placeholder="tagFilterPlaceholder"
          @change="handleTagChange"
          @dropdown-visible-change="emit('tag-dropdown', $event)"
        />
      </label>
      <label v-if="isManagementView" class="mobile-filter-field">
        <span>系统账户</span>
        <SystemPrincipalSelect
          :value="filters.systemAccountId"
          :accounts="systemAccounts"
          :active-only="false"
          :filter-option="false"
          :loading="systemAccountsLoading"
          :selected-principal="filters.systemAccount"
          include-all
          @update:value="handleSystemAccountUpdate"
          @update:selected-principal="emit('update:systemAccountSelection', $event)"
          @change="emit('system-account-change')"
          @dropdown-visible-change="emit('system-account-dropdown', $event)"
          @search="emit('system-account-search', $event)"
        />
      </label>
    </template>
  </ResponsiveListToolbar>
</template>

<script setup lang="ts">
import { DownloadOutlined, UploadOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import GroupSelect from '@/components/GroupSelect.vue'
import ResponsiveListToolbar from '@/components/ResponsiveListToolbar.vue'
import SystemPrincipalSelect from '@/components/SystemPrincipalSelect.vue'
import type { GroupSelection } from '@/shared/groupLabelCache'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import type { AccountTagSummary, GroupOptionSummary, ProviderDefinition, SystemAccountPrincipalSummary } from '@/types/domain'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'
import type { AccountFilters, AccountStatusFilterValue, AccountTagSelection } from './accountFormTypes'
import { accountTagFilterSelectOptions, isAccountStatusFilterValue, resolveAccountTagSelections } from './accountListFilters'

type FilterOption<T extends string> = {
  label: string
  value: T
}
type SelectValue = string | string[] | undefined

const props = defineProps<{
  activeFilterCount: number
  exportDisabled?: boolean
  exportLoading?: boolean
  importDisabled?: boolean
  filters: AccountFilters
  groupFilterDisabled?: boolean
  groupOptions: GroupOptionSummary[]
  groupOptionsLoading?: boolean
  isManagementView: boolean
  providers: ProviderDefinition[]
  refreshLoading: boolean
  allLoadedSelected?: boolean
  selectedCount?: number
  statusOptions: Array<FilterOption<AccountStatusFilterValue>>
  systemAccounts: SystemAccountPrincipalSummary[]
  systemAccountsLoading?: boolean
  tagFilterDisabled?: boolean
  tagOptions: AccountTagSummary[]
  tagOptionsLoading?: boolean
}>()

const filterDrawerOpenModel = defineModel<boolean | undefined>('filterDrawerOpen', { default: undefined })

const emit = defineEmits<{
  (event: 'create'): void
  (event: 'export'): void
  (event: 'group-dropdown', open: boolean): void
  (event: 'group-search', value: string): void
  (event: 'import'): void
  (event: 'provider-dropdown', open: boolean): void
  (event: 'refresh'): void
  (event: 'reset'): void
  (event: 'search'): void
  (event: 'system-account-change'): void
  (event: 'system-account-dropdown', open: boolean): void
  (event: 'system-account-search', value: string): void
  (event: 'tag-dropdown', open: boolean): void
  (event: 'update:groupId', value: string): void
  (event: 'update:groupSelection', value?: GroupSelection): void
  (event: 'update:keyword', value: string): void
  (event: 'update:modelPrefix', value: string): void
  (event: 'update:status', value: AccountStatusFilterValue[]): void
  (event: 'update:systemAccountId', value: string): void
  (event: 'update:systemAccountSelection', value?: PrincipalSelection): void
  (event: 'update:tagIds', value: string[]): void
  (event: 'update:tagSelections', value: AccountTagSelection[]): void
}>()

const exportTooltip = computed(() => props.allLoadedSelected
  ? '已全选当前列表，将按当前筛选导出全部账户（纯独立账户最多 500 个；命中父行时整族导出最多 50 个账户）'
  : props.selectedCount
    ? `已选择 ${props.selectedCount} 个账户，将导出所选自有账户`
    : '按当前筛选导出全部账户：纯独立账户最多 500 个，命中父行时整族导出最多 50 个账户，超过后请筛选或分批导出')
const tagSelectOptions = computed(() => accountTagFilterSelectOptions(props.tagOptions, props.filters))
const tagFilterPlaceholder = computed(() => props.tagFilterDisabled ? '请先选择系统账户' : '全部标签')
// 模型系列建议项（模型系列筛选设计 §3.4）：十家厂商 code 建议，value 与 label
// 均为小写 code（2026-12-08 用户裁决：建议项显示小写前缀本身，不显示中文名
// ——筛选语义就是模型名前缀，code 即前缀）；允许自由输入任意前缀（≥3 字），
// 清空 = 不过滤。providers/list 自 rev42 起含 generic（vendors 正式行），
// generic 无前缀语义（选中只会得到空结果集），建议项在此显式排除——不依赖
// 接口侧过滤。
const modelPrefixOptions = computed(() => props.providers
  .filter((provider) => provider.code !== 'generic')
  .map((provider) => ({
    label: provider.enabled === false ? `${provider.code}（停用）` : provider.code,
    value: provider.code,
    disabled: provider.enabled === false
  })))
const advancedFilterCount = computed(() => [
  Boolean(props.filters.modelPrefix.trim()),
  props.filters.status.length > 0,
  Boolean(props.filters.groupId),
  props.filters.tagIds.length > 0,
  props.isManagementView && props.filters.systemAccountId !== allSystemAccountsValue
].filter(Boolean).length)

function handleModelPrefixUpdate(value: SelectValue) {
  emit('update:modelPrefix', typeof value === 'string' ? value.trim() : '')
}

function handleGroupUpdate(value: SelectValue) {
  emit('update:groupId', typeof value === 'string' ? value : '')
  emit('search')
}

function handleGroupSelectionUpdate(value?: GroupSelection) {
  emit('update:groupSelection', value)
}

function handleSystemAccountUpdate(value: SelectValue) {
  emit('update:systemAccountId', typeof value === 'string' ? value : '')
}

function handleStatusChange(value: SelectValue) {
  const next = Array.isArray(value) ? value.filter(isAccountStatusFilterValue) : []
  emit('update:status', next)
  emit('search')
}

function handleTagChange(value: SelectValue): void {
  const tagIds = Array.isArray(value) ? value.filter((item) => typeof item === 'string' && item.trim()) : []
  emit('update:tagIds', tagIds)
  emit('update:tagSelections', resolveAccountTagSelections(tagIds, props.tagOptions, props.filters.tagSelections))
  emit('search')
}
</script>

<style scoped>
.mobile-filter-field {
  display: grid;
  gap: 8px;
  color: var(--juhe-fg-soft);
  font-size: 13px;
  font-weight: 600;
}

.mobile-filter-field :deep(.ant-select) {
  width: 100%;
}

.advanced-filter-form :deep(.ant-select) {
  width: 100%;
}
</style>
