import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import {
  accountHealthCheckEndpointModeOptions,
  defaultAccountHealthCheckEndpointMode
} from '../../views/accounts/accountHealthCheckEndpointMode'
import { defaultHealthCheckEndpointModeForCapabilityDomain } from '../../views/accounts/accountCapabilityDomains'

// 流式优先（2026-10-19 定案）：缺省首选一律取已启用的 _sse 形态，无 _sse 才回 _json。
assert.equal(defaultAccountHealthCheckEndpointMode('gpt', 'gpt_openai_v1', ['chat_json', 'responses_sse']), 'responses_sse')
assert.equal(defaultAccountHealthCheckEndpointMode('anthropic', 'anthropic_v1', ['messages_json']), 'messages_json')
assert.equal(defaultAccountHealthCheckEndpointMode('gemini', 'gemini_native_v1beta', ['generate_content_json']), 'generate_content_json')
assert.equal(defaultAccountHealthCheckEndpointMode('gemini', 'gemini_native_v1beta', ['generate_content_sse', 'count_tokens']), 'generate_content_sse')
assert.equal(defaultAccountHealthCheckEndpointMode('gpt', 'gpt_openai_v1', ['chat_json']), 'chat_json')
assert.equal(defaultAccountHealthCheckEndpointMode('anthropic', 'anthropic_v1', ['messages_sse', 'message_token_counting']), 'messages_sse')
assert.deepEqual(accountHealthCheckEndpointModeOptions(['responses_sse', 'chat_json', 'responses_json']), [
  { label: 'Chat Completions（JSON）', value: 'chat_json' },
  { label: 'Responses API（JSON）', value: 'responses_json' },
  { label: 'Responses API（Streaming）', value: 'responses_sse' }
])
assert.deepEqual(accountHealthCheckEndpointModeOptions([
  'messages_sse',
  'message_token_counting',
  'generate_content_sse',
  'count_tokens',
  'embed_content'
]), [
  { label: 'Messages API（Streaming）', value: 'messages_sse' },
  { label: 'Messages Token Counting', value: 'message_token_counting' },
  { label: 'GenerateContent（Streaming）', value: 'generate_content_sse' },
  { label: 'Count Tokens', value: 'count_tokens' },
  { label: 'Embed Content', value: 'embed_content' }
], '2026-11-21 连接测试收口后，输入型 mode 是合法检查形态记录值，必须可展示')
// 健康检查选项必须与后端 AccountHealthCheckEndpointModes 白名单同集：媒体任务
// 查询/内容/取消与工具型 mode 都不是自动探针执行形态，但都是连接测试账户的合法
// 记录值；audio_job_create/realtime_session 同属记录型白名单值，必须可展示与选择。
assert.deepEqual(accountHealthCheckEndpointModeOptions([
  'images_json', 'audio_speech', 'audio_transcription_json', 'audio_job_create',
  'video_create', 'video_get', 'video_content', 'video_cancel', 'realtime_session',
  'chat_json', 'chat_sse', 'responses_json', 'responses_sse',
  'messages_json', 'messages_sse',
  'generate_content_json', 'generate_content_sse',
  'interactions_json', 'interactions_sse',
  'embeddings_json', 'rerank_json'
]).map((option) => option.value), [
  'images_json', 'audio_speech', 'audio_transcription_json', 'audio_job_create',
  'video_create', 'video_get', 'video_content', 'video_cancel', 'realtime_session',
  'chat_json', 'chat_sse', 'responses_json', 'responses_sse',
  'messages_json', 'messages_sse',
  'generate_content_json', 'generate_content_sse',
  'interactions_json', 'interactions_sse',
  'embeddings_json', 'rerank_json'
], '健康检查选项必须与后端 27 值白名单对齐')
assert.equal(
  defaultAccountHealthCheckEndpointMode('qwen', 'qwen_openai_v1', ['audio_job_create']),
  'audio_job_create',
  '仅声明长音频任务的 qwen 账户必须默认落到可保存的 audio_job_create'
)
assert.equal(
  defaultAccountHealthCheckEndpointMode('qwen', 'qwen_openai_v1', ['realtime_session']),
  'realtime_session',
  '仅声明 realtime 的账户必须默认落到可保存的 realtime_session'
)
// 2026-11-21 五域退役（AI账户上游接口能力设计 §5）：五域不再声明上游接口能力，
// 检查形态按能力域常量默认落值，与后端 DefaultHealthCheckEndpointModeForDomain 对齐。
assert.deepEqual(
  (['chat', 'image', 'audio', 'video', 'embedding', 'rerank'] as const).map(
    (capabilityDomain) => defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain })
  ),
  ['chat_sse', 'images_json', 'audio_speech', 'video_create', 'embeddings_json', 'rerank_json'],
  '检查形态域默认必须与后端 DefaultHealthCheckEndpointModeForDomain 六域映射同值'
)

// OAuth 退场 + 协议单选后，请求形态由 registry 自动派生：表单不再提供检查协议选择，
// 创建/编辑载荷也不再提交 healthCheckEndpointMode / healthCheckConnectionPresetCode。
const healthCheckFieldSource = readFileSync(
  new URL('../../views/accounts/AccountHealthCheckModelField.vue', import.meta.url),
  'utf8'
)
assert.doesNotMatch(healthCheckFieldSource, /healthCheckEndpointMode|accountTestEndpointModesForModel|imageOnlyModel/, '检查模型字段不得再提供检查协议选择或只读形态分支')
assert.doesNotMatch(healthCheckFieldSource, /检查协议|请求形态/, '检查模型字段不得再展示检查协议/请求形态文案')

for (const relativePath of [
  '../../views/accounts/accountSavePayload.ts',
  '../../views/accounts/accountEditPatch.ts'
]) {
  const source = readFileSync(new URL(relativePath, import.meta.url), 'utf8')
  assert.doesNotMatch(source, /healthCheckEndpointMode|healthCheckConnectionPresetCode/, `${relativePath} 创建/编辑载荷不得提交检查请求形态或连接 preset`)
}

const batchEditSource = readFileSync(
  new URL('../../views/accounts/accountBatchEditForm.ts', import.meta.url),
  'utf8'
)
assert.doesNotMatch(batchEditSource, /healthCheckEndpointMode|healthCheckConnectionPresetCode/, '批量编辑不得再提交检查请求形态或连接 preset')

console.log('前端 AI 账户健康检查请求形态回归通过：默认派生与六域映射保持后端同源，表单与载荷已不再提交检查请求形态')
