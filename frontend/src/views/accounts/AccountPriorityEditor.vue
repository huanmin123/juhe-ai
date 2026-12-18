<template>
  <div ref="editorRef" class="account-priority-editor" :class="{ 'account-priority-editor-mobile': mobile }">
    <div v-if="editing" class="account-priority-control" :class="{ 'is-saving': saving }">
      <a-input-number
        ref="inputRef"
        v-model:value="draftPriority"
        :aria-label="label"
        :bordered="false"
        class="account-priority-input"
        :controls="false"
        :disabled="saving"
        :min="0"
        :precision="0"
        size="small"
        @keydown.esc.stop="cancel"
        @press-enter="save"
      />
      <button
        :aria-label="`保存${label}`"
        class="account-priority-confirm"
        :disabled="saving"
        :title="`保存${label}`"
        type="button"
        @click="save"
      >
        <LoadingOutlined v-if="saving" spin />
        <CheckOutlined v-else />
      </button>
    </div>
    <!-- 编辑态只显示输入控件：trigger 分支必须排除 editing，否则原始值按钮与编辑框并排漏出（2026-10-24 用户报障同源）。 -->
    <a-button
      v-if="!editing && editable"
      class="account-priority-trigger"
      size="small"
      type="link"
      @click="startEditing"
    >
      <span>{{ priority }}</span>
      <EditOutlined class="account-priority-edit-icon" />
    </a-button>
    <span v-else-if="!editing" class="account-priority-readonly">{{ priority }}</span>
  </div>
</template>

<script setup lang="ts">
import { CheckOutlined, EditOutlined, LoadingOutlined } from '@ant-design/icons-vue'
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'

import { message } from '@/lib/antd'

const props = withDefaults(defineProps<{
  editable: boolean
  editing: boolean
  /** 单元格语义名（aria/title 文案）：缺省「账户优先级」；代理池成员表的顺序/权重复用本组件。 */
  label?: string
  mobile?: boolean
  priority: number
  savePriority: (priority: number) => Promise<boolean>
}>(), { label: '账户优先级' })

const emit = defineEmits<{
  (event: 'cancel-edit'): void
  (event: 'start-edit'): void
}>()

const editorRef = ref<HTMLElement>()
const inputRef = ref<{ focus?: () => void }>()
const saving = ref(false)
const draftPriority = ref<number | null>(props.priority)

watch(
  () => props.priority,
  (priority) => {
    if (!props.editing) draftPriority.value = priority
  }
)

watch(
  () => props.editing,
  (editing) => {
    draftPriority.value = props.priority
    document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
    if (editing) {
      document.addEventListener('pointerdown', handleDocumentPointerDown, true)
      void nextTick(() => inputRef.value?.focus?.())
    }
  }
)

function startEditing(): void {
  if (!props.editable || saving.value) return
  emit('start-edit')
}

function cancel(): void {
  if (saving.value) return
  draftPriority.value = props.priority
  emit('cancel-edit')
}

async function save(): Promise<void> {
  if (saving.value) return
  const priority = Number(draftPriority.value)
  if (!Number.isInteger(priority) || priority < 0) {
    message.warning('优先级必须是大于等于 0 的整数')
    return
  }
  if (priority === props.priority) {
    cancel()
    return
  }

  saving.value = true
  try {
    if (await props.savePriority(priority)) emit('cancel-edit')
  } finally {
    saving.value = false
  }
}

function handleDocumentPointerDown(event: PointerEvent): void {
  if (!props.editing || saving.value) return
  const target = event.target
  if (target instanceof Node && !editorRef.value?.contains(target)) cancel()
}

onBeforeUnmount(() => document.removeEventListener('pointerdown', handleDocumentPointerDown, true))
</script>

<style scoped>
.account-priority-editor {
  display: inline-flex;
  align-items: center;
  min-height: 24px;
}

.account-priority-trigger {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 2px;
  color: inherit;
  font: inherit;
}

.account-priority-trigger:hover,
.account-priority-trigger:focus-visible {
  color: var(--juhe-accent);
}

/* antd 的 .ant-btn-link:not(:disabled):not(.ant-btn-disabled):hover 以更高优先级
   压掉组件 hover 色，这里用同级链式选择器反压，保证悬浮互动反馈可见。 */
.account-priority-trigger.ant-btn-link:not(:disabled):not(.ant-btn-disabled):hover,
.account-priority-trigger.ant-btn-link:not(:disabled):not(.ant-btn-disabled):focus-visible {
  color: var(--juhe-accent);
  background-color: var(--juhe-accent-soft);
}

.account-priority-trigger:hover .account-priority-edit-icon,
.account-priority-trigger:focus-visible .account-priority-edit-icon {
  color: var(--juhe-accent-strong);
}

.account-priority-edit-icon {
  color: var(--juhe-faint);
  font-size: 12px;
}

.account-priority-control {
  position: relative;
  display: inline-flex;
  width: 85px;
  align-items: center;
  overflow: hidden;
  border: 1px solid var(--juhe-border-strong);
  border-radius: 8px;
  background: var(--juhe-surface);
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--juhe-accent) 10%, transparent);
  transition: border-color 160ms ease, box-shadow 160ms ease;
}

.account-priority-control:focus-within {
  border-color: var(--juhe-accent);
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--juhe-accent) 14%, transparent);
}

.account-priority-control.is-saving {
  background: var(--juhe-surface-soft);
}

.account-priority-input {
  width: 100%;
  overflow: hidden;
  border-radius: 0;
  background: transparent;
  box-shadow: none !important;
}

.account-priority-input :deep(.ant-input-number-input-wrap) {
  border-radius: 0;
}

.account-priority-input :deep(.ant-input-number-input) {
  height: 26px;
  padding: 0 34px 0 7px;
  border-radius: 0;
  background: transparent;
}

.account-priority-confirm {
  position: absolute;
  z-index: 1;
  inset-block: 0;
  inset-inline-end: 0;
  display: inline-flex;
  width: 27px;
  height: auto;
  padding: 0;
  border: 0;
  border-left: 1px solid var(--juhe-border-strong);
  border-radius: 0;
  align-items: center;
  justify-content: center;
  background: var(--juhe-accent-soft);
  color: var(--juhe-accent);
  cursor: pointer;
  font-size: 13px;
  transition: background-color 160ms ease, color 160ms ease;
}

.account-priority-confirm:hover:not(:disabled),
.account-priority-confirm:focus-visible {
  background: var(--juhe-primary);
  color: var(--juhe-fg-invert);
  outline: none;
}

.account-priority-confirm:disabled {
  color: var(--juhe-faint);
  cursor: wait;
}

.account-priority-readonly {
  color: var(--juhe-fg-soft);
}

.account-priority-editor-mobile {
  min-width: 0;
}

.account-priority-editor-mobile .account-priority-trigger {
  min-width: 0;
  padding: 0;
  font-weight: 600;
}
</style>
