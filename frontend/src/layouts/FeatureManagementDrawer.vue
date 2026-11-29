<template>
  <a-drawer
    :open="open"
    placement="right"
    :width="drawerWidthCss"
    :content-wrapper-style="{ width: drawerWidthCss }"
    :mask="false"
    :mask-closable="false"
    root-class-name="feature-management-drawer"
    :body-style="{ padding: '0' }"
    @update:open="emit('update:open', $event)"
    @after-open-change="handleAfterOpenChange"
  >
    <template #title>
      <h2 class="fm-title">功能管理</h2>
    </template>
    <template #extra>
      <div class="fm-header-meta">
        <span class="fm-header-count">
          已显示 {{ displayVisible }} / {{ counts.total }} 项
          <span v-if="saving" class="fm-saving-text">· 保存中…</span>
        </span>
        <a-popconfirm
          title="恢复默认菜单显示？"
          placement="bottomRight"
          :description="`将回到默认的 ${defaultVisibleCount} 个可见项，当前自定义将被覆盖。`"
          ok-text="恢复"
          cancel-text="取消"
          :disabled="resetDisabled"
          @confirm="handleReset"
        >
          <a-button type="text" size="small" class="fm-reset-button" :disabled="resetDisabled">恢复默认</a-button>
        </a-popconfirm>
      </div>
    </template>
    <div class="fm-body">
      <div class="fm-scroll">
        <p class="fm-intro">选择左侧菜单需要显示的功能，调整后立即生效。</p>
        <div v-if="loading" class="fm-loading" role="status">
          <a-spin size="small" />
          <span>正在读取菜单设置</span>
        </div>
        <template v-else>
          <div v-if="readFailed && !conflictRefreshFailed" class="fm-notice fm-notice-warn">
            <div class="fm-notice-head">
              <span class="fm-notice-title">菜单偏好读取失败，当前使用默认显示。</span>
              <a-button type="link" size="small" :loading="retrying" :disabled="saving" @click="handleRetrySync">重试</a-button>
            </div>
            <p class="fm-notice-line">此时保存可能覆盖其他设备上的设置。</p>
          </div>
          <div v-if="conflictRefreshFailed" class="fm-notice fm-notice-danger">
            <div class="fm-notice-head">
              <span class="fm-notice-title">菜单设置同步失败，暂时无法修改。</span>
              <a-button type="link" size="small" :loading="retrying" :disabled="saving" @click="handleRetrySync">重试</a-button>
            </div>
          </div>
          <a-empty v-if="groups.length === 0" description="当前没有可配置的用户菜单。" />
          <section
            v-for="group in groups"
            :key="group.key"
            class="fm-group"
            :aria-labelledby="`fm-group-${group.key}`"
          >
            <div class="fm-group-head">
              <h3 :id="`fm-group-${group.key}`" class="fm-group-title">{{ group.title }}</h3>
              <a-tooltip
                v-if="group.notes.length"
                placement="topLeft"
                :trigger="['hover', 'focus', 'click']"
                :overlay-style="{ maxWidth: '300px' }"
              >
                <template #title>
                  <div
                    v-for="(note, index) in group.notes"
                    :key="`${group.key}-note-${index}`"
                    :style="{ marginTop: index ? '4px' : undefined }"
                  >
                    {{ note }}
                  </div>
                </template>
                <button
                  type="button"
                  class="fm-group-info"
                  :aria-label="`查看${group.title}分组说明`"
                >
                  <QuestionCircleOutlined />
                </button>
              </a-tooltip>
              <span v-if="group.showMergeHint" class="fm-merge-hint">将合并为一级菜单</span>
            </div>
            <ul class="fm-list">
              <li
                v-for="item in group.items"
                :key="item.path"
                class="fm-row"
                :class="{ 'fm-row-static': item.required || !canToggle }"
                @click="toggleRow(item)"
              >
                <span v-if="iconFor(item.path)" class="fm-row-icon" aria-hidden="true">
                  <component :is="iconFor(item.path)" />
                </span>
                <span class="fm-row-copy">
                  <span class="fm-row-title">
                    {{ item.title }}
                    <span v-if="item.required" class="fm-required-tag">必选</span>
                  </span>
                  <span class="fm-row-desc" :title="item.description">{{ item.description }}</span>
                </span>
                <span class="fm-switch">
                  <a-switch
                    :checked="!item.hidden"
                    :loading="pendingPath === item.path"
                    :disabled="item.required || !canToggle"
                    :aria-label="switchLabel(item)"
                    @click.stop
                    @change="handleSwitchChange(item, $event)"
                  />
                </span>
              </li>
            </ul>
          </section>
        </template>
      </div>
      <p class="fm-footer">菜单只影响左侧导航，隐藏的功能仍可通过页面链接访问。</p>
      <p class="fm-sr" role="status" aria-live="polite">{{ statusText }}</p>
    </div>
  </a-drawer>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'

