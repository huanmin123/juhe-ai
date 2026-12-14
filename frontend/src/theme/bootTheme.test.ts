import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { describe, expect, it } from 'vitest'

import { THEME_STORAGE_KEY, themeList } from './registry'

const html = readFileSync(resolve(process.cwd(), 'index.html'), 'utf8')

interface BootThemeEntry {
  colorScheme: string
  bg: string
  fg: string
}

function readBootThemes(): Record<string, BootThemeEntry> {
  const block = html.match(/var themes = \{([\s\S]*?)\n\s{8}\}/)
  expect(block, 'index.html 缺少首屏主题查表').not.toBeNull()
  const entries: Record<string, BootThemeEntry> = {}
  const pattern = /(\w[\w-]*):\s*\{\s*colorScheme:\s*'([^']+)',\s*bg:\s*'([^']+)',\s*fg:\s*'([^']+)'\s*\}/g
  for (const match of block![1].matchAll(pattern)) {
    entries[match[1]] = { colorScheme: match[2], bg: match[3], fg: match[4] }
  }
  return entries
}

describe('index.html boot theme', () => {
  it('uses the same storage key as the runtime', () => {
    expect(html).toContain(`var THEME_KEY = '${THEME_STORAGE_KEY}'`)
  })

  it('contains an entry for every registered theme', () => {
    const entries = readBootThemes()
    expect(Object.keys(entries).sort()).toEqual(themeList.map((theme) => theme.id).sort())
  })

  it('keeps colorScheme/bg/fg in sync with the theme definitions', () => {
    const entries = readBootThemes()
    for (const theme of themeList) {
      expect(entries[theme.id]).toEqual({
        colorScheme: theme.colorScheme,
        bg: theme.tokens.bg,
        fg: theme.tokens.fg
      })
    }
  })

  it('never registers the reserved auto preference as a boot theme', () => {
    expect(readBootThemes().auto).toBeUndefined()
  })
})
