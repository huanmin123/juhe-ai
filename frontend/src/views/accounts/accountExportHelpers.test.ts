import { describe, expect, it } from 'vitest'

import type { AccountListItem } from '@/types/domain'
import {
  ACCOUNT_EXPORT_MAX_ACCOUNTS,
  ACCOUNT_EXPORT_MAX_FAMILY_ACCOUNTS,
  accountExportPayloadByIds,
  accountExportSelectionLimit,
  accountExportSelectionSize
} from './accountExportHelpers'

function account(overrides: Partial<AccountListItem>): AccountListItem {
  return {
    id: 'acc_test',
    name: '测试账户',
    rowType: 'account',
    ...overrides
  } as AccountListItem
}

describe('accountExportSelectionLimit', () => {
  it('纯独立账户沿用 500 上限', () => {
    expect(accountExportSelectionLimit([account({ id: 'a' }), account({ id: 'b' })]))
      .toBe(ACCOUNT_EXPORT_MAX_ACCOUNTS)
  })

  it('含父行的整族导出与导入协议共用 50 上限', () => {
    const family = account({ id: 'fam', rowType: 'family', memberCount: 3 })
    expect(accountExportSelectionLimit([family])).toBe(ACCOUNT_EXPORT_MAX_FAMILY_ACCOUNTS)
  })
})

describe('accountExportSelectionSize', () => {
  it('父行按成员数计入，成员为 0 时至少计 1', () => {
    expect(accountExportSelectionSize([
      account({ id: 'a' }),
      account({ id: 'fam_3', rowType: 'family', memberCount: 3 }),
      account({ id: 'fam_0', rowType: 'family', memberCount: 0 })
    ])).toBe(5)
  })
})

describe('accountExportPayloadByIds', () => {
  it('父行写 familyIds，独立账户写 accountIds', () => {
    expect(accountExportPayloadByIds([
      account({ id: 'a' }),
      account({ id: 'fam', rowType: 'family' })
    ])).toEqual({ accountIds: ['a'], familyIds: ['fam'] })
  })
})
