import { describe, expect, it } from 'vitest'
import type { GroupModelRecovery, GroupRecoveryStatus } from '@/api/domains/groups'
import { recoveryFamilyName, recoveryRows, recoveryStatusText } from './groupModelRecovery'

const status: GroupRecoveryStatus = {
  model: 'model-A', family: 'responses', mode: 'standby', reason: 'blocked',
  checked: 4, remaining: 3, running: 1, dispatched: 2
}
const snapshot: GroupModelRecovery = {
  standbyRemaining: 0, emergencyRemaining: 10, emergencyRunning: 1, emergencyRefillAt: null,
  targets: [status, { ...status, family: 'messages', mode: 'emergency', reason: 'probing' }],
  priority: [{ model: 'model-A', family: 'messages' }, { model: 'expired', family: 'responses' }]
}

describe('普通分组模型恢复', () => {
  it('按模型和入口类型关联标记，保留可单独撤销的旧标记', () => {
    const rows = recoveryRows(snapshot)
    expect(rows.map(r => [r.model, r.family, r.priority])).toEqual([
      ['model-A', 'responses', false], ['model-A', 'messages', true], ['expired', 'responses', true]
    ])
    expect(new Set(rows.map(r => r.key)).size).toBe(3)
    expect(rows[0].status).toMatchObject({ checked: 4, remaining: 3, running: 1, dispatched: 2 })
    expect(rows[1].status?.mode).toBe('emergency')
    expect(rows[2].status).toBeUndefined()
    expect(recoveryStatusText(rows[2].status)).toBe('等待新请求')
    expect(recoveryRows({ ...snapshot, priority: [], targets: [] })).toEqual([])
  })

  it('只展示已知状态文案，未知状态保留不确定性', () => {
    expect(recoveryFamilyName('messages')).toBe('Messages')
    expect(recoveryFamilyName('new_family')).toBe('new_family')
    expect(recoveryStatusText(status)).toContain('冷却')
    expect(recoveryStatusText({ ...status, reason: 'expired' })).toBe('需求已过期')
    expect(recoveryStatusText({ ...status, reason: 'exhausted' })).toContain('耗尽')
    expect(recoveryStatusText({ ...status, reason: 'new-internal-state' })).toBe('暂时无法确认')
  })
})
