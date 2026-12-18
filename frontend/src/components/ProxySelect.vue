<template>
  <CachedSelect
    :value="displayValue"
    :allow-clear="allowClear"
    :disabled="disabled"
    :loading="loading"
    :options="selectOptions"
    :placeholder="placeholder"
    :cache-key="proxyPoolCacheKey"
    :preference-key="preferenceKey"
    :filter-option="filterOption"
    v-bind="$attrs"
    @change="handleChange"
    @dropdown-visible-change="handleDropdownVisibleChange"
    @search="handleSearch"
    @update:value="handleUpdateValue"
  />
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'

import CachedSelect from '@/components/CachedSelect.vue'
import {
  PROXY_POOL_MISSING_LABEL,
  proxyPoolLabelForId,
  proxyPoolOptionLabel,
  proxyPoolSelectionForId,
  rememberProxyPoolLabels,
  rememberProxyPoolSelection,
  type ProxyPoolOptionLike,
  type SelectOption
} from '@/shared/proxyLabelCache'

defineOptions({
  inheritAttrs: false
})

// 代理池单值选择器（代理池设计 §9.2/§9.5）：
// - 值编码为裸池 id；账户/批量/族只提交 proxyPoolId，不再存在 profile/pool 复合值编码；
// - 标签缓存只保留池语义（proxyPools 独立 key），候选未就绪时按池缓存注入选中项，
//   名称缺失（池已删除）显示统一占位，不把裸池 id 原样展示。
const props = withDefaults(defineProps<{
  value?: string
  pools?: ProxyPoolOptionLike[]
  cacheKey?: string
  preferenceKey?: string
  allowClear?: boolean
  disabled?: boolean
  loading?: boolean
  filterOption?: boolean | ((input: string, option: SelectOption) => boolean)
  placeholder?: string
}>(), {
  pools: () => [],
  cacheKey: 'proxyPools',
  preferenceKey: undefined,
  allowClear: false,
  disabled: false,
  loading: false,
  filterOption: false,
  placeholder: '输入代理池名称搜索'
})

const emit = defineEmits<{
  (event: 'update:value', value: string | undefined): void
  (event: 'change', value: string | undefined, option: unknown): void
  (event: 'dropdownVisibleChange', open: boolean): void
  (event: 'search', value: string): void
}>()

const proxyPoolCacheKey = computed(() => props.cacheKey || 'proxyPools')
const displayValue = computed(() => props.value)
const selectedId = computed(() => props.value?.trim() || undefined)

// 候选来自主窗口（启用池）∪ 当前已选池回填；已选池缺名称时注入占位，
// 避免 CachedSelect 以裸池 id 作为隐藏 option label 展示。
const selectOptions = computed<SelectOption[]>(() => {
  const base: SelectOption[] = props.pools.map((pool) => ({
    label: proxyPoolOptionLabel(pool),
    value: pool.id,
    disabled: pool.enabled === false
  }))
  const id = selectedId.value
  if (!id || base.some((option) => option.value === id)) return base
  const selection = proxyPoolSelectionForId(id, props.pools)
  return [
    ...base,
    {
      label: selection?.name ?? PROXY_POOL_MISSING_LABEL,
      value: id,
      ...(selection ? {} : { disabled: true })
    }
  ]
})

watch(
  () => props.pools,
  (pools) => rememberProxyPoolLabels(pools),
  { immediate: true }
)
watch(
  selectedId,
  (id) => rememberSelectedPoolLabel(id),
  { immediate: true }
)

function handleUpdateValue(value: string | string[] | undefined) {
  const normalized = normalizeSelectValue(value)
  rememberSelectedPoolLabel(normalized)
  emit('update:value', normalized)
}

function handleChange(value: string | string[] | undefined, option: unknown) {
  const normalized = normalizeSelectValue(value)
  rememberSelectedPoolLabel(normalized)
  emit('change', normalized, option)
}

function handleDropdownVisibleChange(open: boolean) {
  emit('dropdownVisibleChange', open)
}

function handleSearch(value: string) {
  emit('search', value)
}

function normalizeSelectValue(value: string | string[] | undefined): string | undefined {
  if (Array.isArray(value)) return value[0]?.trim() || undefined
  return value?.trim() || undefined
}

function rememberSelectedPoolLabel(id: string | undefined): void {
  if (!id) return
  const pool = props.pools.find((item) => item.id === id)
  if (pool?.name?.trim()) {
    rememberProxyPoolSelection({ id, name: proxyPoolOptionLabel(pool) })
    return
  }
  const cached = proxyPoolLabelForId(id)
  if (cached) rememberProxyPoolSelection({ id, name: cached })
}
</script>