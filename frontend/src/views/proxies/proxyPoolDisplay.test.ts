import { describe, expect, it } from 'vitest'

import {
  isPoolMemberAssignable,
  poolMemberAssignableColor,
  poolMemberAssignableText
} from './proxyPoolDisplay'

const baseMember = {
  memberEnabled: true,
  enabled: true,
  testStatus: 'passed',
  // 服务端快照可能滞后于本地启停操作；展示判定必须按当前字段重算。
  assignable: false
}

describe('池成员可分配展示（§6.2 同口径）', () => {
  it('成员/代理启用且代理检测未失败 → 可分配', () => {
    expect(isPoolMemberAssignable(baseMember)).toBe(true)
    expect(poolMemberAssignableText(baseMember)).toBe('可分配')
    expect(poolMemberAssignableColor(baseMember)).toBe('green')
  })

  it('成员已停用：即使服务端 assignable=true 仍显示成员已停用', () => {
    const member = { ...baseMember, memberEnabled: false, assignable: true }
    expect(isPoolMemberAssignable(member)).toBe(false)
    expect(poolMemberAssignableText(member)).toBe('成员已停用')
    expect(poolMemberAssignableColor(member)).toBe('default')
  })

  it('代理已停用 → 代理已停用', () => {
    const member = { ...baseMember, enabled: false, assignable: true }
    expect(poolMemberAssignableText(member)).toBe('代理已停用')
    expect(poolMemberAssignableColor(member)).toBe('default')
  })

  it('代理检测 failed → 代理检测失败，不可分配', () => {
    const failed = { ...baseMember, testStatus: 'failed' }
    expect(isPoolMemberAssignable(failed)).toBe(false)
    expect(poolMemberAssignableText(failed)).toBe('代理检测失败')
    expect(poolMemberAssignableColor(failed)).toBe('gold')
  })

  it('unknown/warning 检测结果不阻塞分配', () => {
    expect(poolMemberAssignableText({ ...baseMember, testStatus: 'unknown' })).toBe('可分配')
    expect(poolMemberAssignableColor({ ...baseMember, testStatus: 'unknown' })).toBe('green')
    expect(poolMemberAssignableText({ ...baseMember, testStatus: 'warning' })).toBe('可分配')
    expect(poolMemberAssignableColor({ ...baseMember, testStatus: 'warning' })).toBe('green')
  })

  it('testStatus 为空（旧数据/缺失）不判失败，仍可分配', () => {
    const member = { ...baseMember, testStatus: '' }
    expect(isPoolMemberAssignable(member)).toBe(true)
    expect(poolMemberAssignableText(member)).toBe('可分配')
  })
})
