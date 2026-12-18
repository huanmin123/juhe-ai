import { describe, expect, it } from 'vitest'

import type {
  AccountFamilySharedConfig,
  AccountFamilySharedConfigPatch
} from '@/types/domain'
import { proxyPoolLabelForId } from '@/shared/proxyLabelCache'
import {
  ACCOUNT_FAMILY_FALLBACK_CONFIRMATION,
  accountFamilyConnectionChangedFields,
  accountFamilySaveConfirmations,
  accountFamilySharedConfigChangedFields,
  accountFamilySharedConfigEquals,
  applyAccountFamilySharedConfig,
  buildAccountFamilySharedConfig
} from './accountFamilySharedConfig'
import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'

function sharedConfig(overrides: Partial<AccountFamilySharedConfig> = {}): AccountFamilySharedConfig {
  return {
    providerCode: 'gpt',
    protocolFamily: 'openai',
    protocols: ['chat_completions', 'responses'],
    testProtocol: 'chat_completions',
    supportedModels: [
      { model: 'gpt-4o', matchMode: 'exact' },
      { model: 'gpt-4o-mini', matchMode: 'exact' }
    ],
    healthCheckModel: 'gpt-4o-mini',
    proxyPoolId: null,
    tags: ['生产'],
    availabilitySchedule: null,
    temporaryUnavailableContinuousProbeEnabled: true,
    backgroundProbeEnabled: true,
    modelMappings: [],
    errorPolicyRules: [
      {
        enabled: true,
        name: '限流后冷却',
        priority: 1,
        status_codes: [429],
        action: 'rate_limited',
        reset_strategy: 'duration',
        duration_hours: 1
      }
    ],
    responseInspectionRules: [],
    ...overrides
  }
}

function editedForm(shared: AccountFamilySharedConfig): AccountFormModel {
  const form = defaultAccountForm('', '', [], '', 'chat')
  applyAccountFamilySharedConfig(form, shared)
  return form
}

function build(
  form: AccountFormModel,
  shared: AccountFamilySharedConfig,
  providerProfile?: { protocolCode?: string; protocolVersion?: string }
) {
  const rules = applyAccountFamilySharedConfig(defaultAccountForm('', '', [], '', 'chat'), shared)
  return buildAccountFamilySharedConfig(form, rules, { providerProfile })
}

