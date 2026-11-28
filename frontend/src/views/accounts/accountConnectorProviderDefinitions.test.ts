import { beforeEach, describe, expect, it, vi } from 'vitest'

const { listMock } = vi.hoisted(() => ({
  listMock: vi.fn<(domain: string) => Promise<unknown[]>>()
}))

vi.mock('@/api/client', () => ({
  api: { connectorOptions: { list: listMock } }
}))

import type { ProviderDefinition } from '@/types/domain'
import {
  assembleProviderDefinition,
  buildConnectorProfiles,
  enrichProviderDefinitionsWithConnectors,
  loadAccountConnectorCatalog,
  resetAccountConnectorCatalogCache,
  type AccountConnectorCatalogEntry
} from './accountConnectorProviderDefinitions'
import { testConnector, testProvider } from './__testkit__/providerFixtures'

function provider(overrides: Partial<ProviderDefinition> = {}): ProviderDefinition {
  return {
    id: 'gpt',
    code: 'gpt',
    name: 'GPT',
    enabled: true,
    defaultProtocolProfileId: '',
    protocolCode: '',
    protocolVersion: '',
    baseUrl: '',
    defaultHealthCheckModel: 'gpt-health',
    defaultSupportedModels: ['gpt-5'],
    accountTypes: [],
    capabilities: [],
    protocolProfiles: [],
    ...overrides
  }
}

function projectionRow(domain: string, overrides: Record<string, unknown> = {}) {
  return {
    connectorId: `gpt.api_key.gpt_openai_v1`,
    displayName: 'GPT · OpenAI v1 · API Key',
    domains: ['chat', 'video', 'audio', 'image', 'embedding'],
    vendorCode: 'gpt',
    driverCode: 'gpt',
    accountType: 'api_key',
    oauthType: '',
    protocolProfileId: 'gpt_openai_v1',
    providerProtocolProfileId: 'profile_gpt_openai_v1',
    defaultProtocolProfile: true,
    protocolSurfaceCode: 'openai_v1',
    credentialFields: [],
    defaultBaseUrl: 'https://api.openai.com/v1',
    oauth: null,
    defaultSupportedModels: [],
    endpointModeCombos: domain === 'chat'
      ? ['chat_json', 'chat_sse', 'responses_json', 'responses_sse', 'embeddings_json']
      : [],
    ...overrides
  }
}

beforeEach(() => {
  resetAccountConnectorCatalogCache()
  listMock.mockReset()
})

describe('loadAccountConnectorCatalog：六域并行读取与按 connectorId 合并', () => {
  it('domains 取并集、chatEndpointModes 只取 chat 域且投影值原样保留', async () => {
    listMock.mockImplementation(async (domain) => [projectionRow(domain)])
    const catalog = await loadAccountConnectorCatalog()
    expect(listMock).toHaveBeenCalledTimes(6)
    expect(catalog).toHaveLength(1)
    expect(catalog[0].domains).toEqual(['chat', 'video', 'audio', 'image', 'embedding'])
    // registry 是唯一词表来源：投影返回的 mode 不做二次过滤（误投影属 registry
    // 数据缺陷，前端不得静默丢弃能力来掩盖）；非 chat 域不贡献任何 mode。
    expect(catalog[0].chatEndpointModes).toEqual([
      'chat_json', 'chat_sse', 'responses_json', 'responses_sse', 'embeddings_json'
    ])
  })

  it('成功结果缓存；失败不缓存（下一次调用重新请求）', async () => {
    listMock.mockResolvedValue([projectionRow('chat')])
    const first = await loadAccountConnectorCatalog()
    const second = await loadAccountConnectorCatalog()
    expect(second).toBe(first)
    expect(listMock).toHaveBeenCalledTimes(6)

    resetAccountConnectorCatalogCache()
    listMock.mockRejectedValue(new Error('network'))
    await expect(loadAccountConnectorCatalog()).rejects.toThrow('network')
    listMock.mockReset()
    listMock.mockResolvedValue([projectionRow('chat')])
    await expect(loadAccountConnectorCatalog()).resolves.toHaveLength(1)
  })
})

