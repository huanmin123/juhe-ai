<template>
  <a-modal
    :open="open"
    title="确认批量删除账户"
    ok-text="删除"
    cancel-text="取消"
    :confirm-loading="loading"
    :ok-button-props="{ danger: true, disabled: !accounts.length }"
    @cancel="emit('cancel')"
    @ok="emit('ok')"
    @update:open="emit('update:open', $event)"
  >
    <div class="batch-delete-confirm">
      <p class="batch-delete-summary">将删除以下 {{ accounts.length }} 个账户。{{ accountRemovalNotice }}</p>
      <p v-if="familyCount" class="batch-delete-family-hint">
        其中 {{ familyCount }} 个父账户会连同其全部子账户一并删除（共 {{ familyMemberTotal }} 个子账户），且不可恢复。
      </p>
      <div class="batch-delete-list">
        <div v-for="account in accounts" :key="account.id" class="batch-delete-item">
          <span class="batch-delete-name">{{ accountDisplayName(account) }}</span>
          <span class="batch-delete-meta">
            <span v-if="account.rowType === 'family'">整族 {{ account.memberCount ?? 0 }} 个子账户</span>
            <span>{{ providerName(account.driverCode) }}</span>
            <span v-if="isManagementView && account.systemAccountName">系统账户：{{ account.systemAccountName }}</span>
          </span>
        </div>
      </div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { AccountListItem } from '@/types/domain'
import { accountDisplayName } from './accountBasicFormatters'
import { accountRemovalNotice } from './accountRemovalMessages'

const props = defineProps<{
  accounts: AccountListItem[]
  isManagementView: boolean
  loading: boolean
  open: boolean
  providerName: (providerCode: string) => string
}>()

// 父行删除是整族删除：批量确认里点名子账户数量，避免只看到父行名称。
const familyAccounts = computed(() => props.accounts.filter((account) => account.rowType === 'family'))
const familyCount = computed(() => familyAccounts.value.length)
const familyMemberTotal = computed(() => familyAccounts.value.reduce(
  (total, account) => total + Math.max(0, account.memberCount ?? 0),
  0
))

const emit = defineEmits<{
  (event: 'cancel'): void
  (event: 'ok'): void
  (event: 'update:open', open: boolean): void
}>()
</script>

<style scoped>
.batch-delete-confirm {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.batch-delete-summary {
  margin: 0;
  color: var(--juhe-fg);
}

.batch-delete-family-hint {
  margin: 0;
  padding: 8px 10px;
  border: 1px solid var(--juhe-border-strong);
  border-radius: 8px;
  background: var(--juhe-surface-soft);
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 1.6;
}

.batch-delete-list {
  max-height: 320px;
  overflow: auto;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
}

.batch-delete-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 12px;
  border-bottom: 1px solid var(--juhe-border);
}

.batch-delete-item:last-child {
  border-bottom: 0;
}

.batch-delete-name {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg);
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.batch-delete-meta {
  display: flex;
  flex-shrink: 0;
  gap: 8px;
  color: var(--juhe-muted);
  font-size: 12px;
  white-space: nowrap;
}

@media (max-width: 900px) {
  .batch-delete-item {
    align-items: flex-start;
    flex-direction: column;
  }

  .batch-delete-meta {
    flex-wrap: wrap;
    white-space: normal;
  }
}
</style>
