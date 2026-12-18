import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import { accountImportProtocolMarkdown, aiConversionPrompt, importTemplate } from '../../views/accounts/accountImportProtocol'

const importModalSource = readFileSync(
  resolve(dirname(fileURLToPath(import.meta.url)), '../../views/accounts/AccountImportModal.vue'),
  'utf8'
)
const sourceExampleBlock = sourceBetween(importModalSource, 'const sourceExample = computed', 'const accountColumns')

interface ImportTemplateAccount {
  ref?: string
  providerCode?: string
  protocolFamily?: string
  protocolFace?: string
  protocols?: string[]
  testProtocol?: string
  capabilityDomain?: string
  baseUrl?: string
  type?: unknown
  credentials?: Record<string, unknown>
  supportedModels?: unknown
  connections?: unknown
  providerProtocolProfileId?: unknown
  healthCheckConnectionPresetCode?: unknown
  healthCheckEndpointMode?: unknown
  healthCheckModel?: string
  rpmLimit?: unknown
  groupName?: string
}

interface ImportTemplateDocument {
  type?: string
  version?: number
  proxies?: unknown[]
  accounts?: ImportTemplateAccount[]
}

const template = JSON.parse(importTemplate) as ImportTemplateDocument

assertEqual(template.type, 'juhe-ai-account-import', '导入模板 type 必须保持当前协议')
assertEqual(template.version, 4, '导入模板 version 必须保持 v4（账户协议面 + generic 多协议加法字段）')
assertEqual(template.proxies, undefined, '导入模板不再包含已退役的顶层 proxies 示例（账户只通过 proxyPoolRef/proxyPoolId 绑定代理池）')

const accounts = template.accounts ?? []
assertTrue(accounts.length >= 8, '导入模板应覆盖对话与媒体域的代表性协议组合')

const protocolFamilies = new Set(['openai', 'anthropic', 'gemini', 'media'])
const byRef = (ref: string) => accounts.find((account) => account.ref === ref)

