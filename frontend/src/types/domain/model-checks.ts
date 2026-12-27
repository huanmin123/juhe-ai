export type ModelCheckTargetType = 'account'
export type ModelCheckModel = string
// 单档检测（r6 综合计分契约）：新运行后端固定写 'standard'；'quick'/'full'
// 仅为历史运行保留解析（信任回放、likely「初步判断」等历史判别依赖）。
export type ModelCheckProfile = 'quick' | 'full' | 'standard'
export type ModelCheckTriggerKind = 'manual' | 'scheduled' | 'quality_recovery' | 'schedule_now'
export type ModelQualityPenaltyAction = 'disable' | 'fallback' | 'quality_isolate'
export type ModelQualityScheduleExecutionState = 'paused' | 'running' | 'blocked_account' | 'queued' | 'enabled'
export type ModelQualityEnforcementResult = 'not_triggered' | 'applied' | 'already_effective' | 'skipped' | 'stale' | 'pending_retry' | 'failed'
export type ModelCheckLevel = 'high_confidence' | 'likely' | 'uncertain' | 'suspicious' | 'unavailable'
export type ModelCheckStatus = 'running' | 'completed' | 'failed' | 'canceled'
export type ModelCheckItemStatus = 'passed' | 'warning' | 'failed' | 'skipped'
export type ModelIdentityStatus = 'consistent' | 'suspected_downgrade' | 'suspected_same_source' | 'population_outlier' | 'insufficient_evidence'
export type ModelMappingStatus = 'direct' | 'configured_mapping' | 'undeclared_mismatch' | 'unknown'
export type ModelProtocolStatus = 'consistent' | 'warning' | 'failed' | 'insufficient_evidence'
export type ModelEvidenceStatus = 'stable' | 'candidate' | 'bootstrap' | 'insufficient'

// trustReport 已退役 Token/基线/距离专属字段（token_integrity/long_context 随
// 内置目录退役，2026-12-17）：历史旧记录中的这些字段前端不再读取或展示，
// 只保留通用映射/协议/覆盖事实与 reasonCodes 只读文案映射。
export interface ModelCheckTrustReport {
  identityStatus: ModelIdentityStatus
  mappingStatus: ModelMappingStatus
  protocolStatus: ModelProtocolStatus
  evidenceStatus: ModelEvidenceStatus
  requestedModel?: string
  mappedUpstreamModel?: string
  observedModel?: string
  mappingApplied: boolean
  probeSetVersion: string
  evidenceCoverage: number
  reasonCodes: string[]
  observationCount?: number
  roundCount?: number
  independentSourceCount?: number
  identityObservationCount?: number
  pairedProbeCount?: number
  lastObservedAt?: string
}

// 单档检测（r6）：/options 的 supportedProfiles/defaultProfile/trustedComparison
// 已随快速/深度双档与可信对比退役，当前为空契约（端点保留）。
export type ModelCheckOptions = Record<string, never>

export interface ModelCheckAccountOption {
  id: string
  name: string
  /** 连接驱动身份（vendor_code 退役 §4.1，modelcheckowner 投影换轨）。 */
  driverCode: string
  providerProtocolProfileId: string
  protocolCode?: string
  protocolVersion?: string
  modelCheckModels?: string[]
  modelCheckProtocols?: string[]
}

export interface ModelCheckRunPayload {
  targetType: ModelCheckTargetType
  targetId: string
  model: ModelCheckModel
  // 严格解码契约（r6 §5.1）：profile/trustedComparison* 已删除，携带即 400，
  // 前端不得再发送任何已删字段。
}

export interface ModelQualityPolicy {
  systemAccountId: string
  revision: number
  manualEnforcementEnabled: boolean
  penaltyThreshold: number
  penaltyAction: ModelQualityPenaltyAction
  recoveryIntervalMinutes: number
  customQuestionIds?: string[]
  createdAt?: string
  updatedAt?: string
}

