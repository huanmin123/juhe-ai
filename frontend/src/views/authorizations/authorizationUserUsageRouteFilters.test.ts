import { readFileSync } from 'node:fs'
import path from 'node:path'

import type { LocationQuery } from 'vue-router'
import { describe, expect, it } from 'vitest'

import {
  authorizationUserUsageRouteFiltersFromQuery,
  hasAuthorizationUserUsageRouteFilters,
  isAuthorizationUserUsageRoutePath
} from './authorizationUserUsageRouteFilters'

describe('authorizationUserUsageRouteFiltersFromQuery', () => {
  it('数组 query 取首值，非法 resourceType 归一化为 undefined', () => {
    const query: LocationQuery = {
      teamId: ['t-1', 't-2'],
      granteeSystemAccountId: 'u-1',
      resourceOwnerSystemAccountId: 'o-1',
      resourceId: 'acc-1',
      resourceType: 'unknown',
      startDate: '2026-01-01',
      endDate: '2026-01-02'
    }
    expect(authorizationUserUsageRouteFiltersFromQuery(query)).toEqual({
      teamId: 't-1',
      granteeSystemAccountId: 'u-1',
      resourceOwnerSystemAccountId: 'o-1',
      resourceId: 'acc-1',
      resourceType: undefined,
      startDate: '2026-01-01',
      endDate: '2026-01-02'
    })
  })

  it('合法 resourceType 原样保留', () => {
    expect(authorizationUserUsageRouteFiltersFromQuery({ resourceType: 'group' }).resourceType).toBe('group')
    expect(authorizationUserUsageRouteFiltersFromQuery({ resourceType: 'account' }).resourceType).toBe('account')
  })
})

describe('hasAuthorizationUserUsageRouteFilters', () => {
  it('任一筛选键有值时判定为真', () => {
    expect(hasAuthorizationUserUsageRouteFilters({ teamId: 't-1' })).toBe(true)
    expect(hasAuthorizationUserUsageRouteFilters({ resourceType: 'account' })).toBe(true)
    expect(hasAuthorizationUserUsageRouteFilters({ startDate: '2026-01-01' })).toBe(true)
  })

  it('无筛选键或取值为空时判定为假', () => {
    expect(hasAuthorizationUserUsageRouteFilters({})).toBe(false)
    expect(hasAuthorizationUserUsageRouteFilters({ teamId: '' })).toBe(false)
    expect(hasAuthorizationUserUsageRouteFilters({ resourceType: 'other' })).toBe(false)
  })
})

describe('isAuthorizationUserUsageRoutePath', () => {
  it('命中管理与个人两个用户消耗明细路由', () => {
    expect(isAuthorizationUserUsageRoutePath('/authorization-user-usage')).toBe(true)
    expect(isAuthorizationUserUsageRoutePath('/my-authorization-user-usage')).toBe(true)
    expect(isAuthorizationUserUsageRoutePath('/authorization-team-usage')).toBe(false)
  })
})

// 契约：docs/architecture/frontend/通用组件规范.md §3.5——通过路由 query 只带 ID 进入的
// 深链接筛选，套用 query 后按已选 ID 补拉已选项用于回显。vitest 配置未接入
// @vitejs/plugin-vue，.vue 文件无法在单测中导入挂载，组件接线按项目惯例做源码级断言。

const readSource = (relativePath: string) => readFileSync(path.resolve(process.cwd(), relativePath), 'utf8')
const userUsageViewSource = readSource('src/views/authorizations/AuthorizationUserUsageView.vue')

describe('用户消耗明细深链接回显接线（源码级）', () => {
  it('applyRouteFilters 套用 query 后调用 resolveRouteFilterSelections', () => {
    expect(userUsageViewSource).toMatch(
      /function applyRouteFilters\(\) \{[\s\S]*?resetResourceOptionsSearch\(\)\s*\n\s*resolveRouteFilterSelections\(\)/
    )
  })

  it('resolveRouteFilterSelections 按已设筛选调用四个按 ID 补拉函数', () => {
    const resolveSource = userUsageViewSource.match(/function resolveRouteFilterSelections\(\): void \{[\s\S]*?\n\}/)?.[0] ?? ''
    expect(resolveSource).toContain('loadSelectedTeamOptions()')
    expect(resolveSource).toContain('loadSelectedGranteeUserOptions()')
    expect(resolveSource).toContain('loadSelectedResourceOwnerUserOptions()')
    expect(resolveSource).toContain('loadSelectedResourceOption()')
  })

  it('无 query 的常规进入不触发补拉：补拉只由 applyRouteFilters 在命中路由筛选后调用一次', () => {
    expect(userUsageViewSource).toMatch(
      /function applyRouteFilters\(\) \{\s*\n\s*if \(!hasAuthorizationUserUsageRouteFilters\(route\.query\)\) return/
    )
    expect(userUsageViewSource.match(/^\s*resolveRouteFilterSelections\(\)$/gm)).toHaveLength(1)
    for (const loader of ['loadSelectedTeamOptions', 'loadSelectedGranteeUserOptions', 'loadSelectedResourceOwnerUserOptions', 'loadSelectedResourceOption']) {
      expect(userUsageViewSource.match(new RegExp(`\\b${loader}\\(\\)`, 'g'))).toHaveLength(1)
    }
  })
})
