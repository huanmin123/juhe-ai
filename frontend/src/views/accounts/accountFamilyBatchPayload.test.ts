import { describe, expect, it } from 'vitest'

import { accountFamilyBatchFamilyFieldUpdates } from './accountFamilyBatchPayload'

const baseline = {
  familyTier: 0,
  superPriorityEnabled: false,
  fallbackEnabled: false,
  lockEnabled: false
}

describe('accountFamilyBatchFamilyFieldUpdates', () => {
  it('未改动的族级字段不出现在批量载荷中，保留其他父账户现值', () => {
    expect(accountFamilyBatchFamilyFieldUpdates(baseline, baseline)).toEqual({})
  })

  it('只提交相对基线变化的字段', () => {
    expect(accountFamilyBatchFamilyFieldUpdates(baseline, {
      ...baseline,
      familyTier: 3,
      lockEnabled: true
    })).toEqual({ familyTier: 3, lockEnabled: true })
  })

  it('特权互斥切换同时提交关闭旧特权与开启新特权', () => {
    expect(accountFamilyBatchFamilyFieldUpdates({
      ...baseline,
      superPriorityEnabled: true
    }, {
      familyTier: 0,
      superPriorityEnabled: false,
      fallbackEnabled: true,
      lockEnabled: false
    })).toEqual({ superPriorityEnabled: false, fallbackEnabled: true })
  })

  it('从降级备用改回无特权只提交 fallbackEnabled=false', () => {
    expect(accountFamilyBatchFamilyFieldUpdates({
      ...baseline,
      fallbackEnabled: true
    }, baseline)).toEqual({ fallbackEnabled: false })
  })
})
