import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import type { AccountSummary, AccountTestResult, AccountTestTask } from '@/types/domain'
import {
  accountTestSingleOutputLines
} from '../../views/accounts/accountTestDisplayFormatters'

const apiKeyAccount = accountFixture({
  id: 'account_test_display_api_key',
  name: 'API Key 测试账户',
  clientCompatibility: 'openai_standard'
})
const oauthAccount = accountFixture({
  id: 'account_test_display_oauth',
  name: 'Codex 测试账户',
  protocolFamily: 'openai',
  clientCompatibility: 'codex_responses'
})
const anthropicAccount = accountFixture({
  id: 'account_test_display_anthropic',
  driverCode: 'anthropic',
  providerProtocolProfileId: 'profile_anthropic_anthropic_v1',
  protocolCode: 'anthropic',
  protocolVersion: 'v1',
  name: 'Anthropic 测试账户',
  protocolFamily: 'anthropic',
  clientCompatibility: 'openai_standard'
})

const successResult = resultFixture(apiKeyAccount, {
  success: true,
  statusCode: 200,
  message: '测试成功',
  model: 'gpt-5.1',
  outputText: 'pong',
  traceId: 'trace_test_display',
  durationMs: 1234,
  firstTokenMs: 320,
  testEndpointMode: 'chat_sse'
})
const successLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  testEndpointMode: 'account_default',
  selectedEndpointModeText: 'Chat Completions (Streaming)',
  model: 'gpt-5.1',
  providerLabel: () => 'OpenAI',
  result: successResult,
  running: false
})
assertLineIncludes(successLines, '开始测试账号：API Key 测试账户', '单账号输出应展示账户名')
assertLineIncludes(successLines, '供应商：OpenAI', '单账号输出应展示供应商')
assertLineIncludes(successLines, '测试请求形态：Chat Completions (Streaming)', 'API Key 默认请求形态应展示当前 endpoint mode')
assertLineIncludes(successLines, 'traceId：trace_test_display', '成功输出应展示 traceId')
assertLineIncludes(successLines, '实际请求形态：Chat Completions (Streaming)', '成功输出应展示实际请求形态')
assertLineIncludes(successLines, 'pong', '成功输出应展示返回内容')
assertLineIncludes(successLines, '✓ 测试完成！  总耗时：1.2s，首 token：0.32s', '成功输出应展示总耗时和首 token')
const healthVerificationLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  testEndpointMode: 'account_default',
  selectedEndpointModeText: 'Chat Completions (Streaming)',
  model: 'gpt-5.1',
  providerLabel: () => 'OpenAI',
  result: successResult,
  running: false
})
if (JSON.stringify(healthVerificationLines) !== JSON.stringify(successLines)) {
  throw new Error('模型明细验证必须复用账户测试的成功展示输出')
}
const mappedResult = resultFixture(apiKeyAccount, {
  success: false,
  statusCode: 400,
  message: '上游模型不存在',
  model: 'gpt-5.5',
  upstreamModel: 'gpt-5.6-terra',
  modelMappingApplied: true,
  sourceEndpointFamily: 'responses',
  upstreamEndpointFamily: 'responses',
  responseText: 'model not found',
  durationMs: 280,
  testEndpointMode: 'responses_sse'
})
const mappedLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  testEndpointMode: 'responses_sse',
  selectedEndpointModeText: 'Responses API (Streaming)',
  model: 'gpt-5.5',
  providerLabel: () => 'OpenAI',
  result: mappedResult,
  running: false
})
assertLineIncludes(mappedLines, '请求模型：gpt-5.5', '命中模型映射时应先展示用户请求模型')
assertLineIncludes(mappedLines, '模型映射：Responses / gpt-5.5 -> Responses / gpt-5.6-terra', '命中模型映射时应展示协议和模型改写关系')
assertLineIncludes(mappedLines, '实际上游模型：gpt-5.6-terra', '命中模型映射时应展示实际上游模型')
const sameModelMappingLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  testEndpointMode: 'responses_sse',
  selectedEndpointModeText: 'Responses API (Streaming)',
  model: 'gpt-5.5',
  providerLabel: () => 'OpenAI',
  result: resultFixture(apiKeyAccount, {
    success: true,
    statusCode: 200,
    message: '测试成功',
    model: 'gpt-5.5',
    upstreamModel: 'gpt-5.5',
    modelMappingApplied: true,
    sourceEndpointFamily: 'responses',
    upstreamEndpointFamily: 'chat_completions',
    durationMs: 280,
    testEndpointMode: 'responses_sse'
  }),
  running: false
})
assertLineIncludes(sameModelMappingLines, '模型映射：Responses / gpt-5.5 -> Chat Completions / gpt-5.5', '仅协议族发生映射时也必须展示映射关系')
assertLineIncludes(sameModelMappingLines, '实际上游模型：gpt-5.5', '映射前后模型名相同时也必须展示实际上游模型')

