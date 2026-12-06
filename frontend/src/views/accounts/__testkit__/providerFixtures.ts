import type { AccountSupportedEndpointMode, ProviderDefinition } from '@/types/domain'
import type { AccountProtocolFamily } from '@/types/domain'
import {
  ANTHROPIC_ANTHROPIC_V1_PROFILE_ID,
  DEEPSEEK_ANTHROPIC_V1_PROFILE_ID,
  DEEPSEEK_OPENAI_V1_PROFILE_ID,
  GEMINI_NATIVE_V1BETA_PROFILE_ID,
  GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
  GLM_CODING_ANTHROPIC_V1_PROFILE_ID,
  GLM_CODING_OPENAI_V1_PROFILE_ID,
  GLM_GENERAL_OPENAI_V1_PROFILE_ID,
  GPT_OPENAI_V1_PROFILE_ID,
  MINIMAX_ANTHROPIC_V1_PROFILE_ID,
  MINIMAX_CHAT_OPENAI_V1_PROFILE_ID,
  MINIMAX_OPENAI_V1_PROFILE_ID,
  MOONSHOT_ANTHROPIC_V1_PROFILE_ID,
  MOONSHOT_OPENAI_V1_PROFILE_ID,
  QWEN_OPENAI_V1_PROFILE_ID,
  VOLCENGINE_OPENAI_V1_PROFILE_ID,
  VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
  XAI_OPENAI_V1_PROFILE_ID
} from '@/shared/providerProtocol'
import {
  assembleProviderDefinition,
  type AccountConnectorCatalogEntry
} from '../accountConnectorProviderDefinitions'
import type { AccountCapabilityDomain } from '../accountCapabilityDomains'
import type { ConnectorProtocolFace } from '@/api/domains/connectorOptions'

// 测试夹具（P5c2）：显式 connector 投影 + 新装配纯函数构造 ProviderDefinition，
// 替代已删除的 FALLBACK_PROVIDERS。测试需要断言 registry 编码的允许组合，
// 因此夹具逐条列出被测事实；生产代码不得引用本文件（只在测试与回归脚本中使用）。

export interface TestConnectorInput {
  vendorCode: string
  presetCode: string
  protocolFamily?: AccountProtocolFamily
  domains: AccountCapabilityDomain[]
  chatEndpointModes?: AccountSupportedEndpointMode[]
  protocolSurfaceCode?: string
  defaultBaseUrl?: string
  /** 按域缺省 Base URL（生产合并器按域投影累积；未给的域回落 defaultBaseUrl）。 */
  domainDefaultBaseUrls?: Partial<Record<AccountCapabilityDomain, string>>
  displayName?: string
  /** 该 preset 是 vendor 的新建默认协议档案（生产投影每 vendor 恰一个）。 */
  defaultProtocolProfile?: boolean
  /** chat 域协议面声明（生产投影同序；五域连接器恒空）。 */
  protocolFaces?: ConnectorProtocolFace[]
}

export function testConnector(input: TestConnectorInput): AccountConnectorCatalogEntry {
  return {
    connectorId: `${input.vendorCode}.${input.presetCode}`,
    displayName: input.displayName ?? `${input.vendorCode} · ${input.presetCode}`,
    vendorCode: input.vendorCode,
    protocolFamily: input.protocolFamily ?? 'openai',
    presetCode: input.presetCode,
    defaultProtocolProfile: input.defaultProtocolProfile ?? false,
    protocolSurfaceCode: input.protocolSurfaceCode ?? 'openai_v1',
    protocolFaces: [...(input.protocolFaces ?? [])],
    defaultBaseUrl: input.defaultBaseUrl ?? '',
    domainDefaultBaseUrls: { ...(input.domainDefaultBaseUrls ?? {}) },
    domains: [...input.domains],
    chatEndpointModes: [...(input.chatEndpointModes ?? [])]
  }
}

export function testProvider(input: {
  code: string
  name?: string
  connectors: AccountConnectorCatalogEntry[]
  enabled?: boolean
  defaultHealthCheckModel?: string
  defaultSupportedModels?: string[]
  baseUrl?: string
  peakWindows?: ProviderDefinition['peakWindows']
}): ProviderDefinition {
  const provider: ProviderDefinition = {
    id: input.code,
    code: input.code,
    name: input.name ?? input.code,
    enabled: input.enabled ?? true,
    defaultProtocolProfileId: '',
    protocolCode: '',
    protocolVersion: '',
    baseUrl: input.baseUrl ?? '',
    defaultHealthCheckModel: input.defaultHealthCheckModel ?? '',
    defaultSupportedModels: input.defaultSupportedModels ?? [],
    capabilities: [],
    peakWindows: input.peakWindows,
    protocolProfiles: []
  }
  // 直接用生产装配函数，避免夹具另写默认档案/档案能力规则。
  return assembleProviderDefinition(provider, input.connectors)
}

