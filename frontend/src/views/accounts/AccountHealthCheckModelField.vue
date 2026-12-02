<template>
  <a-form-item required>
    <template #label>
      <span class="check-model-label">
        <span>检查模型</span>
        <a-tooltip :title="checkModelTooltip">
          <QuestionCircleOutlined class="check-model-help" />
        </a-tooltip>
      </span>
    </template>
    <a-select
      v-model:value="form.healthCheckModel"
      :disabled="!options.length"
      :loading="modelsLoading"
      option-filter-prop="label"
      :options="options"
      placeholder="从支持模型中选择检查模型"
      show-search
    />
  </a-form-item>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { AccountFormModel } from './accountFormTypes'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { exactSupportedModelNames } from './accountSupportedModels'

const props = defineProps<{
  form: AccountFormModel
  modelOptions: AccountModelSelectOption[]
  modelsLoading: boolean
  protocolCode?: string
  protocolVersion?: string
}>()

const checkModelTooltip = '从支持模型的精确匹配项中选择；后台激活检查、周期健康检查、恢复探测与人工测试使用该模型。'

const options = computed(() => {
  const labels = new Map(props.modelOptions.map((option) => [option.value, option.label]))
  // 检查模型必须是 exact 支持项（§5.3）：prefix 通配不是具体名，不能充当锚点。
  return exactSupportedModelNames(props.form.supportedModels)
    .map((model) => ({
      label: labels.get(model) ?? model,
      value: model
    }))
})
</script>

<style scoped>
.check-model-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.check-model-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}
</style>
