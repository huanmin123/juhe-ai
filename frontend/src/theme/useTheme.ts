import { computed, ref, watch } from 'vue'

import { buildAntdTheme } from './antd'
import { applyThemeToDocument } from './applyTheme'
import { buildChartTheme } from './chart'
import {
  defaultThemeIdByScheme,
  defaultThemePreference,
  isThemePreference,
  THEME_STORAGE_KEY,
  themeRegistry
} from './registry'
import type { ThemeId, ThemePreference } from './types'

function getStorage(): Storage | undefined {
  if (typeof window === 'undefined') return undefined
  try {
    return window.localStorage
  } catch {
    return undefined
  }
}

export function resolveSystemDark(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  try {
    return window.matchMedia('(prefers-color-scheme: dark)').matches
  } catch {
    return false
  }
}

export function readThemePreference(): ThemePreference {
  const storage = getStorage()
  if (!storage) return defaultThemePreference
  try {
    const stored = storage.getItem(THEME_STORAGE_KEY)
    return isThemePreference(stored) ? stored : defaultThemePreference
  } catch {
    return defaultThemePreference
  }
}

function writeThemePreference(preference: ThemePreference): void {
  const storage = getStorage()
  if (!storage) return
  try {
    storage.setItem(THEME_STORAGE_KEY, preference)
  } catch {
    // 浏览器禁用本地存储时仍允许本次切换，只是不保留下次偏好。
  }
}

const preference = ref<ThemePreference>(readThemePreference())
const systemDark = ref(resolveSystemDark())

const resolvedThemeId = computed<ThemeId>(() =>
  preference.value === 'auto'
    ? defaultThemeIdByScheme[systemDark.value ? 'dark' : 'light']
    : preference.value
)
const activeTheme = computed(() => themeRegistry[resolvedThemeId.value])
const antdThemeConfig = computed(() => buildAntdTheme(activeTheme.value))
const chartTheme = computed(() => buildChartTheme(activeTheme.value))
const themeRevision = ref(0)

let initialized = false
let appliedThemeId: ThemeId | undefined
let mediaQuery: MediaQueryList | undefined
let mediaQueryListener: ((event: MediaQueryListEvent) => void) | undefined
let storageListener: ((event: StorageEvent) => void) | undefined
let stopWatcher: (() => void) | undefined

function applyResolvedTheme(): void {
  const nextThemeId = resolvedThemeId.value
  if (nextThemeId === appliedThemeId) return
  applyThemeToDocument(activeTheme.value)
  appliedThemeId = nextThemeId
  themeRevision.value += 1
}

export function setThemePreference(nextPreference: ThemePreference): void {
  const normalized = isThemePreference(nextPreference) ? nextPreference : defaultThemePreference
  if (normalized === preference.value) return
  preference.value = normalized
  if (normalized === 'auto') {
    systemDark.value = resolveSystemDark()
  }
  writeThemePreference(normalized)
}

function handleStorage(event: StorageEvent): void {
  if (event.key !== THEME_STORAGE_KEY && event.key !== null) return
  const storage = getStorage()
  if (event.storageArea && storage && event.storageArea !== storage) return
  const nextPreference = isThemePreference(event.newValue) ? event.newValue : defaultThemePreference
  preference.value = nextPreference
  if (nextPreference === 'auto') {
    systemDark.value = resolveSystemDark()
  }
}

function handleSystemPreferenceChange(event: MediaQueryListEvent): void {
  systemDark.value = event.matches
}

function removeListeners(): void {
  if (mediaQuery && mediaQueryListener) {
    if (typeof mediaQuery.removeEventListener === 'function') {
      mediaQuery.removeEventListener('change', mediaQueryListener)
    } else if (typeof mediaQuery.removeListener === 'function') {
      mediaQuery.removeListener(mediaQueryListener)
    }
  }
  if (typeof window !== 'undefined' && storageListener) {
    window.removeEventListener('storage', storageListener)
  }
  mediaQuery = undefined
  mediaQueryListener = undefined
  storageListener = undefined
  stopWatcher?.()
  stopWatcher = undefined
}

export function initTheme(): void {
  if (initialized) return
  initialized = true

  if (typeof window !== 'undefined') {
    systemDark.value = resolveSystemDark()
  }
  applyResolvedTheme()
  stopWatcher = watch(resolvedThemeId, applyResolvedTheme)

  if (typeof window === 'undefined') return

  if (typeof window.matchMedia === 'function') {
    mediaQuery = window.matchMedia('(prefers-color-scheme: dark)')
    mediaQueryListener = handleSystemPreferenceChange
    if (typeof mediaQuery.addEventListener === 'function') {
      mediaQuery.addEventListener('change', mediaQueryListener)
    } else if (typeof mediaQuery.addListener === 'function') {
      mediaQuery.addListener(mediaQueryListener)
    }
  }

  storageListener = handleStorage
  window.addEventListener('storage', storageListener)
}

// 仅供测试隔离使用：正式代码不调用，避免运行时误清监听后无法恢复。
export function resetThemeRuntimeForTests(): void {
  removeListeners()
  initialized = false
  appliedThemeId = undefined
}

export function useTheme() {
  return {
    preference,
    systemDark,
    resolvedThemeId,
    activeTheme,
    antdThemeConfig,
    chartTheme,
    themeRevision,
    setThemePreference,
    initTheme
  }
}

export { THEME_STORAGE_KEY }
