<template>
  <div class="supported-models-control">
    <a-select
      :value="selectValues"
      :disabled="disabled"
      allow-clear
      mode="tags"
      :max-tag-count="singleLine ? 'responsive' : undefined"
      :max-tag-placeholder="singleLine ? collapsedCount : undefined"
      :max-tag-text-length="singleLine ? 24 : undefined"
      :filter-option="singleLine ? filterModel : false"
      :loading="loading"
      option-filter-prop="label"
      :options="displayOptions"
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
  singleLine?: boolean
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

function collapsedCount(hidden: unknown[]): string {
  return `+${hidden.length}`
}

// 折叠后仍可按原顺序找到每个已选项，不依赖目录分页或自定义名是否在目录中。
const displayOptions = computed(() => {
  if (!props.singleLine || !selectValues.value.length) return props.options
  const remaining = new Map(props.options.map(option => [option.value, option]))
  const selected = selectValues.value.map(value => {
    const option = remaining.get(value) ?? { value, label: value }
    remaining.delete(value)
    return option
  })
  return [...selected, ...remaining.values()]
})

// 目录继续远程搜索；tags 模式会自动补回已选项，需按关键词过滤这些本地候选。
function filterModel(keyword: string, option?: { label?: unknown; value?: unknown }): boolean {
  const query = keyword.trim().toLowerCase()
  return [option?.label, option?.value].some(text => String(text ?? '').toLowerCase().includes(query))
}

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
