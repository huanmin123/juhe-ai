import { describe, expect, it } from 'vitest'

import type { AccountListItem } from '@/types/domain'
import { accountFamilyStatusPresentation, accountStatusTooltipLines } from './accountStatusPresentation'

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

describe('停止主动探测的正常账户展示', () => {
  function activeAccountWithSchedule(schedule: { state: 'scheduled' | 'due_waiting' | 'running' | 'none'; nextAttemptAt?: string }) {
    return {
      status: 'active',
      backgroundProbeEnabled: true,
      availabilityPresentation: {
        status: 'available',
        label: '可调度',
        probe: { kind: 'health_check', schedule }
      }
    } as unknown as AccountListItem
  }

  it('无下次计划的正常账户隐藏下次检查行，不显示手动标签或主动探测已关闭', () => {
    const lines = accountStatusTooltipLines(activeAccountWithSchedule({ state: 'none' }))
    expect(lines.some((line) => line.includes('下次检查'))).toBe(false)
    expect(lines.some((line) => line.includes('主动探测已关闭') || line.includes('主动探测：已关闭'))).toBe(false)
    expect(lines.some((line) => line.includes('手动'))).toBe(false)
  })

  it('有下次计划的正常账户继续显示下次检查', () => {
    const lines = accountStatusTooltipLines(activeAccountWithSchedule({ state: 'scheduled', nextAttemptAt: '2026-12-24T13:00:00.000Z' }))
    expect(lines.some((line) => line.includes('下次检查：'))).toBe(true)
  })
})
