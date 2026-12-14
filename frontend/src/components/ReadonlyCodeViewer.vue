<template>
  <div class="readonly-code-viewer" :class="{ 'readonly-code-viewer-loading': formatting }">
    <div v-if="showToolbar" class="readonly-code-viewer-toolbar">
      <div class="readonly-code-viewer-meta">
        <strong v-if="title" class="readonly-code-viewer-title">{{ title }}</strong>
        <a-tag :color="isJson ? 'blue' : 'default'">{{ languageLabel }}</a-tag>
        <span>{{ formattedSizeText }}</span>
        <span v-if="formatError" class="readonly-code-viewer-warning">{{ formatError }}</span>
      </div>
      <a-space size="small">
        <a-tooltip title="搜索当前内容">
          <a-button size="small" :disabled="!displayText" @click="openSearch">
            <template #icon><search-outlined /></template>
          </a-button>
        </a-tooltip>
        <a-tooltip title="复制当前内容">
          <a-button size="small" :disabled="!displayText" @click="copyDisplayText">
            <template #icon><copy-outlined /></template>
          </a-button>
        </a-tooltip>
      </a-space>
    </div>
    <a-spin :spinning="formatting">
      <div ref="editorRoot" class="readonly-code-viewer-editor" />
    </a-spin>
  </div>
</template>

<script setup lang="ts">
import { CopyOutlined, SearchOutlined } from '@ant-design/icons-vue'
import { json } from '@codemirror/lang-json'
import { bracketMatching } from '@codemirror/language'
import { Compartment, EditorState } from '@codemirror/state'
import { highlightSelectionMatches, openSearchPanel, search, searchKeymap } from '@codemirror/search'
import { EditorView, highlightActiveLine, highlightSpecialChars, keymap, lineNumbers } from '@codemirror/view'
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'

import { codeMirrorThemeExtensions } from '@/theme/codemirror'
import { copyTextToClipboard } from '@/shared/clipboard'
import { useTheme } from '@/theme'

const jsonAutoFormatMaxChars = 256 * 1024

const props = withDefaults(defineProps<{
  attachedToolbar?: boolean
  contentType?: string
  emptyText?: string
  height?: number
  showToolbar?: boolean
  text?: string
  title?: string
}>(), {
  attachedToolbar: false,
  contentType: '',
  emptyText: '',
  height: 420,
  showToolbar: true,
  text: '',
  title: ''
})

const editorRoot = ref<HTMLElement>()
const displayText = ref('')
const formatError = ref('')
const formatting = ref(false)

let editorView: EditorView | undefined
let formatTaskId = 0
let formatTimer: number | undefined
let componentDisposed = false
let componentActive = true

// 高亮与 darkTheme 扩展通过 Compartment 替换：reconfigure 只换扩展，
// 保留 EditorState 的文档、滚动位置和选区（设计 §4.9）。
const themeCompartment = new Compartment()
const { activeTheme, themeRevision } = useTheme()
const colorScheme = computed(() => activeTheme.value.colorScheme)

const hasText = computed(() => Boolean(props.text))
const sourceText = computed(() => props.text || props.emptyText)
const isJson = computed(() => hasText.value
  ? isJsonLike(props.contentType, props.text)
  : isJsonLike('', props.emptyText))
const languageLabel = computed(() => isJson.value ? 'JSON' : 'Text')
const formattedSizeText = computed(() => formatBytes(new Blob([displayText.value]).size))

watch(
  () => [props.text, props.contentType, props.emptyText] as const,
  () => {
    scheduleFormat()
  },
  { immediate: true }
)

watch(
  () => props.height,
  () => {
    void nextTick(updateEditor)
  }
)

watch(themeRevision, () => {
  if (!editorView) return
  editorView.dispatch({
    effects: themeCompartment.reconfigure(codeMirrorThemeExtensions(colorScheme.value))
  })
})

onMounted(() => {
  componentDisposed = false
  componentActive = true
  updateEditor()
})

onActivated(() => {
  componentActive = true
  void scheduleFormat()
  void nextTick(updateEditor)
})

onDeactivated(() => {
  componentActive = false
  cancelScheduledFormat()
  destroyEditor()
})

onBeforeUnmount(() => {
  componentDisposed = true
  componentActive = false
  cancelScheduledFormat()
  destroyEditor()
})

async function scheduleFormat(): Promise<void> {
  const taskId = ++formatTaskId
  formatting.value = true
  await nextTick()
  if (componentDisposed || !componentActive) return
  cancelScheduledFormat()
  formatTimer = window.setTimeout(() => {
    formatTimer = undefined
    if (componentDisposed || !componentActive || taskId !== formatTaskId) return
    const result = formatForDisplay(sourceText.value || '', isJson.value)
    displayText.value = result.text
    formatError.value = result.error
    formatting.value = false
    void nextTick(updateEditor)
  }, 0)
}

function cancelScheduledFormat(): void {
  if (formatTimer && typeof window !== 'undefined') {
    window.clearTimeout(formatTimer)
    formatTimer = undefined
  }
}

function formatForDisplay(text: string, shouldFormatJson: boolean): { text: string; error: string } {
  if (!text) return { text: '', error: '' }
  if (!shouldFormatJson) return { text, error: '' }
  if (text.length > jsonAutoFormatMaxChars) {
    return { text, error: '内容较大，已按原文展示' }
  }
  try {
    return { text: JSON.stringify(JSON.parse(text), null, 2), error: '' }
  } catch {
    return { text, error: 'JSON 格式化失败，已按原文展示' }
  }
}

