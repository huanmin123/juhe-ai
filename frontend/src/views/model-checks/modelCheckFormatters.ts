import { formatDateTime, formatMillisecondsAsSeconds } from '@/shared/formatters'
import { providerDisplayName } from '@/shared/providerDisplay'
import type {
  ModelCheckAuxiliaryScore,
  ModelCheckAuxiliaryScoreItem,
  ModelCheckCheckResult,
  ModelCheckItemStatus,
  ModelCheckLevel,
  ModelCheckQuestionBankItem,
  ModelCheckQuestionBankTestVerdict,
  ModelCheckQuestionStatus,
  ModelCheckQuizItem,
  ModelCheckQuizItemVerdict,
  ModelCheckQuizSkipReason,
  ModelCheckQuizSummary,
  ModelCheckRunSummary,
  ModelCheckStatus,
  ModelCheckTriggerKind,
  ModelQualitySchedule,
  ModelQualityScheduleExecutionState
} from '@/types/domain'

export type ModelCheckTerminalLineLevel = 'info' | 'success' | 'warning' | 'error' | 'muted'

export const modelCheckStatusOptions: Array<{ label: string; value: ModelCheckStatus }> = [
  { label: '检测中', value: 'running' },
  { label: '已完成', value: 'completed' },
  { label: '失败', value: 'failed' },
  { label: '已取消', value: 'canceled' }
]

export const modelCheckLevelOptions: Array<{ label: string; value: ModelCheckLevel }> = [
  { label: '高可信', value: 'high_confidence' },
  { label: '较可信', value: 'likely' },
  { label: '不确定', value: 'uncertain' },
  { label: '疑似不符', value: 'suspicious' },
  { label: '不可检测', value: 'unavailable' }
]

export function providerText(value: ModelCheckRunSummary['providerCode']): string {
  return providerDisplayName(value)
}

export function statusText(value: ModelCheckStatus): string {
  return modelCheckStatusOptions.find((item) => item.value === value)?.label ?? value
}

export function statusColor(value: ModelCheckStatus): string {
  if (value === 'completed') return 'green'
  if (value === 'failed') return 'red'
  if (value === 'running') return 'blue'
  return 'default'
}

export function triggerKindText(value: ModelCheckTriggerKind): string {
  if (value === 'scheduled') return '定时检查'
  if (value === 'quality_recovery') return '质量恢复'
  if (value === 'schedule_now') return '计划立即执行'
  return '手动检查'
}

export function triggerKindColor(value: ModelCheckTriggerKind): string {
  if (value === 'scheduled') return 'purple'
  if (value === 'quality_recovery') return 'orange'
  if (value === 'schedule_now') return 'cyan'
  return 'blue'
}

export function executionStateText(value: ModelQualityScheduleExecutionState): string {
  if (value === 'paused') return '已暂停'
  if (value === 'running') return '执行中'
  if (value === 'blocked_account') return '账户阻塞'
  if (value === 'queued') return '排队中'
  return '已启用'
}

export function executionStateColor(value: ModelQualityScheduleExecutionState): string {
  if (value === 'paused') return 'default'
  if (value === 'running') return 'processing'
  if (value === 'blocked_account') return 'warning'
  if (value === 'queued') return 'gold'
  return 'green'
}

// —— 定时计划两档间隔与连续不达标处罚（两档间隔契约）——
// 检查频率两档显示：两档相等时与单一间隔同形（每 X 分钟），否则显示活跃 / 空闲两档。
export function scheduleIntervalText(
  item: Pick<ModelQualitySchedule, 'activeIntervalMinutes' | 'idleIntervalMinutes'>
): string {
  if (item.activeIntervalMinutes === item.idleIntervalMinutes) return `每 ${item.activeIntervalMinutes} 分钟`
  return `活跃每 ${item.activeIntervalMinutes} 分钟 / 空闲每 ${item.idleIntervalMinutes} 分钟`
}

// 不达标处理摘要：处罚次数为 1 时与旧行为一致（低于 X 分），大于 1 时加「连续 N 次」前缀。
export function schedulePenaltySummaryText(
  item: Pick<ModelQualitySchedule, 'penaltyThreshold' | 'penaltyFailureThreshold'>
): string {
  if (item.penaltyFailureThreshold > 1) return `连续 ${item.penaltyFailureThreshold} 次低于 ${item.penaltyThreshold} 分`
  return `低于 ${item.penaltyThreshold} 分`
}

// 待确认的不达标：consecutiveFailures > 0 时展示「不达标待确认 n/N」，否则不显示。
export function schedulePendingFailuresText(
  item: Pick<ModelQualitySchedule, 'consecutiveFailures' | 'penaltyFailureThreshold'>
): string | undefined {
  if (item.consecutiveFailures > 0) return `不达标待确认 ${item.consecutiveFailures}/${item.penaltyFailureThreshold}`
  return undefined
}

// 两档间隔范围（整数 5..10080）：返回提示文案，undefined 表示通过。
export function scheduleIntervalRangeViolation(value: number): string | undefined {
  return Number.isInteger(value) && value >= 5 && value <= 10080 ? undefined : '请输入 5 到 10080 的整数'
}

// 两档间隔联合校验（表单两向与保存守卫共用）：空闲小于活跃时的提示文案。
export function scheduleIntervalViolation(activeIntervalMinutes: number, idleIntervalMinutes: number): string | undefined {
  return idleIntervalMinutes < activeIntervalMinutes ? '空闲间隔不能小于活跃间隔' : undefined
}

