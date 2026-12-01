<template>
  <section class="account-entry-section pick-mode" :class="{ 'picker-collapsed': !pickerExpanded }">
    <div v-if="pickerExpanded" class="provider-picker">
      <a-input
        v-model:value="searchKeyword"
        class="provider-search-input"
        allow-clear
        placeholder="搜索供应商名称或代码"
      />
      <div v-if="visibleProviders.length" class="provider-card-grid">
        <button
          v-for="provider in visibleProviders"
          :key="provider.code"
          type="button"
          class="provider-card"
          @click="handleProviderCardClick(provider.code)"
        >
          <span class="provider-card-logo">
            <ProviderIcon :name="provider.name" :provider-code="provider.code" :size="26" />
          </span>
          <span class="provider-card-body">
            <span class="provider-card-name">{{ provider.name }}</span>
            <span class="provider-card-count">{{ accountCountText(provider.code) }}</span>
          </span>
        </button>
      </div>
      <div v-else class="provider-card-empty">没有匹配的供应商，换个关键词试试</div>
    </div>
    <!-- 2026-12-01 用户裁决：阶段二不再渲染供应商摘要条与「更换」按钮——供应商图标移至
         弹窗标题左侧（AccountEditModal 标题槽），更换供应商=关闭弹窗重新选择。收起态整节隐藏。 -->
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { ProviderDefinition } from '@/types/domain'
import ProviderIcon from '@/components/ProviderIcon.vue'

const props = withDefaults(defineProps<{
  providerCode: string
  providers: ProviderDefinition[]
  selectedProvider?: ProviderDefinition
  /** 卡片墙账户计数（providerCode → 当前范围账户数）；缺省视为全部为 0。 */
  accountCounts?: Record<string, number>
  /** 克隆态：打开即阶段二（已选摘要 + 配置，来源供应商已预选），不强制展开卡片墙。 */
  cloning?: boolean
  /** 弹窗 open 状态：每次打开时复位阶段——新建复位为展开，克隆保持收起。 */
  open?: boolean
}>(), {
  accountCounts: () => ({}),
  cloning: false,
  open: false
})

const emit = defineEmits<{
  (event: 'select-provider', providerCode: string): void
  (event: 'picker-expanded-change', expanded: boolean): void
}>()

const searchKeyword = ref('')
const pickerExpanded = ref(true)

// 弹窗打开时：新建复位为阶段一（独立的供应商卡片选择），克隆直接进入阶段二；
// 配置区可见性由上层按本事件驱动。编辑态不再渲染本组件（协议与身份由编辑表单承载）。
watch(() => props.open, (next) => {
  if (!next) return
  pickerExpanded.value = !props.cloning
  searchKeyword.value = ''
  emit('picker-expanded-change', pickerExpanded.value)
}, { immediate: true })

const enabledProviders = computed(() => props.providers.filter((provider) => provider.enabled))

// 搜索按名称与 code 不区分大小写过滤；排序为有账户在前按数量降序，无账户保持传入顺序。
const visibleProviders = computed(() => {
  const keyword = searchKeyword.value.trim().toLowerCase()
  const matched = enabledProviders.value.filter((provider) => (
    !keyword
    || provider.name.toLowerCase().includes(keyword)
    || provider.code.toLowerCase().includes(keyword)
  ))
  const ranked = matched.map((provider, index) => ({
    provider,
    index,
    count: props.accountCounts[provider.code] ?? 0
  }))
  const withAccounts = ranked.filter((item) => item.count > 0).sort((a, b) => b.count - a.count || a.index - b.index)
  const withoutAccounts = ranked.filter((item) => item.count <= 0).sort((a, b) => a.index - b.index)
  return [...withAccounts, ...withoutAccounts].map((item) => item.provider)
})

// 点选卡片只上报既有 select-provider 事件并进入阶段二（配置态，卡片墙收起）；
// 表单重置仍由上层 selectProvider 链完成。阶段二不再提供卡片墙展开入口。
function handleProviderCardClick(code: string): void {
  pickerExpanded.value = false
  emit('picker-expanded-change', false)
  emit('select-provider', code)
}

function accountCountText(providerCode: string): string {
  const count = props.accountCounts[providerCode] ?? 0
  return count > 0 ? `${count} 个账户` : '还没有账户'
}
</script>

<style scoped>
.account-entry-section {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding-bottom: 14px;
}

.account-entry-section.pick-mode {
  align-items: stretch;
  flex-direction: column;
}

/* ---- 新建态供应商卡片墙 ---- */

.provider-picker {
  display: grid;
  gap: 12px;
  min-width: 0;
}

.provider-card-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(210px, 1fr));
  gap: 10px;
  min-width: 0;
}

.provider-card {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
  padding: 12px 14px;
  border: 1px solid var(--juhe-border);
  border-radius: 10px;
  background: var(--juhe-surface);
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}

.provider-card:hover {
  border-color: var(--juhe-accent-mid);
  box-shadow: 0 4px 14px rgba(34, 40, 43, 0.08);
}

.provider-card-logo {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 46px;
  height: 46px;
  border-radius: 12px;
  background: var(--juhe-accent-soft);
}

.provider-card-body {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
  min-width: 0;
}

.provider-card-name {
  overflow: hidden;
  max-width: 100%;
  min-width: 0;
  color: var(--juhe-fg);
  font-size: 14px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.provider-card-count {
  color: var(--juhe-muted);
  font-size: 12px;
}

.provider-card-empty {
  padding: 24px 0;
  color: var(--juhe-faint);
  font-size: 13px;
  text-align: center;
}

/* 阶段二（已选供应商进配置态）：摘要条已删，整节隐藏不留空隙。 */
.account-entry-section.pick-mode.picker-collapsed {
  display: none;
}

@media (max-width: 640px) {
  .account-entry-section {
    align-items: stretch;
    flex-direction: column;
  }

  .provider-card-grid {
    grid-template-columns: repeat(auto-fill, minmax(170px, 1fr));
  }
}
</style>
