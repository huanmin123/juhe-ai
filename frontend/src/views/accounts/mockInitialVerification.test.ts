import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import { mockHealthPreview, verifyMockPath } from './mockModelRecovery'
import { unverifiedTargets, verifyUnobservedPath } from './mockInitialVerification'

function sample(model = 'demo-model-1') {
  const account = {
    ...({ capabilityDomain: 'chat', status: 'active', accessType: 'owner', permissions: { canEdit: true },
      configRevision: 1, concurrencyLimit: 2, currentConcurrency: 0 } as AccountListItem),
    protocols: ['chat_completions', 'responses'],
    supportedModels: [{ model, matchMode: 'exact' as const }],
    mockTestCatalog: [{ value: 'known', label: 'known', supportedApiProtocols: ['responses' as const] }]
  }
  const summary = mockHealthPreview({
    normal: 3, abnormal: 1, unverified: 96,
    models: [{ model, status: 'unverified', paths: [] }]
  })
  const item = summary.models[0]
  const modes = () => unverifiedTargets(account, item).map(o => o.value)
  const run = (mode: AccountSupportedEndpointMode) => verifyUnobservedPath(account, summary, item, mode)
  const finish = async (mode: AccountSupportedEndpointMode) => {
    const check = run(mode)
    await vi.runAllTimersAsync()
    return check
  }
  return { account, summary, item, modes, run, finish }
}

describe('模型健康明细的立即验证', () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it('优先推荐目录匹配的组合，排除正常和已隔离的路径，保留同协议的其他形态', () => {
    const { modes, item } = sample('known')
    expect(modes()).toEqual(['responses_sse', 'responses_json', 'chat_sse', 'chat_json'])
    item.paths.push(
      { mode: 'responses_sse', protocol: 'responses', status: 'normal' },
      { mode: 'chat_json', protocol: 'chat_completions', status: 'isolated' }
    )
    expect(modes()).toEqual(['responses_json', 'chat_sse'])
    expect(item.initialCheck).toBeUndefined()
  })

  it('只验证确认的组合，禁止重复提交，第二条成功不重复计算模型或更新最近使用', async () => {
    const { item, summary, run, finish, modes } = sample()
    const check = run('responses_json')
    expect(item.initialCheck?.state).toBe('running')
    expect(await run('responses_json')).toBeUndefined()
    await vi.runAllTimersAsync()
    expect(await check).toMatchObject({ status: 'normal' })
    expect(item.paths).toMatchObject([{ mode: 'responses_json', protocol: 'responses', status: 'normal' }])
    expect(item.lastSuccessAt).toBeTruthy()
    expect(modes()).not.toContain('responses_json')
    expect(await run('responses_json')).toBeUndefined()
    await finish('chat_json')
    expect(summary).toMatchObject({ normal: 4, abnormal: 1, unverified: 95 })
    expect(item.lastUsedAt).toBeUndefined()
  })

  it('明确故障只隔离当前组合，其他组合成功仍计部分异常，可继续按原规则恢复', async () => {
    const { account, summary, item, finish, modes } = sample('demo-model-2')
    await finish('chat_sse')
    expect(item.status).toBe('abnormal')
    expect(item.paths[0].status).toBe('isolated')
    expect(modes()).not.toContain('chat_sse')
    await finish('chat_json')
    expect(item.status).toBe('partial')
    expect(summary).toMatchObject({ normal: 3, abnormal: 2, unverified: 95 })
    const recover = verifyMockPath(account, summary, item, item.paths[0])
    await vi.runAllTimersAsync()
    expect(await recover).toBe('failed')
    expect(item.paths[1].status).toBe('normal')
  })

  it('超时不增加健康证据或修改摘要，仍允许再次验证', async () => {
    const { item, summary, finish, modes } = sample('demo-model-3')
    expect(await finish('chat_sse')).toMatchObject({ status: 'unknown' })
    expect(item).toMatchObject({ status: 'unverified', paths: [], initialCheck: { state: 'unknown' } })
    expect(modes()).toContain('chat_sse')
    expect(summary).toMatchObject({ normal: 3, abnormal: 1, unverified: 96 })
    await finish('responses_sse')
    expect(item.initialCheck).toBeUndefined()
    expect(item.status).toBe('normal')
  })

  it('不为停用账户、未声明的协议或过期配置写入结果', async () => {
    const { account, item, run } = sample()
    account.status = 'disabled'
    expect(await run('chat_sse')).toBeUndefined()
    account.status = 'active'
    expect(await run('messages_json')).toBeUndefined()
    const check = run('chat_sse')
    account.configRevision = 2
    await vi.runAllTimersAsync()
    expect(await check).toBeUndefined()
    expect(item.initialCheck).toBeUndefined()
    expect(item.paths).toHaveLength(0)
  })
})