// 连续不达标处罚次数范围（整数 1..5）：返回提示文案，undefined 表示通过。
export function schedulePenaltyFailureRangeViolation(value: number): string | undefined {
  return Number.isInteger(value) && value >= 1 && value <= 5 ? undefined : '请输入 1 到 5 的整数'
}

export function levelText(value: ModelCheckLevel): string {
  return modelCheckLevelOptions.find((item) => item.value === value)?.label ?? value
}

export function levelColor(value: ModelCheckLevel): string {
  if (value === 'high_confidence') return 'green'
  if (value === 'likely') return 'blue'
  if (value === 'uncertain') return 'orange'
  if (value === 'suspicious') return 'red'
  return 'default'
}

export function checkStatusText(value: NonNullable<ModelCheckCheckResult['status']>): string {
  if (value === 'passed') return '通过'
  if (value === 'warning') return '需关注'
  if (value === 'failed') return '失败'
  if (value === 'skipped') return '未执行'
  return value
}

export function checkStatusColor(value: NonNullable<ModelCheckCheckResult['status']>): string {
  if (value === 'passed') return 'green'
  if (value === 'warning') return 'orange'
  if (value === 'failed') return 'red'
  if (value === 'skipped') return 'default'
  return 'default'
}

// 逐项分数展示口径与后端常规计分排除一致：仅 maxScore>0 且非 skipped 的项计入
// 分数；解题库 familyTerminal 未计分项虽保留原始得分，也不展示逐项分数。
// 超时处罚开启时后端可能把超时项计入总分（非题库项补分母得 0 分，题库题按
// MaxScore-Score 扣分），但本函数只描述该项自身展示，不伪造逐项分数。
export function modelCheckCheckHasScore(
  check: Pick<ModelCheckCheckResult, 'status' | 'maxScore'> & { familyTerminal?: boolean }
): boolean {
  return check.familyTerminal !== true && check.maxScore > 0 && check.status !== 'skipped'
}

export function formatModelCheckDuration(value?: number): string {
  return formatMillisecondsAsSeconds(value)
}

export function evidenceCompletenessText(run: Pick<ModelCheckRunSummary, 'resultSummary'>): string {
  const summary = recordValue(run.resultSummary?.evidenceCompleteness)
  const score = numberValue(summary?.evidenceCompletenessScore)
  const scored = numberValue(summary?.scoredEvidenceProbeCount)
  const total = numberValue(summary?.evidenceProbeCount)
  if (score === undefined || scored === undefined || total === undefined || total <= 0) return '-'
  return `${scored} / ${total}（${score}%）`
}

export const modelCheckQuestionStatusOptions: Array<{ label: string; value: ModelCheckQuestionStatus }> = [
  { label: '待审核', value: 'pending' },
  { label: '已通过', value: 'approved' },
  { label: '已驳回', value: 'rejected' }
]

export function questionStatusText(value: ModelCheckQuestionStatus): string {
  return modelCheckQuestionStatusOptions.find((item) => item.value === value)?.label ?? value
}

export function questionStatusColor(value: ModelCheckQuestionStatus): string {
  if (value === 'approved') return 'green'
  if (value === 'rejected') return 'red'
  return 'gold'
}

// 题库场景的时间展示去掉毫秒段：formatDateTime 保留全站统一的毫秒精度，
// 但题目卡片与详情的提交/审核时间只需秒级，毫秒只有噪音。
export function questionBankDateTimeText(value?: string): string {
  const formatted = formatDateTime(value)
  return formatted.replace(/\.(\d{1,6})(\s|$)/, '$2')
}

// 题库提交人展示文本：管理面透出 createdByName；缺省（自助面或名称解析
// 失败的存量行）回退显示创建者 id，保证字段不会静默消失。
export function questionCreatorText(item: Pick<ModelCheckQuestionBankItem, 'createdByName' | 'createdBy'>): string {
  return item.createdByName?.trim() || item.createdBy
}

export function quizVerdictText(value: ModelCheckQuizItemVerdict): string {
  if (value === 'passed') return '通过'
  if (value === 'failed') return '未通过'
  return '不可判定'
}

export function quizVerdictColor(value: ModelCheckQuizItemVerdict): string {
  if (value === 'passed') return 'green'
  if (value === 'failed') return 'red'
  return 'default'
}

// 题库逐题判定只在“没有判定且原始证据是请求失败”时显示请求失败；
// 家族 terminal 会给已判定题追加 requestFailure，不能用它覆盖 passed/failed。
export function quizItemRequestFailed(item: ModelCheckQuizItem, evidence?: Record<string, unknown>): boolean {
  return item.verdict === 'unavailable' && evidence?.requestFailure === true
}

export function quizItemVerdictText(item: ModelCheckQuizItem, requestFailed: boolean): string {
  return requestFailed ? '请求失败' : quizVerdictText(item.verdict)
}

export function quizItemVerdictColor(item: ModelCheckQuizItem, requestFailed: boolean): string {
  return requestFailed ? 'warning' : quizVerdictColor(item.verdict)
}

// 题库可用性测试 verdict 的展示文案：颜色只作辅助语义，四态文案始终保留。
export function questionTestVerdictText(value: ModelCheckQuestionBankTestVerdict): string {
  if (value === 'pass') return '通过'
  if (value === 'fail') return '未通过'
  if (value === 'invalid') return '无法判定'
  return '请求失败'
}

