import { describe, expect, it } from 'vitest'

import type { ProviderDefinition } from '@/types/domain'
import {
  allAccountEndpointModes,
  defaultEndpointModesForAccount,
  endpointModesForProfile,
  type AccountProviderProfileLike
} from './accountProviderCapabilities'
import { testProfileById, testProviderByCode, TEST_PROFILE_IDS } from './__testkit__/providerFixtures'
import {
  ACCOUNT_CAPABILITY_DOMAINS,
  ACCOUNT_CAPABILITY_DOMAIN_LABELS,
  ACCOUNT_CAPABILITY_DOMAIN_RULE_VERSION,
  DOMAIN_ENDPOINT_MODES_AUDIO,
  DOMAIN_ENDPOINT_MODES_CHAT,
  DOMAIN_ENDPOINT_MODES_EMBEDDING,
  DOMAIN_ENDPOINT_MODES_IMAGE,
  DOMAIN_ENDPOINT_MODES_RERANK,
  DOMAIN_ENDPOINT_MODES_VIDEO,
  DOMAIN_MODEL_MODES,
  accountCapabilityDomainLabel,
  allowedEndpointModesFor,
  capabilityDomainIsMedia,
  capabilityDomainSupportsDeclaration,
  defaultEndpointModesForCapabilityDomain,
  defaultHealthCheckEndpointModeForCapabilityDomain,
  defaultStatusForCapabilityDomain,
  deriveCapabilityDomain,
  mediaDomainModelProtocolTokens,
  preferredMediaDomainProviderCode
} from './accountCapabilityDomains'

describe('能力域枚举与标签', () => {
  it('域枚举固定为六值，顺序与 CHECK 约束一致（向量/重排拆分）', () => {
    expect([...ACCOUNT_CAPABILITY_DOMAINS]).toEqual(['chat', 'embedding', 'rerank', 'video', 'audio', 'image'])
  })

  it('中文标签覆盖全部域', () => {
    expect(ACCOUNT_CAPABILITY_DOMAIN_LABELS).toEqual({
      chat: '对话',
      embedding: '向量',
      rerank: '重排',
      video: '视频',
      audio: '音频',
      image: '图像'
    })
    for (const domain of ACCOUNT_CAPABILITY_DOMAINS) {
      expect(accountCapabilityDomainLabel(domain)).toBe(ACCOUNT_CAPABILITY_DOMAIN_LABELS[domain])
    }
  })

  it('推导规则版本固定为 ruleVersion=2（向量/重排拆分）', () => {
    expect(ACCOUNT_CAPABILITY_DOMAIN_RULE_VERSION).toBe(2)
  })
})

