import { describe, expect, it } from 'vitest'

import type { ProxyPoolOptionSummary, ProxyProfilePoolSummary } from '@/types/domain'
import { PROXY_POOL_MISSING_LABEL, proxyColumns, proxyPoolBindingLabel, proxyPoolDisplayName } from './proxyDisplay'
import { buildProxyPoolSelectOptions } from './proxyPoolOptions'

const poolOption: ProxyPoolOptionSummary = {
  id: 'pool-1',
  name: '出海池',
  kind: 'pool',
  enabled: true,
  memberCount: 3,
  assignableMemberCount: 2
}

describe('buildProxyPoolSelectOptions（D2）', () => {
  it('选项 = options 主窗口 ∪ 当前已选 pools（含停用池），回填不受上限截断', () => {
    const loaded: ProxyPoolOptionSummary[] = [
      poolOption,
      { ...poolOption, id: 'pool-2', name: '备用池', memberCount: 0, assignableMemberCount: 0 }
    ]
    const selectedPools: ProxyProfilePoolSummary[] = [
      { id: 'pool-1', name: '出海池', enabled: true },
      { id: 'pool-off', name: '停用池', enabled: false },
      { id: 'pool-missing', name: '', enabled: true }
    ]
    const options = buildProxyPoolSelectOptions({
      selectedIds: ['pool-1', 'pool-2', 'pool-off', 'pool-missing', 'pool-unknown'],
      loaded,
      known: new Map(),
      selectedPools
    })
    expect(options.map((option) => option.value)).toEqual([
      'pool-1',
      'pool-2',
      'pool-off',
      'pool-missing',
      'pool-unknown'
    ])
    expect(options[0]?.label).toBe('出海池（3 个成员，2 个可分配）')
    expect(options[1]?.label).toContain('备用池')
    expect(options[2]?.label).toBe('停用池（停用）')
    expect(options[3]?.label).toBe(PROXY_POOL_MISSING_LABEL)
    expect(options[4]?.label).toBe(PROXY_POOL_MISSING_LABEL)
  })

  it('已加载候选被搜索替换后，已选池仍从 known 缓存回显完整标签', () => {
    const known = new Map<string, ProxyPoolOptionSummary>([['pool-off', { ...poolOption, id: 'pool-off', name: '停用池', enabled: false }]])
    const options = buildProxyPoolSelectOptions({
      selectedIds: ['pool-off', 'pool-new'],
      loaded: [{ ...poolOption, id: 'pool-new', name: '新池' }],
      known,
      selectedPools: []
    })
    expect(options.map((option) => option.value)).toEqual(['pool-new', 'pool-off'])
    expect(options[1]?.label).toContain('停用池')
  })
})

describe('代理列表所属池展示（D2/T366）', () => {
  it('列表新增所属代理池列', () => {
    expect(proxyColumns.some((column) => column.key === 'pools' && column.title === '所属代理池')).toBe(true)
  })

  it('池名缺失显示占位「代理池已删除或不可见」，停用池带停用标记', () => {
    expect(proxyPoolDisplayName({ name: '' })).toBe('代理池已删除或不可见')
    expect(proxyPoolDisplayName({ name: '  ' })).toBe('代理池已删除或不可见')
    expect(proxyPoolDisplayName({ name: '池一' })).toBe('池一')
    expect(proxyPoolBindingLabel({ name: '', enabled: false })).toBe('代理池已删除或不可见')
    expect(proxyPoolBindingLabel({ name: '池一', enabled: false })).toBe('池一（停用）')
    expect(proxyPoolBindingLabel({ name: '池一', enabled: true })).toBe('池一')
  })
})