import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { EditorState } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { describe, expect, it } from 'vitest'

import { codeMirrorThemeExtensions } from './codemirror'

// 代码高亮是主题最容易遗漏的面：这里锁定两套明暗扩展都能构造，
// 并验证 CodeMirror 的 darkTheme facet 随主题切换，防止扩展顺序或参数被改坏。
describe('codeMirrorThemeExtensions', () => {
  it('builds a light editor without the dark-theme facet', () => {
    const extensions = codeMirrorThemeExtensions('light')

    expect(extensions).toHaveLength(4)
    const state = EditorState.create({ extensions })
    expect(state.facet(EditorView.darkTheme)).toBe(false)
  })

  it('marks the editor dark for the dark color scheme', () => {
    const state = EditorState.create({ extensions: codeMirrorThemeExtensions('dark') })

    expect(state.facet(EditorView.darkTheme)).toBe(true)
  })

  it('derives syntax colors with the 70% token / 30% foreground mix', () => {
    const source = readFileSync(resolve(process.cwd(), 'src/theme/codemirror.ts'), 'utf8')

    expect(source).toContain('color-mix(in srgb, var(--juhe-${token}) 70%, var(--juhe-fg))')
    expect(source).not.toMatch(/color:\s*var\(--juhe-(?!fg\b)/)
  })
})