function updateEditor(): void {
  if (componentDisposed || !componentActive) return
  if (!editorRoot.value) return
  const state = createEditorState(displayText.value, isJson.value)
  if (!editorView) {
    editorView = new EditorView({
      parent: editorRoot.value,
      state
    })
    return
  }
  editorView.setState(state)
}

function destroyEditor(): void {
  editorView?.destroy()
  editorView = undefined
}

function createEditorState(doc: string, shouldUseJson: boolean): EditorState {
  const editorHeight = `${props.height}px`
  const editorBorderRadius = props.showToolbar || props.attachedToolbar ? '0 0 8px 8px' : '8px'
  return EditorState.create({
    doc,
    extensions: [
      lineNumbers(),
      EditorState.phrases.of(codeMirrorChinesePhrases),
      highlightSpecialChars(),
      highlightActiveLine(),
      bracketMatching(),
      themeCompartment.of(codeMirrorThemeExtensions(colorScheme.value)),
      search({ top: true }),
      highlightSelectionMatches(),
      EditorState.readOnly.of(true),
      EditorView.editable.of(false),
      EditorView.lineWrapping,
      keymap.of(searchKeymap),
      EditorView.theme({
        '&': {
          height: editorHeight,
          border: '1px solid var(--juhe-border)',
          borderRadius: editorBorderRadius,
          fontSize: '12px'
        },
        '&.cm-focused': {
          outline: 'none'
        },
        '.cm-scroller': {
          fontFamily: "Consolas, 'Courier New', monospace"
        },
        '.cm-content': {
          minHeight: editorHeight
        },
        '.cm-gutters': {
          backgroundColor: 'var(--juhe-surface-soft)',
          borderRight: '1px solid var(--juhe-border)',
          color: 'var(--juhe-muted)'
        },
        '.cm-activeLine': {
          backgroundColor: 'var(--juhe-surface-soft)'
        },
        '.cm-activeLineGutter': {
          backgroundColor: 'var(--juhe-accent-soft)'
        }
      }),
      shouldUseJson ? json() : []
    ]
  })
}

async function openSearch(): Promise<void> {
  if (!editorView) return
  openSearchPanel(editorView)
}

async function copyDisplayText(): Promise<void> {
  await copyTextToClipboard(displayText.value, '内容已复制')
}

defineExpose({ copyDisplayText, openSearch })

const codeMirrorChinesePhrases: Record<string, string> = {
  'Find': '搜索',
  'Replace': '替换',
  'next': '下一个',
  'previous': '上一个',
  'all': '全部',
  'match case': '区分大小写',
  'regexp': '正则',
  'by word': '整词',
  'replace': '替换',
  'replace all': '全部替换',
  'close': '关闭',
  'current match': '当前匹配',
  'on line': '第',
  'Go to line': '跳转到行',
  'go': '跳转',
  'replaced match on line $': '已替换第 $ 行的匹配',
  'replaced $ matches': '已替换 $ 个匹配'
}

function isJsonLike(contentType: string | undefined, text: string | undefined): boolean {
  const normalizedContentType = (contentType || '').toLowerCase()
  if (normalizedContentType.includes('json') || normalizedContentType.includes('+json')) return true
  const trimmed = (text || '').trimStart()
  return trimmed.startsWith('{') || trimmed.startsWith('[')
}

function formatBytes(value: number): string {
  if (value >= 1024 * 1024) return `${(value / 1024 / 1024).toFixed(2)} MB`
  if (value >= 1024) return `${(value / 1024).toFixed(1)} KB`
  return `${value} B`
}
</script>

<style scoped>
.readonly-code-viewer {
  background: var(--juhe-surface);
}

.readonly-code-viewer-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 10px;
  border: 1px solid var(--juhe-border);
  border-bottom: 0;
  border-radius: 8px 8px 0 0;
  background: var(--juhe-surface-soft);
}

.readonly-code-viewer-meta {
  display: flex;
  align-items: center;
  min-width: 0;
  gap: 8px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.readonly-code-viewer-title {
  flex: 0 0 auto;
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 700;
}

.readonly-code-viewer-warning {
  color: var(--juhe-warn);
}

.readonly-code-viewer-editor {
  overflow: hidden;
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding: 8px 34px 8px 10px;
  border-bottom: 1px solid var(--juhe-border);
  background: var(--juhe-surface-soft);
  color: var(--juhe-fg-soft);
  font-size: 12px;
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search input.cm-textfield) {
  width: min(260px, 100%);
  height: 24px;
  padding: 0 7px;
  border: 1px solid var(--juhe-border-strong);
  border-radius: 6px;
  background: var(--juhe-surface);
  color: var(--juhe-fg);
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search input.cm-textfield:focus) {
  border-color: var(--juhe-accent);
  outline: none;
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--juhe-accent) 12%, transparent);
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search .cm-button) {
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--juhe-border-strong);
  border-radius: 6px;
  background: var(--juhe-surface);
  color: var(--juhe-fg-soft);
  cursor: pointer;
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search .cm-button:hover) {
  border-color: var(--juhe-accent);
  color: var(--juhe-accent);
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search label) {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  margin: 0;
  color: var(--juhe-muted);
}

.readonly-code-viewer-editor :deep(.cm-panel.cm-search [name='close']) {
  top: 8px;
  right: 10px;
  color: var(--juhe-muted);
  cursor: pointer;
}

.readonly-code-viewer-loading .readonly-code-viewer-editor {
  min-height: 280px;
}

@media (max-width: 640px) {
  .readonly-code-viewer-editor :deep(.cm-panel.cm-search input.cm-textfield) {
    flex: 1 1 180px;
  }
}
</style>
