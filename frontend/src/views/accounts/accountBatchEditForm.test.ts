import { describe, expect, it } from 'vitest'

import {
  buildAccountBatchEditRequest,
  createAccountBatchEditForm,
  type AccountBatchEditForm
} from './accountBatchEditForm'
import type { AccountBatchEditContextItem } from '@/types/domain'

const protocolCandidates = ['chat_completions', 'responses', 'messages', 'generate_content']

function accountFixture(extra: Partial<AccountBatchEditContextItem> = {}): AccountBatchEditContextItem {
  return {
    id: `account_${Math.random().toString(36).slice(2, 8)}`,
    configRevision: 3,
    driverCode: 'gpt',
    providerProtocolProfileId: 'gpt-openai-v1',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    supportedModels: [
      { model: 'gpt-5.5', matchMode: 'exact' },
      { model: 'gpt-5.4', matchMode: 'exact' }
    ],
    modelMappings: [],
    supportedEndpointModes: ['chat_json', 'chat_sse'],
    ...extra
  }
}

const defaultAccounts = [accountFixture(), accountFixture()]

function build(form: AccountBatchEditForm, accounts = defaultAccounts) {
  return buildAccountBatchEditRequest(accounts, form, {
    capabilityDomain: 'chat',
    protocolFaceCandidates: protocolCandidates
  })
}

describe('createAccountBatchEditForm 扩展字段缺省', () => {
  it('新字段缺省值与账户缺省口径一致且默认不勾选', () => {
    const form = createAccountBatchEditForm()
    expect(form.enabled.protocols).toBe(false)
    expect(form.enabled.testProtocol).toBe(false)
    expect(form.enabled.backgroundProbeEnabled).toBe(false)
    expect(form.enabled.temporaryUnavailableContinuousProbeEnabled).toBe(false)
    expect(form.enabled.lockConfig).toBe(false)
    expect(form.enabled.balanceQuery).toBe(false)
    expect(form.protocols).toEqual([])
    expect(form.testProtocol).toBe('')
    expect(form.backgroundProbeEnabled).toBe(true)
    expect(form.temporaryUnavailableContinuousProbeEnabled).toBe(true)
    expect(form.lockDeathTimeoutSeconds).toBe(300)
    expect(form.lockRetryIntervalSeconds).toBe(5)
    expect(form.balanceQueryEnabled).toBe(false)
    expect(form.balanceQueryAdapter).toBe('builtin')
    expect(form.balanceQueryIntervalMinutes).toBe(5)
    expect(form.errorHandlingRuleOverrides).toEqual([])
  })
})

describe('支持协议 / 检查协议批量覆盖', () => {
  it('协议集合归一去重后整组覆盖，检查协议必须属于本次支持协议', () => {
    const form = createAccountBatchEditForm()
    form.enabled.protocols = true
    form.protocols = [' Chat_Completions ', 'responses', 'responses']
    form.enabled.testProtocol = true
    form.testProtocol = 'Responses'
    const result = build(form)
    expect(result.payload?.updates.protocols).toEqual({
      enabled: true,
      value: ['chat_completions', 'responses']
    })
    expect(result.payload?.updates.testProtocol).toEqual({ enabled: true, value: 'responses' })
  })

  it('支持协议留空或越出声明面候选时拒绝保存', () => {
    const emptyForm = createAccountBatchEditForm()
    emptyForm.enabled.protocols = true
    expect(build(emptyForm).message).toBe('请选择至少一个支持协议')

    const outOfCandidateForm = createAccountBatchEditForm()
    outOfCandidateForm.enabled.protocols = true
    outOfCandidateForm.protocols = ['chat_completions', 'nonexistent_face']
    expect(build(outOfCandidateForm).message).toMatch(/支持协议必须来自当前供应商声明面/)

    const outsideForm = createAccountBatchEditForm()
    outsideForm.enabled.protocols = true
    outsideForm.protocols = ['chat_completions']
    outsideForm.enabled.testProtocol = true
    outsideForm.testProtocol = 'responses'
    expect(build(outsideForm).message).toBe('检查协议必须属于支持协议')
  })

  it('只改支持协议不改检查协议：现有协议面不在新集合内则整批拒绝，补勾后放行', () => {
    const staleAccounts = [
      accountFixture({ protocolFace: 'messages', protocols: ['messages'] }),
      accountFixture({ protocolFace: 'messages', protocols: ['messages'] })
    ]
    const form = createAccountBatchEditForm()
    form.enabled.protocols = true
    form.protocols = ['chat_completions']
    const rejected = buildAccountBatchEditRequest(staleAccounts, form, {
      capabilityDomain: 'chat',
      protocolFaceCandidates: protocolCandidates
    })
    expect(rejected.message).toBe('现有检查协议不属于新的支持协议：请同时勾选检查协议')

    form.enabled.testProtocol = true
    form.testProtocol = 'chat_completions'
    const accepted = buildAccountBatchEditRequest(staleAccounts, form, {
      capabilityDomain: 'chat',
      protocolFaceCandidates: protocolCandidates
    })
    expect(accepted.payload?.updates.protocols).toEqual({
      enabled: true,
      value: ['chat_completions']
    })
  })

  it('只改检查协议：必须落在各账户现有支持协议集合内且不提交 protocols', () => {
    const accounts = [
      accountFixture({ protocolFace: 'chat_completions', protocols: ['chat_completions', 'responses'] }),
      accountFixture({ protocolFace: 'chat_completions', protocols: ['chat_completions', 'responses'] })
    ]
    const form = createAccountBatchEditForm()
    form.enabled.testProtocol = true
    form.testProtocol = 'responses'
    const result = buildAccountBatchEditRequest(accounts, form, {
      capabilityDomain: 'chat',
      protocolFaceCandidates: protocolCandidates
    })
    expect(result.payload?.updates.protocols).toBeUndefined()
    expect(result.payload?.updates.testProtocol).toEqual({ enabled: true, value: 'responses' })

    form.testProtocol = 'messages'
    expect(buildAccountBatchEditRequest(accounts, form, {
      capabilityDomain: 'chat',
      protocolFaceCandidates: protocolCandidates
    }).message).toBe('检查协议必须属于支持协议')
  })

  it('非 chat 域拦截协议字段', () => {
    const form = createAccountBatchEditForm()
    form.enabled.protocols = true
    form.protocols = ['chat_completions']
    expect(buildAccountBatchEditRequest(defaultAccounts, form, {
      capabilityDomain: 'embedding',
      protocolFaceCandidates: protocolCandidates
    }).message).toBe('非对话域不支持协议编辑')
  })
})

