import { describe, expect, it } from 'vitest'
import { auditLogEmptyDescription } from './auditLogRetentionText'

describe('审计空状态', () => {
  const settings = { enabled: true, successHotRetentionHours: 1, successRetentionDays: 3, successSampleRate: 0.05 }

  it('热窗内也按写入采样，未加载设置时不展示具体比例', () => {
    expect(auditLogEmptyDescription(settings)).toContain('写入时按 5% 采样，未命中仅留元数据')
    expect(auditLogEmptyDescription()).toContain('未采样的正文无法搜索')
  })

  it('区分仅保留热窗元数据与不记录普通成功', () => {
    const zero = { ...settings, successRetentionDays: 0, successSampleRate: 0 }
    expect(auditLogEmptyDescription(zero)).toContain('仅保留最近 1 小时的元数据')
    expect(auditLogEmptyDescription({ ...zero, successHotRetentionHours: 0 })).toContain('不记录普通成功')
  })
})
