import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AccountListItem } from '@/types/domain'
import type { ModelHealthSummary } from './accountModelHealth'
import { mockHealthPreview, recoveryBlockedReason, verifyMockPath } from './mockModelRecovery'

function example() {
  const account = {
    id: 'demo', accessType: 'owner', configRevision: 1, status: 'active',
    concurrencyLimit: 1, currentConcurrency: 0, permissions: { canEdit: true }
  } as AccountListItem
  const source: ModelHealthSummary = {
    normal: 3, abnormal: 1, unverified: 96,
    models: [{
      model: 'test', status: 'partial', lastUsedAt: '2026-12-27T00:00:00Z',
      paths: [
        { protocol: 'messages', mode: 'messages_sse', status: 'normal' },
        { protocol: 'responses', mode: 'responses_json', status: 'isolated' }
      ]
    }]
  }
  const summary = mockHealthPreview(source)
  const item = summary.models[0]
  return { source, account, summary, item, path: item.paths[1] }
}

describe('模型健康明细的模拟验证恢复', () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it('同一路径只验证一次，失败保留隔离，冷却后手动重试成功才更新摘要', async () => {
    const { source, account, summary, item, path } = example()
    const verify = () => verifyMockPath(account, summary, item, path)
    const first = verify()
    expect(path.verification).toBe('running')
    expect(await verify()).toBeUndefined()
    await vi.runAllTimersAsync()
    expect(await first).toBe('failed')
    expect(path.status).toBe('isolated')
    expect(path.reason).toContain('504')
    expect(summary.abnormal).toBe(1)
    expect(await verify()).toBeUndefined()
    await vi.advanceTimersByTimeAsync(3000)
    const second = verify()
    await vi.runAllTimersAsync()
    expect(await second).toBe('succeeded')
    expect(summary).toMatchObject({ normal: 4, abnormal: 0, unverified: 96 })
    expect(item.status).toBe('normal')
    expect(path.status).toBe('normal')
    expect(item.lastUsedAt).toBe(source.models[0].lastUsedAt)
    expect(item.paths[0]).toEqual(source.models[0].paths[0])
    expect(source.abnormal).toBe(1)
    expect(mockHealthPreview(source)).toBe(summary)
    expect(await verify()).toBeUndefined()
  })

  it('还有别的隔离路径时仍为部分异常，休眠隔离可以手动验证', async () => {
    const { account, summary, item, path } = example()
    path.dormant = true
    path.verification = 'failed'
    item.paths.push({ protocol: 'responses', mode: 'responses_sse', status: 'isolated' })
    const run = verifyMockPath(account, summary, item, path)
    await vi.runAllTimersAsync()
    expect(await run).toBe('succeeded')
    expect(item.status).toBe('partial')
    expect(item.paths[2].status).toBe('isolated')
    expect(summary.abnormal).toBe(1)
  })

  it('无权限、禁探测、人工停用、并发已满及过期配置都不会解除隔离', async () => {
    const { account, summary, item, path } = example()
    const reason = () => recoveryBlockedReason(account, path, Date.now())
    account.permissions!.canEdit = false
    expect(reason()).toContain('无权')
    account.permissions!.canEdit = true
    path.recoveryBlockedReason = '禁止探测'
    expect(reason()).toBe('禁止探测')
    delete path.recoveryBlockedReason
    account.status = 'disabled'
    expect(reason()).toContain('停用')
    account.status = 'active'
    account.currentConcurrency = 1
    expect(reason()).toContain('已满')
    account.currentConcurrency = 0
    path.verification = 'failed'
    const run = verifyMockPath(account, summary, item, path)
    account.configRevision = 2
    await vi.runAllTimersAsync()
    expect(await run).toBeUndefined()
    expect(path.status).toBe('isolated')
    expect(summary.abnormal).toBe(1)
  })
})
