import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import {
  accountTestApiKeyCount,
  accountTestDiagnosticBudgetMs,
  accountTestPoolKeyConcurrency,
  accountTestQueuedWindowMs,
  accountTestTaskMaxWaitMs,
  accountTestTaskWaitBufferMs
} from '../../src/views/accounts/accountTestTaskHelpers'
import { accountTestRunRemainingWaitMs, accountTestTaskTimeoutResult, waitForAccountTestResult } from '../../src/views/accounts/accountTestTaskPolling'
import type { AccountListItem, AccountSummary } from '../../src/types/domain'

const currentDir = dirname(fileURLToPath(import.meta.url))
const frontendRoot = resolve(currentDir, '../..')

// 运行中 e2e 会走到 waitForPollDelay（window.setTimeout）；node 环境下把 window
// 别名到 globalThis（node 自带 setTimeout 实现）。
;(globalThis as { window?: unknown }).window = globalThis

const accountTestModalPath = resolve(frontendRoot, 'src/views/accounts/useAccountTestModal.ts')
const accountTestDialogPath = resolve(frontendRoot, 'src/views/accounts/AccountTestModal.vue')
const accountTestTaskPollingPath = resolve(frontendRoot, 'src/views/accounts/accountTestTaskPolling.ts')

const accountTestModalSource = readFileSync(accountTestModalPath, 'utf8')
const accountTestDialogSource = readFileSync(accountTestDialogPath, 'utf8')
const accountTestTaskPollingSource = readFileSync(accountTestTaskPollingPath, 'utf8')
const waitForSubmittedAccountTestResultSource = accountTestModalSource.slice(
  accountTestModalSource.indexOf('function waitForSubmittedAccountTestResult'),
  accountTestModalSource.indexOf('function persistAccountTestRunSession')
)

// 时钟域分离（2026-12-09 用户裁决）：前端一切等待窗口判定只用自己的时钟——
// 排队窗口 = 本地提交时刻 + 10min 兜底，运行窗口 = 本地首次观察到 running + 预算。
// 服务器时间戳（started_at / queued_at）不参与任何判定运算，权威收口在服务器侧
// （executor 阶梯预算落库 + sweep 排队收口）。
const testAccount = { id: 'account-time-contract', name: '时间契约账号', providerCode: 'openai', type: 'api_key' } as AccountListItem

// 方案 2：10s 保护缓冲 + 多 Key 分批等待上限（3 并发）回归校验
assert.equal(accountTestTaskWaitBufferMs, 10_000, '前端轮询等待上限应在后端诊断预算上增加 10s 保护缓冲')
assert.equal(accountTestPoolKeyConcurrency, 3, '前端多 Key 分批并发度应与后端 probePoolDetailed 3 并发对齐')
assert.equal(accountTestQueuedWindowMs, 10 * 60_000, '本地排队兜底窗口应与服务器 sweep testQueuedMaxWaitMS 同值（10min）')
assert.equal(accountTestApiKeyCount(testAccount), 1, '未提供 Key 池信息时默认按 1 把 Key 估算')
assert.equal(accountTestApiKeyCount({ apiKeyRuntime: { total: 4 } }), 4, '列表行 apiKeyRuntime.total 应作为 Key 数量来源')
assert.equal(
  accountTestApiKeyCount({
    apiKeyRuntime: { total: 2 },
    credentials: { api_keys: ['sk-1', '  ', 'sk-2', 'sk-3', 'sk-4'] }
  }),
  4,
  '草稿 credentials.api_keys 非空时应按 trim 后非空条目数优先计算'
)
assert.equal(accountTestDiagnosticBudgetMs(undefined, 1), 90_000, '单 Key 模型诊断预算应为 90s')
assert.equal(accountTestTaskMaxWaitMs(undefined, 1), 100_000, '单 Key 模型测试保护等待上限应为 100s')
assert.equal(accountTestTaskMaxWaitMs(undefined, 3), 100_000, '3 把 Key 同批并发仍按 1 批 100s 计算')
assert.equal(accountTestDiagnosticBudgetMs(undefined, 4), 180_000, '4 把 Key 分 2 批模型诊断预算应为 180s')
assert.equal(accountTestTaskMaxWaitMs(undefined, 4), 190_000, '4 把 Key 模型测试保护等待上限应为 190s')
assert.equal(accountTestDiagnosticBudgetMs('images_json', 1), 120_000, '单 Key 图片诊断预算应为 120s')
assert.equal(accountTestTaskMaxWaitMs('images_json', 1), 130_000, '单 Key 图片测试保护等待上限应为 130s')

