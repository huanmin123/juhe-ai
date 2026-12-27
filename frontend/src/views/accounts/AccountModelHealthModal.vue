<template>
  <a-modal open centered title="模型健康明细" width="800px" @cancel="emit('close')">
    <div class="health-account">
      <strong :title="account.name">{{ account.name }}</strong>
      <AccountStatusTag :account="account" />
    </div>
    <div class="health-counts" role="group" aria-label="按健康状态筛选">
      <button
        v-for="group in groups"
        :key="group"
        type="button"
        :aria-pressed="filter === group"
        @click="filter = filter === group ? 'all' : group"
      >
        <span class="signal" :class="group">{{ modelHealthLabels[group] }}</span>
        <b>{{ summary[group] }}</b>
      </button>
    </div>
    <div class="health-filters">
      <a-input v-model:value="keyword" allow-clear placeholder="搜索模型名称" aria-label="搜索模型名称">
        <template #prefix><SearchOutlined /></template>
      </a-input>
      <a-select v-model:value="filter" aria-label="健康状态" :options="filterOptions" />
    </div>

    <div ref="list" class="health-list" :class="{ 'long-list': summary.models.length > 6 }">
      <table class="models" aria-label="模型健康状态">
        <thead>
          <tr>
            <th>模型名称</th>
            <th>健康状态</th>
            <th>最近使用</th>
            <th>最近成功</th>
          </tr>
        </thead>
        <tbody>
          <template v-for="item in rows" :key="item.model">
            <tr class="model-row" :class="{ expanded: expanded === item.model }" @click="toggle(item.model)">
              <td>
                <button type="button" :aria-expanded="expanded === item.model" :title="item.model">
                  <RightOutlined aria-hidden="true" />
                  <span>{{ item.model }}</span>
                </button>
              </td>
              <td><span class="signal" :class="item.status">{{ modelHealthLabels[item.status] }}</span></td>
              <td :title="formatDateTime(item.lastUsedAt)">{{ healthTime(item.lastUsedAt, now) }}</td>
              <td :title="formatDateTime(item.lastSuccessAt)">{{ healthTime(item.lastSuccessAt, now) }}</td>
            </tr>
            <tr v-if="expanded === item.model" ref="details" class="model-detail">
              <td colspan="4">
                <template v-if="item.paths.length">
                  <div class="path-grid path-head">
                    <span>协议</span><span>状态</span><span>最近成功</span><span>最近检测</span>
                  </div>
                  <div v-for="path in item.paths" :key="path.mode" class="path">
                    <div class="path-grid">
                      <span>{{ chatTestProtocolLabel(path.protocol, path.mode) }}</span>
                      <span class="signal" :class="path.status">{{ path.dormant ? '休眠隔离' : modelHealthLabels[path.status] }}</span>
                      <span :title="formatDateTime(path.lastSuccessAt)">
                        <span class="mobile-label">最近成功 </span>{{ healthTime(path.lastSuccessAt, now) }}
                      </span>
                      <span :title="formatDateTime(path.lastCheckedAt)">
                        <span class="mobile-label">最近检测 </span>{{ healthTime(path.lastCheckedAt, now) }}
                      </span>
                    </div>
                    <AccountPathRecovery
                      v-if="path.status === 'isolated'"
                      :account="account"
                      :model="item.model"
                      :path="path"
                      @verify="emit('verify', item, path)"
                    />
                    <div v-else-if="path.verification === 'succeeded'" class="path-restored" role="status">
                      <CheckCircleOutlined /> 验证成功，已解除该路径隔离
                    </div>
                  </div>
                </template>
                <AccountInitialVerification
                  :account="account"
                  :item="item"
                  :now="now"
                  @check="emit('check', item, $event)"
                />
              </td>
            </tr>
          </template>
          <tr v-if="!rows.length">
            <td colspan="4" class="no-matches">没有匹配的模型，请调整搜索内容或状态筛选。</td>
          </tr>
        </tbody>
      </table>
    </div>
    <template #footer>
      <div class="health-footer">
        <span aria-live="polite">
          <template v-if="rows.length !== summary.models.length">已筛选 {{ rows.length }} 个，</template>共 {{ summary.models.length }} 个模型
        </span>
        <a-button @click="emit('close')">关闭</a-button>
      </div>
    </template>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { CheckCircleOutlined, RightOutlined, SearchOutlined } from '@ant-design/icons-vue'