const CHAT_PAIR: AccountSupportedEndpointMode[] = ['chat_json', 'chat_sse']
const RESPONSES_PAIR: AccountSupportedEndpointMode[] = ['responses_json', 'responses_sse']
const CHAT_AND_RESPONSES: AccountSupportedEndpointMode[] = [...CHAT_PAIR, ...RESPONSES_PAIR]
const MESSAGES_MODES: AccountSupportedEndpointMode[] = ['messages_json', 'messages_sse', 'message_token_counting']
const GEMINI_NATIVE_MODES: AccountSupportedEndpointMode[] = [
  'count_tokens',
  'embed_content',
  'generate_content_json',
  'generate_content_sse',
  'interactions_json',
  'interactions_sse'
]

// registry 面声明表的夹具镜像（chat 域，2026-12-01 官方文档放宽批 + 后补 xAI
// 取证批后：gemini OpenAI Chat 单面，gpt / xai / deepseek / glm / qwen / 火山方舟 /
// Kimi / minimax OpenAI 双面，minimax Anthropic 单面）；五域连接器不声明账户级面。
const FACE_CHAT: ConnectorProtocolFace = { code: 'chat_completions', label: 'Chat Completions' }
const FACE_RESPONSES: ConnectorProtocolFace = { code: 'responses', label: 'Responses' }
const FACE_MESSAGES: ConnectorProtocolFace = { code: 'messages', label: 'Messages' }
const FACE_GEMINI: ConnectorProtocolFace = { code: 'generate_content', label: 'Gemini GenerateContent' }

let cachedTestProviders: ProviderDefinition[] | undefined

/** 十家真实厂商的投影夹具（与 registry 允许组合一致，仅覆盖被测事实）。 */
export function testProviderDefinitions(): ProviderDefinition[] {
  cachedTestProviders ??= buildTestProviderDefinitions()
  return cachedTestProviders
}

