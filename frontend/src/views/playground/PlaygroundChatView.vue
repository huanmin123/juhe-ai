<template>
  <a-card class="page-card responsive-page-card">
    <div class="playground-chat-layout">
      <aside class="playground-side">
        <a-form layout="vertical">
          <a-form-item label="API Key" required>
            <a-select
              v-model:value="apiKeyId"
              :options="keyOptions"
              :loading="keysLoading"
              allow-clear
              show-search
              option-filter-prop="label"
              placeholder="选择要试玩的 API Key"
              @change="handleApiKeyChange"
            />
          </a-form-item>
          <a-form-item label="模型" required>
            <a-select
              v-model:value="modelId"
              :options="modelOptions"
              :loading="modelsLoading"
              :disabled="!apiKeyId || modelsLoading || !modelOptions.length"
              show-search
              option-filter-prop="label"
              :placeholder="apiKeyId ? '选择 chat 模型' : '先选择 API Key'"
            />
            <div v-if="keysLoadError || modelsLoadError" class="playground-form-error">{{ keysLoadError || modelsLoadError }}</div>
          </a-form-item>
          <a-form-item label="System 提示词（可选）">
            <a-textarea
              v-model:value="system"
              :rows="3"
              placeholder="设定助手的行为与语气"
            />
          </a-form-item>
          <a-form-item :label="`温度 ${temperature.toFixed(1)}`">
            <a-slider v-model:value="temperature" :min="0" :max="2" :step="0.1" />
          </a-form-item>
          <a-form-item label="最大生成长度（可选）">
            <a-input-number
              v-model:value="maxTokens"
              :min="1"
              placeholder="默认不限制"
              style="width: 100%"
            />
          </a-form-item>
          <a-form-item>
            <div class="playground-inline-row">
              <a-tooltip title="演练场对话固定流式输出（后端仅支持 stream: true）">
                <span class="playground-toggle-label">流式输出</span>
              </a-tooltip>
              <a-switch v-model:checked="stream" disabled />
            </div>
          </a-form-item>
          <a-collapse ghost class="playground-advanced-collapse">
            <a-collapse-panel key="advanced" header="高级参数">
              <a-form-item :label="`核采样 Top P ${topP.toFixed(2)}`">
                <a-slider v-model:value="topP" :min="0" :max="1" :step="0.05" />
              </a-form-item>
              <a-form-item :label="`频率惩罚 ${frequencyPenalty.toFixed(1)}`">
                <a-slider v-model:value="frequencyPenalty" :min="-2" :max="2" :step="0.1" />
              </a-form-item>
              <a-form-item :label="`存在惩罚 ${presencePenalty.toFixed(1)}`">
                <a-slider v-model:value="presencePenalty" :min="-2" :max="2" :step="0.1" />
              </a-form-item>
            </a-collapse-panel>
          </a-collapse>
        </a-form>
      </aside>

      <section class="playground-conversation">
        <div ref="messageListEl" class="playground-messages">
          <a-empty
            v-if="!messages.length"
            class="playground-empty"
            description="选择 API Key 与模型，发送第一条消息开始试玩"
          />
          <template v-for="(item, index) in messages" :key="index">
            <div v-if="item.role === 'user'" class="playground-message-user">
              <div class="playground-bubble playground-bubble-user">{{ item.content }}</div>
            </div>
            <div v-else class="playground-message-assistant">
              <!-- 助手消息渲染前清洗（演练场设计 §4.1 v1.6）：think/thinking 提取为
                   「思考过程」折叠区（流式未闭合自动展开），response/reasoning/answer
                   剥壳留内容；多轮 history 回传仍用原始 content（清洗只影响显示）。 -->
              <div
                v-if="item.view?.content || item.view?.reasoning"
                class="playground-bubble playground-bubble-assistant"
              >
                <a-collapse
                  v-if="item.view.reasoning"
                  class="playground-think-collapse"
                  ghost
                  :default-active-key="item.streaming && item.view.thinkingOpen ? ['think'] : []"
                >
                  <a-collapse-panel key="think" :header="item.streaming && item.view.thinkingOpen ? '思考中…' : '思考过程'">
                    <PlaygroundMarkdown :content="item.view.reasoning" />
                  </a-collapse-panel>
                </a-collapse>
                <PlaygroundMarkdown :content="item.view.content" />
                <div v-if="item.streaming && item.view.thinkingOpen" class="playground-streaming-hint">思考中…</div>
              </div>
              <div v-if="item.streaming && !item.content" class="playground-streaming-hint">生成中…</div>
            </div>
          </template>
          <a-alert
            v-if="streamError"
            class="playground-error-bar"
            type="error"
            show-icon
            :message="streamError.message"
            :description="streamError.code ? `错误码：${streamError.code}` : undefined"
          />
        </div>
        <div class="playground-composer">
          <div class="playground-composer-box">
            <a-textarea
              v-model:value="draft"
              class="playground-composer-input"
              :rows="3"
              :bordered="false"
              placeholder="输入消息"
              @keydown="handleComposerKeydown"
            />
            <div class="playground-composer-bar">
              <div class="playground-composer-tools">
                <a-popconfirm
                  title="清空当前对话？消息只存在本页内存中，清空后不可恢复。"
                  ok-text="清空"
                  :ok-button-props="{ danger: true }"
                  cancel-text="取消"
                  @confirm="clearConversation"
                >
                  <a-tooltip title="清空对话">
                    <button type="button" class="playground-composer-tool" :disabled="!messages.length || sending">
                      <DeleteOutlined />
                    </button>
                  </a-tooltip>
                </a-popconfirm>
                <span class="playground-composer-hint">Enter 发送，Shift + Enter 换行</span>
              </div>
              <a-button
                class="playground-composer-send"
                type="primary"
                shape="circle"
                :loading="sending"
                :disabled="!canSend"
                @click="send"
              >
                <template #icon>
                  <ArrowUpOutlined />
                </template>
              </a-button>
            </div>
          </div>
        </div>
      </section>
    </div>
  </a-card>
