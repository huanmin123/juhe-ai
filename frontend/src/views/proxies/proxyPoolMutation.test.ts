import { describe, expect, it } from 'vitest'

import {
  buildProxyPoolCreatePayload,
  buildProxyPoolPatchPayload,
  defaultProxyPoolForm,
  movePoolMemberToPosition,
  type ProxyPoolFormState
} from './proxyPoolMutation'

// 代理池写载荷键契约（§8.1 严格白名单 {proxyProfileId, weight?, enabled?}）：
// 2026-12-18 生产实证——前端直发读侧键 memberEnabled 被后端严格解码拒绝
// 「代理池参数无效」，带成员建池/改池在 UI 上必失败。此处钉住写侧键形。

function formWithMember(): ProxyPoolFormState {
  const form = defaultProxyPoolForm()
  form.name = 'E2E 池'
  form.members.push({
    proxyProfileId: 'proxy-1',
    name: '造数-HTTP 代理',
    type: 'http',
    enabled: true,
    testStatus: 'passed',
    weight: 1,
    memberEnabled: true,
    poolHealthStatus: 'unknown',
    poolHealthFailureStreak: 0,
    leaseCount: 0,
    assignable: true
  })
  return form
}

describe('proxyPoolMutation 写载荷键契约', () => {
  it('create 载荷成员键必须是写侧 enabled，不含 memberEnabled', () => {
    const payload = buildProxyPoolCreatePayload(formWithMember())
    expect(payload.name).toBe('E2E 池')
    expect(payload.strategy).toBe('round_robin')
    expect(payload.enabled).toBe(true)
    expect(payload.members).toHaveLength(1)
    const member = payload.members[0]
    expect(Object.keys(member).sort()).toEqual(['enabled', 'proxyProfileId', 'weight'])
    expect(member.enabled).toBe(true)
    expect(member.weight).toBe(1)
    expect('memberEnabled' in member).toBe(false)
  })

  it('patch 载荷成员键同样必须是写侧 enabled；成员无变化不出现在 patch 中', () => {
    const baselineForm = formWithMember()
    const baseline: ProxyPoolFormState = {
      ...baselineForm,
      members: baselineForm.members.map((member) => ({ ...member }))
    }
    const changed = formWithMember()
    changed.members[0].memberEnabled = false
    const patch = buildProxyPoolPatchPayload(baseline, changed, '2026-12-18T00:00:00Z')
    expect(patch.expectedUpdatedAt).toBe('2026-12-18T00:00:00Z')
    expect(patch.enabled).toBeUndefined()
    expect(patch.name).toBeUndefined()
    expect(patch.members, '成员启停变化必须携带 members 完整替换集合').toBeTruthy()
    expect(patch.members).toHaveLength(1)
    expect(Object.keys(patch.members![0]).sort()).toEqual(['enabled', 'proxyProfileId', 'weight'])
    expect(patch.members![0].enabled).toBe(false)

    const untouched = buildProxyPoolPatchPayload(baseline, { ...formWithMember() }, 'x')
    expect(untouched.members).toBeUndefined()
  })

  it('movePoolMemberToPosition 按目标序号移动并越界收敛', () => {
    const form = formWithMember()
    const rows: ProxyPoolFormState['members'] = [
      { ...form.members[0], proxyProfileId: 'proxy-1' },
      { ...form.members[0], proxyProfileId: 'proxy-2' },
      { ...form.members[0], proxyProfileId: 'proxy-3' }
    ]
    expect(movePoolMemberToPosition(rows, 0, 3).map((m) => m.proxyProfileId)).toEqual(['proxy-2', 'proxy-3', 'proxy-1'])
    expect(movePoolMemberToPosition(rows, 2, 1).map((m) => m.proxyProfileId)).toEqual(['proxy-3', 'proxy-1', 'proxy-2'])
    // 越界下界收敛到序号 1：第 2 行移到最前。
    expect(movePoolMemberToPosition(rows, 1, 0).map((m) => m.proxyProfileId)).toEqual(['proxy-2', 'proxy-1', 'proxy-3'])
    // 越界上界收敛到成员数。
    expect(movePoolMemberToPosition(rows, 1, 99).map((m) => m.proxyProfileId)).toEqual(['proxy-1', 'proxy-3', 'proxy-2'])
    expect(movePoolMemberToPosition(rows, 1, 2)).toBe(rows)
    expect(movePoolMemberToPosition(rows, 5, 1)).toBe(rows)
  })
})
