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



describe('backgroundProbeEnabled 手动模式（AI账户后台自动探测总开关设计 §2/§4）', () => {
  function manualModeForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'openai', providers)
    form.name = '手动模式单测账户'
    form.groupId = 'group-manual-probe'
    form.apiKey = 'sk-manual-probe'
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

describe('v3 单协议载荷（protocolFamily + baseUrl，无 connections / 端点形态）', () => {
  function apiKeyForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'openai', providers)
    form.name = '单协议载荷单测账户'
    form.groupId = 'group-single-protocol'
    form.apiKey = 'sk-single-protocol'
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

  it('创建 payload 携带 protocolFamily 与顶层 baseUrl，不携带 type/connections/健康检查形态', () => {
    const payload = payloadFor(apiKeyForm())
    expect(payload.protocolFamily).toBe('openai')
    expect(payload.baseUrl).toBe('https://old.example.com/v1')
    expect(payload).not.toHaveProperty('type')
    expect(payload).not.toHaveProperty('connections')
    expect(payload).not.toHaveProperty('healthCheckConnectionPresetCode')
    expect(payload).not.toHaveProperty('healthCheckEndpointMode')
  })

  it('编辑 payload 保留新 baseUrl（网关拨号事实源随之更新）', () => {
    const form = apiKeyForm()
    form.baseUrl = 'https://new.example.com/v1'
    expect(buildAccountUpdatePayload(payloadFor(form)).baseUrl).toBe('https://new.example.com/v1')
    expect(buildAccountUpdatePayload(payloadFor(form))).not.toHaveProperty('connections')
  })

  it('高级编辑 Base URL 变化时 delta 只携带顶层 baseUrl', () => {
    const baseline = payloadFor(apiKeyForm())
    const currentForm = apiKeyForm()
    currentForm.baseUrl = 'https://new.example.com/v1'
    const current = payloadFor(currentForm)

    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 12)

    expect(delta?.expectedConfigRevision).toBe(12)
    expect(delta?.baseUrl).toBe('https://new.example.com/v1')
    expect(delta).not.toHaveProperty('connections')
    expect(delta).not.toHaveProperty('credentialsPatch')
  })

  it('高级编辑 Base URL 未变时 delta 不含 baseUrl（只提交变化字段）', () => {
    const baseline = payloadFor(apiKeyForm())
    const currentForm = apiKeyForm()
    currentForm.priority += 3
    const current = payloadFor(currentForm)

    const delta = buildAccountAdvancedUpdatePatch(current, baseline, 12)

    expect(delta).toEqual({ priority: currentForm.priority, expectedConfigRevision: 12 })
  })

  it('基础编辑 Base URL 变化时 delta 携带顶层 baseUrl；未变时不含', () => {
    const form = apiKeyForm()
    const baseline = buildAccountBasicEditSnapshot(form, { api_key: 'sk-single-protocol' })
    const changed = apiKeyForm()
    changed.baseUrl = 'https://basic-new.example.com/v1'
    const changedSnapshot = buildAccountBasicEditSnapshot(changed, { api_key: 'sk-single-protocol' })

    const changedDelta = buildAccountBasicUpdatePatch(changedSnapshot, baseline, 5)
    expect(changedDelta?.baseUrl).toBe('https://basic-new.example.com/v1')
    expect(changedDelta).not.toHaveProperty('connections')

    const unchanged = apiKeyForm()
    unchanged.priority += 1
    const unchangedDelta = buildAccountBasicUpdatePatch(
      buildAccountBasicEditSnapshot(unchanged, { api_key: 'sk-single-protocol' }),
      baseline,
      5
    )
    expect(unchangedDelta).not.toHaveProperty('baseUrl')
  })
})

