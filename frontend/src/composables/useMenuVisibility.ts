import axios from 'axios'
import { computed, ref } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import {
  DEFAULT_HIDDEN_MENU_PATHS,
  defaultHiddenMenuPaths,
  isMenuRequiredPath,
  sanitizeMenuHiddenPayload
} from '@/layouts/menuCatalog'
import { extractApiErrorMessage } from '@/shared/apiError'
import type { CurrentUserSummary, MenuVisibilitySummary } from '@/types/domain'

// 用户模式菜单显隐偏好（docs/functions/用户菜单功能管理设计.md §7/§9）。
//
// 模块级单例 composable（不引入 Pinia）：布局层按当前用户触发一次读取，
// 侧栏立即按隐藏清单渲染；抽屉直接复用同一状态。写入为乐观更新 + 单次 PUT，
// 失败回滚；409 以服务端状态为准重新拉取。

const hidden = ref<string[]>(defaultHiddenMenuPaths())
const customized = ref(false)
const updatedAt = ref<string | null>(null)
const loading = ref(false)
const loaded = ref(false)
const saving = ref(false)
const pendingPath = ref<string | null>(null)
const readFailed = ref(false)
const conflictRefreshFailed = ref(false)
const statusText = ref('')

const hiddenSet = computed(() => new Set(hidden.value))

let activeUserId = ''
let requestGeneration = 0

function resetLocalState(): void {
  hidden.value = defaultHiddenMenuPaths()
  customized.value = false
  updatedAt.value = null
  loading.value = false
  loaded.value = false
  saving.value = false
  pendingPath.value = null
  readFailed.value = false
  conflictRefreshFailed.value = false
  statusText.value = ''
}

function applyServerState(result: MenuVisibilitySummary): void {
  customized.value = result.customized === true
  updatedAt.value = typeof result.updatedAt === 'string' && result.updatedAt ? result.updatedAt : null
  // 未定制（无该行）时服务端返回 hidden:[]，必须回退内置默认清单而不是显示全部菜单。
  hidden.value = customized.value
    ? sanitizeMenuHiddenPayload(Array.isArray(result.hidden) ? result.hidden : [])
    : defaultHiddenMenuPaths()
}

function isCasConflict(error: unknown): boolean {
  return axios.isAxiosError(error) && error.response?.status === 409
}

/**
 * 拉取当前用户偏好。读取失败时（含旧版后端 404）回退内置默认清单，
 * fallbackToDefaults=false 用于 409 冲突后的刷新：失败时保留本地状态，
 * 由冲突提示与「重试」接管。silent=true 用于抽屉打开时的后台刷新：已有
 * 成功结果时不切换 loading，避免闪屏。
 */
async function fetchPreference(fallbackToDefaults: boolean, silent = false): Promise<boolean> {
  if (!activeUserId) return false
  const userId = activeUserId
  const generation = ++requestGeneration
  const showLoading = !silent || !loaded.value
  if (showLoading) loading.value = true
  try {
    const result = await api.auth.menuVisibility()
    if (generation !== requestGeneration || userId !== activeUserId) return false
    applyServerState(result)
    readFailed.value = false
    conflictRefreshFailed.value = false
    loaded.value = true
    return true
  } catch (error) {
    if (generation !== requestGeneration || userId !== activeUserId) return false
    console.error(error)
    if (fallbackToDefaults) {
      hidden.value = defaultHiddenMenuPaths()
      customized.value = false
      updatedAt.value = null
      readFailed.value = true
      statusText.value = '菜单偏好读取失败，当前使用默认显示'
    }
    loaded.value = true
    return false
  } finally {
    if (showLoading && generation === requestGeneration && userId === activeUserId) {
      loading.value = false
    }
  }
}

