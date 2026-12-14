import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { effectScope } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import type { AccountOptionSummary, GroupOptionSummary } from '@/types/domain'
import type { AuthorizationUsageResourceFilters } from './authorizationUsageFilters'
import { useAuthorizationUsageResourceFilters } from './useAuthorizationUsageResourceFilters'

const mockMenuState = vi.hoisted(() => ({ isManagementView: true }))

vi.mock('@/api/client', () => ({
  api: {
    accounts: { options: vi.fn() },
    myAccounts: { options: vi.fn() },
    groups: { authorizationOptions: vi.fn() },
    myGroups: { authorizationOptions: vi.fn() }
  }
}))

vi.mock('@/composables/useScopedMenuView', async () => {
  const { computed } = await import('vue')
  return {
    useScopedMenuView: () => ({
      isManagementView: computed(() => mockMenuState.isManagementView),
      scopedSystemAccountId: (filterValue = 'all') => {
        if (!mockMenuState.isManagementView) return 'self-user-1'
        const value = filterValue.trim()
        return value && value !== 'all' ? value : undefined
      }
    })
  }
})

vi.mock('@/lib/antd', () => ({
  message: { success: vi.fn(), error: vi.fn(), warning: vi.fn() }
}))

function accountOption(id: string): AccountOptionSummary {
  return { id, name: `账户-${id}` } as AccountOptionSummary
}

function groupOption(id: string): GroupOptionSummary {
  return { id, name: `分组-${id}` }
}

function createFilters(overrides: Partial<AuthorizationUsageResourceFilters> = {}): AuthorizationUsageResourceFilters {
  return {
    resourceOwnerSystemAccountId: 'all',
    resourceType: 'all',
    resourceId: undefined,
    resourceAccount: undefined,
    resourceGroup: undefined,
    ...overrides
  }
}

function setup(filters: AuthorizationUsageResourceFilters, config: Parameters<typeof useAuthorizationUsageResourceFilters>[1] = {}) {
  let result!: ReturnType<typeof useAuthorizationUsageResourceFilters>
  effectScope().run(() => {
    result = useAuthorizationUsageResourceFilters(filters, config)
  })
  return result
}