const runningTask = taskFixture(oauthAccount, {
  status: 'running',
  startedAt: new Date(Date.now() - 1500).toISOString(),
  message: 'worker 已接收'
})
const runningLines = accountTestSingleOutputLines({
  account: oauthAccount,
  activeTask: runningTask,
  runObservedRunningAtMs: Date.now() - 1500,
  testEndpointMode: 'responses_sse',
  selectedEndpointModeText: 'Responses API (Streaming)',
  model: 'gpt-5.1',
  providerLabel: () => 'OpenAI',
  running: true
})
assertLineIncludes(runningLines, '测试请求形态：Responses API (Streaming)', '账户应展示固定 endpoint mode')
assertLineIncludes(runningLines, '后台任务：task_account_test_display_oauth（测试中）', '运行输出应展示后台任务状态')
// 非图像诊断预算 [20s, 30s, 40s] = 90s，叠加 10s 保护缓冲后保护等待上限为 100s。
assertLineIncludes(runningLines, '本次诊断最长等待 90s（最长保护等待 100s），超时会自动停止', '运行输出应统一展示诊断预算与保护等待上限，不展示内部重试阶梯')

const imageRunningLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  activeTask: taskFixture(apiKeyAccount, {
    status: 'running',
    startedAt: new Date(Date.now() - 1500).toISOString(),
    message: '图像生成测试中：本次诊断最长等待 120s',
    testEndpointMode: 'images_json'
  }),
  runObservedRunningAtMs: Date.now() - 1500,
  testEndpointMode: 'images_json',
  selectedEndpointModeText: 'Images API',
  model: 'gpt-image-2',
  providerLabel: () => 'OpenAI',
  running: true
})
assertLineIncludes(imageRunningLines, '本次诊断最长等待 120s（最长保护等待 130s），超时会自动停止', '图片测试运行中必须展示 120s 诊断预算与 130s 保护上限')
assertLineIncludes(imageRunningLines, '图像生成测试中：本次诊断最长等待 120s', '图片测试运行中必须明确等待真实生图')

const displayFormattersSource = readFileSync(fileURLToPath(new URL('../../views/accounts/accountTestDisplayFormatters.ts', import.meta.url)), 'utf8')
const accountTestModalSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountTestModal.vue', import.meta.url)), 'utf8')
if (!/if \(props\.verification\)[\s\S]*?accountTestSingleOutputLines\(/.test(accountTestModalSource)) {
  throw new Error('模型明细验证必须调用与账户测试相同的 accountTestSingleOutputLines formatter')
}
if (displayFormattersSource.includes('const diagnosticAttemptTimeoutsMs') || displayFormattersSource.includes('const imageDiagnosticTimeoutsMs') || displayFormattersSource.includes('const imageDiagnosticAttemptTimeoutsMs')) {
  throw new Error('accountTestDisplayFormatters 不得重复定义私有超时常量，必须从 accountTestTaskHelpers 单源导入')
}
if (displayFormattersSource.includes('parseTaskTime') || displayFormattersSource.includes('serverDateTimeTimestamp')) {
  throw new Error('时钟域分离：accountTestDisplayFormatters 不得解析服务器时间戳参与任何运算，耗时展示只允许本地观测起点 runObservedRunningAtMs')
}
if (!displayFormattersSource.includes('runObservedRunningAtMs')) {
  throw new Error('运行耗时展示必须基于本地观测起点 runObservedRunningAtMs（页面刷新续接后从续接点重记）')
}
if (/apiKeyPool|apiKeyCount|accountTestApiKeyPreview/.test(displayFormattersSource)) {
  throw new Error('账户多 key 退役（设计 §5.7）后测试展示不得保留 Key 池逐项输出与分批预算口径')
}
assertLineIncludes(runningLines, '运行耗时：', '运行中输出必须展示本地观测口径的运行耗时')

const stoppingLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  activeTask: taskFixture(apiKeyAccount, {
    status: 'running',
    cancelRequested: true,
    message: '正在停止测试',
    testEndpointMode: 'images_json'
  }),
  testEndpointMode: 'images_json',
  selectedEndpointModeText: 'Images API',
  model: 'gpt-image-2',
  providerLabel: () => 'OpenAI',
  running: true
})
assertLineIncludes(stoppingLines, '后台任务：task_account_test_display_api_key（正在停止）', '取消请求未确认前必须保持后台任务为停止中')
assertLineIncludes(stoppingLines, '正在停止测试', '取消请求未确认前必须展示正在停止')

const imageSuccessLines = accountTestSingleOutputLines({
  account: apiKeyAccount,
  testEndpointMode: 'images_json',
  selectedEndpointModeText: 'Images API',
  model: 'gpt-image-2',
  providerLabel: () => 'OpenAI',
  result: resultFixture(apiKeyAccount, {
    success: true,
    statusCode: 200,
    message: '测试成功',
    model: 'gpt-image-2',
    responseText: '{"data":[{"b64_json":"image-data-must-not-be-displayed"}]}',
    testEndpointMode: 'images_json'
  }),
  running: false
})
assertLineIncludes(imageSuccessLines, '图像生成响应有效，测试通过。', '图片测试成功只应展示图片生成结论')
assertLineExcludes(imageSuccessLines, 'b64_json', '图片测试终端不得渲染 Base64 响应')
assertLineExcludes(imageSuccessLines, '响应：', '图片测试终端不得展示原始响应区块')

