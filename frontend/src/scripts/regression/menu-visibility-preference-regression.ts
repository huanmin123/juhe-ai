import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import {
  DEFAULT_HIDDEN_MENU_PATHS,
  MENU_CATALOG_GROUP_DEFINITIONS,
  REQUIRED_MENU_PATHS,
  buildMenuCatalog,
  countMenuCatalog,
  isDefaultMenuHidden,
  isMenuPathHidden,
  isMenuRequiredPath,
  menuSwitchPaths,
  promoteMenuGroups,
  sanitizeMenuHiddenPayload
} from '../../layouts/menuCatalog'
import type { MenuCatalogRoute, MenuRenderGroupEntry } from '../../layouts/menuCatalog'

// 用户菜单功能管理（docs/functions/用户菜单功能管理设计.md）回归：
// 1) 默认隐藏开关（19）/必选项（3）/总可配置开关（26）/默认可见（7）；
// 2) 抽屉分组顺序与组内「默认显示在前、默认隐藏在后」排序；
// 3) menuGroup 单子项提升为一级菜单、0 子项不渲染、≥2 项保留二级组；
// 4) 保存载荷清洗（必选永不提交、未知/历史 path 保留、去重）；
// 5) 分组与策略路由绑定为一个开关，默认关闭；
// 6) 源码接线：AppLayout 过滤与合并、AppHeader 入口、抽屉 wiring、composable CAS/回滚、
//    Go 路由注册 GET/PUT /__aisys__/api/auth/menu-visibility。

const DEFAULT_VISIBLE_PATHS = [
  '/my-stats',
  '/my-api-keys',
  '/my-models',
  '/my-operation-logs',
  '/my-accounts/chat',
  '/my-usage-records',
  '/playground/chat'
] as const