describe('对话 modes 集合完整性', () => {
  it('锚集合恰为 13 值（向量/重排拆分移出两 mode）且顺序与设计 lane 表一致', () => {
    expect([...DOMAIN_ENDPOINT_MODES_CHAT]).toEqual([
      'chat_json',
      'chat_sse',
      'responses_json',
      'responses_sse',
      'messages_json',
      'messages_sse',
      'generate_content_json',
      'generate_content_sse',
      'interactions_json',
      'interactions_sse',
      'count_tokens',
      'embed_content',
      'message_token_counting'
    ])
  })

  it('向量/重排独立域 lane 恰为单值', () => {
    expect([...DOMAIN_ENDPOINT_MODES_EMBEDDING]).toEqual(['embeddings_json'])
    expect([...DOMAIN_ENDPOINT_MODES_RERANK]).toEqual(['rerank_json'])
  })

  it('锚集合无重复值', () => {
    expect(new Set(DOMAIN_ENDPOINT_MODES_CHAT).size).toBe(DOMAIN_ENDPOINT_MODES_CHAT.length)
  })

  it('锚集合全部值都在前端端点模式词表内', () => {
    const vocabulary = new Set<string>(allAccountEndpointModes)
    for (const mode of DOMAIN_ENDPOINT_MODES_CHAT) {
      expect(vocabulary.has(mode), `对话 modes 锚集合出现词表外的值：${mode}`).toBe(true)
    }
  })

  it('媒体触发集合取值与顺序固定（v8-A 音频域补短转写与实时会话）', () => {
    expect([...DOMAIN_ENDPOINT_MODES_VIDEO]).toEqual(['video_create', 'video_get', 'video_content', 'video_cancel'])
    expect([...DOMAIN_ENDPOINT_MODES_AUDIO]).toEqual([
      'audio_speech',
      'audio_job_create',
      'audio_job_get',
      'audio_job_content',
      'audio_job_cancel',
      'audio_transcription_json',
      'realtime_session'
    ])
    expect([...DOMAIN_ENDPOINT_MODES_IMAGE]).toEqual(['images_json'])
  })

  it('对话锚集合与媒体触发集合两两不相交', () => {
    const chatModes = new Set<string>(DOMAIN_ENDPOINT_MODES_CHAT)
    for (const mode of [...DOMAIN_ENDPOINT_MODES_VIDEO, ...DOMAIN_ENDPOINT_MODES_AUDIO, ...DOMAIN_ENDPOINT_MODES_IMAGE]) {
      expect(chatModes.has(mode), `媒体触发值 ${mode} 不得出现在对话 modes 锚集合`).toBe(false)
    }
  })

  it('v8-A 对话域纯粹化：被移出三项不得再出现在对话锚集合', () => {
    const chatModes = new Set<string>(DOMAIN_ENDPOINT_MODES_CHAT)
    for (const mode of ['images_json', 'audio_transcription_json', 'realtime_session'] as const) {
      expect(chatModes.has(mode), `v8-A 后 ${mode} 不得再出现在对话锚集合`).toBe(false)
    }
    const audioModes = new Set<string>(DOMAIN_ENDPOINT_MODES_AUDIO)
    expect(audioModes.has('audio_transcription_json')).toBe(true)
    expect(audioModes.has('realtime_session')).toBe(true)
  })

  it('向量/重排拆分：embeddings_json / rerank_json 不得再出现在对话锚集合', () => {
    const chatModes = new Set<string>(DOMAIN_ENDPOINT_MODES_CHAT)
    for (const mode of ['embeddings_json', 'rerank_json'] as const) {
      expect(chatModes.has(mode), `拆分后 ${mode} 不得再出现在对话锚集合`).toBe(false)
    }
  })
})

