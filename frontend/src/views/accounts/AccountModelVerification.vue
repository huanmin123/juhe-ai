<template>
  <AccountTestModal
    open
    :account="account"
    :chat-targets="targets?.chat"
    :verification="verification"
    :model="item.model"
    :model-options="[]"
    :models-ready="!verification.blocked"
    :models-loading="false"
    models-error=""
    :test-endpoint-mode="mode ?? 'account_default'"
    :test-endpoint-modes="targets?.modes ?? []"
    :active-task="activeTask"
    :running="running"
    :result="result"
    @update:test-endpoint-mode="selectMode"
    @copy-result="copyTextToClipboard"
    @run="run"
    @stop="stop"
    @close="emit('close')"
  />
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import { api } from '@/api/client'
import { copyTextToClipboard } from '@/shared/clipboard'
import type { AccountListItem, AccountSupportedEndpointMode, AccountTestResult, AccountTestTask } from '@/types/domain'
import AccountTestModal from './AccountTestModal.vue'
import type { AccountTestEndpointMode } from './accountTestFlow'
import { failedAccountTestResult } from './accountTestFlow'
import { waitForAccountTestResult } from './accountTestTaskPolling'
import { cancelAccountTestTask, fetchAccountTestTask } from './accountTestSessionClient'
import { accountOperationScopeParams, type AccountScopeParams } from './accountOperationScope'
import type { ModelHealthRow, ModelHealthSummary } from './accountModelHealth'
import { verificationBlockedReason } from './mockModelRecovery'
import { chatTestMock } from './accountChatDraftTest'
import { modelVerificationTargets, verifyMockModel } from './mockModelVerification'

const props = defineProps<{
  account: AccountListItem
  item: ModelHealthRow
  summary: ModelHealthSummary
  /** 管理面使用 `/accounts`，本人面使用 `/my-accounts`。 */
  isManagementView?: boolean
  scopeParams?: AccountScopeParams
}>()
const emit = defineEmits<{
  (event: 'close'): void
  (event: 'refresh'): void
}>()
const realTargets = computed(() => {
  const paths = props.item.paths
  const modes = [...new Set(paths.map(path => path.mode))]
  const selected = paths.find(path => path.status === 'isolated')
    ?? paths.find(path => path.status === 'unverified')
    ?? paths[0]
  return { modes, mode: selected?.mode }
})
const targets = computed(() => chatTestMock
  ? modelVerificationTargets(props.account, props.item)
  : { ...realTargets.value, chat: undefined })
const mode = ref<AccountTestEndpointMode | undefined>(targets.value?.mode)
const path = computed(() => {
  const selected = mode.value
  return selected && selected !== 'account_default'
    ? props.item.paths.find(p => p.mode === selected)
    : undefined
})
const result = shallowRef<AccountTestResult>()
const activeTask = shallowRef<AccountTestTask>()
const running = ref(false)
const now = ref(Date.now())
const clock = window.setInterval(() => { now.value = Date.now() }, 1000)
let controller: AbortController | undefined
let runObservedRunningAtMs: number | undefined

const verification = computed(() => {
  const selected = mode.value
  const blocked = !selected || selected === 'account_default' || !targets.value?.modes.includes(selected)
    ? '没有可验证的协议'
    : verificationBlockedReason(props.account, now.value, path.value)
  const status = path.value?.status
  if (status === 'isolated') {
    return { state: '所选协议已隔离', hint: '验证通过后，此模型的所选协议将恢复可用，共用该组合的分组和授权账户也会生效。', blocked }
  }
  return {
    state: status === 'normal' ? '所选协议正常' : '所选协议未验证',
    hint: '验证通过后标记为正常。确认故障时仅隔离此模型的所选协议。',
    blocked
  }
})

function selectMode(next: AccountTestEndpointMode) {
  if (running.value || next === 'account_default' || next === mode.value) return
  mode.value = next
  result.value = undefined
}

