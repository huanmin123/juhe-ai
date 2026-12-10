import { describe, expect, it } from 'vitest'

import { defaultAccountForm } from './accountFormDefaults'
import type { AccountFormModel } from './accountFormTypes'
import { buildAccountCredentials } from './accountCredentials'
import { buildAccountBasicEditSnapshot } from './accountEditPatch'

function apiKeyForm(apiKey: string): AccountFormModel {
  const form = defaultAccountForm('gpt', 'openai')
  form.apiKey = apiKey
  form.baseUrl = 'https://api.openai.com/v1'
  return form
}

describe('buildAccountCredentials 明文直提', () => {
  it('凭据只携带唯一 api_key，不产生任何多 Key 池键（账户多 key 退役设计 §4）', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyForm('sk-single')
    })
    expect(credentials.api_key).toBe('sk-single')
    expect(credentials).not.toHaveProperty('api_keys')
    expect(credentials).not.toHaveProperty('api_key_strategy')
    expect(credentials).not.toHaveProperty('api_key_weights')
    // v3：Base URL 是账户顶层字段，凭据不再写 base_url。
    expect(credentials).not.toHaveProperty('base_url')
  })

  it('api_key 首尾空白在提交前 trim', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyForm('  sk-single  ')
    })
    expect(credentials.api_key).toBe('sk-single')
  })

  it('api_key 为空时省略凭据键', () => {
    const credentials = buildAccountCredentials({
      errorPolicyRules: [],
      responseInspectionRules: [],
      form: apiKeyForm('   ')
    })
    expect(credentials).not.toHaveProperty('api_key')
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
  it('凭据只回显唯一 api_key，与已存明文基线一致（保存无差异）', () => {
    const form = apiKeyForm('sk-single')
    const current = buildAccountBasicEditSnapshot(form, { api_key: 'sk-single' })
    expect(current.credentials.api_key).toBe('sk-single')
    expect(current.credentials).not.toHaveProperty('api_keys')
    expect(current.credentials).not.toHaveProperty('base_url')
    expect(current.values.baseUrl).toBe('https://api.openai.com/v1')
  })

  it('空 Key 编辑快照省略凭据键，由保存门禁拦截', () => {
    const current = buildAccountBasicEditSnapshot(apiKeyForm('   '), { api_key: 'sk-old' })
    expect(current.credentials).not.toHaveProperty('api_key')
  })
})
