import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import { buildAccountCredentials } from '../../views/accounts/accountCredentials'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import {
  TEST_PROFILE_IDS,
  testProfileById,
  testProviderByCode,
  testProviderDefinitions
} from '../../views/accounts/__testkit__/providerFixtures'
import { validateAccountSaveForm } from '../../views/accounts/accountSavePayload'
import { validateBasicEditCredentialFields } from '../../views/accounts/useAccountEditSaveFlow'
import { managedOAuthProviderKind } from '../../views/accounts/accountProviderCapabilities'
import { normalizeGrokSsoTokens } from '../../views/accounts/grokSsoTokens'
import { inferGeminiOAuthType } from '../../views/accounts/geminiOAuthType'

const providers = testProviderDefinitions()
// P5c2：供应商/档案清单只来自 connector-options 投影装配，夹具按 registry 允许组合
// 构造九家真实厂商；已退役的 openai/hybrid 不在其中。
assert.deepEqual(
  providers.map((provider) => provider.code).sort(),
  ['anthropic', 'deepseek', 'gemini', 'glm', 'gpt', 'minimax', 'qwen', 'volcengine', 'xai'],
  '投影供应商清单只覆盖九家真实厂商，不含已退役的 OpenAI-compatible / 混合供应商'
)

const gpt = testProviderByCode('gpt')
const gptProfile = testProfileById(TEST_PROFILE_IDS.gpt)
assert.deepEqual(gpt.defaultSupportedModels, [], '投影装配不得凭空生成供应商默认模型清单')
const gptOAuthForm = defaultAccountForm('gpt', 'oauth', providers, TEST_PROFILE_IDS.gpt)
assert.equal(gptOAuthForm.supportedModels.length, 0, 'GPT OAuth 新建表单不得默认勾选任何模型')

const gemini = testProviderByCode('gemini')
const geminiProfile = testProfileById(TEST_PROFILE_IDS.geminiNative)
assert(geminiProfile.accountTypes.includes('google_oauth'))
const anthropic = testProviderByCode('anthropic')
const anthropicProfile = testProfileById(TEST_PROFILE_IDS.anthropic)
assert.deepEqual(anthropic.accountTypes, ['api_key', 'oauth'], 'Anthropic 投影供应商应开放 API Key 与 Bearer Token OAuth')
assert.deepEqual(anthropicProfile.accountTypes, ['api_key', 'oauth'], 'Anthropic 投影协议档案应开放 API Key 与 Bearer Token OAuth')
assert.equal(managedOAuthProviderKind({ provider: gpt, profile: gptProfile }), 'openai', 'GPT OAuth 必须分派到 OpenAI OAuth API')
assert.equal(managedOAuthProviderKind({ provider: anthropic, profile: anthropicProfile }), 'anthropic', 'Anthropic OAuth 必须分派到 Anthropic OAuth API')

