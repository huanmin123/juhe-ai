<template>
  <a-modal
    :open="open"
    :title="verification ? '验证模型' : chatTargets ? '测试账户' : '测试账号连接'"
    width="620px"
    :footer="null"
    :closable="true"
    :keyboard="true"
    :mask-closable="true"
    @cancel="close"
    @update:open="handleOpenUpdate"
  >
    <div v-if="account" class="test-modal">
      <div class="test-account-card">
        <div class="test-account-main">
          <div class="test-account-icon">▶</div>
          <div class="test-account-detail">
            <div class="test-account-name">{{ account.name }}</div>
            <div class="test-account-meta">
              <span v-if="verification">{{ verification.state }}</span>
              <span v-else-if="chatTargets">{{ chatTargets.models.length }} 个模型 · {{ account.protocols?.length }} 种协议</span>
              <a-tag v-else-if="account.protocolFace" :class="`type-tag type-tag-${account.protocolFamily}`">{{ accountIdentityProtocolTextForAccount(account) }}</a-tag>
              <a-tag v-if="!verification" :color="proxyTagColor">{{ proxyTagText }}</a-tag>
              <a-tag v-if="!verification" color="geekblue">{{ currentProviderName }}</a-tag>
            </div>
          </div>
        </div>
        <a-tag v-if="!chatTargets" :color="accountStatusColor(account)">{{ accountStatusText(account) }}</a-tag>
        <a-tag v-else-if="chatTestMock" color="blue">本地模拟</a-tag>
      </div>

      <a-form v-if="!connectionTest" layout="vertical" class="test-form">
        <div class="test-config-row">
          <a-form-item v-if="verification" class="test-config-field" label="当前模型">
            <a-input :value="model" :title="model" readonly />
          </a-form-item>
          <a-form-item v-else class="test-config-field" label="选择测试模型">
            <a-select
              :value="model"
              show-search
              :filter-option="chatTargets ? filterChatModel : false"
              :loading="modelsLoading"
              :disabled="running"
              :options="modelOptions"
              placeholder="选择测试模型"
              @dropdown-visible-change="$emit('load-model-options', $event)"
              @search="$emit('search-model-options', $event)"
              @update:value="$emit('update:model', String($event))"
            >
              <template v-if="modelsTruncated" #dropdownRender="{ menuNode }">
                <ModelOptionsTruncatedHint :menu-node="menuNode" />
              </template>
            </a-select>
            <div v-if="modelsError" class="test-field-error">{{ modelsError }}</div>
          </a-form-item>
          <a-form-item class="test-config-field" :label="verification ? '验证协议' : chatTargets ? '测试协议' : '测试请求形态'">
            <a-select
              class="test-endpoint-select"
              :value="selectedEndpointModeSelectValue"
              :disabled="running || !model.trim()"
              :options="testEndpointModeOptions"
              placeholder="无可测试请求形态"
              @update:value="handleTestEndpointModeUpdate"
            >
              <template v-if="chatTargets" #option="{ label, value }">
                <span>{{ label }}</span>
                <span v-if="!verification && value === recommendedMode" class="test-recommended">推荐</span>
              </template>
            </a-select>
          </a-form-item>
        </div>
      </a-form>
      <div v-else class="test-connection-hint">
        <div class="test-connection-title">连接测试</div>
        <div>只验证 API Key、上游地址与认证是否可达，不调用模型、不生成任何产物。</div>
      </div>

      <div class="test-terminal">
        <div v-if="!outputLines.length" class="test-output-line muted">{{ chatTargets ? '等待开始测试' : '准备开始测试' }}</div>
        <div
          v-for="(line, index) in outputLines"
          :key="index"
          class="test-output-line"
          :class="line.tone"
        >
          {{ line.text }}
        </div>
      </div>

      <div v-if="result" class="test-result-meta">
        <a-collapse class="test-result-collapse" ghost>
          <a-collapse-panel key="result" :header="verification ? '本次验证结果 JSON' : '完整测试结果 JSON'">
            <a-textarea :value="resultJson" :rows="8" readonly />
          </a-collapse-panel>
        </a-collapse>
      </div>

      <div class="test-modal-footer">
        <div class="test-footer-hint">
          <span v-if="verification" role="status">{{ verification.blocked || '仅更新所选协议的健康状态' }}</span>
          <span v-else>{{ chatTargets ? '仅测试所选组合，不改变账户状态' : '本次人工测试配置' }}</span>
        </div>
        <a-space>
          <a-button :disabled="!result" @click="$emit('copy-result', resultJson)">复制完整结果</a-button>
          <a-button v-if="running" danger @click="$emit('stop')">{{ verification ? '停止验证' : '停止测试' }}</a-button>
          <a-button @click="close">关闭</a-button>
          <a-button
            v-if="!running"
            type="primary"
            :disabled="runDisabled"
            @click="$emit('run')"
          >
            {{ result ? '重试' : verification ? '开始验证' : '开始测试' }}
          </a-button>
        </a-space>
      </div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type {
  AccountListItem,
  AccountSupportedEndpointMode,
  AccountTestResult,
  AccountTestTask
} from '@/types/domain'
import type { AccountTestEndpointMode } from './accountTestFlow'
import { ModelOptionsTruncatedHint } from '@/components/ModelOptionsTruncatedHint'
import {
  accountTestSingleOutputLines,
  type AccountTestOutputLine
} from './accountTestDisplayFormatters'
import { accountIdentityProtocolTextForAccount } from './accountProtocolFaces'
import { chatTestMock, chatTestProtocolLabel, type ChatDraftTargets } from './accountChatDraftTest'
import {
  accountStatusColor,
  accountStatusText
} from './accountFormatters'
import {
  accountEndpointModeLabel
} from './accountEndpointModes'

