export type AuditOutcome = 'success' | 'success_after_retry' | 'gateway_succeeded' | 'gateway_failed' | 'upstream_failed' | 'proxy_failed' | 'stream_failed' | 'downstream_closed'
export type AuditPayloadPartType = 'client_request' | 'upstream_request' | 'upstream_response' | 'gateway_response' | 'gateway_error' | 'gateway_metadata'
export type AuditTrafficSource = 'gateway' | 'manual_account_test'
export type AuditPayloadBlobStorageStatus = 'not_saved' | 'metadata_missing' | 'file_missing' | 'available'
export type AuditLogLifecycleStatus = 'finalized'
export type AuditPayloadDropReason = 'transport_budget' | 'capacity_limit'

export interface AuditLogSummary {
  id: string
  traceId: string
  sessionId?: string
  sessionClientType?: string
  trafficSource: AuditTrafficSource
  systemAccountId?: string
  systemAccountName?: string
  apiKeyId?: string
  apiKeyName?: string
  groupId?: string
  groupName?: string
  routeGroupId?: string
  routeGroupName?: string
  accountId?: string
  accountName?: string
  providerCode?: string
  method: string
  path: string
  queryString?: string
  model?: string
  upstreamModel?: string
  pricingModel?: string
  /** 计价命中方式：exact/series/brand/free/unpriced/catalog_error；历史行缺省。 */
  pricingStatus?: string | null
  /** 未定价/目录错误等状态的原始原因；历史行缺省。 */
  pricingStatusReason?: string | null
  modelMappingApplied?: boolean
  modelMappingSource?: string
  sourceEndpointFamily?: string
  upstreamEndpointFamily?: string
  stream: boolean
  clientIp?: string
  userAgent?: string
  auditOutcome: AuditOutcome
  success: boolean
  finalStatusCode?: number
  errorPhase?: string
  errorCode?: string
  errorMessage?: string
  sampleBucket: number
  sampleReason: string
  attemptCount: number
  payloadCount: number
  rawPayloadBytes: number
  compressedPayloadBytes: number
  compressionSavedBytes: number
  errorGroupId?: string
  captureStatus: string
  lifecycleStatus: AuditLogLifecycleStatus
  startedAt: string
  endedAt: string
  durationMs?: number
  httpCompletedAt?: string
  httpDurationMs?: number
  firstTokenMs?: number
  createdAt: string
}

export type AuditLogListItem = Pick<AuditLogSummary,
  | 'id' | 'traceId' | 'sessionId' | 'sessionClientType'
  | 'trafficSource'
  | 'systemAccountId' | 'systemAccountName'
  | 'apiKeyId' | 'apiKeyName' | 'groupId' | 'groupName' | 'routeGroupId' | 'routeGroupName'
  | 'accountId' | 'accountName'
  | 'method' | 'path' | 'model' | 'upstreamModel' | 'modelMappingApplied'
  | 'stream' | 'auditOutcome' | 'success' | 'finalStatusCode' | 'lifecycleStatus'
  | 'durationMs' | 'httpDurationMs' | 'createdAt'
>

export interface AuditLogAttemptSummary {
  id: string
  attemptIndex: number
  accountId?: string
  accountName?: string
  accountOwnerSystemAccountId?: string
  groupId?: string
  groupName?: string
  memberGroupId?: string
  proxyUrl?: string
  providerCode?: string
  model?: string
  upstreamModel?: string
  pricingModel?: string
  modelMappingApplied?: boolean
  modelMappingSource?: string
  sourceEndpointFamily?: string
  upstreamEndpointFamily?: string
  upstreamMethod: string
  upstreamUrl: string
  upstreamStatusCode?: number
  success: boolean
  errorPhase?: string
  errorCode?: string
  errorMessage?: string
  startedAt: string
  endedAt?: string
  durationMs?: number
}

export interface AuditLogPayloadSummary {
  id: string
  attemptId?: string
  partType: AuditPayloadPartType
  sequenceIndex: number
  contentType?: string
  contentEncoding?: string
  headersSha256?: string
  bodySha256?: string
  sizeBytes: number
  compressedSizeBytes: number
  captureStatus: string
  dropReason?: AuditPayloadDropReason
  createdAt: string
  hasHeaders: boolean
  hasBody: boolean
}

export interface AuditLogDetail extends AuditLogSummary {
  conversationKey?: string
  attempts: AuditLogAttemptSummary[]
  errorGroup?: AuditErrorGroupSummary
  payloads: AuditLogPayloadSummary[]
}

export type AuditLogDetailAttemptSupplement = Pick<AuditLogAttemptSummary,
  | 'id' | 'attemptIndex' | 'accountId' | 'accountName'
  | 'upstreamUrl' | 'upstreamStatusCode' | 'success' | 'errorMessage'
  | 'startedAt' | 'endedAt' | 'durationMs'
>

export type AuditLogDetailPayloadSupplement = Pick<AuditLogPayloadSummary,
  | 'id' | 'attemptId' | 'partType' | 'sequenceIndex'
  | 'sizeBytes' | 'captureStatus' | 'dropReason' | 'createdAt' | 'hasHeaders' | 'hasBody'
>

export interface AuditLogDetailSupplement extends Pick<AuditLogSummary,
  | 'queryString' | 'errorMessage'
  | 'pricingModel' | 'pricingStatus' | 'pricingStatusReason'
  | 'sampleBucket' | 'sampleReason'
  | 'lifecycleStatus' | 'startedAt' | 'endedAt' | 'httpCompletedAt'
> {
  conversationKey?: string
  attempts: AuditLogDetailAttemptSupplement[]
  payloads: AuditLogDetailPayloadSupplement[]
  /** 错误组聚合（含 sampleEventId：组内保留响应原文的样本事件）；非错误行缺省。 */
  errorGroup?: AuditErrorGroupSummary
}

export interface AuditLogDisplayDetail extends AuditLogListItem, AuditLogDetailSupplement {}

export interface AuditLogPayloadDetail extends AuditLogPayloadSummary {
  headers?: Record<string, string | string[]>
  bodyText?: string
  bodyBase64?: string
  headersIncluded: boolean
  headersStorageStatus: AuditPayloadBlobStorageStatus
  bodyStorageStatus: AuditPayloadBlobStorageStatus
  bodyOffset: number
  bodyLimit: number
  bodyBytesReturned: number
  bodyTotalBytes: number
  bodyNextOffset?: number
  bodyTruncated: boolean
}

export interface AuditLogListResult {
  items: AuditLogListItem[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

export interface AuditLogHotSearchResult extends AuditLogListResult {
  available: boolean
  elapsedMs: number
  keywords: string[]
  startAt: string
  endAt: string
  limit: number
  truncated: boolean
  scannedFileCount: number
  message?: string
}

export interface AuditErrorGroupSummary {
  id: string
  fingerprint: string
  windowStartedAt: string
  windowEndedAt: string
  systemAccountId?: string
  systemAccountName?: string
  apiKeyId?: string
  apiKeyName?: string
  groupId?: string
  groupName?: string
  accountId?: string
  accountName?: string
  providerCode?: string
  path?: string
  model?: string
  statusCode?: number
  errorPhase?: string
  errorCode?: string
  errorType?: string
  requestFingerprint?: string
  errorFingerprint?: string
  count: number
  firstEventId?: string
  lastEventId?: string
  sampleEventId?: string
  lastMessage?: string
  createdAt: string
  updatedAt: string
}
