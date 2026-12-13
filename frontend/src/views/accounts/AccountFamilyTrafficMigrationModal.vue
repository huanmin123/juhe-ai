<template>
  <a-modal
    :open="open"
    title="迁移整族流量"
    :width="560"
    :confirm-loading="saving"
    :ok-button-props="{ danger: sourceStatus === 'disabled', disabled: !targetAccountId }"
    ok-text="确认迁移"
    cancel-text="取消"
    @ok="submit"
    @cancel="$emit('close')"
  >
    <AccountFamilyNotice
      class="family-migrate-notice"
      title="整族迁移"
      :description="`将迁移「${family?.name ?? '-'}」全部 ${memberCount} 个子账户已绑定的客户端会话到目标账户；不会打断当前连接，目标满载时按候选顺序降级。`"
    />
    <a-form layout="vertical">
      <a-form-item label="当前父账户">
        <a-input :value="family?.name || '-'" readonly />
      </a-form-item>
      <a-form-item
        label="目标账户"
        required
        tooltip="只显示同分组内可调度的独立账户；子账户不能作为整族迁移目标。"
      >
        <a-select
          v-model:value="targetAccountId"
          :options="targetOptions"
          :loading="targetSearching"
          show-search
          :filter-option="false"
          placeholder="输入账户名称搜索目标账户"
          @search="handleSearch"
        />
      </a-form-item>
      <a-form-item label="迁移后子账户状态" tooltip="整族动作会覆盖全部可调度子账户；不可调度子账户没有可迁会话，会被跳过。选择“不影响子账户”只改绑已有会话，子账户仍参与调度，新请求仍可能回到原子账户。">
        <a-radio-group v-model:value="sourceStatus">
          <a-radio value="temporary_unavailable">临时不可调用</a-radio>
          <a-radio value="disabled">停用子账户</a-radio>
          <a-radio value="unchanged">不影响子账户（仅迁已有会话）</a-radio>
        </a-radio-group>
      </a-form-item>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'

import type { AccountFamilyDetail } from '@/types/domain'
import AccountFamilyNotice from './AccountFamilyNotice.vue'

type FamilySourceStatus = 'unchanged' | 'temporary_unavailable' | 'disabled'

const props = defineProps<{
  open: boolean
  family?: AccountFamilyDetail
  saving?: boolean
  targetOptions: Array<{ label: string; value: string }>
  targetSearching?: boolean
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'search', value: string): void
  (event: 'submit', payload: { targetAccountId: string; sourceStatus: FamilySourceStatus }): void
}>()

const targetAccountId = ref('')
const sourceStatus = ref<FamilySourceStatus>('temporary_unavailable')
const memberCount = computed(() => props.family?.memberCount ?? 0)

watch(
  () => [props.open, props.family?.id] as const,
  ([open]) => {
    if (!open) return
    targetAccountId.value = ''
    sourceStatus.value = 'temporary_unavailable'
  },
  { immediate: true }
)

function handleSearch(value: string): void {
  // 远程结果替换后旧选中项可能不在新列表里，先清空再由用户重新选择。
  targetAccountId.value = ''
  emit('search', value)
}

function submit(): void {
  if (!targetAccountId.value) return
  emit('submit', { targetAccountId: targetAccountId.value, sourceStatus: sourceStatus.value })
}
</script>

<style scoped>
.family-migrate-notice {
  margin-bottom: 16px;
}
</style>
