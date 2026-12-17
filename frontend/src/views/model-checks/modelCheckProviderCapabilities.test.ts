import { describe, expect, it } from 'vitest'
import {
  canSelectModelCheckAccount,
  canSelectTrustedModelCheckAccount,
  canUseModelCheckModelForAccount,
  modelCheckModelsForAccount,
  modelCheckRunModelOptions,
  sameModelCheckAccountProfile
} from './modelCheckProviderCapabilities'

// 内置模型目录退役（2026-12-17）：候选只来自账户定点补拉的 modelCheckModels，
// 无任何供应商静态清单或目录回退；同连接 profile 比较与模型成员校验保留。
const account = {
  id: 'a1',
  name: 'Alpha',
  driverCode: 'gpt',
  providerProtocolProfileId: 'profile_gpt_openai_v1'
}

describe('modelCheckModelsForAccount 无目录回退', () => {
  it('账户未定点补拉时返回空候选（不回退目录）', () => {
    expect(modelCheckModelsForAccount(undefined)).toEqual([])
    expect(modelCheckModelsForAccount(account)).toEqual([])
  })

  it('原样返回后端账户级 modelCheckModels', () => {
    expect(modelCheckModelsForAccount({ ...account, modelCheckModels: ['gpt-5.6-sol', 'deepseek-v4.1-flash'] }))
      .toEqual(['gpt-5.6-sol', 'deepseek-v4.1-flash'])
  })

  it('空候选账户返回空数组且不共享内部引用', () => {
    const source: string[] = []
    const models = modelCheckModelsForAccount({ ...account, modelCheckModels: source })
    expect(models).toEqual([])
    expect(models).not.toBe(source)
  })
})

describe('modelCheckRunModelOptions 完整模型 ID 直出', () => {
  it('label 与 value 均为完整模型 ID（无目录别名）', () => {
    expect(modelCheckRunModelOptions({ ...account, modelCheckModels: ['claude-opus-5', 'glm-5.2'] })).toEqual([
      { label: 'claude-opus-5', value: 'claude-opus-5' },
      { label: 'glm-5.2', value: 'glm-5.2' }
    ])
  })

  it('未补拉/空候选时返回空选项', () => {
    expect(modelCheckRunModelOptions(undefined)).toEqual([])
    expect(modelCheckRunModelOptions(account)).toEqual([])
  })
})

describe('canUseModelCheckModelForAccount 模型成员校验', () => {
  it('候选内模型通过，候选外与空模型拒绝', () => {
    const profile = { ...account, modelCheckModels: ['claude-opus-4-8'] }
    expect(canUseModelCheckModelForAccount(profile, 'claude-opus-4-8')).toBe(true)
    expect(canUseModelCheckModelForAccount(profile, 'claude-opus-5')).toBe(false)
    expect(canUseModelCheckModelForAccount(profile, '  ')).toBe(false)
    expect(canUseModelCheckModelForAccount(undefined, 'claude-opus-4-8')).toBe(false)
  })

  it('空候选账户拒绝任何模型', () => {
    expect(canUseModelCheckModelForAccount({ ...account, modelCheckModels: [] }, 'claude-opus-4-8')).toBe(false)
  })
})

describe('canSelectModelCheckAccount 名称与排除过滤', () => {
  it('有名称账户可选，无名称与排除账户不可选', () => {
    expect(canSelectModelCheckAccount(account)).toBe(true)
    expect(canSelectModelCheckAccount({ ...account, name: '   ' })).toBe(false)
    expect(canSelectModelCheckAccount(account, { excludedAccountId: 'a1' })).toBe(false)
    expect(canSelectModelCheckAccount(account, { excludedAccountId: 'other' })).toBe(true)
  })
})

describe('sameModelCheckAccountProfile 同连接比较', () => {
  it('同连接驱动同协议 profile 视为同连接，跨 profile 拒绝', () => {
    const peer = { ...account, id: 'peer' }
    const crossProfile = { ...account, id: 'peer-cross', driverCode: 'glm', providerProtocolProfileId: 'profile_glm_general_openai_v1' }
    expect(sameModelCheckAccountProfile(account, peer)).toBe(true)
    expect(sameModelCheckAccountProfile(account, crossProfile)).toBe(false)
    expect(sameModelCheckAccountProfile(undefined, peer)).toBe(false)
  })
})

describe('canSelectTrustedModelCheckAccount', () => {
  const target = {
    id: 'target',
    name: '目标账户',
    driverCode: 'gpt',
    providerProtocolProfileId: 'profile_gpt_openai_v1',
    modelCheckModels: ['gpt-5.6-sol']
  }

  it('admits a same-profile candidate with unknown models (list responses carry no modelCheckModels)', () => {
    const candidate = {
      id: 'peer',
      name: '对比账户',
      driverCode: 'gpt',
      providerProtocolProfileId: 'profile_gpt_openai_v1'
    }
    expect(canSelectTrustedModelCheckAccount(candidate, {
      targetAccount: target,
      model: 'gpt-5.6-sol',
      excludedAccountId: target.id
    })).toBe(true)
  })

  it('keeps the precise model gate once the candidate models are known', () => {
    const supporting = { ...target, id: 'peer-known-support', name: '已支持对比' }
    const lacking = { ...target, id: 'peer-known-lacking', name: '不支持对比', modelCheckModels: ['other-model'] }
    expect(canSelectTrustedModelCheckAccount(supporting, {
      targetAccount: target, model: 'gpt-5.6-sol', excludedAccountId: target.id
    })).toBe(true)
    expect(canSelectTrustedModelCheckAccount(lacking, {
      targetAccount: target, model: 'gpt-5.6-sol', excludedAccountId: target.id
    })).toBe(false)
  })

  it('still rejects cross-profile candidates and the target itself', () => {
    const crossProfile = {
      id: 'peer-cross',
      name: '跨档案账户',
      driverCode: 'glm',
      providerProtocolProfileId: 'profile_glm_general_openai_v1'
    }
    const self = { ...target, id: target.id }
    expect(canSelectTrustedModelCheckAccount(crossProfile, {
      targetAccount: target, model: 'gpt-5.6-sol', excludedAccountId: target.id
    })).toBe(false)
    expect(canSelectTrustedModelCheckAccount(self, {
      targetAccount: target, model: 'gpt-5.6-sol', excludedAccountId: target.id
    })).toBe(false)
  })
})
