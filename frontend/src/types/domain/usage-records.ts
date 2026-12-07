export interface UsageRecordLogSnapshot {
  [key: string]: unknown
}

export interface UsageRecordCostBreakdown {
  currency?: 'USD'
  billingPolicy?: string
  lineItems?: UsageRecordCostLineItem[]
  inputCostUsd?: number
  outputCostUsd?: number
  inputUsdPer1M?: number
  outputUsdPer1M?: number
  cacheReadCostUsd?: number
  cacheReadUsdPer1M?: number
  cacheWriteCostUsd?: number
  cacheWriteUsdPer1M?: number
  cacheWrite1hCostUsd?: number
  cacheWrite1hUsdPer1M?: number
  thinkingTokens?: number
  inputImageCostUsd?: number
  outputImageCostUsd?: number
  inputImageUsdPer1M?: number
  outputImageUsdPer1M?: number
  inputAudioCostUsd?: number
  outputAudioCostUsd?: number
  inputAudioUsdPer1M?: number
  outputAudioUsdPer1M?: number
  outputImageUnitCostUsd?: number
  outputUsdPerImage?: number
  accountChargeUsd?: number
  multiplier: 1
  serviceTierPricingSource: 'default' | 'tier_specific' | 'multiplier' | 'mixed' | 'unknown'
  serviceTierMultiplier?: number
}

export interface UsageRecordCostLineItem {
  key: string
  kind: 'input' | 'output' | 'cache_read' | 'cache_write' | 'cache_write_1h' | 'image_input' | 'image_output' | 'audio_input' | 'audio_output' | 'image_output_unit' | 'other'
  label: string
  quantity: number
  unit: 'token' | 'image' | 'request' | 'second' | 'minute' | 'token_hour'
  unitSize: number
  unitPriceUsd: number
  costUsd: number
}

export type UsageRecordTrafficSource = 'gateway' | 'manual_account_test' | 'account_health_check' | 'runtime_recovery_probe' | 'cooldown_retest'
export type UsageFailureAttribution = 'account_upstream' | 'account_dependency' | 'proxy_link' | 'opaque_upstream' | 'gateway_capacity' | 'gateway_policy' | 'downstream_closed'

export interface UsageRecordSummary {
  id: string
  systemAccountId?: string
  systemAccountName?: string
  traceId: string
  trafficSource: UsageRecordTrafficSource
  clientIp?: string
  apiKeyId?: string
  apiKeyName?: string
  groupId?: string
  groupName?: string
  routeGroupId?: string
  routeGroupName?: string
  accountId?: string
  accountName?: string
  endpoint?: string
  providerCode?: string
  providerProtocolProfileId?: string
  usageSemantic?: string
  model?: string
  upstreamModel?: string
  upstreamResponseModel?: string
  upstreamModelMismatch?: boolean
  pricingModel?: string
  /** 计价命中方式：exact/series/brand/free/unpriced/catalog_error；历史行缺省。 */
  pricingStatus?: string | null
  /** 未定价/目录错误等状态的原始原因；历史行缺省。 */
  pricingStatusReason?: string | null
  requestedServiceTier?: string
  effectiveServiceTier?: string
  reportedServiceTier?: string
  billedServiceTier?: string
  requestedReasoningEffort?: UsageRecordReasoningEffort
  effectiveReasoningEffort?: UsageRecordReasoningEffort
  modelMappingApplied?: boolean
  modelMappingSource?: string
  sourceEndpointFamily?: string
  upstreamEndpointFamily?: string
  stream: boolean
  statusCode?: number
  success: boolean
  /** 压缩预期：网关入库时单点判定并随用量记录全链路透传；历史存量行恒为 false。 */
  compactionExpected: boolean
  /** 该请求绑定了非默认安全策略（与是否命中无关）；未绑定或历史行缺省。 */
  securityPolicyApplied?: boolean
  /** 出站脱敏命中计数（按规则 label，如 {"PHONE":2}，无原文）；仅命中数 > 0 时下发。 */
  piiHits?: Record<string, number>
  failureAttribution?: UsageFailureAttribution
  /** Bounded list-only diagnostic category retained as a compatibility fallback. */
  failureReason?: string
  firstTokenMs?: number
  durationMs?: number
  inputTokens?: number
  outputTokens?: number
  cacheReadTokens?: number
  cacheReadCostUsd?: number
  cacheWriteTokens?: number
  cacheWrite1hTokens?: number
  cacheWriteCostUsd?: number
  thinkingTokens?: number
  inputImageTokens?: number
  outputImageTokens?: number
  inputAudioTokens?: number
  outputAudioTokens?: number
  /** TTS 合成输入字符数（M4a 媒体计量）。 */
  ttsInputChars?: number
  /** STT 音频输入秒数（M4a 媒体计量）。 */
  audioInputSeconds?: number
  /** 视频任务输出秒数（M4a 媒体计量）。 */
  outputVideoSeconds?: number
  outputImageCount?: number
  costUsd?: number
  costBreakdown?: UsageRecordCostBreakdown
  errorCode?: string
  errorMessage?: string
  requestSnapshot?: UsageRecordLogSnapshot
  responseSnapshot?: UsageRecordLogSnapshot
  createdAt: string
}

/** Paged table rows include persisted error fields, but exclude request/response snapshots and other heavy detail payloads. */
export type UsageRecordListItem = Pick<UsageRecordSummary,
  | 'id'
  | 'systemAccountId'
  | 'systemAccountName'
  | 'traceId'
  | 'trafficSource'
  | 'clientIp'
  | 'apiKeyId'
  | 'apiKeyName'
  | 'groupId'
  | 'groupName'
  | 'routeGroupId'
  | 'routeGroupName'
  | 'accountId'
  | 'accountName'
  | 'providerCode'
  | 'endpoint'
  | 'model'
  | 'upstreamModel'
  | 'upstreamResponseModel'
  | 'upstreamModelMismatch'
  | 'pricingStatus'
  | 'pricingStatusReason'
  | 'billedServiceTier'
  | 'effectiveReasoningEffort'
  | 'modelMappingApplied'
  | 'stream'
  | 'statusCode'
  | 'success'
  | 'failureAttribution'
  | 'failureReason'
  | 'errorCode'
  | 'errorMessage'
  | 'compactionExpected'
  | 'securityPolicyApplied'
  | 'piiHits'
  | 'firstTokenMs'
  | 'durationMs'
  | 'inputTokens'
  | 'outputTokens'
  | 'cacheReadTokens'
  | 'inputAudioTokens'
  | 'outputAudioTokens'
  | 'ttsInputChars'
  | 'audioInputSeconds'
  | 'outputVideoSeconds'
  | 'costUsd'
  | 'createdAt'
>

export type UsageRecordReasoningEffort = string

export interface UsageRecordListResult {
  items: UsageRecordListItem[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}
