import type { ThemeDefinition } from '../types'

// 浅色基线：与改造前的 global.css / App.vue 视觉保持一致。
// 颜色令牌是唯一事实源，applyTheme 会把它们派生为 --juhe-*。
export const lightTheme: ThemeDefinition = {
  id: 'light',
  label: '浅色',
  colorScheme: 'light',
  tokens: {
    bg: '#f4f4f2',
    surface: '#ffffff',
    surfaceSoft: '#faf9f7',
    rail: '#fbfbfa',
    fg: '#22282b',
    fgSoft: '#3c4447',
    muted: '#6d7372',
    faint: '#a9aeac',
    border: 'rgba(34, 40, 43, 0.10)',
    borderSoft: 'rgba(34, 40, 43, 0.07)',
    borderStrong: 'rgba(34, 40, 43, 0.24)',
    hover: '#f6f8f7',

    accent: '#53696b',
    accentMid: '#758789',
    accentDeep: '#1d4952',
    primary: '#53696b',
    primaryHover: '#717778',
    primaryActive: '#324345',
    dangerFill: '#9d5547',
    dangerFillHover: '#8a493d',
    okFill: '#389e0d',
    warnFill: '#ad6800',
    accentSoft: '#edf1f0',
    accentSoftHover: '#e4eae8',
    coral: '#a6755e',
    ok: '#6f8f7a',
    warn: '#a98548',
    danger: '#9d5547',
    violet: '#7a6d8f',
    okStrong: '#3f9163',
    accentStrong: '#3f8fa0',
    violetStrong: '#7e68c2',

    okSoft: '#ebf0ec',
    warnSoft: '#f5f0e3',
    dangerSoft: '#f6ecea',
    violetSoft: '#eeeaf2',
    okLine: 'rgba(111, 143, 122, 0.38)',
    warnLine: 'rgba(169, 133, 72, 0.38)',
    dangerLine: 'rgba(157, 85, 71, 0.38)',
    violetLine: 'rgba(122, 109, 143, 0.38)',

    tagOpenai: '#2e6b66',
    tagAnthropic: '#a6755e',
    tagGemini: '#9a7333',
    tagMedia: '#5c5fa0',

    fgInvert: '#ffffff',
    primaryGrad: 'linear-gradient(135deg,#22282b,#53696b)',
    shadowCard: '0 10px 30px rgba(34, 40, 43, 0.05)',
    shadowPrimary: '0 8px 18px rgba(34, 40, 43, 0.16)',
    shadowRaised: '0 8px 20px rgba(34, 40, 43, 0.08)',
    shadowFloat: '0 24px 64px rgba(34, 40, 43, 0.18)',
    shadowDrawer: '18px 0 32px rgba(34, 40, 43, 0.20)',
    headerBg: 'rgba(244, 244, 242, 0.88)',
    overlaySoft: 'rgba(250, 249, 247, 0.96)',
    pageGlow: 'radial-gradient(46% 40% at 88% 0%, rgba(210, 220, 216, 0.35), transparent 55%)',
    emptyCardGrad: 'linear-gradient(180deg,#faf9f7 0%,#f2f3f0 100%)',
    scrollbar: 'rgba(60, 68, 70, 0.36)',
    scrollbarHover: 'rgba(60, 68, 70, 0.56)',
    focusRing: 'rgba(83, 105, 107, 0.12)',

    latencyGood: '#10b981',
    latencyGoodText: '#059669',
    latencyWarn: '#fbbf24',
    latencyWarnText: '#d97706',
    latencySlow: '#f97316',
    latencySlowText: '#ea580c',
    latencyCritical: '#ef4444',
    latencyCriticalText: '#dc2626',
    latencyCompactionLight: '#d8b4fe',
    latencyCompactionGood: '#c084fc',
    latencyCompactionWarn: '#a855f7',
    latencyCompactionSlow: '#9333ea',
    latencyCompactionCritical: '#7e22ce'
  },
  chart: {
    palette: [
      '#53696b',
      '#a98548',
      '#6f8f7a',
      '#7a6d8f',
      '#9d5547',
      '#758789',
      '#93a39c',
      '#c2b28c',
      '#b58f85',
      '#8b9db3',
      '#a4a5a0',
      '#a87d92'
    ],
    semantic: {
      danger: '#9d5547',
      warning: '#a98548',
      emphasis: '#425558'
    },
    neutral: {
      axisLabel: '#6d7372',
      axisLine: '#d9d8d4',
      splitLine: '#eceae6',
      labelStrong: '#3c4447'
    },
    tooltip: {
      backgroundColor: '#ffffff',
      borderColor: '#e8e7e3',
      textColor: '#22282b'
    },
    legendText: '#3c4447'
  }
}