describe('buildConnectorProfiles：preset 聚合、ID 映射与 endpointFamilies 派生', () => {
  it('同一 preset 的 api_key/oauth 合并为一份档案，域与 chat modes 按账户类型聚合', () => {
    const connectors: AccountConnectorCatalogEntry[] = [
      testConnector({
        vendorCode: 'gpt',
        presetCode: 'gpt_openai_v1',
        providerProfileId: 'profile_gpt_openai_v1',
        accountType: 'oauth',
        domains: ['chat'],
        chatEndpointModes: ['responses_json', 'responses_sse'],
        defaultBaseUrl: 'https://oauth.example/v1'
      }),
      testConnector({
        vendorCode: 'gpt',
        presetCode: 'gpt_openai_v1',
        providerProfileId: 'profile_gpt_openai_v1',
        accountType: 'api_key',
        domains: ['chat', 'video', 'image'],
        chatEndpointModes: ['chat_json', 'chat_sse', 'responses_json', 'responses_sse'],
        defaultBaseUrl: 'https://api.openai.com/v1'
      })
    ]
    const profiles = buildConnectorProfiles(connectors, provider())
    expect(profiles).toHaveLength(1)
    const profile = profiles[0]
    // preset code → 现有 profile_* 内部身份（P6 才退役该翻译）。
    expect(profile.id).toBe('profile_gpt_openai_v1')
    expect(profile.accountTypes).toEqual(['api_key', 'oauth'])
    expect(profile.connectorUsage?.api_key?.domains).toEqual(['chat', 'video', 'image'])
    expect(profile.connectorUsage?.api_key?.chatEndpointModes).toEqual(['chat_json', 'chat_sse', 'responses_json', 'responses_sse'])
    expect(profile.connectorUsage?.oauth).toEqual({ domains: ['chat'], chatEndpointModes: ['responses_json', 'responses_sse'] })
    expect(profile.capabilityDomains).toEqual(['chat', 'video', 'image'])
    // endpointFamilies：chat 族按 combos 派生，五域派生对应媒体协议族（稳定序）。
    expect(profile.endpointFamilies).toEqual([
      { code: 'chat_completions', name: 'Chat Completions' },
      { code: 'responses', name: 'Responses' },
      { code: 'images', name: '图像生成' },
      { code: 'video', name: '视频生成' }
    ])
    // baseUrl 取首个非空 defaultBaseUrl（api_key 行排在前）。
    expect(profile.baseUrl).toBe('https://api.openai.com/v1')
    expect(profile.name).toBe('gpt · gpt_openai_v1 · api_key')
  })

  it('preset 字典序稳定；未知 preset 保留原值；协议面映射与空 surface 回落 openai/v1', () => {
    const connectors: AccountConnectorCatalogEntry[] = [
      testConnector({ vendorCode: 'volcengine', presetCode: 'volcengine_openspeech', providerProfileId: 'profile_volcengine_openspeech_v1', accountType: 'api_key', domains: ['audio'], protocolSurfaceCode: '' }),
      testConnector({ vendorCode: 'volcengine', presetCode: 'volcengine_ark', providerProfileId: 'profile_volcengine_openai_v1', accountType: 'api_key', domains: ['chat'], chatEndpointModes: ['chat_json'] }),
      testConnector({ vendorCode: 'volcengine', presetCode: 'future_preset', accountType: 'api_key', domains: ['chat'], chatEndpointModes: ['messages_json'], protocolSurfaceCode: 'anthropic_v1' })
    ]
    const profiles = buildConnectorProfiles(connectors, provider({ code: 'volcengine', name: '火山引擎' }))
    expect(profiles.map((profile) => profile.id)).toEqual([
      'future_preset',
      'profile_volcengine_openai_v1',
      'profile_volcengine_openspeech_v1'
    ])
    expect(profiles[0].protocolCode).toBe('anthropic')
    expect(profiles[0].protocolVersion).toBe('v1')
    expect(profiles[1].endpointFamilies).toEqual([{ code: 'chat_completions', name: 'Chat Completions' }])
    // 纯媒体 preset（surface null）沿用后端 openai/v1 pin 语义；audio 域派生
    // 媒体协议族（Ark 的 TTS 与 OpenSpeech 的转写共用 audio 域）。
    expect(profiles[2].protocolCode).toBe('openai')
    expect(profiles[2].protocolVersion).toBe('v1')
    expect(profiles[2].endpointFamilies).toEqual([
      { code: 'audio_speech', name: '语音合成' },
      { code: 'audio_transcription', name: '音频转写' }
    ])
  })

  it('默认档案取投影标记而不是排序第一；未登记协议面直接失败', () => {
    const connectors: AccountConnectorCatalogEntry[] = [
      testConnector({ vendorCode: 'deepseek', presetCode: 'deepseek_anthropic_v1', providerProfileId: 'profile_deepseek_anthropic_v1', accountType: 'api_key', domains: ['chat'], chatEndpointModes: ['messages_json'], protocolSurfaceCode: 'anthropic_v1' }),
      testConnector({ vendorCode: 'deepseek', presetCode: 'deepseek_openai_v1', providerProfileId: 'profile_deepseek_openai_v1', accountType: 'api_key', domains: ['chat'], chatEndpointModes: ['chat_json'], defaultProtocolProfile: true })
    ]
    const providerDefinition = provider({ code: 'deepseek', name: 'DeepSeek' })
    const assembled = assembleProviderDefinition(providerDefinition, connectors)
    // 字典序第一是 anthropic 档，默认档案必须取投影标记的 OpenAI 档。
    expect(assembled.protocolProfiles.map((profile) => profile.id)).toEqual([
      'profile_deepseek_anthropic_v1',
      'profile_deepseek_openai_v1'
    ])
    expect(assembled.defaultProtocolProfileId).toBe('profile_deepseek_openai_v1')

    expect(() => buildConnectorProfiles([
      testConnector({ vendorCode: 'deepseek', presetCode: 'future_v2', accountType: 'api_key', domains: ['chat'], protocolSurfaceCode: 'future_surface' })
    ], providerDefinition)).toThrow('未登记的协议面')
  })

  it('空投影/无匹配 vendor 不产生档案，enrich 不改供应商元数据', () => {
    expect(buildConnectorProfiles([], provider())).toEqual([])
    expect(buildConnectorProfiles([
      testConnector({ vendorCode: 'xai', presetCode: 'xai_openai_v1', accountType: 'api_key', domains: ['chat'] })
    ], provider())).toEqual([])
  })
})