describe('deriveCapabilityDomain 推导规则（ruleVersion=2）', () => {
  it.each([
    {
      name: '纯对话：chat_json/chat_sse 命中对话 modes，归 chat（规则⑤前置命中）',
      modes: ['chat_json', 'chat_sse'],
      expected: 'chat'
    },
    {
      name: '纯对话：messages_json 单值亦归 chat',
      modes: ['messages_json'],
      expected: 'chat'
    },
    {
      name: '对话辅助 modes：message_token_counting/count_tokens/embed_content 属对话锚集合',
      modes: ['count_tokens', 'embed_content', 'message_token_counting'],
      expected: 'chat'
    },
    {
      name: '向量/重排拆分：纯 embeddings_json 声明落 embedding 域（规则②）',
      modes: ['embeddings_json'],
      expected: 'embedding'
    },
    {
      name: '向量/重排拆分：纯 rerank_json 声明落 rerank 域（规则③）',
      modes: ['rerank_json'],
      expected: 'rerank'
    },
    {
      name: '向量/重排混合声明（无对话/媒体触发）：规则②③互斥，照 v1 落 chat（迁移失败清单人工处理）',
      modes: ['embeddings_json', 'rerank_json'],
      expected: 'chat'
    },
    {
      name: '混合声明：embeddings_json + 对话生成形态不拆域，归 chat（迁移失败清单人工处理）',
      modes: ['embeddings_json', 'chat_json', 'chat_sse'],
      expected: 'chat'
    },
    {
      name: '混合声明：rerank_json + 对话生成形态不拆域，归 chat',
      modes: ['rerank_json', 'responses_sse'],
      expected: 'chat'
    },
    {
      name: '混合声明：embeddings_json + 媒体触发值照 v1 落 chat（媒体分支排除新域 mode，与后端 DeriveDomain 同构）',
      modes: ['embeddings_json', 'images_json'],
      expected: 'chat'
    },
    {
      name: '混合声明：embeddings_json + audio_speech 照 v1 落 chat（媒体分支排除新域 mode）',
      modes: ['embeddings_json', 'audio_speech'],
      expected: 'chat'
    },
    {
      name: '混合声明：rerank_json + video_create 照 v1 落 chat（后端镜像钉值）',
      modes: ['rerank_json', 'video_create'],
      expected: 'chat'
    },
    {
      name: '三向混合（向量+重排+对话锚）落 chat',
      modes: ['embeddings_json', 'rerank_json', 'chat_sse'],
      expected: 'chat'
    },
    {
      name: 'v8-A 对话域纯粹化：只声明短转写/实时会话归音频域（不再是对话锚集成员）',
      modes: ['realtime_session', 'audio_transcription_json'],
      expected: 'audio'
    },
    {
      name: 'v8-A：短转写单值归音频域',
      modes: ['audio_transcription_json'],
      expected: 'audio'
    },
    {
      name: 'v8-A：实时会话单值归音频域',
      modes: ['realtime_session'],
      expected: 'audio'
    },
    {
      name: 'v8-A：对话 + 短转写混合仍归 chat（含对话 modes 即停）',
      modes: ['chat_json', 'audio_transcription_json'],
      expected: 'chat'
    },
    {
      name: 'volcengine 混合：对话 + 视频四值 + audio_speech 同声明，归 chat',
      modes: ['chat_json', 'chat_sse', 'video_create', 'video_get', 'video_content', 'video_cancel', 'audio_speech'],
      expected: 'chat'
    },
    {
      name: 'gemini+veo：generate_content/interactions + 视频四值，归 chat',
      modes: ['generate_content_json', 'generate_content_sse', 'interactions_json', 'interactions_sse', 'video_create', 'video_get', 'video_content', 'video_cancel'],
      expected: 'chat'
    },
    {
      name: '对话 modes 否决一切媒体规则：chat_json + 全量媒体值仍归 chat',
      modes: ['chat_json', 'images_json', 'audio_speech', 'audio_job_create', 'video_create'],
      expected: 'chat'
    },
    {
      name: 'minimax 纯媒体：视频四值 + audio_speech，规则②先于③命中，归 video',
      modes: ['video_create', 'video_get', 'video_content', 'video_cancel', 'audio_speech'],
      expected: 'video'
    },
    {
      name: '纯视频四值，归 video',
      modes: ['video_create', 'video_get', 'video_content', 'video_cancel'],
      expected: 'video'
    },
    {
      name: '长音频四值 + images_json（无对话、无视频触发、无 audio_speech），规则③先于④命中，归 audio',
      modes: ['audio_job_create', 'audio_job_get', 'audio_job_content', 'audio_job_cancel', 'images_json'],
      expected: 'audio'
    },
    {
      name: 'audio_speech 单值，归 audio',
      modes: ['audio_speech'],
      expected: 'audio'
    },
    {
      name: 'images_json 单值，归 image',
      modes: ['images_json'],
      expected: 'image'
    },
    {
      name: 'images_json + audio_speech（无视频），规则③先于④命中，归 audio',
      modes: ['images_json', 'audio_speech'],
      expected: 'audio'
    },
    {
      name: '空 modes：规则⑤兜底，归 chat',
      modes: [],
      expected: 'chat'
    },
    {
      name: '未知模式单值：不命中任何触发集合、不做通配符推断，归 chat',
      modes: ['totally_unknown_mode'],
      expected: 'chat'
    },
    {
      name: '全部未知模式（含 future_video_* 形态）：不自动视为媒体能力，归 chat',
      modes: ['future_video_export', 'future_audio_job_create'],
      expected: 'chat'
    },
    {
      name: '未知模式与已知视频值并存：已知值命中规则②，归 video',
      modes: ['video_create', 'future_video_export'],
      expected: 'video'
    },
    {
      name: '视频四值 + 长音频四值 + images_json（无对话）：按序命中即停，归 video',
      modes: ['video_create', 'video_get', 'video_content', 'video_cancel', 'audio_job_create', 'audio_job_get', 'audio_job_content', 'audio_job_cancel', 'images_json'],
      expected: 'video'
    }
  ])('$name', ({ modes, expected }) => {
    expect(deriveCapabilityDomain(modes)).toBe(expected)
  })
})