// 取值方式与 quizVerdictColor 保持一致：喂 a-tag :color 的 AntD 预设/状态色字面量。
export function questionTestVerdictColor(value: ModelCheckQuestionBankTestVerdict): string {
  if (value === 'pass') return 'green'
  if (value === 'fail') return 'red'
  if (value === 'invalid') return 'default'
  return 'warning'
}

// 题库提交门禁的内容指纹：题面与参考答案按 trim 归一，评分要点按原顺序参与。
// 与可用性测试通过时的指纹一致才允许提交；标题不参与（不影响判题）。
export function questionDraftKey(questionText: string, referenceAnswer: string, keyPoints: readonly string[]): string {
  return JSON.stringify([questionText.trim(), referenceAnswer.trim(), [...keyPoints]])
}

// 题库汇总解析（题库唯一质量分形状，2026-12-17 起）：
// - 新形状 score=null 表示无分（未配置/题目失效/全部未判定），scoreAvailable
//   按后端显式布尔解析；score 为 0–100 数值表示存在质量分。
// - 旧记录（31 分池）保留历史 score/maxScore/deduction 原值做只读兼容展示，
//   缺失的新字段（scoreAvailable/configuredCount 等）不伪造，由展示层派生。
export function modelCheckQuizSummary(resultSummary: Record<string, unknown> | undefined): ModelCheckQuizSummary | undefined {
  const value = recordValue(resultSummary?.customQuiz)
  if (!value) return undefined
  const items = Array.isArray(value.items)
    ? value.items.flatMap((raw): ModelCheckQuizItem[] => {
        const item = recordValue(raw)
        const verdict = item?.verdict
        if (!item || (verdict !== 'passed' && verdict !== 'failed' && verdict !== 'unavailable')) return []
        return [{
          questionId: typeof item.questionId === 'string' ? item.questionId : '',
          title: typeof item.title === 'string' ? item.title : '',
          verdict,
          reason: typeof item.reason === 'string' ? item.reason : '',
          excludedFromScoring: item.excludedFromScoring === true ? true : undefined,
          timeoutPenalized: item.timeoutPenalized === true ? true : undefined,
          familyTerminal: item.familyTerminal === true ? true : undefined,
          unattempted: item.unattempted === true ? true : undefined
        }]
      })
    : []
  const skipReason = modelCheckQuizSkipReason(value)
  const configuredCount = numberValue(value.configuredCount)
  const hasQuestions = items.length > 0 || skipReason !== undefined || (configuredCount ?? 0) > 0
  return {
    enabled: typeof value.enabled === 'boolean' ? value.enabled : hasQuestions ? true : undefined,
    executed: modelCheckQuizExecuted(value, items),
    scoreAvailable: typeof value.scoreAvailable === 'boolean' ? value.scoreAvailable : undefined,
    scoreComplete: typeof value.scoreComplete === 'boolean' ? value.scoreComplete : undefined,
    configuredCount,
    judgedCount: numberValue(value.judgedCount),
    passedCount: numberValue(value.passedCount),
    failedCount: numberValue(value.failedCount),
    unjudgedCount: numberValue(value.unjudgedCount) ?? items.filter((item) => item.verdict === 'unavailable').length,
    timeoutPenalizedUnjudgedCount: numberValue(value.timeoutPenalizedUnjudgedCount),
    skipReason,
    score: value.score === null ? null : numberValue(value.score) ?? null,
    maxScore: numberValue(value.maxScore),
    deduction: numberValue(value.deduction),
    items
  }
}

function modelCheckQuizSkipReason(value: Record<string, unknown>): ModelCheckQuizSkipReason | undefined {
  return value.skipReason === 'prior_terminal_failure'
    || value.skipReason === 'not_reached'
    || value.skipReason === 'quiz_questions_unavailable'
    ? value.skipReason
    : undefined
}

// —— 综合计分解析（r6 契约）——
// scoreBasis 元数据（r6）：新契约综合分运行的 resultSummary 只写 auxiliaryScore
// （deduction/maxDeduction/items）与 customQuiz，scoreBasis/quizScore/auxDeduction
// 由后端写在 qualityDecision；历史（v7 及更早）运行的 resultSummary.scoreBasis=
// 'custom_quiz' 为只读历史值，缺失新键时展示层据此走历史题库分口径。
export interface ModelCheckRunScoreMeta {
  scoreBasis?: string
  quizScore?: number | null
  auxDeduction?: number
}

export function modelCheckRunScoreMeta(resultSummary: Record<string, unknown> | undefined): ModelCheckRunScoreMeta {
  const rawBasis = resultSummary?.scoreBasis
  return {
    scoreBasis: typeof rawBasis === 'string' && rawBasis ? rawBasis : undefined,
    quizScore: resultSummary?.quizScore === null ? null : numberValue(resultSummary?.quizScore),
    auxDeduction: numberValue(resultSummary?.auxDeduction)
  }
}

export function isCompositeScoreRun(meta: Pick<ModelCheckRunScoreMeta, 'scoreBasis'>): boolean {
  return meta.scoreBasis === 'composite'
}

