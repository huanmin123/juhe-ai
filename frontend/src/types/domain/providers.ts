import type { AccountSupportedEndpointMode } from './accounts'
import type { AccountProtocolFamily, ProviderCode } from './base'

/** 模型目录行作用域：个人目录退役后只保留内置与全局（模型广场页与供应商目录退役设计 §3.3）。 */
export type ProviderModelScope = 'built_in' | 'global'
export type CustomProviderModelScope = Exclude<ProviderModelScope, 'built_in'>
export type ProviderModelStatus = 'draft' | 'active' | 'disabled'
/** 自定义模型行 UI 分类（后端 catalogLegacyModeRank 同源词表；2026-11-21 起含向量/重排）。 */
export type ProviderModelMode = 'text' | 'embedding' | 'rerank' | 'image' | 'audio' | 'video'
export type ProviderModelServiceTier = string
export type ProviderModelReasoningEffort = string
export type ProviderModelCodexReasoningLevel = ProviderModelReasoningEffort | 'ultra'
export interface ProviderModelPriceSet {
  inputUsdPer1M?: number
  outputUsdPer1M?: number
  cachedInputUsdPer1M?: number
  cacheWriteUsdPer1M?: number
  cacheWrite1hUsdPer1M?: number
  cacheStorageUsdPer1MPerHour?: number
  imageInputUsdPer1M?: number
  imageOutputUsdPer1M?: number
  audioInputUsdPer1M?: number
  audioOutputUsdPer1M?: number
  outputUsdPerImage?: number
}

export type ProviderModelCatalogDisplayFormat =
  | 'usd_per_1m_tokens'
  | 'usd_per_image'
  | 'usd_per_1m_token_hour'
  | 'tokens'
  | 'multiplier'
  | 'text'

export interface ProviderModelCatalogDisplayItem {
  key: string
  label: string
  format: ProviderModelCatalogDisplayFormat
  value: number | string
}

export interface ProviderModelCatalogDisplaySection {
  key: string
  label: string
  items: ProviderModelCatalogDisplayItem[]
}

export type ProviderModelApiProtocol =
  | 'chat_completions'
  | 'responses'
  | 'messages'
  | 'message_token_counting'
  | 'generate_content'
  | 'stream_generate_content'
  | 'count_tokens'
  | 'embed_content'
  | 'embeddings'
  | 'rerank'
  | 'interactions'
  | 'completions'
  | 'images'
  | 'audio'
  | 'audio_speech'
  | 'audio_transcription'
  | 'video'
  | 'realtime'

export interface ProviderDefinition {
  id: string
  code: ProviderCode
  name: string
  parentCode?: ProviderCode
  description?: string
  enabled: boolean
  defaultProtocolProfileId: string
  protocolCode: string
  protocolVersion: string
  baseUrl: string
  defaultHealthCheckModel: string
  systemDefaultHealthCheckModel?: string
  defaultSupportedModels: string[]
  capabilities: string[]
  /** 供应商高峰时段目录定义（providers 包 peak_windows.go 单一数据源）：nil = 无高峰口径，时间计划快捷预设据此动态生成。 */
  peakWindows?: ProviderPeakWindows
  protocolProfiles: ProviderProtocolProfileDefinition[]
}

/** 供应商高峰时段（HH:mm，daysOfWeek 1=周一..7=周日，跨午夜以 start>end 表达）。 */
export interface ProviderPeakWindows {
  timezone: string
  windows: Array<{ daysOfWeek: number[]; start: string; end: string }>
}

export interface ProviderListItem {
  id: string
  code: ProviderCode
  name: string
  parentCode?: ProviderCode
  description?: string
  enabled: boolean
  protocolCode: string
  baseUrl: string
  defaultHealthCheckModel: string
  defaultSupportedModels: string[]
  capabilities: string[]
  peakWindows?: ProviderPeakWindows
}

export interface ProviderOption {
  id: string
  code: ProviderCode
  name: string
  enabled: boolean
}

export interface ProtocolEndpointFamilyDefinition {
  code: string
  name: string
  description?: string
}

/**
 * 连接器能力域（与 `connector-options` 投影同值，2026-11-27 P5c2）。
 * 在此重复声明而不从 `@/views/accounts/accountCapabilityDomains` 引入，避免
 * types 依赖 views；两份声明是同一字面量联合，赋值处无需转换。
 */
export type ProviderConnectorCapabilityDomain = 'chat' | 'embedding' | 'rerank' | 'video' | 'audio' | 'image'

/** 档案声明协议（connector-options `protocolFaces` 投影项）：code 是落库值，label 是协议全名文案。 */
export interface ProviderProtocolFaceDefinition {
  code: string
  label: string
}

