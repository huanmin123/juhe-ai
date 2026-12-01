<template>
  <a-form-item>
    <template #label>
      <span class="protocol-label">
        <span>协议</span>
        <a-tooltip title="账户只承接所选协议；创建后不可修改。">
          <QuestionCircleOutlined class="protocol-help" />
        </a-tooltip>
      </span>
    </template>
    <span v-if="readonly" class="protocol-readonly">{{ readonlyText }}</span>
    <a-select
      v-else
      :options="options"
      :value="selectedValue"
      @change="handleChange"
    />
  </a-form-item>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import { ACCOUNT_CAPABILITY_DOMAIN_LABELS } from './accountCapabilityDomains'
import type { AccountFormModel } from './accountFormTypes'
import {
  accountIdentityProtocolText,
  accountProtocolChoiceOptions,
  type AccountProtocolChoiceOption
} from './accountProtocolFaces'

const props = defineProps<{
  editing: boolean
  form: AccountFormModel
  provider?: ProviderDefinition
  selectedProfile?: ProviderProtocolProfileDefinition
}>()

const emit = defineEmits<{
  (event: 'select-protocol-choice', choice: { profileId: string; face: string }): void
}>()

// 选项 = 当前供应商当前域启用档案 × connector-options 声明的协议（一个账户恰好
// 一个协议，表单默认选中档案首个声明面）；非 chat 域不提供协议选择（只读展示域名）。
const options = computed<AccountProtocolChoiceOption[]>(() => accountProtocolChoiceOptions({
  profiles: props.provider?.protocolProfiles ?? [],
  defaultProfileId: props.provider?.defaultProtocolProfileId,
  capabilityDomain: props.form.capabilityDomain
}))

const currentProfileId = computed(() => props.selectedProfile?.id ?? props.form.providerProtocolProfileId)
const selectedValue = computed(() => options.value.find((option) => (
  option.profileId === currentProfileId.value
  && option.face === props.form.protocolFace.trim()
))?.value)

// 编辑态、单选项、非 chat 域与投影缺失一律静态文本（不渲染 disabled select）。
// 创建态表单 protocolFace 已由默认档案回填首面，静态文案统一走身份面文案层。
const readonly = computed(() => (
  props.editing
  || props.form.capabilityDomain !== 'chat'
  || options.value.length <= 1
))

const readonlyText = computed(() => {
  if (props.form.capabilityDomain !== 'chat') {
    return ACCOUNT_CAPABILITY_DOMAIN_LABELS[props.form.capabilityDomain]
  }
  if (!options.value.length) return '暂无可用协议'
  // 创建态单选项：协议即该项的协议全名；编辑态按账户已落协议值显示。
  if (!props.editing && options.value.length === 1) return options.value[0].label
  return accountIdentityProtocolText({
    protocolFace: props.form.protocolFace,
    capabilityDomain: props.form.capabilityDomain
  })
})

function handleChange(value: unknown): void {
  const option = options.value.find((item) => item.value === String(value))
  if (!option) return
  emit('select-protocol-choice', { profileId: option.profileId, face: option.face })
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