// ---- M2 允许集/默认集（五域退役后允许集/默认集仅 chat 持有；投影 connectorUsage 驱动创建墙） ----

// 夹具由显式 connector 投影经 buildConnectorProfiles 装配，取代已删除的
// FALLBACK_PROVIDERS（P5c2：连接器清单唯一来源是 registry 投影）。
const gptProfile = testProfileById(TEST_PROFILE_IDS.gpt)
const xaiProfile = testProfileById(TEST_PROFILE_IDS.xai)
const glmProfile = testProfileById(TEST_PROFILE_IDS.glmGeneral)
const deepseekProfile = testProfileById(TEST_PROFILE_IDS.deepseekOpenAI)
const anthropicProfile = testProfileById(TEST_PROFILE_IDS.anthropic)
const geminiNativeProfile = testProfileById(TEST_PROFILE_IDS.geminiNative)
const geminiOpenAIChatProfile = testProfileById(TEST_PROFILE_IDS.geminiOpenAIChat)
const minimaxProfile = testProfileById(TEST_PROFILE_IDS.minimax)
const minimaxChatOpenAIProfile = testProfileById(TEST_PROFILE_IDS.minimaxChatOpenAI)
const minimaxAnthropicProfile = testProfileById(TEST_PROFILE_IDS.minimaxAnthropic)
const volcengineProfile = testProfileById(TEST_PROFILE_IDS.volcengineArk)
const volcengineOpenSpeechProfile = testProfileById(TEST_PROFILE_IDS.volcengineOpenSpeech)
const qwenProfile = testProfileById(TEST_PROFILE_IDS.qwen)

