import { onActivated, onUnmounted } from 'vue'

const DEFAULT_REFRESH_MAX_AGE_MS = 60_000

// 统计工作区可能有多个页面同时被 KeepAlive 缓存；离开工作区时必须清理
// 所有缓存页的临时状态，而不只是当前激活页。各页在 setup 时注册清理函数，
// AppLayout 在路由从统计工作区切出时统一触发。
const leaveWorkspaceHandlers = new Set<() => void>()

export function runStatsWorkspaceLeaveHandlers(): void {
  for (const handler of [...leaveWorkspaceHandlers]) {
    try {
      handler()
    } catch (error) {
      console.error(error)
    }
  }
}

/**
 * 统计工作区页面保活生命周期：
 * - 首次激活（紧随 onMounted）不额外加载，由各页首次挂载逻辑负责；
 * - 之后每次从其他统计视图切回，若距上次成功加载超过 60s，静默刷新一次；
 * - 离开整个统计工作区（`meta.statsWorkspace` 消失）时清理页内临时状态，
 *   切换统计视图不清理，保留日期、分页、筛选和滚动现场。
 *
 * 清理由 AppLayout 的工作区级路由监听统一触发，避免组件失活后
 * `onBeforeRouteLeave` 守卫被 vue-router 移除而漏掉已缓存的其他页面。
 */
export function useStatsPageLifecycle(options: {
  refresh: () => unknown | Promise<unknown>
  onLeaveWorkspace?: () => void
  refreshMaxAgeMs?: number
  canRefresh?: () => boolean
}) {
  const refreshMaxAgeMs = options.refreshMaxAgeMs ?? DEFAULT_REFRESH_MAX_AGE_MS
  let lastLoadedAt = 0
  let activationCount = 0
  let refreshInFlight = false

  function markLoaded(): void {
    lastLoadedAt = Date.now()
  }

  onActivated(() => {
    activationCount += 1
    if (activationCount === 1) return
    if (options.canRefresh && !options.canRefresh()) return
    if (lastLoadedAt > 0 && Date.now() - lastLoadedAt < refreshMaxAgeMs) return
    if (refreshInFlight) return
    refreshInFlight = true
    void Promise.resolve(options.refresh())
      .catch((error) => {
        console.error(error)
      })
      .finally(() => {
        refreshInFlight = false
      })
  })

  if (options.onLeaveWorkspace) {
    const handler = options.onLeaveWorkspace
    leaveWorkspaceHandlers.add(handler)
    onUnmounted(() => {
      leaveWorkspaceHandlers.delete(handler)
    })
  }

  return { markLoaded }
}