// composite 运行判别兜底（AI 终端与详情抽屉共用）：新契约综合分运行的
// resultSummary 不含 scoreBasis（只写 auxiliaryScore/customQuiz），后端把
// scoreBasis 写在 qualityDecision，故 meta.scoreBasis 缺失时以
// qualityDecision.scoreBasis 兜底；历史运行（custom_quiz/''）不进入综合分支。
export function isCompositeScoreRunDetail(
  meta: Pick<ModelCheckRunScoreMeta, 'scoreBasis'>,
  qualityDecisionScoreBasis?: string
): boolean {
  return isCompositeScoreRun({ scoreBasis: meta.scoreBasis ?? qualityDecisionScoreBasis })
}

// resultSummary.auxiliaryScore 严格解析：deduction/maxDeduction 缺失即视为无该
// 键（旧记录或写失败），不伪造 0 值明细。
export function modelCheckAuxiliaryScore(resultSummary: Record<string, unknown> | undefined): ModelCheckAuxiliaryScore | undefined {
  const value = recordValue(resultSummary?.auxiliaryScore)
  if (!value) return undefined
  const deduction = numberValue(value.deduction)
  const maxDeduction = numberValue(value.maxDeduction)
  if (deduction === undefined || maxDeduction === undefined) return undefined
  const rawItems = Array.isArray(value.items) ? value.items : []
  const items = rawItems.flatMap((raw): ModelCheckAuxiliaryScoreItem[] => {
    const item = recordValue(raw)
    const kind = typeof item?.kind === 'string' ? item.kind.trim() : ''
    if (!item || !kind) return []
    const status: ModelCheckItemStatus = item.status === 'passed' || item.status === 'warning' || item.status === 'failed'
      ? item.status
      : 'skipped'
    return [{
      kind,
      status,
      weight: numberValue(item.weight) ?? 0,
      deducted: numberValue(item.deducted) ?? 0
    }]
  })
  return { deduction, maxDeduction, items }
}

// 综合质量分展示段（r6 §5.3）：「综合质量分 X/100（题库分 A，辅助扣分 −B）」；
// 无分运行不显示数字（score=null → 未计分），辅助扣分照常展示。
export function compositeScoreText(
  score: number | null | undefined,
  quizScore: number | null | undefined,
  auxDeduction: number | undefined
): string {
  const quizText = quizScore === null || quizScore === undefined ? '未计分' : `${quizScore}`
  const scoreText = score === null || score === undefined ? '未计分' : `${score}/100`
  return `综合质量分 ${scoreText}（题库分 ${quizText}，辅助扣分 −${auxDeduction ?? 0}）`
}

// 逐项扣分明细（只列 deducted>0 的计分项）：「协议流式 −4 分；行为探针 −2 分」。
export function auxiliaryDeductionDetailText(items: readonly ModelCheckAuxiliaryScoreItem[]): string {
  return items
    .filter((item) => item.deducted > 0)
    .map((item) => `${checkTitleByType(item.kind, item.kind)} −${item.deducted} 分`)
    .join('；')
}

// 题库未执行判定：新数据以后端 executed 字段为准（false 即未执行，score=0）；
// 历史数据无 executed 字段时以判定结果兜底——只有拿到 passed/failed 判定的题
// 才算执行过；「全请求失败转 skipped（verdict=unavailable）」与「题目不可用」
// 的历史 run 同样视为未执行，避免被展示成 31/31 满分（与后端 executed 语义
// 对齐：拿到判定才算执行）。
function modelCheckQuizExecuted(value: Record<string, unknown>, items: ModelCheckQuizItem[]): boolean {
  if (value.executed === true) return true
  if (value.executed === false) return false
  return items.some((item) => item.verdict === 'passed' || item.verdict === 'failed')
}

export function checkTitle(check: ModelCheckCheckResult): string {
  const base = checkTitleByType(check.itemType, check.itemKey)
  const questionTitle = typeof check.evidenceSummary?.questionTitle === 'string' ? check.evidenceSummary.questionTitle.trim() : ''
  return questionTitle ? `${base} · ${questionTitle}` : base
}

export function visibleModelCheckChecks(checks: ModelCheckCheckResult[]): ModelCheckCheckResult[] {
  return checks.filter((check) => {
    if (check.itemType !== 'responses_basic' && check.itemType !== 'protocol_basic') return true
    return check.evidenceSummary.success !== true || check.evidenceSummary.modelMismatch === true
  })
}

export function checkTitleByType(itemType: string, itemKey: string): string {
  const labels: Record<string, string> = {
    responses_basic: 'Responses 非流式',
    responses_stream: 'Responses 流式',
    protocol_basic: '协议非流式',
    protocol_stream: '协议流式',
    structured_output: '结构化输出',
    tool_calling: '工具调用',
    usage_shape: 'Usage 字段',
    token_integrity: 'Token 用量诊断',
    behavior_probe: '行为探针',
    long_context: '长上下文找针',
    stability: '稳定性探针',
    cross_model: '辅助模型对照',
    distribution_similarity: '分布相似度对照',
    trusted_comparison: '可信对比',
    custom_quiz: '题库测试',
    astra_constants: 'Astra 专项探针',
    identity_selfreport: '身份自报一致性',
    identity_extraction: '指令完整性复读',
    identity_anchor: '推理锚点题',
    sampling_statistics: '采样统计分析',
    // 可信对比家族（suite.go RunTrustedComparison）：distribution 是未挂可信
    // 对比账户时的中性跳过项；trusted_comparison.comparison 是可信对比核心
    // 探针；comparison_evidence 是证据不完整 / 负证据的核验提示项。
    // comparison 是聚合行本身（appendComparisonUnavailable 与对比套件都写
    // Kind="comparison"），row.ItemType 直接取 Kind，需要独立标题。
    distribution: '分布对照',
    comparison: '可信对比',
    'trusted_comparison.comparison': '可信对比核心探针',
    comparison_evidence: '可信对比证据核验',
    execution: '检测执行'
  }
  return labels[itemType] ?? itemKey
}

