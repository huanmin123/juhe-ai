<template>
  <div class="health-check-config-grid">
    <a-form-item required>
      <template #label>
        <span class="check-model-label">
          <span>检查模型</span>
          <span v-if="autoHintText" class="check-model-auto-hint">{{ autoHintText }}</span>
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
        placeholder="同步上游模型后自动推荐"
        show-search
      />
    </a-form-item>
  </div>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { AccountFormModel } from './accountFormTypes'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { exactSupportedModelNames } from './accountSupportedModels'

const props = defineProps<{
  editing: boolean
  form: AccountFormModel
  modelOptions: AccountModelSelectOption[]
  modelsLoading: boolean
  protocolCode?: string
  protocolVersion?: string
}>()

const checkModelTooltip = '推荐由上游目录自动选择；可手动调整。后台激活检查、周期健康检查和恢复探测使用该模型。'
// 账户唯一形态是 API Key，检查模型恒为创建/编辑必填（保存校验同源）。
const checkModelRequired = true
const autoHintText = computed(() => (props.editing ? '' : '自动推荐'))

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
.health-check-config-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

.check-model-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.check-model-auto-hint {
  color: var(--juhe-faint);
  font-size: 11px;
  font-weight: 400;
}

.check-model-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}

@media (max-width: 768px) {
  .health-check-config-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