describe('allowedEndpointModesFor：chat 域允许集 = 投影 chat modes ∩ 域锚集合', () => {
  it('gpt：chat×2 + responses×2（embeddings_json 已随向量域拆分退出 chat 域）', () => {
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: gptProfile })).toEqual([
      'chat_json',
      'chat_sse',
      'responses_json',
      'responses_sse'
    ])
  })

  it('anthropic：仅 messages 对 + token counting', () => {
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: anthropicProfile })).toEqual([
      'messages_json',
      'messages_sse',
      'message_token_counting'
    ])
  })

  it('deepseek / glm / xai / gemini OpenAI Chat：对话族内按投影词表收敛（2026-12-01 放宽批 + 后补 xAI 取证批后 deepseek / glm / xai 双面，Gemini OpenAI Chat 单面）', () => {
    const deepseekAllowed = allowedEndpointModesFor({ capabilityDomain: 'chat', profile: deepseekProfile })
    expect(deepseekAllowed).toEqual(['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])
    expect(deepseekAllowed).not.toContain('images_json')
    expect(deepseekAllowed).not.toContain('embeddings_json')
    expect(deepseekAllowed).not.toContain('rerank_json')
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: glmProfile })).toEqual([
      'chat_json',
      'chat_sse',
      'responses_json',
      'responses_sse'
    ])
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: xaiProfile })).toEqual([
      'chat_json',
      'chat_sse',
      'responses_json',
      'responses_sse'
    ])
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: geminiOpenAIChatProfile })).toEqual([
      'chat_json',
      'chat_sse'
    ])
    expect(endpointModesForProfile(geminiOpenAIChatProfile, 'chat')).toEqual(['chat_json', 'chat_sse'])
    expect(endpointModesForProfile(gptProfile, 'chat')).not.toContain('embeddings_json')
    expect(endpointModesForProfile(qwenProfile, 'chat')).not.toContain('rerank_json')
  })

  it('向量/重排独立域：声明面退役后允许集恒为空集', () => {
    for (const profile of [gptProfile, qwenProfile, glmProfile, volcengineProfile, xaiProfile, deepseekProfile, anthropicProfile, geminiNativeProfile, geminiOpenAIChatProfile, minimaxProfile]) {
      expect(allowedEndpointModesFor({ capabilityDomain: 'embedding', profile })).toEqual([])
      expect(allowedEndpointModesFor({ capabilityDomain: 'rerank', profile })).toEqual([])
    }
  })

  it('gemini native：generateContent/interactions/countTokens/embedContent，images_json 不在词表', () => {
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: geminiNativeProfile })).toEqual([
      'count_tokens',
      'embed_content',
      'generate_content_json',
      'generate_content_sse',
      'interactions_json',
      'interactions_sse'
    ])
  })

  it('minimax 媒体档纯媒体词表与 chat 域求交为空集（对话档独立）', () => {
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: minimaxProfile })).toEqual([])
  })

  it('minimax 对话档：OpenAI 双面 chat/responses、Anthropic 档 messages（2026-12-01 放宽批）', () => {
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: minimaxChatOpenAIProfile })).toEqual([
      'chat_json',
      'chat_sse',
      'responses_json',
      'responses_sse'
    ])
    expect((minimaxChatOpenAIProfile.protocolFaces ?? []).map((face) => face.code)).toEqual(['chat_completions', 'responses'])
    expect(minimaxChatOpenAIProfile.presetCode).toBe('minimax_openai_v1')
    expect(allowedEndpointModesFor({ capabilityDomain: 'chat', profile: minimaxAnthropicProfile })).toEqual([
      'messages_json',
      'messages_sse'
    ])
    expect((minimaxAnthropicProfile.protocolFaces ?? []).map((face) => face.code)).toEqual(['messages'])
    expect(minimaxAnthropicProfile.presetCode).toBe('minimax_anthropic_v1')
  })

  it('允许集是词表与域集合的子集：任何域结果都不含词表外值', () => {
    const profiles = [gptProfile, xaiProfile, glmProfile, deepseekProfile, anthropicProfile, geminiNativeProfile, geminiOpenAIChatProfile, minimaxProfile, volcengineProfile, qwenProfile]
    const vocabulary = new Set<string>(allAccountEndpointModes)
    for (const profile of profiles) {
      for (const domain of ACCOUNT_CAPABILITY_DOMAINS) {
        for (const mode of allowedEndpointModesFor({ capabilityDomain: domain, profile })) {
          expect(vocabulary.has(mode), `${profile.providerCode}/${profile.id} 域 ${domain} 出现词表外值 ${mode}`).toBe(true)
        }
      }
    }
  })
})

describe('allowedEndpointModesFor：媒体域声明面退役（允许集恒空）', () => {
  const mediaProfiles = [gptProfile, xaiProfile, glmProfile, geminiNativeProfile, minimaxProfile, volcengineProfile, volcengineOpenSpeechProfile, qwenProfile, deepseekProfile, anthropicProfile, geminiOpenAIChatProfile]

  it('媒体域（video/audio/image）任何供应商×协议都返回空集', () => {
    for (const profile of mediaProfiles) {
      expect(allowedEndpointModesFor({ capabilityDomain: 'video', profile })).toEqual([])
      expect(allowedEndpointModesFor({ capabilityDomain: 'audio', profile })).toEqual([])
      expect(allowedEndpointModesFor({ capabilityDomain: 'image', profile })).toEqual([])
    }
  })
})

