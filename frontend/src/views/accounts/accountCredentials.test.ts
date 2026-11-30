import { describe, expect, it } from 'vitest'

import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'
import {
  buildAccountCredentials,
  normalizedAccountApiKeys
} from './accountCredentials'
import { buildAccountBasicEditSnapshot } from './accountEditPatch'

function apiKeysForm(apiKeys: string[], weights?: number[], strategy: AccountFormModel['apiKeyStrategy'] = 'weighted_round_robin'): AccountFormModel {
  const form = defaultAccountForm('gpt', 'openai')
  form.apiKey = apiKeys[0] ?? ''
  form.apiKeys = [...apiKeys]
  form.apiKeyStrategy = strategy
  form.apiKeyWeights = [...(weights ?? apiKeys.map(() => 1))]
  form.baseUrl = 'https://api.openai.com/v1'
  return form
}

describe('normalizedAccountApiKeys', () => {
  it('空行跳过，重复键值去重并保持行序', () => {
    expect(normalizedAccountApiKeys(apiKeysForm(['sk-a', 'sk-a', 'sk-b', '']))).toEqual(['sk-a', 'sk-b'])
  })

  it('apiKeys 为空时回退 apiKey 单值', () => {
    const form = apiKeysForm([])
    form.apiKey = 'sk-single'
    form.apiKeys = []
    expect(normalizedAccountApiKeys(form)).toEqual(['sk-single'])
  })

  it('首尾空白在归一化时去除', () => {
    expect(normalizedAccountApiKeys(apiKeysForm(['  sk-a  ', 'sk-a']))).toEqual(['sk-a'])
  })
})

describe('buildAccountCredentials 明文直提', () => {
  it('api_key：单行直提 api_key，不产生池键', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeysForm(['sk-single'], [1])
    })
    expect(credentials.api_key).toBe('sk-single')
    expect(credentials).not.toHaveProperty('api_keys')
    expect(credentials).not.toHaveProperty('api_key_strategy')
    expect(credentials).not.toHaveProperty('api_key_weights')
    // v3：Base URL 是账户顶层字段，凭据不再写 base_url。
    expect(credentials).not.toHaveProperty('base_url')
  })

  it('api_key：多行全量提交并带 strategy 与对应权重', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeysForm(['sk-a', 'sk-b', 'sk-c'], [9, 2, 3])
    })
    expect(credentials.api_key).toBe('sk-a')
    expect(credentials.api_keys).toEqual(['sk-a', 'sk-b', 'sk-c'])
    expect(credentials.api_key_strategy).toBe('weighted_round_robin')
    expect(credentials.api_key_weights).toEqual([9, 2, 3])
  })

  it('api_key：非权重策略不带 api_key_weights', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeysForm(['sk-a', 'sk-b'], [1, 1], 'round_robin')
    })
    expect(credentials.api_keys).toEqual(['sk-a', 'sk-b'])
    expect(credentials.api_key_strategy).toBe('round_robin')
    expect(credentials).not.toHaveProperty('api_key_weights')
  })

  it('api_key：全部为空行时省略凭据键', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeysForm(['', ''])
    })
    expect(credentials).not.toHaveProperty('api_key')
    expect(credentials).not.toHaveProperty('api_keys')
    expect(credentials).not.toHaveProperty('base_url')
  })

  it('五域退役：非对话域凭据不落 supported_endpoint_modes', () => {
    const videoForm = defaultAccountForm('gpt', 'openai')
    videoForm.capabilityDomain = 'video'
    videoForm.baseUrl = 'https://api.openai.com/v1'
    videoForm.apiKey = 'sk-video'
    videoForm.supportedEndpointModes = ['chat_json', 'chat_sse']
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: videoForm
    })
    expect(credentials).not.toHaveProperty('supported_endpoint_modes')
    expect(credentials).not.toHaveProperty('base_url')
  })
})

describe('buildAccountBasicEditSnapshot 明文直提', () => {
  it('api_key：全行提交，与已存明文基线一致（保存无差异）', () => {
    const form = apiKeysForm(['sk-a', 'sk-b'], [1, 2])
    const current = buildAccountBasicEditSnapshot(form, {
      api_key: 'sk-a',
      api_keys: ['sk-a', 'sk-b'],
      api_key_weights: [1, 2],
      api_key_strategy: 'weighted_round_robin'
    })
    expect(current.credentials.api_key).toBe('sk-a')
    expect(current.credentials.api_keys).toEqual(['sk-a', 'sk-b'])
    expect(current.credentials.api_key_weights).toEqual([1, 2])
    expect(current.credentials).not.toHaveProperty('base_url')
    expect(current.values.baseUrl).toBe('https://api.openai.com/v1')
  })
})