// 2026-12-02 账户去供应商化多协议：chat 域创建载荷携带支持协议集合
// （protocols）与测试协议（testProtocol），旧单协议 protocolFace 键不再由
// 管理面提交；空集合与「测试协议 ∈ 支持协议」由保存校验拦截。
describe('账户协议创建载荷（protocols / testProtocol）', () => {
  function protocolSelectionForm(
    providerCode: string,
    presetCode: string,
    protocols: string[],
    testProtocol: string
  ): AccountFormModel {
    const form = defaultAccountForm(providerCode, '', providers, presetCode)
    form.name = '协议集合载荷单测账户'
    form.groupId = 'group-protocol-selection'
    form.apiKey = 'sk-protocol-selection'
    form.baseUrl = 'https://api.example.com/v1'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    form.protocols = protocols
    form.testProtocol = testProtocol
    form.protocolFace = testProtocol
    return form
  }

  function protocolSelectionPayload(
    providerCode: string,
    presetCode: string,
    protocols: string[],
    testProtocol: string
  ) {
    return buildAccountSavePayload({
      accounts: [],
      form: protocolSelectionForm(providerCode, presetCode, protocols, testProtocol),
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers
    })
  }

  it('默认档案首面：gpt 默认表单携带 [chat_completions] 与测试协议 chat_completions', () => {
    const form = defaultAccountForm('gpt', '', providers, 'gpt_openai_v1')
    expect(form.protocols).toEqual(['chat_completions'])
    expect(form.testProtocol).toBe('chat_completions')
    const payload = protocolSelectionPayload('gpt', 'gpt_openai_v1', form.protocols, form.testProtocol)
    expect(payload.protocols).toEqual(['chat_completions'])
    expect(payload.testProtocol).toBe('chat_completions')
    expect(payload).not.toHaveProperty('protocolFace')
  })

  it('多协议集合去重后原样提交，测试协议独立于集合顺序', () => {
    const payload = protocolSelectionPayload(
      'gpt', 'gpt_openai_v1', ['responses', 'chat_completions', 'responses'], 'responses'
    )
    expect(payload.protocols).toEqual(['responses', 'chat_completions'])
    expect(payload.testProtocol).toBe('responses')
  })

  it('chat 域表单支持协议为空时保存校验拦截', () => {
    const form = protocolSelectionForm('gpt', 'gpt_openai_v1', [], '')
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: true,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers
    })).toBe('请选择至少一个支持协议')
  })

  it('检查协议不属于支持协议时保存校验拦截', () => {
    const form = protocolSelectionForm('gpt', 'gpt_openai_v1', ['chat_completions'], 'responses')
    expect(validateAccountSaveForm({
      form,
      hasAuthSession: true,
      errorPolicyRules: [],
      responseInspectionRules: [],
      providers
    })).toBe('检查协议必须属于支持协议')
  })

  it('非 chat 域不提交 protocols / testProtocol', () => {
    const form = defaultAccountForm('minimax', 'media', providers, 'minimax_media')
    form.capabilityDomain = 'video'
    form.name = '视频域协议载荷单测账户'
    form.groupId = 'group-protocol-selection'
    form.apiKey = 'sk-protocol-selection'
    form.supportedModels = supportedModels('MiniMax-Hailuo-2.3')
    form.protocols = ['video']
    form.testProtocol = 'video'
    const payload = buildAccountSavePayload({
      accounts: [], form, errorPolicyRules: [], responseInspectionRules: [], providers
    })
    expect(payload).not.toHaveProperty('protocols')
    expect(payload).not.toHaveProperty('testProtocol')
    expect(payload).not.toHaveProperty('protocolFace')
  })

  it('五域厂商原生协议：载荷发 providerCode / protocolFamily / baseUrl / capabilityDomain', () => {
    const form = defaultAccountForm('volcengine', 'openai', providers, 'volcengine_ark')
    form.capabilityDomain = 'video'
    form.name = '火山方舟视频账户'
    form.groupId = 'group-native-domain'
    form.apiKey = 'sk-native-domain'
    form.baseUrl = 'https://ark.cn-beijing.volces.com/api/v3'
    form.supportedModels = supportedModels('doubao-seedance-2-0-260128')
    const payload = buildAccountSavePayload({
      accounts: [], form, errorPolicyRules: [], responseInspectionRules: [], providers
    })
    expect(payload.providerCode).toBe('volcengine')
    expect(payload.protocolFamily).toBe('openai')
    expect(payload.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
    expect(payload.capabilityDomain).toBe('video')
    expect(payload).not.toHaveProperty('protocols')
    expect(payload).not.toHaveProperty('testProtocol')
    expect(payload).not.toHaveProperty('protocolFace')
  })

  it('编辑 payload 携带协议键，PATCH delta 仅在协议实际变化时携带', () => {
    const baselineForm = protocolSelectionForm('gpt', 'gpt_openai_v1', ['chat_completions'], 'chat_completions')
    const unchangedForm = protocolSelectionForm('gpt', 'gpt_openai_v1', ['chat_completions'], 'chat_completions')
    unchangedForm.priority += 1
    const changedForm = protocolSelectionForm('gpt', 'gpt_openai_v1', ['chat_completions', 'responses'], 'responses')
    const baseline = buildAccountSavePayload({
      accounts: [], form: baselineForm, errorPolicyRules: [], responseInspectionRules: [], providers
    })
    const unchanged = buildAccountSavePayload({
      accounts: [], form: unchangedForm, errorPolicyRules: [], responseInspectionRules: [], providers
    })
    const changed = buildAccountSavePayload({
      accounts: [], form: changedForm, errorPolicyRules: [], responseInspectionRules: [], providers
    })
    expect(buildAccountUpdatePayload(changed)).toMatchObject({
      protocols: ['chat_completions', 'responses'],
      testProtocol: 'responses'
    })
    const unchangedDelta = buildAccountAdvancedUpdatePatch(unchanged, baseline, 9)
    expect(unchangedDelta?.priority).toBe(unchangedForm.priority)
    expect(unchangedDelta).not.toHaveProperty('protocols')
    expect(unchangedDelta).not.toHaveProperty('testProtocol')
    const changedDelta = buildAccountAdvancedUpdatePatch(changed, baseline, 9)
    expect(changedDelta?.protocols).toEqual(['chat_completions', 'responses'])
    expect(changedDelta?.testProtocol).toBe('responses')
  })
})