import { useMenuVisibility } from '@/composables/useMenuVisibility'
import {
  DEFAULT_HIDDEN_MENU_PATHS,
  buildMenuCatalog,
  countMenuCatalog,
  isDefaultMenuHidden,
  menuSwitchPaths,
  type MenuCatalogItem,
  type MenuCatalogRoute
} from '@/layouts/menuCatalog'
import { menuIconFor } from '@/layouts/menuIcons'

const props = defineProps<{
  open: boolean
  /** 当前用户可访问的 self 模式菜单路由（由布局层按角色/能力位/menuVisible 过滤后传入）。 */
  routes: readonly MenuCatalogRoute[]
}>()

const emit = defineEmits<{
  (event: 'update:open', value: boolean): void
  (event: 'closed'): void
}>()

const {
  hidden,
  loading,
  loaded,
  saving,
  pendingPath,
  readFailed,
  conflictRefreshFailed,
  statusText,
  refreshPreference,
  setVisible,
  resetDefaults,
  retrySync
} = useMenuVisibility()

const retrying = ref(false)
const canToggle = computed(() => !saving.value && !loading.value && !conflictRefreshFailed.value)
const knownPaths = computed(() => menuSwitchPaths(props.routes))
const groups = computed(() => buildMenuCatalog(props.routes, hidden.value))
const counts = computed(() => countMenuCatalog(groups.value))
// 首次读取期间总数已知、可见数未知，展示「—」避免把内置默认值误当成服务端结果。
const displayVisible = computed(() => (loading.value && !loaded.value ? '—' : String(counts.value.visible)))
const defaultVisibleCount = computed(() => counts.value.total - DEFAULT_HIDDEN_MENU_PATHS.filter((path) => knownPaths.value.includes(path)).length)
const resetDisabled = computed(() => (
  !canToggle.value || isDefaultMenuHidden(hidden.value, knownPaths.value)
))

// 桌面 420px，窄屏（≤640px）全宽；与抽屉内部的表单断点（样式规范 §9）一致。
const isNarrow = ref(false)
// 同时写入 width prop 与 contentWrapperStyle：mask=false 时 AntD 在离场动画
// 会把 width prop 派生的行内宽度清空，抽屉宽度回退为内容宽度并在关闭瞬间左弹；
// contentWrapperStyle 在离场阶段仍保留，保证始终按 420px / 100vw 滑出。
const drawerWidthCss = computed(() => (isNarrow.value ? '100vw' : '420px'))
let narrowQuery: MediaQueryList | undefined

function syncDrawerWidth(event?: MediaQueryListEvent): void {
  isNarrow.value = event ? event.matches : Boolean(narrowQuery?.matches)
}

watch(() => props.open, (open) => {
  if (open) refreshPreference()
})

onMounted(() => {
  narrowQuery = window.matchMedia('(max-width: 640px)')
  syncDrawerWidth()
  narrowQuery.addEventListener('change', syncDrawerWidth)
})

onBeforeUnmount(() => {
  narrowQuery?.removeEventListener('change', syncDrawerWidth)
})

function iconFor(path: string) {
  return menuIconFor(path)
}

function switchLabel(item: MenuCatalogItem): string {
  if (item.required) return `${item.title}（必选，始终显示）`
  return `${item.title}：${item.hidden ? '已隐藏，点击显示' : '已显示，点击隐藏'}`
}

function toggleRow(item: MenuCatalogItem): void {
  if (item.required || !canToggle.value) return
  setVisible(item.path, item.hidden)
}

function handleSwitchChange(item: MenuCatalogItem, checked: boolean | string | number): void {
  if (item.required) return
  setVisible(item.path, Boolean(checked))
}

function handleReset(): void {
  resetDefaults(knownPaths.value)
}

async function handleRetrySync(): Promise<void> {
  if (retrying.value) return
  retrying.value = true
  try {
    await retrySync()
  } finally {
    retrying.value = false
  }
}

function handleAfterOpenChange(open: boolean): void {
  if (!open) emit('closed')
}
</script>

