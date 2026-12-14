import { describe, expect, it } from 'vitest'
import { authorizationNameOrPlaceholder } from './authorizationCenterDisplay'

describe('授权中心名称占位', () => {
  it('有名称时显示名称', () => {
    expect(authorizationNameOrPlaceholder('默认分组', 'grp_1')).toBe('默认分组')
  })

  it('名称为空（资源或对象已删除、后端无名称投影）时显示中文占位，不回退裸 ID', () => {
    expect(authorizationNameOrPlaceholder('', 'grp_abc')).toBe('已删除或未知')
    expect(authorizationNameOrPlaceholder(undefined, 'usr_123')).toBe('已删除或未知')
  })

  it('名称与 ID 都缺失时显示占位符', () => {
    expect(authorizationNameOrPlaceholder()).toBe('-')
    expect(authorizationNameOrPlaceholder('', '')).toBe('-')
  })
})
