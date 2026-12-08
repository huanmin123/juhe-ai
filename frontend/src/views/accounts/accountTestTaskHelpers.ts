import axios from 'axios'

import { serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountTestTask } from '@/types/domain'

export const accountTestPollIntervalMs = 3000
/** Compatibility fallback when older DTOs omit queuedDeadlineAt; server responses normally provide it. */
export const accountTestLegacyQueuedFallbackMaxWaitMs = 10 * 60_000
export const accountDiagnosticAttemptTimeoutsMs = [20_000, 30_000, 40_000] as const
export const accountImageDiagnosticAttemptTimeoutsMs = [120_000] as const
/** 后端诊断预算之上的保护缓冲，避免前端在 90.0s 零余量抢杀正在落库的诊断结果。 */
export const accountTestTaskWaitBufferMs = 10_000
/** 与后端 probePoolDetailed 并发度（3）对齐，用于多 Key 分批估算等待上限。 */
export const accountTestPoolKeyConcurrency = 3

export function accountTestApiKeyCount(
  account?: { apiKeyRuntime?: { total?: number }; credentials?: { api_keys?: string[] } } | null
): number {
  const apiKeys = account?.credentials?.api_keys
  if (Array.isArray(apiKeys) && apiKeys.length > 0) {
    const nonEmptyCount = apiKeys.filter((item) => typeof item === 'string' && item.trim().length > 0).length
    if (nonEmptyCount > 0) return nonEmptyCount
  }
  const runtimeTotal = account?.apiKeyRuntime?.total
  if (typeof runtimeTotal === 'number' && Number.isInteger(runtimeTotal) && runtimeTotal > 0) {
    return runtimeTotal
  }
  return 1
}

export function accountTestDiagnosticBudgetMs(
  testEndpointMode?: AccountTestTask['testEndpointMode'],
  apiKeyCount = 1
): number {
  const timeouts = testEndpointMode === 'images_json'
    ? accountImageDiagnosticAttemptTimeoutsMs
    : accountDiagnosticAttemptTimeoutsMs
  const singleKeyMs = timeouts.reduce((sum, timeoutMs) => sum + timeoutMs, 0)
  const normalizedCount = Number.isFinite(apiKeyCount) ? Math.max(1, Math.floor(apiKeyCount || 1)) : 1
  const batches = Math.ceil(normalizedCount / accountTestPoolKeyConcurrency)
  return singleKeyMs * batches
}

export function accountTestTaskMaxWaitMs(
  testEndpointMode?: AccountTestTask['testEndpointMode'],
  apiKeyCount = 1
): number {
  return accountTestDiagnosticBudgetMs(testEndpointMode, apiKeyCount) + accountTestTaskWaitBufferMs
}

export function accountTestTaskRemainingWaitMs(
  task: AccountTestTask,
  nowMs = Date.now(),
  apiKeyCount = 1
): number {
  if (task.status !== 'running') {
    return accountTestPollIntervalMs
  }
  const startedAt = parseTaskTime(task.startedAt)
  if (startedAt === undefined) {
    return 0
  }
  return Math.max(0, accountTestTaskMaxWaitMs(task.testEndpointMode, apiKeyCount) - (nowMs - startedAt))
}

export function accountTestTaskQueuedDeadlineMs(task: AccountTestTask): number | undefined {
  if (task.status !== 'queued') return undefined
  const deadline = parseTaskTime(task.queuedDeadlineAt)
  if (deadline !== undefined) return deadline
  const queuedAt = parseTaskTime(task.queuedAt)
  return queuedAt === undefined ? undefined : queuedAt + accountTestLegacyQueuedFallbackMaxWaitMs
}

export function parseTaskTime(value?: string): number | undefined {
  return serverDateTimeTimestamp(value)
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