<style scoped>
.fm-body {
  display: flex;
  flex: 1 1 auto;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.fm-scroll {
  flex: 1 1 auto;
  min-height: 0;
  padding: 18px 20px 16px;
  overflow-y: auto;
}

.fm-title {
  margin: 0;
  color: var(--juhe-fg);
  font-family: var(--juhe-font-display);
  font-size: 16px;
  font-weight: 650;
  line-height: 1.4;
}

.fm-intro {
  margin: 0 0 14px;
  color: var(--juhe-muted);
  font-size: 13px;
  line-height: 1.6;
}

.fm-loading {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 48px 0;
  color: var(--juhe-muted);
  font-size: 13px;
}

.fm-notice {
  margin-bottom: 14px;
  padding: 10px 12px;
  border-radius: 8px;
  font-size: 12px;
  line-height: 1.5;
}

.fm-notice-warn {
  color: var(--juhe-fg-soft);
  background: var(--juhe-warn-soft);
  border: 1px solid var(--juhe-warn-line);
}

.fm-notice-warn .fm-notice-title {
  color: var(--juhe-fg);
}

.fm-notice-danger {
  color: var(--juhe-danger);
  background: var(--juhe-danger-soft);
  border: 1px solid var(--juhe-danger-line);
}

.fm-notice-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.fm-notice-title {
  margin: 0;
  font-weight: 600;
}

.fm-notice-line {
  margin: 2px 0 0;
}

.fm-header-meta {
  display: flex;
  align-items: center;
  gap: 6px;
}

.fm-header-count {
  color: var(--juhe-fg-soft);
  font-size: 12px;
  line-height: 20px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.fm-reset-button {
  padding: 0 4px;
  font-size: 12px;
}

.fm-reset-button:not(:disabled) {
  color: var(--juhe-accent);
}

.fm-reset-button:disabled {
  color: var(--juhe-faint);
}

.fm-group {
  margin-top: 16px;
}

.fm-group-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.fm-group-title {
  margin: 0;
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
  line-height: 22px;
}

.fm-merge-hint {
  padding: 1px 8px;
  color: var(--juhe-accent);
  background: var(--juhe-accent-soft);
  border: 1px solid var(--juhe-border);
  border-radius: 999px;
  font-size: 11px;
  line-height: 18px;
  white-space: nowrap;
}

.fm-group-info {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--juhe-muted);
  font-size: 14px;
  line-height: 1;
  cursor: help;
}

.fm-group-info:hover,
.fm-group-info:focus-visible {
  color: var(--juhe-accent);
}

.fm-group-info:focus-visible {
  outline: 2px solid var(--juhe-accent);
  outline-offset: 2px;
}

.fm-list {
  margin: 8px 0 0;
  padding: 0;
  list-style: none;
  border-top: 1px solid var(--juhe-border);
}

.fm-row {
  display: flex;
  align-items: center;
  gap: 10px;
  min-height: 56px;
  padding: 6px 4px;
  border-bottom: 1px solid var(--juhe-border);
  cursor: pointer;
  transition: background 0.15s ease;
}

.fm-row:hover {
  background: var(--juhe-surface-soft);
}

.fm-row-static {
  cursor: default;
}

.fm-row-static:hover {
  background: transparent;
}

.fm-row-icon {
  flex: 0 0 16px;
  width: 16px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--juhe-muted);
  font-size: 16px;
  line-height: 1;
}

.fm-row-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.fm-row-title {
  overflow: hidden;
  color: var(--juhe-fg);
  font-size: 14px;
  line-height: 20px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.fm-row-desc {
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 18px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.fm-required-tag {
  margin-left: 6px;
  padding: 0 6px;
  color: var(--juhe-accent);
  background: var(--juhe-accent-soft);
  border-radius: 999px;
  font-size: 10px;
  line-height: 16px;
}

.fm-switch {
  flex: 0 0 44px;
  width: 44px;
  height: 44px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.fm-footer {
  flex: 0 0 auto;
  margin: 0;
  padding: 12px 20px calc(12px + env(safe-area-inset-bottom, 0px));
  color: var(--juhe-muted);
  background: var(--juhe-surface-soft);
  border-top: 1px solid var(--juhe-border);
  font-size: 12px;
  line-height: 1.5;
}

.fm-sr {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}

:global(.feature-management-drawer .ant-drawer-body) {
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

@media (max-width: 640px) {
  .fm-scroll {
    padding: 14px 16px 12px;
  }

  .fm-footer {
    padding: 10px 16px calc(10px + env(safe-area-inset-bottom, 0px));
  }
}

/* 窄屏计数区已占满标题右侧，最宽计数（26 / 26 项）+ 保存文案会把四字标题
   挤成两行；≤380px 隐藏文案，保存反馈由行开关 loading 与控件禁用承担。 */
@media (max-width: 380px) {
  .fm-saving-text {
    display: none;
  }
}

</style>
