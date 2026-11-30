// 用户模式菜单目录与显隐规则（docs/functions/用户菜单功能管理设计.md）。
//
// 本模块只维护「哪些 self 菜单默认隐藏 / 必选」「功能管理抽屉的分组顺序」
// 与「按 menuGroup 聚合时单子项提升」的纯逻辑；标题、说明、图标一律来自
// router/index.ts 的路由 meta 与 menuIcons.ts，不在这里复制菜单定义。

export interface MenuCatalogRouteMeta {
  title?: string
  description?: string
  menuGroup?: string
  menuGroupTitle?: string
  menuVisible?: boolean
}

export interface MenuCatalogRoute {
  path: string
  meta?: MenuCatalogRouteMeta
}

export interface MenuCatalogGroupDefinition {
  key: string
  title: string
  /** self 模式 menuRoutes 的 meta.menuGroup；缺省表示未分组菜单（基础功能）。 */
  menuGroup?: string
  /** 是否允许显示「将合并为一级菜单」提示（基础功能恒不显示）。 */
  mergeHint: boolean
  /** 组级说明行，按顺序渲染。 */
  notes: readonly string[]
}

// 用户模式默认隐藏清单（19 个开关）。未定制过的用户按此渲染侧栏；其余 7 个开关默认显示。
export const DEFAULT_HIDDEN_MENU_PATHS: readonly string[] = [
  '/my-accounts/embedding',
  '/my-accounts/rerank',
  '/my-accounts/video',
  '/my-accounts/audio',
  '/my-accounts/image',
  '/my-media-jobs',
  '/playground/images',
  '/playground/videos',
  '/playground/speech',
  '/playground/embeddings',
  '/playground/rerank',
  '/my-authorizations',
  '/my-authorization-team-usage',
  '/my-authorization-user-usage',
  '/my-teams',
  '/my-model-checks',
  '/my-groups',
  '/my-scheduling-preferences',
  '/my-security-policies'
]

// 必选项：始终显示且开关禁用，永不进入隐藏清单。
export const REQUIRED_MENU_PATHS: readonly string[] = [
  '/my-api-keys',
  '/my-accounts/chat',
  '/my-usage-records'
]

// 绑定关系菜单共用一个开关：功能管理抽屉只显示 key 行，开启时 paths 全部显示，
// 关闭时全部隐藏。分组只服务于策略路由，二者默认关闭（2026-11-30 用户裁决）。
export interface MenuCombinedSwitch {
  key: string
  paths: readonly string[]
  title: string
  description: string
}

export const MENU_COMBINED_SWITCHES: readonly MenuCombinedSwitch[] = [
  {
    key: '/my-groups',
    paths: ['/my-groups', '/my-route-strategies'],
    title: '我的分组与策略路由',
    description: '同时显示「我的分组」和「我的策略路由」；分组用于策略路由绑定。'
  }
]

const COMBINED_SWITCH_BY_PATH = new Map<string, MenuCombinedSwitch>()
const COMBINED_SECONDARY_PATHS = new Set<string>()
for (const combined of MENU_COMBINED_SWITCHES) {
  for (const path of combined.paths) {
    COMBINED_SWITCH_BY_PATH.set(path, combined)
    if (path !== combined.key) COMBINED_SECONDARY_PATHS.add(path)
  }
}

/** 抽屉开关只使用主 path；绑定菜单的副 path 不单独成行。 */
export function isMenuSwitchPath(path: string): boolean {
  return !COMBINED_SECONDARY_PATHS.has(path)
}

export function menuSwitchPaths(routes: readonly MenuCatalogRoute[]): string[] {
  return routes.filter((route) => isMenuSwitchPath(route.path)).map((route) => route.path)
}

/** 侧栏过滤：绑定菜单任一 path 隐藏时，整组都视为隐藏。 */
export function isMenuPathHidden(path: string, hiddenPaths: ReadonlySet<string>): boolean {
  if (hiddenPaths.has(path)) return true
  const combined = COMBINED_SWITCH_BY_PATH.get(path)
  return combined ? combined.paths.some((candidate) => hiddenPaths.has(candidate)) : false
}

