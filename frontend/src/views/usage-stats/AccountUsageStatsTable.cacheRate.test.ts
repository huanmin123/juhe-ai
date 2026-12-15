import { readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'
import { cacheReadRate, placeholderTrendRow } from './usageStatsHelpers'

// Vitest 当前未接入 Vue SFC 插件；同时核对桌面及移动模板消费同一后端比例。
const source = readFileSync(path.resolve(process.cwd(), 'src/views/usage-stats/AccountUsageStatsTable.vue'), 'utf8')

describe('账户明细缓存率', () => {
  it('桌面及移动端都展示同一行级比例', () => {
    expect(source.match(/formatPercent\(record\.cacheReadRate \* 100\)/g)).toHaveLength(2)
    expect(source).not.toMatch(/cacheReadRate\(record\.rangeUsage/)
  })

  it('全局摘要仍使用原启发式，趋势占位行显示零比例', () => {
    expect(cacheReadRate({ inputTokens: 200000, cacheReadTokens: 100000, cacheWriteTokens: 700000 })).toBe(50)
    const row = placeholderTrendRow('selected', {
      accountOptionById: new Map([['selected', {
        id: 'selected', ownerSystemAccountId: 'owner', providerCode: 'deepseek',
        providerName: 'DeepSeek', name: '账户', status: 'active'
      }]]),
      addedTrendSelectionById: new Map(), dateKeys: []
    })
    expect(row?.cacheReadRate).toBe(0)
  })
})