// 2026-11-21 五域退役（AI账户上游接口能力设计 §3）：非对话域 payload 不携带
// 凭据 supported_endpoint_modes；端点形态由服务端按域派生。
describe('validateAccountSaveForm / buildAccountSavePayload 五域退役', () => {
  function fiveDomainForm(): AccountFormModel {
    const form = defaultAccountForm('gpt', 'openai', providers)
    form.capabilityDomain = 'video'
    form.name = '五域退役单测账户'
    form.groupId = 'group-five-domain'
    form.apiKey = 'sk-five-domain'
    form.baseUrl = 'https://api.openai.com/v1'
    form.supportedModels = supportedModels('doubao-seedance')
    form.healthCheckModel = 'doubao-seedance'
    // 表单残留声明集（理论上装载链已清空）：payload 必须剥离。
    form.supportedEndpointModes = ['chat_json', 'chat_sse']
    return form
  }

  it('创建 payload：凭据不携带声明集键，且无 connections', () => {
    const payload = buildAccountSavePayload({
      accounts: [],
      form: fiveDomainForm(),
      errorPolicyRules: [],
      responseInspectionRules: []
    })
    expect(payload.capabilityDomain).toBe('video')
    expect(payload.credentials).not.toHaveProperty('supported_endpoint_modes')
    expect(payload).not.toHaveProperty('connections')
  })

  it('编辑差量：Base URL 变化时只更新顶层 baseUrl，凭据差量不含声明集', () => {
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
    expect(delta?.baseUrl).toBe('https://changed.example.com/v1')
    expect(delta).not.toHaveProperty('connections')
    expect(delta?.credentialsPatch?.base_url).toBeUndefined()
    expect(delta?.credentialsPatch?.supported_endpoint_modes).toBeUndefined()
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
    return defaultAccountForm('gpt', 'openai', providers)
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
    const form = defaultAccountForm('volcengine', 'media', providers)
    form.name = '火山音频单值账户'
    form.groupId = 'group-volc-audio'
    form.apiKey = 'ark-api-key'
    form.baseUrl = 'https://ark.cn-beijing.volces.com/api/v3'
    form.capabilityDomain = 'audio'
    form.supportedModels = supportedModels('seed-audio-1.0')
    form.healthCheckModel = 'seed-audio-1.0'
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

describe('代理池绑定池-only（代理池设计 D3/D5）', () => {
  const retiredDirectProxyKey = ['proxy', 'Profile', 'Id'].join('')

  function poolForm(poolId?: string): AccountFormModel {
    const form = defaultAccountForm('gpt', 'openai', providers)
    form.name = '池绑定单测账户'
    form.groupId = 'group-pool-only'
    form.apiKey = 'sk-pool-only'
    form.baseUrl = 'https://api.openai.com/v1'
    form.supportedModels = supportedModels('gpt-5.4-mini')
    form.healthCheckModel = 'gpt-5.4-mini'
    form.proxyPoolId = poolId
    return form
  }

  function createPayload(form: AccountFormModel, editingId?: string) {
    return buildAccountSavePayload({
      accounts: [],
      editingId,
      form,
      errorPolicyRules: [],
      responseInspectionRules: []
    })
  }

  it('创建：裸池 id 去空白后写入 proxyPoolId，载荷不含已退役直连字段', () => {
    const payload = createPayload(poolForm('  pool-create-1  '))
    expect(payload.proxyPoolId).toBe('pool-create-1')
    expect(Object.keys(payload)).not.toContain(retiredDirectProxyKey)
    expect(buildAccountUpdatePayload(payload).proxyPoolId).toBe('pool-create-1')
  })

  it('创建未选代理池：不携带 proxyPoolId 键（无绑定即直连）', () => {
    const payload = createPayload(poolForm(undefined))
    expect('proxyPoolId' in payload).toBe(false)
    expect(Object.keys(payload)).not.toContain(retiredDirectProxyKey)
  })

  it('编辑清空代理池：输出 null 表示改直连，不再提交已退役直连字段', () => {
    const payload = createPayload(poolForm('   '), 'acc-edit-pool-1')
    expect(payload.proxyPoolId).toBeNull()
    const update = buildAccountUpdatePayload(payload)
    expect(update.proxyPoolId).toBeNull()
    expect(Object.keys(update)).not.toContain(retiredDirectProxyKey)
  })

  it('编辑保留池绑定：差量更新载荷只透传裸 proxyPoolId', () => {
    const payload = createPayload(poolForm(' pool-keep-1 '))
    const update = buildAccountUpdatePayload(payload)
    expect(update.proxyPoolId).toBe('pool-keep-1')
    expect(Object.keys(update)).not.toContain(retiredDirectProxyKey)
  })
})