describe('defaultEndpointModesForCapabilityDomain：默认集按域收窄', () => {
  it('chat 域默认集与 defaultEndpointModesForAccount 逐项一致（BUG-0323 根治 I3 新口径）', () => {
    const cases: AccountProviderProfileLike[] = [
      gptProfile,
      glmProfile,
      anthropicProfile,
      geminiNativeProfile,
      minimaxProfile
    ]
    for (const profile of cases) {
      expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: 'chat', profile }))
        .toEqual(defaultEndpointModesForAccount({ profile }))
    }
  })

  it('chat 域默认集：xai / 火山方舟 / qwen 为 Chat + Responses；Gemini OpenAI Chat 落基础对话对', () => {
    expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: 'chat', profile: xaiProfile }))
      .toEqual(['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])
    expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: 'chat', profile: geminiOpenAIChatProfile }))
      .toEqual(['chat_json', 'chat_sse'])
    expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: 'chat', profile: volcengineProfile }))
      .toEqual(['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])
    expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: 'chat', profile: qwenProfile }))
      .toEqual(['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])
  })

  it('五域退役：五域默认集恒为空集（创建不播种声明集）', () => {
    for (const profile of [gptProfile, qwenProfile, glmProfile, volcengineProfile, volcengineOpenSpeechProfile, xaiProfile, geminiNativeProfile, minimaxProfile]) {
      for (const domain of ['video', 'audio', 'image', 'embedding', 'rerank'] as const) {
        expect(defaultEndpointModesForCapabilityDomain({ capabilityDomain: domain, profile })).toEqual([])
      }
    }
  })
})

describe('媒体生命周期定案（v7）辅助语义', () => {
  it('health_check_endpoint_mode 默认落值为纯域常量：image→images_json、audio→audio_speech（含 qwen 长音频）、video→video_create、embedding→embeddings_json、rerank→rerank_json、chat→chat_sse（流式优先）', () => {
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'image' })).toBe('images_json')
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'audio' })).toBe('audio_speech')
    // 2026-11-21 白名单扩展后 audio_job_create 已是合法记录值，但域默认仍是
    // audio_speech；存量合法记录值（如旧 qwen 音频 audio_job_create）由编辑
    // 装载原样保留，不在前端强制归位（五域退役设计 §5）。
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'audio' })).not.toBe('audio_job_create')
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'video' })).toBe('video_create')
    // 向量/重排域默认检查形态 = 域 lane 单值（设计 §7）。
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'embedding' })).toBe('embeddings_json')
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'rerank' })).toBe('rerank_json')
    expect(defaultHealthCheckEndpointModeForCapabilityDomain({ capabilityDomain: 'chat' })).toBe('chat_sse')
  })

  it('五域退役：声明集配置面判定仅 chat 为真，undefined 视作 chat', () => {
    expect(capabilityDomainSupportsDeclaration('chat')).toBe(true)
    expect(capabilityDomainSupportsDeclaration(undefined)).toBe(true)
    for (const domain of ['video', 'audio', 'image', 'embedding', 'rerank'] as const) {
      expect(capabilityDomainSupportsDeclaration(domain)).toBe(false)
    }
  })

  it('新建表单默认 status：2026-11-21 起全部能力域统一 pending_test', () => {
    for (const domain of ACCOUNT_CAPABILITY_DOMAINS) {
      expect(defaultStatusForCapabilityDomain(domain)).toBe('pending_test')
    }
  })

  it('媒体域判定与目录协议 token 词表（向量/重排为文本域，非媒体）', () => {
    expect(capabilityDomainIsMedia('chat')).toBe(false)
    expect(capabilityDomainIsMedia('embedding')).toBe(false)
    expect(capabilityDomainIsMedia('rerank')).toBe(false)
    expect(capabilityDomainIsMedia(undefined)).toBe(false)
    for (const domain of ['video', 'audio', 'image'] as const) {
      expect(capabilityDomainIsMedia(domain)).toBe(true)
    }
    expect(mediaDomainModelProtocolTokens('video')).toEqual(['video'])
    expect(mediaDomainModelProtocolTokens('audio')).toEqual(['audio_speech', 'audio_transcription', 'realtime'])
    expect(mediaDomainModelProtocolTokens('image')).toEqual(['images'])
    expect(mediaDomainModelProtocolTokens('embedding')).toEqual(['embeddings'])
    expect(mediaDomainModelProtocolTokens('rerank')).toEqual(['rerank'])
    expect(mediaDomainModelProtocolTokens('chat')).toEqual([])
  })

  it('v8-C 域→目录 mode 白名单：六域取值与目录词表七值对齐，向量/重排独立成域', () => {
    expect(DOMAIN_MODEL_MODES.chat).toEqual(['chat', 'responses'])
    expect(DOMAIN_MODEL_MODES.embedding).toEqual(['embedding'])
    expect(DOMAIN_MODEL_MODES.rerank).toEqual(['rerank'])
    expect(DOMAIN_MODEL_MODES.video).toEqual(['video'])
    expect(DOMAIN_MODEL_MODES.audio).toEqual(['audio'])
    expect(DOMAIN_MODEL_MODES.image).toEqual(['image_generation'])
    // 六域 mode 值互不相交，且全部落在目录 mode 词表内（embedding/rerank 已随
    // 2026-11-21 拆分移出对话域，各自独立白名单）；词表与服务端
    // ProviderCatalogModeValues 同源。
    const domainModes = ACCOUNT_CAPABILITY_DOMAINS.flatMap((domain) => [...DOMAIN_MODEL_MODES[domain]])
    expect(new Set(domainModes).size).toBe(domainModes.length)
    const catalogModeValues = ['chat', 'responses', 'embedding', 'rerank', 'audio', 'video', 'image_generation']
    for (const mode of domainModes) {
      expect(catalogModeValues).toContain(mode)
    }
  })
})