const nowMs = Date.now()
const singleKeyRemainingAt90s = accountTestRunRemainingWaitMs({ keyCount: 1, runningObservedAtMs: nowMs - 90_000, status: 'running', submittedAtMs: nowMs - 95_000 })
assert.ok(singleKeyRemainingAt90s > 9_000 && singleKeyRemainingAt90s <= 10_000, '单 Key 运行到 90s 时仍应保留约 10s 缓冲剩余时间')
assert.equal(
  accountTestTaskTimeoutResult({
    account: testAccount,
    runningObservedAtMs: nowMs - 90_000,
    status: 'running',
    submittedAtMs: nowMs - 95_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  }),
  undefined,
  '单 Key 运行到 90s 时不得误杀正在落库的后端诊断任务'
)
assert.match(
  accountTestTaskTimeoutResult({
    account: testAccount,
    runningObservedAtMs: nowMs - 101_000,
    status: 'running',
    submittedAtMs: nowMs - 106_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  })?.message ?? '',
  /超过 100s 未完成/,
  '单 Key 运行超过 100s 必须返回明确超时失败'
)
assert.equal(
  accountTestTaskTimeoutResult({
    account: testAccount,
    runningObservedAtMs: nowMs - 120_000,
    status: 'running',
    submittedAtMs: nowMs - 125_000,
    testEndpointMode: 'images_json',
    model: 'gpt-image-2'
  }),
  undefined,
  '单 Key 图片测试运行到 120s 时不得误杀'
)
assert.match(
  accountTestTaskTimeoutResult({
    account: testAccount,
    runningObservedAtMs: nowMs - 131_000,
    status: 'running',
    submittedAtMs: nowMs - 136_000,
    testEndpointMode: 'images_json',
    model: 'gpt-image-2'
  })?.message ?? '',
  /超过 130s 未完成/,
  '单 Key 图片测试超过 130s 必须返回明确超时失败'
)

const fourKeyRuntimeAccount = {
  ...testAccount,
  id: 'account-4-keys-runtime',
  apiKeyRuntime: {
    total: 4,
    active: 4,
    temporaryUnavailable: 0,
    rateLimited: 0,
    error: 0,
    disabled: 0,
    unavailable: 0,
    allUnavailable: false
  }
} as AccountListItem
const fourKeyDraftAccount = {
  ...testAccount,
  id: 'account-4-keys-draft',
  credentials: { api_keys: ['sk-1', 'sk-2', 'sk-3', 'sk-4'] }
} as unknown as AccountSummary
const fourKeyRemainingAt180s = accountTestRunRemainingWaitMs({ keyCount: 4, runningObservedAtMs: nowMs - 180_000, status: 'running', submittedAtMs: nowMs - 185_000 })
assert.ok(fourKeyRemainingAt180s > 9_000 && fourKeyRemainingAt180s <= 10_000, '4 把 Key 在 180s 时仍应保留约 10s 缓冲')
assert.equal(
  accountTestTaskTimeoutResult({
    account: fourKeyRuntimeAccount,
    runningObservedAtMs: nowMs - 180_000,
    status: 'running',
    submittedAtMs: nowMs - 185_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  }),
  undefined,
  '4 把 Key 列表账户运行到 180s 不得提前超时'
)
assert.equal(
  accountTestTaskTimeoutResult({
    account: fourKeyDraftAccount,
    runningObservedAtMs: nowMs - 180_000,
    status: 'running',
    submittedAtMs: nowMs - 185_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  }),
  undefined,
  '4 把 Key 草稿账户运行到 180s 不得提前超时'
)
assert.match(
  accountTestTaskTimeoutResult({
    account: fourKeyRuntimeAccount,
    runningObservedAtMs: nowMs - 191_000,
    status: 'running',
    submittedAtMs: nowMs - 196_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  })?.message ?? '',
  /超过 190s 未完成/,
  '4 把 Key 账户运行超过 190s 必须按分批上限触发超时'
)

