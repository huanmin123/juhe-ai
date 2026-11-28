import assert from 'node:assert/strict'

import {
  XAI_OPENAI_V1_PROFILE_ID,
  XAI_PROVIDER_CODE,
  isXaiProviderCode
} from '../../shared/providerProtocol'
import { buildAccountCredentials } from '../../views/accounts/accountCredentials'
import { buildAccountDraftTestSummary } from '../../views/accounts/accountDraftTestPayload'
import { providerModelsForProtocolProfile } from '../../views/accounts/accountEditFormPayload'
import { accountTypeChoicesForProvider } from '../../views/accounts/accountEditFormDisplay'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import {
  accountClientCompatibilityCapabilities,
  canCreateOAuthAccount,
  defaultEndpointModesForAccount,
  endpointModesForProfile,
  managedOAuthProviderKind
} from '../../views/accounts/accountProviderCapabilities'
import { accountEndpointModeOptions, accountEndpointModeOptionsForProfile } from '../../views/accounts/accountEndpointModes'
import { testProviderByCode, testProviderDefinitions } from '../../views/accounts/__testkit__/providerFixtures'
import { capabilityDomainAccountTypes } from '../../views/accounts/accountCapabilityDomains'

const fallbackProviders = testProviderDefinitions()
const XAI_PROVIDER = testProviderByCode(XAI_PROVIDER_CODE)

assert.equal(isXaiProviderCode(XAI_PROVIDER_CODE), true)
assert(fallbackProviders.some((provider) => provider.code === XAI_PROVIDER_CODE), '投影夹具应包含 xAI')
assert.equal(XAI_PROVIDER.defaultProtocolProfileId, XAI_OPENAI_V1_PROFILE_ID)
assert.deepEqual(XAI_PROVIDER.accountTypes, ['api_key', 'oauth'])
assert.deepEqual(XAI_PROVIDER.protocolProfiles[0]?.accountTypes, ['api_key', 'oauth'])

const profile = XAI_PROVIDER.protocolProfiles[0]
assert(profile, 'xAI 投影档案应包含 OpenAI v1')
assert.equal(canCreateOAuthAccount({ provider: XAI_PROVIDER, profile }), false, 'xAI 不应误走 GPT OAuth 创建入口')
assert.equal(managedOAuthProviderKind({ provider: XAI_PROVIDER, profile }), 'grok', 'xAI OAuth 应使用 Grok 托管授权接口')
assert.deepEqual(
  defaultEndpointModesForAccount({ provider: XAI_PROVIDER, profile, type: 'api_key' }),
  ['chat_json', 'chat_sse', 'responses_json', 'responses_sse']
)
// 图像域账户不声明 endpoint modes：能力归域由投影 connectorUsage 判定，
// chat 声明集不得包含 images_json（五域退役后声明面仅 chat 域）。
assert.equal(
  defaultEndpointModesForAccount({ provider: XAI_PROVIDER, profile, type: 'api_key' }).includes('images_json'),
  false,
  '新账户默认集不得包含 images_json（图像域账户不声明 endpoint modes）'
)
assert.equal(
  endpointModesForProfile(profile).includes('images_json'),
  false,
  'chat 声明集不得包含 images_json'
)
assert.deepEqual(
  capabilityDomainAccountTypes({ capabilityDomain: 'image', providerCode: XAI_PROVIDER_CODE, profile }),
  ['api_key'],
  'xAI API Key 必须按投影域判定可建图像账户'
)
assert(
  accountEndpointModeOptions.some((option) => option.value === 'images_json'),
  '账户表单上游接口能力选项必须包含 Images API'
)
assert(
  accountEndpointModeOptionsForProfile(profile).some((option) => option.value === 'images_json' && option.label === 'Images API'),
  'openai 档案的 Images API 选项必须渲染且标签为 Images API'
)
assert.deepEqual(
  accountClientCompatibilityCapabilities({
    ...profile,
    type: 'api_key'
  }),
  ['openai_standard', 'codex_responses'],
  'xAI 原生 Responses 应同时支持 OpenAI-compatible 与 Codex Responses 请求形态'
)