function buildTestProviderDefinitions(): ProviderDefinition[] {
  const gpt = testProvider({
    code: 'gpt',
    name: 'GPT',
    baseUrl: 'https://api.openai.com/v1',
    defaultHealthCheckModel: '',
    connectors: [
      testConnector({
        vendorCode: 'gpt',
        presetCode: 'gpt_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'audio', 'image', 'embedding'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://api.openai.com/v1'
      })
    ]
  })
  const xai = testProvider({
    code: 'xai',
    name: 'xAI / Grok',
    baseUrl: 'https://api.x.ai/v1',
    connectors: [
      testConnector({
        vendorCode: 'xai',
        presetCode: 'xai_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'image'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://api.x.ai/v1'
      })
    ]
  })
  const deepseek = testProvider({
    code: 'deepseek',
    name: 'DeepSeek',
    baseUrl: 'https://api.deepseek.com/v1',
    connectors: [
      testConnector({
        vendorCode: 'deepseek',
        presetCode: 'deepseek_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://api.deepseek.com/v1'
      }),
      testConnector({
        vendorCode: 'deepseek',
        presetCode: 'deepseek_anthropic_v1',
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://api.deepseek.com/anthropic/v1'
      })
    ]
  })
  const anthropic = testProvider({
    code: 'anthropic',
    name: 'Anthropic',
    baseUrl: 'https://api.anthropic.com/v1',
    connectors: [
      testConnector({
        vendorCode: 'anthropic',
        presetCode: 'anthropic_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: MESSAGES_MODES,
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://api.anthropic.com/v1'
      })
    ]
  })
  const gemini = testProvider({
    code: 'gemini',
    name: 'Google Gemini',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta',
    connectors: [
      testConnector({
        vendorCode: 'gemini',
        presetCode: 'gemini_openai_chat_v1beta',
        protocolFamily: 'openai',
        domains: ['chat'],
        chatEndpointModes: CHAT_PAIR,
        protocolFaces: [FACE_CHAT],
        defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai'
      }),
      testConnector({
        vendorCode: 'gemini',
        presetCode: 'gemini_native_v1beta',
        defaultProtocolProfile: true,
        protocolFamily: 'gemini',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: GEMINI_NATIVE_MODES,
        protocolFaces: [FACE_GEMINI],
        protocolSurfaceCode: 'gemini_v1beta',
        defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta'
      })
    ]
  })
  const glm = testProvider({
    code: 'glm',
    name: '智谱 GLM',
    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
    connectors: [
      testConnector({
        vendorCode: 'glm',
        presetCode: 'glm_general_openai_v1',
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://open.bigmodel.cn/api/paas/v4'
      }),
      testConnector({
        vendorCode: 'glm',
        presetCode: 'glm_coding_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: CHAT_PAIR,
        protocolFaces: [FACE_CHAT],
        defaultBaseUrl: 'https://open.bigmodel.cn/api/coding/paas/v4'
      }),
      testConnector({
        vendorCode: 'glm',
        presetCode: 'glm_coding_anthropic_v1',
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://open.bigmodel.cn/api/anthropic/v1'
      })
    ]
  })
  const minimax = testProvider({
    code: 'minimax',
    name: 'MiniMax',
    baseUrl: 'https://api.minimax.chat/v1',
    defaultHealthCheckModel: 'MiniMax-M3',
    connectors: [
      testConnector({
        vendorCode: 'minimax',
        presetCode: 'minimax_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://api.minimax.cn/v1'
      }),
      testConnector({
        vendorCode: 'minimax',
        presetCode: 'minimax_anthropic_v1',
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://api.minimax.cn/anthropic/v1'
      }),
      testConnector({
        vendorCode: 'minimax',
        presetCode: 'minimax_media',
        protocolFamily: 'media',
        domains: ['video', 'audio'],
        protocolSurfaceCode: '',
        defaultBaseUrl: 'https://api.minimax.chat/v1'
      })
    ]
  })
  const volcengine = testProvider({
    code: 'volcengine',
    name: '火山引擎',
    baseUrl: 'https://ark.cn-beijing.volces.com/api/v3',
    connectors: [
      testConnector({
        vendorCode: 'volcengine',
        presetCode: 'volcengine_ark',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'image'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://ark.cn-beijing.volces.com/api/v3'
      }),
      testConnector({
        vendorCode: 'volcengine',
        presetCode: 'volcengine_openspeech',
        protocolFamily: 'media',
        domains: ['audio'],
        protocolSurfaceCode: '',
        defaultBaseUrl: 'https://openspeech.bytedance.com'
      })
    ]
  })
  const qwen = testProvider({
    code: 'qwen',
    name: '通义千问',
    baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    connectors: [
      testConnector({
        vendorCode: 'qwen',
        presetCode: 'qwen_dashscope',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'audio', 'embedding', 'rerank'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
        // 按域缺省与生产投影同构：chat/embedding 为 compatible-mode 根
        // （defaultBaseUrl 首域值，不另写 map），视频/音频/重排为 api/v1 根。
        domainDefaultBaseUrls: {
          video: 'https://dashscope.aliyuncs.com/api/v1',
          audio: 'https://dashscope.aliyuncs.com/api/v1',
          rerank: 'https://dashscope.aliyuncs.com/api/v1'
        }
      })
    ]
  })
  const moonshot = testProvider({
    code: 'moonshot',
    name: 'Kimi',
    baseUrl: 'https://api.moonshot.cn/v1',
    connectors: [
      testConnector({
        vendorCode: 'moonshot',
        presetCode: 'moonshot_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES],
        defaultBaseUrl: 'https://api.moonshot.cn/v1'
      }),
      testConnector({
        vendorCode: 'moonshot',
        presetCode: 'moonshot_anthropic_v1',
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://api.moonshot.cn/anthropic/v1'
      })
    ]
  })
  return [gpt, xai, anthropic, gemini, deepseek, glm, minimax, volcengine, qwen, moonshot]
}

/**
 * 通用中转（generic）投影夹具（2026-12-02 账户去供应商化）：三档 preset
 * （openai 承接六域、anthropic/gemini 仅 chat），与 registry 组合一致。
 * 生产环境该 vendor 不在 `/providers/*` 清单内，由账户表单从投影补壳；
 * 测试直接把壳放进 providers 列表即可。
 */