export interface ModelQualityPolicyUpdateInput {
  expectedRevision: number
  manualEnforcementEnabled?: boolean
  penaltyThreshold?: number
  penaltyAction?: ModelQualityPenaltyAction
  recoveryIntervalMinutes?: number
  customQuestionIds?: string[]
}

export interface ModelQualitySchedule {
  id: string
  scope?: 'account' | 'model'
  protocol?: string
  enforced?: boolean
  systemAccountId: string
  accountId: string
  accountName?: string
  providerCode?: string
  model: string
  /** 活跃间隔：账户近期有真实网关流量时使用的检查间隔（整数分钟，5..10080） */
  activeIntervalMinutes: number
  /** 空闲间隔：其余时间使用的检查间隔（整数分钟，5..10080），不得小于活跃间隔 */
  idleIntervalMinutes: number
  /** 连续不达标处罚次数阈值（1..5）：定时检查与计划立即执行的阈值不达标须连续达到该次数才处罚 */
  penaltyFailureThreshold: number
  /** 当前连续有效不达标次数（后端始终返回，非负整数；待确认时 > 0） */
  consecutiveFailures: number
  penaltyThreshold: number
  penaltyAction: ModelQualityPenaltyAction
  recoveryIntervalMinutes: number
  enabled: boolean
  executionState: ModelQualityScheduleExecutionState
  /** 触发 executionState=blocked_account 时的账户状态快照（如 disabled/quality_isolated） */
  accountStatus?: string
  revision: number
  customQuestionIds?: string[]
  nextRunAt: string
  lastRunId?: string
  lastRunAt?: string
  lastRunStatus?: Exclude<ModelCheckStatus, 'running'>
  lastRunScore?: number | null
  currentEnforcementAction?: ModelQualityPenaltyAction
  currentEnforcementRecoveryDueAt?: string
  createdAt: string
  updatedAt: string
}

export interface ModelQualityScheduleListParams {
  page?: number
  pageSize?: number
  includeModelTargets?: 1
  accountId?: string
}

