import { describe, expect, it } from 'vitest'

import type { AccountListItem } from '@/types/domain'
import { canCloneAccount, canEditAccount, canSelectAccountForBatch, canUseAsTrafficMigrationTarget } from './accountRules'
import { useAccountSelectionActions } from './useAccountSelectionActions'

function account(overrides: Partial<AccountListItem>): AccountListItem {
  return {
    id: 'acc_test',
    name: '测试账户',
    driverCode: 'gpt',
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    healthCheckModel: 'gpt-4o',
    healthCheckEndpointMode: 'chat_completions',
    schedulable: true,
    todayUsage: { requestCount: 0, totalTokens: 0, totalCost: 0 },
    permissions: { canEdit: true, canViewCredentials: true },
    ...overrides
  } as AccountListItem
}

it('本人列表子账户不可参与桌面与移动端批量选择，仍可单独编辑', () => {
  const child = account({ id: 'child', familyId: 'fam_test' })
  const parent = account({ id: 'fam_test', rowType: 'family' })
  const plain = account({})
  const selection = useAccountSelectionActions({ accounts: [child, parent, plain] })
  expect(canEditAccount(child)).toBe(true)
  expect(canSelectAccountForBatch(child)).toBe(false)
  expect(selection.rowSelection.value.getCheckboxProps(child).disabled).toBe(true)
  for (const item of [child, parent, plain]) selection.toggleAccountSelection(item)
  expect(selection.selectedAccounts.value).toEqual([parent, plain])
})

describe('canCloneAccount', () => {
  it('普通独立账户按既有权限可克隆', () => {
    expect(canCloneAccount(account({}))).toBe(true)
  })

  it('父容器行与子账户都不提供克隆', () => {
    expect(canCloneAccount(account({ rowType: 'family' }))).toBe(false)
    expect(canCloneAccount(account({ familyId: 'fam_test' }))).toBe(false)
  })

  it('授权账户不可克隆', () => {
    expect(canCloneAccount(account({ accessType: 'authorized' }))).toBe(false)
  })
})

describe('canUseAsTrafficMigrationTarget', () => {
  const groupIdForAccount = () => 'grp_test'

  it('普通独立账户可作为迁移目标', () => {
    expect(canUseAsTrafficMigrationTarget(
      account({ id: 'acc_source', ownerSystemAccountId: 'owner-1' }),
      account({ id: 'acc_target', ownerSystemAccountId: 'owner-1' }),
      groupIdForAccount
    )).toBe(true)
  })

  it('父容器行不得进入普通账户迁移目标候选', () => {
    expect(canUseAsTrafficMigrationTarget(
      account({ id: 'acc_source', ownerSystemAccountId: 'owner-1' }),
      account({ id: 'acc_family', rowType: 'family', ownerSystemAccountId: 'owner-1' }),
      groupIdForAccount
    )).toBe(false)
  })
})
