import { describe, expect, it } from 'vitest'

import {
  PROXY_POOL_MISSING_LABEL,
  proxyPoolLabelForId,
  proxyPoolOptionLabel,
  proxyPoolSelectionForId,
  rememberProxyPoolLabel,
  rememberProxyPoolLabels,
  rememberProxyPoolSelection,
  type ProxyPoolOptionLike
} from './proxyLabelCache'
import type { ProxyPoolOptionSummary } from '@/types/domain'
import type { SelectOption } from './selectLabelCache'

function pool(partial: Partial<ProxyPoolOptionLike> & { id: string; name: string }): ProxyPoolOptionLike {
  return {
    enabled: true,
    memberCount: 2,
    assignableMemberCount: 2,
    ...partial
  }
}

describe('proxyPoolOptionLabel', () => {
  it('池选项标签为 池名（N 个成员，M 个可分配）', () => {
    expect(proxyPoolOptionLabel(pool({ id: 'pool-1', name: '池一' })))
      .toBe('池一（2 个成员，2 个可分配）')
    expect(proxyPoolOptionLabel({ id: 'pool-2', name: '池二', enabled: true, memberCount: 3, assignableMemberCount: 1 } as ProxyPoolOptionSummary))
      .toBe('池二（3 个成员，1 个可分配）')
  })

  it('停用池追加已停用提示', () => {
    expect(proxyPoolOptionLabel(pool({ id: 'pool-3', name: '停用池', enabled: false })))
      .toBe('停用池（2 个成员，2 个可分配），已停用')
  })

  it('无成员或无可分配成员追加提示', () => {
    expect(proxyPoolOptionLabel(pool({ id: 'pool-4', name: '空池', memberCount: 0, assignableMemberCount: 0 })))
      .toBe('空池（0 个成员，0 个可分配），无成员')
    expect(proxyPoolOptionLabel(pool({ id: 'pool-5', name: '全停用池', memberCount: 2, assignableMemberCount: 0 })))
      .toBe('全停用池（2 个成员，0 个可分配），无可分配成员')
  })

  it('缺失成员数字段按 0 处理', () => {
    expect(proxyPoolOptionLabel({ id: 'pool-6', name: '未知池', enabled: true }))
      .toBe('未知池（0 个成员，0 个可分配），无成员')
  })
})

describe('rememberProxyPoolLabels / proxyPoolLabelForId', () => {
  it('批量记录池标签', () => {
    rememberProxyPoolLabels([
      pool({ id: 'pool-cache-1', name: '缓存池一' }),
      pool({ id: 'pool-cache-2', name: '缓存池二', enabled: false })
    ])
    expect(proxyPoolLabelForId('pool-cache-1')).toBe('缓存池一（2 个成员，2 个可分配）')
    expect(proxyPoolLabelForId('pool-cache-2')).toBe('缓存池二（2 个成员，2 个可分配），已停用')
    expect(proxyPoolLabelForId('pool-cache-missing')).toBeUndefined()
  })

  it('rememberProxyPoolSelection 记录选中池标签', () => {
    rememberProxyPoolSelection({ id: 'pool-cache-3', name: '选中池' })
    expect(proxyPoolLabelForId('pool-cache-3')).toBe('选中池')
  })

  it('未传名称不写入缓存', () => {
    rememberProxyPoolLabel('pool-cache-4', '   ')
    expect(proxyPoolLabelForId('pool-cache-4')).toBeUndefined()
  })
})

describe('proxyPoolSelectionForId', () => {
  it('空白 id 返回 undefined', () => {
    expect(proxyPoolSelectionForId(undefined)).toBeUndefined()
    expect(proxyPoolSelectionForId('   ')).toBeUndefined()
  })

  it('优先从池列表解析（完整池选项标签）', () => {
    expect(proxyPoolSelectionForId('pool-10', [pool({ id: 'pool-10', name: '列表池' })]))
      .toEqual({ id: 'pool-10', name: '列表池（2 个成员，2 个可分配）' })
  })

  it('池列表未命中时回退选项列表', () => {
    const options: SelectOption[] = [{ label: '选项池', value: 'pool-11' }]
    expect(proxyPoolSelectionForId('pool-11', [], options)).toEqual({ id: 'pool-11', name: '选项池' })
  })

  it('再未命中时回退缓存，最终未命中返回 undefined', () => {
    rememberProxyPoolLabel('pool-12', '缓存池')
    expect(proxyPoolSelectionForId('pool-12')).toEqual({ id: 'pool-12', name: '缓存池' })
    expect(proxyPoolSelectionForId('pool-ghost')).toBeUndefined()
  })

  it('缺失占位常量用于已删除池展示', () => {
    expect(PROXY_POOL_MISSING_LABEL).toBe('代理池已删除或不可见')
  })
})