beforeEach(() => {
  mockMenuState.isManagementView = true
  vi.clearAllMocks()
  localStorage.clear()
  vi.spyOn(console, 'error').mockImplementation(() => {})
  vi.spyOn(console, 'warn').mockImplementation(() => {})
  vi.mocked(api.accounts.options).mockResolvedValue([])
  vi.mocked(api.myAccounts.options).mockResolvedValue([])
  vi.mocked(api.groups.authorizationOptions).mockResolvedValue([])
  vi.mocked(api.myGroups.authorizationOptions).mockResolvedValue([])
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('useAuthorizationUsageResourceFilters.loadSelectedResourceOption', () => {
  it('账户类型按已选 ID 只补拉已选项，并写入账户选项与已选名称', async () => {
    vi.mocked(api.accounts.options).mockResolvedValue([accountOption('acc-1')])
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    await com.loadSelectedResourceOption()
    expect(api.accounts.options).toHaveBeenCalledTimes(1)
    expect(api.accounts.options).toHaveBeenCalledWith({ systemAccountId: 'owner-1', ids: ['acc-1'], limit: 1 })
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-1'])
    expect(com.groups.value).toEqual([])
    expect(filters.resourceId).toBe('acc-1')
    expect(filters.resourceAccount).toEqual({ id: 'acc-1', name: '账户-acc-1' })
    expect(message.warning).not.toHaveBeenCalled()
  })

  it('分组类型按已选 ID 只补拉已选项，并写入分组选项与已选名称', async () => {
    vi.mocked(api.groups.authorizationOptions).mockResolvedValue([groupOption('grp-1')])
    const filters = createFilters({ resourceType: 'group', resourceId: 'grp-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    await com.loadSelectedResourceOption()
    expect(api.groups.authorizationOptions).toHaveBeenCalledTimes(1)
    expect(api.groups.authorizationOptions).toHaveBeenCalledWith({ systemAccountId: 'owner-1', ids: ['grp-1'], limit: 1 })
    expect(com.groups.value.map((item) => item.id)).toEqual(['grp-1'])
    expect(com.accounts.value).toEqual([])
    expect(filters.resourceGroup).toEqual({ id: 'grp-1', name: '分组-grp-1' })
  })

  it('resourceType 为 all 时不发请求', async () => {
    const filters = createFilters({ resourceType: 'all', resourceId: 'acc-1' })
    const com = setup(filters)
    await com.loadSelectedResourceOption()
    expect(api.accounts.options).not.toHaveBeenCalled()
    expect(api.groups.authorizationOptions).not.toHaveBeenCalled()
    expect(com.accounts.value).toEqual([])
  })

  it('分组且未选资源归属用户（下拉禁用）时不发请求', async () => {
    const filters = createFilters({ resourceType: 'group', resourceId: 'grp-1', resourceOwnerSystemAccountId: 'all' })
    const com = setup(filters)
    expect(com.resourceGroupDisabled.value).toBe(true)
    await com.loadSelectedResourceOption()
    expect(api.groups.authorizationOptions).not.toHaveBeenCalled()
  })

  it('无已选资源 ID 时不发请求', async () => {
    const filters = createFilters({ resourceType: 'account', resourceId: undefined })
    const com = setup(filters)
    await com.loadSelectedResourceOption()
    expect(api.accounts.options).not.toHaveBeenCalled()
  })

  it('补拉失败时不弹提示、保持空占位', async () => {
    vi.mocked(api.accounts.options).mockRejectedValue(new Error('boom'))
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-404', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    await com.loadSelectedResourceOption()
    expect(message.error).not.toHaveBeenCalled()
    expect(com.accounts.value).toEqual([])
    // 加载失败（网络等临时错误）不清空已选筛选值。
    expect(filters.resourceId).toBe('acc-404')
    expect(filters.resourceAccount).toBeUndefined()
    expect(message.warning).not.toHaveBeenCalled()
  })

  it('补拉确认查不到时清空已选资源、提示并通知重新查询', async () => {
    vi.mocked(api.accounts.options).mockResolvedValue([])
    const filters = createFilters({
      resourceType: 'account',
      resourceId: 'acc-deleted',
      resourceAccount: { id: 'acc-deleted', name: '已删除账户' },
      resourceOwnerSystemAccountId: 'owner-1'
    })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadSelectedResourceOption()
    expect(filters.resourceId).toBeUndefined()
    expect(filters.resourceAccount).toBeUndefined()
    expect(message.warning).toHaveBeenCalledWith('已移除不存在或无权访问的授权对象，请重新选择')
    expect(onMissingSelectedResourceId).toHaveBeenCalledTimes(1)
  })

  it('分组类型补拉确认查不到时同样清空并提示', async () => {
    vi.mocked(api.groups.authorizationOptions).mockResolvedValue([])
    const filters = createFilters({
      resourceType: 'group',
      resourceId: 'grp-deleted',
      resourceGroup: { id: 'grp-deleted', name: '已删除分组' },
      resourceOwnerSystemAccountId: 'owner-1'
    })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadSelectedResourceOption()
    expect(filters.resourceId).toBeUndefined()
    expect(filters.resourceGroup).toBeUndefined()
    expect(message.warning).toHaveBeenCalledTimes(1)
    expect(onMissingSelectedResourceId).toHaveBeenCalledTimes(1)
  })

  it('候选加载内确认缺失时同样清空并提示，不重复通知', async () => {
    // 首页候选与按 ID 补拉都不含已选项：候选加载路径确认缺失。
    vi.mocked(api.accounts.options).mockResolvedValue([accountOption('acc-page-1')])
    const filters = createFilters({
      resourceType: 'account',
      resourceId: 'acc-deleted',
      resourceAccount: { id: 'acc-deleted', name: '已删除账户' },
      resourceOwnerSystemAccountId: 'owner-1'
    })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadAuthorizableResourceOptions()
    expect(filters.resourceId).toBeUndefined()
    expect(filters.resourceAccount).toBeUndefined()
    expect(message.warning).toHaveBeenCalledTimes(1)
    expect(onMissingSelectedResourceId).toHaveBeenCalledTimes(1)
  })

  it('无已选资源时不触发缺失处理', async () => {
    vi.mocked(api.accounts.options).mockResolvedValue([accountOption('acc-1')])
    const filters = createFilters({ resourceType: 'account', resourceId: undefined, resourceOwnerSystemAccountId: 'owner-1' })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadAuthorizableResourceOptions()
    expect(message.warning).not.toHaveBeenCalled()
    expect(onMissingSelectedResourceId).not.toHaveBeenCalled()
  })

  it('个人面补拉查不到时不清空已选资源：个人面 by-ids 看不到别人授权给自己的资源', async () => {
    mockMenuState.isManagementView = false
    vi.mocked(api.myAccounts.options).mockResolvedValue([])
    const filters = createFilters({
      resourceType: 'account',
      resourceId: 'acc-granted',
      resourceAccount: { id: 'acc-granted', name: '别人授权的账户' },
      resourceOwnerSystemAccountId: 'all'
    })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadSelectedResourceOption()
    expect(api.myAccounts.options).toHaveBeenCalledWith({ ids: ['acc-granted'], limit: 1 })
    expect(filters.resourceId).toBe('acc-granted')
    expect(filters.resourceAccount).toEqual({ id: 'acc-granted', name: '别人授权的账户' })
    expect(message.warning).not.toHaveBeenCalled()
    expect(onMissingSelectedResourceId).not.toHaveBeenCalled()
  })

  it('个人面候选不含已选资源时同样不清空', async () => {
    mockMenuState.isManagementView = false
    vi.mocked(api.myAccounts.options).mockResolvedValue([accountOption('acc-own-1')])
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-granted', resourceOwnerSystemAccountId: 'all' })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    await com.loadAuthorizableResourceOptions()
    expect(filters.resourceId).toBe('acc-granted')
    expect(message.warning).not.toHaveBeenCalled()
    expect(onMissingSelectedResourceId).not.toHaveBeenCalled()
  })

  it('切换到另一资源后，旧资源的缺失确认不清空新选择', async () => {
    let resolveFirst!: (value: AccountOptionSummary[]) => void
    vi.mocked(api.accounts.options).mockImplementation((params) => (params?.ids?.[0] === 'acc-a'
      ? new Promise<AccountOptionSummary[]>((resolve) => {
        resolveFirst = resolve
      })
      : Promise.resolve([accountOption('acc-b')])))
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-a', resourceOwnerSystemAccountId: 'owner-1' })
    const onMissingSelectedResourceId = vi.fn()
    const com = setup(filters, { onMissingSelectedResourceId })
    const pending = com.loadSelectedResourceOption()
    // acc-a 的补拉在途时深链接切到 acc-b：第二次补拉命中
    filters.resourceId = 'acc-b'
    await com.loadSelectedResourceOption()
    expect(filters.resourceAccount?.id).toBe('acc-b')
    // acc-a 的补拉这时才返回「查不到」
    resolveFirst([])
    await pending
    expect(filters.resourceId).toBe('acc-b')
    expect(filters.resourceAccount?.id).toBe('acc-b')
    expect(message.warning).not.toHaveBeenCalled()
    expect(onMissingSelectedResourceId).not.toHaveBeenCalled()
  })

  it('候选已含已选项时丢弃迟到的补拉，不重排已加载候选', async () => {
    let resolveSelected!: (value: AccountOptionSummary[]) => void
    // 已选项 acc-1 不在候选首位：若迟到补拉未被作废，并入后会把 acc-1 挪到首位
    vi.mocked(api.accounts.options).mockImplementation((params) => (params?.ids?.length
      ? new Promise<AccountOptionSummary[]>((resolve) => {
        resolveSelected = resolve
      })
      : Promise.resolve([accountOption('acc-2'), accountOption('acc-1')])))
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    const pending = com.loadSelectedResourceOption()
    await com.loadAuthorizableResourceOptions()
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-2', 'acc-1'])
    resolveSelected([accountOption('acc-1')])
    await pending
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-2', 'acc-1'])
  })

  it('补拉晚于候选加载且失败时不清空已加载候选', async () => {
    let rejectSelected!: (reason: Error) => void
    vi.mocked(api.accounts.options).mockImplementation((params) => (params?.ids?.length
      ? new Promise<AccountOptionSummary[]>((_, reject) => {
        rejectSelected = reject
      })
      : Promise.resolve([accountOption('acc-1'), accountOption('acc-2')])))
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    const pending = com.loadSelectedResourceOption()
    await com.loadAuthorizableResourceOptions()
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-1', 'acc-2'])
    rejectSelected(new Error('boom'))
    await pending
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-1', 'acc-2'])
  })

  it('候选加载内的按 ID 补齐失败时，迟到的补拉仍落地补上已选项', async () => {
    let resolveSelected!: (value: AccountOptionSummary[]) => void
    let byIdCalls = 0
    vi.mocked(api.accounts.options).mockImplementation((params) => {
      if (!params?.ids?.length) return Promise.resolve([accountOption('acc-page-1')])
      byIdCalls += 1
      // 第一次按 ID 是深链接补拉（挂起到候选加载之后），第二次是候选加载内的补齐（瞬时失败）
      if (byIdCalls === 1) {
        return new Promise<AccountOptionSummary[]>((resolve) => {
          resolveSelected = resolve
        })
      }
      return Promise.reject(new Error('boom'))
    })
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-late-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    const pending = com.loadSelectedResourceOption()
    await com.loadAuthorizableResourceOptions()
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-page-1'])
    expect(filters.resourceAccount).toBeUndefined()
    resolveSelected([accountOption('acc-late-1')])
    await pending
    expect(com.accounts.value.map((item) => item.id)).toEqual(['acc-late-1', 'acc-page-1'])
    expect(filters.resourceAccount).toEqual({ id: 'acc-late-1', name: '账户-acc-late-1' })
  })

  it('invalidate 之后迟到的补拉结果被丢弃', async () => {
    let resolveOptions!: (value: AccountOptionSummary[]) => void
    vi.mocked(api.accounts.options).mockImplementation(() => new Promise((resolve) => {
      resolveOptions = resolve
    }))
    const filters = createFilters({ resourceType: 'account', resourceId: 'acc-1', resourceOwnerSystemAccountId: 'owner-1' })
    const com = setup(filters)
    const pending = com.loadSelectedResourceOption()
    com.invalidate()
    resolveOptions([accountOption('acc-1')])
    await pending
    expect(com.accounts.value).toEqual([])
    expect(filters.resourceAccount).toBeUndefined()
  })
})