export function progressItemTitle(itemKey: string, itemType?: string): string {
  if (itemKey.includes('.distribution.')) return '分布相似度采样'
  return checkTitleByType(itemType ?? itemKey.split('.').pop() ?? itemKey, itemKey)
}

// trustReport.reasonCodes 分组：后端 trust.go 会把「证据覆盖缺口」类码与真正的异常码
// 混在同一数组输出。缺口码形态：裸族名（该族完全未覆盖）、<family>_partial（该族证据
// 不完整）、<family>_evidence_insufficient（该族证据不足）、<family>_not_applicable
// （该族不适用），以及 model_response_evidence_unavailable（没有模型响应可取证）。
// 展示时拆成两组，避免把覆盖缺口误读成异常原因。
const trustCoverageFamilies: readonly string[] = [
  'token_integrity',
  'stability',
  'distribution',
  'usage_shape',
  'behavior_probe',
  'long_context',
  'sampling_statistics',
  'cross_model'
]

export function splitTrustReasonCodes(codes: readonly string[]): { anomalies: string[]; coverage: string[] } {
  const anomalies: string[] = []
  const coverage: string[] = []
  for (const code of codes) {
    const isCoverage = code.endsWith('_partial')
      || code.endsWith('_evidence_insufficient')
      || code.endsWith('_not_applicable')
      || code === 'model_response_evidence_unavailable'
      || trustCoverageFamilies.includes(code)
    if (isCoverage) coverage.push(code)
    else anomalies.push(code)
  }
  return { anomalies, coverage }
}

// 覆盖缺口码的中文文案：按族名 + 后缀形态归位；族名不在表内的带后缀码与未知码
// 回退「未知原因码」，不静默吞掉。
export function trustCoverageCodeText(code: string): string {
  const familyLabels: Record<string, string> = {
    token_integrity: 'Token 用量诊断',
    stability: '稳定性探针',
    distribution: '分布对照',
    usage_shape: 'Usage 字段',
    behavior_probe: '行为探针',
    long_context: '长上下文找针',
    sampling_statistics: '采样统计分析',
    cross_model: '辅助模型对照'
  }
  if (code === 'model_response_evidence_unavailable') return '模型响应证据不可用'
  const familyText = (suffix: string, text: (familyLabel: string) => string): string | undefined => {
    if (!code.endsWith(suffix)) return undefined
    const familyLabel = familyLabels[code.slice(0, code.length - suffix.length)]
    return familyLabel === undefined ? undefined : text(familyLabel)
  }
  return familyText('_evidence_insufficient', (familyLabel) => `${familyLabel}证据不足`)
    ?? familyText('_partial', (familyLabel) => `${familyLabel}未形成完整证据`)
    ?? familyText('_not_applicable', (familyLabel) => `${familyLabel}不适用`)
    ?? (familyLabels[code] !== undefined ? `${familyLabels[code]}未覆盖` : undefined)
    ?? `未知原因码：${code}`
}

// 异常原因码中文映射：自 Drawer 内联表迁出，内容保持不变（空数组的占位文案由
// 分组拼接处负责）。
export function trustReasonCodeText(code: string): string {
  return ({
    proportional_padding: '差分斜率疑似比例灌水',
    slope_warning: '差分斜率偏离待复核',
    bucket_rounding: '上游用量疑似分桶取整',
    fixed_intercept_padding: '固定输入 Token 开销超过已校准强判阈值',
    fixed_intercept_calibration_pending: '固定输入 Token 开销基线等待真实样本校准',
    reported_usage_missing: '上游未返回完整输入 Token',
    reported_usage_incompatible: '上游 usage 口径与总输入不兼容',
    configured_model_mapping: '已配置模型映射',
    undeclared_response_model_mismatch: '响应模型与请求不一致',
    protocol_check_failed: '协议探针未通过',
    tokenizer_calibration_unavailable: '尚无 Tokenizer 校准结果',
    population_baseline_unavailable: '群体基线尚未形成',
    paired_models_collapsed: '配对模型行为距离异常收缩，疑似同源',
    closer_to_lower_model_baseline: '行为特征更接近较低版本模型基线',
    identity_population_outlier: '身份特征偏离 leave-one-upstream-out 群体基线',
    population_drift_protected: '群体发生共同漂移，已暂停强身份结论',
    cross_model_mismatch: '辅助模型对照不一致',
    token_integrity_anomaly: 'Token 用量诊断异常',
    // 投影落库时按模型映射状态归一叠加（trust_store.go upsertTrustLatest）。
    mapping_status_conflict: '模型映射状态观测互相冲突',
    mapping_status_invalid: '模型映射状态取值异常'
  } as Record<string, string>)[code] ?? `未知原因码：${code}`
}

export function terminalLevelForCheckStatus(status: ModelCheckCheckResult['status']): ModelCheckTerminalLineLevel {
  if (status === 'passed') return 'success'
  if (status === 'warning') return 'warning'
  if (status === 'failed') return 'error'
  return 'muted'
}