// 排队窗口：本地提交时刻 + 10min 兜底（权威收口在服务器 sweep）
assert.equal(
  accountTestTaskTimeoutResult({
    account: testAccount,
    status: 'queued',
    submittedAtMs: nowMs - 5_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  }),
  undefined,
  'queued 任务在本地排队窗口内不得失败'
)
assert.equal(
  accountTestRunRemainingWaitMs({ apiKeyCount: 1, status: 'queued', submittedAtMs: nowMs - 5_000 }) > 590_000,
  true,
  'queued 任务的轮询等待应受剩余排队窗口约束'
)
assert.match(
  accountTestTaskTimeoutResult({
    account: testAccount,
    status: 'queued',
    submittedAtMs: nowMs - accountTestQueuedWindowMs - 1_000,
    testEndpointMode: 'account_default',
    model: 'gpt-test'
  })?.message ?? '',
  /worker 未在排队窗口内接收账号测试任务/,
  'queued 任务超过本地排队窗口必须返回显式失败'
)

const queuedTask = {
  id: 'task-queued-timeout',
  accountId: testAccount.id,
  accountName: testAccount.name,
  providerCode: testAccount.providerCode,
  type: testAccount.type,
  status: 'queued',
  model: 'gpt-test',
  message: '等待后台 worker 接收'
} as unknown as Parameters<typeof waitForAccountTestResult>[0]['initialTask']
const queuedCancelFailureResult = await waitForAccountTestResult({
  account: testAccount,
  cancelTask: async () => { throw new Error('取消接口不可用') },
  currentTestEndpointMode: () => 'account_default',
  currentModel: () => 'gpt-test',
  fetchTask: async () => { throw new Error('超时任务不应继续轮询') },
  initialTask: queuedTask,
  signal: new AbortController().signal,
  submittedAtMs: nowMs - accountTestQueuedWindowMs - 1_000
})
assert.match(queuedCancelFailureResult.message, /停止后台任务失败：取消接口不可用/, '排队超时取消失败时仍必须返回明确超时结果')

const runningTask = {
  id: 'task-running-e2e',
  accountId: testAccount.id,
  accountName: testAccount.name,
  providerCode: testAccount.providerCode,
  type: testAccount.type,
  status: 'running',
  model: 'gpt-test',
  message: 'worker 已接收'
} as unknown as Parameters<typeof waitForAccountTestResult>[0]['initialTask']
// 初始 running：本地观测起点即时登记，等待窗口从观测点起算（不依赖服务器 started_at），
// 一轮轮询后服务器落库终态 → 终态直通返回，运行窗口内前端绝不抢杀。
const runningSettledResult = await waitForAccountTestResult({
  account: testAccount,
  cancelTask: async () => { throw new Error('运行窗口内不应触发取消') },
  currentTestEndpointMode: () => 'account_default',
  currentModel: () => 'gpt-test',
  fetchTask: async () => ({ ...runningTask, status: 'failed', message: '账号测试运行超过 90s 未完成（后台落库）' }) as typeof runningTask,
  initialTask: runningTask,
  signal: new AbortController().signal,
  submittedAtMs: nowMs
})
assert.match(runningSettledResult.message, /后台落库/, '运行中任务必须等待服务器落库终态，不得以本地时钟抢杀真实运行')