async function commitHidden(nextHidden: string[], pending?: string): Promise<void> {
  if (!activeUserId || saving.value || loading.value || conflictRefreshFailed.value) return
  const userId = activeUserId
  const previousHidden = [...hidden.value]
  const payload = sanitizeMenuHiddenPayload(nextHidden)
  // 让在途的静默 GET 失效：否则它晚到时会用旧服务端状态覆盖本次乐观更新。
  requestGeneration += 1
  pendingPath.value = pending ?? null
  // 乐观更新：侧栏与抽屉立即生效；失败时回滚到保存前状态。
  hidden.value = [...payload]
  saving.value = true
  try {
    const result = await api.auth.updateMenuVisibility({
      hidden: payload,
      ...(customized.value && updatedAt.value ? { expectedUpdatedAt: updatedAt.value } : {})
    })
    if (userId !== activeUserId) return
    applyServerState(result)
    readFailed.value = false
    conflictRefreshFailed.value = false
    statusText.value = '菜单设置已保存'
  } catch (error) {
    if (userId !== activeUserId) return
    hidden.value = previousHidden
    if (isCasConflict(error)) {
      // 多标签页/多设备并发：以服务端状态为准，避免静默覆盖。
      const refreshed = await fetchPreference(false)
      if (userId !== activeUserId) return
      if (refreshed) {
        statusText.value = '菜单设置已在其他页面更新，已刷新'
        message.warning('菜单设置已在其他页面更新，已刷新')
      } else {
        conflictRefreshFailed.value = true
        statusText.value = '菜单设置同步失败，暂时无法修改'
        message.error('菜单设置已在其他页面更新，刷新失败，请重试')
      }
    } else {
      console.error(error)
      statusText.value = '保存失败，已回滚'
      message.error(extractApiErrorMessage(error, '保存菜单设置失败'))
    }
  } finally {
    if (userId === activeUserId) {
      saving.value = false
      pendingPath.value = null
    }
  }
}

/** 用户切换（登录/注销/切号）时重置并按需读取；同一用户重复调用为 no-op。 */
function syncForUser(user?: CurrentUserSummary): void {
  const userId = user?.id || user?.username || ''
  if (userId === activeUserId) return
  activeUserId = userId
  requestGeneration += 1
  resetLocalState()
  if (userId) void fetchPreference(true)
}

/** 抽屉打开时兜底触发首次读取（比如首次 GET 早于用户信息就绪）。 */
function ensureLoaded(): void {
  if (!activeUserId || loaded.value || loading.value) return
  void fetchPreference(true)
}

/**
 * 抽屉每次打开的后台同步：首次打开走 ensureLoaded 的加载态，已有结果时
 * 静默重取，让其他设备上刚修改的偏好在当前抽屉与侧栏生效。
 */
function refreshPreference(): void {
  if (!activeUserId || saving.value || conflictRefreshFailed.value) return
  if (!loaded.value) {
    ensureLoaded()
    return
  }
  if (loading.value) return
  void fetchPreference(false, true)
}

function canModify(): boolean {
  return Boolean(activeUserId) && !loading.value && !saving.value && !conflictRefreshFailed.value
}

function setVisible(path: string, visible: boolean): void {
  if (!canModify() || isMenuRequiredPath(path)) return
  const next = new Set(hidden.value)
  if (visible) next.delete(path)
  else next.add(path)
  void commitHidden([...next], path)
}

/**
 * 恢复默认：写入内置默认隐藏清单。已知菜单之外的未知/历史 path 继续保留
 * （与保存时保留未知 path 的规则一致），避免误清历史偏好。
 */
function resetDefaults(knownPaths: readonly string[]): void {
  if (!canModify()) return
  const known = new Set(knownPaths)
  const next: string[] = hidden.value.filter(
    (path) => !known.has(path) && !isMenuRequiredPath(path)
  )
  for (const path of DEFAULT_HIDDEN_MENU_PATHS) {
    if (!next.includes(path)) next.push(path)
  }
  void commitHidden(next)
}

/** 409 刷新失败后的「重试」：重新读取服务端状态，成功后解除控件禁用。 */
async function retrySync(): Promise<void> {
  if (!activeUserId || loading.value || saving.value) return
  const refreshed = await fetchPreference(false)
  if (refreshed) {
    conflictRefreshFailed.value = false
    statusText.value = '菜单设置已刷新'
    return
  }
  message.error('读取菜单设置失败，请稍后重试')
}

export function useMenuVisibility() {
  return {
    hidden,
    hiddenSet,
    loading,
    loaded,
    saving,
    pendingPath,
    readFailed,
    conflictRefreshFailed,
    statusText,
    syncForUser,
    refreshPreference,
    setVisible,
    resetDefaults,
    retrySync
  }
}
