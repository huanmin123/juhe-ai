import type { AccountSupportedEndpointMode, ProviderDefinition } from '@/types/domain'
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
  MINIMAX_OPENAI_V1_PROFILE_ID,
  QWEN_OPENAI_V1_PROFILE_ID,
  VOLCENGINE_OPENAI_V1_PROFILE_ID,
  VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
  XAI_OPENAI_V1_PROFILE_ID
} from '@/shared/providerProtocol'
import {
  assembleProviderDefinition,
  buildConnectorProfiles,
  type AccountConnectorCatalogEntry
} from '../accountConnectorProviderDefinitions'
import type { AccountCapabilityDomain } from '../accountCapabilityDomains'

// 测试夹具（P5c2）：显式 connector 投影 + 新装配纯函数构造 ProviderDefinition，
// 替代已删除的 FALLBACK_PROVIDERS。测试需要断言 registry 编码的允许组合，
// 因此夹具逐条列出被测事实；生产代码不得引用本文件（只在测试与回归脚本中使用）。

export interface TestConnectorInput {
  vendorCode: string
  presetCode: string
  /** preset 的历史档案 id；缺省沿用 preset 值（测试夹具便利，生产投影必填）。 */
  providerProfileId?: string
  accountType: string
  oauthType?: string
  domains: AccountCapabilityDomain[]
  chatEndpointModes?: AccountSupportedEndpointMode[]
  protocolSurfaceCode?: string
  defaultBaseUrl?: string
  displayName?: string
  /** 该 preset 是 vendor 的新建默认协议档案（生产投影每 vendor 恰一个）。 */
  defaultProtocolProfile?: boolean
}

