import { theme } from 'ant-design-vue'
import type { ThemeConfig } from 'ant-design-vue/es/config-provider/context'

import type { ThemeDefinition } from './types'

const FONT_FAMILY = '"Helvetica Neue","PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif'

// AntD 4.2.6：colorPrimary/colorInfo/colorSuccess/colorWarning/colorError 是 seed，
// 组件最终拿到的是色板 palette[6]；需要精确值时必须显式覆盖 map/alias token。
// 这里只覆盖有明确落点的 token，浅色保持改造前 AntD 的派生结果。
export function buildAntdTheme(definition: ThemeDefinition): ThemeConfig {
  const { tokens, colorScheme } = definition
  const dark = colorScheme === 'dark'

  return {
    algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
    token: {
      colorPrimary: tokens.primary,
      colorPrimaryHover: tokens.primaryHover,
      colorPrimaryActive: tokens.primaryActive,
      colorInfo: tokens.accent,
      colorLink: tokens.accent,
      colorLinkHover: dark ? tokens.accentMid : tokens.accentDeep,
      colorLinkActive: dark ? tokens.accent : tokens.accentDeep,
      colorTextBase: tokens.fg,
      colorBgBase: dark ? tokens.bg : tokens.surface,
      colorBgLayout: tokens.bg,
      colorBgContainer: tokens.surface,
      colorSuccess: tokens.ok,
      colorWarning: tokens.warn,
      colorError: tokens.danger,
      controlItemBgActive: tokens.accentSoft,
      controlItemBgActiveHover: tokens.accentSoftHover,
      controlItemBgHover: tokens.hover,
      borderRadius: 10,
      fontFamily: FONT_FAMILY,
      ...(dark
        ? {
            colorPrimaryBorder: tokens.accent,
            colorPrimaryBorderHover: tokens.accentMid,
            colorText: tokens.fg,
            colorTextSecondary: tokens.fgSoft,
            colorTextTertiary: tokens.muted,
            colorTextQuaternary: tokens.faint,
            // placeholder 是正文文本；faint 在 elevated 仅 3.34:1，单独抬到 muted。
            // Quaternary 继续供 Switch 轨道/Select 图标，不能整体抬高。
            colorTextPlaceholder: tokens.muted
          }
        : {})
    }
  }
}
