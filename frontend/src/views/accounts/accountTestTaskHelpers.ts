import axios from 'axios'

import type { AccountTestTask } from '@/types/domain'

export const accountTestPollIntervalMs = 3000
/**
 * 本地排队兜底窗口（与服务器 sweep 的 testQueuedMaxWaitMS 同值）。
 * 排队超时的权威收口在服务器侧（sweep 每 2s 扫描 queued 超限任务自动失败），
 * 前端这个窗口只是「服务器长期无响应」时的纯本地兜底，基准 = 本地提交时刻。
 */
export const accountTestQueuedWindowMs = 10 * 60_000
export const accountDiagnosticAttemptTimeoutsMs = [20_000, 30_000, 40_000] as const
export const accountImageDiagnosticAttemptTimeoutsMs = [120_000] as const
/** 后端诊断预算之上的保护缓冲，避免前端在 90.0s 零余量抢杀正在落库的诊断结果。 */
export const accountTestTaskWaitBufferMs = 10_000
export function accountTestDiagnosticBudgetMs(
  testEndpointMode?: AccountTestTask['testEndpointMode']
): number {
  // 账户多 key 退役（设计 §5.7）：手动测试退回单 key 探测，诊断预算 = 单 key
  // 各次尝试超时之和，不再按池规模分批放大。
  const timeouts = testEndpointMode === 'images_json'
    ? accountImageDiagnosticAttemptTimeoutsMs
    : accountDiagnosticAttemptTimeoutsMs
  return timeouts.reduce((sum, timeoutMs) => sum + timeoutMs, 0)
}

export function accountTestTaskMaxWaitMs(
  testEndpointMode?: AccountTestTask['testEndpointMode']
): number {
  return accountTestDiagnosticBudgetMs(testEndpointMode) + accountTestTaskWaitBufferMs
}

export function isAbortError(error: unknown): boolean {
  return axios.isCancel(error) || (error instanceof DOMException && error.name === 'AbortError')
}

export async function waitForPollDelay(signal: AbortSignal, maxDelayMs = accountTestPollIntervalMs): Promise<void> {
  if (signal.aborted) {
    throw new DOMException('测试已停止', 'AbortError')
  }
  const delayMs = Math.min(accountTestPollIntervalMs, Math.max(0, maxDelayMs))
  if (delayMs <= 0) return
  await new Promise<void>((resolve, reject) => {
    let settled = false
    const timer = window.setTimeout(() => finish(), delayMs)
    const finish = (error?: Error) => {
      if (settled) return
      settled = true
      window.clearTimeout(timer)
      signal.removeEventListener('abort', onAbort)
      if (error) {
        reject(error)
        return
      }
      resolve()
    }
    const onAbort = () => finish(new DOMException('测试已停止', 'AbortError'))
    signal.addEventListener('abort', onAbort, { once: true })
    if (signal.aborted) {
      onAbort()
    }
  })
}
