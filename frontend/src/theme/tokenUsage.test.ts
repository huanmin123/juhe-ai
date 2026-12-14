import { readdirSync, readFileSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

import { buildCssVars } from './applyTheme'
import { lightTheme } from './themes/light'

const SRC_DIR = resolve(process.cwd(), 'src')
// 与 global.css 的静态非颜色令牌保持同步；颜色令牌一律由 ThemeTokens 派生。
const NON_COLOR_TOKENS = new Set([
  '--juhe-radius',
  '--juhe-radius-sm',
  '--juhe-font-display',
  '--juhe-font-body',
  '--juhe-font-mono'
])
const RETIRED_TOKEN_REFS = [
  '--juhe-soft',
  '--juhe-bg-soft',
  '--juhe-text-secondary',
  '--juhe-surface-muted'
]

function collectSourceFiles(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const filePath = join(directory, entry.name)
    if (entry.isDirectory()) {
      if (['node_modules', 'dist', 'coverage', 'coverage-theme'].includes(entry.name)) return []
      return collectSourceFiles(filePath)
    }
    if (!/\.(vue|css|ts)$/.test(entry.name) || entry.name.endsWith('.test.ts')) return []
    const relativePath = relative(SRC_DIR, filePath).replaceAll('\\', '/')
    return relativePath.startsWith('scripts/') ? [] : [filePath]
  })
}

function collectTokenRefs(): Map<string, string[]> {
  const refs = new Map<string, string[]>()
  for (const filePath of collectSourceFiles(SRC_DIR)) {
    const source = readFileSync(filePath, 'utf8')
    for (const match of source.matchAll(/var\(\s*(--juhe-[a-z0-9-]+)/g)) {
      const token = match[1]
      const relativePath = relative(SRC_DIR, filePath).replaceAll('\\', '/')
      const files = refs.get(token) ?? []
      if (!files.includes(relativePath)) files.push(relativePath)
      refs.set(token, files)
    }
  }
  return refs
}

describe('theme token usage', () => {
  it('only references tokens defined by ThemeTokens or the static non-color set', () => {
    const allowed = new Set([...Object.keys(buildCssVars(lightTheme.tokens)), ...NON_COLOR_TOKENS])
    const undefinedRefs = [...collectTokenRefs()]
      .filter(([token]) => !allowed.has(token))
      .map(([token, files]) => `${token} (${files.join(', ')})`)
      .sort()

    expect(undefinedRefs).toEqual([])
  })

  it('has no references to retired layout-specific tokens', () => {
    const refs = collectTokenRefs()
    const retiredRefs = RETIRED_TOKEN_REFS.filter((token) => refs.has(token))

    expect(retiredRefs).toEqual([])
  })
})
