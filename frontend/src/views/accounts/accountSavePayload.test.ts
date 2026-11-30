import { describe, expect, it } from 'vitest'

import {
  buildAccountSavePayload,
  buildAccountUpdatePayload,
  validateAccountModelMappings,
  validateAccountSaveForm
} from './accountSavePayload'
import {
  buildAccountAdvancedUpdatePatch,
  buildAccountBasicEditSnapshot,
  buildAccountBasicUpdatePatch
} from './accountEditPatch'
import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountSupportedModelInput } from '@/types/domain'
import { accountModelMappingOutboundPreview } from './accountModelMappingInput'
import { testProfileById, testProviderDefinitions, TEST_PROFILE_IDS } from './__testkit__/providerFixtures'

const providers = testProviderDefinitions()

function supportedModels(...names: string[]): AccountSupportedModelInput[] {
  return names.map((model) => ({
    model,
    matchMode: model.endsWith('*') ? 'prefix' : 'exact'
  }))
}

function mappingRow(overrides: Partial<AccountFormModel['modelMappings'][number]> = {}): AccountFormModel['modelMappings'][number] {
  return {
    sourceModel: 'client-model',
    sourceMatchMode: 'exact',
    sourceEndpointFamily: 'chat_completions',
    targetSupportedModel: 'upstream-model',
    targetEndpointFamily: 'chat_completions',
    enabled: true,
    ...overrides
  }
}

const openAIProfile = testProfileById(TEST_PROFILE_IDS.gpt)

