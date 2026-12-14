import type { ThemeDefinition } from '../types'

// 深色主题：令牌值按设计 §5.2 的对比度裁决落地。
// AntD 组件看到的最终 token 由 darkAlgorithm 派生，可能与这里的 CSS 令牌相差一档。
export const darkTheme: ThemeDefinition = {
  id: 'dark',
  label: '深色',
  colorScheme: 'dark',
  tokens: {
    bg: '#171a1c',
    surface: '#1f2325',
    surfaceSoft: '#24282a',
    rail: '#1b1e20',
    fg: '#e7eae8',
    fgSoft: '#c6cdc9',
    muted: '#9aa39f',
    faint: '#828b87',
    border: 'rgba(231, 234, 232, 0.10)',
    borderSoft: 'rgba(231, 234, 232, 0.07)',
    borderStrong: 'rgba(231, 234, 232, 0.24)',
    hover: 'rgba(231, 234, 232, 0.06)',

    accent: '#b0b3b2',
    accentMid: '#bcbfbe',
    accentDeep: '#b0b3b2',
    primary: '#4b4f4d',
    primaryHover: '#585c5a',
    primaryActive: '#3f4241',
    dangerFill: '#b04a4a',
    dangerFillHover: '#9e4141',
    okFill: '#3f9163',
    warnFill: '#9a7333',
    accentSoft: '#2b2d2c',
    accentSoftHover: '#2b2d2c',
    coral: '#c08d77',
    ok: '#8fb59a',
    warn: '#c4a269',
    danger: '#e58a8a',
    violet: '#a294bd',
    okStrong: '#6fbf8d',
    accentStrong: '#d2d4d3',
    violetStrong: '#b09ad8',

    okSoft: '#232f28',
    warnSoft: '#302a20',
    dangerSoft: '#332020',
    violetSoft: '#292432',
    okLine: 'rgba(143, 181, 154, 0.38)',
    warnLine: 'rgba(196, 162, 105, 0.38)',
    dangerLine: 'rgba(229, 138, 138, 0.38)',
    violetLine: 'rgba(162, 148, 189, 0.38)',

    tagOpenai: '#a8d9d4',
    tagAnthropic: '#e6b8a3',
    tagGemini: '#e0c58e',
    tagMedia: '#c3c5ec',

    fgInvert: '#ffffff',
    primaryGrad: 'linear-gradient(135deg,#2b2d2c,#4b4f4d)',
    shadowCard: '0 10px 30px rgba(0, 0, 0, 0.35)',
    shadowPrimary: '0 8px 18px rgba(0, 0, 0, 0.45)',
    shadowRaised: '0 8px 20px rgba(0, 0, 0, 0.32)',
    shadowFloat: '0 24px 64px rgba(0, 0, 0, 0.55)',
    shadowDrawer: '18px 0 32px rgba(0, 0, 0, 0.55)',
    headerBg: 'rgba(23, 26, 28, 0.88)',
    overlaySoft: 'rgba(31, 35, 37, 0.96)',
    pageGlow: 'radial-gradient(46% 40% at 88% 0%, rgba(62, 64, 63, 0.35), transparent 55%)',
    emptyCardGrad: 'linear-gradient(180deg,#1f2325 0%,#1b1f21 100%)',
    scrollbar: 'rgba(200, 206, 202, 0.32)',
    scrollbarHover: 'rgba(200, 206, 202, 0.48)',
    focusRing: 'rgba(176, 179, 178, 0.20)',

    // 条色沿用 sub2api 对照口径；-text 档提亮到 400 档，保证暗底小字对比度。
    latencyGood: '#10b981',
    latencyGoodText: '#34d399',
    latencyWarn: '#fbbf24',
    latencyWarnText: '#fbbf24',
    latencySlow: '#f97316',
    latencySlowText: '#fb923c',
    latencyCritical: '#ef4444',
    latencyCriticalText: '#f87171',
    latencyCompactionLight: '#d8b4fe',
    latencyCompactionGood: '#c084fc',
    latencyCompactionWarn: '#a855f7',
    latencyCompactionSlow: '#9333ea',
    latencyCompactionCritical: '#7e22ce'
  },
  chart: {
    palette: [
      '#9fb3b4',
      '#d0b37a',
      '#9fc0a9',
      '#b4a6c9',
      '#c98f7f',
      '#a8b8ba',
      '#b7c6bf',
      '#d6c9a8',
      '#d0aaa1',
      '#aebfd1',
      '#c2c3be',
      '#c9a8b8'
    ],
    semantic: {
      danger: '#d97b7b',
      warning: '#c4a269',
      emphasis: '#a9c0c0'
    },
    neutral: {
      axisLabel: '#a9b1ae',
      axisLine: '#3a4143',
      splitLine: '#2b3133',
      labelStrong: '#d6dbd8'
    },
    tooltip: {
      backgroundColor: '#24282a',
      borderColor: '#3a4143',
      textColor: '#e7eae8'
    },
    legendText: '#c6cdc9'
  }
}