/** 把绑定菜单归一为一个主 path；兼容旧数据中只隐藏策略路由/两者的形态。 */
export function normalizeMenuVisibilityHidden(hiddenPaths: readonly string[]): string[] {
  const result: string[] = []
  const seen = new Set<string>()
  for (const path of hiddenPaths) {
    if (seen.has(path)) continue
    seen.add(path)
    result.push(path)
  }
  for (const combined of MENU_COMBINED_SWITCHES) {
    if (!combined.paths.some((path) => seen.has(path))) continue
    for (const path of combined.paths) {
      if (!seen.delete(path)) continue
      const index = result.indexOf(path)
      if (index >= 0) result.splice(index, 1)
    }
    if (!seen.has(combined.key)) {
      seen.add(combined.key)
      result.push(combined.key)
    }
  }
  return result
}

// 抽屉分组顺序固定：AI 账户 → 演练场 → 我的授权 → 基础功能。
export const MENU_CATALOG_GROUP_DEFINITIONS: readonly MenuCatalogGroupDefinition[] = [
  {
    key: 'my-accounts',
    title: 'AI 账户',
    menuGroup: 'my-accounts',
    mergeHint: true,
    notes: [
      '该组仅开启一项时，直接显示为一级菜单。',
      '「对话账户」为必选项，始终保留。'
    ]
  },
  {
    key: 'playground',
    title: '演练场',
    menuGroup: 'playground',
    mergeHint: true,
    notes: [
      '该组仅开启一项时，直接显示为一级菜单。',
      '默认只显示「对话试玩」，其余五项按需开启。'
    ]
  },
  {
    key: 'my-authorization',
    title: '我的授权',
    menuGroup: 'my-authorization',
    mergeHint: true,
    notes: []
  },
  {
    key: 'basic',
    title: '基础功能',
    mergeHint: false,
    notes: []
  }
]

const DEFAULT_HIDDEN_SET = new Set(DEFAULT_HIDDEN_MENU_PATHS)
const REQUIRED_MENU_SET = new Set(REQUIRED_MENU_PATHS)

export function defaultHiddenMenuPaths(): string[] {
  return [...DEFAULT_HIDDEN_MENU_PATHS]
}

export function isMenuRequiredPath(path: string): boolean {
  return REQUIRED_MENU_SET.has(path)
}

/**
 * 统一清洗隐藏清单：只保留非空、以 `/` 开头、非必选的 path，并按首次出现顺序去重。
 * 读取结果与保存载荷共用，保证必选项永不进入隐藏清单；未知/历史 path 原样保留。
 */
export function sanitizeMenuHiddenPayload(paths: readonly unknown[]): string[] {
  const result: string[] = []
  const seen = new Set<string>()
  for (const value of paths) {
    if (typeof value !== 'string') continue
    const path = value.trim()
    if (!path || !path.startsWith('/') || REQUIRED_MENU_SET.has(path) || seen.has(path)) continue
    seen.add(path)
    result.push(path)
  }
  return normalizeMenuVisibilityHidden(result)
}

export interface MenuCatalogItem {
  path: string
  title: string
  description: string
  required: boolean
  hidden: boolean
}

export interface MenuCatalogGroup {
  key: string
  title: string
  menuGroup?: string
  notes: readonly string[]
  items: MenuCatalogItem[]
  /** 真实分组且当前可见子项恰为 1：保存后该组将合并为一级菜单。 */
  showMergeHint: boolean
}

function isRouteVisible(route: MenuCatalogRoute): boolean {
  return route.meta?.menuVisible !== false
}

/**
 * 按固定分组顺序生成抽屉行。同组内先排默认显示项、再排默认隐藏项，
 * 各自保持传入 routes（即 menuRoutes）顺序；标题/说明直接取路由 meta。
 */
