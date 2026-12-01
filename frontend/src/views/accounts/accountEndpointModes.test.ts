import { describe, expect, it } from 'vitest'

import { accountTestEndpointModesForAccount } from './accountEndpointModes'

// 测试形态候选的本地初判按协议收窄（单协议，2026-12-01）：新建草稿的凭据没有
// supported_endpoint_modes，档案默认词表会带出同档案其他协议的形态；带协议时
// 只保留所选协议的能力集，无协议值或未知协议保持原口径。

const GPT_DRAFT = {
  providerCode: 'gpt',
  protocolCode: 'openai',
  protocolVersion: 'v1',
  healthCheckEndpointMode: 'chat_json' as const
}

describe('accountTestEndpointModesForAccount：按协议收窄', () => {
  it('无协议值时保持档案默认词表', () => {
    expect(accountTestEndpointModesForAccount(undefined, GPT_DRAFT))
      .toEqual(['chat_json', 'chat_sse', 'responses_sse', 'responses_json'])
  })

  it('Responses 草稿只保留 Responses 两形态，检查形态不在集合内时按词表顺序', () => {
    expect(accountTestEndpointModesForAccount(undefined, { ...GPT_DRAFT, protocolFace: 'responses' }))
      .toEqual(['responses_sse', 'responses_json'])
    expect(accountTestEndpointModesForAccount(undefined, {
      ...GPT_DRAFT,
      protocolFace: 'responses',
      healthCheckEndpointMode: 'responses_json'
    })).toEqual(['responses_json', 'responses_sse'])
  })

  it('Chat Completions 草稿只保留 Chat 两形态', () => {
    expect(accountTestEndpointModesForAccount(undefined, { ...GPT_DRAFT, protocolFace: 'chat_completions' }))
      .toEqual(['chat_json', 'chat_sse'])
  })

  it('未知协议值不收窄（保存门禁另行拦截）', () => {
    expect(accountTestEndpointModesForAccount(undefined, { ...GPT_DRAFT, protocolFace: 'openai' }))
      .toEqual(['chat_json', 'chat_sse', 'responses_sse', 'responses_json'])
  })

  it('已保存账户按凭据影子与协议双重收窄', () => {
    expect(accountTestEndpointModesForAccount({
      ...GPT_DRAFT,
      protocolFace: 'responses',
      healthCheckEndpointMode: 'responses_sse',
      credentials: { supported_endpoint_modes: ['chat_json', 'responses_json', 'responses_sse'] }
    })).toEqual(['responses_sse', 'responses_json'])
  })
})