// 与 router/index.ts 的 self 菜单顺序一致（menuVisible=false 的历史 stats 子路由不参与）。
const fixtureRoutes: MenuCatalogRoute[] = [
  { path: '/my-stats', meta: { title: '统计与监控', description: '查看用量、请求性能和账户健康。' } },
  { path: '/my-accounts/chat', meta: { title: '对话账户', description: '创建和维护自己的对话 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-accounts/embedding', meta: { title: '向量账户', description: '创建和维护自己的向量 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-accounts/rerank', meta: { title: '重排账户', description: '创建和维护自己的重排 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-accounts/video', meta: { title: '视频账户', description: '创建和维护自己的视频生成 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-accounts/audio', meta: { title: '音频账户', description: '创建和维护自己的音频生成 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-accounts/image', meta: { title: '图像账户', description: '创建和维护自己的图像生成 AI 账户。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-media-jobs', meta: { title: '任务中心', description: '查看自己名下的异步媒体任务。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-groups', meta: { title: '我的分组', description: '维护自己的账户分组。' } },
  { path: '/my-api-keys', meta: { title: '我的 API Key', description: '管理自己的 API Key。' } },
  { path: '/my-route-strategies', meta: { title: '我的策略路由', description: '维护自己的策略路由。' } },
  { path: '/my-scheduling-preferences', meta: { title: '我的调度偏好', description: '维护自己的对话域调度偏好。' } },
  { path: '/my-security-policies', meta: { title: '我的安全策略', description: '维护自己的出站内容脱敏策略。' } },
  { path: '/my-model-checks', meta: { title: '模型检测', description: '对我的 AI 账户发起目标模型可信度检测。' } },
  { path: '/my-models', meta: { title: '模型广场', description: '跨供应商浏览平台目录中的可用模型。' } },
  { path: '/my-authorizations', meta: { title: '授权中心', description: '查看收到的授权并领取。', menuGroup: 'my-authorization', menuGroupTitle: '我的授权' } },
  { path: '/my-authorization-team-usage', meta: { title: '团队消耗明细', description: '按被授权团队查看消耗。', menuGroup: 'my-authorization', menuGroupTitle: '我的授权' } },
  { path: '/my-authorization-user-usage', meta: { title: '用户消耗明细', description: '按被授权用户查看消耗。', menuGroup: 'my-authorization', menuGroupTitle: '我的授权' } },
  { path: '/my-teams', meta: { title: '我的团队', description: '查看自己加入的团队。', menuGroup: 'my-authorization', menuGroupTitle: '我的授权' } },
  { path: '/my-usage-records', meta: { title: '我的使用记录', description: '查看自己的网关请求。', menuGroup: 'my-accounts', menuGroupTitle: 'AI 账户' } },
  { path: '/my-operation-logs', meta: { title: '我的操作日志', description: '查看自己发起的业务变更记录。' } },
  { path: '/playground/chat', meta: { title: '对话试玩', description: '一次性流式对话试玩。', menuGroup: 'playground', menuGroupTitle: '演练场' } },
  { path: '/playground/images', meta: { title: '图片生成', description: '创建异步图像生成任务。', menuGroup: 'playground', menuGroupTitle: '演练场' } },
  { path: '/playground/videos', meta: { title: '视频生成', description: '创建异步视频生成任务。', menuGroup: 'playground', menuGroupTitle: '演练场' } },
  { path: '/playground/speech', meta: { title: '语音合成', description: '把文本合成为语音。', menuGroup: 'playground', menuGroupTitle: '演练场' } },
  { path: '/playground/embeddings', meta: { title: '向量生成', description: '把多行文本向量化。', menuGroup: 'playground', menuGroupTitle: '演练场' } },
  { path: '/playground/rerank', meta: { title: '重排测试', description: '按查询语句对文档重排。', menuGroup: 'playground', menuGroupTitle: '演练场' } }
]

const defaultHiddenSet = new Set(DEFAULT_HIDDEN_MENU_PATHS)
const fixturePathSet = new Set(fixtureRoutes.map((route) => route.path))
const switchPaths = menuSwitchPaths(fixtureRoutes)

// —— 1) 默认清单 / 必选项 / 总数 ——
assert.equal(DEFAULT_HIDDEN_MENU_PATHS.length, 19, '默认隐藏清单必须为 19 项')
assert.equal(fixtureRoutes.length, 27, '用户模式 self 路由必须为 27 条（fixture 与 router 同步维护）')
assert.equal(switchPaths.length, 26, '分组与策略路由合并后必须为 26 个可配置开关')
assert.deepEqual(
  REQUIRED_MENU_PATHS,
  ['/my-api-keys', '/my-accounts/chat', '/my-usage-records'],
  '必选项必须为「我的 API Key」「对话账户」与「我的使用记录」'
)
for (const path of REQUIRED_MENU_PATHS) {
  assert.ok(!defaultHiddenSet.has(path), `必选项不得出现在默认隐藏清单：${path}`)
  assert.ok(fixturePathSet.has(path), `必选项必须存在于用户模式菜单：${path}`)
  assert.equal(isMenuRequiredPath(path), true, `isMenuRequiredPath 必须识别必选项：${path}`)
}
assertEquals(
  fixtureRoutes.filter((route) => !isMenuPathHidden(route.path, defaultHiddenSet)).map((route) => route.path).sort(),
  [...DEFAULT_VISIBLE_PATHS].sort(),
  '默认可见开关必须为 7 项且与设计清单一致'
)
for (const path of DEFAULT_HIDDEN_MENU_PATHS) {
  assert.ok(fixturePathSet.has(path), `默认隐藏项必须存在于用户模式菜单：${path}`)
}
assert.ok(defaultHiddenSet.has('/my-groups'), '「我的分组与策略路由」默认必须关闭')
assert.ok(!defaultHiddenSet.has('/my-route-strategies'), '策略路由由主 path 代表，不重复出现在默认隐藏清单')
assert.equal(isMenuRequiredPath('/my-stats'), false, '非必选项不得被识别为必选')

// —— 2) 抽屉分组顺序、组内排序、合并提示与计数 ——
const defaultGroups = buildMenuCatalog(fixtureRoutes, DEFAULT_HIDDEN_MENU_PATHS)
assertEquals(defaultGroups.map((group) => group.title), ['AI 账户', '演练场', '我的授权', '基础功能'], '抽屉分组顺序固定')
assertEquals(
  defaultGroups[0].items.map((item) => item.path),
  [
    '/my-accounts/chat',
    '/my-usage-records',
    '/my-accounts/embedding',
    '/my-accounts/rerank',
    '/my-accounts/video',
    '/my-accounts/audio',
    '/my-accounts/image',
    '/my-media-jobs'
  ],
  'AI 账户组内先排默认显示项、再排默认隐藏项，各自保持 menuRoutes 顺序'
)
assertEquals(
  defaultGroups[1].items.map((item) => item.path),
  ['/playground/chat', '/playground/images', '/playground/videos', '/playground/speech', '/playground/embeddings', '/playground/rerank'],
  '演练场组内默认显示项必须在前'
)
assertEquals(
  defaultGroups[3].items.map((item) => item.path),
  [
    '/my-stats',
    '/my-api-keys',
    '/my-models',
    '/my-operation-logs',
    '/my-groups',
    '/my-scheduling-preferences',
    '/my-security-policies',
    '/my-model-checks'
  ],
  '基础功能组内先排默认显示项、再排默认隐藏项；策略路由并入分组开关'
)
assert.equal(defaultGroups[3].items.find((item) => item.path === '/my-groups')?.title, '我的分组与策略路由', '分组与策略路由必须共用一个开关标题')
assert.ok(!defaultGroups[3].items.some((item) => item.path === '/my-route-strategies'), '策略路由不得单独成行')
assert.equal(defaultGroups[0].showMergeHint, false, 'AI 账户默认可见 2 项，不显示合并提示')
assert.equal(defaultGroups[1].showMergeHint, true, '演练场默认只剩对话试玩，必须提示将合并为一级菜单')
assert.equal(defaultGroups[2].showMergeHint, false, '我的授权默认全部隐藏，不显示合并提示')
assert.equal(defaultGroups[3].showMergeHint, false, '基础功能永不显示合并提示')
assertEquals(countMenuCatalog(defaultGroups), { total: 26, visible: 7 }, '计数必须为 已显示 7 / 26 项')
assert.deepEqual(MENU_CATALOG_GROUP_DEFINITIONS.map((group) => group.key), ['my-accounts', 'playground', 'my-authorization', 'basic'], '分组 key 顺序固定')

const hiddenWithUsageRecord = [...DEFAULT_HIDDEN_MENU_PATHS, '/my-usage-records']
const groupsAfterHideUsageRecord = buildMenuCatalog(fixtureRoutes, hiddenWithUsageRecord)
assert.equal(groupsAfterHideUsageRecord[0].showMergeHint, false, '「我的使用记录」为必选项：隐藏清单包含也不生效，AI 账户组不提示合并')
assertEquals(countMenuCatalog(groupsAfterHideUsageRecord), { total: 26, visible: 7 }, '必选项不受隐藏清单影响，计数保持 7 / 26')
assert.equal(groupsAfterHideUsageRecord[0].items.find((item) => item.path === '/my-usage-records')?.required, true, '我的使用记录行必须标记必选')
assert.equal(groupsAfterHideUsageRecord[0].items.find((item) => item.path === '/my-usage-records')?.hidden, false, '必选行即使被历史隐藏清单包含也不得渲染为隐藏')

// —— 3) menuGroup 聚合与单子项提升 ——
const defaultRendered = promoteMenuGroups(
  fixtureRoutes.filter((route) => !isMenuPathHidden(route.path, defaultHiddenSet))
)
assert.equal(defaultRendered.length, 6, '默认视图：4 个未分组一级项 + AI 账户二级组 + 提升后的对话试玩')
assertEquals(defaultRendered[0], { kind: 'item', route: fixtureRoutes[0] }, '未分组路由保持一级项并按原顺序输出')
const defaultAccountGroup = defaultRendered.find(
  (entry): entry is MenuRenderGroupEntry<MenuCatalogRoute> => entry.kind === 'group' && entry.menuGroup === 'my-accounts'
)
assert.ok(defaultAccountGroup, 'AI 账户默认可访问 2 项，必须渲染为二级组')
assertEquals(defaultAccountGroup.routes.map((route) => route.path), ['/my-accounts/chat', '/my-usage-records'], 'AI 账户组子项按 menuRoutes 顺序')
const promotedPlayground = defaultRendered.find((entry) => entry.kind === 'item' && entry.route.path === '/playground/chat')
assert.ok(promotedPlayground, '演练场只剩 1 个可见子项时必须提升为一级「对话试玩」')
assert.ok(!defaultRendered.some((entry) => entry.kind === 'group' && entry.menuGroup === 'playground'), '提升后不得再渲染演练场组外壳')
assert.ok(!defaultRendered.some((entry) => entry.kind === 'group' && entry.menuGroup === 'my-authorization'), '0 子项分组不得渲染')

const usageHiddenSet = new Set(hiddenWithUsageRecord)
const renderedAfterHideUsageRecord = promoteMenuGroups(
  // 布局过滤口径：必选项不受隐藏清单影响（AppLayout 侧 isMenuRequiredPath 豁免）。
  fixtureRoutes.filter((route) => !isMenuPathHidden(route.path, usageHiddenSet) || isMenuRequiredPath(route.path))
)
const accountGroupAfterHideUsageRecord = renderedAfterHideUsageRecord.find(
  (entry): entry is MenuRenderGroupEntry<MenuCatalogRoute> => entry.kind === 'group' && entry.menuGroup === 'my-accounts'
)
assert.ok(accountGroupAfterHideUsageRecord, '「我的使用记录」为必选项：隐藏清单包含也不生效，AI 账户组必须保留')
assertEquals(accountGroupAfterHideUsageRecord.routes.map((route) => route.path), ['/my-accounts/chat', '/my-usage-records'], 'AI 账户组两个必选/默认子项均保留')
assert.ok(!renderedAfterHideUsageRecord.some((entry) => entry.kind === 'item' && entry.route.path === '/my-accounts/chat'), '对话账户不得脱离 AI 账户组提升为一级菜单')

const allVisibleRendered = promoteMenuGroups(fixtureRoutes)
const playgroundGroup = allVisibleRendered.find(
  (entry): entry is MenuRenderGroupEntry<MenuCatalogRoute> => entry.kind === 'group' && entry.menuGroup === 'playground'
)
assert.ok(playgroundGroup, '开启任一其他演练功能后必须恢复演练场二级组')
assert.equal(playgroundGroup.routes.length, 6, '演练场二级组必须包含 6 个可见子项')

// —— 4) 保存载荷清洗与默认比对 ——
assertEquals(
  sanitizeMenuHiddenPayload(['/my-api-keys', '/my-usage-records', '/custom-path', '/custom-path', '/my-accounts/chat', 'bad', '', '/my-model-checks']),
  ['/custom-path', '/my-model-checks'],
  '必选 path 永不提交（含我的使用记录）；未知/历史 path 保留；去重并丢弃非法项'
)
assertEquals(
  sanitizeMenuHiddenPayload(['/my-route-strategies']),
  ['/my-groups'],
  '旧数据只隐藏策略路由时必须归一为分组主开关'
)
assertEquals(
  sanitizeMenuHiddenPayload(['/my-route-strategies', '/my-groups']),
  ['/my-groups'],
  '绑定菜单同时出现在隐藏清单时必须只保留主开关'
)
const groupHiddenSet = new Set(['/my-groups'])
assert.equal(isMenuPathHidden('/my-route-strategies', groupHiddenSet), true, '主开关关闭时策略路由必须一并隐藏')
const routeHiddenSet = new Set(['/my-route-strategies'])
assert.equal(isMenuPathHidden('/my-groups', routeHiddenSet), true, '兼容旧数据：仅策略路由隐藏时分组也必须隐藏')
assert.equal(isMenuPathHidden('/my-groups', new Set()), false, '主开关开启时分组必须可见')
assert.equal(isDefaultMenuHidden(DEFAULT_HIDDEN_MENU_PATHS, switchPaths), true, '默认清单必须判定为默认状态')
assert.equal(isDefaultMenuHidden([...DEFAULT_HIDDEN_MENU_PATHS, '/legacy-path'], switchPaths), true, '未知 path 不参与默认比对')
assert.equal(isDefaultMenuHidden(DEFAULT_HIDDEN_MENU_PATHS.filter((path) => path !== '/my-teams'), switchPaths), false, '少一项必须判定为非默认状态')

// —— 5) 源码接线 ——
const repoRoot = new URL('../../../../', import.meta.url)
const source = (path: string) => readFileSync(new URL(path, repoRoot), 'utf8')

const layout = source('frontend/src/layouts/AppLayout.vue')
assert.doesNotMatch(layout, /const menuIconMap = \{/, '菜单图标映射必须移出 AppLayout 与抽屉共用')
assert.match(layout, /from '@\/layouts\/menuIcons'/, 'AppLayout 必须从 menuIcons 取图标')
assert.match(layout, /const accessibleMenuRoutes = computed/, '侧栏必须先按角色/能力位/菜单模式过滤')
assert.match(layout, /const renderedMenuRoutes = computed/, '侧栏必须再叠加用户隐藏集')
assert.match(
  layout,
  /!isMenuPathHidden\(item\.path, menuVisibility\.hiddenSet\.value\) \|\| isMenuRequiredPath\(item\.path\)/,
  '隐藏集只对 self 生效，必选项永不被隐藏，绑定菜单按主开关联动'
)
assert.match(layout, /promoteMenuGroups\(renderedMenuRoutes\.value\)/, '侧栏必须走通用单子项提升聚合')
assert.match(
  layout,
  /function activeMenuGroupKey[\s\S]*?entry\.kind === 'group' && entry\.routes\.some/,
  'activeMenuGroupKey 只对实际渲染为分组的 menuGroup 返回组键'
)
assert.match(layout, /menuVisibility\.syncForUser\(user\)/, '布局层必须按当前用户同步偏好')
assert.match(layout, /event\.key === 'feature-management'/, '头像下拉必须处理功能管理入口')
assert.match(layout, /:show-feature-management="appMenuMode === 'self'"/, '功能管理入口仅在用户模式渲染')
assert.match(layout, /<FeatureManagementDrawer/, '布局层必须挂载功能管理抽屉')
assert.match(layout, /:routes="selfMenuRoutes"/, '抽屉行必须来自当前用户可访问的 self 菜单')
assert.match(layout, /@closed="focusUserTrigger"/, '抽屉关闭必须交还焦点')

const header = source('frontend/src/layouts/AppHeader.vue')
const profileIndex = header.indexOf('个人信息')
const featureIndex = header.indexOf('功能管理')
assert.ok(profileIndex >= 0 && featureIndex > profileIndex, '功能管理必须位于个人信息之后')
assert.match(header, /v-if="showFeatureManagement"[^>]*key="feature-management"/, '功能管理项必须受用户模式开关控制')
assert.ok(header.indexOf('key="feature-management"') < header.indexOf('<a-menu-divider />'), '功能管理必须在首个分隔线之前')
assert.match(header, /ref="userTrigger"/, '头像触发按钮必须有 ref 以承接焦点')
assert.match(header, /defineExpose\(\{ focusUserTrigger \}\)/, 'AppHeader 必须暴露 focusUserTrigger')

const drawer = source('frontend/src/layouts/FeatureManagementDrawer.vue')
assert.match(drawer, /:mask="false"/, '抽屉必须无遮罩，便于观察左侧菜单实时变化')
assert.match(drawer, /:width="drawerWidthCss"/, '抽屉宽度必须响应式')
assert.match(drawer, /isNarrow\.value \? '100vw' : '420px'/, '桌面 420px、≤640px 全宽')
assert.match(drawer, /:content-wrapper-style="\{ width: drawerWidthCss \}"/, '关闭动画期间必须保留抽屉宽度，避免 mask=false 时宽度回退造成左弹')
assert.match(drawer, /正在读取菜单设置/, '首次加载必须显示读取态')
assert.match(drawer, /已显示 \{\{ displayVisible \}\} \/ \{\{ counts\.total \}\} 项/, '计数必须渲染 已显示 X / Y 项')
assert.match(drawer, /menuSwitchPaths\(props\.routes\)/, '抽屉必须按合并后的开关 path 计数与恢复默认')
assert.match(drawer, /个可见项/, '恢复默认说明必须按开关项计数')
assert.match(drawer, /<template #extra>[\s\S]*?fm-header-count[\s\S]*?已显示/, '计数与恢复默认必须位于抽屉标题右侧 extra 区')
assert.doesNotMatch(drawer, /fm-summary|position: sticky/, '计数不得使用吸顶悬浮条')
assert.match(drawer, /loading\.value && !loaded\.value \? '—' : String\(counts\.value\.visible\)/, '首次读取期间可见数必须显示占位而不是默认值')
assert.match(drawer, /<span v-if="saving" class="fm-saving-text">· 保存中…<\/span>/, '保存中必须追加状态文案')
assert.match(drawer, /@media \(max-width: 380px\)[\s\S]*?\.fm-saving-text[\s\S]*?display: none/, '≤380px 必须隐藏保存中文案，避免标题竖排')
assert.match(drawer, /<a-popconfirm[\s\S]*?恢复默认/, '恢复默认必须二次确认')
assert.match(drawer, /将合并为一级菜单/, '单子项分组必须显示合并提示')
assert.doesNotMatch(drawer, /全部显示|全部隐藏/, '组级批量操作必须移除，只能逐项开关')
assert.match(drawer, /QuestionCircleOutlined/, '分组说明必须使用 ? 图标')
assert.match(drawer, /:trigger="\['hover', 'focus', 'click'\]"/, '? 图标必须支持悬浮/聚焦/点击显示')
assert.match(drawer, /v-for="\(note, index\) in group\.notes"/, '? 提示内容必须来自分组说明')
assert.doesNotMatch(drawer, /fm-group-note/, '分组说明不得在正文中平铺')
assert.match(drawer, /必选/, '必选项必须显示标签')
assert.match(drawer, /aria-labelledby=/, '分组 section 必须绑定 aria-labelledby')
assert.match(drawer, /<ul class="fm-list">/, '行列表必须使用 ul')
assert.match(drawer, /<li/, '行必须使用 li')
assert.match(drawer, /:aria-label="switchLabel\(item\)"/, '开关必须有 aria-label')
assert.match(drawer, /:loading="pendingPath === item\.path"/, '当前行开关保存时必须显示 loading')
assert.match(drawer, /role="status"/, '状态必须通过 role=status 播报')
assert.match(drawer, /菜单只影响左侧导航，隐藏的功能仍可通过页面链接访问。/, '底部固定说明文案固定')
assert.match(drawer, /fm-notice-warn/, '读取失败提示必须自绘（项目全局 CSS 隐藏 ant-alert）')
assert.match(drawer, /fm-notice-danger/, '冲突刷新失败必须使用 danger 态')
assert.match(drawer, /菜单偏好读取失败，当前使用默认显示。/, '读取失败第一行提示固定')
assert.match(drawer, /此时保存可能覆盖其他设备上的设置。/, '读取失败第二行提示固定')
assert.match(drawer, /菜单偏好读取失败，当前使用默认显示。[\s\S]*?handleRetrySync/, '读取失败提示必须提供重试')
assert.match(drawer, /handleRetrySync/, '409 刷新失败必须提供重试')
assert.match(drawer, /env\(safe-area-inset-bottom/, '移动端底部必须留 safe-area')

const authApi = source('frontend/src/api/domains/auth.ts')
assert.match(authApi, /http\.get\('\/auth\/menu-visibility'\)/, '必须调用 GET /auth/menu-visibility')
assert.match(authApi, /http\.put\('\/auth\/menu-visibility', payload\)/, '必须调用 PUT /auth/menu-visibility')

const composable = source('frontend/src/composables/useMenuVisibility.ts')
assert.match(composable, /api\.auth\.menuVisibility\(\)/, 'composable 必须读取偏好接口')
assert.match(composable, /api\.auth\.updateMenuVisibility\(\{/, 'composable 必须保存偏好接口')
assert.match(composable, /expectedUpdatedAt: updatedAt\.value/, '已有记录保存必须携带 CAS 令牌')
assert.match(composable, /status === 409/, '必须识别 409 CAS 冲突')
assert.match(composable, /hidden\.value = previousHidden/, '保存失败必须回滚到保存前状态')
assert.match(composable, /readFailed\.value = true/, 'GET 失败必须记录 readFailed 并回退默认清单')
assert.match(
  composable,
  /customized\.value\s*\?\s*sanitizeMenuHiddenPayload[\s\S]*?:\s*defaultHiddenMenuPaths\(\)/,
  '未定制（customized=false）时必须回退内置默认清单而不是显示全部菜单'
)
assert.match(
  composable,
  /if \(!activeUserId \|\| saving\.value \|\| loading\.value \|\| conflictRefreshFailed\.value\) return/,
  '一次只允许一个 PUT，冲突未解决时禁用保存'
)
assert.match(composable, /requestGeneration \+= 1\s*\n\s*pendingPath\.value = pending/, '保存开始必须使在途静默 GET 失效并记录当前行')
assert.match(composable, /if \(!activeUserId \|\| loading\.value \|\| saving\.value\) return/, '保存中必须禁止重试刷新，避免覆盖在途保存')
assert.match(composable, /const refreshed = await fetchPreference\(false\)\s*\n\s*if \(userId !== activeUserId\) return/, '409 刷新返回后必须复查用户，避免切号回写')
assert.match(composable, /菜单设置已在其他页面更新，已刷新/, '409 刷新成功提示固定')
assert.match(drawer, /if \(open\) refreshPreference\(\)/, '抽屉每次打开必须后台同步服务端偏好')
assert.match(composable, /void fetchPreference\(false, true\)/, '已有结果的后台刷新必须静默且失败不回退本地状态')
assert.match(composable, /菜单设置已在其他页面更新，刷新失败，请重试/, '409 刷新失败提示固定')

const catalog = source('frontend/src/layouts/menuCatalog.ts')
assert.match(catalog, /MENU_COMBINED_SWITCHES/, '绑定菜单必须由目录级合并开关定义')
assert.match(catalog, /key: '\/my-groups'[\s\S]*?paths: \['\/my-groups', '\/my-route-strategies'\]/, '分组必须与策略路由共用主开关')
assert.match(catalog, /title: '我的分组与策略路由'/, '合并开关标题必须同时体现分组与策略路由')

const goRoutes = source('backend-go/projects/gateway/internal/authsys/routes.go')
assert.match(goRoutes, /k\.Register\("GET "\+prefix\+"\/menu-visibility"/, 'Go 必须注册 GET /menu-visibility')
assert.match(goRoutes, /k\.Register\("PUT "\+prefix\+"\/menu-visibility"/, 'Go 必须注册 PUT /menu-visibility')

function assertEquals<T>(actual: T, expected: T, message: string): void {
  assert.deepEqual(actual, expected, message)
}

console.log('用户菜单功能管理回归通过：默认清单 19/必选 3/总开关 26/默认可见 7、我的使用记录必选、分组与策略路由合并、分组顺序与组内排序、单子项提升与 0 子项丢弃、载荷清洗与默认比对、布局/入口/抽屉/composable/Go 路由接线')
