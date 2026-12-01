<template>
  <div v-if="columnKey === 'name'" class="resource-name-cell">
    <span class="resource-name-text">{{ accountDisplayName(account) }}</span>
    <span v-if="isAuthorizedAccount(account)" class="authorized-account-line">
      <span class="authorized-account-badge">（{{ authorizedAccountOwnerBadgeText(account) }}）</span>
      <a-tooltip>
        <template #title>
          <span class="authorized-account-tooltip-text">{{ authorizedAccountTooltip(account) }}</span>
        </template>
        <InfoCircleOutlined class="authorized-account-icon" :class="authorizedAccountSourceToneClass(account)" />
      </a-tooltip>
    </span>
  </div>
  <a-tooltip v-else-if="columnKey === 'providerCode'" :title="providerCellText">
    <a-tag color="geekblue" class="provider-account-tag">
      <ProviderIcon class="provider-tag-icon" :name="account.providerName || providerName(account.providerCode)" :provider-code="account.providerCode" :size="14" />
      {{ providerCellText }}
    </a-tag>
  </a-tooltip>
  <span v-else-if="columnKey === 'systemAccount'" :class="account.systemAccountName ? 'name-cell' : 'muted-cell'">
    {{ account.systemAccountName || '-' }}
  </span>
  <span v-else-if="columnKey === 'notes'" class="account-notes-text">{{ account.notes || '-' }}</span>
  <template v-else-if="columnKey === 'group'">
    <a-tooltip v-if="currentGroupName" :title="currentGroupName">
      <span class="account-group-text">{{ currentGroupName }}</span>
    </a-tooltip>
    <span v-else class="muted-cell">未加入</span>
  </template>
  <AccountStatusTag v-else-if="columnKey === 'status'" :account="account" />
  <template v-else-if="columnKey === 'proxy'">
    <a-tooltip v-if="proxyText" :title="proxyTooltip">
      <a-tag :color="proxyTagColor">{{ proxyText }}</a-tag>
    </a-tooltip>
    <span v-else class="muted-cell">不使用</span>
  </template>
  <AccountConcurrencyEditor
    v-else-if="columnKey === 'concurrency'"
    :current-concurrency="account.currentConcurrency"
    :editable="canEdit(account)"
    :editing="concurrencyEditing"
    :limit="account.concurrencyLimit"
    :rpm-current="account.rpmCurrent"
    :rpm-limit="account.rpmLimit"
    :rpm-reset-at="account.rpmResetAt"
    :save-limits="(limits) => saveConcurrency(account, limits)"
    @cancel-edit="$emit('cancel-concurrency-edit', account.id)"
    @start-edit="$emit('start-concurrency-edit', account.id)"
  />
  <AccountUsageCell
    v-else-if="columnKey === 'usage'"
    :account="account"
    :refreshing="balanceRefreshing"
    :balance-details="balanceDetails"
    :balance-details-loading="balanceDetailsLoading"
    :balance-details-error="balanceDetailsError"
    :load-balance-details="loadBalanceDetails"
    @refresh-balance="$emit('refresh-balance', $event)"
    @balance-details-request="$emit('balance-details-request', $event)"
  />
  <AccountTagsCell v-else-if="columnKey === 'tags'" :account="account" />
  <AccountPriorityEditor
    v-else-if="columnKey === 'priority'"
    :editable="canEdit(account)"
    :editing="priorityEditing"
    :priority="account.priority"
    :save-priority="(priority) => savePriority(account, priority)"
    @cancel-edit="$emit('cancel-priority-edit', account.id)"
    @start-edit="$emit('start-priority-edit', account.id)"
  />
  <template v-else-if="columnKey === 'lastUsedAt'">
    {{ formatDateTime(accountLastUsedAt(account)) }}
  </template>
  <span v-else-if="columnKey === 'accountExpiresAt'" :class="isAccountDisplayExpired(account) ? 'expired-cell' : 'muted-cell'">
    {{ formatDateTime(accountDisplayExpiresAt(account)) }}
  </span>
  <template v-else-if="columnKey === 'availabilitySchedule'">
    <a-tooltip :title="accountScheduleSummary(account.availabilitySchedule)">
      <a-tag class="schedule-tag" :color="accountScheduleTagColor(account.availabilitySchedule)">
        {{ accountScheduleSummary(account.availabilitySchedule) }}
      </a-tag>
    </a-tooltip>
  </template>
  <AccountRowActions
    v-else-if="columnKey === 'actions'"
    :account="account"
    :can-clone="canClone(account)"
    :can-delete="canDelete(account)"
    :can-edit="canEdit(account)"
    :group-name="groupName(account.id)"
    :menu-items="menuItems(account)"
    @bind-group="$emit('bind-group', account)"
    @clone="$emit('clone', account)"
    @delete="$emit('delete', account)"
    @edit="$emit('edit', account)"
    @menu-click="$emit('menu-click', $event, account)"
    @test="$emit('test', account)"
  />
