import { describe, expect, it } from 'vitest'

import {
  defaultThemeIdByScheme,
  defaultThemePreference,
  isThemeId,
  isThemePreference,
  themeList,
  themeRegistry
} from './registry'

describe('theme registry', () => {
  it('registers light/dark with unique ids and complete metadata', () => {
    expect(themeList.map((theme) => theme.id)).toEqual(['light', 'dark'])
    expect(themeList.every((theme) => theme.label.length > 0)).toBe(true)
    expect(new Set(themeList.map((theme) => theme.id)).size).toBe(themeList.length)
    expect(Object.keys(themeRegistry).sort()).toEqual(['dark', 'light'])
  })

  it('never registers the reserved auto preference as a theme id', () => {
    expect(themeList.some((theme) => theme.id === 'auto')).toBe(false)
    expect(isThemeId('auto')).toBe(false)
  })

  it('maps both color schemes to a registered theme', () => {
    expect(defaultThemeIdByScheme.light).toBe('light')
    expect(defaultThemeIdByScheme.dark).toBe('dark')
    for (const scheme of ['light', 'dark'] as const) {
      expect(themeRegistry[defaultThemeIdByScheme[scheme]].colorScheme).toBe(scheme)
    }
  })

  it('validates preferences and ids at runtime', () => {
    expect(defaultThemePreference).toBe('auto')
    expect(isThemePreference('auto')).toBe(true)
    expect(isThemePreference('light')).toBe(true)
    expect(isThemePreference('dark')).toBe(true)
    expect(isThemePreference('missing')).toBe(false)
    expect(isThemePreference(null)).toBe(false)
    expect(isThemePreference(1)).toBe(false)
    expect(isThemeId('toString')).toBe(false)
  })
})