// 2026-11-26 支持项对象数组/映射目标改支持项名字（自定义模型与模型映射设计
// §6.2/§6.3/§11.6）：目录只是左侧建议，目标必须引用本账户最终支持项。
describe('validateAccountModelMappings 支持项目标与通配矩阵', () => {
  it('左侧目录外名字放行，目标为账户支持项时整行通过', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'out-of-catalog-client' })],
      supportedModels('upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toBeUndefined()
  })

  it('目标不在本账户支持项集合时拒绝', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ targetSupportedModel: 'other-model' })],
      supportedModels('upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('模型映射的上游支持项必须从账户支持模型中选择：other-model')
  })

  it('映射源与本账户支持项同名/通配重叠时拒绝', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'upstream-model', targetSupportedModel: 'other-model' })],
      supportedModels('upstream-model', 'other-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('重叠')
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'qwen-*', sourceMatchMode: 'prefix' })],
      supportedModels('qwen-max', 'upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('重叠')
  })

  it('精确源改写为通配目标拒绝，左右恒等改写拒绝', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'client-exact', targetSupportedModel: 'upstream-*' })],
      supportedModels('upstream-*'),
      ['chat_json'],
      openAIProfile
    )).toContain('不允许精确客户端名改写为通配上游目标')
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'same-model', targetSupportedModel: 'same-model' })],
      supportedModels('same-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('左右恒等改写被拒绝')
  })

  it('通配源 → 通配目标允许，出站名按前缀替换', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'claude-*', sourceMatchMode: 'prefix', targetSupportedModel: 'gpt-*' })],
      supportedModels('gpt-*', 'gpt-5.6-sol'),
      ['chat_json'],
      openAIProfile
    )).toBeUndefined()
  })

  it('出站预览：仅通配→通配展示前缀替换说明，固定转发行不展示预览（2026-11-30 裁决）', () => {
    expect(accountModelMappingOutboundPreview(
      mappingRow({ sourceModel: 'deepseek-v4.1-flash', targetSupportedModel: 'deepseek-flash' })
    )).toBe('')
    expect(accountModelMappingOutboundPreview(
      mappingRow({ sourceModel: 'claude-*', sourceMatchMode: 'prefix', targetSupportedModel: 'gpt-5.6-sol' })
    )).toBe('')
    expect(accountModelMappingOutboundPreview(
      mappingRow({ sourceModel: 'claude-*', sourceMatchMode: 'prefix', targetSupportedModel: 'gpt-*' })
    )).toBe('前缀替换：claude-{后缀} → gpt-{后缀}')
  })

  it('协议结构校验不因目录/支持项目标而豁免（Responses → Chat 仍拒绝）', () => {
    expect(validateAccountModelMappings(
      [mappingRow({
        sourceModel: 'legacy-client-model',
        sourceEndpointFamily: 'responses',
        targetSupportedModel: 'legacy-upstream-model'
      })],
      supportedModels('legacy-upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('模型映射客户端协议与上游协议必须一致')
  })

  it('重复源（同协议 + 同模式 + 同名）拒绝', () => {
    expect(validateAccountModelMappings(
      [mappingRow(), mappingRow()],
      supportedModels('upstream-model', 'upstream-2'),
      ['chat_json'],
      openAIProfile
    )).toContain('已重复配置映射')
  })

  it('源名字语法非法时拒绝（裸星/中间星/非法字符）', () => {
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'bad*name' })],
      supportedModels('upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('通配星号')
    expect(validateAccountModelMappings(
      [mappingRow({ sourceModel: 'bad name' })],
      supportedModels('upstream-model'),
      ['chat_json'],
      openAIProfile
    )).toContain('只能包含字母、数字')
  })

  it('五域同族改名按能力域放行，不要求 endpoint mode 声明', () => {
    const cases = [
      { domain: 'image' as const, family: 'images' as const },
      { domain: 'embedding' as const, family: 'embeddings' as const },
      { domain: 'rerank' as const, family: 'rerank' as const },
      { domain: 'video' as const, family: 'video_generation' as const },
      { domain: 'audio' as const, family: 'tts' as const }
    ]
    for (const item of cases) {
      expect(validateAccountModelMappings(
        [mappingRow({
          sourceModel: 'client-model',
          sourceEndpointFamily: item.family,
          targetSupportedModel: 'upstream-model',
          targetEndpointFamily: item.family
        })],
        supportedModels('upstream-model'),
        [],
        openAIProfile,
        { capabilityDomain: item.domain }
      )).toBeUndefined()
    }
  })

  it('五域映射与账户能力域不一致时拒绝（文本族与五域族互斥）', () => {
    expect(validateAccountModelMappings(
      [mappingRow({
        sourceEndpointFamily: 'images',
        targetEndpointFamily: 'images'
      })],
      supportedModels('upstream-model'),
      ['chat_json'],
      openAIProfile,
      { capabilityDomain: 'chat' }
    )).toContain('要求账户能力域为图像')
    expect(validateAccountModelMappings(
      [mappingRow({
        sourceEndpointFamily: 'chat_completions',
        targetEndpointFamily: 'chat_completions'
      })],
      supportedModels('upstream-model'),
      [],
      openAIProfile,
      { capabilityDomain: 'image' }
    )).toContain('要求账户能力域为对话')
  })
})

describe('validateAccountSaveForm oauthDefaultsAllowed（access_token 直录无派生兜底）', () => {
  it('四家托管供应商 access_token 直录创建空支持模型在提交前被拦截', () => {
    const directTokenForm = defaultAccountForm('gpt', 'oauth', providers)
    directTokenForm.oauthMode = 'access_token'
    directTokenForm.name = '直录 Token 账户'
    directTokenForm.groupId = 'group-direct-token'
    directTokenForm.group = { id: directTokenForm.groupId, name: '直录 Token 分组' }
    directTokenForm.baseUrl = 'https://api.openai.com/v1'
    directTokenForm.accessToken = 'at-direct-token'
    directTokenForm.supportedModels = []
    expect(validateAccountSaveForm({
      form: directTokenForm,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers: providers
    })).toBe('请选择或输入至少一个支持模型')
  })

  it('托管授权形态（refresh_token）空支持模型仍放行，由后端 CreateOAuthAccount 派生', () => {
    const managedForm = defaultAccountForm('gpt', 'oauth', providers)
    managedForm.oauthMode = 'refresh_token'
    managedForm.name = '托管创建账户'
    managedForm.groupId = 'group-managed-create'
    managedForm.group = { id: managedForm.groupId, name: '托管创建分组' }
    managedForm.baseUrl = 'https://api.openai.com/v1'
    managedForm.refreshToken = 'rt-managed'
    managedForm.proxyProfileId = 'proxy-managed'
    managedForm.supportedModels = []
    expect(validateAccountSaveForm({
      form: managedForm,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers: providers
    })).toBeUndefined()
  })
})

