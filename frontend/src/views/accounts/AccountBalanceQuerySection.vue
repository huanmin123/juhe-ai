<template>
  <section v-if="visible" class="account-config-section">
    <div class="balance-query-header">
      <span v-if="embedded" class="balance-query-embedded-title">启用上游余额查询</span>
      <div v-else class="account-config-section-title">
        <span>上游余额查询</span>
        <a-tooltip title="保存后由后台按刷新周期更新；仅验证当前配置，不会保存。">
          <QuestionCircleOutlined class="balance-query-help" />
        </a-tooltip>
      </div>
      <a-switch v-model:checked="form.balanceQueryEnabled" :disabled="readonly" />
    </div>
    <template v-if="form.balanceQueryEnabled">
      <div class="balance-query-grid">
        <a-form-item label="查询类型">
          <a-select v-model:value="form.balanceQueryAdapter" :disabled="readonly" :options="adapterOptions" />
        </a-form-item>
        <a-form-item label="刷新周期">
          <div class="balance-query-refresh-control">
            <a-input-number class="balance-query-interval-input" v-model:value="form.balanceQueryIntervalMinutes" :disabled="readonly" :min="1" :max="10" :precision="0" addon-after="分钟" />
            <a-button
              v-if="showTestQuery"
              class="balance-query-query-button"
              html-type="button"
              :disabled="readonly || !canQuery"
              :loading="queryLoading"
              @click="emit('query')"
            >
              测试查询
            </a-button>
          </div>
        </a-form-item>
      </div>
      <template v-if="form.balanceQueryAdapter === 'custom'">
        <a-form-item label="接口路径">
          <a-input v-model:value="form.balanceQueryCustomPath" :disabled="readonly" placeholder="/api/balance" />
        </a-form-item>
        <div class="balance-query-grid">
          <a-form-item label="余额字段">
            <a-input v-model:value="form.balanceQueryRemainingPointer" :disabled="readonly" placeholder="/data/remaining" />
          </a-form-item>
          <a-form-item label="金额除数">
            <a-input v-model:value="form.balanceQueryDivisor" :disabled="readonly" placeholder="1" />
          </a-form-item>
          <a-form-item label="总额字段">
            <a-input v-model:value="form.balanceQueryTotalPointer" :disabled="readonly" placeholder="/data/total" />
          </a-form-item>
          <a-form-item label="已用字段">
            <a-input v-model:value="form.balanceQueryUsedPointer" :disabled="readonly" placeholder="/data/used" />
          </a-form-item>
        </div>
      </template>

    </template>
  </section>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

import type { AccountBalanceQueryFormModel } from './accountBalanceQuery'

const props = withDefaults(defineProps<{
  canQuery?: boolean
  /** 余额查询表单切面：单账户传完整表单，批量编辑传同键名桥对象。 */
  form: AccountBalanceQueryFormModel
  queryLoading?: boolean
  readonly?: boolean
  /** 嵌入形态（批量编辑）：隐藏卡片标题「上游余额查询」，保留启用开关行。 */
  embedded?: boolean
  /** 是否显示「测试查询」按钮：批量编辑没有单账户运行态，恒传 false。 */
  showTestQuery?: boolean
}>(), {
  showTestQuery: true
})
const emit = defineEmits<{ (event: 'query'): void }>()

const visible = computed(() => Boolean(props.form.apiKey.trim()))
const adapterOptions = [
  { label: '内置适配', value: 'builtin' },
  { label: '自定义接口', value: 'custom' }
]
</script>

<style scoped>
.account-config-section {
  padding-top: 4px;
}

.account-config-section-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--juhe-fg);
  font-weight: 600;
}

.balance-query-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  min-height: 32px;
  margin-bottom: 12px;
}

.balance-query-embedded-title {
  color: var(--juhe-muted);
  font-size: 13px;
}

.balance-query-help {
  color: var(--juhe-faint);
  cursor: help;
  font-size: 13px;
}

.balance-query-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

.balance-query-refresh-control {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 8px;
  width: 100%;
}

.balance-query-refresh-control :deep(.ant-input-number-group-wrapper) {
  width: 100%;
}

.balance-query-interval-input {
  width: 100%;
}

@media (max-width: 720px) {
  .balance-query-grid {
    grid-template-columns: minmax(0, 1fr);
  }

}

@media (max-width: 480px) {
  .balance-query-refresh-control {
    grid-template-columns: minmax(0, 1fr);
  }

  .balance-query-query-button {
    justify-self: end;
  }
}
</style>
