import { beforeEach, describe, expect, it, vi } from 'vitest'
import { effectScope } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import { proxyPoolLabelForId } from '@/shared/proxyLabelCache'
import type { ProxyOptionItem } from '@/types/domain'
import { normalizeProxyPoolOptionItems, useAccountProxyOptions } from './useAccountProxyOptions'

vi.mock('@/api/client', () => ({
  api: {
    proxies: {
      options: vi.fn()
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

function poolOption(partial: Partial<ProxyOptionItem> & { id: string; name: string }): ProxyOptionItem {
  return {
    kind: 'pool',
    enabled: true,
    memberCount: 2,
    assignableMemberCount: 2,
    ...partial
  }
}

function setup(selectedPoolIds?: Array<string | undefined>) {
  let result!: ReturnType<typeof useAccountProxyOptions>
  effectScope().run(() => {
    result = useAccountProxyOptions({
      errorMessage: '加载代理池选项失败',
      scope: () => ({ selectedPoolIds })
    })
  })
  return result
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(api.proxies.options).mockResolvedValue([])
})

describe('useAccountProxyOptions 池-only 选项加载', () => {
  it('请求 GET /proxies/options 参数只含 keyword/limit/selectedPoolIds，不发送 kinds/selectedIds', async () => {
    const options = setup([' pool-b ', undefined, 'pool-a', 'pool-a'])
    vi.mocked(api.proxies.options).mockResolvedValue([
      poolOption({ id: 'pool-a', name: '池一', memberCount: 3, assignableMemberCount: 1 })
    ])

    await options.load(' 搜索词 ')

    expect(api.proxies.options).toHaveBeenCalledTimes(1)
    const params = vi.mocked(api.proxies.options).mock.calls[0]?.[0]
    expect(params).toEqual({
      keyword: '搜索词',
      limit: 50,
      selectedPoolIds: ['pool-a', 'pool-b']
    })
    expect(params).not.toHaveProperty('kinds')
    expect(params).not.toHaveProperty('selectedIds')
    expect(options.keyword.value).toBe(' 搜索词 ')
    expect(options.loading.value).toBe(false)
  })

  it('未选择池时不发送 selectedPoolIds', async () => {
    const options = setup([])
    await options.load()
    const params = vi.mocked(api.proxies.options).mock.calls[0]?.[0]
    expect(params).toEqual({ keyword: undefined, limit: 50 })
  })

  it('结果写入 pools 并回填池标签缓存（池名 + 成员统计）', async () => {
    const options = setup()
    vi.mocked(api.proxies.options).mockResolvedValue([
      poolOption({ id: 'pool-cache-load', name: '选项池', enabled: false, memberCount: 1, assignableMemberCount: 0 })
    ])

    await options.load()

    expect(options.pools.value).toEqual([
      {
        id: 'pool-cache-load',
        name: '选项池',
        kind: 'pool',
        enabled: false,
        memberCount: 1,
        assignableMemberCount: 0
      }
    ])
    expect(proxyPoolLabelForId('pool-cache-load')).toBe('选项池（1 个成员，0 个可分配），已停用')
  })

  it('加载失败提示池选项错误文案且保留旧 pools', async () => {
    const options = setup()
    vi.spyOn(console, 'error').mockImplementation(() => {})
    options.pools.value = [poolOption({ id: 'pool-existing', name: '已有池' })]
    vi.mocked(api.proxies.options).mockRejectedValueOnce(new Error('network down'))

    await options.load()

    expect(message.error).toHaveBeenCalledWith('加载代理池选项失败')
    expect(options.pools.value).toEqual([
      { id: 'pool-existing', name: '已有池', kind: 'pool', enabled: true, memberCount: 2, assignableMemberCount: 2 }
    ])
    expect(options.loading.value).toBe(false)
  })

  it('normalizeProxyPoolOptionItems 防御性过滤非池项', () => {
    const legacyProfileOption = { ...poolOption({ id: 'legacy-profile', name: '旧代理' }), kind: 'profile' } as unknown as ProxyOptionItem
    expect(normalizeProxyPoolOptionItems([
      poolOption({ id: 'pool-ok', name: '有效池' }),
      legacyProfileOption
    ])).toEqual([poolOption({ id: 'pool-ok', name: '有效池' })])
  })
})