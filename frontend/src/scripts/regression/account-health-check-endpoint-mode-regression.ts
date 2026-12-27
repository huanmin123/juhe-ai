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

// OAuth 退场后，请求形态由 registry 自动派生：表单不再提供检查协议选择，
// 创建/编辑载荷也不再提交 healthCheckEndpointMode / healthCheckConnectionPresetCode。
// 2026-12-02 多协议：支持协议独占一行位于支持模型下方，检查协议（原「测试
// 协议」）位于检查模型右侧；检查形态默认跟随检查协议（Gemini →
// generate_content_json，其余 → 面对应 SSE）。
const healthCheckFieldSource = readFileSync(
  new URL('../../views/accounts/AccountHealthCheckModelField.vue', import.meta.url),
  'utf8'
)
assert.doesNotMatch(healthCheckFieldSource, /healthCheckEndpointMode|accountTestEndpointModesForModel|imageOnlyModel/, '检查模型字段不得再提供检查协议选择或只读形态分支')
assert.doesNotMatch(healthCheckFieldSource, /检查协议|请求形态|自动推荐/, '检查模型字段不得再展示检查协议/请求形态/自动推荐文案')
// 2026-11-30 协议面选择：两列网格从检查模型字段上移到凭据段，检查模型字段只保留
// 自身 a-form-item；检查协议字段占网格右列，协议字段独占一行（对话域 = 支持协议；
// 五域 = 上游协议单选，2026-12-02 走查修订为与对话域同一位置），仅声明输入型形态的
// 对话账户（连接测试）回退为 Base URL 上方全宽行。
assert.doesNotMatch(healthCheckFieldSource, /health-check-config-grid/, '检查模型字段不得再自带两列网格容器（已上移到 AccountApiKeySection）')
const apiKeySectionSource = readFileSync(
  new URL('../../views/accounts/AccountApiKeySection.vue', import.meta.url),
  'utf8'
)
assert.match(apiKeySectionSource, /<div v-if="!connectionTest && !ordinaryChatForm" class="health-check-config-grid">[\s\S]*?<AccountHealthCheckModelField[\s\S]*?<AccountCheckProtocolField/, '普通对话表单隐藏检查模型与检查协议，专用表单保留网格')
assert.match(apiKeySectionSource, /<!-- 协议字段独占一行[\s\S]*?<AccountProtocolField\s+v-if="!connectionTest \|\| form\.capabilityDomain !== 'chat'"[\s\S]*?<div v-if="!connectionTest && !ordinaryChatForm" class="health-check-config-grid">/, '协议字段（对话支持协议 / 五域上游协议）必须独占一行位于支持模型下方、检查模型网格上方')
assert.match(apiKeySectionSource, /<AccountProtocolField\s+v-if="connectionTest && form\.capabilityDomain === 'chat'"[\s\S]*?<AccountCheckProtocolField\s+v-if="connectionTest"/, '仅声明输入型形态的对话账户必须在网格外依次回退支持协议与检查协议行；五域协议不得夹在 Base URL 上方')
assert.match(apiKeySectionSource, /@update-protocols="\$emit\('update-protocols', \$event\)"/, '支持协议变更事件必须从凭据段上抛')
assert.match(apiKeySectionSource, /@update-test-protocol="\$emit\('update-test-protocol', \$event\)"/, '检查协议变更事件必须从凭据段上抛')
assert.match(apiKeySectionSource, /grid-template-columns: repeat\(2, minmax\(0, 1fr\)\)/, '两列网格保持既有两列布局')
assert.match(apiKeySectionSource, /@media \(max-width: 768px\)[\s\S]*?\.health-check-config-grid[\s\S]*?grid-template-columns: minmax\(0, 1fr\)/, '移动端沿用既有 ≤768px 单列断点（不新增断点）')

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