</template>

<script setup lang="ts">
defineOptions({ name: 'PlaygroundChatView' })

import { computed, nextTick, onMounted, ref } from 'vue'
import { ArrowUpOutlined, DeleteOutlined } from '@ant-design/icons-vue'
import { message } from '@/lib/antd'

import { api } from '@/api/client'
import { PlaygroundStreamHttpError } from '@/api/domains/playground'
import { extractApiErrorMessage } from '@/shared/apiError'
import type { PlaygroundChatMessage, PlaygroundStreamEvent } from '@/types/domain/playground'
import PlaygroundMarkdown from './PlaygroundMarkdown.vue'
import { splitAssistantContent, type AssistantContentSplit } from './assistantTagScrub'
import { usePlaygroundCatalog } from './usePlaygroundCatalog'

// 对话试玩（演练场设计 §4.1）：一次性对话——消息只存在于本页内存（无本地持久化、
// 无会话落库、无断线续传），刷新即空；SSE delta 实时透出即打字机效果。
// 2026-11-22 Key 化：先选 API Key 后选模型，归一 SSE 事件只剩 delta/usage/error。

interface PlaygroundChatItem {
  role: 'user' | 'assistant'
  content: string
  usage?: { promptTokens: number; completionTokens: number; totalTokens: number }
  streaming?: boolean
  // 渲染层清洗结果（演练场设计 §4.1 v1.6）：content 每次变化时由
  // splitAssistantContent 重算，模板只读不重算；history 回传仍用原始 content。
  view?: AssistantContentSplit
}

interface PlaygroundStreamError {
  code?: string
  message: string
}

const {
  keysLoading,
  keysLoadError,
  modelsLoading,
  modelsLoadError,
  apiKeyId,
  modelId,
  keyOptions,
  modelOptions,
  handleApiKeyChange,
  loadCatalog
} = usePlaygroundCatalog('chat')

const system = ref('')
const temperature = ref(0.7)
const maxTokens = ref<number>()
const stream = ref(true)
const topP = ref(1)
const frequencyPenalty = ref(0)
const presencePenalty = ref(0)

