import { describe, expect, it } from 'vitest'

import type { UsageRecordSummary } from '@/types/domain'
import { usageRecordCostMetadataRows, usageRecordHasCostDetails } from './usageRecordCostDetails'
import { pricingStatusBadge, pricingStatusText } from './usageRecordFormatters'

function usageRecordFixture(overrides: Partial<UsageRecordSummary> = {}): UsageRecordSummary {
  return {
    id: 'usage-1',
    traceId: 'trace-1',
    trafficSource: 'gateway',
    stream: false,
    success: true,
    compactionExpected: false,
    createdAt: '2026-11-27T00:00:00.000Z',
    ...overrides
  }
}

describe('用量记录计价状态', () => {
  it.each([
    ['exact', '精确'],
    ['series', '系列参考'],
    ['brand', '品牌参考'],
    ['free', '免费'],
    ['unpriced', '未定价'],
    ['catalog_error', '目录错误']
  ])('pricingStatusText 映射 %s', (status, expected) => {
    expect(pricingStatusText(status)).toBe(expected)
  })

  it('空值或无状态的历史记录显示未知', () => {
    expect(pricingStatusText(undefined)).toBe('未知（历史记录）')
    expect(pricingStatusText(null)).toBe('未知（历史记录）')
    expect(pricingStatusText('')).toBe('未知（历史记录）')
    expect(pricingStatusText('   ')).toBe('未知（历史记录）')
  })

  it('未知状态原样展示且不崩溃', () => {
    expect(pricingStatusText('future_status')).toBe('future_status')
    expect(pricingStatusText(' Future_Status ')).toBe('Future_Status')
    const rows = usageRecordCostMetadataRows(usageRecordFixture({ pricingStatus: 'future_status' }))
    expect(rows).toContainEqual({ key: 'pricingStatus', label: '计价状态', value: 'future_status' })
  })

  it('列表角标只提示非精确命中，并带原始原因', () => {
    expect(pricingStatusBadge('exact', 'x')).toBeUndefined()
    expect(pricingStatusBadge('free', 'x')).toBeUndefined()
    expect(pricingStatusBadge(undefined, 'x')).toBeUndefined()
    expect(pricingStatusBadge('series')).toEqual({ text: '系列参考', color: 'blue', tooltip: '系列参考' })
    expect(pricingStatusBadge('brand', 'missing_release_date')).toEqual({
      text: '品牌参考',
      color: 'orange',
      tooltip: '品牌参考：missing_release_date'
    })
    expect(pricingStatusBadge('unpriced', 'ambiguous_numeric_suffix')).toEqual({
      text: '未定价',
      color: 'red',
      tooltip: '未定价：ambiguous_numeric_suffix'
    })
    expect(pricingStatusBadge('future_status')).toEqual({ text: 'future_status', color: 'default', tooltip: 'future_status' })
    expect(pricingStatusBadge('Future_Status')).toEqual({ text: 'Future_Status', color: 'default', tooltip: 'Future_Status' })
    expect(pricingStatusBadge('UNPRICED', 'no_candidate')).toEqual({
      text: '未定价',
      color: 'red',
      tooltip: '未定价：no_candidate'
    })
  })

  it('费用明细追加计价状态与原始原因', () => {
    const rows = usageRecordCostMetadataRows(usageRecordFixture({
      pricingStatus: 'unpriced',
      pricingStatusReason: 'no_candidate'
    }))
    expect(rows).toContainEqual({ key: 'pricingStatus', label: '计价状态', value: '未定价' })
    expect(rows).toContainEqual({ key: 'pricingStatusReason', label: '状态原因', value: 'no_candidate' })
  })

  it('没有原因时不展示状态原因行', () => {
    const rows = usageRecordCostMetadataRows(usageRecordFixture({ pricingStatus: 'series' }))
    expect(rows.find((row) => row.key === 'pricingStatusReason')).toBeUndefined()
  })

  it('有成本事实但无状态的历史记录显示未知', () => {
    const rows = usageRecordCostMetadataRows(usageRecordFixture({ pricingModel: 'gpt-5.6-sol' }))
    expect(rows).toContainEqual({ key: 'pricingStatus', label: '计价状态', value: '未知（历史记录）' })
  })

  it('未定价记录即使没有成本拆解也允许查看费用明细', () => {
    const record = usageRecordFixture({
      pricingStatus: 'unpriced',
      pricingStatusReason: 'row_disabled'
    })
    expect(usageRecordHasCostDetails(record)).toBe(true)
  })

  it('没有任何计价事实时不强制展示费用明细', () => {
    expect(usageRecordHasCostDetails(usageRecordFixture())).toBe(false)
  })
})