describe('探活开关与手动模式冲突', () => {
  it('手动模式下开启持续恢复探活必须拒绝', () => {
    const form = createAccountBatchEditForm()
    form.enabled.backgroundProbeEnabled = true
    form.backgroundProbeEnabled = false
    form.enabled.temporaryUnavailableContinuousProbeEnabled = true
    form.temporaryUnavailableContinuousProbeEnabled = true
    expect(build(form).message).toBe('手动模式不适用持续恢复探活')
  })

  it('未覆盖探测开关时任一目标现状为手动，持续恢复探活必须拒绝', () => {
    const manualAccounts = [accountFixture({ backgroundProbeEnabled: false }), accountFixture({ backgroundProbeEnabled: true })]
    const form = createAccountBatchEditForm()
    form.enabled.temporaryUnavailableContinuousProbeEnabled = true
    form.temporaryUnavailableContinuousProbeEnabled = true
    expect(build(form, manualAccounts).message).toBe('手动模式不适用持续恢复探活')
  })

  it('两个探活键按布尔覆盖提交，未勾选不出现', () => {
    const form = createAccountBatchEditForm()
    form.enabled.backgroundProbeEnabled = true
    form.backgroundProbeEnabled = false
    form.enabled.temporaryUnavailableContinuousProbeEnabled = true
    form.temporaryUnavailableContinuousProbeEnabled = false
    const result = build(form)
    expect(result.payload?.updates.backgroundProbeEnabled).toEqual({ enabled: true, value: false })
    expect(result.payload?.updates.temporaryUnavailableContinuousProbeEnabled).toEqual({
      enabled: true,
      value: false
    })

    const untouched = createAccountBatchEditForm()
    untouched.enabled.notes = true
    const untouchedResult = build(untouched)
    expect(untouchedResult.payload?.updates.backgroundProbeEnabled).toBeUndefined()
    expect(untouchedResult.payload?.updates.temporaryUnavailableContinuousProbeEnabled).toBeUndefined()
  })
})

describe('账户锁死配置', () => {
  it('同一勾选下死期与重试间隔两键同时提交', () => {
    const form = createAccountBatchEditForm()
    form.enabled.lockConfig = true
    form.lockDeathTimeoutSeconds = 600
    form.lockRetryIntervalSeconds = 10
    const result = build(form)
    expect(result.payload?.updates.lockDeathTimeoutSeconds).toEqual({ enabled: true, value: 600 })
    expect(result.payload?.updates.lockRetryIntervalSeconds).toEqual({ enabled: true, value: 10 })
  })

  it('范围越界时复用单账户校验文案', () => {
    const timeoutForm = createAccountBatchEditForm()
    timeoutForm.enabled.lockConfig = true
    timeoutForm.lockDeathTimeoutSeconds = 10
    expect(build(timeoutForm).message).toBe('锁死死期必须是 30..3600 秒的整数')

    const intervalForm = createAccountBatchEditForm()
    intervalForm.enabled.lockConfig = true
    intervalForm.lockRetryIntervalSeconds = 1
    expect(build(intervalForm).message).toBe('锁死重试间隔必须是 5..30 秒的整数')
  })

  it('目标现状为手动模式时拒绝锁死配置，覆盖开启后台探测后放行', () => {
    const manualAccounts = [accountFixture({ backgroundProbeEnabled: false }), accountFixture({ backgroundProbeEnabled: true })]
    const form = createAccountBatchEditForm()
    form.enabled.lockConfig = true
    expect(build(form, manualAccounts).message).toBe('手动模式不适用账户锁死配置')

    form.enabled.backgroundProbeEnabled = true
    form.backgroundProbeEnabled = true
    expect(build(form, manualAccounts).payload?.updates.lockDeathTimeoutSeconds).toEqual({ enabled: true, value: 300 })
  })
})