export function buildMenuCatalog<T extends MenuCatalogRoute>(
  routes: readonly T[],
  hiddenPaths: readonly string[]
): MenuCatalogGroup[] {
  const hiddenSet = new Set(hiddenPaths)
  const groups: MenuCatalogGroup[] = []
  for (const definition of MENU_CATALOG_GROUP_DEFINITIONS) {
    const matched = routes
      .filter((route) => (
        isRouteVisible(route)
        && isMenuSwitchPath(route.path)
        && (definition.menuGroup ? route.meta?.menuGroup === definition.menuGroup : !route.meta?.menuGroup)
      ))
      .map((route, index) => ({ route, index }))
      .sort((a, b) => {
        const aDefaultHidden = DEFAULT_HIDDEN_SET.has(a.route.path) ? 1 : 0
        const bDefaultHidden = DEFAULT_HIDDEN_SET.has(b.route.path) ? 1 : 0
        return aDefaultHidden - bDefaultHidden || a.index - b.index
      })
      .map(({ route }) => route)
    if (matched.length === 0) continue
    const items = matched.map((route): MenuCatalogItem => {
      const required = isMenuRequiredPath(route.path)
      const combined = COMBINED_SWITCH_BY_PATH.get(route.path)
      return {
        path: route.path,
        title: combined ? combined.title : route.meta?.title ?? '',
        description: combined ? combined.description : route.meta?.description ?? '',
        required,
        hidden: !required && isMenuPathHidden(route.path, hiddenSet)
      }
    })
    groups.push({
      key: definition.key,
      title: definition.title,
      menuGroup: definition.menuGroup,
      notes: definition.notes,
      items,
      showMergeHint: Boolean(definition.menuGroup) && definition.mergeHint && items.filter((item) => !item.hidden).length === 1
    })
  }
  return groups
}

export interface MenuCatalogCounts {
  total: number
  visible: number
}

export function countMenuCatalog(groups: readonly MenuCatalogGroup[]): MenuCatalogCounts {
  let total = 0
  let visible = 0
  for (const group of groups) {
    for (const item of group.items) {
      total += 1
      if (!item.hidden) visible += 1
    }
  }
  return { total, visible }
}

/** 当前隐藏清单在「可见菜单集合」上是否已等于默认清单（未知/历史 path 不参与比较）。 */
export function isDefaultMenuHidden(hiddenPaths: readonly string[], knownPaths: readonly string[]): boolean {
  const hiddenSet = new Set(hiddenPaths)
  const known = new Set(knownPaths)
  const current = new Set<string>()
  for (const path of known) {
    if (isMenuPathHidden(path, hiddenSet)) current.add(path)
  }
  const defaults = new Set(DEFAULT_HIDDEN_MENU_PATHS.filter((path) => known.has(path)))
  if (current.size !== defaults.size) return false
  for (const path of current) {
    if (!defaults.has(path)) return false
  }
  return true
}

export interface MenuRenderItemEntry<T extends MenuCatalogRoute> {
  kind: 'item'
  route: T
}

export interface MenuRenderGroupEntry<T extends MenuCatalogRoute> {
  kind: 'group'
  menuGroup: string
  title: string
  routes: T[]
}

export type MenuRenderEntry<T extends MenuCatalogRoute> = MenuRenderItemEntry<T> | MenuRenderGroupEntry<T>

/**
 * 菜单合并规则（对所有 menuGroup 通用，不写组特例）：
 * - 0 子项：不渲染；
 * - 1 子项：不渲染组外壳，直接把该子项作为一级菜单（沿用子项 title/icon，key 仍为 path）；
 * - ≥2 子项：按现有二级组渲染。
 */
export function promoteMenuGroups<T extends MenuCatalogRoute>(routes: readonly T[]): MenuRenderEntry<T>[] {
  const entries: MenuRenderEntry<T>[] = []
  const groupIndexes = new Map<string, number>()
  for (const route of routes) {
    const menuGroup = route.meta?.menuGroup
    if (!menuGroup) {
      entries.push({ kind: 'item', route })
      continue
    }
    const existingIndex = groupIndexes.get(menuGroup)
    if (existingIndex === undefined) {
      groupIndexes.set(menuGroup, entries.length)
      entries.push({
        kind: 'group',
        menuGroup,
        title: route.meta?.menuGroupTitle ?? route.meta?.title ?? menuGroup,
        routes: [route]
      })
      continue
    }
    const entry = entries[existingIndex]
    if (entry.kind === 'group') entry.routes.push(route)
  }
  return entries.flatMap((entry) => (
    entry.kind === 'group' && entry.routes.length === 1
      ? [{ kind: 'item' as const, route: entry.routes[0] }]
      : [entry]
  ))
}
