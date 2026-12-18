import { describe, expect, it } from 'vitest'

import type { ProxyProfileMutationResult, ProxyProfileSummary } from '@/types/domain'
import {
  applyProxyMutation,
  buildProxyCreatePayload,
  buildProxyPatchPayload,
  hasProxyPatchChanges,
  reconcileProxyMutationList,
  type ProxyFormState
} from './proxyMutation'

function baseForm(overrides: Partial<ProxyFormState> = {}): ProxyFormState {
  return {
    name: '代理 A',
    description: '原说明',
    type: 'socks5h',
    host: '127.0.0.1',
    port: 7890,
    username: 'proxy-user',
    password: '',
    enabled: true,
    poolIds: [],
    ...overrides
  }
}

function row(overrides: Partial<ProxyProfileSummary> = {}): ProxyProfileSummary {
  return {
    id: 'proxy_1',
    name: '代理 A',
    description: '原说明',
    type: 'socks5h',
    host: '127.0.0.1',
    port: 7890,
    username: 'proxy-user',
    enabled: true,
    testStatus: 'unknown',
    pools: [{ id: 'pool-1', name: '池一', enabled: true }],
    updatedAt: '2026-12-18T00:00:00.000Z',
    ...overrides
  }
}

describe('proxyMutation poolIds 契约（D1/D2）', () => {
  it('create 有选中池时携带归一化 poolIds，空选择保持旧载荷形状', () => {
    const withPools = buildProxyCreatePayload(baseForm({ poolIds: [' pool-b ', 'pool-a', 'pool-b', ''] }))
    expect(withPools.poolIds).toEqual(['pool-a', 'pool-b'])
    const withoutPools = buildProxyCreatePayload(baseForm())
    expect('poolIds' in withoutPools).toBe(false)
  })

  it('patch 仅在有差量时提交 poolIds 完整目标集合（含空数组解除全部）', () => {
    const baseline = baseForm({ poolIds: ['pool-a'] })
    expect(buildProxyPatchPayload(baseline, baseForm({ poolIds: ['pool-a'] }))).toEqual({})
    expect(buildProxyPatchPayload(baseline, baseForm({ poolIds: [' pool-a '] }))).toEqual({})
    expect(hasProxyPatchChanges(baseline, baseForm({ poolIds: ['pool-a'] }))).toBe(false)
    expect(buildProxyPatchPayload(baseline, baseForm({ poolIds: ['pool-a', 'pool-b'] }))).toEqual({
      poolIds: ['pool-a', 'pool-b']
    })
    expect(buildProxyPatchPayload(baseForm({ poolIds: ['pool-a', 'pool-b'] }), baseForm({ poolIds: ['pool-b'] }))).toEqual({
      poolIds: ['pool-b']
    })
    expect(buildProxyPatchPayload(baseline, baseForm({ poolIds: [] }))).toEqual({ poolIds: [] })
    // 其他字段变更但池集合不变时不得携带 poolIds。
    expect(buildProxyPatchPayload(baseline, baseForm({ poolIds: ['pool-a'], port: 7891 }))).toEqual({ port: 7891 })
  })

  it('applyProxyMutation 无论 changed 分支都按响应 pools/updatedAt 覆盖列表行', () => {
    const current = row()
    const changedTrue: ProxyProfileMutationResult = {
      id: current.id,
      updatedAt: '2026-12-18T01:00:00.000Z',
      changed: true,
      values: { host: '10.0.0.1' },
      pools: [{ id: 'pool-2', name: '池二', enabled: false }]
    }
    const mergedTrue = applyProxyMutation(current, changedTrue)
    expect(mergedTrue.pools).toEqual(changedTrue.pools)
    expect(mergedTrue.updatedAt).toBe(changedTrue.updatedAt)
    expect(mergedTrue.host).toBe('10.0.0.1')

    const changedFalse: ProxyProfileMutationResult = {
      id: current.id,
      updatedAt: current.updatedAt,
      changed: false,
      values: {},
      pools: [{ id: 'pool-3', name: '池三', enabled: true }]
    }
    const mergedFalse = applyProxyMutation(current, changedFalse)
    expect(mergedFalse.pools).toEqual(changedFalse.pools)
    expect(mergedFalse.updatedAt).toBe(current.updatedAt)
    expect(mergedFalse.name).toBe(current.name)
  })

  it('reconcile 在 changed=false（updatedAt 未推进）时原位覆盖 pools，不重排也不误移除后续页行', () => {
    const first = row({ id: 'proxy_2', name: '代理 B' })
    const second = row({ id: 'proxy_1', name: '代理 A' })
    const mutation: ProxyProfileMutationResult = {
      id: second.id,
      updatedAt: second.updatedAt,
      changed: false,
      values: {},
      pools: [{ id: 'pool-9', name: '池九', enabled: true }]
    }
    const pageTwo = reconcileProxyMutationList([first, second], mutation, {
      keyword: '',
      page: 2,
      pageSize: 20,
      total: 22,
      accumulated: false
    })
    expect(pageTwo.items.map((item) => item.id)).toEqual([first.id, second.id])
    expect(pageTwo.items[1]?.pools).toEqual(mutation.pools)
    expect(pageTwo.total).toBe(22)

    const pageOne = reconcileProxyMutationList([first, second], mutation, {
      keyword: '',
      page: 1,
      pageSize: 20,
      total: 2,
      accumulated: false
    })
    expect(pageOne.items.map((item) => item.id)).toEqual([first.id, second.id])
  })

  it('reconcile 在 updatedAt 推进时按既有排序规则移至首位', () => {
    const first = row({ id: 'proxy_2', name: '代理 B' })
    const second = row({ id: 'proxy_1', name: '代理 A' })
    const mutation: ProxyProfileMutationResult = {
      id: second.id,
      updatedAt: '2026-12-19T00:00:00.000Z',
      changed: true,
      values: {},
      pools: [{ id: 'pool-9', name: '池九', enabled: true }]
    }
    const reconciled = reconcileProxyMutationList([first, second], mutation, {
      keyword: '',
      page: 1,
      pageSize: 20,
      total: 2,
      accumulated: false
    })
    expect(reconciled.items.map((item) => item.id)).toEqual([second.id, first.id])
    expect(reconciled.items[0]?.pools).toEqual(mutation.pools)
    expect(reconciled.items[0]?.updatedAt).toBe(mutation.updatedAt)
  })
})