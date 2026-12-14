import { darkTheme } from './themes/dark'
import { lightTheme } from './themes/light'
import type { ThemeColorScheme, ThemeDefinition, ThemeId } from './types'

export const themeList: readonly ThemeDefinition[] = [lightTheme, darkTheme]

export const themeRegistry: Readonly<Record<ThemeId, ThemeDefinition>> = Object.freeze(
  Object.fromEntries(themeList.map((definition) => [definition.id, definition]))
)

export const defaultThemeIdByScheme: Readonly<Record<ThemeColorScheme, ThemeId>> = Object.freeze({
  light: lightTheme.id,
  dark: darkTheme.id
})

export const defaultThemePreference = 'auto' as const

export const THEME_STORAGE_KEY = 'juhe-ai:color-scheme'

export const RESERVED_THEME_PREFERENCE = 'auto' as const

export function isThemeId(value: unknown): value is ThemeId {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(themeRegistry, value)
}

export function isThemePreference(value: unknown): value is 'auto' | ThemeId {
  return value === RESERVED_THEME_PREFERENCE || isThemeId(value)
}