describe('父层共享配置：详情 → 表单 → PATCH', () => {
  it('回填后原样构造等于详情里的共享配置', () => {
    const shared = sharedConfig()
    const built = build(editedForm(shared), shared)
    if ('error' in built) throw new Error(built.error)
    expect(accountFamilySharedConfigEquals(shared, built.value)).toBe(true)
  })

  it('模型别名与上游请求覆盖随共享配置回填并整包提交', () => {
    const shared = sharedConfig({
      modelMappings: [{
        sourceModel: 'gpt-4o-alias',
        sourceMatchMode: 'exact',
        sourceEndpointFamily: 'chat_completions',
        targetSupportedModel: 'gpt-4o',
        targetEndpointFamily: 'chat_completions',
        enabled: true
      }],
      serviceTierOverride: 'priority',
      reasoningEffortOverride: 'high'
    })
    const form = editedForm(shared)
    expect(form.modelMappings).toEqual(shared.modelMappings)
    expect(form.serviceTierOverride).toBe('priority')
    expect(form.reasoningEffortOverride).toBe('high')
    const built = build(form, shared, { protocolCode: 'openai', protocolVersion: 'v1' })
    if ('error' in built) throw new Error(built.error)
    expect(built.value.modelMappings).toEqual(shared.modelMappings)
    expect(built.value.serviceTierOverride).toBe('priority')
    expect(built.value.reasoningEffortOverride).toBe('high')
  })

  it('回填只写共享字段，不碰凭据与子账户专属字段', () => {
    const form = editedForm(sharedConfig())
    expect(form.protocols).toEqual(['chat_completions', 'responses'])
    expect(form.testProtocol).toBe('chat_completions')
    expect(form.healthCheckModel).toBe('gpt-4o-mini')
    expect(form.tags).toEqual(['生产'])
    expect(form.backgroundProbeEnabled).toBe(true)
    expect(form.apiKey).toBe('')
    expect(form.priority).toBe(defaultAccountForm().priority)
    expect(form.concurrencyLimit).toBe(defaultAccountForm().concurrencyLimit)
  })

  it('校验文案与账户保存同名字段一致', () => {
    const shared = sharedConfig()
    const cases: Array<(form: AccountFormModel) => void> = [
      (form) => { form.protocols = [] },
      (form) => { form.testProtocol = 'messages' },
      (form) => { form.supportedModels = [{ model: 'gpt-4*', matchMode: 'prefix' }] },
      (form) => { form.healthCheckModel = 'gpt-4o-mini' ; form.supportedModels = [{ model: 'gpt-4o', matchMode: 'exact' }] },
      (form) => { form.tags = ['a'.repeat(41)] }
    ]
    const expected = [
      '请选择至少一个支持协议',
      '检查协议必须属于支持协议',
      '账户支持模型必须至少包含一个精确（exact）模型作为检查模型锚点，纯通配集合不允许保存',
      '检查模型必须从账户精确支持模型中选择',
      '账户标签不能超过 40 个字符'
    ]
    cases.forEach((mutate, index) => {
      const form = editedForm(shared)
      mutate(form)
      const built = build(form, shared)
      expect(built, `case ${index}`).toEqual({ error: expected[index] })
    })
  })

  it('规则对象键序不同不算变化；模型或代理变化才算变化', () => {
    const before = sharedConfig()
    const reordered: AccountFamilySharedConfigPatch = {
      ...before,
      errorPolicyRules: [
        {
          action: 'rate_limited',
          daily_reset_hour: undefined,
          description: undefined,
          duration_hours: 1,
          enabled: true,
          error_codes: undefined,
          error_types: undefined,
          keywords: undefined,
          name: '限流后冷却',
          priority: 1,
          reset_strategy: 'duration',
          status_codes: [429]
        }
      ],
      backgroundProbeEnabled: undefined
    }
    expect(accountFamilySharedConfigEquals(before, reordered)).toBe(true)
    expect(accountFamilySharedConfigEquals(before, { ...before, healthCheckModel: 'gpt-4o' })).toBe(false)
    expect(accountFamilySharedConfigEquals(before, { ...before, proxyPoolId: 'pool_a' })).toBe(false)
    expect(accountFamilySharedConfigEquals(before, {
      ...before,
      modelMappings: [{
        sourceModel: 'gpt-4o-alias',
        sourceMatchMode: 'exact',
        sourceEndpointFamily: 'chat_completions',
        targetSupportedModel: 'gpt-4o',
        targetEndpointFamily: 'chat_completions',
        enabled: true
      }]
    })).toBe(false)
    expect(accountFamilySharedConfigEquals(before, { ...before, serviceTierOverride: 'priority' })).toBe(false)
    // 批量编辑逐字段差异与整包比较同口径：键序/可选键缺省不算变化。
    expect(accountFamilySharedConfigChangedFields(before, reordered)).toEqual([])
    expect(accountFamilySharedConfigChangedFields(before, { ...before, healthCheckModel: 'gpt-4o' }))
      .toEqual(['healthCheckModel'])
    expect(accountFamilySharedConfigChangedFields(before, {
      ...before,
      errorPolicyRules: [{ ...before.errorPolicyRules[0], duration_hours: 2 }]
    })).toEqual(['errorPolicyRules'])
  })
})

describe('父层共享配置：连接类字段变化', () => {
  const base = { baseUrl: 'https://api.openai.com/v1', ...sharedConfig() }

  it('Base URL、协议、代理变化分别报出变更字段', () => {
    expect(accountFamilyConnectionChangedFields(
      base,
      { ...base, baseUrl: 'https://relay.example.com/v1' }
    )).toEqual(['Base URL'])
    expect(accountFamilyConnectionChangedFields(
      base,
      { ...base, protocols: ['chat_completions'] }
    )).toEqual(['支持协议'])
    expect(accountFamilyConnectionChangedFields(
      { ...base, testProtocol: 'chat_completions' },
      { ...base, protocols: ['chat_completions', 'responses'], testProtocol: 'responses' }
    )).toEqual(['检查协议'])
    expect(accountFamilyConnectionChangedFields(base, { ...base, proxyPoolId: 'pool_a' })).toEqual(['代理'])
    expect(accountFamilyConnectionChangedFields(
      { ...base, proxyPoolId: 'pool_a' },
      { ...base, proxyPoolId: 'pool_b' }
    )).toEqual(['代理'])
    expect(accountFamilyConnectionChangedFields(
      { ...base, proxyPoolId: 'pool_a' },
      { ...base, proxyPoolId: null }
    )).toEqual(['代理'])
  })

  it('支持模型、检查模型、标签、时间计划变化不属于连接类', () => {
    const nonConnectionChange = {
      ...base,
      healthCheckModel: 'gpt-4o',
      tags: ['备用'],
      temporaryUnavailableContinuousProbeEnabled: false
    }
    expect(accountFamilyConnectionChangedFields(base, nonConnectionChange)).toEqual([])
    expect(accountFamilyConnectionChangedFields(base, { ...base, baseUrl: '  https://api.openai.com/v1  ' })).toEqual([])
  })
})

