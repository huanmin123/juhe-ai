import { describe, expect, it } from 'vitest'
import { pricingStatusBadge, pricingStatusReasonText } from './usageRecordFormatters'

describe('计价状态原因中文映射', () => {
  it('覆盖 usagepricing resolver 封闭取值（模型价格与用量统计口径 §2.12）', () => {
    expect(pricingStatusReasonText('row_disabled')).toBe('价格行已停用')
    expect(pricingStatusReasonText('row_draft')).toBe('价格行为草稿')
    expect(pricingStatusReasonText('missing_release_date')).toBe('候选缺少发布日期')
    expect(pricingStatusReasonText('duplicate_price')).toBe('同名价格候选存在异价冲突')
    expect(pricingStatusReasonText('service_tier_unavailable')).toBe('请求服务档位无可用价格')
    expect(pricingStatusReasonText('no_candidate')).toBe('无匹配价格')
    expect(pricingStatusReasonText('invalid_pricing')).toBe('价格数据无效')
    expect(pricingStatusReasonText('catalog_read_failed')).toBe('价格目录读取失败')
    expect(pricingStatusReasonText('ambiguous_numeric_suffix')).toBe('模型名末尾为数字或参数规模，不做品牌借价')
  })

  it('空值与未登记取值', () => {
    expect(pricingStatusReasonText(undefined)).toBe('-')
    expect(pricingStatusReasonText(null)).toBe('-')
    expect(pricingStatusReasonText('brand_new_reason')).toBe('未知原因：brand_new_reason')
  })
})

describe('计价状态角标 tooltip 原因中文化', () => {
  it('原因码并入 tooltip 时使用中文文案', () => {
    const badge = pricingStatusBadge('unpriced', 'no_candidate')
    expect(badge?.tooltip).toBe('未定价：无匹配价格')
  })

  it('无原因时 tooltip 只含状态文案', () => {
    const badge = pricingStatusBadge('series')
    expect(badge?.tooltip).toBe('系列参考')
  })
})
