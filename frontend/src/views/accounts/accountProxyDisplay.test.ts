import { describe, expect, it } from 'vitest'

import {
  PROXY_POOL_MISSING_LABEL,
  proxyPoolLabelForId
} from '@/shared/proxyLabelCache'
import type { AccountListItem } from '@/types/domain'
import { accountProxyPresentation, rememberAccountProxyLabel } from './accountProxyDisplay'

function accountRow(overrides: Partial<AccountListItem> = {}): AccountListItem {
  return {
    id: 'account-proxy-display',
    providerCode: 'gpt',
    name: '代理展示回归账户',
    type: 'api_key',
    credentials: {},
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    schedulable: true,
    ...overrides
  } as AccountListItem
}

describe('accountProxyPresentation', () => {
  it('无池绑定（proxyTargetType=null）不展示代理文案与 tooltip', () => {
    const presentation = accountProxyPresentation(accountRow({ proxyTargetType: null }))
    expect(presentation.kind).toBe('pool')
    expect(presentation.text).toBeUndefined()
    expect(presentation.tooltip).toBe('')
    expect(presentation.unavailable).toBe(false)
  })

  it('池绑定有租约成员且可用：池名 · 成员名', () => {
    const presentation = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-1',
      proxyPoolName: '出海代理池',
      proxyPoolEnabled: true,
      proxyPoolAssignableMemberCount: 2,
      proxyMemberProfileId: 'member-1',
      proxyMemberProfileName: '节点一',
      proxyMemberProfileType: 'socks5h',
      proxyMemberProfileEnabled: true
    }))
    expect(presentation.text).toBe('出海代理池 · 节点一')
    expect(presentation.tone).toBe('normal')
    expect(presentation.tooltip).toContain('代理池：出海代理池，剩余可分配成员 2 个')
  })

  it('池绑定无租约但有可分配成员：待分配（pending）', () => {
    const presentation = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-2',
      proxyPoolName: '待分配池',
      proxyPoolEnabled: true,
      proxyPoolAssignableMemberCount: 1
    }))
    expect(presentation.text).toBe('待分配池 · 待分配')
    expect(presentation.tone).toBe('pending')
    expect(presentation.tooltip).toContain('下次请求解析时自动分配')
  })

  it('租约成员不可用但池仍有可分配成员：待切换（pending）', () => {
    const presentation = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-3',
      proxyPoolName: '切换池',
      proxyPoolEnabled: true,
      proxyPoolAssignableMemberCount: 1,
      proxyMemberProfileId: 'member-3',
      proxyMemberProfileName: '旧节点',
      proxyMemberProfileEnabled: false
    }))
    expect(presentation.text).toBe('切换池 · 当前成员不可用（待切换）')
    expect(presentation.tone).toBe('pending')
    expect(presentation.unavailable).toBe(true)
  })

  it('池停用或无任何可分配成员：无可用成员（error）', () => {
    const disabled = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-4',
      proxyPoolName: '停用池',
      proxyPoolEnabled: false,
      proxyPoolAssignableMemberCount: 1
    }))
    expect(disabled.text).toBe('停用池 · 无可用成员')
    expect(disabled.tone).toBe('error')
    expect(disabled.unavailable).toBe(true)

    const empty = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-5',
      proxyPoolName: '空池',
      proxyPoolEnabled: true,
      proxyPoolAssignableMemberCount: 0
    }))
    expect(empty.text).toBe('空池 · 无可用成员')
    expect(empty.tone).toBe('error')
  })

  it('池名缺失（池已删除或不可见）显示统一占位，不回退裸池 ID', () => {
    const presentation = accountProxyPresentation(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-deleted-id',
      proxyPoolEnabled: true
    }))
    expect(presentation.text).toBe(PROXY_POOL_MISSING_LABEL)
    expect(presentation.text).not.toContain('pool-deleted-id')
    expect(presentation.unknown).toBe(true)
  })
})

describe('rememberAccountProxyLabel', () => {
  it('池绑定按池名回填池标签缓存', () => {
    rememberAccountProxyLabel(accountRow({
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-label-enabled',
      proxyPoolName: '出海代理池'
    }))
    expect(proxyPoolLabelForId('pool-label-enabled')).toBe('出海代理池')
  })

  // T358：父行（rowType=family）的池绑定存 shared_config，名称靠后端父行
  // 投影的 proxyPool* 字段回填；名称缺失（绑定已删除）不写缓存。
  it('族行绑定代理池时回填池名缓存，列表父行代理列显示池名', () => {
    const familyRow = accountRow({
      rowType: 'family',
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-family-t358',
      proxyPoolName: '族共享池',
      proxyPoolEnabled: true
    })
    rememberAccountProxyLabel(familyRow)
    expect(proxyPoolLabelForId('pool-family-t358')).toBe('族共享池')
    const presentation = accountProxyPresentation(familyRow)
    expect(presentation.kind).toBe('pool')
    expect(presentation.text).toBe('族共享池')
  })

  it('无池 id 或无池名时不写入缓存', () => {
    rememberAccountProxyLabel(accountRow({ proxyPoolName: '无 id 池' }))
    rememberAccountProxyLabel(accountRow({ proxyPoolId: 'pool-family-gone' }))
    expect(proxyPoolLabelForId('pool-family-gone')).toBeUndefined()
  })
})