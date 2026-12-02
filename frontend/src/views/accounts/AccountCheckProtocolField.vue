<template>
  <a-form-item v-if="form.capabilityDomain === 'chat'">
    <template #label>
      <span class="check-protocol-label">
        <span>检查协议</span>
        <a-tooltip title="健康检查、检查模型与人工测试使用该协议；必须是已选支持协议之一。">
          <QuestionCircleOutlined class="check-protocol-help" />
        </a-tooltip>
      </span>
    </template>
    <span v-if="options.length <= 1" class="check-protocol-readonly">{{ selectedLabel }}</span>
    <a-select
      v-else
      :value="form.testProtocol"
      :options="options"
      @change="handleChange"
    />
  </a-form-item>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { AccountFormModel } from './accountFormTypes'
import type { AccountChatProtocolFaceOption } from './accountProtocolFaces'

const props = defineProps<{
  form: AccountFormModel
  /** 检查协议候选 = 已选支持协议（按候选固定面顺序）。 */
  faceOptions: AccountChatProtocolFaceOption[]
}>()

const emit = defineEmits<{
  (event: 'update-test-protocol', face: string): void
}>()

const options = computed(() => props.faceOptions.filter((option) => (
  props.form.protocols.includes(option.value)
)))

const selectedLabel = computed(() => {
  const option = props.faceOptions.find((item) => item.value === props.form.testProtocol)
  return option?.label ?? (props.form.testProtocol || '未选择')
})

function handleChange(value: unknown): void {
  emit('update-test-protocol', String(value ?? ''))
}
</script>

<style scoped>
.check-protocol-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.check-protocol-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}

.check-protocol-readonly {
  display: inline-flex;
  align-items: center;
  min-height: 32px;
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
}
</style>
