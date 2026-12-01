<template>
  <template v-if="form.capabilityDomain === 'chat'">
    <a-form-item>
      <template #label>
        <span class="protocol-label">
          <span>支持协议</span>
          <a-tooltip title="这个账户可以承接的协议（至少一个）。可多选，创建/编辑后都可调整；上游按入站请求协议选择对应连接。">
            <QuestionCircleOutlined class="protocol-help" />
          </a-tooltip>
        </span>
      </template>
      <span v-if="!faceOptions.length" class="protocol-readonly">暂无可用协议</span>
      <span v-else-if="faceOptions.length === 1" class="protocol-readonly">{{ faceOptions[0].label }}</span>
      <a-select
        v-else
        mode="multiple"
        :value="selectedProtocols"
        :options="faceOptions"
        :max-tag-count="2"
        placeholder="选择至少一个支持协议"
        @change="handleProtocolsChange"
      />
    </a-form-item>
    <a-form-item>
      <template #label>
        <span class="protocol-label">
          <span>测试协议</span>
          <a-tooltip title="检查模型、健康检查与人工测试使用该协议；必须是已选支持协议之一。">
            <QuestionCircleOutlined class="protocol-help" />
          </a-tooltip>
        </span>
      </template>
      <span v-if="testProtocolOptions.length <= 1" class="protocol-readonly">{{ testProtocolLabel }}</span>
      <a-select
        v-else
        :value="form.testProtocol"
        :options="testProtocolOptions"
        @change="handleTestProtocolChange"
      />
    </a-form-item>
  </template>
  <a-form-item v-else>
    <template #label>协议</template>
    <span class="protocol-readonly">{{ domainLabel }}</span>
  </a-form-item>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import { ACCOUNT_CAPABILITY_DOMAIN_LABELS } from './accountCapabilityDomains'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountChatProtocolFaceOption } from './accountProtocolFaces'

const props = defineProps<{
  form: AccountFormModel
  /** 支持协议候选（父级按通用中转/厂商账户语义解析：厂商限当前档案声明面）。 */
  faceOptions: AccountChatProtocolFaceOption[]
}>()

const emit = defineEmits<{
  (event: 'update-protocols', protocols: string[]): void
  (event: 'update-test-protocol', face: string): void
}>()

const domainLabel = computed(() => ACCOUNT_CAPABILITY_DOMAIN_LABELS[props.form.capabilityDomain])

const selectedProtocols = computed(() => props.form.protocols)

// 测试协议候选 = 已选支持协议（按候选固定面顺序）。
const testProtocolOptions = computed(() => props.faceOptions.filter((option) => (
  props.form.protocols.includes(option.value)
)))

const testProtocolLabel = computed(() => {
  const option = props.faceOptions.find((item) => item.value === props.form.testProtocol)
  return option?.label ?? (props.form.testProtocol || '未选择')
})

function handleProtocolsChange(value: unknown): void {
  const protocols = Array.isArray(value) ? value.map((item) => String(item)) : []
  emit('update-protocols', protocols)
}

function handleTestProtocolChange(value: unknown): void {
  emit('update-test-protocol', String(value ?? ''))
}
</script>

<style scoped>
.protocol-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.protocol-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}

.protocol-readonly {
  display: inline-flex;
  align-items: center;
  min-height: 32px;
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
}
</style>