/** 五域上游协议（connector-options `domainProtocol` 投影同形；同协议多档案同值）。 */
export interface ProviderDomainProtocolDefinition {
  code: string
  label: string
}

export interface ProviderProtocolProfileDefinition {
  id: string
  /** 该档案对应的 connection preset（connector-options 投影，保存链唯一来源）。 */
  presetCode: string
  providerCode: ProviderCode
  name: string
  description?: string
  enabled: boolean
  protocolCode: string
  protocolVersion: string
  baseUrl: string
  defaultHealthCheckModel: string
  /** 协议族（openai/anthropic/gemini/media），由 connector-options 投影带入。 */
  protocolFamily: AccountProtocolFamily
  capabilities: string[]
  endpointFamilies: ProtocolEndpointFamilyDefinition[]
  /** 该档案（连接 preset）支持的连接器域并集；来自 connector-options 投影。 */
  capabilityDomains?: ProviderConnectorCapabilityDomain[]
  /**
   * 该档案可选的协议面（connector-options chat 域投影；五域不锁面，非 chat
   * 档案为空）。创建表单的协议下拉与身份面文案只读这一份投影。
   */
  protocolFaces?: ProviderProtocolFaceDefinition[]
  /** chat 域可声明 endpoint modes（connector-options 的 endpointModeCombos）。 */
  chatEndpointModes?: AccountSupportedEndpointMode[]
  /**
   * 五域上游协议（connector-options 五域投影的 `domainProtocol`，按域累积；
   * 同协议多档案同值，chat 域无此键）。五域表单「协议」候选只读这份投影。
   */
  domainProtocols?: Partial<Record<ProviderConnectorCapabilityDomain, ProviderDomainProtocolDefinition>>
  /**
   * 按域缺省 Base URL（connector-options 按域投影累积）：同一档案跨域根地址
   * 可能不同（如 qwen chat/embedding 为 compatible-mode 根，视频/音频/重排为
   * `api/v1` 根）。表单预填与「未手填」判定按能力域取值；无登记的域回落
   * `baseUrl`（chat 首域投影值）。
   */
  domainDefaultBaseUrls?: Partial<Record<ProviderConnectorCapabilityDomain, string>>
}

/** 统一媒体计费模板（非对话媒体统一计费设计 §5.1）。 */
export interface ProviderModelMediaPricing {
  version: 1
  unit: 'second' | 'image' | 'call'
  baseUsd: number
  baseTier: string
  tierMultipliers: Record<string, number>
}

export interface ProviderModelPricing {
  providerCode: ProviderCode
  model: string
  id?: string
  scope?: ProviderModelScope
  status?: ProviderModelStatus
  catalogVisible?: boolean
  mode?: string
  catalogOrder?: number
  releaseDate?: string
  shutdownDate?: string
  contextWindowTokens?: number
  supportedApiProtocols?: ProviderModelApiProtocol[]
  inputModalities?: Array<'text' | 'image' | 'audio' | 'video' | 'file'>
  outputModalities?: Array<'text' | 'image' | 'audio' | 'video' | 'file'>
  /** 「协议 × 工具」矩阵（AI问答工具体系与主子模型设计 6.4）：键为该行 supportedApiProtocols 的现有枚举值，值为该协议下可用的工具集。一维 supportedTools 已随阶段 2 退场。 */
  supportedToolsByProtocol?: Record<string, string[]>
  inputUsdPer1M?: number
  outputUsdPer1M?: number
  cachedInputUsdPer1M?: number
  cacheWriteUsdPer1M?: number
  cacheWrite1hUsdPer1M?: number
  cacheStorageUsdPer1MPerHour?: number
  serviceTierPrices?: Record<string, ProviderModelPriceSet>
  imageInputUsdPer1M?: number
  cachedImageInputUsdPer1M?: number
  imageOutputUsdPer1M?: number
  audioInputUsdPer1M?: number
  audioOutputUsdPer1M?: number
  outputUsdPerImage?: number
  /** 统一媒体价格模板；存在时 legacy 媒体价不参与结算。 */
  mediaPricing?: ProviderModelMediaPricing | null
  /** 区分有效 0 价与无价/非法价（后端权威）。 */
  hasMediaPricing?: boolean
  /** 列存在但模板非法：后端按无价处理、不回落 legacy；仅诊断展示。 */
  mediaPricingInvalid?: boolean
  /** 视频输出每秒价（USD/秒）。 */
  videoOutputUsdPerSecond?: number
  /** 视频输出每次价（USD/次），目录中与每秒价互斥落库。 */
  videoOutputUsdPerCall?: number
  /** 语音合成（TTS）每百万字符价（USD/1M 字符）。 */
  ttsInputUsdPer1MChars?: number
  /** 语音识别（ASR）每秒价（USD/秒）。 */
  audioInputUsdPerSecond?: number
  maxInputTokens?: number
  maxOutputTokens?: number
  maxTokens?: number
  longContextInputTokenThreshold?: number
  longContextInputTokenThresholdInclusive?: boolean
  longContextInputCostMultiplier?: number
  longContextOutputCostMultiplier?: number
  supportsPromptCaching: boolean
  supportsServiceTier: boolean
  supportedServiceTiers?: ProviderModelServiceTier[]
  supportedReasoningEfforts?: ProviderModelReasoningEffort[]
  defaultReasoningEffort: ProviderModelReasoningEffort | null
  codexSupportedReasoningLevels?: ProviderModelCodexReasoningLevel[]
  codexDefaultReasoningLevel?: ProviderModelCodexReasoningLevel
  codexMultiAgentVersion?: 'v2'
  pricingNotes?: string
  capabilityNotes?: string
  notes?: string
  catalogDisplay?: ProviderModelCatalogDisplaySection[]
  createdAt?: string
  updatedAt?: string
  source: string
}

