<template>
  <article class="account-mobile-card">
    <div class="account-mobile-card-head">
      <a-checkbox v-if="showSelection" :checked="selected" :disabled="!canSelect" @change="$emit('toggle-selection')" />
      <div class="account-mobile-card-title">
        <div class="account-mobile-name-row">
          <span class="account-mobile-name">{{ accountDisplayName(account) }}</span>
          <span v-if="isAuthorizedAccount(account)" class="authorized-account-badge">（{{ authorizedAccountOwnerBadgeText(account) }}）</span>
          <a-tooltip v-if="isAuthorizedAccount(account)">
            <template #title>
              <span class="authorized-account-tooltip-text">{{ authorizedAccountTooltip(account) }}</span>
            </template>
            <InfoCircleOutlined class="authorized-account-icon" :class="authorizedAccountSourceToneClass(account)" />
          </a-tooltip>
        </div>
        <div class="account-mobile-tags">
          <a-tooltip v-if="!isFamilyAccount(account)" :title="accountScheduleSummary(account.availabilitySchedule)">
            <a-tag :color="accountScheduleTagColor(account.availabilitySchedule)">{{ accountScheduleSummary(account.availabilitySchedule) }}</a-tag>
          </a-tooltip>
          <AccountFamilyStatusTag v-if="isFamilyAccount(account)" :account="account" />
          <AccountStatusTag v-else :account="account" />
          <a-tag
            v-for="tag in account.tags ?? []"
            :key="tag.id || tag.name"
            class="account-mobile-tag-chip"
            color="blue"
          >
            {{ tag.name }}
          </a-tag>
        </div>
        <AccountModelHealthSummary
          :account="account"
          :is-management-view="isManagementView"
          @health-updated="$emit('health-updated', $event)"
        />
      </div>
    </div>

    <div class="account-mobile-meta-grid">
      <div v-if="isManagementView" class="account-mobile-meta-item">
        <span>系统账户</span>
        <strong>{{ account.systemAccountName || '-' }}</strong>
      </div>
      <div class="account-mobile-meta-item">
        <span>加入分组</span>
        <strong>{{ groupName || '未加入' }}</strong>
      </div>
      <div class="account-mobile-meta-item">
        <span>代理</span>
        <a-tooltip v-if="proxyText" :title="proxyTooltip">
          <strong :class="proxyToneClass">{{ proxyText }}</strong>
        </a-tooltip>
        <strong v-else>不使用</strong>
      </div>
      <div class="account-mobile-meta-item">
        <span>限频</span>
        <AccountConcurrencyEditor
          :current-concurrency="account.currentConcurrency"
          :editable="canEdit && !isFamilyAccount(account)"
          :editing="concurrencyEditing"
          :limit="account.concurrencyLimit"
          :rpm-current="account.rpmCurrent"
          :rpm-limit="account.rpmLimit"
          :rpm-reset-at="account.rpmResetAt"
          mobile
          :save-limits="(limits) => saveConcurrency(account, limits)"
          @cancel-edit="$emit('cancel-concurrency-edit', account.id)"
          @start-edit="$emit('start-concurrency-edit', account.id)"
        />
      </div>
      <!-- 时间计划与优先级对所有域统一展示（2026-11-21 统一账户表单）。 -->
      <div class="account-mobile-meta-item">
        <span>优先级</span>
        <div class="account-mobile-priority-row">
          <AccountPriorityEditor
            :editable="canEdit"
            :editing="priorityEditing"
            mobile
            :priority="isFamilyAccount(account) ? (account.familyTier ?? 0) : account.priority"
            :save-priority="(priority) => savePriority(account, priority)"
            @cancel-edit="$emit('cancel-priority-edit', account.id)"
            @start-edit="$emit('start-priority-edit', account.id)"
          />
          <span v-if="prioritySuffix" class="account-mobile-priority-suffix">{{ prioritySuffix }}</span>
        </div>
      </div>
      <div class="account-mobile-meta-item">
        <span>用量(日)</span>
        <AccountUsageCell
          :account="account"
          :refreshing="balanceRefreshing"
          @refresh-balance="$emit('refresh-balance')"
        />
      </div>
      <div v-if="accountDisplayExpiresAt(account)" class="account-mobile-meta-item account-mobile-meta-wide">
        <span>到期时间</span>
        <strong :class="isAccountDisplayExpired(account) ? 'expired-cell' : ''">{{ formatDateTime(accountDisplayExpiresAt(account)) }}</strong>
      </div>
    </div>

    <div class="account-mobile-card-actions">
      <template v-if="isAuthorizedAccount(account)">
        <RowActions variant="button" :actions="authorizedActions" :more-actions="menuItems" @action-click="handleActionClick" />
      </template>
      <template v-else>
        <RowActions variant="button" :actions="actions" :more-actions="moreActions" @action-click="handleActionClick" />
      </template>
    </div>
  </article>