const canceledTaskResult = await waitForAccountTestResult({
  account: testAccount,
  cancelTask: async () => undefined,
  currentTestEndpointMode: () => 'account_default',
  currentModel: () => 'gpt-test',
  fetchTask: async () => { throw new Error('canceled task 不应继续轮询') },
  initialTask: { ...runningTask, status: 'canceled', message: '后台已取消' },
  signal: new AbortController().signal,
  submittedAtMs: nowMs
})
assert.match(canceledTaskResult.message, /后台已取消/, '服务端 canceled 任务必须返回可见失败，而非伪装成本地 Abort')

assertIncludes(accountTestModalSource, "import { waitForAccountTestResult } from './accountTestTaskPolling'", '账户测试弹窗应通过 task polling helper 等待后台任务结果')
assertIncludes(accountTestTaskPollingSource, 'export async function waitForAccountTestResult', '任务轮询 helper 应导出后台测试任务结果等待函数')
assertIncludes(accountTestTaskPollingSource, 'export function accountTestTaskTimeoutResult', '任务轮询 helper 应负责测试任务超时结果构造')
assertIncludes(accountTestTaskPollingSource, 'waitForPollDelay', '任务轮询 helper 应负责 poll delay 等待')
assertIncludes(accountTestTaskPollingSource, 'accountTestRunRemainingWaitMs', '任务轮询 helper 应按剩余等待窗口控制轮询延迟')
assertIncludes(accountTestTaskPollingSource, 'submittedAtMs', '任务轮询必须携带本地提交时刻作为排队窗口基准')
assertIncludes(accountTestTaskPollingSource, 'runningObservedAtMs', '运行窗口必须以本地首次观察到 running 为起算点')
assertIncludes(accountTestTaskPollingSource, 'Date.now() - runningObservedAtMs', '运行窗口判定必须用本地时钟（时钟域分离：客户端钟差不得影响判定）')
assertIncludes(accountTestTaskPollingSource, 'accountTestQueuedWindowMs', '排队兜底窗口必须为本地提交时刻 + 10min')
assertIncludes(accountTestTaskPollingSource, 'accountTestApiKeyCount', '任务轮询 helper 应按账户 Key 数量计算分批等待上限')
assertIncludes(accountTestTaskPollingSource, 'accountTestTaskMaxWaitMs', '任务轮询 helper 应负责最大等待时间判断')
assertIncludes(accountTestTaskPollingSource, 'failedAccountTestResult', '任务轮询 helper 应负责无结果任务和超时任务的失败结果兜底')
assertIncludes(accountTestTaskPollingSource, 'fetchTask(task.id, account, signal)', '任务轮询 helper 应通过调用方传入的 fetchTask 拉取最新任务')
assertIncludes(accountTestTaskPollingSource, 'cancelTask(task.id, account)', '任务轮询 helper 应通过调用方传入的 cancelTask 停止超时任务')
assertIncludes(accountTestTaskPollingSource, '停止后台任务失败', '取消超时任务失败时必须保留可见的超时结果')
assertIncludes(accountTestTaskPollingSource, 'onTaskSettled?.(task.id)', '任务轮询 helper 应通知调用方清理已结束任务')
assertNotIncludes(accountTestTaskPollingSource, 'parseTaskTime', '时钟域分离：任务轮询不得解析服务器时间戳参与判定')
assertNotIncludes(accountTestTaskPollingSource, 'serverDateTimeTimestamp', '时钟域分离：任务轮询不得解析服务器时间戳参与判定')
assertNotIncludes(accountTestTaskPollingSource, 'task.startedAt', '时钟域分离：任务轮询不得读取服务器 startedAt 参与判定')
assertNotIncludes(accountTestTaskPollingSource, 'calibratedNowMs', '时钟域分离：任务轮询不得做服务器时钟校准，判定只用本地时钟')

