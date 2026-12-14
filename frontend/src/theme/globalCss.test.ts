import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const globalCss = readFileSync(resolve(process.cwd(), 'src/styles/global.css'), 'utf8')
const darkRules = [...globalCss.matchAll(/html\[data-color-scheme='dark'\][^{}]*\{[^}]*\}/g)].map((match) => ({
  selector: match[0].slice(0, match[0].indexOf('{')),
  body: match[0].slice(match[0].indexOf('{') + 1, -1)
}))

function expectDarkRule(selector: string, declaration: string): void {
  const rule = darkRules.find((entry) => entry.selector.includes(selector) && entry.body.includes(declaration))
  expect(rule, `missing dark rule ${selector} { ${declaration} }`).toBeDefined()
}

// AntD 4.2.6 会直接拿 colorPrimary* 作为文字/边框/小面积填充，
// darkAlgorithm 派生值在深色下会掉到不可读；这些覆盖必须存在且限定在明暗钩子上。
describe('global.css dark AntD overrides', () => {
  it('uses the color-scheme hook and keeps theme-specific IDs out of global.css', () => {
    expect(darkRules.length).toBeGreaterThanOrEqual(16)
    expect(globalCss).not.toContain('[data-theme=')
  })

  it('covers navigation and selection affordances', () => {
    expectDarkRule('.ant-tabs .ant-tabs-tab-active .ant-tabs-tab-btn', 'color: var(--juhe-accent) !important')
    expectDarkRule('.ant-tabs .ant-tabs-ink-bar', 'background: var(--juhe-accent) !important')
    expectDarkRule('.ant-pagination-item-active', 'border-color: var(--juhe-accent) !important')
    expectDarkRule('.ant-dropdown-menu-item-selected', 'background: color-mix(in srgb, var(--juhe-fg) 9%, transparent) !important')
    expectDarkRule('.ant-dropdown-menu-submenu-selected > .ant-dropdown-menu-submenu-title', 'background: color-mix(in srgb, var(--juhe-fg) 9%, transparent) !important')
    expectDarkRule('.ant-select-item-option-selected', 'background: color-mix(in srgb, var(--juhe-fg) 9%, transparent) !important')
    expectDarkRule('.ant-table-column-sorter-up.active', 'color: var(--juhe-accent) !important')
    expectDarkRule('.ant-table-tbody > tr:hover > td.ant-table-cell-fix-right', 'background: color-mix(in srgb, var(--juhe-fg) 6%, var(--juhe-surface)) !important')
    expectDarkRule('.ant-table-tbody > tr.ant-table-row-selected > td.ant-table-cell-fix-left', 'background: color-mix(in srgb, var(--juhe-fg) 6%, var(--juhe-surface)) !important')
    expectDarkRule('.ant-menu .ant-menu-item-selected', 'color: var(--juhe-accent) !important')
  })

  it('covers date, radio, checkbox, switch and select controls', () => {
    expectDarkRule('.ant-picker-header-view button:hover', 'color: var(--juhe-accent) !important')
    expectDarkRule('.ant-picker-cell-in-view.ant-picker-cell-today', 'border-color: var(--juhe-accent) !important')
    expectDarkRule('.ant-radio-button-wrapper-checked', 'color: var(--juhe-accent) !important')
    expectDarkRule('.ant-radio-group-solid .ant-radio-button-wrapper-checked', 'background: var(--juhe-primary) !important')
    expectDarkRule('.ant-radio-checked .ant-radio-inner::after', 'background: var(--juhe-accent) !important')
    expectDarkRule('.ant-checkbox-inner', 'border-color: var(--juhe-accent) !important')
    expectDarkRule('.ant-switch:not(.ant-switch-checked)', 'background: var(--juhe-border-strong) !important')
    expectDarkRule('.ant-switch.ant-switch-checked', 'background: var(--juhe-primary) !important')
    expectDarkRule('.ant-select-item-option-selected', 'color: var(--juhe-accent) !important')
  })

  it('covers buttons, inputs, feedback and status colors', () => {
    expectDarkRule('.ant-spin .ant-spin-dot-item', 'background: var(--juhe-accent) !important')
    expectDarkRule('.ant-btn-default', 'color: var(--juhe-accent) !important')
    expectDarkRule('.ant-input:not(:disabled)', 'border-color: var(--juhe-accent) !important')
    expectDarkRule('.ant-badge-count', 'background: var(--juhe-danger-fill) !important')
    expectDarkRule('.ant-form-item-explain-error', 'color: var(--juhe-danger) !important')
    expectDarkRule('.ant-dropdown-menu-item-danger:not(.ant-dropdown-menu-item-disabled):hover', 'color: var(--juhe-fg-invert) !important')
    expectDarkRule('.ant-dropdown-menu-item-danger:not(.ant-dropdown-menu-item-disabled):hover', 'background: var(--juhe-danger-fill) !important')
    expectDarkRule('.ant-btn-primary.ant-btn-dangerous', 'background: var(--juhe-danger-fill) !important')
    expectDarkRule('.ant-slider .ant-slider-handle:hover::after', 'box-shadow: 0 0 0 4px var(--juhe-accent) !important')
    expectDarkRule('.ant-tag-purple', 'color: var(--juhe-violet) !important')
    expectDarkRule('.ant-tag-geekblue', 'color: var(--juhe-tag-media) !important')
  })
})
