import { describe, expect, it } from 'vitest'

import { darkTheme } from './themes/dark'
import { lightTheme } from './themes/light'

type Rgb = [number, number, number]

function parseColor(value: string): Rgb {
  const hex = value.trim().replace('#', '')
  if (/^[0-9a-f]{6}$/i.test(hex)) {
    return [parseInt(hex.slice(0, 2), 16), parseInt(hex.slice(2, 4), 16), parseInt(hex.slice(4, 6), 16)]
  }
  if (/^[0-9a-f]{3}$/i.test(hex)) {
    return hex.split('').map((part) => parseInt(`${part}${part}`, 16)) as Rgb
  }
  const match = value.match(/^rgba?\(\s*([\d.]+)[ ,]+([\d.]+)[ ,]+([\d.]+)/i)
  if (!match) throw new Error(`unsupported color: ${value}`)
  return [Number(match[1]), Number(match[2]), Number(match[3])]
}

function relativeLuminance(color: Rgb): number {
  const [r, g, b] = color.map((channel) => {
    const value = channel / 255
    return value <= 0.03928 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(first: string, second: string): number {
  const a = relativeLuminance(parseColor(first))
  const b = relativeLuminance(parseColor(second))
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
}

function blend(foreground: string, background: string, alpha: number): string {
  const fg = parseColor(foreground)
  const bg = parseColor(background)
  const channels = fg.map((channel, index) => Math.round(channel * alpha + bg[index] * (1 - alpha)))
  return `#${channels.map((channel) => channel.toString(16).padStart(2, '0')).join('')}`
}

const darkElevated = '#33393e'

describe('text contrast', () => {
  it('keeps light body tiers readable on white surfaces', () => {
    for (const token of [lightTheme.tokens.fg, lightTheme.tokens.fgSoft, lightTheme.tokens.muted]) {
      expect(contrast(token, '#ffffff')).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('keeps dark body tiers readable on surface and elevated surfaces', () => {
    for (const token of [darkTheme.tokens.fg, darkTheme.tokens.fgSoft, darkTheme.tokens.muted]) {
      expect(contrast(token, darkTheme.tokens.surface)).toBeGreaterThanOrEqual(4.5)
      expect(contrast(token, darkElevated)).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('keeps dark danger text readable on elevated surfaces', () => {
    expect(contrast(darkTheme.tokens.danger, darkElevated)).toBeGreaterThanOrEqual(4.5)
  })

  it('limits faint to surface-level decoration', () => {
    expect(contrast(darkTheme.tokens.faint, darkTheme.tokens.surface)).toBeGreaterThanOrEqual(4.5)
    expect(contrast(darkTheme.tokens.faint, darkElevated)).toBeLessThan(4.5)
  })

  it('keeps brand protocol tags readable on their own tinted elevated background', () => {
    for (const tag of [
      darkTheme.tokens.tagOpenai,
      darkTheme.tokens.tagAnthropic,
      darkTheme.tokens.tagGemini,
      darkTheme.tokens.tagMedia
    ]) {
      expect(contrast(tag, blend(tag, darkElevated, 0.13))).toBeGreaterThanOrEqual(4.5)
    }
  })
})

describe('chart and solid fill contrast', () => {
  it('keeps every dark chart palette color visible on the card surface', () => {
    for (const color of darkTheme.chart.palette) {
      expect(contrast(color, darkTheme.tokens.surface)).toBeGreaterThanOrEqual(3)
    }
  })

  it('keeps glyphs on solid status fills above the graphic threshold', () => {
    expect(contrast('#ffffff', darkTheme.tokens.dangerFill)).toBeGreaterThanOrEqual(4.5)
    expect(contrast('#ffffff', darkTheme.tokens.okFill)).toBeGreaterThanOrEqual(3)
    expect(contrast('#ffffff', darkTheme.tokens.warnFill)).toBeGreaterThanOrEqual(3)
  })

  it('keeps primary fill glyphs readable', () => {
    expect(contrast('#ffffff', darkTheme.tokens.primary)).toBeGreaterThanOrEqual(4.5)
    expect(contrast('#ffffff', lightTheme.tokens.primary)).toBeGreaterThanOrEqual(4.5)
  })
})
