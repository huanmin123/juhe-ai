import { HighlightStyle, syntaxHighlighting } from '@codemirror/language'
import { EditorView, drawSelection } from '@codemirror/view'
import { tags as t } from '@lezer/highlight'
import type { Extension } from '@codemirror/state'
import type { ThemeColorScheme } from './types'

// 代码高亮色统一取 70% 主题令牌 + 30% 前景：直接用 --juhe-<token> 在浅色
// 白底代码面板上只有约 3.4–3.9:1（设计 §4.9），向 fg 混 30% 后浅色 ≥4.7:1、
// 深色 ≥5.4:1，两套主题共用同一 color-mix 表达式，随根变量即时生效。
function highlightColor(token: string): string {
  return `color-mix(in srgb, var(--juhe-${token}) 70%, var(--juhe-fg))`
}

function blendColor(token: string, ratio: number): string {
  return `color-mix(in srgb, var(--juhe-${token}) ${ratio}%, transparent)`
}

// 浅色语法色从 CodeMirror 默认的亮紫/亮红统一到项目低饱和令牌，
// 这是有意的视觉统一（设计 §4.9），不再追求与 defaultHighlightStyle 逐色一致。
const codeMirrorHighlightStyle = HighlightStyle.define([
  { tag: t.keyword, color: highlightColor('violet') },
  { tag: [t.bool, t.null], color: highlightColor('violet') },
  { tag: [t.string, t.special(t.string)], color: highlightColor('ok') },
  { tag: t.regexp, color: highlightColor('ok') },
  { tag: [t.number, t.integer, t.float], color: highlightColor('warn') },
  { tag: [t.comment, t.lineComment, t.blockComment], color: highlightColor('muted') },
  { tag: t.meta, color: highlightColor('muted') },
  { tag: [t.typeName, t.className, t.standard(t.typeName)], color: highlightColor('accent-strong') },
  { tag: t.propertyName, color: highlightColor('coral') },
  { tag: t.variableName, color: highlightColor('accent') },
  { tag: [t.function(t.variableName), t.definition(t.variableName)], color: highlightColor('accent-strong') },
  { tag: t.heading, color: highlightColor('accent-strong') },
  { tag: t.link, color: highlightColor('accent') },
  { tag: t.escape, color: highlightColor('ok') },
  { tag: t.invalid, color: highlightColor('danger') }
])

// 编辑器 chrome（面板/选区/tooltip/gutter）全部走 --juhe-* 令牌，明暗自动切换；
// darkTheme 让 CodeMirror 自带的 tooltip/panel 走暗色变体，dark 标记供内部样式判断。
export function codeMirrorThemeExtensions(colorScheme: ThemeColorScheme): Extension[] {
  const isDark = colorScheme === 'dark'
  return [
    EditorView.darkTheme.of(isDark),
    drawSelection(),
    EditorView.theme(
      {
        '&': {
          backgroundColor: 'var(--juhe-surface)',
          color: 'var(--juhe-fg)'
        },
        '.cm-content': {
          caretColor: 'var(--juhe-fg)'
        },
        '.cm-selectionBackground, &.cm-focused .cm-selectionBackground': {
          backgroundColor: blendColor('accent', 24)
        },
        '.cm-selectionMatch': {
          backgroundColor: blendColor('ok', 20)
        },
        '.cm-panels': {
          backgroundColor: 'var(--juhe-surface-soft)',
          color: 'var(--juhe-fg-soft)'
        },
        '.cm-searchMatch': {
          backgroundColor: blendColor('ok', 24)
        },
        '.cm-searchMatch-selected': {
          backgroundColor: blendColor('warn', 32)
        },
        '.cm-tooltip': {
          backgroundColor: 'var(--juhe-surface)',
          border: '1px solid var(--juhe-border)',
          color: 'var(--juhe-fg)'
        },
        '.cm-tooltip.cm-tooltip-autocomplete > ul': {
          backgroundColor: 'var(--juhe-surface)',
          color: 'var(--juhe-fg)',
          fontFamily: 'inherit'
        },
        '.cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected]': {
          backgroundColor: blendColor('accent', 18),
          color: 'var(--juhe-fg)'
        },
        '.cm-gutters': {
          backgroundColor: 'var(--juhe-surface-soft)',
          borderRight: '1px solid var(--juhe-border)',
          color: 'var(--juhe-muted)'
        },
        '.cm-activeLine': {
          backgroundColor: 'var(--juhe-surface-soft)'
        },
        '.cm-activeLineGutter': {
          backgroundColor: 'var(--juhe-accent-soft)'
        }
      },
      { dark: isDark }
    ),
    syntaxHighlighting(codeMirrorHighlightStyle, { fallback: true })
  ]
}