describe('enrichProviderDefinitionsWithConnectors', () => {
  it('按 vendorCode 装配档案并补齐 provider 级 accountTypes/capabilities；投影独有 vendor 不新增供应商', async () => {
    listMock.mockImplementation(async (domain) => [
      projectionRow(domain),
      projectionRow(domain, {
        connectorId: 'xai.api_key.xai_openai_v1',
        vendorCode: 'xai',
        driverCode: 'xai',
        protocolProfileId: 'xai_openai_v1',
        domains: ['chat'],
        defaultBaseUrl: 'https://api.x.ai/v1'
      })
    ])
    const enriched = await enrichProviderDefinitionsWithConnectors([provider()])
    expect(enriched).toHaveLength(1)
    expect(enriched[0].id).toBe('gpt')
    expect(enriched[0].name).toBe('GPT')
    expect(enriched[0].defaultHealthCheckModel).toBe('gpt-health')
    expect(enriched[0].defaultSupportedModels).toEqual(['gpt-5'])
    expect(enriched[0].accountTypes).toEqual(['api_key'])
    // capabilities 是 /providers/* 的协议并集事实，投影装配不覆盖（保持空数组）；
    // 连接器能力域只在档案级 capabilityDomains/connectorUsage 上表达。
    expect(enriched[0].capabilities).toEqual([])
    expect(enriched[0].protocolProfiles[0].capabilityDomains).toEqual(['chat', 'video', 'audio', 'image', 'embedding'])
    expect(enriched[0].defaultProtocolProfileId).toBe('profile_gpt_openai_v1')
    expect(enriched[0].protocolProfiles).toHaveLength(1)
    // xai 仅在投影中出现：不新增供应商。
    expect(enriched.some((item) => item.code === 'xai')).toBe(false)
  })
})

// 防止夹具与生产模块漂移：装配纯函数与夹具组合保持可用。
it('testProvider 夹具依赖 buildConnectorProfiles 的真实装配路径', () => {
  const gpt = testProvider({
    code: 'gpt',
    connectors: [testConnector({ vendorCode: 'gpt', presetCode: 'gpt_openai_v1', providerProfileId: 'profile_gpt_openai_v1', accountType: 'api_key', domains: ['chat'] })]
  })
  expect(gpt.protocolProfiles[0].id).toBe('profile_gpt_openai_v1')
})
