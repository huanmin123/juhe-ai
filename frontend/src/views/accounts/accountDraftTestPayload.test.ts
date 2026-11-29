import { describe, expect, it } from 'vitest'

import type { AccountEditBasicDetail } from '@/types/domain'
import { testProviderDefinitions } from './__testkit__/providerFixtures'
import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'
import {
  buildAccountDraftTestPayload,
  validateAccountDraftTestForm
} from './accountDraftTestPayload'

const providers = testProviderDefinitions()

function editDetail(credentials: Record<string, unknown>, type: 'api_key' | 'oauth'): AccountEditBasicDetail {
  return {
    id: 'acc-1',
    configRevision: 3,
    ownerSystemAccountId: 'sys-1',
    providerCode: 'gpt',
    providerProtocolProfileId: 'profile-gpt',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    name: '明文账户',
    type,
    credentials,
    status: 'active',
    concurrencyLimit: 5,
    rpmLimit: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    supportedModels: [{ model: 'gpt-5.6-sol', matchMode: 'exact' }],
    tags: [],
    healthCheckModel: 'gpt-5.6-sol',
    healthCheckEndpointMode: 'chat_json'
  }
}

function apiKeyDraftForm(apiKeys: string[]): AccountFormModel {
  const form = defaultAccountForm('gpt', 'api_key', providers)
  form.name = '草稿测试账户'
  form.groupId = 'grp-1'
  form.baseUrl = 'https://api.openai.com/v1'
  form.supportedModels = [{ model: 'gpt-5.6-sol', matchMode: 'exact' }]
  form.healthCheckModel = 'gpt-5.6-sol'
  form.apiKeys = [...apiKeys]
  form.apiKey = apiKeys[0] ?? ''
  return form
}

function oauthDraftForm(tokens: { accessToken?: string; refreshToken?: string } = {}): AccountFormModel {
  const form = defaultAccountForm('gpt', 'oauth', providers)
  form.name = '草稿测试账户'
  form.groupId = 'grp-1'
  form.baseUrl = 'https://chatgpt.com/backend-api/codex'
  form.supportedModels = [{ model: 'gpt-5.6-sol', matchMode: 'exact' }]
  form.healthCheckModel = 'gpt-5.6-sol'
  form.accessToken = tokens.accessToken ?? ''
  form.refreshToken = tokens.refreshToken ?? ''
  return form
}

describe('buildAccountDraftTestPayload 已存明文回填', () => {
  it('api_key：已存值为真实明文时保留回填', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ api_key: 'sk-real-single', base_url: 'https://api.openai.com/v1' }, 'api_key'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyDraftForm(['']),
      providers: providers
    })
    expect(payload.credentials.api_key).toBe('sk-real-single')
  })

  it('api_key：编辑态已存明文 api_key 直接进测试载荷', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ api_key: 'sk-stored', base_url: 'https://api.openai.com/v1' }, 'api_key'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyDraftForm(['sk-stored']),
      providers: providers
    })
    expect(payload.credentials.api_key).toBe('sk-stored')
    expect(payload.credentials.base_url).toBe('https://api.openai.com/v1')
  })

  it('api_key：载荷 supportedModels 按 test-dispatch 契约发 exact 支持项对象数组', () => {
    const form = apiKeyDraftForm(['sk-stored'])
    form.supportedModels = [
      { model: 'gpt-5.6-sol', matchMode: 'exact' },
      { model: 'grok-image-*', matchMode: 'prefix' }
    ]
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ api_key: 'sk-stored', base_url: 'https://api.openai.com/v1' }, 'api_key'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form,
      providers: providers
    })
    expect(payload.supportedModels).toEqual([{ model: 'gpt-5.6-sol', matchMode: 'exact' }])
  })

  it('oauth：已存 token 为真实明文时保留回填', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ access_token: 'at-real', refresh_token: 'rt-real', base_url: 'https://chatgpt.com/backend-api/codex' }, 'oauth'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: oauthDraftForm(),
      providers: providers
    })
    expect(payload.credentials.access_token).toBe('at-real')
    expect(payload.credentials.refresh_token).toBe('rt-real')
  })

  it('oauth：表单直录的明文 token 优先进入测试载荷', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ access_token: 'at-stored', base_url: 'https://chatgpt.com/backend-api/codex' }, 'oauth'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: oauthDraftForm({ accessToken: 'at-typed' }),
      providers: providers
    })
    expect(payload.credentials.access_token).toBe('at-typed')
  })
})

describe('buildAccountDraftTestPayload 连接测试规格', () => {
  it('从表单协议档案透传 connectionPresetCode，供后端连接测试查找探测规格', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyDraftForm(['sk-draft'])
    })
    expect(payload.connectionPresetCode).toBe('gpt_openai_v1')
  })
})

describe('buildAccountDraftTestPayload 能力域通道', () => {
  it('五域表单：透传 capabilityDomain 且无声明集/检查模型时不抛错（连接测试草稿）', () => {
    const form = apiKeyDraftForm(['sk-image-draft'])
    form.capabilityDomain = 'image'
    form.supportedEndpointModes = []
    form.healthCheckModel = ''
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form
    })
    expect(payload.capabilityDomain).toBe('image')
    expect(payload.healthCheckModel).toBeUndefined()
  })

  it('chat 表单：capabilityDomain 等值透传，行为不变', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyDraftForm(['sk-chat-draft'])
    })
    expect(payload.capabilityDomain).toBe('chat')
  })
})

describe('validateAccountDraftTestForm OAuth 测试凭据', () => {
  it('已存 token 为真实明文：不再要求填写 Token', () => {
    const message = validateAccountDraftTestForm({
      accounts: [],
      accountDetail: editDetail({ access_token: 'at-real', refresh_token: 'rt-real' }, 'oauth'),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: oauthDraftForm(),
      hasAuthSession: false,
      providers: providers
    })
    expect(message).toBeUndefined()
  })
})
