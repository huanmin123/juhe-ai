<template>
  <div class="supported-models-control">
    <a-select
      :value="selectValues"
      :disabled="disabled"
      allow-clear
      mode="tags"
      :filter-option="false"
      :loading="loading"
      option-filter-prop="label"
      :options="options"
      :placeholder="placeholder"
      show-search
      @update:value="handleUpdate"
      @dropdown-visible-change="$emit('dropdown-visible-change', $event)"
      @search="$emit('search', $event)"
    >
      <template v-if="modelsTruncated" #dropdownRender="{ menuNode }">
        <ModelOptionsTruncatedHint :menu-node="menuNode" />
      </template>
    </a-select>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import { ModelOptionsTruncatedHint } from '@/components/ModelOptionsTruncatedHint'
import type { AccountSupportedModelInput } from '@/types/domain'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { normalizeSupportedModelInputs, supportModelInputFromText } from './accountSupportedModels'

const props = withDefaults(defineProps<{
  modelValue: AccountSupportedModelInput[]
  options: AccountModelSelectOption[]
  loading?: boolean
  disabled?: boolean
  placeholder?: string
  modelsTruncated?: boolean
}>(), {
  loading: false,
  disabled: false,
  placeholder: '选择或输入这个账户支持的上游模型',
  modelsTruncated: false
})

const emit = defineEmits<{
  (event: 'update:modelValue', value: AccountSupportedModelInput[]): void
  (event: 'dropdown-visible-change', value: boolean): void
  (event: 'search', value: string): void
}>()

// a-select 的 tags 模式以字符串承载；末尾单星是 prefix 模式的名字本身标记，
// 与后端 upstream_model 保存形状一致（prefix 名字本身携带末尾星号）。
const selectValues = computed(() => normalizeSupportedModelInputs(props.modelValue).map((item) => item.model))

function handleUpdate(values: string[]): void {
  emit('update:modelValue', normalizeSupportedModelInputs(
    (values ?? []).map((value) => supportModelInputFromText(value)).filter((item): item is AccountSupportedModelInput => Boolean(item))
  ))
}
</script>

<style scoped>
.supported-models-control {
  min-width: 0;
}
</style>