describe('上游余额查询', () => {
  it('启用时提交 enabled 与复用单账户形状的 config', () => {
    const form = createAccountBatchEditForm()
    form.enabled.balanceQuery = true
    form.balanceQueryEnabled = true
    form.balanceQueryIntervalMinutes = 5
    const result = build(form)
    expect(result.payload?.updates.balanceQueryEnabled).toEqual({ enabled: true, value: true })
    expect(result.payload?.updates.balanceQueryConfig).toEqual({
      enabled: true,
      value: { adapter: 'builtin', intervalMinutes: 5 }
    })
  })

  it('关闭时只提交 enabled=false，不提交 config', () => {
    const form = createAccountBatchEditForm()
    form.enabled.balanceQuery = true
    form.balanceQueryEnabled = false
    const result = build(form)
    expect(result.payload?.updates.balanceQueryEnabled).toEqual({ enabled: true, value: false })
    expect(result.payload?.updates.balanceQueryConfig).toBeUndefined()
  })

  it('刷新周期越界时复用单账户校验文案', () => {
    const form = createAccountBatchEditForm()
    form.enabled.balanceQuery = true
    form.balanceQueryEnabled = true
    form.balanceQueryIntervalMinutes = 0
    expect(build(form).message).toBe('余额刷新周期必须是 1 到 10 分钟的整数')
  })
})

describe('错误处理规则覆盖', () => {
  it('errorHandlingRules 勾选时覆盖数组原样随同提交', () => {
    const form = createAccountBatchEditForm()
    form.enabled.errorHandlingRules = true
    form.errorHandlingRules = []
    form.errorHandlingRuleOverrides = [
      { system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }
    ]
    const result = build(form)
    expect(result.payload?.updates.errorHandlingRuleOverrides).toEqual({
      enabled: true,
      value: [{ system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }]
    })
  })

  it('未勾选 errorHandlingRules 时覆盖不得进入请求', () => {
    const form = createAccountBatchEditForm()
    form.enabled.notes = true
    form.errorHandlingRuleOverrides = [
      { system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }
    ]
    expect(build(form).payload?.updates.errorHandlingRuleOverrides).toBeUndefined()
  })
})

describe('代理池批量绑定池-only（代理池设计 D3/D5）', () => {
  const retiredDirectProxyKey = ['proxy', 'Profile', 'Id'].join('')

  it('未勾选代理池覆盖：updates 不携带 proxyPoolId', () => {
    const form = createAccountBatchEditForm()
    form.enabled.notes = true
    form.notes = '仅改说明'
    const result = build(form)
    expect(result.payload?.updates.notes).toEqual({ enabled: true, value: '仅改说明' })
    expect(result.payload?.updates.proxyPoolId).toBeUndefined()
    expect(Object.keys(form.enabled)).not.toContain(retiredDirectProxyKey)
    expect(Object.keys(form)).not.toContain(retiredDirectProxyKey)
  })

  it('勾选并填写池 id：去空白后以裸池 id 提交 proxyPoolId 覆盖', () => {
    const form = createAccountBatchEditForm()
    form.enabled.proxyPoolId = true
    form.proxyPoolId = '  pool-batch-1  '
    const result = build(form)
    expect(result.payload?.updates.proxyPoolId).toEqual({ enabled: true, value: 'pool-batch-1' })
    expect(Object.keys(result.payload?.updates ?? {})).not.toContain(retiredDirectProxyKey)
  })

  it('勾选且留空：提交 null 表示全部改为不使用代理（直连）', () => {
    const form = createAccountBatchEditForm()
    form.enabled.proxyPoolId = true
    form.proxyPoolId = '   '
    const result = build(form)
    expect(result.payload?.updates.proxyPoolId).toEqual({ enabled: true, value: null })
    expect(Object.keys(result.payload?.updates ?? {})).not.toContain(retiredDirectProxyKey)
  })
})