const anthropicOAuthForm = defaultAccountForm('anthropic', 'oauth', providers, TEST_PROFILE_IDS.anthropic)
Object.assign(anthropicOAuthForm, {
  name: 'Anthropic OAuth',
  groupId: 'group-1',
  baseUrl: 'https://api.anthropic.com/v1',
  accessToken: 'anthropic-access',
  supportedModels: [{ model: 'claude-opus-4-8', matchMode: 'exact' }],
  healthCheckModel: 'claude-opus-4-8',
  healthCheckEndpointMode: 'messages_json'
})
assert.equal(validateAccountSaveForm({
  form: anthropicOAuthForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Anthropic OAuth 新建表单应允许直接录入 Access Token 保存')

const googleForm = defaultAccountForm('gemini', 'google_oauth', providers, TEST_PROFILE_IDS.geminiNative)
// P5c2 删除账户默认值里的 Google tier 镜像后，未选择 tier 时不再静默写入 gcp_standard。
assert.equal(googleForm.tierId, '', 'Google OAuth 新建表单不得内置 tier 默认值')
Object.assign(googleForm, {
  accessToken: 'access',
  refreshToken: 'refresh',
  googleClientId: 'client',
  googleClientSecret: 'secret',
  googleQuotaProjectId: 'quota',
  tierId: 'gcp_standard',
  baseUrl: 'https://generativelanguage.googleapis.com'
})
const googleCredentials = buildAccountCredentials({ errorPolicyRules: [], responseInspectionRules: [], form: googleForm })
assert.equal(googleCredentials.client_secret, 'secret')
assert.equal(googleCredentials.quota_project_id, 'quota')
assert.equal(googleCredentials.oauth_type, 'code_assist')
assert.equal(googleCredentials.tier_id, 'gcp_standard')
assert((googleCredentials.supported_endpoint_modes as string[]).includes('interactions_sse'))

const managedGoogleForm = defaultAccountForm('gemini', 'google_oauth', providers, TEST_PROFILE_IDS.geminiNative)
Object.assign(managedGoogleForm, {
  name: 'Gemini managed OAuth',
  proxyProfileId: 'proxy-e2e',
  groupId: 'group-1',
  baseUrl: 'https://generativelanguage.googleapis.com',
  supportedModels: [{ model: 'gemini-2.5-pro', matchMode: 'exact' }],
  healthCheckModel: 'gemini-2.5-pro',
  healthCheckEndpointMode: 'generate_content_json'
})
assert.equal(managedOAuthProviderKind({ provider: gemini, profile: geminiProfile }), 'gemini')
assert.equal(managedGoogleForm.oauthType, 'code_assist', 'Gemini OAuth 静态 fallback 默认应跟随后端 Code Assist 默认模式')
assert.equal(inferGeminiOAuthType({
  client_id: 'legacy-ai-studio-client.apps.googleusercontent.com',
  base_url: 'https://generativelanguage.googleapis.com'
}), 'ai_studio', '缺 oauth_type 的旧 AI Studio 账户必须按自建 client/base URL 恢复模式')
assert.equal(inferGeminiOAuthType({
  client_id: '681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com',
  project_id: 'legacy-code-assist-project',
  base_url: 'https://cloudcode-pa.googleapis.com'
}), 'code_assist', '缺 oauth_type 的旧 Code Assist 账户必须按 project/base URL 恢复模式')
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), '请先生成授权链接', 'Gemini Code Assist 使用内置客户端，不应强制填写 Client ID 与 Client Secret')
Object.assign(managedGoogleForm, { oauthType: 'ai_studio', tierId: 'aistudio_free' })
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), 'Gemini AI Studio OAuth 需要 Client ID 和 Client Secret', 'Gemini AI Studio OAuth 必须要求用户自己的客户端凭据')
Object.assign(managedGoogleForm, { googleClientId: 'client', googleClientSecret: 'secret' })
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), '请先生成授权链接', 'Gemini AI Studio OAuth 必须先创建 PKCE 授权会话')
Object.assign(managedGoogleForm, { oauthMode: 'refresh_token', refreshToken: 'refresh' })
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Gemini Refresh Token 创建应携带客户端凭据直接保存')
Object.assign(managedGoogleForm, {
  oauthType: 'code_assist',
  tierId: 'gcp_standard',
  oauthMode: 'access_token',
  accessToken: 'access',
  refreshToken: '',
  projectId: ''
})
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), 'Gemini Code Assist / Google One 直接 Token 需要 GCP Project ID', 'Gemini CLI 直接 Token 缺少 Project ID 时不得创建不可运行账户')
managedGoogleForm.projectId = 'project-direct-token'
assert.equal(validateAccountSaveForm({
  form: managedGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Gemini CLI Access Token 携带 Project ID 后应保留直接录入路径')

const xai = testProviderByCode('xai')
const xaiProfile = testProfileById(TEST_PROFILE_IDS.xai)
assert.equal(managedOAuthProviderKind({ provider: xai, profile: xaiProfile }), 'grok', 'xAI OAuth 必须分派到 Grok OAuth API')
const grokAccessTokenForm = defaultAccountForm('xai', 'oauth', providers, TEST_PROFILE_IDS.xai)
Object.assign(grokAccessTokenForm, {
  name: 'Grok direct token',
  proxyProfileId: 'proxy-e2e',
  groupId: 'group-1',
  oauthMode: 'access_token',
  accessToken: 'grok-access',
  supportedModels: [{ model: 'grok-4.5', matchMode: 'exact' }],
  healthCheckModel: 'grok-4.5',
  healthCheckEndpointMode: 'responses_json'
})
assert.equal(validateAccountSaveForm({
  form: grokAccessTokenForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Grok OAuth 应保留 Access Token 直接录入路径')
Object.assign(grokAccessTokenForm, { oauthMode: 'sso_cookie', accessToken: '', ssoTokens: '' })
assert.equal(validateAccountSaveForm({
  form: grokAccessTokenForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), '请填写至少一个 Grok Web SSO key', 'Grok SSO 批量导入必须提供至少一个 SSO key')
grokAccessTokenForm.ssoTokens = 'sso-1\nsso-2'
assert.equal(validateAccountSaveForm({
  form: grokAccessTokenForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Grok SSO 批量导入应复用 OAuth 账户公共配置')
assert.deepEqual(
  normalizeGrokSsoTokens('Cookie: sso=sso-1; Path=/\nsso-1\nsso-rw=sso-2; Secure'),
  ['sso-1', 'sso-2'],
  'Grok SSO 前端必须按后端 Cookie 语义 canonical 去重，保证部分失败索引可安全重试'
)

const editingGoogleForm = defaultAccountForm('gemini', 'google_oauth', providers, TEST_PROFILE_IDS.geminiNative)
Object.assign(editingGoogleForm, {
  name: '已存 Google OAuth',
  groupId: 'group-1',
  baseUrl: 'https://generativelanguage.googleapis.com',
  supportedModels: [{ model: 'gemini-2.5-pro', matchMode: 'exact' }],
  healthCheckModel: 'gemini-2.5-pro',
  healthCheckEndpointMode: 'generate_content_json'
})
assert.equal(validateBasicEditCredentialFields(editingGoogleForm), undefined, 'Google OAuth 基础编辑不得强制重填已存 token/client_secret')
assert.equal(validateAccountSaveForm({
  editingId: 'account-google-existing',
  form: editingGoogleForm,
  hasAuthSession: false,
  errorPolicyRules: [],
  responseInspectionRules: [],
  providers
}), undefined, 'Google OAuth 编辑保存不得强制重填已存 secret')

const oauthSectionSource = readFileSync(new URL('../../views/accounts/AccountOAuthSection.vue', import.meta.url), 'utf8')
const reauthorizeModalSource = readFileSync(new URL('../../views/accounts/AccountReauthorizeModal.vue', import.meta.url), 'utf8')
const authorizePanelSource = readFileSync(new URL('../../views/accounts/AccountOAuthAuthorizePanel.vue', import.meta.url), 'utf8')
const saveFlowSource = readFileSync(new URL('../../views/accounts/useAccountEditSaveFlow.ts', import.meta.url), 'utf8')
const editFormSource = readFileSync(new URL('../../views/accounts/useAccountEditForm.ts', import.meta.url), 'utf8')
assert.match(oauthSectionSource, /geminiCapabilitiesRequestId/, 'Gemini capabilities 请求必须使用代次保护')
assert.match(oauthSectionSource, /props\.form\.providerCode !== providerCode/, 'Gemini capabilities 返回后必须复核当前供应商')
assert.match(oauthSectionSource, /props\.form\.providerProtocolProfileId !== providerProtocolProfileId/, 'Gemini capabilities 返回后必须复核当前协议档案')
assert.match(oauthSectionSource, /disabled\s*\/><\/a-form-item>/, '已保存 Gemini 账户的 OAuth 类型必须锁定，类型迁移应走重新授权')
assert.match(oauthSectionSource, /geminiProfileDefaultEndpointModes/, 'Gemini OAuth 类型切换必须能恢复 AI Studio 协议档案端点能力')
assert.match(oauthSectionSource, /connectorFieldsLoaded/, '凭据字段投影状态必须由 useAccountEditForm 注入（T258 单例状态）')
assert.match(saveFlowSource, /googleOAuthCredentialProjectionMessage/, 'Google OAuth 保存必须消费凭据投影状态（T258）')
assert.match(saveFlowSource, /connectorCredentialFieldsLoaded/, '投影未就绪时保存必须拦截（T258）')
assert.match(editFormSource, /googleOAuthCredentialProjectionBlocked/, '投影未就绪时确认按钮必须禁用（T258）')
assert.match(reauthorizeModalSource, /geminiRequiresClientCredentials && form\.oauthMode !== 'access_token'/, 'AI Studio Refresh Token 重新授权必须显示客户端凭据字段')
assert.match(authorizePanelSource, /overflow-wrap: anywhere/, 'OAuth 多模式控件必须提供移动端长文案换行保护')

console.log('provider auth account capability regression passed')