// 检测项消息翻译：后端 modelcheckprobe 探针失败时写入的是英文原始消息（probe.go），
// 展示层精确匹配已知形态翻译为中文；未匹配的消息原样保留，不吞错误细节。
export function translateProbeMessage(message: string): string {
  if (message === 'J3b probe timed out') return '探针请求超时（上游未在预算内完成响应）'
  if (message === 'J3b probe canceled') return '探针已取消'
  if (message === 'J3b model check canceled without quality evidence') return '检测在形成质量结果前被取消'
  const requestFailedPrefix = 'J3b upstream request failed: '
  if (message.startsWith(requestFailedPrefix)) {
    return `上游请求失败：${translateDispatchAdmission(message.slice(requestFailedPrefix.length))}`
  }
  if (message === 'J3b upstream response read failed') return '上游响应读取失败'
  if (message === 'J3b upstream response exceeded limit') return '上游响应超过大小上限'
  if (message === 'J3b OAuth Codex response stream incomplete') return 'OAuth Codex 响应流未完成'
  const httpMatch = /^J3b upstream returned HTTP (\d+)$/.exec(message)
  if (httpMatch) return `上游返回 HTTP ${httpMatch[1]}`
  return translateReasonCode(message)
}

const reasonCodeText: Record<string, string> = {
  protocol_scope_not_applicable: '当前协议不适用该检测项',
  provider_scope_not_applicable: '当前供应商不适用该检测项',
  model_catalog_scope_not_applicable: '模型不在当前目录，该项不适用',
  tokenizer_snapshot_not_attached: '缺少 Tokenizer 快照，Token 用量诊断未执行',
  model_limit_snapshot_not_attached: '缺少模型限额快照，长上下文检测未执行',
  model_limit_snapshot_invalid: '模型限额快照无效，长上下文检测未执行',
  trusted_comparison_not_attached: '未配置可信对比账户',
  comparison_model_unavailable: '可信对比模型不可用',
  quiz_questions_unavailable: '配置的题目在运行时全部失效'
}

function translateReasonCode(message: string): string {
  return reasonCodeText[message] ?? translateDispatchAdmission(message)
}

// 题库 items[].reason 是完整中文句子，里面可能嵌入内部准入标识；这里做子串
// 替换而不是整句替换，保留“请求未完成：”“（尝试 N/M 次）”等上下文。
export function translateQuizReason(reason: string): string {
  const text = reason.trim()
  if (!text) return '-'
  if (reasonCodeText[text]) return reasonCodeText[text]
  return text
    .replace(/gateway dispatch key-model admission busy/g, 'Key 模型并发槽已满（同账户同模型）')
    .replace(/gateway dispatch key-model admission blocked/g, 'Key 模型运行态禁止前台请求（屏蔽或冷却中）')
    .replace(/gateway dispatch account circuit admission blocked/g, '账户电路短屏蔽中（同账户近期失败退避）')
}

// Key 模型准入的 busy/blocked 是内部错误标识，直接展示会让用户误以为账户
// 被熔断；两者语义不同：busy 是并发槽满（可等待重试），blocked 是运行态
// 禁止前台请求（屏蔽/冷却中）（BUG-0380/BUG-0381）。
function translateDispatchAdmission(message: string): string {
  if (message.includes('gateway dispatch key-model admission busy')) {
    return 'Key 模型并发槽已满（同账户同模型），等待在途请求结束后可重试'
  }
  if (message.includes('gateway dispatch key-model admission blocked')) {
    return 'Key 模型运行态禁止前台请求（屏蔽或冷却中）'
  }
  if (message.includes('gateway dispatch account circuit admission blocked')) {
    return '账户电路短屏蔽中（同账户近期失败退避）'
  }
  return message
}

function nonEmptyText(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value.trim() : undefined
}

// 消息三级回退：evidenceSummary.message → evidenceSummary.error（custom_quiz 失败证据
// 把错误放在 error 键）→ check.errorMessage，全部为空才视为无消息；结果统一过
// translateProbeMessage，已知探针英文消息翻译为中文。
export function checkMessage(check: ModelCheckCheckResult): string | undefined {
  const message = nonEmptyText(check.evidenceSummary.message)
    ?? nonEmptyText(check.evidenceSummary.error)
    ?? nonEmptyText(check.errorMessage)
  return message === undefined ? undefined : translateProbeMessage(message)
}

export function hasCheckExtra(check: ModelCheckCheckResult): boolean {
  return Object.keys(check.evidenceSummary).length > 0 || Boolean(check.traceId)
}

export function checkExtra(check: ModelCheckCheckResult): Record<string, unknown> {
  return {
    traceId: check.traceId,
    evidence: check.evidenceSummary,
    errorCode: check.errorCode,
    errorMessage: check.errorMessage
  }
}

export interface ModelCheckItemAttempt {
  index: number
  durationMs?: number
  httpStatus?: number
  error?: string
  // timeoutPhase 标记该次尝试耗尽哪个阶段预算（first_response /
  // stream_idle / first_semantic / non_stream）；旧记录缺省。
  timeoutPhase?: string
  // semanticResultSeen 标记该次尝试是否已收到首个语义结果；旧记录缺省。
  semanticResultSeen?: boolean
}