for (const account of accounts) {
  const label = `模板账号 ${account.ref ?? '(无 ref)'}`
  assertTrue(typeof account.providerCode === 'string' && account.providerCode.trim() !== '', `${label} 缺少 providerCode`)
  assertTrue(typeof account.protocolFamily === 'string' && protocolFamilies.has(account.protocolFamily), `${label} protocolFamily 必须是 openai/anthropic/gemini/media`)
  assertTrue(typeof account.baseUrl === 'string' && account.baseUrl.trim() !== '', `${label} 必须显式填写 baseUrl`)
  assertFalse(account.baseUrl?.includes('/chat/completions') ?? false, `${label} baseUrl 不得包含具体接口路径`)
  assertFalse(has(account, 'type'), `${label} 不再提交 type`)
  assertFalse(has(account, 'providerProtocolProfileId'), `${label} 不再提交 providerProtocolProfileId`)
  assertFalse(has(account, 'connections'), `${label} 不再提交 connections`)
  assertFalse(has(account, 'healthCheckConnectionPresetCode'), `${label} 不再提交 healthCheckConnectionPresetCode`)
  assertFalse(has(account, 'healthCheckEndpointMode'), `${label} 不再提交 healthCheckEndpointMode`)
  assertTrue(typeof account.protocolFace === 'string' && account.protocolFace.trim() !== '', `${label} v4 对话域必须显式填写 protocolFace 或由 protocols 推导测试协议`)
  if (account.protocols) {
    assertTrue(Array.isArray(account.protocols) && account.protocols.length > 0, `${label} protocols 必须是非空数组`)
    assertTrue(account.protocols.includes(account.protocolFace ?? ''), `${label} protocolFace 必须属于 protocols`)
    if (account.testProtocol) {
      assertTrue(account.protocols.includes(account.testProtocol), `${label} testProtocol 必须属于 protocols`)
    }
  }
  if (account.capabilityDomain && account.capabilityDomain !== 'chat') {
    assertEqual(account.protocolFace, account.capabilityDomain, `${label} 五域 protocolFace 必须等于 capabilityDomain`)
  } else {
    const faceFamily = account.protocolFace === 'messages' ? 'anthropic' : account.protocolFace === 'generate_content' ? 'gemini' : 'openai'
    assertEqual(account.protocolFamily, faceFamily, `${label} protocolFace 与 protocolFamily 映射必须一致`)
  }
  assertTrue(typeof account.healthCheckModel === 'string' && account.healthCheckModel.trim() !== '', `${label} 必须显式填写 healthCheckModel`)
  assertTrue(Array.isArray(account.supportedModels) && account.supportedModels.length > 0, `${label} 必须显式填写 supportedModels`)
  const exactModels = (account.supportedModels as Array<{ model?: string; matchMode?: string }>)
    .filter((item) => item?.matchMode === 'exact')
    .map((item) => item.model)
  assertTrue(exactModels.includes(account.healthCheckModel), `${label} healthCheckModel 必须是 supportedModels 的 exact 项`)
  assertTrue(typeof account.groupName === 'string' && account.groupName.trim() !== '', `${label} 必须保留 groupName 示例`)
  assertEqual(account.rpmLimit, 0, `${label} 必须显式补 rpmLimit: 0`)

  const credentials = account.credentials ?? {}
  assertFalse(has(credentials, 'base_url'), `${label} credentials 不再写 base_url（baseUrl 位于账户行）`)
  assertFalse(has(credentials, 'supported_endpoint_modes'), `${label} credentials 不再写 supported_endpoint_modes`)
  assertFalse(has(credentials, 'refresh_token') || has(credentials, 'access_token'), `${label} 不得包含 OAuth 凭据`)
  assertTrue(typeof credentials.api_key === 'string' && credentials.api_key.trim() !== '', `${label} 必须包含单把 api_key`)
  assertFalse(has(credentials, 'api_keys'), `${label} 不得提交已退役的 api_keys 池键（多 key 退役设计 §5.8）`)

  if (account.capabilityDomain && account.capabilityDomain !== 'chat') {
    assertTrue(['video', 'audio', 'image', 'embedding', 'rerank'].includes(account.capabilityDomain), `${label} capabilityDomain 非对话域取值非法`)
  }
}

assertEqual(byRef('deepseek-key-001')?.protocolFamily, 'openai', 'DeepSeek OpenAI 协议示例应使用 openai')
assertEqual(byRef('deepseek-claude-code-001')?.protocolFamily, 'anthropic', 'DeepSeek Claude Code 示例应使用 anthropic')
assertEqual(byRef('glm-general-001')?.baseUrl, 'https://open.bigmodel.cn/api/paas/v4', 'GLM 通用示例应使用官方版本根')
assertEqual(byRef('glm-coding-anthropic-001')?.protocolFamily, 'anthropic', 'GLM Coding Anthropic 示例应使用 anthropic')
assertEqual(byRef('anthropic-key-001')?.protocolFamily, 'anthropic', 'Anthropic 示例应使用 anthropic')
assertEqual(byRef('gemini-native-001')?.protocolFamily, 'gemini', 'Gemini 原生示例应使用 gemini')
assertEqual(byRef('gemini-openai-001')?.protocolFamily, 'openai', 'Gemini OpenAI 兼容示例应使用 openai')
assertEqual(byRef('volcengine-video-001')?.protocolFamily, 'openai', '火山视频示例应使用 openai（Ark preset）')
assertEqual(byRef('volcengine-video-001')?.capabilityDomain, 'video', '火山视频示例必须声明 video 能力域')
const genericMulti = byRef('generic-multi-001')
assertEqual(genericMulti?.providerCode, 'generic', '模板应包含 generic 通用中转多协议示例')
assertTrue(Array.isArray(genericMulti?.protocols) && genericMulti.protocols.includes('messages'), 'generic 多协议示例必须声明跨族 protocols')
assertEqual(genericMulti?.testProtocol, 'chat_completions', 'generic 多协议示例的 testProtocol 必须属于 protocols')
assertEqual(genericMulti?.protocolFace, genericMulti?.testProtocol, 'generic 多协议示例的 protocolFace 必须等于测试协议')