import { formatDateTime } from '@/shared/formatters'
import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import AccountStatusTag from './AccountStatusTag.vue'
import AccountInitialVerification from './AccountInitialVerification.vue'
import AccountPathRecovery from './AccountPathRecovery.vue'
import { chatTestProtocolLabel } from './accountChatDraftTest'
import { healthTime, modelHealthLabels, visibleHealthModels, type HealthGroup, type HealthPath, type ModelHealthRow, type ModelHealthSummary } from './accountModelHealth'

const props = defineProps<{ account: AccountListItem; summary: ModelHealthSummary }>()
const emit = defineEmits<{
  (event: 'close'): void
  (event: 'verify', item: ModelHealthRow, path: HealthPath): void
  (event: 'check', item: ModelHealthRow, mode: AccountSupportedEndpointMode): void
}>()
const groups: HealthGroup[] = ['normal', 'abnormal', 'unverified']
const filterOptions = [
  { value: 'all', label: '全部状态' },
  ...groups.map(value => ({ value, label: modelHealthLabels[value] }))
]
const filter = ref<HealthGroup | 'all'>('all')
const keyword = ref('')
const expanded = ref('')
const list = ref<HTMLElement>()
const details = ref<HTMLTableRowElement[]>([])
const rows = computed(() => visibleHealthModels(props.summary.models, keyword.value, filter.value))
const expandedItem = computed(() => rows.value.find(item => item.model === expanded.value))
const now = ref(Date.now())
const clock = window.setInterval(() => { now.value = Date.now() }, 60_000)
onBeforeUnmount(() => window.clearInterval(clock))

watch([keyword, filter], () => {
  expanded.value = ''
  if (list.value) list.value.scrollTop = 0
})

// 首次验证可能把模型移到另一组。只跟随仍在视野内的同一条明细。
watch([expandedItem, () => expandedItem.value?.initialCheck?.state], async ([item, state], [prior, previous]) => {
  if (!item || item !== prior || previous !== 'running' || state) return
  const viewport = list.value
  const detail = details.value[0]
  if (!viewport || !detail) return
  const bounds = viewport.getBoundingClientRect()
  const before = detail.getBoundingClientRect()
  if (before.top >= bounds.bottom || before.bottom <= bounds.top) return
  await nextTick()
  if (viewport.contains(detail)) viewport.scrollTop += detail.getBoundingClientRect().top - before.top
})

function toggle(model: string) {
  expanded.value = expanded.value === model ? '' : model
}
</script>

<style scoped>
.health-account,
.health-footer,
.health-filters,
.health-counts {
  display: flex;
  align-items: center;
  gap: 10px;
}

.health-account {
  justify-content: space-between;
  margin: 16px 0 10px;
}

.health-account strong,
.model-row button span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.health-counts button,
.model-row button {
  display: flex;
  align-items: center;
  gap: 8px;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.health-counts button {
  padding: 4px 10px;
  background: var(--juhe-surface);
  border: 1px solid var(--juhe-border);
  border-radius: 6px;
  font-size: 13px;
}

.health-counts button:hover,
.health-counts button[aria-pressed="true"] {
  border-color: var(--juhe-accent-mid);
  background: var(--juhe-surface-soft);
}

.health-counts b {
  font-variant-numeric: tabular-nums;
}

.signal {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
}

.signal::before {
  content: '';
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--dot);
}

.normal { --dot: var(--juhe-ok); }
.abnormal, .partial { --dot: var(--juhe-warn); }
.isolated { --dot: var(--juhe-danger); }
.unverified { --dot: var(--juhe-faint); color: var(--juhe-muted); }

