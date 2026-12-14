export type ThemeColorScheme = 'light' | 'dark'

export type ThemeId = string

export type ThemePreference = 'auto' | ThemeId

export interface ThemeTokens {
  // 页面/表面/文字/边框
  bg: string
  surface: string
  surfaceSoft: string
  rail: string
  fg: string
  fgSoft: string
  muted: string
  faint: string
  border: string
  borderSoft: string
  borderStrong: string
  hover: string

  // 主色与语义色
  accent: string
  accentMid: string
  accentDeep: string
  primary: string
  primaryHover: string
  primaryActive: string
  dangerFill: string
  dangerFillHover: string
  okFill: string
  warnFill: string
  accentSoft: string
  accentSoftHover: string
  coral: string
  ok: string
  warn: string
  danger: string
  violet: string
  okStrong: string
  accentStrong: string
  violetStrong: string

  // 语义洗底/浅边
  okSoft: string
  warnSoft: string
  dangerSoft: string
  violetSoft: string
  okLine: string
  warnLine: string
  dangerLine: string
  violetLine: string

  // 协议识别色（账户列表 type-tag-*）
  tagOpenai: string
  tagAnthropic: string
  tagGemini: string
  tagMedia: string

  // 布局/装饰
  fgInvert: string
  primaryGrad: string
  shadowCard: string
  shadowPrimary: string
  shadowRaised: string
  shadowFloat: string
  shadowDrawer: string
  headerBg: string
  overlaySoft: string
  pageGlow: string
  emptyCardGrad: string
  scrollbar: string
  scrollbarHover: string
  focusRing: string

  // 延迟健康度分档（条色沿用 sub2api 对照口径；-text 用于小字对比度）
  latencyGood: string
  latencyGoodText: string
  latencyWarn: string
  latencyWarnText: string
  latencySlow: string
  latencySlowText: string
  latencyCritical: string
  latencyCriticalText: string
  latencyCompactionLight: string
  latencyCompactionGood: string
  latencyCompactionWarn: string
  latencyCompactionSlow: string
  latencyCompactionCritical: string
}

export interface AppChartTheme {
  palette: readonly string[]
  semantic: { danger: string; warning: string; emphasis: string }
  neutral: { axisLabel: string; axisLine: string; splitLine: string; labelStrong: string }
  tooltip: { backgroundColor: string; borderColor: string; textColor: string }
  legendText: string
}

export interface ThemeDefinition {
  id: ThemeId
  label: string
  colorScheme: ThemeColorScheme
  tokens: ThemeTokens
  chart: AppChartTheme
}
