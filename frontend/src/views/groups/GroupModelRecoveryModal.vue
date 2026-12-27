<template>
  <a-modal :open="true" :title="`模型恢复 · ${groupName}`" width="760px" :footer="null" @cancel="emit('close')">
    <div v-if="error" role="alert" class="recovery-line">
      <span>{{ error }}</span>
      <a-button size="small" @click="load">重试</a-button>
    </div>
    <div v-else-if="!snapshot" role="status">正在加载模型恢复状态…</div>
    <template v-else>
      <div class="recovery-summary">
        <div>
          <strong>补备用</strong>
          <span>当前可用 {{ snapshot.standbyRemaining }} 次</span>
        </div>
        <div>
          <strong>应急恢复</strong>
          <span>剩余 {{ snapshot.emergencyRemaining }} 次 · 在途 {{ snapshot.emergencyRunning }} 次</span>
          <small>{{ snapshot.emergencyRefillAt ? `下次补充额度 ${formatDateTimeToSeconds(snapshot.emergencyRefillAt)}` : '额度已满' }}</small>
        </div>
      </div>
      <div class="recovery-line">
        <a-input v-model:value="keyword" allow-clear placeholder="搜索模型名称" aria-label="搜索模型名称" />
        <a-button :loading="loading" :disabled="!!saving" @click="load">刷新</a-button>
      </div>
      <p class="recovery-hint">优先恢复只影响补备用的轮转顺序，不增加额度，也不会立即发起探测。</p>
      <a-empty v-if="!filtered.length" :description="keyword.trim() ? '没有匹配的模型' : '暂无需要恢复的模型'" />
      <div v-else class="recovery-list">
        <div v-for="row in filtered" :key="row.key" class="recovery-line recovery-target" :class="{ idle: recoveryIdle(row.status) }">
          <div>
            <strong>{{ row.model }}</strong>
            <small>{{ recoveryFamilyName(row.family) }}</small>
          </div>
          <div>
            <span v-if="row.status">{{ row.status.mode === 'emergency' ? '应急' : '补备用' }} · </span>{{ recoveryStatusText(row.status) }}
            <small v-if="row.status">已查 {{ row.status.checked }} · 未查 {{ row.status.remaining }} · 在途 {{ row.status.running }} · 本轮实际出站 {{ row.status.dispatched }} 次</small>
            <small v-if="row.status?.lastRecovery" :class="{ reisolated: row.status.reisolated }">{{ recoveryEvidence(row.status) }}</small>
          </div>
          <label>
            优先恢复
            <a-switch
              size="small" :checked="row.priority" :loading="saving === row.key" :disabled="loading || !!saving"
              :aria-label="`${row.model} ${recoveryFamilyName(row.family)} 优先恢复`"
              @change="setPriority(row, Boolean($event))"
            />
          </label>
        </div>
      </div>
    </template>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { groupsApi, myGroupsApi, type GroupModelRecovery } from '@/api/domains/groups'
import { message } from '@/lib/antd'
import { extractApiErrorMessage } from '@/shared/apiError'
import { formatDateTimeToSeconds } from '@/shared/formatters'
import { recoveryEvidence, recoveryFamilyName, recoveryIdle, recoveryRows, recoveryStatusText, type GroupRecoveryRow } from './groupModelRecovery'

const props = defineProps<{ groupId: string; groupName: string; management: boolean; systemAccountId?: string }>()
const emit = defineEmits<{ close: [] }>()
const snapshot = ref<GroupModelRecovery>()
const loading = ref(false)
const saving = ref('')
const error = ref('')
const keyword = ref('')
const rows = computed(() => snapshot.value ? recoveryRows(snapshot.value) : [])
const filtered = computed(() => rows.value.filter(row => row.model.toLowerCase().includes(keyword.value.trim().toLowerCase())))
let active = true

function scopeParams() {
  return props.systemAccountId ? { systemAccountId: props.systemAccountId } : undefined
}

async function load() {
  if (loading.value || saving.value) return
  loading.value = true
  error.value = ''
  try {
    snapshot.value = props.management
      ? await groupsApi.modelRecovery(props.groupId, scopeParams())
      : await myGroupsApi.modelRecovery(props.groupId)
  } catch (cause) {
    snapshot.value = undefined
    error.value = extractApiErrorMessage(cause, '加载模型恢复状态失败')
  } finally {
    loading.value = false
  }
}

async function setPriority(row: GroupRecoveryRow, priority: boolean) {
  if (!snapshot.value || loading.value || saving.value) return
  saving.value = row.key
  const payload = { model: row.model, family: row.family, priority }
  try {
    const saved = props.management
      ? await groupsApi.setRecoveryPriority(props.groupId, payload, scopeParams())
      : await myGroupsApi.setRecoveryPriority(props.groupId, payload)
    if (!active) return
    const list = snapshot.value.priority.filter(item => item.model !== saved.model || item.family !== saved.family)
    if (saved.priority) list.push({ model: saved.model, family: saved.family })
    snapshot.value.priority = list
  } catch (cause) {
    if (active) message.error(extractApiErrorMessage(cause, '优先恢复标记保存失败，请刷新后重试'))
  } finally {
    saving.value = ''
  }
}

onMounted(load)
onBeforeUnmount(() => { active = false })
</script>

<style scoped>
.recovery-summary, .recovery-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
.recovery-summary {
  align-items: stretch;
  margin-block: 16px;
}
.recovery-summary > div {
  padding: 12px;
  flex: 1;
  background: var(--juhe-surface-soft);
  border-radius: 8px;
}
.recovery-summary strong, small { display: block; }
.recovery-hint, small {
  font-size: 12px;
  color: var(--juhe-fg-soft);
}
.recovery-hint { margin: 8px 0; }
.recovery-list {
  max-height: min(46vh, 420px);
  overflow-y: auto;
}
.recovery-target {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.5fr) auto;
  padding: 12px 4px;
  border-top: 1px solid var(--juhe-border);
  overflow-wrap: anywhere;
}
.recovery-target label { white-space: nowrap; }
.recovery-target.idle > div { color: var(--juhe-muted); }
.recovery-target .reisolated { color: var(--juhe-danger); }
@media (max-width: 620px) {
  .recovery-target { grid-template-columns: minmax(0, 1fr) auto; gap: 4px; }
  .recovery-target > div:nth-child(2) { grid-column: 1 / -1; }
  .recovery-target label { grid-column: 2; grid-row: 1; }
}
</style>
