<template>
  <div v-if="summary" class="model-health">
    <button type="button" aria-haspopup="dialog" title="查看模型健康明细" @click.stop="open = true">
      <span v-if="summary.normal" class="normal">{{ summary.normal }} 正常</span>
      <span v-if="summary.abnormal" :class="summary.normal || summary.unverified ? 'abnormal' : 'all-abnormal'">
        {{ summary.abnormal }} 异常
      </span>
      <span v-if="summary.unverified" class="unverified">{{ summary.unverified }} 未验证</span>
    </button>
    <AccountModelHealthModal
      v-if="open"
      :account="account"
      :summary="summary"
      @verify="verify"
      @check="check"
      @close="open = false"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, ref } from 'vue'
import { message } from '@/lib/antd'
import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import type { HealthPath, ModelHealthRow, ModelHealthSummary } from './accountModelHealth'
import { verifyUnobservedPath } from './mockInitialVerification'
import { mockHealthPreview, verifyMockPath } from './mockModelRecovery'
import { chatTestProtocolLabel } from './accountChatDraftTest'

const AccountModelHealthModal = defineAsyncComponent(() => import('./AccountModelHealthModal.vue'))
const open = ref(false)

const props = defineProps<{
  account: AccountListItem & {
    mockModelHealth?: ModelHealthSummary
  }
}>()

const summary = computed(() => {
  if (!import.meta.env.DEV || import.meta.env.MODE !== 'chat-accounts-mock') return
  const { capabilityDomain, rowType, familyId, accessType, mockModelHealth } = props.account
  if (capabilityDomain !== 'chat' || rowType === 'family' || familyId || accessType !== 'owner') return
  if (mockModelHealth && (mockModelHealth.normal || mockModelHealth.abnormal || mockModelHealth.unverified)) {
    return mockHealthPreview(mockModelHealth)
  }
})

async function check(item: ModelHealthRow, mode: AccountSupportedEndpointMode) {
  const current = summary.value
  if (!current) return
  const result = await verifyUnobservedPath(props.account, current, item, mode)
  if (summary.value !== current || !result) return
  const target = `${item.model} · ${result.label}`
  if (result.status === 'normal') message.success(`${target} 验证成功，已标记为正常`)
  else if (result.status === 'isolated') message.warning(`${target} 验证失败，已隔离该路径`)
  else message.warning(`${target} 模拟请求超时，仍为未验证`)
}

async function verify(item: ModelHealthRow, path: HealthPath) {
  const current = summary.value
  if (!current) return
  const result = await verifyMockPath(props.account, current, item, path)
  if (summary.value !== current || !result) return
  const target = `${item.model} · ${chatTestProtocolLabel(path.protocol, path.mode)}`
  if (result === 'succeeded') message.success(`${target} 验证成功，已解除该路径隔离`)
  else message.warning(`${target} 验证失败，已保留隔离`)
}
</script>

<style scoped>
.model-health {
  display: flex;
}

.model-health button {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: none;
  color: var(--juhe-muted);
  font-family: inherit;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  line-height: 16px;
  white-space: nowrap;
  cursor: pointer;
}

.model-health button:hover,
.model-health button:focus-visible {
  color: var(--juhe-fg);
  text-decoration: underline;
  text-underline-offset: 3px;
}

.model-health span {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.model-health span::before {
  content: '';
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--dot);
}

.normal { --dot: var(--juhe-ok); }
.abnormal { --dot: var(--juhe-warn); }
.all-abnormal { --dot: var(--juhe-danger); }
.unverified { --dot: color-mix(in srgb, var(--juhe-muted) 55%, transparent); }
</style>
