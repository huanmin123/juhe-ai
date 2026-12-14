<template>
  <a-layout class="app-shell" :class="{ 'app-shell-mobile': isMobile }">
    <AppSidebar
      v-model:open="sidebarOpen"
      v-model:collapsed="sidebarCollapsed"
      :app-icon="appBrand.appIcon"
      :app-name="appBrand.appName"
      :is-mobile="isMobile"
      :menu-items="menuItems"
      :open-keys="menuOpenKeys"
      :selected-keys="selectedKeys"
      @menu-click="handleMenuClick"
      @open-change="handleMenuOpenChange"
    />
    <a-layout class="main-shell">
      <AppHeader
        ref="headerRef"
        :announcement-bell-shaking="hasNewAnnouncements"
        :can-switch-menu-mode="canSwitchMenuMode"
        :description="currentPageDescription"
        :has-new-announcements="hasNewAnnouncements"
        :is-mobile="isMobile"
        :show-feature-management="appMenuMode === 'self'"
        :switch-menu-mode-label="switchMenuModeLabel"
        :title="currentPageTitle"
        :user-avatar-text="userAvatarText"
        :user-display-name="userDisplayName"
        :user-role-label="userRoleLabel"
        @open-help="openHelp"
        @open-announcements="openAnnouncements"
        @open-sidebar="sidebarOpen = true"
        @user-menu-click="handleUserMenuClick"
      />
      <a-layout-content class="content">
        <div v-if="routeSwitching" class="route-switch-indicator" role="status" aria-live="polite">
          <a-spin size="small" />
          <span>正在打开页面</span>
        </div>
        <div v-if="routeSwitching" class="route-switch-page-shell" aria-busy="true">
          <a-card class="page-card route-switch-toolbar-card">
            <div class="route-switch-skeleton-block">
              <span class="route-switch-skeleton-line route-switch-title-line" />
              <span class="route-switch-skeleton-line route-switch-toolbar-line" />
            </div>
          </a-card>
          <div class="route-switch-summary-grid">
            <a-card v-for="item in 4" :key="item" class="route-switch-summary-card">
              <div class="route-switch-skeleton-block compact">
                <span class="route-switch-skeleton-line route-switch-summary-title" />
                <span class="route-switch-skeleton-line route-switch-summary-value" />
                <span class="route-switch-skeleton-line route-switch-summary-extra" />
              </div>
            </a-card>
          </div>
          <a-card class="page-card route-switch-main-card">
            <div class="route-switch-skeleton-block main">
              <span class="route-switch-skeleton-line route-switch-main-title" />
              <span v-for="item in 6" :key="item" class="route-switch-skeleton-line route-switch-main-row" />
            </div>
          </a-card>
        </div>
        <StatsWorkspaceNav
          v-if="statsWorkspaceView && statsWorkspaceScope"
          :active-view="statsWorkspaceView"
          :view-scope="statsWorkspaceScope"
        />
        <div class="route-view-host" :class="{ 'route-view-host-hidden': routeSwitching }">
          <router-view v-slot="{ Component }">
            <KeepAlive :include="keepAliveComponentNames" :max="keepAliveMax">
              <component :is="Component" :key="route.path" />
            </KeepAlive>
          </router-view>
        </div>
      </a-layout-content>
    </a-layout>
    <AnnouncementModal
      v-model:open="announcementModalOpen"
      :announcements="announcements"
      :content-by-id="announcementContentById"
      :loading="announcementsLoading"
      :loading-ids="announcementContentLoadingIds"
      @load-content="loadAnnouncementContent"
    />
    <FeatureManagementDrawer
      v-model:open="featureManagementOpen"
      :routes="selfMenuRoutes"
      @closed="focusUserTrigger"
    />
  </a-layout>
</template>