const messages = ref<PlaygroundChatItem[]>([])
const draft = ref('')
const streamError = ref<PlaygroundStreamError>()
const sending = ref(false)
const messageListEl = ref<HTMLElement>()

const canSend = computed(() => Boolean(draft.value.trim() && apiKeyId.value && modelId.value && !sending.value))

onMounted(() => {
  void loadCatalog()
})

function handleComposerKeydown(event: KeyboardEvent): void {
  // Enter 发送,Shift+Enter 换行(2026-11-01 用户裁决);Ctrl/Cmd+Enter 保留同义发送。
  if (event.key !== 'Enter') return
  if (event.shiftKey) return
  event.preventDefault()
  void send()
}

async function send(): Promise<void> {
  if (sending.value) return
  const content = draft.value.trim()
  if (!content) {
    message.warning('请输入要发送的内容')
    return
  }
  if (!apiKeyId.value || !modelId.value) {
    message.warning('请先选择 API Key 与模型')
    return
  }
  // 全量上下文由客户端携带（服务端零状态）：只回放可见的 user/assistant 正文。
  const history: PlaygroundChatMessage[] = []
  for (const item of messages.value) {
    if (item.role === 'user') history.push({ role: 'user', content: item.content })
    else if (item.content) history.push({ role: 'assistant', content: item.content })
  }
  history.push({ role: 'user', content })

  messages.value.push({ role: 'user', content })
  draft.value = ''
  const assistant: PlaygroundChatItem = { role: 'assistant', content: '', streaming: true, view: splitAssistantContent('') }
  messages.value.push(assistant)
  streamError.value = undefined
  sending.value = true
  scrollToBottom()
  try {
    await api.playground.chatStream({
      apiKeyId: apiKeyId.value,
      modelId: modelId.value,
      messages: history,
      system: system.value.trim() || undefined,
      temperature: temperature.value,
      maxTokens: maxTokens.value ?? null,
      stream: true,
      topP: topP.value,
      frequencyPenalty: frequencyPenalty.value,
      presencePenalty: presencePenalty.value,
      onEvent: (event: PlaygroundStreamEvent) => applyStreamEvent(assistant, event)
    })
  } catch (error) {
    console.error(error)
    streamError.value = error instanceof PlaygroundStreamHttpError
      ? { code: error.code, message: error.message }
      : { message: extractApiErrorMessage(error, '对话请求失败，请稍后重试') }
  } finally {
    assistant.streaming = false
    assistant.view = splitAssistantContent(assistant.content)
    sending.value = false
    scrollToBottom()
  }
}

function applyStreamEvent(item: PlaygroundChatItem, event: PlaygroundStreamEvent): void {
  switch (event.type) {
    case 'delta':
      item.content += event.text
      item.view = splitAssistantContent(item.content)
      scrollToBottom()
      break
    case 'usage':
      item.usage = {
        promptTokens: event.promptTokens,
        completionTokens: event.completionTokens,
        totalTokens: event.totalTokens
      }
      break
    case 'error':
      streamError.value = { code: event.code, message: event.message }
      break
  }
}

function clearConversation(): void {
  messages.value = []
  streamError.value = undefined
}

function scrollToBottom(): void {
  void nextTick(() => {
    const el = messageListEl.value
    if (el) el.scrollTop = el.scrollHeight
  })
}
</script>

<style scoped>
/* 卡片体（responsive-page-card）是固定视口高的 flex 容器：布局撑满剩余空间，
   左栏与消息区各自内部滚动（对照参考站 playgroud 布局口径）。 */
.playground-chat-layout {
  flex: 1;
  min-height: 0;
  display: grid;
  grid-template-columns: 300px minmax(0, 1fr);
  grid-template-rows: minmax(0, 1fr);
  gap: 24px;
}

.playground-side {
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  padding-right: 4px;
}

/* 左栏节奏：表单项间距与 label 间距沿用 antd vertical 默认（与参考站一致），
   仅弱化最大生成长度数字输入的边框存在感。 */
.playground-side :deep(.ant-input-number) {
  border-color: var(--juhe-border);
  background: var(--juhe-surface-soft);
}

.playground-side :deep(.ant-input-number:hover) {
  border-color: var(--juhe-border-strong);
}

