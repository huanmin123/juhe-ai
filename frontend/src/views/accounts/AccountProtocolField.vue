<template>
  <a-form-item v-if="form.capabilityDomain === 'chat'">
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
  <a-form-item v-else>
    <template #label>
      <span class="protocol-label">
        <span>协议</span>
        <a-tooltip :title="domainProtocolTooltip">
          <QuestionCircleOutlined class="protocol-help" />
        </a-tooltip>
      </span>
    </template>
    <a-select
      class="domain-protocol-select"
      :value="domainProtocolValueForSelect"
      :options="domainProtocolSelectOptions"
      :disabled="domainProtocolLocked"
      :placeholder="domainProtocolPlaceholder"
      @change="handleDomainProtocolChange"
    />
  </a-form-item>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { AccountFormModel } from './accountFormTypes'
import type { AccountChatProtocolFaceOption, AccountDomainProtocolOption } from './accountProtocolFaces'

/** 当前档案解析不到五域协议时的下拉哨兵（追加为禁用的「协议未知」项）。 */
const UNKNOWN_DOMAIN_PROTOCOL_VALUE = '__unknown__'

const props = withDefaults(defineProps<{
  form: AccountFormModel
  /** 支持协议候选（父级按通用中转/厂商账户语义解析：厂商限当前档案声明面）。 */
  faceOptions: AccountChatProtocolFaceOption[]
  /** 五域协议候选（connector-options domainProtocol 投影，通用中转代表固定首位）。 */
  domainProtocolOptions?: AccountDomainProtocolOption[]
  /** 编辑态或唯一候选：下拉禁用但仍显示选中项。 */
  domainProtocolLocked?: boolean
  /** 当前档案在该能力域解析出的上游协议 code；空值显示「协议未知」。 */
  domainProtocolValue?: string
  /** 五域协议候选装载态（connector-options 投影按需加载）：区分「加载中」与「暂无可选」。 */
  domainProtocolLoading?: boolean
  /** 编辑态（仅用于五域协议帮助文案的三态选择；chat 域行为不变）。 */
  editing?: boolean
}>(), {
  domainProtocolOptions: () => [],
  domainProtocolLocked: false,
  domainProtocolValue: '',
  domainProtocolLoading: false,
  editing: false
})

const emit = defineEmits<{
  (event: 'update-protocols', protocols: string[]): void
  (event: 'select-domain-protocol', code: string): void
}>()

const selectedProtocols = computed(() => props.form.protocols)

const domainProtocolSelectOptions = computed(() => {
  const options = props.domainProtocolOptions.map((option) => ({ value: option.value, label: option.label }))
  // 候选未就绪（投影加载中）时不追加哨兵，由占位文案承接，避免闪现「协议未知」。
  if (!options.length) return options
  if (props.domainProtocolValue && options.some((option) => option.value === props.domainProtocolValue)) {
    return options
  }
  return [...options, { value: UNKNOWN_DOMAIN_PROTOCOL_VALUE, label: '协议未知', disabled: true }]
})

const domainProtocolValueForSelect = computed(() => {
  const value = props.domainProtocolValue?.trim()
  if (value && props.domainProtocolOptions.some((option) => option.value === value)) {
    return value
  }
  return props.domainProtocolOptions.length ? UNKNOWN_DOMAIN_PROTOCOL_VALUE : undefined
})

const domainProtocolPlaceholder = computed(() => (
  props.domainProtocolLoading ? '协议候选加载中…' : '暂无可用协议'
))

const domainProtocolTooltip = computed(() => {
  if (props.editing) {
    return '协议在创建后不可更改；需要更换协议请新建账户。'
  }
  if (props.domainProtocolLoading && props.domainProtocolOptions.length === 0) {
    return '正在加载该能力域可用的上游协议。'
  }
  if (props.domainProtocolOptions.length === 0) {
    return '当前能力域暂无可用的上游协议，请刷新或检查连接器配置。'
  }
  if (props.domainProtocolOptions.length === 1) {
    return '该能力域目前只有一种上游协议，创建后不可更改。'
  }
  return '选择上游协议：通用中转按 OpenAI 兼容接口对接你的中转站；厂商原生协议按该厂商官方接口对接，创建后不可更改。'
})

function handleProtocolsChange(value: unknown): void {
  const protocols = Array.isArray(value) ? value.map((item) => String(item)) : []
  emit('update-protocols', protocols)
}

function handleDomainProtocolChange(value: unknown): void {
  const code = String(value ?? '').trim()
  if (!code || code === UNKNOWN_DOMAIN_PROTOCOL_VALUE) return
  emit('select-domain-protocol', code)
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

/* 锁定态保留灰底与箭头，仅提高已选中项文字对比度（占位符仍保持浅色）。 */
:deep(.domain-protocol-select.ant-select-disabled .ant-select-selection-item) {
  color: var(--juhe-fg-soft);
}
</style>