export interface ProviderModelOption {
  id: string
  name: string
  /** 目录 mode（provider_model_catalog.mode 词表六值）；custom 空 mode 行缺省。 */
  mode?: string
  providerCode?: ProviderCode
  supportedApiProtocols: ProviderModelApiProtocol[]
  supportedServiceTiers: ProviderModelServiceTier[]
  supportedReasoningEfforts: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort
}

export interface ProviderModelCapabilities {
  id: string
  name: string
  supportedApiProtocols: ProviderModelApiProtocol[]
  supportedServiceTiers: ProviderModelServiceTier[]
  supportedReasoningEfforts: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort
}

export interface ProviderModelsParams {
  viewScope?: 'admin' | 'self'
  includeInactive?: boolean
  includeUnpriced?: boolean
}

export interface ProviderModelUpsertPayload {
  configurationTemplateId?: string
  scope?: CustomProviderModelScope
  model: string
  status?: ProviderModelStatus
  catalogVisible?: boolean
  mode?: ProviderModelMode | null
  supportedApiProtocols?: ProviderModelApiProtocol[]
  /** 「协议 × 工具」能力声明矩阵（仅 custom 行生效）：键 ⊆ supportedApiProtocols；PATCH 语义为提交键整值替换、缺键保持。 */
  supportedToolsByProtocol?: Record<string, string[]>
  /** 输入模态词表：text / image / audio / video / file（仅 custom 行生效）。 */
  inputModalities?: string[]
  /** 输出模态词表：text / image / audio / video / file（仅 custom 行生效）。 */
  outputModalities?: string[]
  supportedServiceTiers?: ProviderModelServiceTier[]
  supportedReasoningEfforts?: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort | null
  releaseDate?: string | null
  shutdownDate?: string | null
  contextWindowTokens?: number | null
  maxInputTokens?: number | null
  maxOutputTokens?: number | null
  inputUsdPer1M?: number | null
  outputUsdPer1M?: number | null
  cachedInputUsdPer1M?: number | null
  cacheWriteUsdPer1M?: number | null
  cacheWrite1hUsdPer1M?: number | null
  cacheStorageUsdPer1MPerHour?: number | null
  serviceTierPrices?: Record<string, ProviderModelPriceSet> | null
  imageInputUsdPer1M?: number | null
  imageOutputUsdPer1M?: number | null
  audioInputUsdPer1M?: number | null
  audioOutputUsdPer1M?: number | null
  outputUsdPerImage?: number | null
  /** 统一媒体价格；提交非 null 时不得同时提交任何 legacy 价格键。 */
  mediaPricing?: ProviderModelMediaPricing | null
}

export type ProviderModelPatchPayload = Partial<Omit<
  ProviderModelUpsertPayload,
  'configurationTemplateId' | 'scope' | 'model'
>> & {
  expectedUpdatedAt: string
}

export interface ProviderModelMutationResult {
  id: string
  providerCode: ProviderCode
  model: string
  status: ProviderModelStatus
  updatedAt: string
}

/** 模型广场供应商摘要（GET /providers/models/plaza 的 providers 数组项，字段口径同 ProviderListItem）。 */
export interface ProviderPlazaMeta {
  code: string
  name: string
  enabled: boolean
  defaultHealthCheckModel: string
}

/** 模型广场聚合响应：items 为逐供应商目录行（含 providerCode），跨供应商同名模型不合并。 */
export interface ProviderModelPlaza {
  providers: ProviderPlazaMeta[]
  items: ProviderModelPricing[]
}