// 检测项的重试时间线：新证据带结构化 attempts[]，旧记录只有
// retryAttemptCount + attemptStatusCodes。两种形态都还原为逐次尝试，
// 让详情与终端能直接回答“第几次、为什么失败”（BUG-0381）。
export function itemAttempts(evidence: Record<string, unknown>): ModelCheckItemAttempt[] {
  const rawAttempts = Array.isArray(evidence.attempts) ? evidence.attempts : []
  const attempts = rawAttempts.flatMap((raw, index): ModelCheckItemAttempt[] => {
    const item = recordValue(raw)
    if (!item) return []
    const httpStatus = numberValue(item.httpStatus)
    return [{
      index: index + 1,
      durationMs: numberValue(item.durationMilliseconds) ?? numberValue(item.durationMs),
      httpStatus: httpStatus !== undefined && httpStatus > 0 ? httpStatus : undefined,
      error: nonEmptyText(item.error),
      timeoutPhase: nonEmptyText(item.timeoutPhase),
      semanticResultSeen: typeof item.semanticResultSeen === 'boolean' ? item.semanticResultSeen : undefined
    }]
  })
  if (attempts.length) return attempts
  const statusCodes = Array.isArray(evidence.attemptStatusCodes) ? evidence.attemptStatusCodes : []
  const retries = numberValue(evidence.retryAttemptCount) ?? 0
  if (!statusCodes.length && retries <= 0) return []
  const count = Math.max(statusCodes.length, retries + 1)
  return Array.from({ length: count }, (_, index) => {
    const httpStatus = numberValue(statusCodes[index])
    return {
      index: index + 1,
      httpStatus: httpStatus !== undefined && httpStatus > 0 ? httpStatus : undefined
    }
  })
}

export function itemTerminalFailure(evidence: Record<string, unknown>): boolean {
  return evidence.terminalFailure === true
}

export function itemRequestFailure(evidence: Record<string, unknown>): boolean {
  return evidence.requestFailure === true
}

export function itemAttemptCount(evidence: Record<string, unknown>): number {
  const attempts = itemAttempts(evidence)
  if (attempts.length) return attempts.length
  const retries = numberValue(evidence.retryAttemptCount) ?? 0
  return retries > 0 ? retries + 1 : 0
}

export type ModelCheckQuizState = 'not_reached' | 'reached_no_verdict' | 'partial' | 'executed'

// 题库四态：未到达（items 为空）、已到达但没有任何题目获得判定（items 非空、
// executed=false）、部分执行（至少一题有判定但仍有 unavailable 题）、完整执行。
// skipReason 只解释“未到达”，不能拿来解释“已到达但请求失败/题目失效”。
export function modelCheckQuizState(summary: ModelCheckQuizSummary | undefined): ModelCheckQuizState | undefined {
  if (!summary || summary.enabled !== true) return undefined
  if (summary.executed !== true) return summary.items.length ? 'reached_no_verdict' : 'not_reached'
  return modelCheckQuizUnjudgedCount(summary) > 0 ? 'partial' : 'executed'
}

// 当前综合计分运行只在配置了题库时写题库摘要。旧记录缺键时保留未知。
export function quizUnconfigured(enabled: boolean | undefined, hasCompositeEvidence: boolean): boolean {
  return enabled === false || (enabled === undefined && hasCompositeEvidence)
}

export function quizSkipLabel(reason: ModelCheckQuizSkipReason | undefined): string {
  if (reason === 'prior_terminal_failure') return '题库测试未执行（前序终止）'
  if (reason === 'not_reached') return '题库测试未执行（未到达）'
  if (reason === 'quiz_questions_unavailable') return '配置的题目已失效'
  return ''
}

export function modelCheckQuizUnjudgedCount(summary: ModelCheckQuizSummary): number {
  return summary.unjudgedCount ?? summary.items.filter((item) => item.verdict === 'unavailable').length
}

// 已判定题数（passed+failed，含超时按失败计入题）：新记录用后端 judgedCount；
// 旧记录缺失时按 passed/failed 判定项派生（unavailable 请求失败/失效题不算）。
export function modelCheckQuizJudgedCount(summary: ModelCheckQuizSummary): number {
  if (summary.judgedCount !== undefined) return summary.judgedCount
  return summary.items.filter((item) => item.verdict === 'passed' || item.verdict === 'failed').length
}

// 配置题库题数：新记录用后端 configuredCount；旧记录缺失时按 items 长度派生。
export function modelCheckQuizConfiguredCount(summary: ModelCheckQuizSummary): number {
  return summary.configuredCount ?? summary.items.length
}

export function modelCheckQuizPassedCount(summary: ModelCheckQuizSummary): number {
  if (summary.passedCount !== undefined) return summary.passedCount
  return summary.items.filter((item) => item.verdict === 'passed').length
}

// 超时处罚开启时，题库超时终态题按失败计入已判定题与分母；旧记录没有
// 该字段时按 0 处理，不虚构处罚。
export function modelCheckQuizPenalizedUnjudgedCount(summary: ModelCheckQuizSummary): number {
  return summary.timeoutPenalizedUnjudgedCount ?? 0
}

