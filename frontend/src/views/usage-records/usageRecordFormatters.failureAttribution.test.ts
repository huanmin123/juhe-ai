import { describe, expect, it } from 'vitest'

import { usageRecordFailureAttributionText } from './usageRecordFormatters'

function recordWithAttribution(failureAttribution: string) {
  return { failureAttribution } as unknown as Parameters<typeof usageRecordFailureAttributionText>[0]
}

describe('失败归因文案', () => {
  it('代理链路失败显式展示为代理归因', () => {
    expect(usageRecordFailureAttributionText(recordWithAttribution('proxy_link'))).toBe(
      '归因：代理链路'
    )
  })

  it('既有归因保持原样', () => {
    expect(usageRecordFailureAttributionText(recordWithAttribution('account_upstream'))).toBe(
      '归因：上游账户'
    )
    expect(usageRecordFailureAttributionText(recordWithAttribution('account_dependency'))).toBe(
      '归因：账户依赖'
    )
  })
})
