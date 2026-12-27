<template>
  <div class="path-issue" aria-live="polite">
    <template v-if="confirming && !blocked && !running">
      <div class="confirmation">
        <div class="target"><strong>验证目标</strong>{{ model }} · {{ chatTestProtocolLabel(path.protocol, path.mode) }}</div>
        <div>本地模拟一次轻量验证。成功后仅解除此路径的隔离，共用该路径的分组和授权账户会共享恢复结果。</div>
        <div class="actions">
          <a-button size="small" @click="confirming = false">取消</a-button>
          <a-button size="small" type="primary" @click="confirm">确认验证</a-button>
        </div>
      </div>
    </template>
    <template v-else>
      <div class="issue-text">
        <div v-if="path.reason"><strong>异常原因</strong>{{ path.reason }}</div>
        <div><strong>恢复状态</strong>{{ running ? '正在模拟验证此路径' : path.recovery || '等待恢复验证' }}</div>
        <div v-if="blocked && !running" class="blocked">{{ blocked }}</div>
      </div>
      <a-button
        size="small"
        :loading="running"
        :disabled="running || Boolean(blocked)"
        @click="confirming = true"
      >
        {{ running ? '正在验证' : '验证恢复' }}
      </a-button>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import type { AccountListItem } from '@/types/domain'
import type { HealthPath } from './accountModelHealth'
import { chatTestProtocolLabel } from './accountChatDraftTest'
import { recoveryBlockedReason } from './mockModelRecovery'

const props = defineProps<{ account: AccountListItem; model: string; path: HealthPath }>()
const emit = defineEmits<{ (event: 'verify'): void }>()
const confirming = ref(false)
const running = computed(() => props.path.verification === 'running')
const now = ref(Date.now())
const blocked = computed(() => recoveryBlockedReason(props.account, props.path, now.value))
const timer = window.setInterval(() => { now.value = Date.now() }, 1000)
onBeforeUnmount(() => window.clearInterval(timer))

function confirm() {
  confirming.value = false
  if (!running.value && !blocked.value) emit('verify')
}
</script>

<style scoped>
.path-issue {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  margin-top: 10px;
  padding: 8px 12px;
  border-radius: 6px;
  background: var(--juhe-warn-soft);
  line-height: 1.8;
  overflow-wrap: anywhere;
}

.issue-text { min-width: 0; }
.path-issue strong { margin-right: 12px; font-weight: 600; }
.blocked { color: var(--juhe-muted); }
.confirmation { width: 100%; }
.target { margin-bottom: 2px; }
.actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 8px; }
.path-issue > .ant-btn { margin-left: auto; flex: none; }
</style>