.health-filters { margin: 16px 0 12px; }
.health-filters .ant-select { flex: 0 0 140px; }
.health-filters .anticon { color: var(--juhe-muted); }

.health-list {
  max-height: clamp(160px, 100dvh - 340px, 428px);
  overflow: auto;
  overscroll-behavior: contain;
  border: 1px solid var(--juhe-border);
  border-radius: 9px;
  scroll-padding-top: 40px;
}

.long-list { height: clamp(160px, 100dvh - 340px, 428px); }

.models {
  width: 100%;
  border-collapse: separate;
  border-spacing: 0;
  table-layout: fixed;
  text-align: left;
  font-size: 13px;
}

.models thead {
  position: sticky;
  top: 0;
  z-index: 1;
  background: var(--juhe-surface-soft);
}

.models th,
.models td {
  padding: 9px 12px;
  border-bottom: 1px solid var(--juhe-border-soft);
}

.models th { font-weight: 600; }
.models th:first-child { width: 40%; padding-left: 31px; }
.models tr:last-child td { border-bottom: none; }
.model-row { cursor: pointer; }
.model-row td { height: 44px; }
.model-row:hover { background: var(--juhe-hover); }
.model-row td:nth-child(n+3) { color: var(--juhe-muted); }

.model-row button {
  width: 100%;
  padding: 0;
  border: none;
  background: transparent;
  font-weight: 500;
}

.model-row .anticon { flex: none; font-size: 11px; color: var(--juhe-muted); }
.expanded .anticon { transform: rotate(90deg); }
.expanded, .model-detail { background: var(--juhe-surface-soft); }
.model-detail td { padding: 12px 16px 12px 32px; }
.path-grid {
  display: grid;
  grid-template-columns: 2fr 1fr 1fr 1fr;
  align-items: center;
  gap: 8px;
}

.path-head, .health-footer, .no-matches { color: var(--juhe-muted); }
.path-head { font-size: 12px; }
.path-grid + .path, .path + .path, .path + .unobserved { margin-top: 10px; }
.mobile-label { display: none; }
.path-restored {
  margin-top: 10px;
  padding: 8px 12px;
  border-radius: 6px;
  background: var(--juhe-ok-soft);
  color: var(--juhe-ok-strong);
}

.no-matches { text-align: center; height: 120px; }
.health-footer { justify-content: space-between; font-size: 13px; }

@media (max-width: 620px) {
  .health-counts { gap: 6px; }
  .health-counts button { gap: 4px; padding: 5px 6px; font-size: 12px; }
  .health-filters .ant-select { flex-basis: 106px; }
  .health-filters .ant-input-affix-wrapper { min-width: 0; }
  .models, .models thead, .models tbody { display: block; }
  .models tr { display: grid; grid-template-columns: minmax(0, 1fr) 92px; align-items: center; }
  .models th, .models td { border: none; padding: 0; height: auto; }
  .models thead tr, .model-row { padding: 9px 10px; border-bottom: 1px solid var(--juhe-border); }
  .models th:first-child { width: auto; padding-left: 19px; }
  .models th:nth-child(n+3), .path-head { display: none; }
  .models td:first-child { min-width: 0; }
  .models th:nth-child(2), .model-row td:nth-child(2) { text-align: right; }
  .model-row td:nth-child(n+3) { padding-top: 6px; font-size: 11px; white-space: nowrap; }
  .model-row td:nth-child(3)::before { content: '使用 '; }
  .model-row td:nth-child(4)::before { content: '成功 '; }
  .model-row td:last-child { text-align: right; }
  .models .model-detail, .models .no-matches { display: block; padding: 12px; }
  .models .no-matches { grid-column: 1 / -1; }
  .path-grid { grid-template-columns: 1fr auto; font-size: 12px; }
  .path-grid span:nth-child(even) { justify-self: end; }
  .mobile-label { display: inline; color: var(--juhe-muted); }
}
</style>
