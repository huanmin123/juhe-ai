import assert from 'node:assert/strict'

import {
  XAI_OPENAI_V1_PROFILE_ID,
  XAI_PROVIDER_CODE,
  isXaiProviderCode
} from '../../shared/providerProtocol'
import { buildAccountCredentials } from '../../views/accounts/accountCredentials'
import { providerModelsForProtocolProfile } from '../../views/accounts/accountEditFormPayload'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import {
  accountClientCompatibilityCapabilities,
  defaultEndpointModesForAccount,
  endpointModesForProfile
} from '../../views/accounts/accountProviderCapabilities'
import { testProviderByCode, testProviderDefinitions } from '../../views/accounts/__testkit__/providerFixtures'

const fallbackProviders = testProviderDefinitions()
const XAI_PROVIDER = testProviderByCode(XAI_PROVIDER_CODE)

assert.equal(isXaiProviderCode(XAI_PROVIDER_CODE), true)
assert(fallbackProviders.some((provider) => provider.code === XAI_PROVIDER_CODE), '投影夹具应包含 xAI')
assert.equal(XAI_PROVIDER.defaultProtocolProfileId, 'xai_openai_v1')

const profile = XAI_PROVIDER.protocolProfiles[0]
assert(profile, 'xAI 投影档案应包含 OpenAI v1')
assert.equal(profile.protocolFamily, 'openai', 'xAI 档案协议族应为 OpenAI')
// 2026-12-01 后补 xAI 取证批：官方 xai-sdk-ts 已覆盖 Responses API
// （client.responses.create / stream / 按 ID 检索），registry 面声明表与
// 词表均恢复 Responses，默认集因此为 chat+responses 四值。
assert.deepEqual(
  defaultEndpointModesForAccount({ provider: XAI_PROVIDER, profile }),
  ['chat_json', 'chat_sse', 'responses_json', 'responses_sse']
)
// 图像域账户不声明 endpoint modes：能力归域由投影 connectorUsage 判定，
// chat 声明集不得包含 images_json（五域退役后声明面仅 chat 域）。
assert.equal(
  defaultEndpointModesForAccount({ provider: XAI_PROVIDER, profile }).includes('images_json'),
  false,
  '新账户默认集不得包含 images_json（图像域账户不声明 endpoint modes）'
)
assert.equal(
  endpointModesForProfile(profile).includes('images_json'),
  false,
  'chat 声明集不得包含 images_json'
)
assert.deepEqual(
  accountClientCompatibilityCapabilities({
    ...profile,
    providerCode: XAI_PROVIDER_CODE
  }),
  ['openai_standard', 'codex_responses'],
  'xAI 原生 Responses 应同时支持 OpenAI-compatible 与 Codex Responses 请求形态'
)

const form = defaultAccountForm(XAI_PROVIDER_CODE, 'openai', fallbackProviders, XAI_OPENAI_V1_PROFILE_ID)
form.protocolFamily = 'openai'
form.baseUrl = 'https://api.x.ai/v1'
form.apiKey = 'xai-form-key'
form.apiKeys = ['xai-form-key']
const credentials = buildAccountCredentials({
  errorPolicyRules: [],
  responseInspectionRules: [],
  form
})
assert.equal(credentials.api_key, 'xai-form-key')
assert.equal('base_url' in credentials, false, 'API Key 凭据不再写 base_url（Base URL 位于账户顶层）')
assert.equal('supported_endpoint_modes' in credentials, false, 'API Key 凭据不再写端点形态（registry 自动派生）')
assert.equal(form.baseUrl, 'https://api.x.ai/v1', 'Base URL 由账户表单顶层承载')

assert.deepEqual(
  providerModelsForProtocolProfile([
    { label: 'grok-4.5', value: 'grok-4.5', supportedApiProtocols: ['chat_completions', 'responses'] },
    { label: 'grok-imagine-image', value: 'grok-imagine-image', supportedApiProtocols: ['images'] }
  ], profile).map((item) => item.value),
  ['grok-4.5'],
  'xAI OpenAI v1 文本档案不得把 image-only 模型暴露给 supportedModels 或 healthCheckModel'
)
// OpenAI 族单协议下模型下拉按档案已声明的 chat 协议放行，chat-only 模型仍是合法选项。
assert.deepEqual(
  providerModelsForProtocolProfile([
    { label: 'grok-4.5', value: 'grok-4.5', supportedApiProtocols: ['chat_completions', 'responses'] },
    { label: 'grok-chat-only', value: 'grok-chat-only', supportedApiProtocols: ['chat_completions'] }
  ], profile).map((item) => item.value),
  ['grok-4.5', 'grok-chat-only'],
  '协议族单选后 chat-only 模型继续按 Chat Completions 协议放行'
)

console.log('xAI 前端账户能力回归通过：OpenAI 单协议、默认端点集与客户端兼容语义符合预期')