const choices = accountTypeChoicesForProvider(XAI_PROVIDER, fallbackProviders)
assert.equal(choices.length, 2)
assert.equal(choices[0]?.label, 'xAI / Grok API Key')
assert.equal(choices[0]?.tag, 'API Key')
assert.match(choices[0]?.description ?? '', /Chat Completions.*Responses/)
assert.equal(choices[1]?.label, 'Grok OAuth')
assert.equal(choices[1]?.tag, 'Grok OAuth')
assert.match(choices[1]?.description ?? '', /托管授权.*Refresh Token.*Access Token/)
assert.deepEqual(
  defaultEndpointModesForAccount({ provider: XAI_PROVIDER, profile, type: 'oauth' }),
  ['responses_json', 'responses_sse'],
  'Grok OAuth 的 Responses-only 必须保存在端点模式中'
)
assert.deepEqual(
  accountClientCompatibilityCapabilities({ ...profile, type: 'oauth' }),
  ['openai_standard'],
  'Grok OAuth 不得被标记为 Codex Responses 客户端'
)

const form = defaultAccountForm(XAI_PROVIDER_CODE, 'api_key', fallbackProviders, XAI_OPENAI_V1_PROFILE_ID)
form.apiKey = 'xai-form-key'
form.apiKeys = ['xai-form-key']
const credentials = buildAccountCredentials({
  errorPolicyRules: [],
  responseInspectionRules: [],
  form
})
assert.equal(credentials.api_key, 'xai-form-key')
assert.equal(credentials.base_url, 'https://api.x.ai/v1')
assert.deepEqual(credentials.supported_endpoint_modes, ['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])

const grokOAuthForm = defaultAccountForm(XAI_PROVIDER_CODE, 'oauth', fallbackProviders, XAI_OPENAI_V1_PROFILE_ID)
grokOAuthForm.accessToken = 'grok-access'
grokOAuthForm.refreshToken = 'grok-refresh'
const grokOAuthCredentials = buildAccountCredentials({
  currentCredentials: {
    access_token: 'grok-access',
    refresh_token: 'grok-refresh',
    token_type: 'Bearer',
    scope: 'openid api:access',
    sub: 'xai-user',
    team_id: 'xai-team',
    subscription_tier: 'supergrok',
    entitlement_status: 'active'
  },
  errorPolicyRules: [],
  responseInspectionRules: [],
  form: grokOAuthForm
})
assert.equal(grokOAuthCredentials.token_type, 'Bearer')
assert.equal(grokOAuthCredentials.scope, 'openid api:access')
assert.equal(grokOAuthCredentials.sub, 'xai-user')
assert.equal(grokOAuthCredentials.team_id, 'xai-team')
assert.equal(grokOAuthCredentials.subscription_tier, 'supergrok')
assert.equal(grokOAuthCredentials.entitlement_status, 'active')

const grokDraftSummary = buildAccountDraftTestSummary({
  draftPayload: {
    providerCode: XAI_PROVIDER_CODE,
    providerProtocolProfileId: XAI_OPENAI_V1_PROFILE_ID,
    name: 'Grok OAuth draft',
    type: 'oauth',
    credentials: grokOAuthCredentials,
    concurrencyLimit: 1,
    priority: 0,
    supportedModels: ['grok-4.5'],
    healthCheckModel: 'grok-4.5',
    healthCheckEndpointMode: 'responses_json',
    modelMappings: [],
    groupId: 'group-xai'
  },
  protocolProfile: profile
})
assert.equal(grokDraftSummary.clientCompatibility, 'openai_standard', 'Grok OAuth 草稿测试不得误归为 Codex Responses 客户端')

assert.deepEqual(
  providerModelsForProtocolProfile([
    { label: 'grok-4.5', value: 'grok-4.5', supportedApiProtocols: ['chat_completions', 'responses'] },
    { label: 'grok-imagine-image', value: 'grok-imagine-image', supportedApiProtocols: ['images'] }
  ], profile).map((item) => item.value),
  ['grok-4.5'],
  'xAI OpenAI v1 文本档案不得把 image-only 模型暴露给 supportedModels 或 healthCheckModel'
)
// OpenAI 族 OAuth 写侧只允许 Responses 对（后端 openAIFamilyVocabulary），模型
// 下拉同样不得保留 chat-only 模型，否则会保存出永远无法调度的支持模型。
assert.deepEqual(
  providerModelsForProtocolProfile([
    { label: 'grok-4.5', value: 'grok-4.5', supportedApiProtocols: ['chat_completions', 'responses'] },
    { label: 'grok-chat-only', value: 'grok-chat-only', supportedApiProtocols: ['chat_completions'] }
  ], profile, 'oauth').map((item) => item.value),
  ['grok-4.5'],
  'OpenAI 族 OAuth 模型下拉必须按 Responses-only 词表收敛'
)

console.log('xAI 前端账户能力回归通过：API Key、Grok OAuth、端点模式与客户端兼容语义符合预期')