describe('payloadHealthCheckEndpointMode 载荷出口域契约（T259 链路收口）', () => {
  function baseForm(providerCode: string): AccountFormModel {
    const form = defaultAccountForm(providerCode, 'api_key', providers)
    form.name = '域契约单测账户'
    form.groupId = 'group-domain-contract'
    form.apiKey = 'sk-domain-contract'
    form.apiKeys = ['sk-domain-contract']
    form.baseUrl = 'https://api.example.com/v1'
    form.supportedModels = supportedModels('grok-imagine-image-2.0')
    form.healthCheckModel = 'grok-imagine-image-2.0'
    return form
  }

  it('图像域账户残留 chat_sse 在载荷出口回退域常量 images_json', () => {
    const form = baseForm('xai')
    form.capabilityDomain = 'image'
    // 模拟 provider 语义残留：defaultAccountForm 初始化（xAI→chat_sse）在
    // 27 值白名单内合法，UI 归位漏网时载荷出口必须兜底。
    form.healthCheckEndpointMode = 'chat_sse'
    const payload = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.healthCheckEndpointMode).toBe('images_json')
  })

  it('非对话域逐域常量回退（video/audio/embedding/rerank）', () => {
    const cases: Array<[AccountFormModel['capabilityDomain'], string]> = [
      ['video', 'video_create'],
      ['audio', 'audio_speech'],
      ['embedding', 'embeddings_json'],
      ['rerank', 'rerank_json']
    ]
    for (const [domain, expected] of cases) {
      const form = baseForm('xai')
      form.capabilityDomain = domain
      form.healthCheckEndpointMode = 'chat_sse'
      const payload = buildAccountSavePayload({
        accounts: [],
        form,
        errorPolicyRules: [],
        responseInspectionRules: []
      })
      expect(payload.healthCheckEndpointMode).toBe(expected)
    }
  })

  it('chat 域维持 provider 语义原样透传', () => {
    const form = baseForm('xai')
    form.capabilityDomain = 'chat'
    form.healthCheckEndpointMode = 'chat_sse'
    const payload = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.healthCheckEndpointMode).toBe('chat_sse')
  })
})

describe('backgroundProbeEnabled 手动模式（AI账户后台自动探测总开关设计 §2/§4）', () => {
  function manualModeForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'api_key', providers)
    form.name = '手动模式单测账户'
    form.groupId = 'group-manual-probe'
    form.apiKey = 'sk-manual-probe'
    form.apiKeys = ['sk-manual-probe']
    form.baseUrl = 'https://api.openai.com/v1'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    form.backgroundProbeEnabled = false
    return form
  }

  it('创建 payload 携带总开关关闭值，编辑 payload 构造保留该键供 PATCH delta 差量', () => {
    const payload = buildAccountSavePayload({
      accounts: [],
      form: manualModeForm(),
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.backgroundProbeEnabled).toBe(false)
    expect(buildAccountUpdatePayload(payload).backgroundProbeEnabled).toBe(false)
  })

  it('媒体域创建/编辑 payload 统一携带总开关键（连接测试账户同样受总开关约束）', () => {
    const form = manualModeForm()
    form.capabilityDomain = 'audio'
    const payload = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.backgroundProbeEnabled).toBe(false)
    expect(buildAccountUpdatePayload(payload).backgroundProbeEnabled).toBe(false)
  })

  it('手动模式显式选择待检查在提交前被拦截', () => {
    const form = manualModeForm()
    form.status = 'pending_test'
    form.statusSelectionExplicit = true
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers: providers
    })).toBe('手动模式不适用待检查状态：请选择可调度或停用')
  })

  it('非显式选择的过程态账户（异常装载映射）放行，PATCH 不携带 status 行为零变化', () => {
    const form = manualModeForm()
    form.status = 'pending_test'
    form.statusSelectionExplicit = false
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers: providers
    })).toBeUndefined()
  })
})

