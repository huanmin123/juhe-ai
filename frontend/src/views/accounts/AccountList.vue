<template>
  <ResponsiveDataList
    class="account-responsive-list"
    table-class="account-table"
    :columns="columns"
    :data-source="accounts"
    :mobile-data-source="mobileAccounts"
    row-key="id"
    :loading="loading"
    :scroll-x="tableScrollX"
    :table-scroll-y="tableScrollY"
    :pagination="pagination"
    :row-selection="rowSelection"
    mobile-pagination
    pull-refresh-enabled
    :mobile-has-more="mobileHasMore"
    :loading-more="loadingMore"
    :refreshing="refreshing"
    @change="(...args) => $emit('change', ...args)"
    @sort-change="$emit('sort-change', $event)"
    @mobile-load-more="$emit('mobile-load-more')"
    @mobile-refresh="$emit('mobile-refresh')"
  >
    <template #emptyText>
      <a-empty
        class="page-empty-card"
        :description="emptyDescription ?? (hasActiveFilters
          ? '没有匹配的账户。请调整或重置筛选条件。'
          : '还没有账户。点击「添加账户」直接开始配置。')"
      />
    </template>
    <template #bodyCell="{ column, record }">
      <AccountTableCell
        :account="record"
        :can-clone="canClone"
        :can-delete="canDelete"
        :can-edit="canEdit"
        :column-key="tableColumnKey(column)"
        :concurrency-editing="editingConcurrencyAccountId === record.id"
        :group-name="groupName"
        :menu-items="menuItems"
        :priority-editing="editingPriorityAccountId === record.id"
        :save-concurrency="saveConcurrency"
        :save-priority="savePriority"
        :balance-refreshing="balanceRefreshingIds.has(record.id)"
        :is-management-view="isManagementView"
        @bind-group="$emit('bind-group', $event)"
        @cancel-priority-edit="$emit('cancel-priority-edit', $event)"
        @cancel-concurrency-edit="$emit('cancel-concurrency-edit', $event)"
        @clone="$emit('clone', $event)"
        @delete="$emit('delete', $event.id)"
        @edit="$emit('edit', $event)"
        @members="$emit('members', $event)"
        @menu-click="$emit('menu-click', $event, record)"
        @refresh-balance="$emit('refresh-balance', $event)"
        @health-updated="$emit('health-updated', $event)"
        @start-priority-edit="$emit('start-priority-edit', $event)"
        @start-concurrency-edit="$emit('start-concurrency-edit', $event)"
        @test="$emit('test', $event)"
      />
    </template>
    <template #card="{ record }">
      <AccountMobileCard
        :account="record"
        :can-clone="canClone(record)"
        :can-delete="canDelete(record)"
        :can-edit="canEdit(record)"
        :can-select="canSelect(record)"
        :show-selection="rowSelection !== undefined"
        :group-name="groupName(record.id)"
        :is-management-view="isManagementView"
        :menu-items="menuItems(record)"
        :priority-editing="editingPriorityAccountId === record.id"
        :concurrency-editing="editingConcurrencyAccountId === record.id"
        :save-concurrency="saveConcurrency"
        :save-priority="savePriority"
        :selected="isSelected(record.id)"
        :balance-refreshing="balanceRefreshingIds.has(record.id)"
        @cancel-priority-edit="$emit('cancel-priority-edit', $event)"
        @cancel-concurrency-edit="$emit('cancel-concurrency-edit', $event)"
        @delete="$emit('delete', record.id)"
        @clone="$emit('clone', record)"
        @edit="$emit('edit', record)"
        @members="$emit('members', record)"
        @bind-group="$emit('bind-group', record)"
        @menu-click="$emit('menu-click', $event, record)"
        @refresh-balance="$emit('refresh-balance', record.id)"
        @health-updated="$emit('health-updated', $event)"
        @start-priority-edit="$emit('start-priority-edit', $event)"
        @start-concurrency-edit="$emit('start-concurrency-edit', $event)"
        @test="$emit('test', record)"
        @toggle-selection="$emit('toggle-selection', record)"
      />
    </template>
  </ResponsiveDataList>
</template>

<script setup lang="ts">
import ResponsiveDataList from '@/components/ResponsiveDataList.vue'
import type { ResponsiveDataListSort } from '@/components/responsiveDataListSorting'
import type { AccountListItem } from '@/types/domain'
import AccountMobileCard from './AccountMobileCard.vue'
import AccountTableCell from './AccountTableCell.vue'
import type { AccountMenuItem } from './accountActionTypes'
import { tableColumnKey } from './accountTableColumns'

defineProps<{
  accounts: AccountListItem[]
  canClone: (account: AccountListItem) => boolean
  canDelete: (account: AccountListItem) => boolean
  canEdit: (account: AccountListItem) => boolean
  canSelect: (account: AccountListItem) => boolean
  columns: Array<Record<string, unknown>>
  editingConcurrencyAccountId?: string
  editingPriorityAccountId?: string
  // 没有新建入口的列表（成员子页面）传入专用空态文案；不传沿用账户列表的两套文案。
  emptyDescription?: string
  groupName: (accountId: string) => string | undefined
  hasActiveFilters?: boolean
  isManagementView: boolean
  isSelected: (accountId: string) => boolean
  loading: boolean
  loadingMore: boolean
  menuItems: (account: AccountListItem) => AccountMenuItem[]
  mobileAccounts: AccountListItem[]
  mobileHasMore: boolean
  pagination: Record<string, unknown>
  refreshing: boolean
  // 不传即不出行选择（成员子页面）：表格没有选择列，移动端卡片也没有选择框。
  rowSelection?: Record<string, unknown>
  saveConcurrency: (account: AccountListItem, limits: { concurrencyLimit: number; rpmLimit: number }) => Promise<boolean>
  savePriority: (account: AccountListItem, priority: number) => Promise<boolean>
  tableScrollX: number
  tableScrollY: string
  balanceRefreshingIds: Set<string>
}>()

defineEmits<{
  (event: 'bind-group', account: AccountListItem): void
  (event: 'change', ...args: unknown[]): void
  (event: 'clone', account: AccountListItem): void
  (event: 'cancel-priority-edit', accountId: string): void
  (event: 'cancel-concurrency-edit', accountId: string): void
  (event: 'delete', accountId: string): void
  (event: 'edit', account: AccountListItem): void
  (event: 'menu-click', menuEvent: { key: string | number }, account: AccountListItem): void
  (event: 'members', account: AccountListItem): void
  (event: 'mobile-load-more'): void
  (event: 'mobile-refresh'): void
  (event: 'refresh-balance', accountId: string): void
  (event: 'health-updated', account: AccountListItem): void
  (event: 'sort-change', sorts: ResponsiveDataListSort[]): void
  (event: 'start-priority-edit', accountId: string): void
  (event: 'start-concurrency-edit', accountId: string): void
  (event: 'test', account: AccountListItem): void
  (event: 'toggle-selection', account: AccountListItem): void
}>()
</script>

<style scoped>
.account-table {
  border: 1px solid var(--juhe-border);
  border-radius: 14px;
}

.account-table :deep(.ant-table-tbody > tr > td) {
  vertical-align: middle;
}

.account-table :deep(.ant-table-cell) {
  white-space: nowrap;
}

.account-table :deep(.ant-empty) {
  margin: 12px 0;
}

@media (max-width: 900px) {
  .account-table :deep(.ant-table-cell-fix-right),
  .account-table :deep(.ant-table-cell-fix-right-first),
  .account-table :deep(.ant-table-cell-fix-right-last) {
    position: static !important;
    box-shadow: none !important;
  }
}
</style>