describe('父编辑保存前的条件确认', () => {
  const current = {
    baseUrl: 'https://api.openai.com/v1',
    shared: sharedConfig(),
    fallbackEnabled: false,
    memberCount: 3
  }
  const pendingTestConfirmation = {
    title: '保存后整族可能进入待检查，期间不可调度',
    content: '本次变更：Base URL。将同步到 3 个子账户；检查通过前整族不可调度。'
  }
  const fallbackConfirmation = {
    title: ACCOUNT_FAMILY_FALLBACK_CONFIRMATION.title,
    content: ACCOUNT_FAMILY_FALLBACK_CONFIRMATION.content
  }

  it('没有连接类变化、也没改为降级备用时不确认；不带 shared 表示共享配置保持', () => {
    expect(accountFamilySaveConfirmations(current, { expectedConfigRevision: 1, name: '新父名' })).toEqual([])
    // 标签、模型等非连接类变化只触发复检，不进待检查。
    expect(accountFamilySaveConfirmations(current, {
      expectedConfigRevision: 1,
      shared: { ...sharedConfig(), tags: ['核心'], healthCheckModel: 'gpt-4o' }
    })).toEqual([])
  })

  it('连接类字段变化且后台探测开启：提示整族待检查并列出变更字段', () => {
    expect(accountFamilySaveConfirmations(current, {
      expectedConfigRevision: 1,
      baseUrl: 'https://relay.example.com/v1'
    })).toEqual([pendingTestConfirmation])
    expect(accountFamilySaveConfirmations(current, {
      expectedConfigRevision: 1,
      shared: { ...sharedConfig(), proxyPoolId: 'pool_a', testProtocol: 'responses' }
    })).toEqual([{
      ...pendingTestConfirmation,
      content: '本次变更：检查协议、代理。将同步到 3 个子账户；检查通过前整族不可调度。'
    }])
  })

  it('同一次保存里关闭后台探测时不提示待检查；改为降级备用时提示主池语义', () => {
    expect(accountFamilySaveConfirmations(current, {
      expectedConfigRevision: 1,
      baseUrl: 'https://relay.example.com/v1',
      shared: { ...sharedConfig(), backgroundProbeEnabled: false },
      fallbackEnabled: true
    })).toEqual([fallbackConfirmation])
    // 已是降级备用再保存不重复确认。
    expect(accountFamilySaveConfirmations({ ...current, fallbackEnabled: true }, {
      expectedConfigRevision: 1,
      fallbackEnabled: true
    })).toEqual([])
  })

  it('两种情况同时出现时合并为两条；没有子账户时没有整族后果，不确认', () => {
    const payload = { expectedConfigRevision: 1, baseUrl: 'https://relay.example.com/v1', fallbackEnabled: true }
    expect(accountFamilySaveConfirmations(current, payload)).toEqual([pendingTestConfirmation, fallbackConfirmation])
    expect(accountFamilySaveConfirmations({ ...current, memberCount: 0 }, payload)).toEqual([])
  })
})