async function run() {
  const selectedMode = mode.value
  if (running.value || verification.value.blocked || !selectedMode || selectedMode === 'account_default') return
  const selectedPath = path.value
  if (!selectedPath) {
    result.value = failedAccountTestResult({
      account: props.account,
      error: new Error('所选协议没有健康路径信息'),
      model: props.item.model,
      testEndpointMode: selectedMode
    })
    return
  }
  result.value = undefined
  activeTask.value = undefined
  runObservedRunningAtMs = undefined
  const request = new AbortController()
  controller = request
  running.value = true
  try {
    const outcome = chatTestMock
      ? await verifyMockModel(props.account, props.summary, props.item, selectedMode, request.signal)
      : await verifyRealModel(selectedPath.protocol, selectedMode, request)
    if (request.signal.aborted) return
    result.value = outcome ?? {
      accountId: props.account.id,
      accountName: props.account.name,
      providerCode: props.account.driverCode,
      success: false,
      message: '验证未完成，健康状态未更新。请重新选择模型后再试。',
      model: props.item.model,
      testEndpointMode: selectedMode
    }
    emit('refresh')
  } catch (error) {
    if (request.signal.aborted || isAbortError(error)) return
    result.value = failedAccountTestResult({
      account: props.account,
      error,
      model: props.item.model,
      testEndpointMode: selectedMode,
      startedAt: runObservedRunningAtMs
    })
  } finally {
    if (controller === request) {
      controller = undefined
      running.value = false
      activeTask.value = undefined
      runObservedRunningAtMs = undefined
      now.value = Date.now()
    }
  }
}

async function verifyRealModel(protocol: string, selectedMode: AccountSupportedEndpointMode, request: AbortController): Promise<AccountTestResult> {
  const payload = {
    model: props.item.model,
    protocol,
    mode: selectedMode,
    ...(typeof props.account.configRevision === 'number' ? { expectedConfigRevision: props.account.configRevision } : {})
  }
  const task = props.isManagementView
    ? await api.accounts.verifyModelHealth(props.account.id, payload, managementScopeParams(), { signal: request.signal })
    : await api.myAccounts.verifyModelHealth(props.account.id, payload, { signal: request.signal })
  activeTask.value = task
  if (task.status === 'running') runObservedRunningAtMs = Date.now()
  let latest = task
  const outcome = await waitForAccountTestResult({
    account: props.account,
    initialTask: task,
    signal: request.signal,
    submittedAtMs: Date.now(),
    currentModel: () => props.item.model,
    currentTestEndpointMode: () => selectedMode,
    fetchTask: (taskId, _account, signal) => fetchAccountTestTask({
      isManagementView: props.isManagementView === true,
      scopeParams: managementScopeParams(),
      taskId,
      signal
    }),
    cancelTask: async taskId => {
      await cancelAccountTestTask({
        isManagementView: props.isManagementView === true,
        scopeParams: managementScopeParams(),
        taskId
      })
    },
    onUpdate: taskUpdate => {
      latest = taskUpdate
      activeTask.value = taskUpdate
      if (taskUpdate.status === 'running' && runObservedRunningAtMs === undefined) {
        runObservedRunningAtMs = Date.now()
      }
    }
  })
  if (latest.health) return healthTaskResult(latest, selectedMode)
  return outcome
}

function healthTaskResult(task: AccountTestTask, selectedMode: AccountSupportedEndpointMode): AccountTestResult {
  const health = task.health
  const success = health?.outcome === 'success'
  const message = health?.error
    || task.message
    || (success
      ? '验证成功，所选协议已标记为正常'
      : health?.outcome === 'unknown'
        ? '验证完成，但健康状态未更新，请稍后重试'
        : '验证失败，健康状态未恢复')
  return {
    accountId: props.account.id,
    accountName: props.account.name,
    providerCode: props.account.driverCode,
    success,
    statusCode: success ? 200 : undefined,
    errorCode: health?.outcome === 'failure' ? 'health_verification_failed' : undefined,
    message,
    model: props.item.model,
    testEndpointMode: selectedMode,
    durationMs: runObservedRunningAtMs === undefined ? undefined : Math.max(0, Date.now() - runObservedRunningAtMs)
  }
}

function managementScopeParams(): AccountScopeParams | undefined {
  if (!props.isManagementView) return undefined
  return accountOperationScopeParams(props.account, props.scopeParams)
}

function stop() {
  const request = controller
  const task = activeTask.value
  controller = undefined
  request?.abort()
  if (task?.id && task.status !== 'success' && task.status !== 'failed' && task.status !== 'canceled') {
    void cancelAccountTestTask({
      isManagementView: props.isManagementView === true,
      scopeParams: managementScopeParams(),
      taskId: task.id
    }).catch(() => undefined)
  }
  running.value = false
  activeTask.value = undefined
  runObservedRunningAtMs = undefined
  result.value = undefined
}

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
    || error instanceof Error && error.name === 'AbortError'
}

onBeforeUnmount(() => {
  window.clearInterval(clock)
  stop()
})
</script>
