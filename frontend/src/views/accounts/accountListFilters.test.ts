import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

import type { AccountTagSummary } from '@/types/domain'
import { accountTagFilterSelectOptions, resolveAccountTagSelections } from './accountListFilters'

// 契约：docs/architecture/frontend/通用组件规范.md §3.5（BUG-0388）。
// 账户列表标签筛选以 ID 查询，已选项名称随页状态成对持久化：候选未加载（刷新 /
// 重新进入恢复）时用已选名称补齐下拉选项，不得把裸 acctag_* ID 显示给用户。
// 注：vitest 配置未接入 @vitejs/plugin-vue（依赖也无 @vue/test-utils），
// .vue 文件无法在单测中导入挂载，组件接线按项目回归脚本惯例做源码级断言。

function tag(id: string, name: string): AccountTagSummary {
  return { id, name }
}

describe('accountTagFilterSelectOptions', () => {
  it('候选未加载时用已选名称补齐选项（刷新恢复不显示裸 ID）', () => {
    expect(accountTagFilterSelectOptions([], { tagIds: ['acctag_prod'], tagSelections: [tag('acctag_prod', '生产')] }))
      .toEqual([{ label: '生产', value: 'acctag_prod' }])
  })

  it('候选加载后以候选为准，已选名称不再重复注入', () => {
    expect(accountTagFilterSelectOptions(
      [tag('acctag_prod', '生产环境'), tag('acctag_dev', '测试')],
      { tagIds: ['acctag_prod'], tagSelections: [tag('acctag_prod', '生产')] }
    )).toEqual([
      { label: '生产环境', value: 'acctag_prod' },
      { label: '测试', value: 'acctag_dev' }
    ])
  })

  it('只补齐仍在 tagIds 内的已选项，残留已选项不进入下拉', () => {
    expect(accountTagFilterSelectOptions(
      [],
      { tagIds: ['acctag_prod'], tagSelections: [tag('acctag_prod', '生产'), tag('acctag_stale', '残留')] }
    )).toEqual([{ label: '生产', value: 'acctag_prod' }])
  })

  it('名称无从得知的已选 ID 保持原行为，不注入选项', () => {
    expect(accountTagFilterSelectOptions([], { tagIds: ['acctag_unknown'], tagSelections: [] })).toEqual([])
  })
})

describe('resolveAccountTagSelections', () => {
  it('按 tagIds 顺序重建已选项：名称取已加载候选，其次取既有已选项', () => {
    expect(resolveAccountTagSelections(
      ['acctag_dev', 'acctag_prod'],
      [tag('acctag_prod', '生产环境')],
      [tag('acctag_prod', '生产'), tag('acctag_dev', '测试')]
    )).toEqual([
      { id: 'acctag_dev', name: '测试' },
      { id: 'acctag_prod', name: '生产环境' }
    ])
  })

  it('被移除的标签不再保留', () => {
    expect(resolveAccountTagSelections([], [tag('acctag_prod', '生产')], [tag('acctag_prod', '生产')])).toEqual([])
  })

  it('名称无从得知的 ID 不写成已选项', () => {
    expect(resolveAccountTagSelections(['acctag_unknown'], [], [])).toEqual([])
  })
})

const readSource = (relativePath: string) => readFileSync(path.resolve(process.cwd(), relativePath), 'utf8')
const toolbarSource = readSource('src/views/accounts/AccountFilterToolbar.vue')
const accountsViewSource = readSource('src/views/accounts/AccountsView.vue')
const listDataSource = readSource('src/views/accounts/useAccountListData.ts')
const interactionsSource = readSource('src/views/accounts/useAccountFilterInteractions.ts')

describe('账户列表标签筛选接线（源码级）', () => {
  it('桌面与移动端标签下拉共用补齐后的选项，选择变化同时上抛 tagIds 与已选项', () => {
    expect(toolbarSource).toMatch(
      /const tagSelectOptions = computed\(\(\) => accountTagFilterSelectOptions\(props\.tagOptions, props\.filters\)\)/
    )
    expect((toolbarSource.match(/:options="tagSelectOptions"/g) ?? []).length).toBe(2)
    expect(toolbarSource).toMatch(/\(event: 'update:tagSelections', value: AccountTagSelection\[\]\): void/)
    expect(toolbarSource).toMatch(
      /emit\('update:tagIds', tagIds\)\s*\n\s*emit\('update:tagSelections', resolveAccountTagSelections\(tagIds, props\.tagOptions, props\.filters\.tagSelections\)\)/
    )
    expect(accountsViewSource).toMatch(/@update:tag-ids="filters\.tagIds = \$event"\s*\n\s*@update:tag-selections="filters\.tagSelections = \$event"/)
  })

  it('已选项随页状态持久化，并与 tagIds 同步清空', () => {
    expect(listDataSource).toMatch(/\{ version: 10 \}/)
    expect(listDataSource).toMatch(/tagIds: \[\], tagSelections: \[\], status: \[\]/)
    expect(listDataSource).toMatch(
      /function focusCreatedAccount[\s\S]*?filters\.tagIds = \[\]\s*\n\s*filters\.tagSelections = \[\]/
    )
    expect(listDataSource).toMatch(
      /filters: \{ \.\.\.filters, tagIds: \[\.\.\.filters\.tagIds\], tagSelections: filters\.tagSelections\.map\(/
    )
    expect(interactionsSource).toMatch(
      /function handleSystemAccountFilterChange[\s\S]*?filters\.tagIds = \[\]\s*\n\s*filters\.tagSelections = \[\]/
    )
  })
})