// ---- 来源格式示例（DR-39）：四个来源示例都必须携带模型列表 ----
assertMatch(sourceExampleBlock, /"supportedModels": \["gpt-5\.2"\]/, 'Sub2API 示例必须携带 supportedModels')
assertEqual((sourceExampleBlock.match(/"models": "gpt-5\.2"/g) ?? []).length, 2, 'NewAPI/One-API 示例必须各携带 models')
assertMatch(sourceExampleBlock, /models:\r?\n\s+- gpt-5\.2/, 'CLIProxyAPI 示例必须携带 models 列表')

// ---- AI 提示词 ----
assertMatch(aiConversionPrompt, /juhe-ai-account-import JSON/, 'AI 提示词应要求输出导入协议 JSON')
assertMatch(aiConversionPrompt, /协议 v4 \/ v5/, 'AI 提示词应引用协议 Markdown v4 / v5')
assertFalse(/v3 JSON/.test(aiConversionPrompt), 'AI 提示词不得再要求输出 v3')
assertMatch(aiConversionPrompt, /协议文件优先于你的默认认知/, 'AI 提示词应保持协议优先约束')
assertMatch(aiConversionPrompt, /只输出合法 JSON/, 'AI 提示词应继续禁止输出解释或 Markdown')
assertMatch(aiConversionPrompt, /不要编造来源数据里不存在的 token/, 'AI 提示词应继续约束 token 不可编造')
assertMatch(aiConversionPrompt, /pending_test 或 disabled/, 'AI 提示词应允许不确定账户导入为待检查或停用')
assertMatch(aiConversionPrompt, /protocolFamily 只能是 openai、anthropic、gemini、media/, 'AI 提示词应说明协议族取值')
assertMatch(aiConversionPrompt, /protocols 是对话域支持协议集合/, 'AI 提示词应说明 protocols 支持协议集合')
assertMatch(aiConversionPrompt, /baseUrl 对 generic 必填，十家真实厂商可省略/, 'AI 提示词应说明 baseUrl 仅对 generic 必填')
assertMatch(aiConversionPrompt, /generic 多协议可只填 protocols 并省略 protocolFace/, 'AI 提示词应说明仅 generic 多协议可省略 protocolFace')
assertMatch(aiConversionPrompt, /protocolFace \/ testProtocol 是测试协议/, 'AI 提示词应说明 protocolFace/testProtocol 是测试协议')
assertMatch(aiConversionPrompt, /generic 可跨协议族/, 'AI 提示词应说明 generic 可跨协议族多协议')
assertTrue(aiConversionPrompt.includes('协议矩阵'), 'AI 提示词应以协议矩阵为准，不维护易漂移的供应商枚举')
assertFalse(aiConversionPrompt.includes('仅 gpt / deepseek'), 'AI 提示词不得再保留漏 xai 的 Responses 供应商枚举')
assertTrue(accountImportProtocolMarkdown.includes('| `xai` | chat / video / image | `openai`（`chat_completions` / `responses`） |'), '协议矩阵必须声明 xai 的 Chat Completions / Responses')
assertMatch(aiConversionPrompt, /独立账户输出 version 4/, 'AI 提示词应说明独立账户使用 version 4')
assertMatch(aiConversionPrompt, /才输出 version 5 并用 families\[\]\.members\[\] 表达/, 'AI 提示词应说明父子账户使用 version 5 families[].members[]')
assertMatch(aiConversionPrompt, /不要提交 providerProtocolProfileId、connections、endpointModes/, 'AI 提示词应禁止旧连接与端点形态字段')
assertMatch(aiConversionPrompt, /OAuth 账户已退役/, 'AI 提示词应说明 OAuth 账户已退役')
assertMatch(aiConversionPrompt, /跨协议映射（含 Responses -> Chat Completions）已退役，提交会被拒绝/, 'AI 提示词应说明 Responses 到 Chat 跨协议映射已退役')