export interface ModelQualityScheduleListResult {
  items: ModelQualitySchedule[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

export interface ModelQualityScheduleRunNowInput {
  revision?: number
  requestId?: string
}

export interface ModelQualityScheduleRunNowResult {
  scheduleId: string
  accepted: boolean
  status: 'started'
  runId: string | null
}

export interface ModelQualityScheduleRunNowBatchItem extends ModelQualityScheduleRunNowInput {
  scheduleId: string
}

export type ModelQualityScheduleRunNowBatchItemStatus = 'started' | 'already_running' | 'not_found' | 'stale_revision' | 'invalid'

export interface ModelQualityScheduleRunNowBatchItemResult {
  scheduleId: string
  accepted: boolean
  status: ModelQualityScheduleRunNowBatchItemStatus
  runId: string | null
  message: string | null
}

export interface ModelQualityScheduleRunNowBatchResult {
  results: ModelQualityScheduleRunNowBatchItemResult[]
}

export interface ModelQualityPolicySnapshot {
  manualEnforcementEnabled: boolean
  threshold: number
  action: ModelQualityPenaltyAction
  recoveryIntervalMinutes: number
  scheduleId?: string
}

export interface ModelQualityDecision {
  triggerKind: ModelCheckTriggerKind
  triggered: boolean
  hardFailure: boolean
  threshold: number
  /** 题库质量分；无题库/无分/失败占位时为 null；v1 旧记录缺失键为 undefined（显示“未记录”） */
  score: number | null
  /** 是否存在题库质量分（judgedCount>0 且 completed）；false 时不得按阈值判定 */
  scoreAvailable?: boolean
  /** 配置题库是否全部完成判定（judgedCount==configuredCount）；恢复要求 true */
  scoreComplete?: boolean
  /** 分数来源；composite=综合质量分（新运行），custom_quiz=历史题库分，无分固定空字符串 */
  scoreBasis?: 'composite' | 'custom_quiz' | ''
  /** 综合计分（r6）：题库分（0–100 或无分 null）；历史运行缺失 */
  quizScore?: number | null
  /** 综合计分（r6）：辅助项扣分合计（≤20）；历史运行缺失 */
  auxDeduction?: number
  /** 连续不达标处罚次数阈值快照；仅定时检查与计划立即执行写入，其余与历史运行缺失（undefined=「未记录」） */
  penaltyFailureThreshold?: number | null
  /** 本次运行计入后的连续有效不达标次数；仅定时检查与计划立即执行写入，其余与历史运行缺失（undefined=「未记录」） */
  consecutiveFailures?: number | null
  /** true 表示本次阈值不达标尚未凑够次数（未处罚）；缺失按 false 展示 */
  confirmationPending?: boolean
  configuredAction: ModelQualityPenaltyAction | null
  result: ModelQualityEnforcementResult | null
  reasonCodes: string[]
  beforeStatus?: import('./base').AccountStatus
  afterStatus?: import('./base').AccountStatus
  recoveryDueAt?: string
  enforcementId?: string
  generation?: number
  healthSyncResult?: 'applied' | 'pending_retry' | 'failed'
  healthStatHour?: string
  message: string
  decidedAt: string
}

export interface ModelCheckRunListParams {
  systemAccountId?: string
  page?: number
  pageSize?: number
  targetType?: ModelCheckTargetType
  targetId?: string
  model?: ModelCheckModel
  level?: ModelCheckLevel
  status?: ModelCheckStatus
  triggerKind?: ModelCheckTriggerKind
  startAt?: string
  endAt?: string
}

export interface ModelQualityScheduleMutationInput {
  accountId: string
  scope?: 'model'
  protocol?: string
  model: string
  /** 两档间隔（POST 必填 5..10080 整数分钟，空闲不小于活跃）与连续不达标处罚次数（必填 1..5 整数） */
  activeIntervalMinutes: number
  idleIntervalMinutes: number
  penaltyFailureThreshold: number
  penaltyThreshold: number
  penaltyAction: ModelQualityPenaltyAction
  recoveryIntervalMinutes: number
  customQuestionIds?: string[]
  enabled?: boolean
  expectedRevision?: number
}

export type ModelQualitySchedulePatchInput = {
  expectedRevision: number
} & Partial<Pick<ModelQualityScheduleMutationInput,
  'model' | 'activeIntervalMinutes' | 'idleIntervalMinutes' | 'penaltyFailureThreshold' | 'penaltyThreshold' | 'penaltyAction' | 'recoveryIntervalMinutes' | 'customQuestionIds' | 'enabled'>>

export type ModelCheckQuestionStatus = 'pending' | 'approved' | 'rejected'

export interface ModelCheckQuestionBankItem {
  id: string
  title: string
  questionText: string
  /** 参考答案全员可见（题库共享契约），必填非空恒返回 */
  referenceAnswer: string
  /** 评分要点全员可见（题库共享契约），未填写时为空数组 */
  keyPoints: string[]
  status: ModelCheckQuestionStatus
  rejectReason?: string
  createdBy: string
  /** 创建者系统账户显示名；仅管理面透出，自助面缺失 */
  createdByName?: string
  /** 系统内置题标记：seed 预置、不可编辑/删除/审核 */
  isBuiltin?: boolean
  createdAt: string
  updatedAt: string
  reviewedAt?: string
  /** 审核人系统账户 id；仅管理面透出，自助面恒为 null */
  reviewedBy?: string | null
}

export interface ModelCheckQuestionBankListParams {
  status?: ModelCheckQuestionStatus
  keyword?: string
  page?: number
  pageSize?: number
}

export interface ModelCheckQuestionBankListResult {
  items: ModelCheckQuestionBankItem[]
  total: number
  page: number
  pageSize: number
}

export interface ModelCheckQuestionBankMutationInput {
  title: string
  questionText: string
  referenceAnswer: string
  keyPoints?: string[]
  /** 可用性测试凭证：提交门禁仅放行「测试通过且内容未变」的提交 */
  testId: string
}

export interface ModelCheckQuestionBankReviewInput {
  action: 'approve' | 'reject'
  reason?: string
}

export interface ModelCheckQuestionBankTestInput {
  questionText: string
  referenceAnswer: string
  keyPoints?: string[]
  accountId: string
  model: string
}

export interface ModelCheckQuestionBankTestKeyPointResult {
  point: string
  met: boolean
  note?: string
}

export type ModelCheckQuestionBankTestVerdict = 'pass' | 'fail' | 'invalid' | 'request_failed'

export type ModelCheckQuestionAlignment = 'aligned' | 'misaligned' | 'unknown'

export interface ModelCheckQuestionBankTestResult {
  testId: string
  verdict: ModelCheckQuestionBankTestVerdict
  questionAlignment: ModelCheckQuestionAlignment
  keyPointResults: ModelCheckQuestionBankTestKeyPointResult[]
  /** 模型作答全文（字段名沿用历史；后端仅 12000 rune 落库兜底，不再 400 摘录截断） */
  answerExcerpt?: string
  graderNote?: string
  verdictReason?: string
  httpStatus?: number
  /** request_failed 时的上游错误摘要（后端 ErrorMessage） */
  error?: string
  latencyMs: number
  accountId: string
  accountName: string
  model: string
  testedAt: string
}

export interface ModelCheckQuestionBankOption {
  id: string
  title: string
}

export interface ModelCheckQuestionBankOptionsResult {
  items: ModelCheckQuestionBankOption[]
}

export type ModelCheckQuizItemVerdict = 'passed' | 'failed' | 'unavailable'

export type ModelCheckQuizSkipReason = 'prior_terminal_failure' | 'not_reached' | 'quiz_questions_unavailable'

export interface ModelCheckQuizItem {
  questionId: string
  title: string
  verdict: ModelCheckQuizItemVerdict
  reason: string
  /** 该题未参与质量分（请求失败/题目失效/家族终止）；旧记录缺失表示按 verdict 推断 */
  excludedFromScoring?: boolean
  /** 历史只读（r6 起超时处罚退役，新运行不再产出）：超时处罚开启时该题为超时终态、按失败计入已判定题 */
  timeoutPenalized?: boolean
  /** 题库未完整执行，本题的计分状态由 excludedFromScoring 表示 */
  familyTerminal?: boolean
  /** 家族在前序题终止后本题未尝试执行 */
  unattempted?: boolean
}

// 题库唯一质量分形状（2026-12-17 起）：等权百分比，score 0–100 或无分 null。
// 旧记录（31 分池）保留历史 maxScore/deduction 原值，前端只读兼容展示，不按
// 新形状伪造缺失字段。
export interface ModelCheckQuizSummary {
  /** 历史缺键且无题目信息时配置状态未知。 */
  enabled?: boolean
  /** 至少一题获得判定（超时按失败计入的题也算已判定）；旧记录缺失时由 items 派生 */
  executed?: boolean
  /** 是否存在题库质量分（judgedCount>0） */
  scoreAvailable?: boolean
  /** 配置题是否全部完成判定（judgedCount==configuredCount 且无未尝试题） */
  scoreComplete?: boolean
  /** 配置题库题数（分母上限）；旧记录缺失时由 items 长度派生 */
  configuredCount?: number
  /** 已判定题数 = passedCount + failedCount（含超时按失败计入题） */
  judgedCount?: number
  passedCount?: number
  failedCount?: number
  /** 未获得判定的题数（请求失败/题目失效/家族终止/未尝试）；旧记录缺失时由 items 派生 */
  unjudgedCount?: number
  /** 历史只读（r6 起超时处罚退役，新运行不再产出）：未判定但按超时处罚计入失败的题数；旧记录缺失表示 0 */
  timeoutPenalizedUnjudgedCount?: number
  /** 未执行且没有任何题目项时的原因（BUG-0381）；quiz_questions_unavailable 表示配置题运行时失效 */
  skipReason?: ModelCheckQuizSkipReason
  /** 题库质量分 0–100；无分固定 null（不省略），前端按 scoreAvailable=false 显示“未计分” */
  score: number | null
  /** 旧记录只读兼容（31 分池满分）；新记录不再携带 */
  maxScore?: number
  /** 旧记录只读兼容（31 分池扣分）；新记录不再携带 */
  deduction?: number
  items: ModelCheckQuizItem[]
}

// 综合计分（r6 §5.1）：resultSummary.auxiliaryScore 承载关键辅助项扣分与逐项
// 明细；历史运行无该键。weight/deducted 单位为分；计分项 failed 满权、warning 半权。
export interface ModelCheckAuxiliaryScoreItem {
  kind: string
  status: ModelCheckItemStatus
  weight: number
  deducted: number
}

export interface ModelCheckAuxiliaryScore {
  deduction: number
  maxDeduction: number
  items: ModelCheckAuxiliaryScoreItem[]
}

export interface ModelCheckRunSummary {
  id: string
  systemAccountId?: string
  actorSystemAccountId?: string
  providerCode: string
  targetType: ModelCheckTargetType
  targetId: string
  targetName?: string
  targetOwnerSystemAccountId?: string
  accountId?: string
  groupId?: string
  apiKeyId?: string
  model: ModelCheckModel
  /** 仅供历史判别（likely 初步判断等），无界面展示；新运行固定 'standard' */
  profile: ModelCheckProfile
  triggerKind: ModelCheckTriggerKind
  scheduleId?: string
  level: ModelCheckLevel
  score: number
  maxScore: number
  /** API 派生：status='completed' && maxScore>0；无分/占位运行 false，前端据此隐藏数字分数 */
  scoreAvailable?: boolean
  status: ModelCheckStatus
  message: string
  traceId?: string
  probeSetVersion: string
  startedAt: string
  finishedAt?: string
  durationMs?: number
  requestSummary?: Record<string, unknown>
  resultSummary?: Record<string, unknown>
  policySnapshot?: ModelQualityPolicySnapshot
  qualityDecision?: ModelQualityDecision
  errorCode?: string
  errorMessage?: string
  createdAt: string
  updatedAt: string
}

export interface ModelCheckCheckResult {
  id: string
  runId: string
  itemKey: string
  itemType: string
  status: ModelCheckItemStatus
  score: number
  maxScore: number
  durationMs?: number
  traceId?: string
  evidenceSummary: Record<string, unknown>
  errorCode?: string
  errorMessage?: string
  createdAt: string
  updatedAt: string
}

export interface ModelCheckRunDetail extends ModelCheckRunSummary {
  requestSummary: Record<string, unknown>
  resultSummary: Record<string, unknown>
  checks: ModelCheckCheckResult[]
}

export type ModelCheckRunListItem = Pick<ModelCheckRunSummary,
  | 'id'
  | 'systemAccountId'
  | 'providerCode'
  | 'targetType'
  | 'targetId'
  | 'targetName'
  | 'model'
  | 'profile'
  | 'triggerKind'
  | 'level'
  | 'score'
  | 'maxScore'
  | 'scoreAvailable'
  | 'status'
  | 'message'
  | 'durationMs'
  | 'errorMessage'
  | 'createdAt'
>

export interface ModelCheckRunListResult {
  items: ModelCheckRunListItem[]
  page: number
  pageSize: number
  total: number
  hasMore: boolean
}

export interface ActiveModelCheckRunSummary {
  runId?: string
  traceId?: string
  targetId?: string
  targetName?: string
  model?: string
  profile?: ModelCheckProfile
  startedAt: string
  stopRequested: boolean
}

export interface ModelCheckStopResult {
  stopped: boolean
  active: ActiveModelCheckRunSummary | null
}

export type ModelCheckProgressEvent = {
  type: 'run_started'
  message: string
  targetId: string
  targetName?: string
  model: string
  /** 历史事件可能仍带 quick/full；仅内部判别，界面不再展示档位 */
  profile?: ModelCheckProfile
} | {
  type: 'run_created'
  message: string
  runId: string
  traceId: string
  startedAt: string
} | {
  type: 'probe_started'
  message: string
  itemKey: string
  method: 'GET' | 'POST'
  path: string
} | {
  type: 'probe_completed'
  message: string
  itemKey: string
  traceId: string
  statusCode: number
  success: boolean
  durationMs: number
  requestModel?: string
  expectedModel?: string
  upstreamModel?: string
  modelMappingApplied?: boolean
  modelMappingSource?: string
  sourceEndpointFamily?: string
  upstreamEndpointFamily?: string
  responseModel?: string
  outputPreview?: string
} | {
  type: 'item_completed'
  message: string
  itemKey: string
  itemType: string
  status: ModelCheckItemStatus
  /** 新运行所有项恒 0（逐项不再计分）；仅历史旧记录存在 maxScore>0 计分项 */
  score: number
  maxScore: number
  traceId?: string
  durationMs?: number
  /** 证据存在 terminalFailure=true（家族级标志；未必终止整轮） */
  terminalFailure?: boolean
  /** terminalFailure 是否真正终止目标套件；token/可信对照项可能为 false */
  terminalStopsRun?: boolean
  /** 题库未完整执行，不能据此判断单题是否计分，旧后端缺失 */
  familyTerminal?: boolean
  /** 题库题目标题；itemKey 里的 questionId 不可读时终端用此显示 */
  questionTitle?: string
  /** 实际传输尝试次数；旧后端/无重试证据时缺失 */
  attemptCount?: number
  /** 本轮是否未形成完整质量证据 */
  modelCheckUnverified?: boolean
} | {
  type: 'quality_decision'
  triggered: boolean
  /** 题库质量分；无题库/无分/失败占位时为 null */
  score: number | null
  /** 是否存在题库质量分（judgedCount>0 且 completed） */
  scoreAvailable: boolean
  threshold: number
  hardFailure: boolean
  configuredAction: ModelQualityPenaltyAction
  message: string
} | {
  type: 'quality_enforcement_started'
  action: ModelQualityPenaltyAction
  message: string
} | {
  type: 'quality_enforcement_completed'
  action: ModelQualityPenaltyAction
  result: ModelQualityEnforcementResult
  beforeStatus?: import('./base').AccountStatus
  afterStatus?: import('./base').AccountStatus
  recoveryDueAt?: string
  message: string
} | {
  type: 'quality_health_sync'
  result: 'applied' | 'pending_retry' | 'failed'
  statHour: string
  message: string
} | {
  type: 'run_completed'
  message: string
  runId: string
  status: ModelCheckStatus
  level: ModelCheckLevel
  score: number
  maxScore: number
  /** 派生：status==='completed' && maxScore>0；缺失表示旧后端 */
  scoreAvailable?: boolean
  /** 题库是否全部完成判定；缺失表示旧后端 */
  scoreComplete?: boolean
  durationMs?: number
  /** 本轮是否未形成完整质量证据；缺失表示旧后端，不得当作 false */
  modelCheckUnverified?: boolean
  /** 配置了题库时为 true；缺失表示旧后端 */
  customQuizEnabled?: boolean
  /** 题库实际执行状态；至少一题获得判定即 true，缺失表示旧后端或未配置 */
  customQuizExecuted?: boolean
  /** 是否存在题库质量分；缺失表示旧后端 */
  customQuizScoreAvailable?: boolean
  /** 配置题是否全部完成判定；缺失表示旧后端 */
  customQuizScoreComplete?: boolean
  /** 已判定题数（passed+failed，含超时按失败计入题）；缺失表示旧后端 */
  customQuizJudgedCount?: number
  /** 配置题库题数；缺失表示旧后端 */
  customQuizConfiguredCount?: number
  /** 题库未获得判定的题数；>0 表示部分执行或全部未判定 */
  customQuizUnjudgedCount?: number
  /** 题库未到达/不可用时的原因；缺失且 enabled=true、executed=false 表示已到达但未获得判定 */
  customQuizSkipReason?: ModelCheckQuizSkipReason
  /** 综合计分（r6）：辅助项扣分合计（≤20）；缺失表示旧后端，不得当作 0 */
  auxDeduction?: number
}
