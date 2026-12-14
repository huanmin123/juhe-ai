import { describe, expect, it } from 'vitest'

import { proxyLabelForId, proxyPoolLabelForId } from '@/shared/proxyLabelCache'
import type { AccountListItem } from '@/types/domain'
import { accountProxyDisplay, accountProxyPresentation, rememberAccountProxyLabel } from './accountProxyDisplay'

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

describe('accountProxyDisplay', () => {
  it('列表行带代理展示字段时优先于候选回退', () => {
    expect(accountProxyDisplay(accountRow({
      proxyProfileId: 'proxy-row-on',
      proxyProfileName: '行内代理',
      proxyProfileType: 'http',
      proxyProfileEnabled: true
    }), { id: 'proxy-fallback', name: '候选代理', type: 'socks5', enabled: true }))
      .toEqual({ id: 'proxy-row-on', name: '行内代理', type: 'http', enabled: true })
  })

  it('代理不可用且行内无展示字段时返回 undefined', () => {
    expect(accountProxyDisplay(accountRow({
      proxyProfileId: 'proxy-row-missing',
      proxyProfileUnavailable: true
    }))).toBeUndefined()
  })
})

describe('rememberAccountProxyLabel', () => {
  it('按候选同款标签格式回填缓存（名称（类型））', () => {
    rememberAccountProxyLabel(accountRow({
      proxyProfileId: 'proxy-label-enabled',
      proxyProfileName: '出海代理',
      proxyProfileType: 'socks5h',
      proxyProfileEnabled: true
    }))
    expect(proxyLabelForId('proxy-label-enabled')).toBe('出海代理（socks5h）')
  })

  it('停用代理回填为名称（类型，已停用）', () => {
    rememberAccountProxyLabel(accountRow({
      proxyProfileId: 'proxy-label-disabled',
      proxyProfileName: '停用代理',
      proxyProfileType: 'http',
      proxyProfileEnabled: false
    }))
    expect(proxyLabelForId('proxy-label-disabled')).toBe('停用代理（http，已停用）')
  })

  it('无代理 id 或无名称时不写入缓存', () => {
    rememberAccountProxyLabel(accountRow({ proxyProfileName: '无 id 代理' }))
    rememberAccountProxyLabel(accountRow({ proxyProfileId: 'proxy-label-no-name', proxyProfileEnabled: false }))
    expect(proxyLabelForId('proxy-label-no-name')).toBeUndefined()
  })

  // T358：父行（rowType=family）的代理绑定存 shared_config，名称靠后端父行
  // 投影的 proxyProfile*/proxyPool* 字段回填；名称缺失（绑定已删除）不写缓存。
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
    expect(proxyLabelForId('pool-family-t358')).toBeUndefined()
    const presentation = accountProxyPresentation(familyRow)
    expect(presentation.kind).toBe('pool')
    expect(presentation.text).toBe('族共享池')
  })

  it('族行绑定代理档案时回填代理缓存', () => {
    rememberAccountProxyLabel(accountRow({
      rowType: 'family',
      proxyTargetType: 'profile',
      proxyProfileId: 'proxy-family-t358',
      proxyProfileName: '族共享代理',
      proxyProfileType: 'socks5',
      proxyProfileEnabled: true
    }))
    expect(proxyLabelForId('proxy-family-t358')).toBe('族共享代理（socks5）')
  })

  it('族行绑定指向已删除池（名称缺失）时不写入缓存', () => {
    rememberAccountProxyLabel(accountRow({
      rowType: 'family',
      proxyTargetType: 'pool',
      proxyPoolId: 'pool-family-gone'
    }))
    expect(proxyPoolLabelForId('pool-family-gone')).toBeUndefined()
  })
})
