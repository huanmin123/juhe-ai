import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { applyThemeToDocument, buildCssVars, cssVarName } from './applyTheme'
import { darkTheme } from './themes/dark'
import { lightTheme } from './themes/light'

beforeEach(() => {
  const root = document.documentElement
  for (const name of Array.from(root.style)) {
    root.style.removeProperty(name)
  }
  root.removeAttribute('data-theme')
  root.removeAttribute('data-color-scheme')
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('buildCssVars / cssVarName', () => {
  it('converts camelCase token keys into --juhe-* names', () => {
    expect(cssVarName('accentSoft')).toBe('--juhe-accent-soft')
    expect(cssVarName('latencyGoodText')).toBe('--juhe-latency-good-text')
    expect(cssVarName('bg')).toBe('--juhe-bg')
  })

  it('emits every token exactly once', () => {
    const vars = buildCssVars(lightTheme.tokens)
    const names = Object.keys(vars)
    expect(names).toHaveLength(Object.keys(lightTheme.tokens).length)
    expect(vars['--juhe-tag-openai']).toBe('#2e6b66')
    expect(vars['--juhe-primary-grad']).toContain('linear-gradient')
  })
})

describe('applyThemeToDocument', () => {
  it('writes DOM hooks and theme variables', () => {
    applyThemeToDocument(darkTheme)
    const root = document.documentElement
    expect(root.dataset.theme).toBe('dark')
    expect(root.dataset.colorScheme).toBe('dark')
    expect(root.style.colorScheme).toBe('dark')
    expect(root.style.getPropertyValue('--juhe-bg')).toBe('#171a1c')
    expect(root.style.getPropertyValue('--juhe-fg')).toBe('#e7eae8')
    expect(root.style.getPropertyValue('--juhe-tag-media')).toBe('#c3c5ec')
  })

  it('removes the previous theme token set and boot inline background/color', () => {
    const root = document.documentElement
    root.style.backgroundColor = '#123456'
    root.style.color = '#abcdef'
    applyThemeToDocument(darkTheme)
    expect(root.style.backgroundColor).toBe('')
    expect(root.style.color).toBe('')
    applyThemeToDocument(lightTheme)
    expect(root.dataset.theme).toBe('light')
    expect(root.dataset.colorScheme).toBe('light')
    expect(root.style.colorScheme).toBe('light')
    expect(root.style.getPropertyValue('--juhe-bg')).toBe('#f4f4f2')
    expect(root.style.getPropertyValue('--juhe-tag-media')).toBe('#5c5fa0')
  })

  it('is a no-op without a document (SSR / worker)', () => {
    vi.stubGlobal('document', undefined)

    expect(() => applyThemeToDocument(darkTheme)).not.toThrow()
  })

  it('does not remove theme-independent tokens managed by global.css', () => {
    const root = document.documentElement
    root.style.setProperty('--juhe-radius', '12px')
    root.style.setProperty('--juhe-font-mono', 'monospace')
    applyThemeToDocument(lightTheme)
    applyThemeToDocument(darkTheme)
    expect(root.style.getPropertyValue('--juhe-radius')).toBe('12px')
    expect(root.style.getPropertyValue('--juhe-font-mono')).toBe('monospace')
  })
})