.playground-form-error {
  margin-top: 6px;
  color: var(--juhe-danger);
  font-size: 12px;
}

.playground-toggle-label {
  cursor: help;
}

.playground-inline-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.playground-advanced-collapse {
  margin-bottom: 12px;
}

.playground-conversation {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
}

/* 消息区直接铺在卡片面上（无独立边框/底色），flex 撑满右栏，空态随之垂直居中 */
.playground-messages {
  flex: 1;
  min-height: 0;
  padding: 4px 4px 12px;
  overflow-y: auto;
  overscroll-behavior: contain;
}

.playground-empty {
  height: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
}

.playground-message-user {
  display: flex;
  justify-content: flex-end;
  margin: 0 4px 12px;
}

.playground-message-assistant {
  margin: 0 4px 12px;
}

.playground-bubble {
  max-width: 76%;
  padding: 8px 12px;
  border-radius: 10px;
  font-size: 14px;
  line-height: 1.7;
  overflow-wrap: anywhere;
}

.playground-bubble-user {
  background: var(--juhe-accent-soft);
  white-space: pre-wrap;
}

.playground-bubble-assistant {
  max-width: 100%;
  /* AI 回复无背景（2026-11-01 用户裁决）：与页面同底色，去气泡底与圆角。 */
  background: transparent;
  border-radius: 0;
  padding: 0;
}

.playground-streaming-hint {
  margin-top: 6px;
  color: var(--juhe-faint);
  font-size: 12px;
}

/* 思考过程折叠区（演练场设计 §4.1 v1.6）：小号 muted，与正文拉开层次 */
.playground-think-collapse {
  margin: 0 0 6px;
}

.playground-think-collapse :deep(.ant-collapse-header) {
  padding: 0 0 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.playground-think-collapse :deep(.ant-collapse-content-box) {
  padding: 4px 0 8px;
  color: var(--juhe-muted);
  font-size: 13px;
  border-top: 1px dashed var(--juhe-border);
}

.playground-error-bar {
  margin: 12px 4px 0;
}

.playground-composer {
  margin-top: 12px;
}

/* 一体化输入区：textarea 与工具行同处一个圆角容器，容器统一承担边框与聚焦态 */
.playground-composer-box {
  border: 1px solid var(--juhe-border);
  border-radius: var(--juhe-radius);
  background: var(--juhe-surface);
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}

.playground-composer-box:focus-within {
  border-color: var(--juhe-accent-mid);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--juhe-accent) 8%, transparent);
}

.playground-composer-box .playground-composer-input {
  display: block;
  width: 100%;
  padding: 10px 12px 2px;
  background: transparent;
  border: none;
  box-shadow: none;
  font-size: 14px;
  line-height: 1.6;
  resize: none;
}

.playground-composer-box .playground-composer-input:focus,
.playground-composer-box .playground-composer-input.ant-input-focused {
  border: none;
  box-shadow: none;
}

.playground-composer-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 4px 8px 8px 12px;
}

.playground-composer-tools {
  display: flex;
  align-items: center;
  gap: 10px;
}

.playground-composer-tool {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: none;
  border-radius: 8px;
  background: transparent;
  color: var(--juhe-muted);
  font-size: 15px;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}

.playground-composer-tool:hover:not(:disabled) {
  background: var(--juhe-accent-soft);
  color: var(--juhe-fg);
}

.playground-composer-tool:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.playground-composer-hint {
  font-size: 12px;
  color: var(--juhe-faint);
}

/* 压缩 antd 默认 40px 圆形按钮到工具行尺度 */
.playground-composer-send {
  width: 34px !important;
  height: 34px !important;
  min-width: 34px !important;
  padding: 0 !important;
}

.playground-composer-send :deep(.anticon) {
  font-size: 16px;
}

@media (max-width: 992px) {
  .playground-chat-layout {
    grid-template-columns: 1fr;
    grid-template-rows: none;
    overflow-y: auto;
  }

  .playground-side {
    overflow: visible;
  }

  .playground-messages {
    flex: none;
    height: 380px;
  }

  .playground-bubble {
    max-width: 100%;
  }
}
</style>
