import { describe, expect, it } from 'vitest'
import { healthTime, visibleHealthModels, type ModelHealthSummary } from './accountModelHealth'

const models: ModelHealthSummary['models'] = [
  { model: 'new', status: 'unverified', paths: [] },
  { model: 'old', status: 'normal', paths: [], lastUsedAt: '2026-12-27T08:00:00Z' },
  { model: 'demo-A', status: 'partial', paths: [] },
  { model: 'recent', status: 'normal', paths: [], lastUsedAt: '2026-12-27T09:00:00Z' },
  { model: 'demo-B', status: 'isolated', paths: [] },
  { model: 'custom', status: 'abnormal', paths: [] }
]

describe('模型健康明细预览', () => {
  it('异常排在正常和未验证之前，同类按使用时间排序，不改变摘要顺序', () => {
    expect(visibleHealthModels(models, '', 'all').map(row => row.model))
      .toEqual(['demo-A', 'demo-B', 'custom', 'recent', 'old', 'new'])
    expect(models[0].model).toBe('new')
  })

  it('三种异常均计入异常筛选，名称搜索忽略大小写并叠加筛选', () => {
    expect(visibleHealthModels(models, '', 'abnormal')).toHaveLength(3)
    expect(visibleHealthModels(models, ' DEMO- ', 'abnormal')).toHaveLength(2)
    expect(visibleHealthModels(models, 'demo', 'normal')).toEqual([])
    expect(visibleHealthModels(models, 'new', 'unverified')).toEqual([models[0]])
  })

  it('无记录不填时间，区分最近成功与恢复资格', () => {
    const now = Date.parse('2026-12-27T09:00:00Z')
    expect(healthTime(undefined, now)).toBe('—')
    expect(healthTime('2026-12-27T08:50:00Z', now)).toBe('10 分钟前')
    expect(healthTime('2026-12-27T09:08:00Z', now, true)).toBe('约 8 分钟后具备重试资格')
    expect(healthTime('2026-12-27T09:00:00Z', now, true)).toBe('已具备重试资格')
  })
})
