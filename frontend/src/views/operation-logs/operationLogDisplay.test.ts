import { describe, expect, it } from 'vitest'
import { resourceText } from './operationLogDisplay'

describe('operationLogDisplay 资源栏展示', () => {
  it('有名称时显示名称，保留资源类型前缀', () => {
    expect(resourceText({ resourceType: 'authorization', resourceId: 'grant_1', resourceName: '默认分组' }))
      .toBe('授权：默认分组')
  })

  it('后端未写资源名称时显示中文占位，不回退展示裸资源 ID', () => {
    expect(resourceText({ resourceType: 'authorization', resourceId: 'grant_abc123' }))
      .toBe('授权：已删除或未知')
    expect(resourceText({ resourceType: 'system_team', resourceId: 'team_xyz789' }))
      .toBe('系统团队：已删除或未知')
  })

  it('名称与 ID 都缺失时显示占位符', () => {
    expect(resourceText({ resourceType: 'account' })).toBe('AI 账户：-')
  })
})
