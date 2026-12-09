import type { AccountListItem, AccountTestResult, AccountTestTask } from '@/types/domain'

import { type AccountTestEndpointMode, failedAccountTestResult } from './accountTestFlow'
import {
  accountTestApiKeyCount,
  accountTestQueuedWindowMs,
  accountTestTaskMaxWaitMs,
  waitForPollDelay
} from './accountTestTaskHelpers'

interface WaitForAccountTestResultOptions {
  account: AccountListItem
  cancelTask: (taskId: string, account: AccountListItem) => Promise<void>
  currentTestEndpointMode: () => AccountTestEndpointMode
  currentModel: () => string
  fetchTask: (taskId: string, account: AccountListItem, signal?: AbortSignal) => Promise<AccountTestTask>
  initialTask: AccountTestTask
  onTaskSettled?: (taskId: string) => void
  onUpdate?: (task: AccountTestTask) => void
  signal: AbortSignal
  /** 本地提交时刻（时钟域分离：一切窗口判定只用本地时钟，见 accountTestTaskHelpers 注释） */
  submittedAtMs: number
}

export async function waitForAccountTestResult(options: WaitForAccountTestResultOptions): Promise<AccountTestResult> {
  const {
    account,
    cancelTask,
    currentTestEndpointMode,
    currentModel,
    fetchTask,
    onTaskSettled,
    onUpdate,
    signal
  } = options
  let task = options.initialTask
  // 本地首次观察到 running 的时刻：等待窗口与耗时显示的唯一起算点。
  // 初值即在轮询开始前已 running（提交即被接收 / 恢复进行中任务），观测最多晚一个
  // poll 间隔（3s），因此上限判定只会晚杀、绝不早杀。
  let runningObservedAtMs: number | undefined = task.status === 'running' ? Date.now() : undefined
  onUpdate?.(task)
  while (true) {
    if (signal.aborted) {
      throw new DOMException('测试已停止', 'AbortError')
    }
    if (task.status === 'success' || task.status === 'failed') {
      onTaskSettled?.(task.id)
      if (task.result) {
        return task.result
      }
      return failedAccountTestResult({
        account,
        error: new Error(task.message ?? '测试失败'),
        model: task.model ?? currentModel(),
        testEndpointMode: currentTestEndpointMode(),
        startedAt: runningObservedAtMs ?? options.submittedAtMs
      })
    }
    if (task.status === 'canceled') {
      onTaskSettled?.(task.id)
      if (signal.aborted) {
        throw new DOMException(task.message ?? '测试已停止', 'AbortError')
      }
      return failedAccountTestResult({
        account,
        error: new Error(task.message ?? '后台测试任务已取消'),
        model: task.model ?? currentModel(),
        testEndpointMode: currentTestEndpointMode(),
        startedAt: runningObservedAtMs ?? options.submittedAtMs
      })
    }
    const timeoutResult = accountTestTaskTimeoutResult({
      account,
      runningObservedAtMs,
      submittedAtMs: options.submittedAtMs,
      testEndpointMode: currentTestEndpointMode(),
      model: currentModel(),
      status: task.status
    })
    if (timeoutResult) {
      try {
        await cancelTask(task.id, account)
      } catch (cancelError) {
        timeoutResult.message = `${timeoutResult.message}；停止后台任务失败：${cancelError instanceof Error ? cancelError.message : '未知错误'}`
      }
      onTaskSettled?.(task.id)
      return timeoutResult
    }
    const keyCount = accountTestApiKeyCount(account)
    await waitForPollDelay(signal, accountTestRunRemainingWaitMs({
      keyCount,
      runningObservedAtMs,
      submittedAtMs: options.submittedAtMs,
      status: task.status,
      testEndpointMode: task.testEndpointMode
    }))
    task = await fetchTask(task.id, account, signal)
    if (task.status === 'running' && runningObservedAtMs === undefined) {
      runningObservedAtMs = Date.now()
    }
    onUpdate?.(task)
  }
}

export interface AccountTestTimeoutWindowInput {
  account: AccountListItem
  model: string
  runningObservedAtMs?: number
  status: AccountTestTask['status']
  submittedAtMs: number
  testEndpointMode: AccountTestEndpointMode
}

export function accountTestTaskTimeoutResult(input: AccountTestTimeoutWindowInput): AccountTestResult | undefined {
  if (input.status === 'queued') {
    if (Date.now() - input.submittedAtMs < accountTestQueuedWindowMs) return undefined
    return failedAccountTestResult({
      account: input.account,
      error: new Error('后台 worker 未在排队窗口内接收账号测试任务，已自动停止'),
      model: input.model,
      testEndpointMode: input.testEndpointMode,
      startedAt: undefined
    })
  }
  if (input.status !== 'running') {
    return undefined
  }
  const runningObservedAtMs = input.runningObservedAtMs
  if (runningObservedAtMs === undefined) {
    return undefined
  }
  const effectiveMode = input.testEndpointMode === 'account_default' ? undefined : input.testEndpointMode
  const maxWaitMs = accountTestTaskMaxWaitMs(effectiveMode, accountTestApiKeyCount(input.account))
  if (Date.now() - runningObservedAtMs < maxWaitMs) {
    return undefined
  }
  const maxWaitText = `${Math.ceil(maxWaitMs / 1000)}s`
  const message = `账号测试运行超过 ${maxWaitText} 未完成，已自动停止`
  return failedAccountTestResult({
    account: input.account,
    error: new Error(message),
    model: input.model,
    testEndpointMode: input.testEndpointMode,
    startedAt: runningObservedAtMs
  })
}

/** 轮询间隔受剩余等待窗口约束：超出窗口即不再等待（下一轮循环由超时判定收口）。 */
export function accountTestRunRemainingWaitMs(input: {
  keyCount: number
  runningObservedAtMs?: number
  status: AccountTestTask['status']
  submittedAtMs: number
  testEndpointMode?: AccountTestTask['testEndpointMode']
}): number {
  if (input.status === 'queued') {
    return accountTestQueuedWindowMs - (Date.now() - input.submittedAtMs)
  }
  if (input.status !== 'running' || input.runningObservedAtMs === undefined) {
    return 0
  }
  return accountTestTaskMaxWaitMs(input.testEndpointMode, input.keyCount)
    - (Date.now() - input.runningObservedAtMs)
}
