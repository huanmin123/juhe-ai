import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AccountListItem } from '@/types/domain'
import type { HealthPath } from './accountModelHealth'
import { mockHealthPreview, verifyMockPath } from './mockModelRecovery'
import { recheckMockPath } from './mockPathRecheck'

const lastSuccess = '2026-12-26T08:25:00Z'
const lastCheck = '2026-12-26T08:00:00Z'

function example(model: string, mode: HealthPath['mode']) {
  const account = {
    ...({ capabilityDomain: 'chat', accessType: 'owner', status: 'active', permissions: { canEdit: true },
      configRevision: 1, concurrencyLimit: 3, currentConcurrency: 0 } as AccountListItem),
    protocols: ['chat_completions', 'responses'],
    supportedModels: [{ model, matchMode: 'exact' as const }],
    mockTestCatalog: []
  }
  const summary = mockHealthPreview({
    normal: 1, abnormal: 0, unverified: 0,
    models: [{
      model, status: 'normal', lastSuccessAt: lastSuccess, lastUsedAt: lastSuccess,
      paths: [{ status: 'normal', protocol: mode === 'responses_sse' ? 'responses' : 'chat_completions',
        mode, lastSuccessAt: lastSuccess, lastCheckedAt: lastCheck }]
    }]
  })
  const item = summary.models[0]
  const path = item.paths[0]
  const run = () => recheckMockPath(account, summary, item, path)
  const finish = async () => {
    const result = run()
    await vi.runAllTimersAsync()
    return result
  }
  return { account, summary, item, path, run, finish }
}

describe('正常模型路径重新验证', () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it('验证中仍为正常且不可重复提交，成功只更新健康时间', async () => {
    const { item, path, summary, run } = example('gpt-4.1', 'chat_sse')
    const result = run()
    expect(path).toMatchObject({ status: 'normal', verification: 'running', lastCheckedAt: lastCheck })
    expect(item.status).toBe('normal')
    expect(await run()).toBeUndefined()
    await vi.runAllTimersAsync()
    expect(await result).toBe('normal')
    expect(path.lastCheckedAt).not.toBe(lastCheck)
    expect(path.lastSuccessAt).toBe(path.lastCheckedAt)
    expect(item.lastSuccessAt).toBe(path.lastSuccessAt)
    expect(item.lastUsedAt).toBe(lastSuccess)
    expect(summary).toMatchObject({ normal: 1, abnormal: 0 })
  })

  it('明确故障隔离目标，其他组合尚未验证时仅计一次异常，恢复仍须单独发起', async () => {
    const { account, item, path, summary, finish, run } = example('gpt-4.1-mini', 'chat_json')
    expect(await finish()).toBe('isolated')
    expect(path).toMatchObject({ status: 'isolated', lastSuccessAt: lastSuccess })
    expect(path.reason).toContain('503')
    expect(item.status).toBe('abnormal')
    expect(summary).toMatchObject({ normal: 0, abnormal: 1 })
    expect(account.status).toBe('active')
    expect(await run()).toBeUndefined()
    const recovery = verifyMockPath(account, summary, item, path)
    await vi.runAllTimersAsync()
    expect(await recovery).toBe('failed')
    expect(path.status).toBe('isolated')
  })

  it('同模型另一形态正常时只标记部分异常，重新验证正常形态不解除隔离', async () => {
    const { account, summary, item, path, finish } = example('gpt-4.1-mini', 'chat_json')
    item.paths.push({ protocol: 'chat_completions', mode: 'chat_sse', status: 'normal' })
    await finish()
    expect(item.status).toBe('partial')
    const other = recheckMockPath(account, summary, item, item.paths[1])
    await vi.runAllTimersAsync()
    expect(await other).toBe('normal')
    expect(item.status).toBe('partial')
    expect(path.status).toBe('isolated')
    expect(summary).toMatchObject({ normal: 0, abnormal: 1 })
  })

  it('超时保留原状态和最近成功时间，记录检测时间与原因', async () => {
    const { item, path, summary, finish } = example('gpt-5', 'responses_sse')
    expect(await finish()).toBe('unknown')
    expect(path).toMatchObject({ status: 'normal', lastSuccessAt: lastSuccess })
    expect(path.reason).toContain('超时')
    expect(path.lastCheckedAt).not.toBe(lastCheck)
    expect(item).toMatchObject({ status: 'normal', lastSuccessAt: lastSuccess })
    expect(summary).toMatchObject({ normal: 1, abnormal: 0 })
  })

  it('跳过无权、停用及过期配置，不写迟到结果', async () => {
    const { account, path, run } = example('gpt-4.1-mini', 'chat_json')
    account.permissions!.canEdit = false
    expect(await run()).toBeUndefined()
    account.permissions!.canEdit = true
    account.status = 'disabled'
    expect(await run()).toBeUndefined()
    account.status = 'active'
    const pending = run()
    account.configRevision = 2
    await vi.runAllTimersAsync()
    expect(await pending).toBeUndefined()
    expect(path).toMatchObject({ status: 'normal', lastCheckedAt: lastCheck })
    expect(path.verification).toBeUndefined()
  })
})
