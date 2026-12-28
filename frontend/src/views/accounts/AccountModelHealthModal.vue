<template>
  <a-modal :open="!selected" centered title="模型健康明细" width="800px" @cancel="emit('close')">
    <div class="health-head">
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
    </div>
    <div v-if="loading" class="health-state" role="status">正在加载模型健康明细…</div>
    <div v-else-if="error" class="health-state health-error" role="alert">
      <span>{{ error }}</span>
      <a-button size="small" @click="emit('refresh')">重试</a-button>
    </div>
    <template v-else>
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
            <th>最近成功</th>
            <th>操作</th>
          </tr>
        </thead>
        <tbody>
          <template v-for="item in rows" :key="item.model">
            <tr class="model-row" :class="{ expanded: expanded === item.model }">
              <td>
                <button
                  v-if="item.paths.length"
                  class="model-toggle"
                  type="button"
                  :aria-expanded="expanded === item.model"
                  :title="item.model"
                  @click="expanded = expanded === item.model ? '' : item.model"
                >
                  <RightOutlined aria-hidden="true" />
                  <span>{{ item.model }}</span>
                </button>
                <span v-else class="model-label" :title="item.model">{{ item.model }}</span>
              </td>
              <td><span class="signal" :class="item.status">{{ modelHealthLabels[item.status] }}</span></td>
              <td :title="formatDateTime(item.lastSuccessAt)">{{ healthTime(item.lastSuccessAt, now) }}</td>
              <td>
                <button class="verify" type="button" aria-haspopup="dialog" @click="openVerification(item, $event)">
                  验证
                </button>
              </td>
            </tr>
            <tr v-if="expanded === item.model" class="model-detail">
              <td colspan="4">
                <div v-if="item.lastUsedAt" class="model-usage">最近真实使用 {{ formatDateTime(item.lastUsedAt) }}</div>
                <div v-for="path in item.paths" :key="[path.protocol, path.mode, path.upstreamModel].join(':')" class="path">
                  <span>{{ chatTestProtocolLabel(path.protocol, path.mode) }}</span>
                  <span class="signal" :class="path.status">{{ modelHealthLabels[path.status] }}</span>
                  <span v-if="showMapping && path.upstreamModel" class="reason">映射模型 {{ path.upstreamModel }}</span>
                  <span v-if="path.lastCheckedAt" class="reason">最近观察 {{ formatDateTime(path.lastCheckedAt) }}</span>
                  <span v-if="path.reason" class="reason">{{ path.reason }}</span>
                  <span v-if="path.status === 'isolated' && path.recoveryStatus" class="reason">{{ pathRecoveryHint(path) }}</span>
                </div>
              </td>
            </tr>
          </template>
          <tr v-if="!rows.length">
            <td colspan="4" class="no-matches">没有匹配的模型，请调整搜索内容或状态筛选。</td>
          </tr>
        </tbody>
      </table>
      </div>
    </template>
    <template #footer>
      <div class="health-footer">
        <span aria-live="polite">
          <template v-if="rows.length !== summary.models.length">已筛选 {{ rows.length }} 个，</template>共 {{ summary.models.length }} 个模型
        </span>
        <a-button @click="emit('close')">关闭</a-button>
      </div>
    </template>
  </a-modal>
  <AccountModelVerification
    v-if="selected"
    :account="account"
    :item="selected"
    :summary="summary"
    :is-management-view="isManagementView"
    :scope-params="scopeParams"
    @close="closeVerification"
    @refresh="emit('refresh')"
  />
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { RightOutlined, SearchOutlined } from '@ant-design/icons-vue'
import { formatDateTime } from '@/shared/formatters'
import type { AccountListItem } from '@/types/domain'
import AccountStatusTag from './AccountStatusTag.vue'
import AccountModelVerification from './AccountModelVerification.vue'
import { chatTestProtocolLabel } from './accountChatDraftTest'
import { isAuthorizationInstanceAccount } from './accountFormatters'
import {
  healthGroup, healthTime, modelHealthLabels, pathRecoveryHint, visibleHealthModels,
  type HealthGroup, type ModelHealthRow, type ModelHealthSummary
} from './accountModelHealth'

const props = defineProps<{
  account: AccountListItem
  summary: ModelHealthSummary
  loading?: boolean
  error?: string
  isManagementView?: boolean
  scopeParams?: import('./accountOperationScope').AccountScopeParams
}>()
const emit = defineEmits<{ (event: 'close'): void; (event: 'refresh'): void }>()
const groups: HealthGroup[] = ['normal', 'abnormal', 'unverified']
const filterOptions = [
  { value: 'all', label: '全部状态' },
  ...groups.map(value => ({ value, label: modelHealthLabels[value] }))
]
const filter = ref<HealthGroup | 'all'>('all')
const keyword = ref('')
const expanded = ref('')
const list = ref<HTMLElement>()
// 验证结束后服务端会返回新的明细对象，按模型名读取当前路径，避免保留验证前的状态。
const selectedModel = ref<string>()
const selected = computed(() => props.summary.models.find(item => item.model === selectedModel.value))
const showMapping = computed(() => props.account.accessType === 'owner' && !isAuthorizationInstanceAccount(props.account))
const rows = computed(() => visibleHealthModels(props.summary.models, keyword.value, filter.value))
const now = ref(Date.now())
const clock = window.setInterval(() => { now.value = Date.now() }, 60_000)
onBeforeUnmount(() => window.clearInterval(clock))

