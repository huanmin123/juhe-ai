<template>
  <section class="account-entry-section" :class="{ 'pick-mode': !editing }">
    <!-- 编辑态：协议只读展示（协议由 connector options 唯一派生，不允许改选） -->
    <template v-if="editing">
      <div class="account-entry-head">
        <span class="entry-label">协议</span>
        <span class="protocol-readonly">{{ selectedProtocolLabel }}</span>
      </div>
      <div class="account-entry-meta">
        <a-tag color="blue">{{ selectedProvider?.name || providerCode || '未选择' }}</a-tag>
      </div>
    </template>
    <template v-else>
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
              <span class="provider-card-types">
                <a-tag v-for="tag in providerAccountTypeTags(provider)" :key="tag" class="provider-card-type-tag">{{ tag }}</a-tag>
              </span>
              <span class="provider-card-count">{{ accountCountText(provider.code) }}</span>
            </span>
          </button>
        </div>
        <div v-else class="provider-card-empty">没有匹配的供应商，换个关键词试试</div>
      </div>
      <template v-else>
        <div class="provider-summary-bar">
          <ProviderIcon :name="selectedProvider?.name" :provider-code="providerCode" :size="20" />
          <span class="provider-summary-name">{{ selectedProvider?.name || providerCode || '未选择' }}</span>
          <a-button size="small" @click="handlePickerExpand">更换</a-button>
        </div>
        <div class="account-entry-head">
          <span class="entry-label">协议</span>
          <span v-if="!showProtocolPicker" class="protocol-readonly">{{ selectedProtocolLabel || '暂无可用协议' }}</span>
          <a-segmented
            v-else
            :value="selectedProtocolValue"
            :options="segmentedProtocolOptions"
            @change="handleProtocolChange"
          />
        </div>
      </template>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AccountProtocolFamily, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import ProviderIcon from '@/components/ProviderIcon.vue'
import { accountProtocolFamilyText, type AccountProtocolChoice } from './accountEditFormDisplay'

const props = withDefaults(defineProps<{
  editing: boolean
  protocolChoices: AccountProtocolChoice[]
  protocolFamily: AccountProtocolFamily
  providerCode: string
  providers: ProviderDefinition[]
  selectedProtocolProfile?: ProviderProtocolProfileDefinition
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
  (event: 'select-protocol', value: string): void
  (event: 'picker-expanded-change', expanded: boolean): void
}>()

const searchKeyword = ref('')
const pickerExpanded = ref(true)

// 弹窗打开时：新建复位为阶段一（独立的供应商卡片选择），克隆直接进入阶段二；配置区可见性由上层按本事件驱动。
watch(() => props.open, (next) => {
  if (!next) return
  // 编辑与克隆同款：打开即阶段二（供应商已定，直接展示配置摘要）；只有新建进阶段一卡片墙。
  // 2026-10-31 修复：编辑态漏判导致媒体域弹窗停在阶段一（卡片墙未加载时整弹窗空白）；
  // immediate 必须带——首次打开时 MediaForm 挂载即带 open=true，无变化沿不触发 watch。
  pickerExpanded.value = !props.cloning && !props.editing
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

// 选项只展示协议短名（OpenAI/Anthropic/Gemini/媒体）；供应商名由上方摘要承载。
const segmentedProtocolOptions = computed(() => props.protocolChoices.map((item) => ({
  label: item.tag,
  value: item.value
})))

const selectedProtocolChoice = computed(() => {
  const selectedProfileId = props.selectedProtocolProfile?.id ?? ''
  return props.protocolChoices.find((item) => item.providerProtocolProfileId === selectedProfileId)
    ?? props.protocolChoices.find((item) => item.protocolFamily === props.protocolFamily)
    ?? props.protocolChoices[0]
})
const selectedProtocolValue = computed(() => selectedProtocolChoice.value?.value ?? '')
const selectedProtocolLabel = computed(() => {
  const choice = selectedProtocolChoice.value
  if (choice) return choice.tag
  return props.protocolFamily ? accountProtocolFamilyText(props.protocolFamily) : ''
})
// 只有一个协议时显示静态协议名；多协议才渲染单选控件（编辑态恒只读）。
const showProtocolPicker = computed(() => !props.editing && props.protocolChoices.length > 1)

function handleProtocolChange(value: string | number): void {
  emit('select-protocol', String(value))
}

// 点选卡片只上报既有 select-provider 事件并进入阶段二（配置）；表单重置仍由上层 selectProvider 链完成。
function handleProviderCardClick(code: string): void {
  pickerExpanded.value = false
  emit('picker-expanded-change', false)
  emit('select-provider', code)
}

function handlePickerExpand(): void {
  pickerExpanded.value = true
  emit('picker-expanded-change', true)
}

function providerAccountTypeTags(provider: ProviderDefinition): string[] {
  const families = provider.protocolProfiles
    .filter((profile) => profile.enabled)
    .map((profile) => profile.protocolFamily)
  return [...new Set(families)].map((family) => accountProtocolFamilyText(family))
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

.account-entry-head {
  display: flex;
  flex: 0 0 auto;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.entry-label {
  color: var(--juhe-fg-soft);
  font-size: 13px;
  font-weight: 600;
}

.protocol-readonly {
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
}

.account-entry-meta {
  display: flex;
  min-width: 0;
  flex: 1 1 auto;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  color: var(--juhe-muted);
  font-size: 12px;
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

.provider-card-types {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 4px;
}

.provider-card-types :deep(.ant-tag) {
  margin-inline-end: 0;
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

.provider-summary-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.provider-summary-name {
  overflow: hidden;
  flex: 1 1 auto;
  min-width: 0;
  color: var(--juhe-fg);
  font-size: 14px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 640px) {
  .account-entry-section {
    align-items: stretch;
    flex-direction: column;
  }

  .account-entry-meta {
    justify-content: flex-start;
  }

  .provider-card-grid {
    grid-template-columns: repeat(auto-fill, minmax(170px, 1fr));
  }

}
</style>