const props = defineProps<{
  account?: AccountListItem
  chatTargets?: ChatDraftTargets
  verification?: { state: string; hint: string; blocked: string }
  activeTask?: AccountTestTask
  model: string
  /** 本地首次观察到任务 running 的时刻（纯本地时钟域，运行耗时显示的起算点） */
  runObservedRunningAtMs?: number
  modelOptions: Array<{ label: string; value: string }>
  modelsError: string
  modelsLoading: boolean
  modelsOptional?: boolean
  modelsReady: boolean
  modelsTruncated?: boolean
  open: boolean
  providerName?: (providerCode?: string) => string
  result?: AccountTestResult
  running: boolean
  testEndpointMode: AccountTestEndpointMode
  testEndpointModes: AccountSupportedEndpointMode[]
  /** 测试方式：connection 时隐藏模型/请求形态，只验证凭证与上游可达性。 */
  testKind?: 'model' | 'connection'
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'copy-result', value: string): void
  (event: 'load-model-options', open: boolean): void
  (event: 'search-model-options', keyword: string): void
  (event: 'run'): void
  (event: 'stop'): void
  (event: 'update:model', value: string): void
  (event: 'update:open', value: boolean): void
  (event: 'update:testEndpointMode', value: AccountTestEndpointMode): void
}>()

function filterChatModel(keyword: string, option?: { label?: unknown; value?: unknown }): boolean {
  const query = keyword.trim().toLowerCase()
  return [option?.label, option?.value].some(text => String(text ?? '').toLowerCase().includes(query))
}
const recommendedMode = computed(() => props.chatTargets?.recommended(props.model)[0])
const testEndpointModeOptions = computed(() => props.testEndpointModes.map(value => {
  const face = props.chatTargets?.faces.get(value)
  return { label: face ? chatTestProtocolLabel(face, value) : accountEndpointModeLabel(value, props.account), value }
}))
const connectionTest = computed(() => props.testKind === 'connection')
const selectedEndpointModeSelectValue = computed<AccountSupportedEndpointMode | undefined>(() => {
  if (props.testEndpointMode !== 'account_default' && props.testEndpointModes.includes(props.testEndpointMode)) {
    return props.testEndpointMode
  }
  return props.testEndpointModes[0]
})
const selectedEndpointModeText = computed(() => {
  const selected = selectedEndpointModeSelectValue.value
  return testEndpointModeOptions.value.find((item) => item.value === selected)?.label
    ?? '无可测试请求形态'
})
// 连接测试不暴露模型、请求形态、请求/响应原文：完整结果 JSON 与复制按钮
// 使用同一白名单投影，避免“内部检查形态”被误认为连接测试的测试协议。
const resultJson = computed(() => {
  const result = props.result
  if (!result) return ''
  if (!connectionTest.value) return JSON.stringify(result, null, 2)
  return JSON.stringify({
    testKind: props.testKind,
    success: result.success,
    statusCode: result.statusCode,
    errorCode: result.errorCode,
    message: result.message,
    traceId: result.traceId,
    durationMs: result.durationMs,
    firstTokenMs: result.firstTokenMs,
    accountStatusChanged: result.accountStatusChanged,
    accountStatus: result.accountStatus,
    errorPolicyAction: result.errorPolicyAction,
    errorPolicyReason: result.errorPolicyReason
  }, null, 2)
})
const runDisabled = computed(() => {
  if (connectionTest.value) return !props.modelsReady
  return (
    (!props.modelsOptional && (props.modelsLoading || Boolean(props.modelsError)))
    || !props.modelsReady
    || !props.model.trim()
    || !selectedEndpointModeSelectValue.value
  )
})
const currentProviderName = computed(() => props.account
  ? props.providerName?.(props.account.driverCode) ?? '未知供应商'
  : ''
)
// 账户只绑代理池（代理池设计 §9.2）：proxyTargetType=pool 或配置了 proxyPoolId 即显示代理池标签。
const hasProxyTarget = computed(() => Boolean(
  props.account?.proxyPoolId
  || props.account?.proxyTargetType === 'pool'
))
const proxyTagText = computed(() => hasProxyTarget.value ? '代理池' : '无代理')
const proxyTagColor = computed(() => {
  if (props.account?.proxyProfileUnavailable) return 'red'
  return hasProxyTarget.value ? 'cyan' : 'default'
})
const outputAccount = computed(() => {
  const mode = selectedEndpointModeSelectValue.value
  const face = mode && props.chatTargets?.faces.get(mode)
  return face && props.account ? { ...props.account, protocolFace: face } : props.account
})
const outputLines = computed<AccountTestOutputLine[]>(() => {
  if (props.verification) {
    if (props.running) return [{ text: '正在验证 ' + props.model + ' · ' + selectedEndpointModeText.value, tone: 'info' }]
    if (!props.result) return [{ text: props.verification.hint, tone: 'muted' }]
    if (!props.account) return []
    return accountTestSingleOutputLines({
      account: outputAccount.value,
      activeTask: props.activeTask,
      testEndpointMode: props.testEndpointMode,
      selectedEndpointModeText: selectedEndpointModeText.value,
      model: props.model,
      providerLabel: (account) => props.providerName?.(account.driverCode) ?? '未知供应商',
      result: props.result,
      running: false,
      testKind: 'model'
    })
  }
  if (chatTestMock && props.chatTargets && props.running) {
    return [{ text: `正在模拟测试 ${props.model} · ${selectedEndpointModeText.value}`, tone: 'info' }]
  }
  return accountTestSingleOutputLines({
    account: outputAccount.value,
    activeTask: props.activeTask,
    runObservedRunningAtMs: props.runObservedRunningAtMs,
    testEndpointMode: props.testEndpointMode,
    selectedEndpointModeText: selectedEndpointModeText.value,
    model: props.model,
    providerLabel: (account) => props.providerName?.(account.driverCode) ?? '未知供应商',
    result: props.result,
    running: props.running,
    testKind: props.testKind
  })
})