// ---- 协议 Markdown ----
assertMatch(accountImportProtocolMarkdown, /# juhe-ai AI 账户导入协议 v4 \/ v5/, '协议 Markdown 标题应为 v4 / v5')
assertMatch(accountImportProtocolMarkdown, /`version` 为 `4`（独立账户）或 `5`（含 `families\[\]` 父子账户）/, '协议 Markdown 字段表应说明 version 4 / 5')
assertTrue(accountImportProtocolMarkdown.includes('成员名由族名按顺序派生，不写 `name`'), '协议 Markdown 必须说明成员不写 name、由族名派生')
assertFalse(/成员只写子账户专属字段：`ref`、`name`/.test(accountImportProtocolMarkdown), '协议 Markdown 不得再把 name 列为成员可写字段')
assertMatch(accountImportProtocolMarkdown, /`protocolFace` \| 十家厂商对话域必填；generic 有 protocols 时可省略 \| string \|/, '协议 Markdown 必须把 protocolFace 暴露为十家厂商对话域必填、generic 有 protocols 时可省略')
assertMatch(accountImportProtocolMarkdown, /`protocols` \| 否 \| string\[\] \|/, '协议 Markdown 必须暴露 protocols 支持协议集合')
assertMatch(accountImportProtocolMarkdown, /`testProtocol` \| 否 \| string \|/, '协议 Markdown 必须暴露 testProtocol 测试协议')
assertMatch(accountImportProtocolMarkdown, /## v4 协议变更（不向后兼容）/, '协议 Markdown 应说明 v4 不向后兼容')
assertFalse(/## v1\/v2 兼容读取/.test(accountImportProtocolMarkdown), '协议 Markdown 不得再宣称 v1/v2/v3 兼容读取')
assertTrue(accountImportProtocolMarkdown.includes(importTemplate), '协议 Markdown 的完整示例应嵌入导入模板')
assertMatch(accountImportProtocolMarkdown, /## 协议矩阵/, '协议 Markdown 应包含协议矩阵')
assertMatch(accountImportProtocolMarkdown, /`protocolFamily` \| 否（可推导） \| string \| `openai`、`anthropic`、`gemini`、`media`/, '协议 Markdown 应说明 protocolFamily 可推导')
assertMatch(accountImportProtocolMarkdown, /`baseUrl` \| generic 是；十家厂商否 \| string \| 上游地址/, '协议 Markdown 应把 baseUrl 暴露为 generic 必填、十家厂商可省略')
assertMatch(accountImportProtocolMarkdown, /`capabilityDomain` \| 五域必填 \| string \|/, '协议 Markdown 应说明非对话域 capabilityDomain 必填')
assertFalse(/\| `type` \| 是 \| string \| `api_key`/.test(accountImportProtocolMarkdown), '协议 Markdown 不应再把 type 暴露为 v3 必填字段')
assertFalse(/## connections 条目字段/.test(accountImportProtocolMarkdown), '协议 Markdown 不应再包含 connections 条目章节')
assertFalse(/\| `healthCheckEndpointMode` \| 是 \|/.test(accountImportProtocolMarkdown), '协议 Markdown 不应再把 healthCheckEndpointMode 暴露为 v3 必填字段')
assertMatch(accountImportProtocolMarkdown, /OAuth 账户已退役/, '协议 Markdown 应明确 OAuth 账户已退役')
assertMatch(accountImportProtocolMarkdown, /`type: "oauth"` \/ `type: "google_oauth"` 的行会被明确拒绝/, '协议 Markdown 应说明旧 OAuth 行被拒绝')
assertMatch(accountImportProtocolMarkdown, /必须且只能有 `credentials\.api_key`（单个 Key 字符串）/, '协议 Markdown 凭据规则应说明仅接受单把 api_key')
assertFalse(/api_keys（非空字符串数组，最多 10 个）/.test(accountImportProtocolMarkdown), '协议 Markdown 不得再说明 api_keys 数组凭据')
assertMatch(aiConversionPrompt, /credentials\.api_keys 多 Key 数组已退役/, 'AI 提示词应说明多 Key 凭据已退役并拆分为单 Key 账户行')
assertMatch(accountImportProtocolMarkdown, /目录不是门禁/, '协议 Markdown 应说明目录不是门禁')
assertMatch(accountImportProtocolMarkdown, /`modelMappings` 只做协议等价的账号模型别名/, '协议 Markdown 应说明 modelMappings 只做协议等价别名')
assertMatch(accountImportProtocolMarkdown, /不接受 `credentials\.anthropic_version` 或 `credentials\.anthropic_beta`/, '协议 Markdown 应明确 Anthropic header 不属于账号凭据')
assertMatch(accountImportProtocolMarkdown, /`proxyPoolRef` 和 `proxyPoolId` 不能同时填写/, '协议 Markdown 应继续说明代理池引用字段互斥')
assertMatch(accountImportProtocolMarkdown, /账户只支持绑定代理池/, '协议 Markdown 应说明账户只支持绑定代理池、直连代理字段已退役')

// ---- 导入弹窗 UI 文案 ----
assertMatch(importModalSource, /粘贴 juhe-ai-account-import v4 \/ v5 JSON/, '导入弹窗占位符应提示 v4 / v5 协议')
assertMatch(importModalSource, /接受 juhe-ai-account-import v4 \/ v5 JSON/, '导入弹窗应声明接受 v4 / v5')
assertFalse(/兼容 v1\/v2/.test(importModalSource), '导入弹窗不得再宣称兼容 v1/v2/v3')
assertMatch(importModalSource, /juhe-ai-account-import-v4-v5-/, '协议 Markdown 下载文件名应带 v4-v5')
assertMatch(importModalSource, /accountIdentityProtocolText\(\{\s*protocolFace: item\.protocolFace/, '导入预览协议列应按条目 protocolFace 渲染，不凭协议族猜协议')
assertMatch(importModalSource, /title: '协议', dataIndex: 'protocolFamily'/, '导入预览应展示协议列而不是类型列')
assertFalse(/accountType/.test(importModalSource), '导入弹窗不应再引用 accountType')

console.log('账户导入协议回归通过：v4/v5 模板、AI 提示词与协议 Markdown 的字段/协议矩阵/OAuth 退场语义一致，模板账号通过协议面与健康检查同规则复算')

function has(record: Record<string, unknown> | object, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(record, key)
}

function assertEqual<T>(actual: T, expected: T, message: string): void {
  if (actual !== expected) {
    throw new Error(`${message}，实际 ${String(actual)}，期望 ${String(expected)}`)
  }
}

function assertTrue(value: boolean, message: string): void {
  if (!value) {
    throw new Error(message)
  }
}

function assertFalse(value: boolean, message: string): void {
  if (value) {
    throw new Error(message)
  }
}

function assertMatch(value: string, pattern: RegExp, message: string): void {
  if (!pattern.test(value)) {
    throw new Error(message)
  }
}

function sourceBetween(source: string, startMarker: string, endMarker: string): string {
  const start = source.indexOf(startMarker)
  const end = source.indexOf(endMarker, start + startMarker.length)
  if (start < 0 || end <= start) {
    throw new Error(`无法定位源码片段: ${startMarker}`)
  }
  return source.slice(start, end)
}
