import { describe, expect, it } from 'vitest'

import type { AccountDraftTestAccountPayload } from '@/api/client'
import type { AccountListItem } from '@/types/domain'
import { chatDraftTargets, chatTestDraftForFace, mockListChatTargets } from './accountChatDraftTest'
import { validateSupportedModelInputs } from './accountSupportedModels'

const draft: AccountDraftTestAccountPayload = {
  name: '草稿', type: 'api_key', providerCode: 'generic', capabilityDomain: 'chat', credentials: {},
  groupId: 'group', concurrencyLimit: 1, priority: 1, modelMappings: [],
  protocolFamily: 'openai', protocolFace: 'responses', testProtocol: 'responses',
  protocols: ['chat_completions', 'responses', 'messages'], connectionPresetCode: 'generic_openai_v1',
  supportedModels: [
    { model: 'custom', matchMode: 'exact' },
    { model: 'hidden-*', matchMode: 'prefix' },
    { model: 'known', matchMode: 'exact' }
  ]
}

describe('普通对话账户列表测试预览', () => {
  const account = {
    ...({ capabilityDomain: 'chat', accessType: 'owner', healthCheckModel: 'custom' } as AccountListItem),
    protocols: draft.protocols,
    supportedModels: draft.supportedModels,
    mockTestCatalog: [
      { value: 'known', label: 'known', supportedApiProtocols: ['messages' as const] },
      { value: 'extra', label: 'extra' }
    ]
  }

  it('按已保存的具体项推荐，目录补充项不重复、不计入配置数量', () => {
    const chat = mockListChatTargets(account)!
    expect(chat.models).toEqual(['custom', 'known'])
    expect(chat.choices.map(item => item.value)).toEqual(['custom', 'known', 'extra'])
    expect(chat).toMatchObject({ model: 'known', mode: 'messages_sse' })
    expect(mockListChatTargets({ ...account, protocols: ['responses'] })?.mode).toBe('responses_sse')
  })

  it('不接管授权账户、成员账户和没有预览数据的列表行', () => {
    expect(mockListChatTargets({ ...account, accessType: 'authorized' })).toBeUndefined()
    expect(mockListChatTargets({ ...account, familyId: 'family-1' })).toBeUndefined()
    expect(mockListChatTargets({ ...account, mockTestCatalog: undefined })).toBeUndefined()
  })
})

describe('普通对话账户单次草稿测试', () => {
  it('优先已知兼容的组合，跳过通配项，其他已勾选协议仍可手选', () => {
    const options = chatDraftTargets(draft, [{ value: 'known', label: 'known', supportedApiProtocols: ['messages'] }])
    expect(options.choices.map(item => item.value)).toEqual(['custom', 'known'])
    expect(options.model).toBe('known')
    expect(options.mode).toBe('messages_sse')
    expect(options.option('known').testEndpointModes).toEqual([
      'messages_sse', 'messages_json', 'chat_sse', 'chat_json', 'responses_sse', 'responses_json'
    ])
    expect(options.recommended('custom')).toEqual([])
  })

  it('能力未知时按表单顺序选择，已有选择仅在当前支持项和协议内沿用', () => {
    const last = { model: 'known', mode: 'responses_json' } as const
    expect(chatDraftTargets(draft, [], last)).toMatchObject(last)
    expect(chatDraftTargets({ ...draft, protocols: ['messages'] }, [], last))
      .toMatchObject({ model: 'custom', mode: 'messages_sse' })
    expect(chatDraftTargets(draft, [], { ...last, model: 'removed' }))
      .toMatchObject({ model: 'custom', mode: 'chat_sse' })
  })

  it('仅由目录补充的候选可以在同一表单内复用，不改变草稿模型数', () => {
    const catalog = [{ value: 'remote', label: 'remote' }]
    const last = { model: 'remote', mode: 'messages_json', catalogOnly: true } as const
    const restored = chatDraftTargets(draft, catalog, last)
    expect(restored.model).toBe('remote')
    expect(restored.mode).toBe('messages_json')
    expect(restored.choices.map(item => item.value)).toContain('remote')
    expect(restored.models).toEqual(['custom', 'known'])
    expect(chatDraftTargets(draft, [], last).model).toBe('custom')
  })

  it('跨协议族测试只更新请求副本；拒绝未勾选的协议', () => {
    const updated = chatTestDraftForFace(draft, 'messages')
    expect(updated).toMatchObject({ testProtocol: 'messages', protocolFace: 'messages', protocolFamily: 'anthropic' })
    expect(updated.connectionPresetCode).toBeUndefined()
    expect(draft).toMatchObject({ testProtocol: 'responses', connectionPresetCode: 'generic_openai_v1' })
    expect(() => chatTestDraftForFace(draft, 'generate_content')).toThrow()
  })

  it('百模型预览保留最后一项，不放宽正式配置上限', () => {
    const items = Array.from({ length: 100 }, (_, i) => ({ model: 'sample-' + i, matchMode: 'exact' as const }))
    expect(validateSupportedModelInputs(items)).toContain('64')
    expect(validateSupportedModelInputs(items, { maxModels: 100 })).toBeUndefined()
    const options = chatDraftTargets({ ...draft, supportedModels: items }, [])
    expect(options.choices).toHaveLength(100)
    expect(options.choices[99].value).toBe('sample-99')
  })
})
