import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { readThemePreference, resetThemeRuntimeForTests, resolveSystemDark, setThemePreference, initTheme, useTheme } from './useTheme'
import type { ThemePreference } from './types'

const mediaListeners = new Set<(event: MediaQueryListEvent) => void>()
let systemDark = false

function installMatchMedia(): void {
  const query = {
    get matches() {
      return systemDark
    },
    media: '(prefers-color-scheme: dark)',
    onchange: null,
    addEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      mediaListeners.add(listener)
    },
    removeEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      mediaListeners.delete(listener)
    },
    addListener: (listener: (event: MediaQueryListEvent) => void) => mediaListeners.add(listener),
    removeListener: (listener: (event: MediaQueryListEvent) => void) => mediaListeners.delete(listener),
    dispatchEvent: () => true
  }
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    writable: true,
    value: vi.fn(() => query)
  })
}

function emitSystemChange(matches: boolean): void {
  systemDark = matches
  const event = { matches } as MediaQueryListEvent
  for (const listener of [...mediaListeners]) listener(event)
}

const theme = useTheme()

afterEach(() => {
  vi.unstubAllGlobals()
})

beforeEach(() => {
  resetThemeRuntimeForTests()
  mediaListeners.clear()
  systemDark = false
  installMatchMedia()
  window.localStorage.clear()
  theme.preference.value = 'auto'
  theme.systemDark.value = false
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.removeAttribute('data-color-scheme')
})

describe('theme preference resolution', () => {
  it('defaults to auto and follows the system scheme', async () => {
    initTheme()
    expect(theme.resolvedThemeId.value).toBe('light')
    systemDark = true
    emitSystemChange(true)
    await nextTick()
    expect(theme.resolvedThemeId.value).toBe('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(document.documentElement.dataset.colorScheme).toBe('dark')
    expect(theme.themeRevision.value).toBeGreaterThanOrEqual(2)
  })

  it('persists an explicit theme and ignores system changes', async () => {
    initTheme()
    setThemePreference('dark')
    await nextTick()
    expect(window.localStorage.getItem('juhe-ai:color-scheme')).toBe('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    emitSystemChange(false)
    await nextTick()
    expect(theme.resolvedThemeId.value).toBe('dark')
  })

  it('switching back to auto re-reads the current system scheme', async () => {
    systemDark = true
    initTheme()
    setThemePreference('light')
    await nextTick()
    expect(theme.resolvedThemeId.value).toBe('light')
    setThemePreference('auto')
    await nextTick()
    expect(theme.resolvedThemeId.value).toBe('dark')
    expect(window.localStorage.getItem('juhe-ai:color-scheme')).toBe('auto')
  })

  it('treats the same preference as a no-op', () => {
    initTheme()
    setThemePreference('auto')
    expect(window.localStorage.length).toBe(0)
  })

  it('accepts storage events from another tab without writing back', async () => {
    initTheme()
    const event = new StorageEvent('storage', {
      key: 'juhe-ai:color-scheme',
      newValue: 'dark',
      storageArea: window.localStorage
    })
    window.dispatchEvent(event)
    await nextTick()
    expect(theme.preference.value).toBe('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(window.localStorage.getItem('juhe-ai:color-scheme')).toBeNull()
    window.dispatchEvent(new StorageEvent('storage', { key: 'unrelated', newValue: 'x' }))
    expect(theme.preference.value).toBe('dark')
  })

  it('falls back to auto for invalid storage values and clears', async () => {
    window.localStorage.setItem('juhe-ai:color-scheme', 'magic')
    initTheme()
    expect(theme.preference.value).toBe('auto')
    window.localStorage.setItem('juhe-ai:color-scheme', 'dark')
    window.dispatchEvent(new StorageEvent('storage', {
      key: 'juhe-ai:color-scheme',
      newValue: 'not-a-theme',
      storageArea: window.localStorage
    }))
    await nextTick()
    expect(theme.preference.value).toBe('auto')
  })

  it('is idempotent when initTheme is called twice', () => {
    initTheme()
    const revision = theme.themeRevision.value
    initTheme()
    expect(theme.themeRevision.value).toBe(revision)
  })

  it('normalizes an invalid explicit preference back to auto', async () => {
    initTheme()
    setThemePreference('dark')
    await nextTick()
    setThemePreference('magic' as ThemePreference)
    await nextTick()
    expect(theme.preference.value).toBe('auto')
    expect(window.localStorage.getItem('juhe-ai:color-scheme')).toBe('auto')
  })

  it('ignores storage events from a different storage area', async () => {
    initTheme()
    setThemePreference('light')
    await nextTick()
    const foreignStorage = { getItem: () => null } as unknown as Storage
    window.dispatchEvent(new StorageEvent('storage', {
      key: 'juhe-ai:color-scheme',
      newValue: 'dark',
      storageArea: foreignStorage
    }))
    await nextTick()
    expect(theme.preference.value).toBe('light')
  })

  it('supports the legacy media query listener API', () => {
    const addListener = vi.fn()
    const removeListener = vi.fn()
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: () => ({
        matches: false,
        media: '(prefers-color-scheme: dark)',
        onchange: null,
        addListener,
        removeListener,
        dispatchEvent: () => true
      })
    })

    initTheme()
    expect(addListener).toHaveBeenCalledTimes(1)
    resetThemeRuntimeForTests()
    expect(removeListener).toHaveBeenCalledTimes(1)
  })

  it('falls back to auto when storage reads throw', () => {
    const spy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    try {
      expect(readThemePreference()).toBe('auto')
    } finally {
      spy.mockRestore()
    }
  })

  it('keeps switching in memory when localStorage is unavailable', async () => {
    initTheme()
    vi.stubGlobal('window', Object.defineProperty({}, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('blocked')
      }
    }))

    expect(readThemePreference()).toBe('auto')
    setThemePreference('dark')
    await nextTick()
    expect(theme.preference.value).toBe('dark')
  })

  it('keeps switching in memory when storage writes throw', async () => {
    initTheme()
    const setItem = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    try {
      setThemePreference('dark')
      await nextTick()
      expect(theme.preference.value).toBe('dark')
    } finally {
      setItem.mockRestore()
    }
  })
})

describe('resolveSystemDark', () => {
  it('returns false when matchMedia is unavailable or throws', () => {
    Object.defineProperty(window, 'matchMedia', { configurable: true, writable: true, value: undefined })
    expect(resolveSystemDark()).toBe(false)
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: () => {
        throw new Error('blocked')
      }
    })
    expect(resolveSystemDark()).toBe(false)
  })
})
