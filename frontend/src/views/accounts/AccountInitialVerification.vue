<template>
  <div v-if="options.length" class="unobserved" aria-live="polite">
    <div v-if="confirming && !blocked && !running" class="confirmation">
      <div class="field">
        <strong>验证模型</strong>
        <span>{{ item.model }}</span>
      </div>
      <div class="field">
        <strong>验证协议</strong>
        <a-select v-model:value="mode" size="small" aria-label="验证协议" :options="options" />
      </div>
      <div class="actions">
        <span>模拟验证仅更新所选组合的健康状态。</span>
        <div class="buttons">
          <a-button size="small" @click="confirming = false">取消</a-button>
          <a-button size="small" type="primary" :disabled="!selected" @click="confirm">确认验证</a-button>
        </div>
      </div>
    </div>
    <div v-else class="actions">
      <div>
        <span v-if="running">正在验证 {{ attemptLabel }}</span>
        <span v-else-if="item.initialCheck?.state === 'unknown'" class="uncertain">
          {{ attemptLabel }} 模拟请求超时，结果不确定，仍为未验证
        </span>
        <span v-else>{{ item.paths.length ? '其余组合未验证' : '暂无健康记录，所有组合均未验证' }}</span>
        <div v-if="blocked && !running">{{ blocked }}</div>
      </div>
      <a-button size="small" :loading="running" :disabled="running || Boolean(blocked)" @click="open">
        {{ running ? '正在验证' : '立即验证' }}
      </a-button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import type { ModelHealthRow } from './accountModelHealth'
import { unverifiedTargets } from './mockInitialVerification'
import { verificationBlockedReason } from './mockModelRecovery'

const props = defineProps<{ account: AccountListItem; item: ModelHealthRow; now: number }>()
const emit = defineEmits<{ (event: 'check', mode: AccountSupportedEndpointMode): void }>()
const confirming = ref(false)
const mode = ref<AccountSupportedEndpointMode>()
const options = computed(() => unverifiedTargets(props.account, props.item))
const selected = computed(() => options.value.some(option => option.value === mode.value))
const running = computed(() => props.item.initialCheck?.state === 'running')
const attemptLabel = computed(() => options.value.find(option => option.value === props.item.initialCheck?.mode)?.label)
const blocked = computed(() => verificationBlockedReason(props.account, props.now))

function open() {
  mode.value = props.item.initialCheck?.mode ?? options.value[0]?.value
  confirming.value = true
}

function confirm() {
  if (!mode.value || !selected.value || running.value || blocked.value) return
  confirming.value = false
  emit('check', mode.value)
}
</script>

<style scoped>
.unobserved { color: var(--juhe-muted); font-size: 12px; overflow-wrap: anywhere; }
.confirmation { display: grid; gap: 9px; }
.field {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  align-items: center;
  gap: 12px;
  font-size: 13px;
  color: var(--juhe-fg);
}
.field strong { font-weight: 600; }
.field .ant-select { width: min(100%, 260px); }
.actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.actions > .ant-btn, .buttons { margin-left: auto; flex: none; }
.buttons { display: flex; gap: 8px; }
.uncertain { color: var(--juhe-warn); }
</style>