export function customQuizSkipText(summary: ModelCheckQuizSummary, terminalTitle?: string): string {
  if (summary.executed !== false) return ''
  if (summary.items.length) {
    const onlyUnavailable = summary.skipReason === 'quiz_questions_unavailable'
      || summary.items.every((item) => !item.questionId && item.reason.includes('quiz_questions_unavailable'))
    if (onlyUnavailable) return '配置的题目在运行时全部或部分失效，本轮未形成质量分。'
    const penalized = modelCheckQuizPenalizedUnjudgedCount(summary)
    return penalized > 0
      ? `题目请求未完成或判定无效；其中 ${penalized} 题按超时处罚计入未通过。`
      : '题目请求未完成或判定无效。'
  }
  if (summary.skipReason === 'quiz_questions_unavailable') {
    return '配置的题目在运行时全部或部分失效，本轮未形成质量分。'
  }
  const target = terminalTitle ? `「${terminalTitle}」` : '前序检测项'
  if (summary.skipReason === 'prior_terminal_failure') {
    return `检测在${target}终止；题库测试是流程最后一步，因此未执行。`
  }
  if (summary.skipReason === 'not_reached') {
    return `检测未到达题库环节（${target}未通过或已终止），题库测试未执行。`
  }
  return '该记录未记录题库测试未执行的原因。'
}

// 部分判定的分母口径（题库唯一质量分）：已判定题计入质量分；未判定题默认
// 不计入分母、不扣分；超时处罚开启时超时终态题按失败计入已判定题。
export function customQuizPartialText(summary: ModelCheckQuizSummary, terminalTitle?: string): string {
  const unjudged = modelCheckQuizUnjudgedCount(summary)
  if (unjudged <= 0) return ''
  const penalized = modelCheckQuizPenalizedUnjudgedCount(summary)
  if (terminalTitle) {
    const penalty = penalized > 0 ? `（其中 ${penalized} 题按超时处罚计入未通过）` : ''
    return `题库在「${terminalTitle}」处终止；${unjudged} 题未获得判定${penalty}，未判定题不计入质量分。`
  }
  if (penalized > 0) {
    return `有 ${unjudged} 题未获得判定；其中 ${penalized} 题按超时处罚计入未通过，其余未判定题不计入质量分。`
  }
  return `有 ${unjudged} 题未获得判定；未判定题不计入质量分。`
}

// terminalFailure 是家族级标志，token 诊断和可信对照项可能带该标志但不会
// 终止目标套件；结论卡/终端只能把真正终止目标套件的项称为“检测在此终止”。
export function runStoppingTerminalType(itemType: string): boolean {
  if (itemType === 'token_integrity') return false
  if (itemType.startsWith('trusted_comparison.')) return false
  return itemType !== 'comparison' && itemType !== 'distribution' && itemType !== 'distribution_similarity'
}

export function selectRunTerminalCheck(checks: ModelCheckCheckResult[]): ModelCheckCheckResult | undefined {
  for (let index = checks.length - 1; index >= 0; index -= 1) {
    const check = checks[index]
    if (itemTerminalFailure(check.evidenceSummary) && runStoppingTerminalType(check.itemType)) return check
  }
  return undefined
}

// resultSummary.modelCheckUnverified 是后端显式口径：超时处罚开启时，纯超时
// 终态仍会形成质量判定并显式写 false。只有旧记录缺失该键时才用终止项推断，
// 不能用前端推断覆盖后端的显式 false。
export function runModelCheckUnverified(
  resultSummary: { modelCheckUnverified?: boolean } | undefined,
  checks: ModelCheckCheckResult[]
): boolean {
  if (typeof resultSummary?.modelCheckUnverified === 'boolean') return resultSummary.modelCheckUnverified
  return Boolean(selectRunTerminalCheck(checks))
}

// run.message 是后端摘要的通用结论（常见值就是“检测完成”）。详情结论卡已按
// 状态/级别/题库四态生成更精确的标题，再显示同义 message 会重复一行（例如
// “检测完成，题库部分未判定”下面又出现“检测完成”）。generic 文案与和标题
// 完全相同的 message 不再展示；真正的异常原因（疑似降级说明、错误信息）
// 仍原样保留。
export function redundantRunMessage(message: string | undefined, title = ''): boolean {
  const text = (message ?? '').trim()
  if (!text) return true
  if (text === title.trim()) return true
  return text === '检测完成' || text === '检测失败' || text === '检测已取消'
}

// 详情终止分支与终端结束行共用的 run.message 可见性规则：通用终态文案与标题
// 同义时不展示；未完整执行时隐藏“快速检测未发现明显异常”等软等级套话，避免
// 与“检测未完整执行”自相矛盾，但保留 suspicious 硬结论和“不可检测/上游不可用”
// 这类真正原因。
export function runConclusionMessage(
  message: string | undefined,
  title: string,
  incomplete: boolean,
  level?: ModelCheckLevel
): string | undefined {
  const text = (message ?? '').trim()
  if (!text || redundantRunMessage(text, title)) return undefined
  if (!incomplete || level === 'suspicious') return text
  if (text.includes('不可检测') || text.includes('上游不可用') || text.includes('疑似')) return text
  return undefined
}

// 题库逐题 reason 的后端内部码只在详情出现一处；翻译已知码，其他文本
// （已由后端组装成中文的判定/请求失败原因）原样保留。
export function quizItemReasonText(reason: string): string {
  return translateQuizReason(reason)
}

export function formatModelCheckJson(value: unknown): string {
  return JSON.stringify(value, null, 2)
}

export function formatClockTime(value: Date): string {
  return [value.getHours(), value.getMinutes(), value.getSeconds()]
    .map((item) => String(item).padStart(2, '0'))
    .join(':')
}

function recordValue(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : undefined
}

function numberValue(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}
