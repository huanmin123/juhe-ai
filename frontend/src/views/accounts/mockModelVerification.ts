import type { AccountListItem, AccountSupportedEndpointMode as Mode, AccountTestResult } from '@/types/domain'
import type { ModelHealthRow, ModelHealthSummary } from './accountModelHealth'
import { mockListChatTargets } from './accountChatDraftTest'
import { verifyUnobservedPath } from './mockInitialVerification'
import { verifyMockPath } from './mockModelRecovery'
import { recheckMockPath } from './mockPathRecheck'

export function modelVerificationTargets(account: AccountListItem, item: ModelHealthRow) {
  const chat = mockListChatTargets(account)
  if (!chat?.models.includes(item.model)) return
  const modes = chat.option(item.model).testEndpointModes
  const known = item.paths.filter(path => modes.includes(path.mode))
  const selected = known.find(path => path.status === 'isolated') ?? known[0]
  return { chat, modes, mode: selected?.mode ?? modes[0] }
}

export async function verifyMockModel(
  account: AccountListItem,
  summary: ModelHealthSummary,
  item: ModelHealthRow,
  mode: Mode,
  signal: AbortSignal
): Promise<AccountTestResult | undefined> {
  const targets = modelVerificationTargets(account, item)
  if (!targets?.modes.includes(mode)) return
  const path = item.paths.find(entry => entry.mode === mode)
  const recovering = path?.status === 'isolated'
  const outcome = !path
    ? (await verifyUnobservedPath(account, summary, item, mode, signal))?.status
    : recovering
      ? await verifyMockPath(account, summary, item, path, signal)
      : await recheckMockPath(account, summary, item, path, signal)
  if (!outcome || signal.aborted) return

  const success = outcome === 'normal' || outcome === 'succeeded'
  const reason = item.paths.find(entry => entry.mode === mode)?.reason
  const statusCode = success ? 200 : outcome === 'unknown' ? undefined : recovering ? 504 : path ? 503 : 400
  const message = success
    ? recovering ? '验证成功，已解除所选协议的隔离' : '验证成功，所选协议正常'
    : outcome === 'unknown'
      ? '未收到上游响应，' + (path ? '保留原健康状态' : '仍为未验证')
      : reason + (recovering ? '，仍处于隔离状态' : '，已隔离所选协议')
  const stream = mode.endsWith('_sse')
  const response = success ? successResponse(item.model, mode, stream)
    : statusCode && statusCode !== 200 ? { error: errors[statusCode] } : undefined

  // 结果只返回给当前弹窗，模型行仅保存健康状态和必要的最近信息。
  return {
    accountId: account.id, accountName: account.name, providerCode: account.driverCode,
    model: item.model, testEndpointMode: mode, success, message, statusCode,
    durationMs: recovering ? 1800 : 1500,
    requestBody: probeBody(item.model, mode, stream),
    responseHeaders: response ? { 'Content-Type': stream && success ? 'text/event-stream' : 'application/json' } : undefined,
    responseText: typeof response === 'string' ? response : undefined,
    responseBody: typeof response === 'object' ? response : undefined,
    outputText: success ? 'pong' : undefined
  }
}

// 预览只构造固定的检测样例，不读取账户配置、真实请求或响应。
function probeBody(model: string, mode: Mode, stream: boolean) {
  if (mode.startsWith('responses_')) return { model, input: 'ping', stream, max_output_tokens: 16 }
  if (mode.startsWith('generate_content_')) {
    return { contents: [{ role: 'user', parts: [{ text: 'ping' }] }], generationConfig: { maxOutputTokens: 16 } }
  }
  if (mode.startsWith('interactions_')) return { model, input: 'ping', stream }
  return { model, messages: [{ role: 'user', content: 'ping' }], stream, max_tokens: 16 }
}

const errors = {
  '400': { type: 'invalid_request_error', message: 'Streaming is not supported for this model.' },
  '503': { type: 'service_unavailable', message: 'The upstream service is temporarily unavailable.' },
  '504': { type: 'gateway_timeout', message: 'The upstream service did not respond in time.' }
}

function event(type: string, fields: object = {}) {
  return 'event: ' + type + '\ndata: ' + JSON.stringify({ type, ...fields }) + '\n\n'
}

function data(fields: object) {
  return 'data: ' + JSON.stringify(fields) + '\n\n'
}

function successResponse(model: string, mode: Mode, stream: boolean) {
  if (mode.startsWith('messages_')) {
    const message = { id: 'msg_mock', type: 'message', role: 'assistant', model }
    if (!stream) return { ...message, content: [{ type: 'text', text: 'pong' }], stop_reason: 'end_turn' }
    return event('message_start', { message: { ...message, content: [] } })
      + event('content_block_start', { index: 0, content_block: { type: 'text', text: '' } })
      + event('content_block_delta', { index: 0, delta: { type: 'text_delta', text: 'pong' } })
      + event('content_block_stop', { index: 0 })
      + event('message_delta', { delta: { stop_reason: 'end_turn' } })
      + event('message_stop')
  }
  if (mode.startsWith('responses_')) {
    const output = [{ type: 'message', role: 'assistant', content: [{ type: 'output_text', text: 'pong' }] }]
    const response = { id: 'resp_mock', object: 'response', model, status: 'completed', output }
    if (!stream) return response
    return event('response.output_text.delta', { output_index: 0, content_index: 0, delta: 'pong' })
      + event('response.output_text.done', { output_index: 0, content_index: 0, text: 'pong' })
      + event('response.completed', { response })
  }
  if (mode.startsWith('generate_content_')) {
    const content = { role: 'model', parts: [{ text: 'pong' }] }
    const response = { candidates: [{ index: 0, content, finishReason: 'STOP' }] }
    return stream ? data(response) : response
  }
  if (mode.startsWith('interactions_')) {
    const interaction = { id: 'ix_mock', model, status: 'completed', outputs: [{ type: 'text', text: 'pong' }] }
    return stream ? event('interaction.delta', { text: 'pong' }) + event('interaction.completed', { interaction }) : interaction
  }
  const message = { role: 'assistant', content: 'pong' }
  const id = 'chatcmpl-mock'
  if (!stream) return { id, object: 'chat.completion', model, choices: [{ index: 0, message, finish_reason: 'stop' }] }
  const chunk = { id, object: 'chat.completion.chunk', model }
  return data({ ...chunk, choices: [{ index: 0, delta: message, finish_reason: null }] })
    + data({ ...chunk, choices: [{ index: 0, delta: {}, finish_reason: 'stop' }] })
    + 'data: [DONE]\n\n'
}
