import { computed, effectScope, ref } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import type { AccountListItem } from '@/types/domain'
import { useAccountTrafficMigration } from './useAccountTrafficMigration'

vi.mock('@/api/client', () => ({
  api: {
    accounts: {
      migrateTraffic: vi.fn(),
      migrateTrafficInbound: vi.fn()
    },
    myAccounts: {
      migrateTraffic: vi.fn(),
      migrateTrafficInbound: vi.fn()
    }
  }
}))

vi.mock('@/lib/antd', () => ({
  message: {
    error: vi.fn(),
    success: vi.fn(),
    warning: vi.fn()
  }
}))

function accountItem(overrides: Partial<AccountListItem> = {}): AccountListItem {
  return {
    id: 'acc-target',
    driverCode: 'gpt',
    providerProtocolProfileId: 'profile-gpt',
    name: '目标账户',
    status: 'active',
    schedulable: true,
    systemAccountId: 'sys-1',
    ownerSystemAccountId: 'sys-1',
    boundGroupId: 'grp-1',
    boundGroupName: '分组一',
    permissions: { canEdit: true, canViewCredentials: true },
    ...overrides
  } as AccountListItem
}

function setup(options: {
  accounts?: AccountListItem[]
  isManagementView?: boolean
  /** 只存在于覆盖候选池里的账户：分组解析一并覆盖，供候选池钩子用例使用。 */
  extraCandidates?: AccountListItem[]
  candidateAccountsForSource?: (source: AccountListItem) => AccountListItem[] | undefined
  searchCandidateAccounts?: (source: AccountListItem, keyword: string) => Promise<AccountListItem[]>
} = {}) {
  const accounts = ref(options.accounts ?? [
    accountItem(),
    accountItem({ id: 'acc-sibling', name: '同组账户' })
  ])
  const resolveAccount = (id: string) => (
    accounts.value.find((account) => account.id === id)
    ?? options.extraCandidates?.find((account) => account.id === id)
  )
  const loadData = vi.fn().mockResolvedValue(undefined)
  let result!: ReturnType<typeof useAccountTrafficMigration>
  const scope = effectScope()
  scope.run(() => {
    result = useAccountTrafficMigration({
      accountScopeParams: computed(() => undefined),
      accounts,
      candidateAccountsForSource: options.candidateAccountsForSource,
      searchCandidateAccounts: options.searchCandidateAccounts,
      extractApiErrorMessage: (_error, fallback) => fallback,
      groupIdForAccount: (id) => resolveAccount(id)?.boundGroupId,
      groupNameForAccount: (id) => resolveAccount(id)?.boundGroupName,
      isManagementView: computed(() => options.isManagementView ?? true),
      loadData
    })
  })
  return { ...result, accounts, loadData, scope }
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('useAccountTrafficMigration 全部迁入', () => {
  it('可调度目标默认进入全部迁入，不要求预选目标账户', () => {
    const hook = setup()
    hook.openTrafficMigration(hook.accounts.value[0])

    expect(hook.trafficMigrationModalOpen.value).toBe(true)
    expect(hook.trafficMigrationMode.value).toBe('inbound')
    expect(hook.trafficInboundAvailable.value).toBe(true)
    expect(hook.trafficMigrationForm.targetAccountId).toBe('')
  })

  it('重新打开迁入目标时清掉上一次的迁出目标', () => {
    const hook = setup()
    hook.trafficMigrationForm.targetAccountId = 'stale-target'
    hook.trafficMigrationForm.targetAccount = { id: 'stale-target', name: '上一次目标' }

    hook.openTrafficMigration(hook.accounts.value[0])

    expect(hook.trafficMigrationForm.targetAccountId).toBe('')
    expect(hook.trafficMigrationForm.targetAccount).toBeUndefined()
  })

  it('管理面全部迁入只调用 inbound 接口并刷新列表', async () => {
    vi.mocked(api.accounts.migrateTrafficInbound).mockResolvedValue({
      targetAccount: accountItem(),
      sourceAccountCount: 2,
      migratedSessionCount: 5,
      failedSourceCount: 0
    } as never)
    const hook = setup()
    hook.openTrafficMigration(hook.accounts.value[0])

    await hook.submitTrafficMigration()

    expect(api.accounts.migrateTrafficInbound).toHaveBeenCalledWith('acc-target', { systemAccountId: 'sys-1' })
    expect(api.accounts.migrateTraffic).not.toHaveBeenCalled()
    expect(hook.loadData).toHaveBeenCalledTimes(1)
    expect(message.success).toHaveBeenCalledWith('已把 5 个客户端会话改绑到 目标账户；其他账户状态不变')
    expect(hook.trafficMigrationModalOpen.value).toBe(false)
  })

  it('个人面全部迁入调用 my-accounts inbound 接口', async () => {
    vi.mocked(api.myAccounts.migrateTrafficInbound).mockResolvedValue({
      targetAccount: accountItem(),
      sourceAccountCount: 1,
      migratedSessionCount: 2,
      failedSourceCount: 0
    } as never)
    const hook = setup({ isManagementView: false })
    hook.openTrafficMigration(hook.accounts.value[0])

    await hook.submitTrafficMigration()

    expect(api.myAccounts.migrateTrafficInbound).toHaveBeenCalledWith('acc-target')
    expect(api.accounts.migrateTrafficInbound).not.toHaveBeenCalled()
  })

  it('部分来源失败时提示失败数量并保留成功会话数', async () => {
    vi.mocked(api.accounts.migrateTrafficInbound).mockResolvedValue({
      targetAccount: accountItem(),
      sourceAccountCount: 3,
      migratedSessionCount: 4,
      failedSourceCount: 1,
      failures: [{ accountId: 'acc-broken', name: '异常来源', message: 'Redis 会话亲和迁移失败' }]
    } as never)
    const hook = setup()
    hook.openTrafficMigration(hook.accounts.value[0])

    await hook.submitTrafficMigration()

    expect(message.warning).toHaveBeenCalledWith('已迁入 4 个会话；1 个来源账户处理失败：Redis 会话亲和迁移失败')
  })

  it('不满足迁入条件时退回迁出并预选同组目标', async () => {
    vi.mocked(api.accounts.migrateTraffic).mockResolvedValue({
      sourceAccount: accountItem({ status: 'temporary_unavailable' }),
      targetAccount: accountItem({ id: 'acc-sibling', name: '同组账户' }),
      migratedSessionCount: 3,
      sourceStatus: 'unchanged'
    } as never)
    const hook = setup({
      accounts: [
        accountItem({ status: 'temporary_unavailable' }),
        accountItem({ id: 'acc-sibling', name: '同组账户' })
      ]
    })
    hook.openTrafficMigration(hook.accounts.value[0])

    expect(hook.trafficMigrationMode.value).toBe('outbound')
    expect(hook.trafficInboundAvailable.value).toBe(false)
    expect(hook.trafficMigrationForm.targetAccountId).toBe('acc-sibling')

    await hook.submitTrafficMigration()

    expect(api.accounts.migrateTraffic).toHaveBeenCalledWith('acc-target', {
      targetAccountId: 'acc-sibling',
      sourceStatus: 'unchanged'
    }, { systemAccountId: 'sys-1' })
    expect(api.accounts.migrateTrafficInbound).not.toHaveBeenCalled()
  })

  it('方向切回迁入在目标不可用时被拒绝', () => {
    const hook = setup({
      accounts: [
        accountItem({ status: 'temporary_unavailable' }),
        accountItem({ id: 'acc-sibling', name: '同组账户' })
      ]
    })
    hook.openTrafficMigration(hook.accounts.value[0])

    hook.trafficMigrationMode.value = 'inbound'

    expect(hook.trafficMigrationMode.value).toBe('outbound')
    expect(message.warning).toHaveBeenCalledWith('当前账户不满足迁入条件，需正常可调度且已加入启用分组')
  })
})

describe('useAccountTrafficMigration 按来源覆盖候选池', () => {
  // 来源不满足迁入条件（走迁出）；覆盖池账户不在 accounts 里，只能经钩子进入候选。
  function setupWithPoolHook(matchSource: boolean) {
    return setup({
      accounts: [accountItem({ status: 'temporary_unavailable' })],
      extraCandidates: [accountItem({ id: 'acc-extra', name: '覆盖池账户' })],
      candidateAccountsForSource: (source) => (matchSource ? [source, accountItem({ id: 'acc-extra', name: '覆盖池账户' })] : undefined)
    })
  }

  it('来源命中覆盖时，目标下拉、默认目标与提交校验都取自覆盖池', async () => {
    vi.mocked(api.accounts.migrateTraffic).mockResolvedValue({
      sourceAccount: accountItem({ status: 'temporary_unavailable' }),
      targetAccount: accountItem({ id: 'acc-extra', name: '覆盖池账户' }),
      migratedSessionCount: 2,
      sourceStatus: 'unchanged'
    } as never)
    const hook = setupWithPoolHook(true)
    hook.openTrafficMigration(hook.accounts.value[0])

    expect(hook.trafficMigrationMode.value).toBe('outbound')
    expect(hook.trafficMigrationTargetOptions.value.map((option) => option.value)).toEqual(['acc-extra'])
    expect(hook.trafficMigrationForm.targetAccountId).toBe('acc-extra')

    await hook.submitTrafficMigration()

    expect(api.accounts.migrateTraffic).toHaveBeenCalledWith('acc-target', {
      targetAccountId: 'acc-extra',
      sourceStatus: 'unchanged'
    }, { systemAccountId: 'sys-1' })
  })

  it('关键字搜索结果并入候选池：跨页目标可选择并提交', async () => {
    const source = accountItem({ id: 'acc-source', name: '来源账户', status: 'temporary_unavailable' })
    const remote = accountItem({ id: 'acc-remote', name: '跨页目标' })
    const searchCandidateAccounts = vi.fn().mockResolvedValue([remote])
    const hook = setup({
      accounts: [source],
      searchCandidateAccounts
    })
    hook.openTrafficMigration(source)
    await hook.searchTrafficMigrationTargets('跨页')
    expect(searchCandidateAccounts).toHaveBeenLastCalledWith(source, '跨页')
    expect(hook.trafficMigrationTargetOptions.value.map((option) => option.value)).toContain('acc-remote')

    hook.trafficMigrationForm.targetAccountId = 'acc-remote'
    vi.mocked(api.accounts.migrateTraffic).mockResolvedValue({
      sourceAccount: source,
      targetAccount: remote,
      migratedSessionCount: 1,
      sourceStatus: 'unchanged'
    } as never)
    await hook.submitTrafficMigration()

    expect(api.accounts.migrateTraffic).toHaveBeenCalledWith('acc-source', {
      targetAccountId: 'acc-remote',
      sourceStatus: 'unchanged'
    }, { systemAccountId: 'sys-1' })
  })

  it('钩子未命中时沿用 accounts，不在 accounts 里的账户不能成为目标', async () => {
    const hook = setupWithPoolHook(false)
    hook.openTrafficMigration(hook.accounts.value[0])

    expect(hook.trafficMigrationTargetOptions.value).toEqual([])
    expect(message.warning).toHaveBeenCalledWith('当前没有可迁移到的同分组可用账户')

    hook.trafficMigrationForm.targetAccountId = 'acc-extra'
    await hook.submitTrafficMigration()

    expect(message.warning).toHaveBeenCalledWith('请选择同分组内正常可用的目标账户')
    expect(api.accounts.migrateTraffic).not.toHaveBeenCalled()
  })
})
