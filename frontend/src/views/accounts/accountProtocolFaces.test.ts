import { describe, expect, it } from 'vitest'

import type { AccountProtocolFamily, ProviderDefinition, ProviderProtocolFaceDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'

import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  accountDomainProtocolCode,
  accountDomainProtocolOptions,
  accountIdentityProtocolText,
  accountIdentityProtocolTextForAccount,
  accountIsChatProtocolFace,
  accountProtocolChoiceOptions,
  accountProtocolFaceLabel,
  accountProtocolFaceModes,
  accountProtocolFaceSSEMode,
  accountRestrictModesToProtocolFace
} from './accountProtocolFaces'

// 账户协议唯一文案层单测（2026-12-01 协议单选与协议全名裁决）：
// - 协议名恒为全名 Chat Completions / Responses / Messages / Gemini GenerateContent；
// - 选项 = 档案声明协议逐项，没有「全部」组合项与「仅」前缀；
// - 身份文案只读账户行 protocolFace，缺值或未知值 →「协议未知」，不回退协议族名；
// - 所选协议决定表单 mode 集（协议 mode 族 ∩ 档案词表）与 SSE 检查形态，
//   草稿测试/映射预校验都只按该集合运行（T269）。

function face(code: string, label = ''): ProviderProtocolFaceDefinition {
  return { code, label } as ProviderProtocolFaceDefinition
}

function profile(id: string, faces: ProviderProtocolFaceDefinition[], enabled = true): ProviderProtocolProfileDefinition {
  return {
    id,
    enabled,
    protocolFaces: faces
  } as unknown as ProviderProtocolProfileDefinition
}

const GPT = profile('profile_gpt_openai_v1', [face('responses'), face('chat_completions')])
const DEEPSEEK_OPENAI = profile('profile_deepseek_openai_v1', [face('chat_completions'), face('responses')])
const DEEPSEEK_ANTHROPIC = profile('profile_deepseek_anthropic_v1', [face('messages')])
const DISABLED = profile('profile_disabled', [face('chat_completions')], false)

describe('accountProtocolFaceLabel：协议全名', () => {
  it('投影 label 为空时按 code 回退为协议全名', () => {
    expect(accountProtocolFaceLabel(face('chat_completions'))).toBe('Chat Completions')
    expect(accountProtocolFaceLabel(face('responses'))).toBe('Responses')
    expect(accountProtocolFaceLabel(face('messages'))).toBe('Messages')
    expect(accountProtocolFaceLabel(face('generate_content'))).toBe('Gemini GenerateContent')
  })

  it('已知 code 强制本地全名；未知 code 用投影 label 并去空白', () => {
    expect(accountProtocolFaceLabel(face('chat_completions', ' Chat '))).toBe('Chat Completions')
    expect(accountProtocolFaceLabel(face('custom_face', ' 自定义 '))).toBe('自定义')
    expect(accountProtocolFaceLabel(face('custom_face'))).toBe('custom_face')
  })
})