</template>

<script setup lang="ts">
import { InfoCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import ProviderIcon from '@/components/ProviderIcon.vue'
import type { AccountBalanceDetails, AccountListItem, ProxyProfileOptionSummary } from '@/types/domain'
import AccountConcurrencyEditor from './AccountConcurrencyEditor.vue'
import AccountPriorityEditor from './AccountPriorityEditor.vue'
import AccountRowActions from './AccountRowActions.vue'
import AccountStatusTag from './AccountStatusTag.vue'
import AccountTagsCell from './AccountTagsCell.vue'
import AccountUsageCell from './AccountUsageCell.vue'
import type { AccountMenuItem } from './accountActionTypes'
import {
  accountDisplayName,
  accountLastUsedAt,
  accountDisplayExpiresAt,
  isAccountDisplayExpired
} from './accountBasicFormatters'
import { formatDateTime, isAuthorizedAccount } from './accountFormatters'
import { accountScheduleSummary, accountScheduleTagColor } from './accountAvailabilitySchedule'
import { authorizedAccountOwnerBadgeText, authorizedAccountSourceToneClass, authorizedAccountTooltip } from './accountRules'
import { accountIdentityProtocolTextForAccount } from './accountProtocolFaces'
import { accountProxyPresentation } from './accountProxyDisplay'

defineEmits<{
  (event: 'bind-group', account: AccountListItem): void
  (event: 'clone', account: AccountListItem): void
  (event: 'delete', account: AccountListItem): void
  (event: 'edit', account: AccountListItem): void
  (event: 'menu-click', menuEvent: { key: string | number }, account: AccountListItem): void
  (event: 'cancel-priority-edit', accountId: string): void
  (event: 'cancel-concurrency-edit', accountId: string): void
  (event: 'refresh-balance', accountId: string): void
  (event: 'balance-details-request', accountId: string): void
  (event: 'start-priority-edit', accountId: string): void
  (event: 'start-concurrency-edit', accountId: string): void
  (event: 'test', account: AccountListItem): void
}>()

const props = defineProps<{
  account: AccountListItem
  canClone: (account: AccountListItem) => boolean
  canDelete: (account: AccountListItem) => boolean
  canEdit: (account: AccountListItem) => boolean
  columnKey: string
  concurrencyEditing: boolean
  groupName: (accountId: string) => string | undefined
  menuItems: (account: AccountListItem) => AccountMenuItem[]
  providerName: (providerCode?: string) => string
  priorityEditing: boolean
  proxy: (proxyProfileId?: string) => ProxyProfileOptionSummary | undefined
  saveConcurrency: (account: AccountListItem, limits: { concurrencyLimit: number; rpmLimit: number }) => Promise<boolean>
  savePriority: (account: AccountListItem, priority: number) => Promise<boolean>
  balanceRefreshing?: boolean
  balanceDetails?: AccountBalanceDetails
  balanceDetailsLoading?: boolean
  balanceDetailsError?: string
  loadBalanceDetails?: (accountId: string) => Promise<AccountBalanceDetails>
}>()

const currentGroupName = computed(() => props.groupName(props.account.id))

// C280：协议是账户身份事实，桌面列表与编辑标题徽章同口径显示
// `厂商 · 协议全名`，同供应商的 Chat Completions / Responses 账户可区分。
const providerCellText = computed(() => {
  const vendor = props.account.providerName || props.providerName(props.account.providerCode)
  return `${vendor} · ${accountIdentityProtocolTextForAccount(props.account)}`
})

// 池绑定四态展示（代理池设计 §9.3）：proxyTargetType + proxyMember*/proxyPool* 驱动，
// 池账户不再误显示「不使用」；直接代理保持原有名称（类型）标签与 tooltip。
const proxyView = computed(() => accountProxyPresentation(props.account, props.proxy(props.account.proxyProfileId)))

const proxyText = computed(() => proxyView.value.text ?? '')
const proxyTagColor = computed(() => {
  if (proxyView.value.tone === 'error') return 'red'
  if (proxyView.value.tone === 'pending') return 'gold'
  if (proxyView.value.unknown) return 'orange'
  if (proxyView.value.unavailable) return 'red'
  return proxyView.value.text ? 'cyan' : 'orange'
})
const proxyTooltip = computed(() => proxyView.value.tooltip)
</script>

<style scoped>
.provider-tag-icon {
  margin-right: 4px;
  vertical-align: -0.2em;
}

.provider-account-tag {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-group-text {
  display: block;
  width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-notes-text {
  display: block;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.expired-cell {
  color: var(--juhe-danger);
}

.schedule-tag {
  max-width: 100%;
  margin-inline-end: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.resource-name-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

/* 授权信息独立成第二行（授权方徽标 + 状态图标），不再挤压名称列宽度。 */
.authorized-account-line {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
}

.resource-name-text {
  display: block;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.authorized-account-badge {
  flex: 0 1 auto;
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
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

</style>