export function testConnector(input: TestConnectorInput): AccountConnectorCatalogEntry {
  const oauthType = input.oauthType ?? ''
  return {
    connectorId: [input.vendorCode, input.accountType, oauthType, input.presetCode].filter(Boolean).join('.'),
    displayName: input.displayName ?? `${input.vendorCode} · ${input.presetCode} · ${input.accountType}`,
    vendorCode: input.vendorCode,
    accountType: input.accountType,
    oauthType,
    presetCode: input.presetCode,
    providerProfileId: input.providerProfileId ?? input.presetCode,
    defaultProtocolProfile: input.defaultProtocolProfile ?? false,
    protocolSurfaceCode: input.protocolSurfaceCode ?? 'openai_v1',
    defaultBaseUrl: input.defaultBaseUrl ?? '',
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
    accountTypes: [],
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

let cachedTestProviders: ProviderDefinition[] | undefined

/** 九家真实厂商的投影夹具（与 registry 允许组合一致，仅覆盖被测事实）。 */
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
        providerProfileId: 'profile_gpt_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'audio', 'image', 'embedding'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        defaultBaseUrl: 'https://api.openai.com/v1'
      }),
      testConnector({
        vendorCode: 'gpt',
        presetCode: 'gpt_openai_v1',
        providerProfileId: 'profile_gpt_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'oauth',
        domains: ['chat'],
        chatEndpointModes: RESPONSES_PAIR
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
        providerProfileId: 'profile_xai_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'image'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        defaultBaseUrl: 'https://api.x.ai/v1'
      }),
      testConnector({
        vendorCode: 'xai',
        presetCode: 'xai_openai_v1',
        providerProfileId: 'profile_xai_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'oauth',
        domains: ['chat'],
        chatEndpointModes: RESPONSES_PAIR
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
        providerProfileId: 'profile_deepseek_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat'],
        chatEndpointModes: CHAT_AND_RESPONSES,
        defaultBaseUrl: 'https://api.deepseek.com/v1'
      }),
      testConnector({
        vendorCode: 'deepseek',
        presetCode: 'deepseek_anthropic_v1',
        providerProfileId: 'profile_deepseek_anthropic_v1',
        accountType: 'api_key',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
        protocolSurfaceCode: 'anthropic_v1',
        defaultBaseUrl: 'https://api.deepseek.com/anthropic/v1'
      })
    ]
  })
  const anthropic = testProvider({
    code: 'anthropic',
    name: 'Anthropic',
    baseUrl: 'https://api.anthropic.com/v1',
    connectors: ['api_key', 'oauth'].map((accountType) => testConnector({
      vendorCode: 'anthropic',
      presetCode: 'anthropic_v1',
      providerProfileId: 'profile_anthropic_anthropic_v1',
      defaultProtocolProfile: true,
      accountType,
      domains: ['chat'],
      chatEndpointModes: MESSAGES_MODES,
      protocolSurfaceCode: 'anthropic_v1',
      defaultBaseUrl: 'https://api.anthropic.com/v1'
    }))
  })
  const gemini = testProvider({
    code: 'gemini',
    name: 'Google Gemini',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta',
    connectors: [
      testConnector({
        vendorCode: 'gemini',
        presetCode: 'gemini_openai_chat_v1beta',
        providerProfileId: 'profile_gemini_openai_chat_v1beta',
        accountType: 'api_key',
        domains: ['chat'],
        chatEndpointModes: CHAT_PAIR,
        defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai'
      }),
      testConnector({
        vendorCode: 'gemini',
        presetCode: 'gemini_native_v1beta',
        providerProfileId: 'profile_gemini_native_v1beta',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: [
          'count_tokens',
          'embed_content',
          'generate_content_json',
          'generate_content_sse',
          'interactions_json',
          'interactions_sse'
        ],
        protocolSurfaceCode: 'gemini_v1beta',
        defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta'
      }),
      ...['code_assist', 'google_one', 'ai_studio'].map((oauthType) => testConnector({
        vendorCode: 'gemini',
        presetCode: 'gemini_native_v1beta',
        providerProfileId: 'profile_gemini_native_v1beta',
        defaultProtocolProfile: true,
        accountType: 'google_oauth',
        oauthType,
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: [
          'count_tokens',
          'embed_content',
          'generate_content_json',
          'generate_content_sse',
          'interactions_json',
          'interactions_sse'
        ],
        protocolSurfaceCode: 'gemini_v1beta'
      }))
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
        providerProfileId: 'profile_glm_general_openai_v1',
        accountType: 'api_key',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: CHAT_PAIR,
        defaultBaseUrl: 'https://open.bigmodel.cn/api/paas/v4'
      }),
      testConnector({
        vendorCode: 'glm',
        presetCode: 'glm_coding_openai_v1',
        providerProfileId: 'profile_glm_coding_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'audio'],
        chatEndpointModes: CHAT_PAIR,
        defaultBaseUrl: 'https://open.bigmodel.cn/api/coding/paas/v4'
      }),
      testConnector({
        vendorCode: 'glm',
        presetCode: 'glm_coding_anthropic_v1',
        providerProfileId: 'profile_glm_coding_anthropic_v1',
        accountType: 'api_key',
        domains: ['chat'],
        chatEndpointModes: ['messages_json', 'messages_sse'],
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
        presetCode: 'minimax_media',
        providerProfileId: 'profile_minimax_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['video', 'audio'],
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
        providerProfileId: 'profile_volcengine_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'image'],
        chatEndpointModes: CHAT_PAIR,
        defaultBaseUrl: 'https://ark.cn-beijing.volces.com/api/v3'
      }),
      testConnector({
        vendorCode: 'volcengine',
        presetCode: 'volcengine_openspeech',
        providerProfileId: 'profile_volcengine_openspeech_v1',
        accountType: 'api_key',
        domains: ['audio'],
        protocolSurfaceCode: '',
        defaultBaseUrl: 'https://openspeech.bytedance.com'
      })
    ]
  })
  const qwen = testProvider({
    code: 'qwen',
    name: '通义千问',
    baseUrl: 'https://dashscope.aliyuncs.com',
    connectors: [
      testConnector({
        vendorCode: 'qwen',
        presetCode: 'qwen_dashscope',
        providerProfileId: 'profile_qwen_openai_v1',
        defaultProtocolProfile: true,
        accountType: 'api_key',
        domains: ['chat', 'video', 'audio', 'embedding', 'rerank'],
        chatEndpointModes: CHAT_PAIR,
        defaultBaseUrl: 'https://dashscope.aliyuncs.com'
      })
    ]
  })
  return [gpt, xai, anthropic, gemini, deepseek, glm, minimax, volcengine, qwen]
}

export function testProviderByCode(code: string): ProviderDefinition {
  const provider = testProviderDefinitions().find((item) => item.code === code)
  if (!provider) throw new Error(`测试夹具缺少供应商 ${code}`)
  return provider
}

/** 档案 id → 夹具档案（测试按 id 取 profile 时使用）。 */
export function testProfileById(id: string) {
  for (const provider of testProviderDefinitions()) {
    const profile = provider.protocolProfiles.find((item) => item.id === id)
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
  volcengineArk: VOLCENGINE_OPENAI_V1_PROFILE_ID,
  volcengineOpenSpeech: VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
  qwen: QWEN_OPENAI_V1_PROFILE_ID
} as const