export function testGenericProvider(): ProviderDefinition {
  return testProvider({
    code: 'generic',
    name: '通用中转',
    connectors: [
      testConnector({
        vendorCode: 'generic',
        presetCode: 'generic_openai_v1',
        defaultProtocolProfile: true,
        protocolFamily: 'openai',
        domains: ['chat', 'video', 'audio', 'image', 'embedding', 'rerank'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        protocolFaces: [FACE_CHAT, FACE_RESPONSES]
      }),
      testConnector({
        vendorCode: 'generic',
        presetCode: 'generic_anthropic_v1',
        protocolFamily: 'anthropic',
        domains: ['chat'],
        chatEndpointModes: MESSAGES_MODES,
        protocolFaces: [FACE_MESSAGES],
        protocolSurfaceCode: 'anthropic_v1'
      }),
      testConnector({
        vendorCode: 'generic',
        presetCode: 'generic_gemini_v1beta',
        protocolFamily: 'gemini',
        domains: ['chat'],
        chatEndpointModes: GEMINI_NATIVE_MODES,
        protocolFaces: [FACE_GEMINI],
        protocolSurfaceCode: 'gemini_v1beta'
      })
    ]
  })
}

export function testProviderByCode(code: string): ProviderDefinition {
  const provider = testProviderDefinitions().find((item) => item.code === code)
  if (!provider) throw new Error(`测试夹具缺少供应商 ${code}`)
  return provider
}

/** 档案 id → 夹具档案（测试按 id 取 profile 时使用）。 */
export function testProfileById(id: string) {
  for (const provider of testProviderDefinitions()) {
    const profile = provider.protocolProfiles.find((item) => item.id === id || item.presetCode === id)
    if (profile) return profile
  }
  // 历史 profile_* 常量与 preset 名的兼容映射（详情接口仍返回 profile_* 身份，
  // 夹具按 preset 建档；测试复用同一批常量时不重复维护两份清单）。
  const presetAlias: Record<string, string> = {
    profile_anthropic_anthropic_v1: 'anthropic_v1',
    profile_minimax_openai_v1: 'minimax_media',
    profile_minimax_chat_openai_v1: 'minimax_openai_v1',
    profile_minimax_anthropic_v1: 'minimax_anthropic_v1',
    profile_volcengine_openspeech_v1: 'volcengine_openspeech',
    profile_volcengine_openai_v1: 'volcengine_ark',
    profile_qwen_openai_v1: 'qwen_dashscope'
  }
  const candidate = presetAlias[id] ?? id.replace(/^profile_/, '')
  for (const provider of testProviderDefinitions()) {
    const profile = provider.protocolProfiles.find((item) => item.presetCode === candidate)
    if (profile) return profile
  }
  throw new Error(`测试夹具缺少档案 ${id}`)
}

/** 常用档案 id 常量再导出，避免测试文件重复拼字面量。 */
export const TEST_PROFILE_IDS = {
  gpt: GPT_OPENAI_V1_PROFILE_ID,
  xai: XAI_OPENAI_V1_PROFILE_ID,
  deepseekOpenAI: DEEPSEEK_OPENAI_V1_PROFILE_ID,
  deepseekAnthropic: DEEPSEEK_ANTHROPIC_V1_PROFILE_ID,
  anthropic: ANTHROPIC_ANTHROPIC_V1_PROFILE_ID,
  geminiNative: GEMINI_NATIVE_V1BETA_PROFILE_ID,
  geminiOpenAIChat: GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
  glmGeneral: GLM_GENERAL_OPENAI_V1_PROFILE_ID,
  glmCodingOpenAI: GLM_CODING_OPENAI_V1_PROFILE_ID,
  glmCodingAnthropic: GLM_CODING_ANTHROPIC_V1_PROFILE_ID,
  minimax: MINIMAX_OPENAI_V1_PROFILE_ID,
  minimaxChatOpenAI: MINIMAX_CHAT_OPENAI_V1_PROFILE_ID,
  minimaxAnthropic: MINIMAX_ANTHROPIC_V1_PROFILE_ID,
  volcengineArk: VOLCENGINE_OPENAI_V1_PROFILE_ID,
  volcengineOpenSpeech: VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
  qwen: QWEN_OPENAI_V1_PROFILE_ID,
  moonshotOpenAI: MOONSHOT_OPENAI_V1_PROFILE_ID,
  moonshotAnthropic: MOONSHOT_ANTHROPIC_V1_PROFILE_ID
} as const
