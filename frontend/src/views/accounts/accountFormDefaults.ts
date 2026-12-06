import type { AccountProtocolFamily, ProviderDefinition } from '@/types/domain'
import { defaultProviderProtocolProfileId, preferredDefaultProviderCode } from '@/shared/providerProtocol'
import { profileDefaultBaseUrlForDomain } from './accountConnectorProviderDefinitions'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import { createAccountAvailabilityScheduleForm } from './accountAvailabilitySchedule'
import { defaultAccountEndpointModes } from './accountEndpointModes'
import { defaultAccountHealthCheckEndpointMode } from './accountHealthCheckEndpointMode'
import { defaultAccountClientCompatibilityForProvider } from './accountProviderCapabilities'
import { accountProtocolFaceModes } from './accountProtocolFaces'
import type { AccountFormModel } from './accountFormTypes'
import { DEFAULT_ACCOUNT_CONCURRENCY_LIMIT } from './accountOptions'

export function defaultAccountClientCompatibility(
  providerCode: string,
  providers: ProviderDefinition[] = [],
  providerProtocolProfileId = ''
) {
  const provider = providers.find((item) => item.code === providerCode)
  const profile = provider?.protocolProfiles.find((item) => item.id === (providerProtocolProfileId || provider.defaultProtocolProfileId))
    ?? provider?.protocolProfiles.find((item) => item.enabled)
    ?? provider?.protocolProfiles[0]
  return defaultAccountClientCompatibilityForProvider({ provider, profile })
}

export function defaultAccountForm(
  providerCode = '',
  protocolFamily: AccountProtocolFamily | '' = '',
  providers: ProviderDefinition[] = [],
  providerProtocolProfileId = '',
  capabilityDomain?: AccountCapabilityDomain
): AccountFormModel {
  // P5c2：供应商/档案清单唯一来源是 connector-options 投影装配后的 providers。
  // 无供应商或供应商无投影档案时保持空身份（protocol/profile 为空），由保存门禁
  // 与页面错误态拦截；不做本地回退。
  const providerList = providers
  const resolvedProviderCode = providerCode || preferredDefaultProviderCode(providerList)
  const provider = providerList.find((item) => item.code === resolvedProviderCode)
  // 2026-12-02 账户去供应商化：管理面新建默认落到通用中转（generic），对话域
  // 默认支持协议 = Chat Completions，连接档案取 generic_openai_v1；五域由
  // （唯一）generic_openai_v1 承接。显式 providerCode（公开 API/克隆/厂商编辑）
  // 保持原档案解析顺序。
  const genericChatDefault = resolvedProviderCode === 'generic' && (!protocolFamily || protocolFamily === 'openai')
  const profile = genericChatDefault
    ? provider?.protocolProfiles.find((item) => item.presetCode === 'generic_openai_v1')
      ?? provider?.protocolProfiles.find((item) => item.enabled)
      ?? provider?.protocolProfiles[0]
    : provider?.protocolProfiles.find((item) => item.id === (providerProtocolProfileId || provider.defaultProtocolProfileId))
      ?? provider?.protocolProfiles.find((item) => protocolFamily && item.protocolFamily === protocolFamily)
      ?? provider?.protocolProfiles.find((item) => item.enabled)
      ?? provider?.protocolProfiles[0]
  const resolvedFamily: AccountProtocolFamily | '' = protocolFamily || profile?.protocolFamily || ''
  const clientCompatibility = defaultAccountClientCompatibility(resolvedProviderCode, providerList, profile?.id)
  const supportedModels: AccountFormModel['supportedModels'] = []
  // 一个账户恰好一个协议：表单 mode 集 = 默认协议的能力集（与后端
  // ProtocolFaceModes 同源），映射预校验 / 检查形态 / 草稿测试据此运行。
  const protocolFace = genericChatDefault
    ? 'chat_completions'
    : (profile?.protocolFaces?.[0]?.code ?? '')
  const supportedEndpointModes = accountProtocolFaceModes({
    profile,
    face: protocolFace,
    baseModes: defaultAccountEndpointModes(resolvedProviderCode, undefined, { provider, protocolProfile: profile })
  })
  return {
    providerCode: resolvedProviderCode,
    providerProtocolProfileId: profile?.id || providerProtocolProfileId || defaultProviderProtocolProfileId(provider),
    connectionPresetCode: profile?.presetCode ?? '',
    name: '',
    protocolFamily: resolvedFamily || 'openai',
    // 一个账户恰好一个协议：档案确定时自动选中其首个声明面（投影声明序，
    // Chat Completions 在前），用户可在下拉改选同档案的其他面；不存在
    // 「全部面」（2026-12-01 用户裁决）。非 chat 域档案无面声明，落空串。
    protocolFace,
    // 支持协议默认 = 当前协议（chat 域默认 Chat Completions；厂商单面档案即该
    // 面）。五域由 AccountEditModal 的域同步改写为域名。
    protocols: protocolFace ? [protocolFace] : [],
    testProtocol: protocolFace,
    groupId: undefined,
    group: undefined,
    apiKey: '',
    apiKeys: [''],
    apiKeyStrategy: 'failover',
    apiKeyWeights: [1],
    // Base URL 预填按能力域取值（2026-12-06 按域预填契约）：该域投影登记
    // （domainDefaultBaseUrls）优先，无登记的域回落档案 baseUrl（chat 首域
    // 投影值）；无档案时回落 provider 级 baseUrl，与旧行为一致。
    baseUrl: profileDefaultBaseUrlForDomain(profile, capabilityDomain) ?? provider?.baseUrl ?? '',
    accountExpiresAt: undefined,
    concurrencyLimit: DEFAULT_ACCOUNT_CONCURRENCY_LIMIT,
    // RPM 默认 0（不限制）——不套用并发默认值，避免对未配置上游配额的账户产生无依据限流（RPM 设计 §3）。
    rpmLimit: 0,
    priority: 0,
    privilege: 'normal',
    status: 'pending_test',
    statusSelectionExplicit: false,
    clientCompatibility,
    supportedEndpointModes,
    supportedModels,
    healthCheckModel: '',
    healthCheckEndpointMode: defaultAccountHealthCheckEndpointMode(resolvedProviderCode, profile?.id ?? '', supportedEndpointModes),
    temporaryUnavailableContinuousProbeEnabled: true,
    backgroundProbeEnabled: true,
    lockDeathTimeoutSeconds: 300,
    lockRetryIntervalSeconds: 5,
    serviceTierOverride: '',
    reasoningEffortOverride: '',
    modelMappings: [],
    tags: [],
    proxyProfileId: undefined,
    proxyPoolId: undefined,
    availabilitySchedule: createAccountAvailabilityScheduleForm(),
    notes: '',
    balanceQueryEnabled: false,
    balanceQueryAdapter: 'builtin',
    balanceQueryPreferredBuiltinAdapter: undefined,
    balanceQueryIntervalMinutes: 5,
    balanceQueryCustomPath: '',
    balanceQueryRemainingPointer: '',
    balanceQueryTotalPointer: '',
    balanceQueryUsedPointer: '',
    balanceQueryDivisor: '',
    errorHandlingRuleOverrides: [],
    // 能力域上下文默认 chat；媒体域由 AccountEditModal 按路由域注入（域不是可编辑字段）。
    capabilityDomain: 'chat',
    speechAppId: '',
    speechToken: ''
  }
}

export function compactAccountCredentials(credentials: Record<string, unknown>): Record<string, unknown> {
  return Object.fromEntries(Object.entries(credentials).filter(([, value]) => value !== undefined && value !== ''))
}