assertIncludes(accountTestModalSource, 'run.observedRunningAtMs = Date.now()', '轮询适配层必须在本地首次观察到 running 时登记观测点')
assertIncludes(waitForSubmittedAccountTestResultSource, 'submittedAtMs', '轮询适配层必须把本地提交时刻传给轮询 helper')
assertNotIncludes(accountTestModalSource, 'waitForPollDelay', '账户测试弹窗不应直接持有轮询延迟循环')
assertNotIncludes(accountTestModalSource, 'accountTestRunRemainingWaitMs', '账户测试弹窗不应直接计算任务剩余等待窗口')
assertNotIncludes(accountTestModalSource, 'accountTestTaskMaxWaitMs', '账户测试弹窗不应直接判断任务最大等待时间')
assertNotIncludes(accountTestModalSource, 'function accountTestTaskTimeoutResult', '账户测试弹窗不应直接构造任务超时结果')
assertNotIncludes(accountTestModalSource, "task.status === 'success' || task.status === 'failed'", '账户测试弹窗不应直接判断轮询终态')
assertNotIncludes(waitForSubmittedAccountTestResultSource, "task.status === 'canceled'", '账户测试弹窗的轮询适配层不应直接处理取消终态')
assertNotIncludes(accountTestModalSource, 'while (true)', '账户测试弹窗不应直接持有任务轮询主循环')
assertNotIncludes(accountTestModalSource, 'runBatchAccountTest', '账户测试弹窗不应保留批量任务轮询编排')
assertNotIncludes(accountTestModalSource, 'calibratedNowMs', '时钟域分离：账户测试弹窗不得做服务器时钟校准')

const accountTestTaskHelpersSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/accountTestTaskHelpers.ts'), 'utf8')
assertIncludes(accountTestTaskHelpersSource, 'export const accountTestPollIntervalMs = 3000', '任务轮询间隔应为 3000ms')
assertNotIncludes(accountTestTaskHelpersSource, 'export const accountTestPollIntervalMs = 1000', '任务轮询间隔不得回退为 1000ms')
assertIncludes(accountTestTaskHelpersSource, 'accountImageDiagnosticAttemptTimeoutsMs = [120_000]', '图片测试轮询窗口必须保留单次 120 秒')
assertIncludes(accountTestTaskHelpersSource, "testEndpointMode === 'images_json'", '图片测试必须按 Images API 请求形态选择独立轮询窗口')
assertIncludes(accountTestTaskHelpersSource, 'export const accountTestQueuedWindowMs = 10 * 60_000', '本地排队兜底窗口必须为 10min（与服务器 sweep 同值）')
assertNotIncludes(accountTestTaskHelpersSource, 'serverDateTimeTimestamp', '时钟域分离：任务 helper 不得解析服务器时间戳参与判定')
assertNotIncludes(accountTestTaskHelpersSource, 'calibratedNowMs', '时钟域分离：任务 helper 不得做服务器时钟校准')
assertIncludes(accountTestDialogSource, '<div v-if="result" class="test-result-meta">', '图片测试完成后必须保留完整结果 JSON 区域')
assertNotIncludes(accountTestDialogSource, '<div v-if="result && !imageTest" class="test-result-meta">', '图片测试不得隐藏完整结果 JSON 区域')
assertIncludes(accountTestDialogSource, '<a-button :disabled="!result" @click="$emit(\'copy-result\', resultJson)">复制完整结果</a-button>', '图片测试必须允许复制已脱敏的完整结果')

console.log('账户测试任务轮询回归通过：本地时钟域等待窗口（排队 10min + 运行预算缓冲）与任务结束清理边界保持分离，间隔 3s')

function assertIncludes(source: string, expected: string, message: string): void {
  if (!source.includes(expected)) {
    throw new Error(`${message}，未找到 ${expected}`)
  }
}

function assertNotIncludes(source: string, unexpected: string, message: string): void {
  if (source.includes(unexpected)) {
    throw new Error(`${message}，不应包含 ${unexpected}`)
  }
}