watch([keyword, filter], () => {
  expanded.value = ''
  if (list.value) list.value.scrollTop = 0
})

let trigger: HTMLButtonElement | undefined
let scrollTop = 0
function openVerification(item: ModelHealthRow, event: MouseEvent) {
  scrollTop = list.value?.scrollTop ?? 0
  trigger = event.currentTarget as HTMLButtonElement
  selectedModel.value = item.model
}

async function closeVerification() {
  if (selected.value && healthGroup(selected.value.status) !== 'abnormal') expanded.value = ''
  selectedModel.value = undefined
  now.value = Date.now()
  await nextTick()
  if (list.value) list.value.scrollTop = scrollTop
  if (trigger?.isConnected) {
    trigger.focus({ preventScroll: true })
    trigger.scrollIntoView({ block: 'nearest' })
  }
  trigger = undefined
}
</script>

<style scoped>
.health-head,
.health-account,
.health-footer,
.health-filters,
.health-counts {
  display: flex;
  align-items: center;
  gap: 10px;
}

.health-head {
  justify-content: space-between;
  gap: 16px;
  margin: 10px 0 8px;
}

.health-account {
  min-width: 0;
  flex: 1 1 auto;
}

.health-account strong,
.model-toggle span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.health-counts button,
.model-toggle {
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

.health-filters { margin: 10px 0 10px; }
.health-state {
  min-height: 160px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 12px;
  color: var(--juhe-muted);
}
.health-error { flex-direction: column; color: var(--juhe-danger); }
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
.models th:first-child { width: 42%; padding-left: 31px; }
.models th:last-child, .model-row td:last-child { width: 80px; text-align: center; }
.models tr:last-child td { border-bottom: none; }
.model-row td { height: 44px; }
.model-row:hover { background: var(--juhe-hover); }
.model-row td:nth-child(3) { color: var(--juhe-muted); }
.model-label {
  display: block;
  margin-left: 19px;
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.model-toggle, .verify {
  max-width: 100%;
  padding: 0;
  border: none;
  background: transparent;
  font-weight: 500;
}
.verify { padding: 2px 6px; cursor: pointer; color: var(--juhe-accent); font-size: 13px; }
.verify:hover { text-decoration: underline; }
.model-toggle .anticon { flex: none; font-size: 11px; color: var(--juhe-muted); }
.expanded .anticon { transform: rotate(90deg); }
.expanded, .model-detail { background: var(--juhe-surface-soft); }
.model-detail td { padding: 12px 16px 12px 32px; }
.model-usage { margin-bottom: 8px; color: var(--juhe-muted); font-size: 12px; }
.path { display: flex; align-items: center; gap: 6px 14px; flex-wrap: wrap; }
.path + .path { margin-top: 10px; }
.reason { color: var(--juhe-muted); overflow-wrap: anywhere; font-size: 12px; }
.no-matches { text-align: center; height: 120px; }
.health-footer, .no-matches { color: var(--juhe-muted); font-size: 13px; }
.health-footer { justify-content: space-between; }

@media (max-width: 620px) {
  .health-head { align-items: flex-start; flex-wrap: wrap; gap: 8px; }
  .health-account { flex-basis: 100%; }
  .health-counts { gap: 6px; }
  .health-counts button { gap: 4px; padding: 5px 6px; font-size: 12px; }
  .health-filters .ant-select { flex-basis: 106px; }
  .health-filters .ant-input-affix-wrapper { min-width: 0; }
  .models, .models thead, .models tbody { display: block; }
  .models tr { display: grid; grid-template-columns: minmax(0, 1fr) 78px 50px; align-items: center; }
  .models th, .models td { border: none; padding: 0; height: auto; }
  .models thead tr, .model-row { padding: 9px 10px; border-bottom: 1px solid var(--juhe-border); }
  .models th:first-child { width: auto; padding-left: 19px; }
  .models th:nth-child(3) { display: none; }
  .model-row td:first-child { min-width: 0; }
  .model-row td:nth-child(3) { grid-row: 2; grid-column: 1 / -1; padding: 4px 0 0 19px; font-size: 11px; }
  .model-row td:nth-child(3)::before { content: '最近成功 '; }
  .models th:last-child, .model-row td:last-child { width: auto; text-align: right; }
  .models .model-detail, .models .no-matches { display: block; padding: 12px; }
  .path { justify-content: space-between; font-size: 12px; }
  .reason { width: 100%; }
}
</style>
