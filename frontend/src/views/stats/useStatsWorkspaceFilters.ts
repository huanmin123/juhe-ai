import { onScopeDispose } from 'vue'
import { useRoute, useRouter, type HistoryState, type RouteLocationRaw } from 'vue-router'

import { authState } from '@/composables/useAuth'
import { parseDateKey } from '@/shared/dateRange'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import { allSystemAccountsValue } from '@/utils/systemAccountFilter'

interface StatsWorkspaceFilters {
  startDate: string
  endDate: string
  systemAccountId: string
  systemAccount?: PrincipalSelection
}

export type StatsOverviewRangeMode = 'auto' | 'today' | 'recent7d' | 'recent1m' | 'custom'

/**
 * 工作区可传递的筛选快照。日期可缺省：统计与监控主视图（用量分析 /
 * 请求性能 / 账户健康）之间只传递系统账户筛选，各视图独立保留自己的
 * 日期范围；只有同一视图内部切换（用量分析「总览 / 按账户看」）才携带日期。
 */
export interface StatsWorkspaceSelection {
  startDate?: string
  endDate?: string
  overviewRangeMode?: StatsOverviewRangeMode
  systemAccountId: string
  systemAccount?: PrincipalSelection
}

export interface StatsWorkspaceLinkOptions {
  /** 是否把当前视图的业务日期传给目标页面；默认 false。 */
  carryRange?: boolean
}

const filterReaders = new Map<string, () => StatsWorkspaceFilters | undefined>()
const workspaceStateKeys = [
  'statsWorkspaceUser',
  'statsWorkspaceScope',
  'statsStartDate',
  'statsEndDate',
  'statsOverviewRangeMode',
  'statsSystemAccountId',
  'statsSystemAccountName'
] as const

function isOverviewRangeMode(value: unknown): value is StatsOverviewRangeMode {
  return value === 'auto' || value === 'today' || value === 'recent7d' || value === 'recent1m' || value === 'custom'
}

export function useStatsWorkspaceFilters() {
  const route = useRoute()
  const router = useRouter()
  const pagePath = route.path

  function incoming(): StatsWorkspaceSelection | undefined {
    const state = router.options.history.state
    const userId = authState.currentUser.value?.id
    if (!userId || state.statsWorkspaceUser !== userId || state.statsWorkspaceScope !== route.meta.viewScope) return
    const { statsStartDate: rawStartDate, statsEndDate: rawEndDate, statsSystemAccountId, statsSystemAccountName } = state
    let range: Pick<StatsWorkspaceSelection, 'startDate' | 'endDate' | 'overviewRangeMode'> | undefined
    if (rawStartDate != null || rawEndDate != null) {
      if (typeof rawStartDate === 'string' && typeof rawEndDate === 'string'
        && parseDateKey(rawStartDate) && parseDateKey(rawEndDate) && rawStartDate <= rawEndDate) {
        const mode = state.statsOverviewRangeMode
        range = {
          startDate: rawStartDate,
          endDate: rawEndDate,
          ...(isOverviewRangeMode(mode) ? { overviewRangeMode: mode } : {})
        }
      }
      // 日期非法时只丢弃日期部分，同一条目中有效的用户筛选仍可传递。
    }
    const hasSystemAccount = typeof statsSystemAccountId === 'string'
    if (!range && !(route.meta.viewScope === 'admin' && hasSystemAccount)) return
    const systemAccountId = route.meta.viewScope === 'admin' && hasSystemAccount
      ? statsSystemAccountId
      : allSystemAccountsValue
    const systemAccount = systemAccountId !== allSystemAccountsValue && typeof statsSystemAccountName === 'string'
      ? { id: systemAccountId, name: statsSystemAccountName, kind: 'system_account' as const }
      : undefined
    return { ...range, systemAccountId, systemAccount }
  }

  function writeHistoryState(filters?: StatsWorkspaceFilters, overviewRangeMode?: StatsOverviewRangeMode): void {
    const history = router.options.history
    if (route.path !== pagePath || history.location !== route.fullPath) return
    const state = { ...history.state }
    // Web history 的 replace 会合并旧 state，必须显式覆盖才能清除旧值。
    for (const key of workspaceStateKeys) state[key] = null
    if (filters) {
      const userId = authState.currentUser.value?.id
      if (!userId) return
      Object.assign(state, {
        statsWorkspaceUser: userId,
        statsWorkspaceScope: route.meta.viewScope,
        statsStartDate: filters.startDate,
        statsEndDate: filters.endDate,
        statsOverviewRangeMode: overviewRangeMode ?? null,
        statsSystemAccountId: filters.systemAccountId,
        statsSystemAccountName: filters.systemAccount?.name ?? null
      })
    }
    history.replace(history.location, state)
  }

  function persist(overviewRangeMode?: StatsOverviewRangeMode): void {
    const filters = filterReaders.get(pagePath)?.()
    if (!filters) {
      clear()
      return
    }
    writeHistoryState(filters, overviewRangeMode)
  }

  function clear(): void {
    writeHistoryState()
  }

  function link(path: string, options: StatsWorkspaceLinkOptions = {}): RouteLocationRaw {
    const saved = incoming()
    const reader = filterReaders.get(route.path)?.()
    const filters = reader ?? saved
    const userId = authState.currentUser.value?.id
    if (!filters || !userId || router.resolve(path).meta.viewScope !== route.meta.viewScope) return path
    const state: HistoryState = {
      statsWorkspaceUser: userId,
      statsWorkspaceScope: route.meta.viewScope,
      // 主视图切换不继承日期；显式写 null，避免目标 history entry 合并出旧值。
      statsStartDate: null,
      statsEndDate: null,
      statsOverviewRangeMode: null,
      statsSystemAccountId: filters.systemAccountId,
      statsSystemAccountName: filters.systemAccount?.name ?? null
    }
    if (options.carryRange) {
      const range = reader ?? (saved?.startDate && saved.endDate ? saved : undefined)
      if (range?.startDate && range.endDate) {
        state.statsStartDate = range.startDate
        state.statsEndDate = range.endDate
        state.statsOverviewRangeMode = saved?.startDate === range.startDate && saved.endDate === range.endDate
          ? saved.overviewRangeMode ?? null
          : null
      }
    }
    return { path, state }
  }

  function register(read: () => StatsWorkspaceFilters) {
    const owner = authState.currentUser.value?.id
    const readCurrent = () => authState.currentUser.value?.id === owner ? read() : undefined
    filterReaders.set(pagePath, readCurrent)
    onScopeDispose(() => {
      if (filterReaders.get(pagePath) === readCurrent) filterReaders.delete(pagePath)
    })
  }

  return { incoming, link, persist, clear, register }
}

export function useStatsWorkspaceLink() {
  return useStatsWorkspaceFilters().link
}
