import { theme as antdTheme } from 'ant-design-vue'
import { describe, expect, it } from 'vitest'

import { getComputedToken } from 'ant-design-vue/es/_util/cssinjs/hooks/useCacheToken'
import formatToken from 'ant-design-vue/es/theme/util/alias'

import { buildAntdTheme } from './antd'
import { darkTheme } from './themes/dark'
import { lightTheme } from './themes/light'
import type { ThemeDefinition } from './types'

function finalTokens(definition: ThemeDefinition): Record<string, string | number> {
  const config = buildAntdTheme(definition)
  const algorithm = config.algorithm as unknown as (seed: Record<string, unknown>) => Record<string, unknown>
  const seed = { ...antdTheme.defaultSeed, ...config.token }
  return getComputedToken(
    seed as never,
    { override: config.token },
    { getDerivativeToken: algorithm } as never,
    formatToken
  ) as Record<string, string | number>
}

describe('buildAntdTheme', () => {
  it('maps the shared tokens for light without inventing a second palette', () => {
    const config = buildAntdTheme(lightTheme)
    expect(config.algorithm).toBeTypeOf('function')
    expect(config.token).toMatchObject({
      colorPrimary: '#53696b',
      colorPrimaryHover: '#717778',
      colorPrimaryActive: '#324345',
      colorInfo: '#53696b',
      colorLink: '#53696b',
      colorLinkHover: '#1d4952',
      colorLinkActive: '#1d4952',
      colorTextBase: '#22282b',
      colorBgBase: '#ffffff',
      colorBgLayout: '#f4f4f2',
      colorBgContainer: '#ffffff',
      controlItemBgActive: '#edf1f0',
      controlItemBgActiveHover: '#e4eae8',
      controlItemBgHover: '#f6f8f7',
      borderRadius: 10
    })
  })

  it('maps dark text, link and control aliases after formatToken', () => {
    const tokens = finalTokens(darkTheme)
    expect(tokens.colorPrimary).toBe('#434644')
    expect(tokens.colorPrimaryHover).toBe('#585c5a')
    expect(tokens.colorPrimaryActive).toBe('#3f4241')
    expect(tokens.colorError).toBe('#c67878')
    expect(tokens.colorPrimaryBorder).toBe('#b0b3b2')
    expect(tokens.colorPrimaryBorderHover).toBe('#bcbfbe')
    expect(tokens.colorBgBase).toBe('#171a1c')
    expect(tokens.colorBgLayout).toBe('#171a1c')
    expect(tokens.colorBgContainer).toBe('#1f2325')
    expect(tokens.colorBgElevated).toBe('#33393e')
    expect(tokens.colorLink).toBe('#b0b3b2')
    expect(tokens.colorLinkHover).toBe('#bcbfbe')
    expect(tokens.colorLinkActive).toBe('#b0b3b2')
    expect(tokens.controlItemBgActive).toBe('#2b2d2c')
    expect(tokens.controlItemBgActiveHover).toBe('#2b2d2c')
    expect(tokens.controlItemBgHover).toBe('rgba(231, 234, 232, 0.06)')
    expect(tokens.colorText).toBe('#e7eae8')
    expect(tokens.colorTextSecondary).toBe('#c6cdc9')
    expect(tokens.colorTextTertiary).toBe('#9aa39f')
    expect(tokens.colorTextQuaternary).toBe('#828b87')
    expect(tokens.colorTextPlaceholder).toBe('#9aa39f')
  })

  it('keeps light control aliases at the pre-change values after formatToken', () => {
    const tokens = finalTokens(lightTheme)
    expect(tokens.colorBgContainer).toBe('#ffffff')
    expect(tokens.colorLink).toBe('#53696b')
    expect(tokens.colorLinkHover).toBe('#1d4952')
    expect(tokens.colorLinkActive).toBe('#1d4952')
    expect(tokens.controlItemBgActive).toBe('#edf1f0')
    expect(tokens.controlItemBgActiveHover).toBe('#e4eae8')
    expect(tokens.controlItemBgHover).toBe('#f6f8f7')
  })
})
