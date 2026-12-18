import { describe, expect, it } from 'vitest'

import type { AccountEditBasicDetail } from '@/types/domain'
import { testGenericProvider, testProviderDefinitions } from './__testkit__/providerFixtures'
import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'
import {
  buildAccountDraftTestPayload,
  buildAccountDraftTestSummary
} from './accountDraftTestPayload'

const providers = testProviderDefinitions()

function editDetail(credentials: Record<string, unknown>): AccountEditBasicDetail {
  return {
    id: 'acc-1',
    configRevision: 3,
    ownerSystemAccountId: 'sys-1',
    driverCode: 'gpt',
    providerProtocolProfileId: 'profile-gpt',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    name: '明文账户',
    protocolFamily: 'openai',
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
  const form = defaultAccountForm('gpt', 'openai', providers)
  form.name = '草稿测试账户'
  form.groupId = 'grp-1'
  form.baseUrl = 'https://api.openai.com/v1'
  form.supportedModels = [{ model: 'gpt-5.6-sol', matchMode: 'exact' }]
  form.healthCheckModel = 'gpt-5.6-sol'
  // 多 key 退役（设计 §4）：草稿凭据只保留唯一 apiKey。
  form.apiKey = apiKeys[0] ?? ''
  return form
}


describe('buildAccountDraftTestPayload 已存明文回填', () => {
  it('api_key：已存值为真实明文时保留回填', () => {
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ api_key: 'sk-real-single', base_url: 'https://api.openai.com/v1' }),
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
      accountDetail: editDetail({ api_key: 'sk-stored', base_url: 'https://api.openai.com/v1' }),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyDraftForm(['sk-stored']),
      providers: providers
    })
    expect(payload.credentials.api_key).toBe('sk-stored')
  })

  it('api_key：载荷 supportedModels 携带完整支持项对象数组（prefix 由后端候选过滤）', () => {
    const form = apiKeyDraftForm(['sk-stored'])
    form.supportedModels = [
      { model: 'gpt-5.6-sol', matchMode: 'exact' },
      { model: 'grok-image-*', matchMode: 'prefix' }
    ]
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: editDetail({ api_key: 'sk-stored', base_url: 'https://api.openai.com/v1' }),
      editingId: 'acc-1',
      errorPolicyRules: [],
      responseInspectionRules: [],
      form,
      providers: providers
    })
    // 映射目标可能引用 prefix 支持项，草稿载荷必须完整携带才能通过后端目标断言；
    // 人工测试候选在服务端只取 exact 项。
    expect(payload.supportedModels).toEqual([
      { model: 'gpt-5.6-sol', matchMode: 'exact' },
      { model: 'grok-image-*', matchMode: 'prefix' }
    ])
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

  it('五域表单：protocolFace 按表单域落域名，不回退 chat 能力档案的声明面（2026-12-01）', () => {
    const form = apiKeyDraftForm(['sk-image-draft'])
    form.capabilityDomain = 'image'
    form.supportedEndpointModes = []
    form.healthCheckModel = ''
    // 新建/克隆装载的五域表单可能带着共用 preset 的 chat 声明面（gpt 图像走
    // gpt_openai_v1）：后端五域草稿链只接受空或域名，chat 面会被 400「协议无效」。
    expect(form.protocolFace).toBe('chat_completions')
    const payload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form
    })
    expect(payload.protocolFace).toBe('image')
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