</template>

<script setup lang="ts">
import { InfoCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import RowActions from '@/components/RowActions.vue'
import type { RowActionItem } from '@/components/rowActions'
import type { AccountListItem } from '@/types/domain'
import AccountConcurrencyEditor from './AccountConcurrencyEditor.vue'
import AccountFamilyStatusTag from './AccountFamilyStatusTag.vue'
import AccountModelHealthSummary from './AccountModelHealthSummary.vue'
import AccountPriorityEditor from './AccountPriorityEditor.vue'
import AccountStatusTag from './AccountStatusTag.vue'
import AccountUsageCell from './AccountUsageCell.vue'
import type { AccountMenuItem } from './accountActionTypes'
import {
  accountDisplayName,
  accountDisplayExpiresAt,
  isAccountDisplayExpired
} from './accountBasicFormatters'
import { accountRemovalNotice } from './accountRemovalMessages'
import { formatDateTime, isAuthorizedAccount } from './accountFormatters'
import { accountScheduleSummary, accountScheduleTagColor } from './accountAvailabilitySchedule'
import { accountMenuItemsWithClone, authorizedAccountOwnerBadgeText, authorizedAccountSourceToneClass, authorizedAccountTooltip, isFamilyAccount } from './accountRules'
import { accountProxyPresentation } from './accountProxyDisplay'

const props = defineProps<{
  account: AccountListItem
  canClone: boolean
  canDelete: boolean
  canEdit: boolean
  canSelect: boolean
  groupName?: string
  isManagementView: boolean
  menuItems: AccountMenuItem[]
  priorityEditing: boolean
  concurrencyEditing: boolean
  saveConcurrency: (account: AccountListItem, limits: { concurrencyLimit: number; rpmLimit: number }) => Promise<boolean>
  savePriority: (account: AccountListItem, priority: number) => Promise<boolean>
  selected: boolean
  balanceRefreshing?: boolean
  // 是否渲染选择框：与表格的选择列同进退，不带行选择的列表（成员子页面）不渲染。
  showSelection: boolean
}>()

const emit = defineEmits<{
  (event: 'clone'): void
  (event: 'delete'): void
  (event: 'edit'): void
  (event: 'members'): void
  (event: 'bind-group'): void
  (event: 'menu-click', menuEvent: { key: string | number }): void
  (event: 'cancel-priority-edit', accountId: string): void
  (event: 'cancel-concurrency-edit', accountId: string): void
  (event: 'refresh-balance'): void
  (event: 'health-updated', account: AccountListItem): void
  (event: 'start-priority-edit', accountId: string): void
  (event: 'start-concurrency-edit', accountId: string): void
  (event: 'test'): void
  (event: 'toggle-selection'): void
}>()

// 池绑定四态展示（代理池设计 §9.3）：移动端复用桌面同一 presentation 规则。
const proxyView = computed(() => accountProxyPresentation(props.account))

const proxyText = computed(() => proxyView.value.text ?? '')
const proxyTooltip = computed(() => proxyView.value.tooltip)
const proxyToneClass = computed(() => (proxyView.value.tone === 'error' ? 'proxy-error' : ''))
const prioritySuffix = computed(() => {
  if (!props.account.fallbackEnabled) return ''
  // 族行不是调度候选（恒不带 schedulable / effectiveAvailability）：整族备用是否生效
  // 按可调度成员数判定；名称与父行状态标签同一口径。
  if (isFamilyAccount(props.account)) {
    return (props.account.availableCount ?? 0) > 0 ? '整族备用' : '整族备用暂停'
  }
  // 与 AccountStatusTag「降级备用 / 备用暂停」同源：时间计划闸门关闭（非时间段）时不算可调度。
  const dispatchActive = props.account.effectiveAvailability?.available
    ?? (props.account.status === 'active' && props.account.schedulable)
  return dispatchActive ? '备用' : '备用暂停'
})
const actions = computed<RowActionItem[]>(() => {
  const list: RowActionItem[] = []
  if (isFamilyAccount(props.account)) {
    list.push({ key: 'members', label: '成员', icon: 'members', tone: 'info' })
  }
  if (props.canEdit) {
    list.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
  }
  if (props.canDelete && !isFamilyAccount(props.account)) {
    list.push({
      key: 'delete',
      label: '删除',
      icon: 'delete',
      tone: 'danger',
      confirmTitle: `确认删除账户 ${accountDisplayName(props.account)}？${accountRemovalNotice}`,
      confirmOkText: '删除'
    })
  }
  return list
})
const moreActions = computed<AccountMenuItem[]>(() => {
  if (isFamilyAccount(props.account)) {
    const familyDelete: AccountMenuItem = {
      key: 'delete',
      label: '删除整族',
      icon: 'delete',
      tone: 'danger'
    }
    return [
      ...props.menuItems,
      ...(props.canDelete ? [familyDelete] : [])
    ]
  }
  return accountMenuItemsWithClone(props.menuItems, props.canClone)
})
const authorizedActions = computed<RowActionItem[]>(() => {
  const list: RowActionItem[] = []
  if (props.canEdit) {
    list.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
  }
  return list
})

function handleActionClick(key: string) {
  if (key === 'members') {
    emit('members')
    return
  }
  if (key === 'bind-group') {
    emit('bind-group')
    return
  }
  if (key === 'delete') {
    emit('delete')
    return
  }
  if (key === 'edit') {
    emit('edit')
    return
  }
  if (key === 'clone') {
    emit('clone')
    return
  }
  if (key === 'test') {
    emit('test')
    return
  }
  emit('menu-click', { key })
}
</script>

<style scoped>
.account-mobile-card {
  display: grid;
  gap: 12px;
  padding: 14px;
  border: 1px solid var(--juhe-border);
  border-radius: 14px;
  background: var(--juhe-surface);
}

.account-mobile-card-head {
  display: flex;
  gap: 10px;
  align-items: flex-start;
}

.account-mobile-card-title {
  display: grid;
  min-width: 0;
  flex: 1;
  gap: 8px;
}

.account-mobile-name-row {
  display: flex;
  min-width: 0;
  gap: 6px;
  align-items: center;
}

.account-mobile-name {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg);
  font-weight: 700;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.authorized-account-badge {
  flex: 0 1 auto;
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.authorized-account-icon {
  flex: none;
  color: var(--juhe-ok);
  cursor: help;
  font-size: 14px;
}

.authorized-account-icon.source-danger {
  color: var(--juhe-danger);
}

.authorized-account-icon.source-warning {
  color: var(--juhe-warn);
}

.authorized-account-tooltip-text {
  white-space: pre-line;
}

.account-mobile-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.account-mobile-tags :deep(.ant-tag) {
  margin-inline-end: 0;
}

.provider-tag-icon {
  margin-right: 4px;
  vertical-align: -0.2em;
}

.account-mobile-tag-chip {
  max-width: 100%;
  margin-inline-end: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}

.account-mobile-meta-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

.account-mobile-meta-item {
  display: grid;
  min-width: 0;
  gap: 2px;
  padding: 8px 10px;
  border-radius: 10px;
  background: var(--juhe-surface-soft);
}

.account-mobile-meta-wide {
  grid-column: 1 / -1;
}

.account-mobile-meta-item span {
  color: var(--juhe-muted);
  font-size: 12px;
}

.account-mobile-meta-item strong {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-mobile-priority-row {
  display: flex;
  min-width: 0;
  gap: 4px;
  align-items: center;
}

.account-mobile-priority-suffix {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-mobile-card-actions {
  display: block;
}

.account-mobile-card-actions :deep(.ant-btn),
.account-mobile-card-actions :deep(.ant-dropdown-trigger),
.account-mobile-card-actions :deep(.ant-popconfirm-open) {
  width: 100%;
}

.expired-cell {
  color: var(--juhe-danger);
}

.proxy-error {
  color: var(--juhe-danger) !important;
}
</style>
