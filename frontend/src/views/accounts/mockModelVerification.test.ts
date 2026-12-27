import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AccountListItem, AccountSupportedEndpointMode as Mode } from '@/types/domain'
import type { HealthPath } from './accountModelHealth'
import { mockHealthPreview } from './mockModelRecovery'
import { modelVerificationTargets, verifyMockModel } from './mockModelVerification'

function sample(model: string, paths: HealthPath[] = []) {
  const account = {
    ...({ id: 'mock', name: '验证样例', capabilityDomain: 'chat', accessType: 'owner', status: 'active',
      permissions: { canEdit: true }, configRevision: 1, concurrencyLimit: 3, currentConcurrency: 0 } as AccountListItem),
    protocols: ['chat_completions', 'responses'],
    supportedModels: [{ model, matchMode: 'exact' as const }],
    mockTestCatalog: []
  }
  const summary = mockHealthPreview({
    normal: 0, abnormal: 0, unverified: 1, models: [{ model, status: 'unverified', paths }]
  })
  const item = summary.models[0]
  const run = (mode: Mode, signal = new AbortController().signal) => verifyMockModel(account, summary, item, mode, signal)
  const finish = async (mode: Mode) => {
    const result = run(mode)
    await vi.runAllTimersAsync()
    return result
  }
  return { account, summary, item, run, finish }
}

describe('模型健康明细的统一验证入口', () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })

  it('固定当前模型，优先异常组合，其次为正常组合，不接受未声明的协议', async () => {
    const { account, item, run } = sample('demo', [
      { protocol: 'chat_completions', mode: 'chat_json', status: 'normal' },
      { protocol: 'responses', mode: 'responses_sse', status: 'isolated' }
    ])
    expect(modelVerificationTargets(account, item)?.mode).toBe('responses_sse')
    item.paths.pop()
    expect(modelVerificationTargets(account, item)?.mode).toBe('chat_json')
    expect(await run('messages_sse')).toBeUndefined()
  })

  it('同一入口完成首次成功、正常转故障、冷却重试与恢复，报文不写回健康摘要', async () => {
    const { item, summary, finish, run } = sample('gpt-4.1-mini')
    const first = await finish('chat_json')
    expect(first).toMatchObject({ success: true, requestBody: { stream: false }, responseBody: { choices: expect.any(Array) } })
    expect(await finish('chat_json')).toMatchObject({ success: false, statusCode: 503 })
    expect(summary).toMatchObject({ normal: 0, abnormal: 1, unverified: 0 })
    expect(await finish('chat_json')).toMatchObject({ success: false, statusCode: 504 })
    expect(await run('chat_json')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(3000)
    expect(await finish('chat_json')).toMatchObject({ success: true, message: expect.stringContaining('解除') })
    expect(summary).toMatchObject({ normal: 1, abnormal: 0, unverified: 0 })
    expect(item.lastUsedAt).toBeUndefined()
    expect(JSON.stringify(summary)).not.toMatch(/checks|requestBody|responseBody|responseText|pong|ping/)
  })

  it('仅当次显示流式结果，超时没有虚构响应或状态码', async () => {
    const { finish } = sample('demo-model-3')
    expect(await finish('responses_sse')).toMatchObject({ responseText: expect.stringContaining('response.completed') })
    expect(await finish('chat_sse')).toMatchObject({
      success: false, statusCode: undefined, responseText: undefined, responseBody: undefined, responseHeaders: undefined
    })
  })

  it('关闭或停止时撤销对应的在途验证，旧任务不会影响下次验证', async () => {
    const { item, run, finish } = sample('gpt-4.1-mini')
    for (const status of ['unverified', 'normal', 'abnormal']) {
      const controller = new AbortController()
      const pending = run('chat_json', controller.signal)
      controller.abort()
      expect(await pending).toBeUndefined()
      expect(item.status).toBe(status)
      expect(item.paths[0]?.verification).not.toBe('running')
      expect(item.initialCheck).toBeUndefined()
      if (status !== 'abnormal') await finish('chat_json')
    }
    expect(item.paths[0].reason).toContain('503')
  })
})