describe('buildAccountDraftTestPayload & buildAccountDraftTestSummary 多协议草稿载荷与跨族切换', () => {
  it('chat 域草稿载荷透传 protocols / testProtocol / protocolFamily / protocolFace；非 chat 域不提交 protocols/testProtocol', () => {
    const genericProvider = testGenericProvider()
    const allProviders = [...providers, genericProvider]
    const form = defaultAccountForm('generic', 'anthropic', allProviders)
    form.name = '通用多协议草稿'
    form.groupId = 'grp-1'
    form.baseUrl = 'https://relay.example.com'
    form.apiKey = 'sk-multi-proto'
    form.supportedModels = [{ model: 'claude-sonnet-4-6', matchMode: 'exact' }]
    form.healthCheckModel = 'claude-sonnet-4-6'
    form.protocols = ['chat_completions', 'messages']
    form.testProtocol = 'messages'
    form.protocolFace = 'messages'
    form.protocolFamily = 'anthropic'
    form.healthCheckEndpointMode = 'messages_sse'

    const payload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form,
      providers: allProviders
    })
    expect(payload.protocols).toEqual(['chat_completions', 'messages'])
    expect(payload.testProtocol).toBe('messages')
    expect(payload.protocolFamily).toBe('anthropic')
    expect(payload.protocolFace).toBe('messages')

    const imageForm = apiKeyDraftForm(['sk-image-no-proto'])
    imageForm.capabilityDomain = 'image'
    imageForm.supportedEndpointModes = []
    imageForm.healthCheckModel = ''
    imageForm.protocols = ['chat_completions']
    imageForm.testProtocol = 'chat_completions'
    const imagePayload = buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: imageForm,
      providers: allProviders
    })
    expect(imagePayload.protocolFace).toBe('image')
    expect('protocols' in imagePayload).toBe(false)
    expect('testProtocol' in imagePayload).toBe(false)
  })

  it('已保存 generic 账户从 OpenAI 跨族切到 Anthropic 时，摘要优先取新 protocolProfile 而非滞后 accountDetail', () => {
    const genericProvider = testGenericProvider()
    const allProviders = [...providers, genericProvider]
    const anthropicProfile = genericProvider.protocolProfiles.find((profile) => profile.protocolFamily === 'anthropic')
    expect(anthropicProfile).toBeDefined()

    const savedOpenAIDetail: AccountEditBasicDetail = {
      ...editDetail({ api_key: 'sk-generic-saved' }),
      driverCode: 'generic',
      providerProtocolProfileId: 'generic_openai_v1',
      connectionPresetCode: 'generic_openai_v1',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      protocolFamily: 'openai',
      protocolFace: 'chat_completions',
      protocols: ['chat_completions'],
      testProtocol: 'chat_completions',
      baseUrl: 'https://relay.example.com'
    }

    const form = defaultAccountForm('generic', 'anthropic', allProviders)
    form.name = '通用跨族编辑账户'
    form.groupId = 'grp-1'
    form.baseUrl = 'https://relay.example.com'
    form.apiKey = 'sk-generic-saved'
    form.supportedModels = [{ model: 'claude-sonnet-4-6', matchMode: 'exact' }]
    form.healthCheckModel = 'claude-sonnet-4-6'
    form.protocols = ['chat_completions', 'messages']
    form.testProtocol = 'messages'
    form.protocolFace = 'messages'
    form.protocolFamily = 'anthropic'
    form.providerProtocolProfileId = anthropicProfile!.id
    form.connectionPresetCode = anthropicProfile!.presetCode
    form.healthCheckEndpointMode = 'messages_sse'

    const draftPayload = buildAccountDraftTestPayload({
      accounts: [],
      accountDetail: savedOpenAIDetail,
      editingId: savedOpenAIDetail.id,
      errorPolicyRules: [],
      responseInspectionRules: [],
      form,
      providers: allProviders
    })

    const summary = buildAccountDraftTestSummary({
      accountDetail: savedOpenAIDetail,
      draftPayload,
      protocolProfile: anthropicProfile,
      protocolFace: form.testProtocol || form.protocolFace,
      scopeSystemAccountId: 'sys-1'
    })

    expect(summary.providerProtocolProfileId).toBe(anthropicProfile!.id)
    expect(summary.protocolCode).toBe('anthropic')
    expect(summary.protocolVersion).toBe('v1')
    expect(summary.protocolFamily).toBe('anthropic')
    expect(summary.protocols).toEqual(['chat_completions', 'messages'])
    expect(summary.testProtocol).toBe('messages')
    expect(summary.protocolFace).toBe('messages')
  })
})

describe('草稿测试载荷池-only（代理池设计 D5）', () => {
  const retiredDirectProxyKey = ['proxy', 'Profile', 'Id'].join('')

  function draftPayloadForPool(poolId?: string) {
    const form = apiKeyDraftForm(['sk-pool-draft'])
    form.proxyPoolId = poolId
    return buildAccountDraftTestPayload({
      accounts: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      form,
      providers
    })
  }

  it('草稿输入只提交裸 proxyPoolId，不提交已退役直连字段', () => {
    const payload = draftPayloadForPool(' pool-draft-1 ')
    expect(payload.proxyPoolId).toBe('pool-draft-1')
    expect(Object.keys(payload)).not.toContain(retiredDirectProxyKey)
  })

  it('草稿摘要由 proxyPoolId 投影 proxyTargetType=pool，不含已退役直连字段', () => {
    const payload = draftPayloadForPool('pool-draft-2')
    const summary = buildAccountDraftTestSummary({
      draftPayload: payload,
      protocolFace: payload.protocolFace,
      scopeSystemAccountId: 'sys-1'
    })
    expect(summary.proxyTargetType).toBe('pool')
    expect(summary.proxyPoolId).toBe('pool-draft-2')
    expect(Object.keys(summary)).not.toContain(retiredDirectProxyKey)
  })

  it('未绑定池的草稿摘要 proxyTargetType 为 null 且 proxyPoolId 缺省', () => {
    const payload = draftPayloadForPool(undefined)
    expect('proxyPoolId' in payload).toBe(false)
    const summary = buildAccountDraftTestSummary({
      draftPayload: payload,
      protocolFace: payload.protocolFace,
      scopeSystemAccountId: 'sys-1'
    })
    expect(summary.proxyTargetType).toBeNull()
    expect(summary.proxyPoolId).toBeUndefined()
    expect(Object.keys(summary)).not.toContain(retiredDirectProxyKey)
  })
})

