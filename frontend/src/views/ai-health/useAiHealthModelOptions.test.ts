import { afterEach, describe, expect, it, vi } from 'vitest'

import type { AiHealthModelOptionsResult } from '@/types/domain'
import { useAiHealthModelOptions } from './useAiHealthModelOptions'

afterEach(() => { vi.useRealTimers() })

describe('AI 健康监控模型候选', () => {
  it('按需加载并合并快速输入，旧响应不能覆盖新模型或在关闭后重新出现', async () => {
    vi.useFakeTimers()
    const pending: Array<{ signal: AbortSignal; resolve: (result: AiHealthModelOptionsResult) => void }> = []
    const request = vi.fn((_keyword: string, signal: AbortSignal) => new Promise<AiHealthModelOptionsResult>(resolve => {
      pending.push({ signal, resolve })
    }))
    const onError = vi.fn()
    const filter = useAiHealthModelOptions(request, onError)
    filter.search('hidden')
    expect(request).not.toHaveBeenCalled()
    filter.setOpen(true)
    expect(request).toHaveBeenCalledWith('', pending[0].signal)
    filter.search('v')
    filter.search(' vendor/B ')
    expect(pending[0].signal.aborted).toBe(true)
    await vi.runAllTimersAsync()
    expect(request).toHaveBeenCalledTimes(2)
    expect(request).toHaveBeenLastCalledWith('vendor/B', pending[1].signal)
    pending[1].resolve({ items: ['vendor/B'], hasMore: false })
    pending[0].resolve({ items: ['A'], hasMore: true })
    await Promise.resolve()
    expect(filter.options.value.map(item => item.value)).toEqual(['vendor/B'])
    expect(filter.truncated.value).toBe(false)
    filter.search('X')
    await vi.runAllTimersAsync()
    filter.setOpen(false)
    pending[2].resolve({ items: ['X'], hasMore: false })
    await Promise.resolve()
    expect(pending[2].signal.aborted).toBe(true)
    expect(filter.options.value).toEqual([])
    expect(filter.loading.value).toBe(false)
    expect(onError).not.toHaveBeenCalled()
  })

  it('浏览截断按服务端提示，重新打开失败时清空旧候选并透传错误', async () => {
    const error = new Error('候选加载失败')
    const request = vi.fn().mockResolvedValueOnce({ items: ['A'], hasMore: true }).mockRejectedValueOnce(error)
    const onError = vi.fn()
    const filter = useAiHealthModelOptions(request, onError)
    filter.setOpen(true)
    await Promise.resolve()
    expect(filter.truncated.value).toBe(true)
    filter.setOpen(false)
    filter.setOpen(true)
    await Promise.resolve()
    expect(onError).toHaveBeenCalledWith(error)
    expect(filter.options.value).toEqual([])
    expect(filter.truncated.value).toBe(false)
    expect(filter.loading.value).toBe(false)
  })
})