describe('preferredMediaDomainProviderCode：媒体域新建默认供应商收敛（v8-D）', () => {
  const providerByCode = (code: string, overrides: Partial<ProviderDefinition> = {}): ProviderDefinition => ({
    ...testProviderByCode(code),
    ...overrides
  })

  it('video 域：清单序里首个「启用 + 域矩阵放行 + 有在售目录」的供应商胜出', () => {
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [providerByCode('gpt'), providerByCode('glm')],
      providerCodesWithDomainModels: new Set(['gpt', 'glm'])
    })).toBe('gpt')
    // gpt 无货（sora-2/sora-2-pro 已下线场景）→ 收敛到 glm。
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [providerByCode('gpt'), providerByCode('glm')],
      providerCodesWithDomainModels: new Set(['glm'])
    })).toBe('glm')
  })

  it('禁用供应商跳过；全无货返回 undefined（调用方保持既有默认值，不做异步改选）', () => {
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [providerByCode('gpt', { enabled: false }), providerByCode('glm')],
      providerCodesWithDomainModels: new Set(['gpt', 'glm'])
    })).toBe('glm')
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [providerByCode('gpt')],
      providerCodesWithDomainModels: new Set(['glm', 'qwen'])
    })).toBeUndefined()
  })

  it('chat 与向量/重排文本域不适用（文本域供应商清单同 chat 路径，不做媒体收敛）；gemini 仅 native 档案放行', () => {
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'chat',
      providers: [providerByCode('gpt')],
      providerCodesWithDomainModels: new Set(['gpt'])
    })).toBeUndefined()
    // 向量/重排域供应商清单不过滤（§8.2 文本域同 chat 路径）。
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'embedding',
      providers: [providerByCode('gpt')],
      providerCodesWithDomainModels: new Set(['gpt'])
    })).toBeUndefined()
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'rerank',
      providers: [providerByCode('qwen')],
      providerCodesWithDomainModels: new Set(['qwen'])
    })).toBeUndefined()
    // gemini OpenAI Chat 档案无媒体域（矩阵无行）：不参与媒体域收敛。
    const geminiOpenAIChat = providerByCode('gemini', { protocolProfiles: [geminiOpenAIChatProfile as never] })
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [geminiOpenAIChat],
      providerCodesWithDomainModels: new Set(['gemini'])
    })).toBeUndefined()
    // native 档案放行（Veo）。
    const geminiNative = providerByCode('gemini', { protocolProfiles: [geminiNativeProfile as never] })
    expect(preferredMediaDomainProviderCode({
      capabilityDomain: 'video',
      providers: [geminiNative],
      providerCodesWithDomainModels: new Set(['gemini'])
    })).toBe('gemini')
  })
})
