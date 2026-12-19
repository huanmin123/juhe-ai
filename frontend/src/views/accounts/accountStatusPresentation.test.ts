import { describe, expect, it } from 'vitest'

import { accountFamilyStatusPresentation } from './accountStatusPresentation'

describe('父行时间计划状态', () => {
  const counts = { active: 0, scheduleOutOfWindow: 2, pendingTest: 0, temporaryUnavailable: 0, error: 0, disabled: 0 }

  it('全部时段外时显示非时间段标记，保留实际可用数', () => {
    const status = accountFamilyStatusPresentation({
      status: 'schedule_out_of_window', memberCount: 2, availableCount: 0, statusCounts: counts
    })
    expect(status.scheduleLabel).toBe('非时间段')
    expect(status.tooltip).toContain('当前 0 个可调度')
    expect(status.tooltip).toContain('正常 0 · 非时间段 2')
  })

  it('正常和时段外并存时只在提示里显示时段外计数', () => {
    const status = accountFamilyStatusPresentation({
      status: 'active', memberCount: 3, availableCount: 1, statusCounts: { ...counts, active: 1 }
    })
    expect(status.scheduleLabel).toBeUndefined()
    expect(status.tooltip).toContain('当前 1 个可调度')
    expect(status.tooltip).toContain('正常 1 · 非时间段 2')
  })
})