describe('connections 编辑链透传（T94：编辑 Base URL 必须同步连接域）', () => {
  function apiKeyForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'api_key', providers)
    form.name = '连接域同步单测账户'
    form.groupId = 'group-conn-sync'
    form.apiKey = 'sk-conn-sync'
    form.apiKeys = ['sk-conn-sync']
    form.baseUrl = 'https://old.example.com/v1'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    return form
  }

  it('编辑 payload 构造与创建链同构携带连接集合', () => {
    const payload = buildAccountSavePayload({
      accounts: [],
      form: apiKeyForm(),
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.connections).toHaveLength(1)
    expect(buildAccountUpdatePayload(payload).connections).toEqual(payload.connections)
  })

  it('修改 Base URL 后编辑 payload 的连接集合携带新地址（网关拨号事实源随之更新）', () => {
    const form = apiKeyForm()
    form.baseUrl = 'https://new.example.com/v1'
    const payload = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(buildAccountUpdatePayload(payload).connections?.[0]?.baseUrl).toBe('https://new.example.com/v1')
  })

  it('OAuth 清空 Base URL 时编辑 payload 不携带连接集合（不触发空集合整替换）', () => {
    const form = defaultAccountForm('gpt', 'oauth', providers)
    form.name = 'OAuth 无连接单测'
    form.groupId = 'group-oauth-conn'
    form.baseUrl = ''
    form.accessToken = 'at-conn-sync'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    const payload = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.connections).toBeUndefined()
    expect(buildAccountUpdatePayload(payload)).not.toHaveProperty('connections')
  })
})

