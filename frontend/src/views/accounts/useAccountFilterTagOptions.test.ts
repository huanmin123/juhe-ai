import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { computed } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import type { AccountTagSummary } from '@/types/domain'
import type { AccountScopeParams } from './accountOperationScope'
import { useAccountFilterTagOptions } from './useAccountFilterTagOptions'

vi.mock('@/api/client', () => ({
  api: {
    accounts: { tags: vi.fn() },
    myAccounts: { tags: vi.fn() }
  }
}))

vi.mock('@/lib/antd', () => ({
  message: { success: vi.fn(), error: vi.fn(), warning: vi.fn() }
}))

function tag(id: string): AccountTagSummary {
  return { id, name: `标签-${id}` } as AccountTagSummary
}

function setup(selectedTagIds: string[] = [], onMissingSelectedIds?: (ids: string[]) => void) {
  return useAccountFilterTagOptions({
    accountScopeParams: computed<AccountScopeParams>(() => ({ systemAccountId: 'sys-1' })),
    isManagementView: computed(() => true),
    selectedTagIds: () => selectedTagIds,
    onMissingSelectedIds
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.spyOn(console, 'error').mockImplementation(() => {})
  vi.mocked(api.accounts.tags).mockResolvedValue([])
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('useAccountFilterTagOptions 已选标签缺失清理', () => {
  it('候选不含已选标签时回调缺失 ID 并提示', async () => {
    vi.mocked(api.accounts.tags).mockResolvedValue([tag('t1')])
    const onMissingSelectedIds = vi.fn()
    const com = setup(['t1', 't-ghost'], onMissingSelectedIds)
    await com.load()
    expect(onMissingSelectedIds).toHaveBeenCalledWith(['t-ghost'])
    expect(message.warning).toHaveBeenCalledWith('已移除不存在的标签，请重新选择')
    expect(com.options.value.map((item) => item.id)).toEqual(['t1'])
  })

  it('候选包含全部已选标签时不动选择、不提示', async () => {
    vi.mocked(api.accounts.tags).mockResolvedValue([tag('t1'), tag('t2')])
    const onMissingSelectedIds = vi.fn()
    const com = setup(['t1', 't2'], onMissingSelectedIds)
    await com.load()
    expect(onMissingSelectedIds).not.toHaveBeenCalled()
    expect(message.warning).not.toHaveBeenCalled()
  })

  it('无已选标签时不比对、不提示', async () => {
    vi.mocked(api.accounts.tags).mockResolvedValue([tag('t1')])
    const onMissingSelectedIds = vi.fn()
    const com = setup([], onMissingSelectedIds)
    await com.load()
    expect(onMissingSelectedIds).not.toHaveBeenCalled()
    expect(message.warning).not.toHaveBeenCalled()
  })

  it('加载失败时保留已选项、不回调也不提示缺失', async () => {
    vi.mocked(api.accounts.tags).mockRejectedValue(new Error('boom'))
    const onMissingSelectedIds = vi.fn()
    const com = setup(['t-ghost'], onMissingSelectedIds)
    await com.load()
    expect(onMissingSelectedIds).not.toHaveBeenCalled()
    expect(message.warning).not.toHaveBeenCalled()
    expect(message.error).toHaveBeenCalledTimes(1)
    expect(com.options.value).toEqual([])
  })
})
