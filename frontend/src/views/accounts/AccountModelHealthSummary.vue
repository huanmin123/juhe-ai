<template>
  <div v-if="summary" class="model-health">
    <button type="button" aria-haspopup="dialog" title="查看模型健康明细" @click.stop="openHealth">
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
      :loading="loading"
      :error="error"
      :is-management-view="isManagementView"
      :scope-params="scopeParams"
      @close="open = false"
      @refresh="loadDetail"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, ref, shallowRef, watch } from 'vue'
import { api } from '@/api/client'
import { extractApiErrorMessage } from '@/shared/apiError'
import type { AccountListItem } from '@/types/domain'
import { accountOperationScopeParams } from './accountOperationScope'
import { modelHealthSummaryFromResponse, type ModelHealthSummary } from './accountModelHealth'
import { mockHealthPreview } from './mockModelRecovery'

const AccountModelHealthModal = defineAsyncComponent(() => import('./AccountModelHealthModal.vue'))
const open = ref(false)
const loading = ref(false)
const error = ref('')
const detail = shallowRef<ModelHealthSummary>()
const emit = defineEmits<{ (event: 'health-updated', account: AccountListItem): void }>()
let requestId = 0

const props = defineProps<{
  account: AccountListItem & {
    mockModelHealth?: ModelHealthSummary
  }
  isManagementView?: boolean
}>()

const summary = computed(() => {
  const { capabilityDomain, rowType, familyId, accessType, mockModelHealth } = props.account
  if (capabilityDomain !== 'chat' || rowType === 'family' || familyId) return
  if (import.meta.env.DEV && import.meta.env.MODE === 'chat-accounts-mock') {
    if (accessType !== 'owner') return
    if (mockModelHealth && (mockModelHealth.normal || mockModelHealth.abnormal || mockModelHealth.unverified)) {
      return mockHealthPreview(mockModelHealth)
    }
    return
  }
  const counts = props.account.modelHealthSummary
  if (!counts || counts.total <= 0) return
  return open.value && detail.value ? detail.value : { ...counts, models: [] }
})

const isMock = computed(() => import.meta.env.DEV && import.meta.env.MODE === 'chat-accounts-mock')
const scopeParams = computed(() => props.isManagementView
  ? accountOperationScopeParams(props.account)
  : undefined)

watch([() => props.account.id, () => props.account.configRevision], () => {
  requestId++
  open.value = false
  detail.value = undefined
  error.value = ''
})

async function loadDetail() {
  if (isMock.value) return
  const current = ++requestId
  loading.value = true
  error.value = ''
  try {
    const response = props.isManagementView
      ? await api.accounts.modelHealth(props.account.id, {
          page: 1,
          pageSize: 200,
          ...scopeParams.value
        })
      : await api.myAccounts.modelHealth(props.account.id, { page: 1, pageSize: 200 })
    if (current !== requestId) return
    detail.value = modelHealthSummaryFromResponse(response)
    const counts = props.account.modelHealthSummary
    const next = response.summary
    if (counts && (counts.normal !== next.normal || counts.abnormal !== next.abnormal || counts.unverified !== next.unverified)) {
      emit('health-updated', { ...props.account, modelHealthSummary: next })
    }
  } catch (cause) {
    if (current === requestId) error.value = extractApiErrorMessage(cause, '加载模型健康明细失败')
  } finally {
    if (current === requestId) loading.value = false
  }
}

async function openHealth() {
  open.value = true
  if (isMock.value) return
  await loadDetail()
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
