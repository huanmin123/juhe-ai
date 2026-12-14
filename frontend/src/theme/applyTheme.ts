import type { ThemeDefinition, ThemeTokens } from './types'

const COLOR_TOKEN_NAMES = new Set<string>()

function toKebabCase(value: string): string {
  return value.replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`)
}

export function cssVarName(token: keyof ThemeTokens): string {
  return `--juhe-${toKebabCase(token)}`
}

export function buildCssVars(tokens: ThemeTokens): Record<string, string> {
  const vars: Record<string, string> = {}
  for (const [name, value] of Object.entries(tokens)) {
    vars[cssVarName(name as keyof ThemeTokens)] = value
  }
  return vars
}

// 记录上一主题写过的变量名，切换时先删旧键再写新键；
// 不删除 --juhe-radius / --juhe-font-* 等 global.css 的静态令牌。
export function applyThemeToDocument(definition: ThemeDefinition): void {
  if (typeof document === 'undefined') return
  const root = document.documentElement

  for (const name of COLOR_TOKEN_NAMES) {
    root.style.removeProperty(name)
  }
  COLOR_TOKEN_NAMES.clear()

  const vars = buildCssVars(definition.tokens)
  for (const [name, value] of Object.entries(vars)) {
    root.style.setProperty(name, value)
    COLOR_TOKEN_NAMES.add(name)
  }

  root.dataset.theme = definition.id
  root.dataset.colorScheme = definition.colorScheme
  root.style.colorScheme = definition.colorScheme

  // 首屏内联脚本只写背景/文字内联值；变量接管后清掉，避免切换主题残留旧色。
  root.style.removeProperty('background-color')
  root.style.removeProperty('color')
}
