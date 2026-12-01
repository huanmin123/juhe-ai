import { describe, expect, it } from 'vitest'

import {
  accountTableScrollX,
  buildAccountTableColumns,
  tableColumnKey
} from './accountTableColumns'

// 域外遗留能力机制已废除（账户声明集必须 ⊆ 所在域允许集），「域外能力」
// 提示列不再存在；横向滚动宽度只随基础列变化。

function columnKeys(isManagementView: boolean): string[] {
  return buildAccountTableColumns(isManagementView, () => null).map((column) => tableColumnKey(column))
}

describe('buildAccountTableColumns 基础列', () => {
  it('管理面与用户面都不渲染 capabilityLegacy 列', () => {
    expect(columnKeys(true)).not.toContain('capabilityLegacy')
    expect(columnKeys(false)).not.toContain('capabilityLegacy')
  })

  it('横向滚动宽度按无供应商列的基础列基数', () => {
    // 2026-12-02 去供应商化：删除「供应商 / 协议」列后总宽各 -200；
    // 「限频」150 宽口径保持不变。
    expect(accountTableScrollX(true)).toBe(2470 + 32)
    expect(accountTableScrollX(false)).toBe(2290 + 32)
  })

  it('不再渲染供应商 / 协议列', () => {
    for (const isManagementView of [true, false]) {
      expect(columnKeys(isManagementView)).not.toContain('providerCode')
    }
  })

  it('限频列放宽到 150（RPM 单行双数对与一体化双输入）', () => {
    const column = buildAccountTableColumns(false, () => null).find((item) => tableColumnKey(item) === 'concurrency')
    expect(column).toBeDefined()
    expect(column?.title).toBe('限频')
    expect(column?.width).toBe(150)
    expect(Object.hasOwn(column ?? {}, 'sorter')).toBe(false)
  })
})