// T94 差量口径：编辑链真正提交的是 buildAccountAdvancedUpdatePatch /
// buildAccountBasicUpdatePatch 产出的 PATCH delta，而不是整份 payload。
// 「只提交相对基线变化的字段」契约要求 baseUrl 未变时不出现 connections，
// 变化时整集合提交且与凭据域 base_url 同源同值。
describe('connections 编辑差量（T94：仅 Base URL/请求形态变化时进入 PATCH）', () => {
  function editForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'api_key', providers)
    form.name = '连接差量单测账户'
    form.groupId = 'group-conn-delta'
    form.apiKey = 'sk-conn-delta'
    form.apiKeys = ['sk-conn-delta']
    form.baseUrl = 'https://old.example.com/v1'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    form.healthCheckEndpointMode = 'chat_json'
    return form
  }

  function payloadFor(form: AccountFormModel) {
    return buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
  }

  it('高级编辑 Base URL 变化时 delta 携带同构 connections 且 baseUrl 为新值', () => {
    const baseline = payloadFor(editForm())
    const currentForm = editForm()
    currentForm.baseUrl = 'https://new.example.com/v1'
    const current = payloadFor(currentForm)

    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 12)

    expect(delta?.expectedConfigRevision).toBe(12)
    expect(delta?.connections).toEqual([{
      connectionPresetCode: 'gpt_openai_v1',
      baseUrl: 'https://new.example.com/v1',
      endpointModes: currentForm.supportedEndpointModes,
      enabled: true
    }])
    // 凭据域与连接域同源同值：两个副本一起对齐，避免再次分叉。
    expect(delta?.credentialsPatch?.base_url).toBe('https://new.example.com/v1')
  })

  it('高级编辑 Base URL 未变时 delta 不含 connections（只提交变化字段）', () => {
    const baseline = payloadFor(editForm())
    const currentForm = editForm()
    currentForm.priority += 3
    const current = payloadFor(currentForm)

    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 12)

    expect(delta).toEqual({ priority: currentForm.priority, expectedConfigRevision: 12 })
    expect(delta).not.toHaveProperty('connections')
  })

  it('仅请求形态变化时 delta 携带 connections（连接域 endpointModes 随编辑同步）', () => {
    const baselineForm = editForm()
    baselineForm.supportedEndpointModes = ['chat_json', 'chat_sse']
    const baseline = payloadFor(baselineForm)
    const currentForm = editForm()
    currentForm.supportedEndpointModes = ['chat_json']
    const current = payloadFor(currentForm)

    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 12)

    expect(delta?.connections).toEqual([{
      connectionPresetCode: 'gpt_openai_v1',
      baseUrl: 'https://old.example.com/v1',
      endpointModes: ['chat_json'],
      enabled: true
    }])
    expect(delta?.credentialsPatch?.supported_endpoint_modes).toEqual(['chat_json'])
  })

  it('基础编辑 Base URL 变化时 delta 携带 connections；未变时不含 connections', () => {
    const form = editForm()
    const baseline = buildAccountBasicEditSnapshot(form, { api_key: 'sk-conn-delta' })
    const changed = editForm()
    changed.baseUrl = 'https://basic-new.example.com/v1'
    const changedSnapshot = buildAccountBasicEditSnapshot(changed, { api_key: 'sk-conn-delta' })

    const changedDelta = buildAccountBasicUpdatePatch(changedSnapshot, baseline, 5)
    expect(changedDelta?.connections).toEqual([{
      connectionPresetCode: 'gpt_openai_v1',
      baseUrl: 'https://basic-new.example.com/v1',
      endpointModes: changed.supportedEndpointModes,
      enabled: true
    }])
    expect(changedDelta?.credentialsPatch?.base_url).toBe('https://basic-new.example.com/v1')

    const unchanged = editForm()
    unchanged.priority += 1
    const unchangedDelta = buildAccountBasicUpdatePatch(
      buildAccountBasicEditSnapshot(unchanged, { api_key: 'sk-conn-delta' }),
      baseline,
      5
    )
    expect(unchangedDelta).not.toHaveProperty('connections')
  })

  it('创建链形状不回归：connections 仍为单条默认连接并与健康检查 preset 一致', () => {
    const form = editForm()
    const payload = payloadFor(form)

    expect(payload.connections).toEqual([{
      connectionPresetCode: 'gpt_openai_v1',
      baseUrl: 'https://old.example.com/v1',
      endpointModes: form.supportedEndpointModes,
      enabled: true
    }])
    expect(payload.healthCheckConnectionPresetCode).toBe('gpt_openai_v1')
  })
})

// 2026-11-21 五域退役（AI账户上游接口能力设计 §3）：非对话域 payload 不携带
// 凭据 supported_endpoint_modes 与 connections[].endpointModes；声明校验跳过。
describe('validateAccountSaveForm / buildAccountSavePayload 五域退役', () => {
  function fiveDomainForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'api_key', providers)
    form.capabilityDomain = 'video'
    form.name = '五域退役单测账户'
    form.groupId = 'group-five-domain'
    form.apiKey = 'sk-five-domain'
    form.apiKeys = ['sk-five-domain']
    form.baseUrl = 'https://api.openai.com/v1'
    form.supportedModels = supportedModels('doubao-seedance')
    form.healthCheckModel = 'doubao-seedance'
    // 表单残留声明集（理论上装载链已清空）：payload 必须剥离。
    form.supportedEndpointModes = ['chat_json', 'chat_sse']
    return form
  }

  it('创建 payload：凭据与连接载荷均不携带声明集键', () => {
    const payload = buildAccountSavePayload({
      accounts: [],
      form: fiveDomainForm(),
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.capabilityDomain).toBe('video')
    expect(payload.credentials).not.toHaveProperty('supported_endpoint_modes')
    expect(payload.connections?.[0]).not.toHaveProperty('endpointModes')
  })

  it('编辑差量：Base URL 变化时连接差量进入 PATCH 但不含 endpointModes，凭据差量不含声明集', () => {
    const form = fiveDomainForm()
    const baseline = buildAccountSavePayload({
      accounts: [],
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    const changedForm = fiveDomainForm()
    changedForm.supportedEndpointModes = ['chat_json']
    changedForm.baseUrl = 'https://changed.example.com/v1'
    const current = buildAccountSavePayload({
      accounts: [],
      form: changedForm,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 6)
    expect(delta?.connections).toEqual([{
      connectionPresetCode: 'gpt_openai_v1',
      baseUrl: 'https://changed.example.com/v1',
      enabled: true
    }])
    expect(delta?.credentialsPatch?.base_url).toBe('https://changed.example.com/v1')
    expect(delta?.credentialsPatch).not.toHaveProperty('supported_endpoint_modes')
  })

  it('校验跳过：五域残留空声明集不再触发「至少选择一项上游接口能力」', () => {
    const form = fiveDomainForm()
    form.supportedEndpointModes = []
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers: providers
    })).toBeUndefined()
  })
})