<script setup lang="ts">
import type { MenuProps } from 'ant-design-vue'
import { message } from '@/lib/antd'
import type { ItemType } from 'ant-design-vue'
import { computed, h, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { isNavigationFailure, useRoute, useRouter } from 'vue-router'

import { api } from '@/api/client'
import { authState, logout } from '@/composables/useAuth'
import { appBrand, loadAppBrandSettings, syncDocumentTitle } from '@/composables/useAppBrand'
import { deploymentCapabilityEnabled } from '@/composables/useCapabilities'
import {
  appMenuMode,
  getDefaultPathForMenuMode,
  readMenuOpenKeysPreference,
  saveMenuOpenKeysPreference,
  saveMenuModePreference,
  setMenuModeFromRoute,
  syncMenuModeWithUser,
  type AppMenuMode
} from '@/composables/useMenuMode'
import { useMenuVisibility } from '@/composables/useMenuVisibility'
import {
  isMenuPathHidden,
  isMenuRequiredPath,
  promoteMenuGroups,
  type MenuRenderEntry,
  type MenuRenderGroupEntry
} from '@/layouts/menuCatalog'
import { menuGroupIconFor, menuIconFor } from '@/layouts/menuIcons'
import { menuRoutes, recoverRouteAssetLoadError } from '@/router'
import { extractApiErrorMessage } from '@/shared/apiError'
import { isAdminRole, systemAccountRoleLabel } from '@/shared/systemAccountRoles'
import { isThemePreference, setThemePreference } from '@/theme'
import type { PublishedAnnouncementListItem } from '@/types/domain'
import { PROFILE_PATH, requiredPasswordProfileLocation } from '@/views/profile/profileNavigation'
import AnnouncementModal from './AnnouncementModal.vue'
import AppHeader from './AppHeader.vue'
import AppSidebar from './AppSidebar.vue'
import FeatureManagementDrawer from './FeatureManagementDrawer.vue'
import StatsWorkspaceNav from '@/views/stats/StatsWorkspaceNav.vue'
import { runStatsWorkspaceLeaveHandlers } from '@/views/stats/useStatsPageLifecycle'

const router = useRouter()
const route = useRoute()
const isMobile = ref(false)
const sidebarOpen = ref(false)
const sidebarCollapsed = ref(false)
const keepAliveMax = 48
// 始终渲染同一个 KeepAlive 容器，避免条件分支在统计视图切换时销毁缓存；
// include 只包含显式声明 keepAliveName 的统计页与演练场页，其余页面切走即
// 卸载，保持管理页默认不保活。
const keepAliveComponentNames = Array.from(new Set(
  router.getRoutes()
    .filter((record) => record.meta.keepAlive === true && typeof record.meta.keepAliveName === 'string')
    .map((record) => record.meta.keepAliveName as string)
))
const announcementModalOpen = ref(false)
const announcementsLoading = ref(false)
const announcements = ref<PublishedAnnouncementListItem[]>([])
const announcementContentById = ref<Record<string, string | undefined>>({})
const announcementContentLoadingIds = ref(new Set<string>())
const announcementContentRequestIds = new Map<string, number>()
let announcementContentSessionId = 0
let announcementContentRequestId = 0
let announcementsRequestId = 0
let announcementsInitialLoadAttempted = false
const pendingRoutePath = ref<string>()
const routePrefetches = new Map<string, Promise<unknown>>()
let routeNavigationSeq = 0

interface AnnouncementLoadOptions {
  notifyError?: boolean
}

interface AnnouncementLoadResult {
  items: PublishedAnnouncementListItem[]
  loaded: boolean
}

interface AnnouncementMarkReadOptions {
  notifyError?: boolean
}

const statsRootPath = computed(() => appMenuMode.value === 'self' ? '/my-stats' : '/stats')
const activeRouteMeta = computed(() => pendingMenuRoute.value?.meta || route.meta)
const statsWorkspaceView = computed(() => activeRouteMeta.value.statsWorkspace)
const statsWorkspaceScope = computed(() => activeRouteMeta.value.viewScope)
const selectedKeys = computed(() => [statsWorkspaceView.value ? statsRootPath.value : (pendingRoutePath.value || route.path)])
const routeSwitching = computed(() => Boolean(pendingRoutePath.value && pendingRoutePath.value !== route.path))
const pendingMenuRoute = computed(() => pendingRoutePath.value ? menuRoutes.find((item) => item.path === pendingRoutePath.value) : undefined)
const currentUser = authState.currentUser
const mustChangePassword = computed(() => Boolean(currentUser.value?.mustChangePassword))
const currentPageTitle = computed(() => statsWorkspaceView.value ? '统计与监控' : (pendingMenuRoute.value?.meta?.title || route.meta.title || '轻量中转管理'))
const currentPageDescription = computed(() => statsWorkspaceView.value ? '用量、请求性能和账户健康' : (pendingMenuRoute.value?.meta?.description || route.meta.description || 'OpenAI 兼容中转与账号管理'))
const canSwitchMenuMode = computed(() => isAdminRole(currentUser.value?.role))
const switchMenuModeLabel = computed(() => (appMenuMode.value === 'admin' ? '切换到用户模式' : '切换到管理模式'))
const userDisplayName = computed(() => currentUser.value?.displayName || '用户')
const userRoleLabel = computed(() => {
  const user = currentUser.value
  if (user && canSwitchMenuMode.value) {
    const label = systemAccountRoleLabel(user.role)
    return appMenuMode.value === 'admin' ? `${label} · 管理模式` : `${label} · 用户模式`
  }
  return '普通用户'
})
const userAvatarText = computed(() => {
  const name = userDisplayName.value.trim()
  if (!name) {
    return '用'
  }
  return /^[\x00-\x7F]+$/.test(name) ? name.slice(0, 2).toUpperCase() : name.slice(0, 1)
})
const hasNewAnnouncements = computed(() => !mustChangePassword.value && announcements.value.some((announcement) => !announcement.readAt))

const menuVisibility = useMenuVisibility()
const featureManagementOpen = ref(false)
const headerRef = ref<{ focusUserTrigger: () => void } | null>(null)

function focusUserTrigger(): void {
  headerRef.value?.focusUserTrigger()
}

type MenuRoute = typeof menuRoutes[number]

function canAccessRoute(item: MenuRoute): boolean {
  return !item.meta?.roles?.length || Boolean(currentUser.value && item.meta.roles.includes(currentUser.value.role))
}

function routeToMenuItem(item: MenuRoute): ItemType {
  const iconComponent = menuIconFor(item.path)
  return {
    key: item.path,
    label: h('span', {
      class: 'menu-item-label',
      onFocus: () => prefetchRouteComponent(item.path),
      onPointerenter: () => prefetchRouteComponent(item.path)
    }, item.meta?.title ?? ''),
    ...(iconComponent ? { icon: () => h(iconComponent) } : {})
  }
}

function menuGroupToMenuItem(entry: MenuRenderGroupEntry<MenuRoute>): ItemType {
  const groupIcon = menuGroupIconFor(entry.menuGroup)
  return {
    key: `group:${entry.menuGroup}`,
    label: entry.title,
    children: entry.routes.map(routeToMenuItem),
    ...(groupIcon ? { icon: () => h(groupIcon) } : {})
  }
}

function isRouteDeployable(item: MenuRoute): boolean {
  return canAccessRoute(item)
    && item.meta?.menuVisible !== false
    && (!item.meta?.requiresCapability
      || deploymentCapabilityEnabled(currentUser.value?.capabilities, item.meta.requiresCapability))
}

// 角色/能力位/菜单模式过滤后的可访问菜单；用户模式再叠加用户隐藏集（仅 self 生效），
// 隐藏只影响侧栏呈现，不改路由守卫与直达 URL 行为。
const accessibleMenuRoutes = computed(() => menuRoutes.filter((item) => (
  isRouteDeployable(item) && (item.meta?.viewScope ?? 'admin') === appMenuMode.value
)))

const selfMenuRoutes = computed(() => menuRoutes.filter((item) => (
  isRouteDeployable(item) && (item.meta?.viewScope ?? 'admin') === 'self'
)))

const renderedMenuRoutes = computed(() => (
  appMenuMode.value === 'self'
    ? accessibleMenuRoutes.value.filter((item) => (
      !isMenuPathHidden(item.path, menuVisibility.hiddenSet.value) || isMenuRequiredPath(item.path)
    ))
    : accessibleMenuRoutes.value
))

const menuEntries = computed(() => promoteMenuGroups(renderedMenuRoutes.value))

const menuItems = computed<ItemType[]>(() => menuEntries.value.map((entry) => (
  entry.kind === 'group' ? menuGroupToMenuItem(entry) : routeToMenuItem(entry.route)
)))

function menuEntryGroupKey(entry: MenuRenderEntry<MenuRoute>): string | null {
  return entry.kind === 'group' ? `group:${entry.menuGroup}` : null
}

// 二级菜单组展开状态：唯一状态源在布局层。按「用户 + 菜单模式」持久化（useMenuMode），
// 恢复时过滤菜单重组后已不存在的分组键，并并入当前路由所在组保证选中项始终可见。
const menuOpenKeys = ref<string[]>([])

// 只对实际渲染为分组的 menuGroup 返回组键：单子项提升后组键不再进入 openKeys。
function activeMenuGroupKey(): string | null {
  const currentPath = pendingRoutePath.value || route.path
  const activeGroup = menuEntries.value.find(
    (entry) => entry.kind === 'group' && entry.routes.some((item) => item.path === currentPath)
  )
  if (!activeGroup || activeGroup.kind !== 'group') return null
  return `group:${activeGroup.menuGroup}`
}

function restoreMenuOpenKeys(): void {
  const knownGroupKeys = new Set(
    menuItems.value.flatMap((item) => (item && String(item.key ?? '').startsWith('group:') ? [String(item.key)] : []))
  )
  const persisted = readMenuOpenKeysPreference(currentUser.value, appMenuMode.value).filter((key) => knownGroupKeys.has(key))
  const activeKey = activeMenuGroupKey()
  menuOpenKeys.value = activeKey ? [...new Set([...persisted, activeKey])] : persisted
}

function handleMenuOpenChange(keys: string[]): void {
  menuOpenKeys.value = keys
}

// 恢复时机跟随偏好加载完成：首次渲染先按默认清单给出菜单，偏好到达后按真实
// 可见分组重建展开集，避免自定义分组因加载前不可见而丢失持久化展开状态。
watch([currentUser, appMenuMode, menuVisibility.loaded], () => {
  restoreMenuOpenKeys()
}, { immediate: true })

watch(menuOpenKeys, (keys) => {
  saveMenuOpenKeysPreference(currentUser.value, appMenuMode.value, keys)
})

watch(activeMenuGroupKey, (activeKey) => {
  if (activeKey && !menuOpenKeys.value.includes(activeKey)) {
    menuOpenKeys.value = [...menuOpenKeys.value, activeKey]
  }
})

// 功能管理只服务用户模式菜单：切到管理模式时关闭抽屉，避免继续修改 self 偏好。
watch(appMenuMode, (mode) => {
  if (mode !== 'self') featureManagementOpen.value = false
})

// 隐藏清单变化可能让某个分组消失或合并为一级项：清理不再存在的组键，
// 避免它们继续写入 openKeys 持久化。
watch(menuEntries, (entries) => {
  const knownGroupKeys = new Set(entries.flatMap((entry) => {
    const key = menuEntryGroupKey(entry)
    return key ? [key] : []
  }))
  const nextKeys = menuOpenKeys.value.filter((key) => knownGroupKeys.has(key))
  if (nextKeys.length !== menuOpenKeys.value.length) {
    menuOpenKeys.value = nextKeys
  }
})

function handleMenuClick(event: { key: string | number }) {
  const key = String(event.key)
  if (key.startsWith('group:')) return
  if (mustChangePassword.value) {
    void openRequiredPasswordProfile(route.fullPath)
    sidebarOpen.value = false
    return
  }
  void pushRouteSafely(key)
  sidebarOpen.value = false
}

function prefetchRouteComponent(path: string): void {
  if (routePrefetches.has(path)) return
  const targetRoute = menuRoutes.find((item) => item.path === path)
  const component = targetRoute?.component
  if (typeof component !== 'function') return

  const prefetch = Promise.resolve()
    .then(() => (component as () => Promise<unknown>)())
    .catch((error) => {
      routePrefetches.delete(path)
      console.debug('页面预加载失败，将在正式打开时重试。', error)
    })
  routePrefetches.set(path, prefetch)
}

async function handleUserMenuClick(event: Parameters<NonNullable<MenuProps['onClick']>>[0]) {
  // 主题是设备级偏好，不依赖当前账号状态；强制改密期间也保留该分支（防御性）。
  if (typeof event.key === 'string' && event.key.startsWith('theme:')) {
    const preference = event.key.slice('theme:'.length)
    if (isThemePreference(preference)) setThemePreference(preference)
    return
  }
  if (mustChangePassword.value && event.key !== 'profile' && event.key !== 'logout') {
    message.warning('请先修改初始密码')
    await openRequiredPasswordProfile(route.fullPath)
    return
  }
  if (event.key === 'profile') {
    if (mustChangePassword.value) {
      await openRequiredPasswordProfile(route.path === PROFILE_PATH ? undefined : route.fullPath)
    } else {
      await pushRouteSafely(PROFILE_PATH)
    }
    return
  }
  if (event.key === 'feature-management') {
    featureManagementOpen.value = true
    return
  }
  if (event.key === 'switch-mode') {
    await switchMenuMode()
    return
  }
  if (event.key === 'logout') {
    try {
      await logout()
      await router.replace('/login')
    } catch (error) {
      if (!authState.currentUser.value) {
        await router.replace('/login')
        return
      }
      message.error(extractApiErrorMessage(error, '退出登录失败，请稍后重试'))
    }
  }
}

async function openAnnouncements() {
  if (mustChangePassword.value) {
    message.warning('请先修改初始密码')
    await openRequiredPasswordProfile(route.fullPath)
    return
  }
  resetAnnouncementContentSession()
  announcementModalOpen.value = true
  const result = await loadAnnouncements({ notifyError: true })
  if (result.loaded) {
    await markAnnouncementsViewed(result.items, { notifyError: true })
  }
}

function openHelp() {
  if (mustChangePassword.value) {
    message.warning('请先修改初始密码')
    void openRequiredPasswordProfile(route.fullPath)
    return
  }
  window.open('/__aisys__/help/user/', '_blank', 'noopener,noreferrer')
}

async function loadAnnouncements(options: AnnouncementLoadOptions = {}): Promise<AnnouncementLoadResult> {
  const requestUserKey = currentAnnouncementUserKey()
  if (!requestUserKey || mustChangePassword.value) {
    announcementsRequestId += 1
    announcements.value = []
    announcementsLoading.value = false
    return { items: [], loaded: false }
  }
  const requestId = ++announcementsRequestId
  announcementsLoading.value = true
  try {
    const nextAnnouncements = await api.announcements.publicList({ limit: 30 })
    if (requestId !== announcementsRequestId || requestUserKey !== currentAnnouncementUserKey()) {
      return { items: announcements.value, loaded: false }
    }
    announcements.value = nextAnnouncements
    return { items: nextAnnouncements, loaded: true }
  } catch (error) {
    if (requestId !== announcementsRequestId || requestUserKey !== currentAnnouncementUserKey()) {
      return { items: announcements.value, loaded: false }
    }
    console.error(error)
    if (options.notifyError) {
      message.error(extractApiErrorMessage(error, '加载公告失败'))
    }
    return { items: announcements.value, loaded: false }
  } finally {
    if (requestId === announcementsRequestId) {
      announcementsLoading.value = false
    }
  }
}

async function loadAnnouncementContent(id: string): Promise<void> {
  if (announcementContentById.value[id] || announcementContentLoadingIds.value.has(id)) return
  const requestUserKey = currentAnnouncementUserKey()
  if (!requestUserKey || !announcements.value.some((announcement) => announcement.id === id)) return
  const requestSessionId = announcementContentSessionId
  const requestId = ++announcementContentRequestId
  announcementContentRequestIds.set(id, requestId)

  const nextLoadingIds = new Set(announcementContentLoadingIds.value)
  nextLoadingIds.add(id)
  announcementContentLoadingIds.value = nextLoadingIds
  try {
    const detail = await api.announcements.publicDetail(id)
    if (
      requestUserKey !== currentAnnouncementUserKey()
      || requestSessionId !== announcementContentSessionId
      || announcementContentRequestIds.get(id) !== requestId
    ) return
    announcementContentById.value = {
      ...announcementContentById.value,
      [id]: detail.content
    }
  } catch (error) {
    if (
      requestUserKey !== currentAnnouncementUserKey()
      || requestSessionId !== announcementContentSessionId
      || announcementContentRequestIds.get(id) !== requestId
    ) return
    console.error(error)
    message.error(extractApiErrorMessage(error, '加载公告内容失败'))
  } finally {
    if (
      requestSessionId === announcementContentSessionId
      && announcementContentRequestIds.get(id) === requestId
    ) {
      announcementContentRequestIds.delete(id)
      const remainingLoadingIds = new Set(announcementContentLoadingIds.value)
      remainingLoadingIds.delete(id)
      announcementContentLoadingIds.value = remainingLoadingIds
    }
  }
}

function resetAnnouncementContentSession(): void {
  announcementContentSessionId += 1
  announcementContentRequestIds.clear()
  announcementContentById.value = {}
  announcementContentLoadingIds.value = new Set()
}

function currentAnnouncementUserKey(): string {
  const user = currentUser.value
  return user?.id || user?.username || ''
}

async function markAnnouncementsViewed(visibleAnnouncements = announcements.value, options: AnnouncementMarkReadOptions = {}) {
  const requestUserKey = currentAnnouncementUserKey()
  if (!requestUserKey) return
  const unreadIds = visibleAnnouncements.filter((announcement) => !announcement.readAt).map((announcement) => announcement.id)
  if (!unreadIds.length) return
  try {
    const result = await api.announcements.markRead({ announcementIds: unreadIds })
    if (requestUserKey !== currentAnnouncementUserKey()) return
    const readIds = new Set(unreadIds)
    announcements.value = announcements.value.map((announcement) => readIds.has(announcement.id)
      ? { ...announcement, readAt: result.readAt }
      : announcement)
  } catch (error) {
    if (requestUserKey !== currentAnnouncementUserKey()) return
    console.error(error)
    if (options.notifyError) {
      message.error(extractApiErrorMessage(error, '记录公告已读失败'))
    }
  }
}

async function switchMenuMode() {
  if (mustChangePassword.value) {
    message.warning('请先修改初始密码')
    await openRequiredPasswordProfile(route.fullPath)
    return
  }
  const nextMode: AppMenuMode = appMenuMode.value === 'admin' ? 'self' : 'admin'
  const savedMode = saveMenuModePreference(currentUser.value, nextMode)
  const targetPath = getDefaultPathForMenuMode(savedMode)
  message.success(savedMode === 'admin' ? '已切换到管理模式' : '已切换到用户模式')
  if (route.path !== targetPath) {
    await pushRouteSafely(targetPath)
  }
}

async function pushRouteSafely(path: string): Promise<void> {
  if (path === route.path) return
  const navigationSeq = ++routeNavigationSeq
  pendingRoutePath.value = path
  try {
    await waitForRouteSwitchFeedbackPaint()
    if (navigationSeq !== routeNavigationSeq || pendingRoutePath.value !== path) return
    await router.push(path)
  } catch (error) {
    if (navigationSeq !== routeNavigationSeq) return
    if (recoverRouteAssetLoadError(error, router, path)) return
    if (!isNavigationFailure(error)) {
      console.error(error)
    }
  } finally {
    if (navigationSeq === routeNavigationSeq && pendingRoutePath.value === path) {
      pendingRoutePath.value = undefined
    }
  }
}

async function waitForRouteSwitchFeedbackPaint(): Promise<void> {
  await nextTick()
  if (typeof window === 'undefined') return
  await new Promise<void>((resolve) => {
    window.requestAnimationFrame(() => {
      window.setTimeout(resolve, 0)
    })
  })
}

async function openRequiredPasswordProfile(redirectPath?: string): Promise<void> {
  await router.push(requiredPasswordProfileLocation(redirectPath))
}

function updateViewport() {
  isMobile.value = window.innerWidth < 992
  if (!isMobile.value) {
    sidebarOpen.value = false
  }
}

function handleResize() {
  updateViewport()
}

onMounted(() => {
  updateViewport()
  loadAppBrandSettings().catch((error) => {
    console.error(error)
  })
  window.addEventListener('resize', handleResize, { passive: true })
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', handleResize)
})

watch(announcementModalOpen, (open) => {
  if (!open) resetAnnouncementContentSession()
})

watch(
  () => route.path,
  () => {
    if (isMobile.value) {
      sidebarOpen.value = false
    }
  }
)

watch(
  currentUser,
  (user) => {
    announcementsRequestId += 1
    announcements.value = []
    resetAnnouncementContentSession()
    announcementsLoading.value = false
    menuVisibility.syncForUser(user)
    if (user && !user.mustChangePassword && !announcementsInitialLoadAttempted) {
      announcementsInitialLoadAttempted = true
      void loadAnnouncements()
    }
    if (route.meta.viewScope === 'admin' || route.meta.viewScope === 'self') {
      setMenuModeFromRoute(user, route.meta.viewScope)
      return
    }
    syncMenuModeWithUser(user)
  },
  { immediate: true }
)

watch(
  () => route.meta.viewScope,
  (viewScope) => {
    if (viewScope === 'admin' || viewScope === 'self') {
      setMenuModeFromRoute(currentUser.value, viewScope)
    }
  },
  { immediate: true }
)

// 统计工作区可能同时缓存多个页面；离开工作区时统一清理所有缓存页的临时
// 状态（追加账户、显隐、临时趋势账户、详情抽屉），工作区内切换不清理。
watch(
  () => Boolean(route.meta.statsWorkspace),
  (active, previous) => {
    if (previous && !active) runStatsWorkspaceLeaveHandlers()
  }
)

watch(
  () => [route.meta.title, appBrand.appName],
  () => {
    syncDocumentTitle(typeof route.meta.title === 'string' ? route.meta.title : undefined)
  },
  { immediate: true }
)

</script>

<style scoped>
.app-shell {
  min-height: 100vh;
  background: var(--juhe-bg);
}

.main-shell {
  min-width: 0;
  background: var(--juhe-bg);
}

.content {
  position: relative;
  padding: 26px 24px 36px;
  background:
    var(--juhe-page-glow),
    var(--juhe-bg);
}

.route-switch-indicator {
  position: sticky;
  top: 12px;
  z-index: 6;
  width: max-content;
  max-width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  margin: -10px 0 12px auto;
  padding: 8px 12px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  color: var(--juhe-accent);
  background: var(--juhe-overlay-soft);
  box-shadow: var(--juhe-shadow-raised);
  font-size: 13px;
}

.route-switch-page-shell {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.route-switch-toolbar-card :deep(.ant-card-body),
.route-switch-main-card :deep(.ant-card-body),
.route-switch-summary-card :deep(.ant-card-body) {
  padding: 18px;
}

.route-switch-summary-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 16px;
}

.route-switch-summary-card {
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  box-shadow: var(--juhe-shadow-card);
}

.route-switch-main-card {
  min-height: 420px;
}

.route-switch-skeleton-block {
  display: grid;
  gap: 12px;
}

.route-switch-skeleton-block.compact {
  gap: 10px;
}

.route-switch-skeleton-block.main {
  gap: 14px;
}

.route-switch-skeleton-line {
  display: block;
  height: 14px;
  border-radius: 6px;
  background:
    linear-gradient(90deg, color-mix(in srgb, var(--juhe-fg) 6%, transparent) 25%, color-mix(in srgb, var(--juhe-fg) 10%, transparent) 37%, color-mix(in srgb, var(--juhe-fg) 6%, transparent) 63%);
  background-size: 400% 100%;
  animation: route-switch-skeleton-loading 1.2s ease-in-out infinite;
}

.route-switch-title-line {
  width: 24%;
  height: 18px;
}

.route-switch-toolbar-line {
  width: 46%;
}

.route-switch-summary-title {
  width: 48%;
}

.route-switch-summary-value {
  width: 70%;
  height: 22px;
}

.route-switch-summary-extra {
  width: 44%;
}

.route-switch-main-title {
  width: 30%;
  height: 18px;
}

.route-switch-main-row {
  width: 92%;
}

.route-switch-main-row:nth-child(3) {
  width: 84%;
}

.route-switch-main-row:nth-child(4) {
  width: 96%;
}

.route-switch-main-row:nth-child(5) {
  width: 76%;
}

.route-switch-main-row:nth-child(6) {
  width: 88%;
}

.route-switch-main-row:nth-child(7) {
  width: 52%;
}

@keyframes route-switch-skeleton-loading {
  0% {
    background-position: 100% 50%;
  }

  100% {
    background-position: 0 50%;
  }
}

.password-lock-state {
  min-height: calc(100vh - 154px);
  display: flex;
  align-items: center;
  justify-content: center;
}

.password-lock-state :deep(.ant-result-title) {
  color: var(--juhe-fg);
  font-weight: 800;
}

@media (max-width: 991px) {
  .content {
    padding: 16px;
  }

  .route-switch-summary-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 560px) {
  .route-switch-summary-grid {
    grid-template-columns: 1fr;
  }
}

.route-view-host-hidden {
  display: none;
}
</style>
