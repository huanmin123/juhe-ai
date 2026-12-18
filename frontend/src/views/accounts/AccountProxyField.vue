<template>
  <a-form-item
    class="account-proxy-field"
    label="代理池"
    tooltip="仅影响这个账号访问上游供应商时使用的代理：选择代理池后每次请求按池策略分配成员。不使用代理（留空）时直接按 Base URL 访问上游。"
  >
    <ProxySelect
      v-model:value="proxyPoolValue"
      allow-clear
      :disabled="authorizedEditing"
      :loading="proxyOptionsLoading"
      placeholder="不使用代理（直连）"
      :pools="proxyPools"
      @dropdown-visible-change="$emit('proxyOptionsDropdown', $event)"
      @search="$emit('proxyOptionsSearch', $event)"
    />
  </a-form-item>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import ProxySelect from '@/components/ProxySelect.vue'
import type { ProxyPoolOptionSummary } from '@/types/domain'
import type { AccountFormModel } from './accountFormTypes'

const props = defineProps<{
  authorizedEditing: boolean
  form: AccountFormModel
  proxyPools?: ProxyPoolOptionSummary[]
  proxyOptionsLoading?: boolean
}>()

defineEmits<{
  (event: 'proxyOptionsDropdown', open: boolean): void
  (event: 'proxyOptionsSearch', value: string): void
}>()

// 代理池绑定（代理池设计 §9.2/§9.5）：ProxySelect 值编码为裸池 id，直接写入 proxyPoolId。
const proxyPoolValue = computed<string | undefined>({
  get: () => props.form.proxyPoolId,
  set: (value) => {
    props.form.proxyPoolId = value
  }
})
</script>

<style scoped>
/* 对话域「添加/编辑 AI 账户」弹窗的代理字段（创建向导第 1 步与编辑态常用配置区共用）：
   原渲染位在 AccountStrategySection「策略与代理」卡内，样式语义随迁移内置，
   不依赖父级 scoped 样式。 */
.account-proxy-field {
  min-width: 0;
  margin-bottom: 16px;
}

.account-proxy-field :deep(.ant-select) {
  width: 100%;
  min-width: 0;
  max-width: 100%;
}
</style>