// T102：编辑态供应商身份由连接 preset 反查派生，派生仍为空属 fail-closed——
// 刷新不可解，文案必须可操作；创建态保留选择引导原文案。
describe('validateAccountSaveForm 编辑态 fail-closed 文案（T102）', () => {
  function editingFormBase(): AccountFormModel {
    return defaultAccountForm('gpt', 'api_key', providers)
  }

  it('编辑态缺供应商身份：返回可操作文案而非「请先选择供应商」', () => {
    const form = editingFormBase()
    form.providerCode = ''
    form.providerProtocolProfileId = ''
    expect(validateAccountSaveForm({
      editingId: 'acc_t102',
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: []
    })).toBe('该账户没有可编辑的供应商身份（自定义协议连接），暂不支持表单编辑：请重建账户或联系管理员')
  })

  it('编辑态缺协议档案：返回可操作文案而非「请刷新后重试」', () => {
    const form = editingFormBase()
    form.providerProtocolProfileId = ''
    expect(validateAccountSaveForm({
      editingId: 'acc_t102',
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: []
    })).toBe('该账户的连接类型没有可用的协议档案，暂不支持表单编辑：请重建账户或联系管理员')
  })

  it('创建态文案不回归：仍为选择引导原文案', () => {
    const form = editingFormBase()
    form.providerCode = ''
    form.providerProtocolProfileId = ''
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: []
    })).toBe('请先选择供应商')
  })
})

describe('火山方舟音频域凭据（2026-10-17 TTS 迁移批单值定案）', () => {
  function volcengineAudioForm(): AccountFormModel {
    const form = defaultAccountForm('volcengine', 'api_key', providers)
    form.name = '火山音频单值账户'
    form.groupId = 'group-volc-audio'
    form.apiKey = 'ark-api-key'
    form.apiKeys = ['ark-api-key']
    form.baseUrl = 'https://ark.cn-beijing.volces.com/api/v3'
    form.capabilityDomain = 'audio'
    form.supportedModels = supportedModels('seed-audio-1.0')
    form.speechAppId = ''
    form.speechToken = 'speech-token-1'
    return form
  }

  function validate(form: AccountFormModel): string | undefined {
    return validateAccountSaveForm({
      form,
      hasAuthSession: false,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers
    })
  }

  it('仅 speech_token 可通过校验，speech_appid 不再是必填', () => {
    expect(validate(volcengineAudioForm())).toBeUndefined()
  })

  it('缺少 speech_token 时只要求 Access Token', () => {
    const form = volcengineAudioForm()
    form.speechToken = ''
    expect(validate(form)).toBe('火山方舟音频账户必须填写语音应用 Access Token')
  })

  it('提交凭据只带 speech_token，不生成退役的 speech_appid', () => {
    const payload = buildAccountSavePayload({
      accounts: [],
      form: volcengineAudioForm(),
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.credentials.speech_token).toBe('speech-token-1')
    expect(payload.credentials).not.toHaveProperty('speech_appid')
  })
})