describe('父层共享配置：非对话域（image）', () => {
  // 五域父编辑（设计 §7.1/§7.2）：canonical shared 的 protocols/testProtocol
  // 保持为空（协议由父表 capabilityDomain+connection_preset_code 唯一决定），
  // 其余共享字段照常回填、校验与提交。
  function mediaSharedConfig(overrides: Partial<AccountFamilySharedConfig> = {}): AccountFamilySharedConfig {
    return {
      providerCode: 'gpt',
      protocolFamily: 'openai',
      connectionPresetCode: 'gpt_images_v1',
      capabilityDomain: 'image',
      protocols: [],
      testProtocol: '',
      supportedModels: [{ model: 'gpt-4o-mini', matchMode: 'exact' }],
      healthCheckModel: 'gpt-4o-mini',
      proxyPoolId: null,
      tags: ['媒体标签'],
      availabilitySchedule: null,
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      modelMappings: [],
      errorPolicyRules: [],
      responseInspectionRules: [],
      ...overrides
    }
  }

  it('apply 回填：能力域写入表单、空协议落空 mode 集、协议面=域名', () => {
    const form = defaultAccountForm('', '', [], '', 'chat')
    const rules = applyAccountFamilySharedConfig(form, mediaSharedConfig())
    expect(form.capabilityDomain).toBe('image')
    expect(form.protocols).toEqual([])
    expect(form.testProtocol).toBe('')
    expect(form.protocolFace).toBe('image')
    expect(form.supportedEndpointModes).toEqual([])
    expect(form.supportedModels).toEqual([{ model: 'gpt-4o-mini', matchMode: 'exact' }])
    expect(form.healthCheckModel).toBe('gpt-4o-mini')
    expect(form.tags).toEqual(['媒体标签'])
    expect(rules.errorPolicyRules).toEqual([])
  })

  it('build 成功：protocols/testProtocol 恒为空，其余字段照常提交且等于详情', () => {
    const shared = mediaSharedConfig()
    const form = defaultAccountForm('', '', [], '', 'image')
    applyAccountFamilySharedConfig(form, shared)
    const rules = applyAccountFamilySharedConfig(defaultAccountForm('', '', [], '', 'image'), shared)
    const built = buildAccountFamilySharedConfig(form, rules)
    if ('error' in built) throw new Error(built.error)
    expect(built.value.protocols).toEqual([])
    expect(built.value.testProtocol).toBe('')
    expect(built.value.healthCheckModel).toBe('gpt-4o-mini')
    expect(built.value.tags).toEqual(['媒体标签'])
    expect(accountFamilySharedConfigEquals(shared, built.value)).toBe(true)
  })

  it('媒体域隐藏的持续探活与上游请求覆盖保存时原样保留', () => {
    // 媒体域不在 UI 展示这两项，但 shared 整包覆盖不能把它们清空。
    const shared = mediaSharedConfig({
      temporaryUnavailableContinuousProbeEnabled: false,
      serviceTierOverride: 'priority',
      reasoningEffortOverride: 'high'
    })
    const form = defaultAccountForm('', '', [], '', 'image')
    applyAccountFamilySharedConfig(form, shared)
    const rules = applyAccountFamilySharedConfig(defaultAccountForm('', '', [], '', 'image'), shared)
    const built = buildAccountFamilySharedConfig(form, rules)
    if ('error' in built) throw new Error(built.error)
    expect(built.value.temporaryUnavailableContinuousProbeEnabled).toBe(false)
    expect(built.value.serviceTierOverride).toBe('priority')
    expect(built.value.reasoningEffortOverride).toBe('high')
    expect(accountFamilySharedConfigEquals(shared, built.value)).toBe(true)
  })

  it('wire 省略空集合/空串/缺省探测开关时回填不抛，build 与比较按缺省值处理', () => {
    // 后端 FamilySharedConfig 全字段 omitempty：五域 canonical 不落协议键，
    // 空 tags/规则/别名也会缺席；读取侧必须先补缺省再迭代与比较。
    const wire = {
      providerCode: 'gpt',
      protocolFamily: 'openai',
      connectionPresetCode: 'gpt_images_v1',
      capabilityDomain: 'image',
      supportedModels: [{ model: 'gpt-4o-mini', matchMode: 'exact' }],
      healthCheckModel: 'gpt-4o-mini'
    } as unknown as AccountFamilySharedConfig
    const form = defaultAccountForm('', '', [], '', 'chat')
    const rules = applyAccountFamilySharedConfig(form, wire)
    expect(form.capabilityDomain).toBe('image')
    expect(form.protocols).toEqual([])
    expect(form.testProtocol).toBe('')
    expect(form.tags).toEqual([])
    expect(form.temporaryUnavailableContinuousProbeEnabled).toBe(true)
    expect(rules.errorPolicyRules).toEqual([])
    expect(rules.responseInspectionRules).toEqual([])
    const built = buildAccountFamilySharedConfig(form, rules)
    if ('error' in built) throw new Error(built.error)
    expect(accountFamilySharedConfigEquals(wire, built.value)).toBe(true)
    expect(accountFamilySharedConfigChangedFields(wire, built.value)).toEqual([])
    expect(accountFamilySaveConfirmations({
      baseUrl: 'https://api.openai.com/v1',
      shared: wire,
      fallbackEnabled: false,
      memberCount: 2
    }, {
      expectedConfigRevision: 1,
      baseUrl: 'https://api.openai.com/v1'
    })).toEqual([])
  })

  it('规则键出现但不是数组时保留原始错误，不静默当成空规则', () => {
    const shared = mediaSharedConfig({
      errorPolicyRules: { bad: true } as unknown as AccountFamilySharedConfig['errorPolicyRules']
    })
    expect(() => applyAccountFamilySharedConfig(
      defaultAccountForm('', '', [], '', 'image'),
      shared
    )).toThrow('账户错误处理规则必须是数组')
  })

  it('chat wire 省略 tags/规则键时仍回填别名与请求覆盖，不会整包清空', () => {
    const wire = {
      providerCode: 'gpt',
      protocolFamily: 'openai',
      protocols: ['chat_completions'],
      testProtocol: 'chat_completions',
      supportedModels: [{ model: 'gpt-4o', matchMode: 'exact' }],
      healthCheckModel: 'gpt-4o',
      modelMappings: [{
        sourceModel: 'gpt-4o-alias',
        sourceMatchMode: 'exact',
        sourceEndpointFamily: 'chat_completions',
        targetSupportedModel: 'gpt-4o',
        targetEndpointFamily: 'chat_completions',
        enabled: true
      }],
      serviceTierOverride: 'priority',
      reasoningEffortOverride: 'high'
    } as unknown as AccountFamilySharedConfig
    const form = defaultAccountForm('', '', [], '', 'chat')
    const rules = applyAccountFamilySharedConfig(form, wire)
    expect(form.tags).toEqual([])
    expect(form.modelMappings).toHaveLength(1)
    expect(form.serviceTierOverride).toBe('priority')
    expect(form.reasoningEffortOverride).toBe('high')
    expect(rules.errorPolicyRules).toEqual([])
    expect(rules.responseInspectionRules).toEqual([])
  })

  it('检查模型缺失或不在精确支持项时仍报错；标签校验不随域放宽', () => {
    const shared = mediaSharedConfig()
    const rules = applyAccountFamilySharedConfig(defaultAccountForm('', '', [], '', 'image'), shared)
    const mutatedForm = (mutate: (form: AccountFormModel) => void): AccountFormModel => {
      const form = defaultAccountForm('', '', [], '', 'image')
      applyAccountFamilySharedConfig(form, shared)
      mutate(form)
      return form
    }
    expect(buildAccountFamilySharedConfig(
      mutatedForm((form) => { form.healthCheckModel = '' }), rules
    )).toEqual({ error: '请选择检查模型' })
    expect(buildAccountFamilySharedConfig(
      mutatedForm((form) => { form.healthCheckModel = 'gpt-4o' }), rules
    )).toEqual({ error: '检查模型必须从账户精确支持模型中选择' })
    expect(buildAccountFamilySharedConfig(
      mutatedForm((form) => { form.tags = ['a'.repeat(41)] }), rules
    )).toEqual({ error: '账户标签不能超过 40 个字符' })
  })

  it('回填共享配置时按池名写入池标签缓存，仅透传 proxyPoolId 与池名', () => {
    const shared = sharedConfig({
      proxyPoolId: 'pool-family-cache',
      proxyPoolName: '族共享池'
    })
    const form = editedForm(shared)
    expect(form.proxyPoolId).toBe('pool-family-cache')
    expect(proxyPoolLabelForId('pool-family-cache')).toBe('族共享池')

    const rules = applyAccountFamilySharedConfig(defaultAccountForm('', '', [], '', 'chat'), shared)
    const built = buildAccountFamilySharedConfig(form, rules)
    if ('error' in built) throw new Error(built.error)
    expect(built.value.proxyPoolId).toBe('pool-family-cache')
    expect(Object.keys(built.value)).not.toContain('proxyPoolName')
    expect(Object.keys(built.value)).not.toContain(['proxy', 'Profile', 'Id'].join(''))
  })
})