function close() {
  emit('close')
}

function handleOpenUpdate(value: boolean) {
  if (!value) {
    close()
    return
  }
  emit('update:open', value)
}

function handleTestEndpointModeUpdate(value: string | number | undefined): void {
  const option = testEndpointModeOptions.value.find((item) => item.value === value)
  if (option) {
    emit('update:testEndpointMode', option.value)
  }
}
</script>

<style scoped>
.test-modal {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.test-account-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface-soft);
}

.test-account-main {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
}

.test-account-icon {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 40px;
  height: 40px;
  color: var(--juhe-fg-invert);
  border-radius: 8px;
  background: var(--juhe-primary);
}

.test-account-name {
  overflow: hidden;
  color: var(--juhe-fg);
  font-size: 16px;
  font-weight: 700;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.test-account-detail {
  min-width: 0;
}

.test-account-meta {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-top: 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.test-form :deep(.ant-form-item) {
  margin-bottom: 0;
}

.test-config-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
  gap: 12px;
}

.test-config-field {
  min-width: 0;
}

.test-connection-hint {
  display: grid;
  gap: 4px;
  padding: 12px 14px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface-soft);
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 1.6;
}

.test-connection-title {
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
}

.test-endpoint-select {
  width: 100%;
}

.test-recommended {
  margin-left: 6px;
  color: var(--juhe-primary);
  font-size: 12px;
}

.test-field-error {
  margin-top: 6px;
  color: var(--juhe-danger);
  font-size: 12px;
  line-height: 1.5;
}

.test-terminal {
  min-height: 112px;
  max-height: 300px;
  overflow: auto;
  padding: 14px 16px;
  color: #dbeafe;
  font-family: Consolas, 'Courier New', monospace;
  font-size: 13px;
  line-height: 1.65;
  white-space: pre-wrap;
  border: 1px solid #334155;
  border-radius: 8px;
  background: #0f172a;
}

.test-output-line.muted {
  color: var(--juhe-faint);
}

.test-output-line.info {
  color: #60a5fa;
}

.test-output-line.success {
  color: #34d399;
}

.test-output-line.warning {
  color: #facc15;
}

.test-output-line.error {
  color: #f87171;
}

.test-output-line.label {
  color: #facc15;
  font-weight: 700;
}

.test-output-line.divider {
  height: 1px;
  padding: 0;
  margin: 10px 0;
  overflow: hidden;
  background: #334155;
}

.test-result-meta {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.test-result-collapse {
  border-radius: 8px;
  background: var(--juhe-surface-soft);
}

.test-modal-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding-top: 12px;
  border-top: 1px solid var(--juhe-border);
}

.test-footer-hint {
  display: flex;
  gap: 16px;
  color: var(--juhe-muted);
  font-size: 12px;
}

@media (max-width: 720px) {
  .test-account-card,
  .test-modal-footer {
    align-items: stretch;
    flex-direction: column;
  }

  .test-account-meta {
    flex-wrap: wrap;
  }

  .test-config-row {
    grid-template-columns: 1fr;
  }
}
</style>