const anthropicRunningLines = accountTestSingleOutputLines({
  account: anthropicAccount,
  testEndpointMode: 'account_default',
  selectedEndpointModeText: 'Messages API (Streaming)',
  model: 'claude-opus-4-8',
  providerLabel: () => 'Anthropic',
  running: true
})
assertLineIncludes(anthropicRunningLines, '测试请求形态：Messages API (Streaming)', 'Anthropic 运行输出应展示 Messages endpoint mode')
assertLineExcludes(anthropicRunningLines, '测试请求形态：跟随账号能力（OpenAI-compatible）', 'Anthropic 运行输出不得回落到 OpenAI-compatible 文案')

const anthropicSuccessLines = accountTestSingleOutputLines({
  account: anthropicAccount,
  testEndpointMode: 'account_default',
  selectedEndpointModeText: 'Messages API (Streaming)',
  model: 'claude-opus-4-8',
  providerLabel: () => 'Anthropic',
  result: resultFixture(anthropicAccount, {
    success: true,
    statusCode: 200,
    message: '测试成功',
    model: 'claude-opus-4-8',
    outputText: 'pong',
    testEndpointMode: 'messages_sse'
  }),
  running: false
})
assertLineIncludes(anthropicSuccessLines, '实际请求形态：Messages API (Streaming)', 'Anthropic 成功输出应展示实际请求形态')
assertLineExcludes(anthropicSuccessLines, '实际请求形态：OpenAI-compatible 请求', 'Anthropic 成功输出不得展示 OpenAI-compatible 实际请求形态')

const failedAccount = accountFixture({
  id: 'account_test_display_failed',
  name: '失败账户'
})
const failedResult = resultFixture(failedAccount, {
  success: false,
  statusCode: 500,
  message: '上游 500',
  responseText: 'upstream failed',
  durationMs: 600,
  testEndpointMode: 'responses_sse',
  accountStatusChanged: true,
  accountStatus: 'error'
})
const failedLines = accountTestSingleOutputLines({
  account: failedAccount,
  testEndpointMode: 'responses_sse',
  selectedEndpointModeText: 'Responses API (Streaming)',
  model: 'gpt-5.1',
  providerLabel: () => 'OpenAI',
  result: failedResult,
  running: false
})
assertLineIncludes(failedLines, 'API 返回 HTTP 500', '失败输出应独立展示 HTTP 状态')
assertLineIncludes(failedLines, 'upstream failed', '失败输出应展示诊断响应')
assertLineExcludes(failedLines, '账号状态：', '人工测试结果不应展示或暗示账户状态变更')

console.log('账户测试展示 formatter 回归通过：单账号输出、运行窗口和零状态副作用展示均符合预期')

function accountFixture(overrides: Partial<AccountSummary> = {}): AccountSummary {
  return {
    id: 'account_test_display',
    driverCode: 'openai',
    name: '测试账户',
    protocolFamily: 'openai',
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
    todayUsage: emptyUsage(),
    usage: emptyUsage(),
    ...overrides
  }
}

function resultFixture(account: AccountSummary, overrides: Partial<AccountTestResult> = {}): AccountTestResult {
  return {
    accountId: account.id,
    accountName: account.name,
    providerCode: account.driverCode,
    type: account.type,
    success: true,
    message: '测试成功',
    model: 'gpt-5.1',
    durationMs: 0,
    ...overrides
  }
}

function taskFixture(account: AccountSummary, overrides: Partial<AccountTestTask> = {}): AccountTestTask {
  const now = new Date().toISOString()
  return {
    id: `task_${account.id}`,
    accountId: account.id,
    accountName: account.name,
    providerCode: account.driverCode,
    type: account.type,
    status: 'queued',
    createdAt: now,
    queuedAt: now,
    updatedAt: now,
    ...overrides
  }
}

function emptyUsage() {
  return {
    requestCount: 0,
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheReadCost: 0,
    cacheWriteTokens: 0,
    cacheWrite1hTokens: 0,
    cacheWriteCost: 0,
    thinkingTokens: 0,
    inputImageTokens: 0,
    outputImageTokens: 0,
    totalTokens: 0,
    totalCost: 0
  }
}

function assertLineIncludes(lines: Array<{ text: string }>, expected: string, message: string): void {
  if (!lines.some((line) => line.text.includes(expected))) {
    throw new Error(`${message}，未找到 ${expected}；实际输出：${lines.map((line) => line.text).join(' | ')}`)
  }
}

function assertLineExcludes(lines: Array<{ text: string }>, unexpected: string, message: string): void {
  if (lines.some((line) => line.text.includes(unexpected))) {
    throw new Error(`${message}，不应出现 ${unexpected}；实际输出：${lines.map((line) => line.text).join(' | ')}`)
  }
}