describe('accountProtocolChoiceOptions：一个账户恰好一个协议', () => {
  it('默认档案在前，其余保持 provider.protocolProfiles 顺序；每档案内按 Chat → Responses → Messages → Gemini 排序', () => {
    const options = accountProtocolChoiceOptions({
      profiles: [DEEPSEEK_OPENAI, DEEPSEEK_ANTHROPIC, GPT],
      defaultProfileId: 'profile_gpt_openai_v1',
      capabilityDomain: 'chat'
    })
    expect(options.map((option) => option.label)).toEqual([
      'Chat Completions',
      'Responses',
      'Chat Completions',
      'Responses',
      'Messages'
    ])
    expect(options.map((option) => option.profileId)).toEqual([
      'profile_gpt_openai_v1',
      'profile_gpt_openai_v1',
      'profile_deepseek_openai_v1',
      'profile_deepseek_openai_v1',
      'profile_deepseek_anthropic_v1'
    ])
    expect(options.map((option) => option.face)).toEqual([
      'chat_completions',
      'responses',
      'chat_completions',
      'responses',
      'messages'
    ])
  })

  it('没有「全部」组合项与「仅」前缀；禁用档案不出现；非 chat 域恒空', () => {
    const labels = accountProtocolChoiceOptions({
      profiles: [GPT, DISABLED],
      capabilityDomain: 'chat'
    }).map((option) => option.label)
    expect(labels).toEqual(['Chat Completions', 'Responses'])
    expect(labels.some((label) => /全部|仅|\//.test(label))).toBe(false)
    for (const domain of ['video', 'audio', 'image', 'embedding', 'rerank'] as const) {
      expect(accountProtocolChoiceOptions({ profiles: [GPT], capabilityDomain: domain })).toEqual([])
    }
  })

  it('同一档案重复声明的协议只列一次', () => {
    const duplicated = profile('profile_dup', [face('chat_completions'), face('chat_completions'), face('')])
    expect(accountProtocolChoiceOptions({ profiles: [duplicated], capabilityDomain: 'chat' })).toHaveLength(1)
  })

  it('下拉值 = 档案 id + 协议编码，唯一且可反解', () => {
    const options = accountProtocolChoiceOptions({ profiles: [GPT], capabilityDomain: 'chat' })
    expect(new Set(options.map((option) => option.value)).size).toBe(2)
    expect(options[0].value).toBe('profile_gpt_openai_v1\u0000chat_completions')
  })
})

describe('accountIdentityProtocolText：身份文案只读账户协议', () => {
  it('chat 域按协议全名显示，缺值或未知值显示「协议未知」，不回退协议族名', () => {
    expect(accountIdentityProtocolText({ protocolFace: 'chat_completions' })).toBe('Chat Completions')
    expect(accountIdentityProtocolText({ protocolFace: ' responses ' })).toBe('Responses')
    expect(accountIdentityProtocolText({ protocolFace: 'messages' })).toBe('Messages')
    expect(accountIdentityProtocolText({ protocolFace: 'generate_content' })).toBe('Gemini GenerateContent')
    expect(accountIdentityProtocolText({ protocolFace: '' })).toBe('协议未知')
    expect(accountIdentityProtocolText({})).toBe('协议未知')
    expect(accountIdentityProtocolText({ protocolFace: 'openai' })).toBe('协议未知')
  })

  it('非 chat 域显示能力域中文名（协议 = 能力域），忽略 protocolFace', () => {
    expect(accountIdentityProtocolText({ protocolFace: 'video', capabilityDomain: 'video' })).toBe('视频')
    expect(accountIdentityProtocolText({ protocolFace: 'audio', capabilityDomain: 'audio' })).toBe('音频')
    expect(accountIdentityProtocolText({ capabilityDomain: 'embedding' })).toBe('向量')
    expect(accountIdentityProtocolText({ capabilityDomain: 'rerank' })).toBe('重排')
    expect(accountIdentityProtocolTextForAccount({ protocolFace: 'chat_completions', capabilityDomain: 'audio' })).toBe(
      accountIdentityProtocolText({ capabilityDomain: 'audio' })
    )
  })

  it('词表外值（含 Object 原型成员名）一律「协议未知」，不泄漏原型成员', () => {
    for (const face of ['constructor', 'toString', '__proto__', 'hasOwnProperty']) {
      expect(accountIdentityProtocolText({ protocolFace: face })).toBe('协议未知')
      expect(accountProtocolFaceSSEMode(face)).toBeUndefined()
      expect(accountProtocolFaceModes({ face })).toEqual([])
    }
  })
})

describe('accountProtocolFaceModes：所选协议决定表单 mode 集', () => {
  const GPT_ALL = {
    ...GPT,
    chatEndpointModes: ['chat_json', 'chat_sse', 'responses_json', 'responses_sse']
  } as ProviderProtocolProfileDefinition
  const ALL_MODES = ['chat_json', 'chat_sse', 'responses_json', 'responses_sse'] as const

  it('锁定 Responses 面后只剩 Responses 对；Chat Completions 面只剩 chat 对', () => {
    expect(accountProtocolFaceModes({ profile: GPT_ALL, face: 'responses' })).toEqual(['responses_json', 'responses_sse'])
    expect(accountProtocolFaceModes({ profile: GPT_ALL, face: 'chat_completions' })).toEqual(['chat_json', 'chat_sse'])
    expect(accountProtocolFaceModes({ face: ' responses ', baseModes: ALL_MODES })).toEqual(['responses_json', 'responses_sse'])
  })

  it('面缺省沿用档案基础集；面大小写与空白归一；未知面返回空集', () => {
    expect(accountProtocolFaceModes({ profile: GPT_ALL })).toEqual([...ALL_MODES])
    expect(accountProtocolFaceModes({ face: ' Responses ', baseModes: ALL_MODES })).toEqual(['responses_json', 'responses_sse'])
    expect(accountProtocolFaceModes({ face: 'bogus', baseModes: ALL_MODES })).toEqual([])
  })

  it('单协议档案不因面声明丢失附属能力（messages 面保留 message_token_counting）', () => {
    const base = ['messages_json', 'messages_sse', 'message_token_counting'] as const
    expect(accountProtocolFaceModes({ face: 'messages', baseModes: base })).toEqual([...base])
  })

  it('非 chat 域恒空，忽略协议值', () => {
    for (const domain of ['video', 'audio', 'image', 'embedding', 'rerank'] as const) {
      expect(accountProtocolFaceModes({ face: 'responses', capabilityDomain: domain, baseModes: ALL_MODES })).toEqual([])
    }
  })
})

describe('accountProtocolFaceSSEMode：检查形态随协议归位', () => {
  it('四个 chat 协议各返回自己的 SSE 形态', () => {
    expect(accountProtocolFaceSSEMode('chat_completions')).toBe('chat_sse')
    expect(accountProtocolFaceSSEMode('responses')).toBe('responses_sse')
    expect(accountProtocolFaceSSEMode('messages')).toBe('messages_sse')
    expect(accountProtocolFaceSSEMode('generate_content')).toBe('generate_content_sse')
  })

  it('缺省与未知协议返回 undefined', () => {
    expect(accountProtocolFaceSSEMode()).toBeUndefined()
    expect(accountProtocolFaceSSEMode('')).toBeUndefined()
    expect(accountProtocolFaceSSEMode('openai')).toBeUndefined()
  })
})

describe('accountRestrictModesToProtocolFace：测试形态候选按协议收窄', () => {
  const GPT_DEFAULT_MODES = ['chat_json', 'chat_sse', 'responses_sse', 'responses_json'] as const

  it('只识别 chat 四个协议面；五域面与未知值不算 chat 协议', () => {
    expect(accountIsChatProtocolFace('responses')).toBe(true)
    expect(accountIsChatProtocolFace(' Chat_Completions ')).toBe(true)
    for (const face of ['video', 'audio', 'image', 'embedding', 'rerank', 'openai', '', undefined]) {
      expect(accountIsChatProtocolFace(face)).toBe(false)
    }
  })

  it('Responses 草稿的档案默认词表只剩 Responses 两形态，保持原顺序', () => {
    expect(accountRestrictModesToProtocolFace(GPT_DEFAULT_MODES, { protocolFace: 'responses' }))
      .toEqual(['responses_sse', 'responses_json'])
    expect(accountRestrictModesToProtocolFace(GPT_DEFAULT_MODES, { protocolFace: 'chat_completions' }))
      .toEqual(['chat_json', 'chat_sse'])
  })

  it('无协议值、五域或未知协议时原样返回，不收窄', () => {
    expect(accountRestrictModesToProtocolFace(GPT_DEFAULT_MODES, {})).toEqual([...GPT_DEFAULT_MODES])
    expect(accountRestrictModesToProtocolFace(['video_create'], { protocolFace: 'video' })).toEqual(['video_create'])
    expect(accountRestrictModesToProtocolFace(GPT_DEFAULT_MODES, { protocolFace: 'responses', capabilityDomain: 'video' }))
      .toEqual([...GPT_DEFAULT_MODES])
    expect(accountRestrictModesToProtocolFace(GPT_DEFAULT_MODES, { protocolFace: 'openai' })).toEqual([...GPT_DEFAULT_MODES])
  })
})

// ---- 五域协议候选（2026-12-02 五域协议选择） ----

function domainProfile(input: {
  id: string
  providerCode: string
  domain: AccountCapabilityDomain
  code: string
  label?: string
  protocolFamily?: AccountProtocolFamily
  presetCode?: string
  enabled?: boolean
}): ProviderProtocolProfileDefinition {
  return {
    id: input.id,
    presetCode: input.presetCode ?? input.id,
    providerCode: input.providerCode,
    enabled: input.enabled ?? true,
    protocolFamily: input.protocolFamily ?? 'openai',
    domainProtocols: { [input.domain]: { code: input.code, label: input.label ?? input.code } },
    protocolFaces: []
  } as unknown as ProviderProtocolProfileDefinition
}

function domainProvider(code: string, profiles: ProviderProtocolProfileDefinition[]): ProviderDefinition {
  return {
    id: code,
    code,
    name: code,
    enabled: true,
    defaultProtocolProfileId: profiles[0]?.id ?? '',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    baseUrl: '',
    defaultHealthCheckModel: '',
    defaultSupportedModels: [],
    capabilities: [],
    protocolProfiles: profiles
  }
}

describe('accountDomainProtocolOptions：五域协议候选只来自投影', () => {
  const XAI_VIDEO = domainProvider('xai', [
    domainProfile({ id: 'xai_openai_v1', providerCode: 'xai', domain: 'video', code: 'xai_grok_imagine', label: 'xAI · Grok Imagine' })
  ])
  const GPT_VIDEO = domainProvider('gpt', [
    domainProfile({ id: 'gpt_openai_v1', providerCode: 'gpt', domain: 'video', code: 'openai_videos', label: '通用中转（OpenAI 兼容）' })
  ])
  const GENERIC_VIDEO = domainProvider('generic', [
    domainProfile({ id: 'generic_openai_v1', providerCode: 'generic', domain: 'video', code: 'openai_videos', label: '通用中转（OpenAI 兼容）' })
  ])
  const VOLCENGINE_VIDEO = domainProvider('volcengine', [
    domainProfile({ id: 'volcengine_ark', providerCode: 'volcengine', domain: 'video', code: 'volcengine_seedance', label: '火山方舟 · Seedance' })
  ])

  it('按 code 归组；通用中转代表固定首位，其余按投影首次出现顺序', () => {
    const options = accountDomainProtocolOptions(
      [XAI_VIDEO, GPT_VIDEO, GENERIC_VIDEO, VOLCENGINE_VIDEO],
      'video'
    )
    expect(options.map((option) => option.value)).toEqual([
      'openai_videos',
      'xai_grok_imagine',
      'volcengine_seedance'
    ])
    expect(options[0]).toEqual({
      value: 'openai_videos',
      label: '通用中转（OpenAI 兼容）',
      providerCode: 'generic',
      providerProtocolProfileId: 'generic_openai_v1',
      presetCode: 'generic_openai_v1',
      protocolFamily: 'openai',
      enabled: true
    })
    expect(options[1]).toMatchObject({
      providerCode: 'xai',
      providerProtocolProfileId: 'xai_openai_v1',
      label: 'xAI · Grok Imagine'
    })
  })

  it('禁用档案不入选；通用代表禁用时取遍历顺序首个启用档案', () => {
    const disabledGeneric = domainProvider('generic', [
      domainProfile({ id: 'generic_openai_v1', providerCode: 'generic', domain: 'video', code: 'openai_videos', label: '通用中转（OpenAI 兼容）', enabled: false })
    ])
    const options = accountDomainProtocolOptions([disabledGeneric, GPT_VIDEO, XAI_VIDEO], 'video')
    expect(options.map((option) => option.value)).toEqual(['openai_videos', 'xai_grok_imagine'])
    expect(options[0].providerCode).toBe('gpt')
    expect(options[0].providerProtocolProfileId).toBe('gpt_openai_v1')
  })

  it('chat 域恒空；没有 domainProtocol 的档案不入候选', () => {
    expect(accountDomainProtocolOptions([GENERIC_VIDEO], 'chat')).toEqual([])
    const plainProfile = profile('plain', [])
    const plainProvider = domainProvider('gpt', [plainProfile])
    expect(accountDomainProtocolOptions([plainProvider], 'video')).toEqual([])
  })

  it('accountDomainProtocolCode 只读档案投影；未知档案与 chat 域返回 undefined', () => {
    const video = domainProfile({ id: 'generic_openai_v1', providerCode: 'generic', domain: 'video', code: 'openai_videos' })
    expect(accountDomainProtocolCode(video, 'video')).toBe('openai_videos')
    expect(accountDomainProtocolCode(video, 'audio')).toBeUndefined()
    expect(accountDomainProtocolCode(video, 'chat')).toBeUndefined()
    expect(accountDomainProtocolCode(undefined, 'video')).toBeUndefined()
    expect(accountDomainProtocolCode(profile('plain', []), 'video')).toBeUndefined()
  })
})
