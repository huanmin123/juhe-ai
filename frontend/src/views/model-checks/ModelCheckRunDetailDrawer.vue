<template>
  <a-drawer
    :open="open"
    class="model-checks-detail-drawer"
    title="检测结果详情"
    width="720px"
    :body-style="{ padding: '16px' }"
    @update:open="emit('update:open', $event)"
  >
    <a-skeleton v-if="loading" active :paragraph="{ rows: 5 }" />
    <a-empty v-else-if="!run" description="尚未选择检测记录" />
    <div v-else class="run-detail">
      <div class="run-detail-head">
        <div class="run-detail-identity">
          <div class="run-detail-title">{{ targetDisplayName(run) }}</div>
          <div class="run-detail-subtitle">
            {{ run.model }} · {{ formatDateTime(run.createdAt) }}
          </div>
        </div>
        <a-space wrap>
          <a-tag :color="statusColor(run.status)">{{ statusText(run.status) }}</a-tag>
          <a-tag v-if="runHasResult" :color="levelColor(run.level)">{{ levelText(run.level) }}</a-tag>
        </a-space>
      </div>

      <section class="verdict" :class="`verdict-${verdictTone}`">
        <div class="verdict-icon">{{ verdictIcon }}</div>
        <div class="verdict-body">
          <div class="verdict-score">
            <span v-if="compositeRun && runScoreDisplay === 'score'" class="verdict-score-label">综合质量分</span>
            <template v-if="runScoreDisplay === 'score'">
              <span class="verdict-score-value">{{ run.score }}</span>
              <span class="verdict-score-max">/ {{ run.maxScore }}</span>
            </template>
            <span v-else-if="runScoreDisplay === 'unscored'" class="verdict-score-value">未计分</span>
            <span v-else class="verdict-score-value">—</span>
            <span v-if="modelCheckUnverified" class="verdict-score-note">仅覆盖已执行项</span>
          </div>
          <div class="verdict-title">{{ verdictTitle }}</div>
          <div v-for="(line, index) in verdictLines" :key="index" class="verdict-line">{{ line }}</div>
          <div v-if="verdictFoot" class="verdict-foot">{{ verdictFoot }}</div>
        </div>
      </section>

      <section v-if="attentionChecks.length" class="detail-section">
        <div class="section-head">
          <span class="section-title">需要关注</span>
          <span class="section-count">{{ attentionChecks.length }} 项</span>
        </div>
        <a-collapse :key="`${run.id}-attention`" :default-active-key="defaultAttentionKeys" class="check-collapse">
          <a-collapse-panel v-for="check in attentionChecks" :key="check.id">
            <template #header>
              <div class="check-head">
                <a-tag :color="checkStatusColor(check.status)">{{ checkStatusText(check.status) }}</a-tag>
                <span class="check-name">{{ checkTitle(check) }}</span>
                <span class="check-meta">{{ checkMeta(check) }}</span>
              </div>
            </template>
            <div class="check-body">
              <div v-if="checkMessage(check)" class="check-message">{{ checkMessage(check) }}</div>
              <div v-else-if="itemTerminalFailure(check.evidenceSummary)" class="check-message">{{ terminalFailureFallback(check.evidenceSummary) }}</div>
              <div v-if="itemAttempts(check.evidenceSummary).length" class="attempt-list">
                <div v-for="attempt in itemAttempts(check.evidenceSummary)" :key="attempt.index" class="attempt-row">
                  <span class="attempt-index">第 {{ attempt.index }} 次</span>
                  <a-tag :color="attemptTagColor(attempt)">{{ attemptTagText(attempt) }}</a-tag>
                  <span class="attempt-duration">{{ attempt.durationMs === undefined ? '-' : formatDuration(attempt.durationMs) }}</span>
                  <span class="attempt-error" :title="attempt.error ? translateProbeMessage(attempt.error) : '无附加说明'">{{ attempt.error ? translateProbeMessage(attempt.error) : '无附加说明' }}</span>
                </div>
              </div>
              <a-collapse ghost class="evidence-collapse">
                <a-collapse-panel key="evidence" header="查看证据">
                  <pre class="json-block">{{ formatJson(checkExtra(check)) }}</pre>
                </a-collapse-panel>
              </a-collapse>
            </div>
          </a-collapse-panel>
        </a-collapse>
      </section>

      <a-collapse v-if="restChecks.length" :key="`${run.id}-rest`" class="rest-collapse">
        <a-collapse-panel key="rest" :header="restHeader">
          <div class="rest-list">
            <div v-for="check in restChecks" :key="check.id" class="rest-row">
              <a-tag :color="checkStatusColor(check.status)">{{ checkStatusText(check.status) }}</a-tag>
              <span class="rest-name">{{ checkTitle(check) }}</span>
              <!-- r6 辅助项不带逐项分（扣分已在 verdict 辅助扣分汇总），历史有分项仍显示分数 -->
              <span v-if="checkHasScore(check)" class="rest-score">{{ check.score }} / {{ check.maxScore }}</span>
            </div>
          </div>
        </a-collapse-panel>
      </a-collapse>

      <section v-if="quizSummary" class="detail-section">
        <div class="section-head">
          <span class="section-title">题库测试</span>
          <a-tag v-if="quizState === 'not_reached'" color="default">未执行</a-tag>
          <a-tag v-else-if="quizState === 'reached_no_verdict'" color="warning">未获得判定</a-tag>
          <a-tag v-else-if="quizPartial" color="warning">部分未判定</a-tag>
          <span v-if="quizState === 'executed'" class="section-count">{{ quizScoreHeadline }}</span>
          <span v-else-if="quizPartial" class="section-count">{{ quizPartialHeadline }}</span>
        </div>
        <div v-if="quizState === 'not_reached'" class="quiz-skip">
          <div class="quiz-skip-title">未执行题库测试</div>
          <div class="quiz-skip-reason">{{ customQuizSkipText(quizSummary, terminalCheck ? checkTitle(terminalCheck) : undefined) }}</div>
        </div>
        <template v-else>
          <div v-if="quizState === 'reached_no_verdict'" class="quiz-skip">
            <div class="quiz-skip-title">题库已到达，但没有题目获得判定</div>
            <div class="quiz-skip-reason">{{ customQuizSkipText(quizSummary) }}</div>
          </div>
          <div v-else-if="quizPartial" class="quiz-skip">
            <div class="quiz-skip-title">题库仅部分完成</div>
          </div>
          <a-collapse v-if="quizSummary.items.length" :key="`${run.id}-quiz`" :default-active-key="quizItemsDefaultKeys" class="quiz-items-collapse">
            <a-collapse-panel v-for="(item, index) in quizSummary.items" :key="quizItemKey(item, index)" :header="quizItemTitle(item)">
              <div class="quiz-item-verdict">
                <a-tag :color="quizItemVerdictColorFor(item)">{{ quizItemVerdictTextFor(item) }}</a-tag>
                <a-tag v-if="quizItemExcluded(item)" color="default">未计分</a-tag>
              </div>
              <div class="quiz-item-reason">{{ quizItemReasonText(item.reason) }}</div>
              <div v-if="quizItemAttempts(item).length" class="attempt-list">
                <div v-for="attempt in quizItemAttempts(item)" :key="attempt.index" class="attempt-row">
                  <span class="attempt-index">第 {{ attempt.index }} 次</span>
                  <a-tag :color="attemptTagColor(attempt)">{{ attemptTagText(attempt) }}</a-tag>
                  <span class="attempt-duration">{{ attempt.durationMs === undefined ? '-' : formatDuration(attempt.durationMs) }}</span>
                  <span class="attempt-error" :title="attempt.error ? translateProbeMessage(attempt.error) : '无附加说明'">{{ attempt.error ? translateProbeMessage(attempt.error) : '无附加说明' }}</span>
                </div>
              </div>
            </a-collapse-panel>
          </a-collapse>
        </template>
      </section>

      <a-collapse :key="`${run.id}-more`" class="more-collapse">
        <a-collapse-panel key="more" header="更多信息">
          <div class="more-stack">
            <a-descriptions bordered size="small" :column="descriptionColumns">
              <a-descriptions-item label="检测 ID">{{ run.id }}</a-descriptions-item>
              <a-descriptions-item label="账户名称">{{ targetDisplayName(run) }}</a-descriptions-item>
              <a-descriptions-item label="模型">{{ run.model }}</a-descriptions-item>
              <a-descriptions-item label="检查来源">{{ triggerKindText(run.triggerKind) }}</a-descriptions-item>
              <a-descriptions-item label="创建时间">{{ formatDateTime(run.createdAt) }}</a-descriptions-item>
              <a-descriptions-item label="完成时间">{{ formatDateTime(run.finishedAt) }}</a-descriptions-item>
              <a-descriptions-item label="耗时">{{ formatDuration(run.durationMs) }}</a-descriptions-item>
              <a-descriptions-item label="证据完整度">{{ evidenceCompletenessText(run) }}</a-descriptions-item>
              <a-descriptions-item label="结论">{{ translateProbeMessage(run.message || run.errorMessage || '-') }}</a-descriptions-item>
              <a-descriptions-item label="Trace ID">{{ run.traceId || '-' }}</a-descriptions-item>
            </a-descriptions>

            <a-descriptions v-if="run.qualityDecision" bordered size="small" :column="descriptionColumns">
              <a-descriptions-item label="质量判定">{{ decisionTriggeredText(run.qualityDecision) }}</a-descriptions-item>
              <a-descriptions-item label="分数 / 阈值">{{ decisionScoreText(run.qualityDecision) }}</a-descriptions-item>
              <a-descriptions-item label="判定完整性">{{ decisionCompleteText(run.qualityDecision.scoreComplete) }}</a-descriptions-item>
              <a-descriptions-item label="连续不达标">{{ decisionConsecutiveText(run.qualityDecision) }}</a-descriptions-item>
              <a-descriptions-item label="处罚方式">{{ decisionActionText(run.qualityDecision.configuredAction) }}</a-descriptions-item>
              <a-descriptions-item label="执行结果">{{ decisionResultText(run.qualityDecision) }}</a-descriptions-item>
              <a-descriptions-item label="账户状态">{{ run.qualityDecision.beforeStatus || '-' }} → {{ run.qualityDecision.afterStatus || '-' }}</a-descriptions-item>
              <a-descriptions-item label="健康监控同步">{{ healthSyncText(run.qualityDecision.healthSyncResult) }}</a-descriptions-item>
              <a-descriptions-item v-if="run.qualityDecision.recoveryDueAt" label="下次质量恢复">{{ formatDateTime(run.qualityDecision.recoveryDueAt) }}</a-descriptions-item>
              <a-descriptions-item label="处罚详情">{{ run.qualityDecision.message == null ? '未记录' : run.qualityDecision.message }}</a-descriptions-item>
            </a-descriptions>

            <a-descriptions v-if="trustReport" bordered size="small" :column="descriptionColumns">
              <a-descriptions-item label="模型身份">{{ identityStatusText(trustReport.identityStatus) }}</a-descriptions-item>
              <a-descriptions-item label="模型映射">{{ mappingStatusText(trustReport.mappingStatus) }}</a-descriptions-item>
              <a-descriptions-item label="协议探针">{{ protocolStatusText(trustReport.protocolStatus) }}</a-descriptions-item>
              <a-descriptions-item label="证据充分度">{{ evidenceStatusText(trustReport.evidenceStatus) }}（{{ trustReport.evidenceCoverage }}%）</a-descriptions-item>
              <a-descriptions-item label="受控样本">{{ trustReport.observationCount ?? 0 }} 个 observation / {{ trustReport.roundCount ?? 0 }} 轮</a-descriptions-item>
              <a-descriptions-item label="独立来源桶">{{ trustReport.independentSourceCount ?? 0 }}</a-descriptions-item>
              <a-descriptions-item label="身份特征">{{ trustReport.identityObservationCount ?? 0 }} 个 observation / {{ trustReport.pairedProbeCount ?? 0 }} 组配对</a-descriptions-item>
              <a-descriptions-item label="诊断依据">{{ trustAnomaliesText }}</a-descriptions-item>
              <a-descriptions-item label="证据覆盖缺口">{{ trustCoverageText }}</a-descriptions-item>
              <a-descriptions-item label="请求 / 上游 / 响应模型">
                {{ trustReport.requestedModel || '-' }} / {{ trustReport.mappedUpstreamModel || '-' }} / {{ trustReport.observedModel || '-' }}
              </a-descriptions-item>
            </a-descriptions>

            <a-collapse ghost class="raw-collapse">
              <a-collapse-panel key="raw" header="原始请求 / 结果 JSON">
                <pre class="json-block">{{ formatJson({ request: run.requestSummary, result: run.resultSummary }) }}</pre>
              </a-collapse-panel>
            </a-collapse>
          </div>
        </a-collapse-panel>
      </a-collapse>
    </div>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { formatDateTime } from '@/shared/formatters'
import type { ModelCheckQuizItem, ModelCheckRunDetail, ModelCheckRunSummary, ModelCheckTrustReport, ModelQualityEnforcementResult, ModelQualityPenaltyAction } from '@/types/domain'
import type { ModelCheckItemAttempt } from './modelCheckFormatters'
import {
  modelCheckQualityCompleteText,
  modelCheckQualityScoreText,
  modelCheckQuizPartialHeadline,
  modelCheckQuizScoreHeadline,
  modelCheckRunScoreDisplay,
  type ModelCheckRunScoreDisplay
} from './modelCheckDisplay'
import {
  auxiliaryDeductionDetailText,
  checkExtra,
  checkMessage,
  checkStatusColor,
  checkStatusText,
  checkTitle,
  customQuizPartialText,
  customQuizSkipText,
  evidenceCompletenessText,
  formatModelCheckDuration as formatDuration,
  formatModelCheckJson as formatJson,
  isCompositeScoreRun,
  itemAttempts,
  itemTerminalFailure,
  itemRequestFailure,
  levelColor,
  levelText,
  modelCheckAuxiliaryScore,
  modelCheckCheckHasScore,
  modelCheckQuizJudgedCount,
  modelCheckQuizPassedCount,
  modelCheckQuizState,
  quizSkipLabel,
  quizUnconfigured,
  modelCheckQuizPenalizedUnjudgedCount,
  modelCheckQuizSummary,
  modelCheckRunScoreMeta,
  quizItemReasonText,
  quizItemRequestFailed,
  quizItemVerdictColor,
  quizItemVerdictText,
  runConclusionMessage,
  runModelCheckUnverified,
  runStoppingTerminalType,
  selectRunTerminalCheck,
  splitTrustReasonCodes,
  statusColor,
  statusText,
  translateProbeMessage,
  trustCoverageCodeText,
  trustReasonCodeText,
  triggerKindText,
  visibleModelCheckChecks
} from './modelCheckFormatters'

const props = defineProps<{
  descriptionColumns: number
  loading: boolean
  open: boolean
  run?: ModelCheckRunDetail
  targetDisplayName: (run: Pick<ModelCheckRunSummary, 'targetName' | 'targetId'>) => string
}>()

const emit = defineEmits<{
  (event: 'update:open', value: boolean): void
}>()

const trustReport = computed(() => {
  const value = props.run?.resultSummary?.trustReport
  return value && typeof value === 'object' ? value as ModelCheckTrustReport : undefined
})
const visibleChecks = computed(() => visibleModelCheckChecks(props.run?.checks ?? []))
const quizSummary = computed(() => modelCheckQuizSummary(props.run?.resultSummary))
const quizState = computed(() => modelCheckQuizState(quizSummary.value))
const quizPenalizedUnjudgedCount = computed(() => quizSummary.value ? modelCheckQuizPenalizedUnjudgedCount(quizSummary.value) : 0)
// composite 运行判别与综合计分解析（r6）：scoreBasis 以 resultSummary 为准、
// qualityDecision 兜底；历史运行（custom_quiz/''）不进入综合展示分支。
const runScoreMeta = computed(() => modelCheckRunScoreMeta(props.run?.resultSummary))
const compositeRun = computed(() => isCompositeScoreRun({ scoreBasis: runScoreMeta.value.scoreBasis ?? props.run?.qualityDecision?.scoreBasis }))
const auxiliaryScore = computed(() => modelCheckAuxiliaryScore(props.run?.resultSummary))
const compositeQuizScore = computed(() => runScoreMeta.value.quizScore !== undefined
  ? runScoreMeta.value.quizScore
  : quizSummary.value?.score ?? null)
const compositeAuxDeduction = computed(() => runScoreMeta.value.auxDeduction
  ?? auxiliaryScore.value?.deduction
  ?? props.run?.qualityDecision?.auxDeduction)
// 题库小节标题（题库唯一质量分口径）：完整判定显示分数/通过数，部分判定显示
// 已判定计数；无分显示“未计分”，不出现数字占位分数或 31 分池字样。
const quizScoreHeadline = computed(() => quizSummary.value ? modelCheckQuizScoreHeadline(quizSummary.value) : '')
const quizPartialHeadline = computed(() => quizSummary.value ? modelCheckQuizPartialHeadline(quizSummary.value) : '')
const quizItemsDefaultKeys = computed(() => {
  const items = quizSummary.value?.items ?? []
  if (quizState.value === 'reached_no_verdict') return items.map((item, index) => quizItemKey(item, index))
  if (quizState.value === 'partial') {
    return items.flatMap((item, index) => item.verdict === 'unavailable' ? [quizItemKey(item, index)] : [])
  }
  return []
})
// 运行级分数展示四态：仅 scoreAvailable && maxScore>0 显示 `score / maxScore`；
// completed 无分显示“未计分”；running 与 failed/canceled 占位显示“—”。
const runScoreDisplay = computed<ModelCheckRunScoreDisplay>(() => modelCheckRunScoreDisplay({
  status: props.run?.status ?? 'running',
  score: props.run?.score ?? 0,
  maxScore: props.run?.maxScore ?? 0,
  scoreAvailable: props.run?.scoreAvailable
}))
const modelCheckUnverified = computed(() =>
  runModelCheckUnverified(props.run?.resultSummary, visibleChecks.value)
)
const terminalCheck = computed(() => selectRunTerminalCheck(visibleChecks.value))
const terminalIsQuiz = computed(() => terminalCheck.value?.itemType === 'custom_quiz')
const secondaryTerminalCheck = computed(() => {
  if (terminalCheck.value) return undefined
  return [...visibleChecks.value].reverse().find((check) =>
    itemTerminalFailure(check.evidenceSummary) && !runStoppingTerminalType(check.itemType)
  )
})
const quizNotExecuted = computed(() => quizState.value === 'not_reached')
const quizNoVerdict = computed(() => quizState.value === 'reached_no_verdict')
const quizPartial = computed(() => quizState.value === 'partial')
const runIsRunning = computed(() => props.run?.status === 'running')
// failed/canceled 的 level/score 是后端失败收尾的占位值（unavailable/0），
// 只有 completed 记录才有可展示的检测结果。
const runHasResult = computed(() => props.run?.status === 'completed')

// 首屏只保留“会改变结论”的项：terminal / failed / warning / 带请求失败的 skipped。
// 题库项由下方题库小节承载（含逐题原因与尝试时间线），不重复出现在“需要关注”里。
const attentionChecks = computed(() => visibleChecks.value.filter((check) => {
  if (quizSummary.value && check.itemType === 'custom_quiz') return false
  if (itemTerminalFailure(check.evidenceSummary)) return true
  if (check.status === 'failed' || check.status === 'warning') return true
  if (check.status === 'skipped' && itemRequestFailure(check.evidenceSummary)) return true
  return false
}))
const restChecks = computed(() => visibleChecks.value.filter((check) => {
  if (quizSummary.value && check.itemType === 'custom_quiz') return false
  return !attentionChecks.value.includes(check)
}))
const passedCount = computed(() => restChecks.value.filter((check) => check.status === 'passed').length)
const restHeader = computed(() => {
  const suffix = passedCount.value === restChecks.value.length ? '' : `（通过 ${passedCount.value} 项）`
  return `其余 ${restChecks.value.length} 项${suffix}`
})
const defaultAttentionKeys = computed(() => attentionChecks.value
  .filter((check) => itemTerminalFailure(check.evidenceSummary))
  .map((check) => check.id))

const verdictTone = computed(() => {
  if (runIsRunning.value) return 'warning'
  if (props.run?.status === 'failed' || props.run?.level === 'unavailable' || props.run?.level === 'suspicious') return 'danger'
  if (
    props.run?.status === 'canceled' ||
    props.run?.level === 'uncertain' ||
    modelCheckUnverified.value ||
    quizNoVerdict.value ||
    quizNotExecuted.value ||
    quizPartial.value
  ) return 'warning'
  return 'success'
})
const verdictIcon = computed(() => {
  if (runIsRunning.value) return '…'
  return verdictTone.value === 'danger' ? '!' : verdictTone.value === 'warning' ? '!' : '✓'
})
const verdictTitle = computed(() => {
  if (runIsRunning.value) return '检测进行中'
  if (props.run?.status === 'failed') return '检测失败'
  if (props.run?.status === 'canceled') return '检测已取消'
  if (props.run?.level === 'unavailable') return '检测不可用'
  if (terminalIsQuiz.value) {
    return quizSummary.value?.executed ? '检测完成，题库未完整评分' : '检测完成，题库未获得判定'
  }
  if (modelCheckUnverified.value) return '检测未完整执行'
  if (quizPartial.value) return '检测完成，题库部分未判定'
  if (quizNoVerdict.value) return '检测完成，题库未获得判定'
  if (quizNotExecuted.value) return '检测完成，题库未执行'
  if (props.run?.level === 'suspicious') return '检测完成，发现疑似不符'
  if (props.run?.level === 'uncertain') return '检测完成，结果不确定'
  return '检测完成'
})
const verdictLines = computed(() => {
  const lines: string[] = []
  if (runIsRunning.value) {
    return ['检测尚未结束，结果生成后自动更新。']
  }
  if (compositeRun.value && runHasResult.value) {
    // composite 运行（r6）：题库分 / 辅助扣分 / 逐项明细行（分数大字区已带
    // 「综合质量分」标签）；quizScore 缺失时不虚构题库行。
    if (compositeQuizScore.value !== null && compositeQuizScore.value !== undefined && quizSummary.value) {
      lines.push(`题库分 ${compositeQuizScore.value}/100（${modelCheckQuizPassedCount(quizSummary.value)}/${modelCheckQuizJudgedCount(quizSummary.value)} 题通过）`)
    }
    if (compositeAuxDeduction.value !== undefined) {
      lines.push(`辅助扣分 −${compositeAuxDeduction.value}`)
    }
    const deductionDetail = auxiliaryScore.value ? auxiliaryDeductionDetailText(auxiliaryScore.value.items) : ''
    if (deductionDetail) lines.push(`计分项扣分：${deductionDetail}`)
  }
  if (terminalCheck.value) {
    const title = checkTitle(terminalCheck.value)
    if (terminalIsQuiz.value) {
      const after = quizSummary.value?.executed
        ? '题库未完整评分'
        : '题库未获得任何题目判定'
      const penalty = quizPenalizedUnjudgedCount.value > 0
        ? `；未判定题中 ${quizPenalizedUnjudgedCount.value} 题按超时处罚扣分`
        : ''
      lines.push(`在「${title}」处终止；${after}${penalty}。`)
    } else {
      const after = quizNotExecuted.value ? '题库测试未执行' : '后续检测项未执行'
      lines.push(`在「${title}」处终止；${after}。`)
    }
    const attempts = itemAttempts(terminalCheck.value.evidenceSummary)
    if (attempts.length) lines.push(attemptSummaryText(attempts))
    // 终止分支不能丢掉后端给出的真实原因：level=unavailable 时说明链路
    // 不可检测，suspicious 时可能是“疑似降级”的硬结论；快速检测的软等级
    // 套话在未完整执行时隐藏。
    const conclusion = runConclusionMessage(
      props.run?.message,
      verdictTitle.value,
      props.run?.status === 'completed',
      props.run?.level
    )
    if (conclusion) lines.push(translateProbeMessage(conclusion))
  } else {
    const conclusion = runConclusionMessage(
      props.run?.message,
      verdictTitle.value,
      modelCheckUnverified.value,
      props.run?.level
    )
    if (conclusion) lines.push(translateProbeMessage(conclusion))
    if (secondaryTerminalCheck.value) {
      lines.push(`「${checkTitle(secondaryTerminalCheck.value)}」未完整完成，但未终止目标检测；其余已执行项已计入。`)
    }
  }
  if (!terminalCheck.value && quizNoVerdict.value) {
    const penalty = quizPenalizedUnjudgedCount.value > 0
      ? `其中 ${quizPenalizedUnjudgedCount.value} 题按超时处罚扣分；`
      : ''
    lines.push(`题库未获得判定；${penalty}本轮质量判定仅覆盖已执行探针。`)
  }
  if (!terminalCheck.value && quizNotExecuted.value) {
    const reason = quizSkipLabel(quizSummary.value?.skipReason)
    lines.push(reason ? `${reason}。` : '题库测试未执行（该记录未保存跳过原因）。')
  }
  if (!terminalCheck.value && quizPartial.value && quizSummary.value) {
    lines.push(customQuizPartialText(quizSummary.value))
  }
  if (props.run?.errorMessage && props.run.errorMessage !== props.run.message) {
    lines.push(translateProbeMessage(props.run.errorMessage))
  }
  return lines
})
const verdictFoot = computed(() => {
  if (runIsRunning.value) return ''
  if (!runHasResult.value) return '本轮未形成检测结果，等级与分数为占位值。'
  // 无分（未配置题库/题目失效/全部未判定）：不显示数字分数，脚注说明无分原因，
  // 不再写“分数覆盖…”这类有分语义。
  if (runScoreDisplay.value === 'unscored') {
    const reason = quizSkipLabel(quizSummary.value?.skipReason)
    if (reason) return `${reason}，本次无质量分。`
    if (quizNotExecuted.value) return '题库测试未执行，本次无质量分。'
    if (quizUnconfigured(quizSummary.value?.enabled, compositeRun.value || !!auxiliaryScore.value)) {
      return '未配置题库，本次无质量分。'
    }
    if (quizNoVerdict.value) return '题库未形成质量分（已到达但题目失效或请求失败）。'
    if (terminalIsQuiz.value) return '题库未完整评分，未形成质量分。'
    return '本轮未形成题库质量分。'
  }
  if (terminalIsQuiz.value) return '题库未完整评分，小计不代表完整题库得分。'
  // 超时处罚已退役（r6）：旧口径的「分数按超时处罚覆盖」说明随之删除，
  // 历史运行中的超时处罚计数说明仅保留在题库未判定/部分判定分支（只读）。
  if (modelCheckUnverified.value) return '分数仅覆盖已执行项，本轮未形成完整质量判定证据。'
  if (quizNoVerdict.value) {
    return quizPenalizedUnjudgedCount.value > 0
      ? `分数覆盖已执行探针；未判定题目中 ${quizPenalizedUnjudgedCount.value} 题按超时处罚计入未通过。`
      : '分数覆盖已执行探针，题库未参与评分。'
  }
  if (quizNotExecuted.value) return '分数覆盖已执行探针，题库未参与评分。'
  if (quizPartial.value && quizSummary.value) {
    const penalized = modelCheckQuizPenalizedUnjudgedCount(quizSummary.value)
    return penalized > 0
      ? `分数覆盖已执行探针；未判定题目中 ${penalized} 题按超时处罚计入未通过，题库小计不代表完整题库得分。`
      : '分数覆盖已执行探针；未判定题不计入质量分，题库小计不代表完整题库得分。'
  }
  // r6 综合分＝题库分−辅助扣分，verdict 块已展示两项来源；完整达标时无需再加覆盖说明。
  return ''
})

// trustReport.reasonCodes 中「证据覆盖缺口」类码（裸族名 / *_partial / *_evidence_insufficient /
// *_not_applicable / model_response_evidence_unavailable）与真正的异常码混在同一数组，
// 拆成两行展示：诊断依据只保留异常码，覆盖缺口单独归位，避免语义错位。
const trustReasonSplit = computed(() => splitTrustReasonCodes(trustReport.value?.reasonCodes ?? []))
const trustAnomaliesText = computed(() => {
  const { anomalies } = trustReasonSplit.value
  return anomalies.length ? anomalies.map((code) => trustReasonCodeText(code)).join('；') : '未发现已知异常原因'
})
const trustCoverageText = computed(() => {
  const { coverage } = trustReasonSplit.value
  if (!coverage.length) return '无'
  return coverage.map((code) => trustCoverageCodeText(code)).join('；')
})

const identityStatusText = (value: ModelCheckTrustReport['identityStatus']) => ({
  consistent: '当前受控探针一致', suspected_downgrade: '疑似降级', suspected_same_source: '疑似同源', population_outlier: '群体离群', insufficient_evidence: '证据不足'
}[value])
const mappingStatusText = (value: ModelCheckTrustReport['mappingStatus']) => ({
  direct: '直接请求', configured_mapping: '已配置模型映射', undeclared_mismatch: '响应模型与请求不一致', unknown: '未知'
}[value])
const protocolStatusText = (value: ModelCheckTrustReport['protocolStatus']) => ({
  consistent: '一致', warning: '部分异常', failed: '不一致', insufficient_evidence: '证据不足'
}[value])
const evidenceStatusText = (value: ModelCheckTrustReport['evidenceStatus']) => ({
  stable: '稳定基线', candidate: '候选基线', bootstrap: '初始基线', insufficient: '证据不足'
}[value])

// qualityDecision 分数/完整性经共享展示判定：v1 旧记录缺键“未记录”，v2 无分
// （score=null）“未计分”，有分显示 `score / threshold`（阈值按百分比口径）。
type QualityDecision = NonNullable<ModelCheckRunDetail['qualityDecision']>
// 待确认的不达标（confirmationPending=true）triggered=false 但不是达标：与同卡片的
// 「连续不达标」「执行结果」口径一致，标注待确认而不是「质量达标」。
const decisionTriggeredText = (decision: QualityDecision) => decision.triggered == null
  ? '未记录'
  : decision.triggered ? '质量不达标'
  : decision.confirmationPending === true ? '不达标待确认 / 未处罚'
  : '质量达标 / 未处罚'
const decisionScoreText = (decision: QualityDecision) => modelCheckQualityScoreText(decision)
const decisionCompleteText = (value: QualityDecision['scoreComplete']) => modelCheckQualityCompleteText(value)
const decisionActionText = (value: QualityDecision['configuredAction'] | undefined) => value == null
  ? '未记录'
  : penaltyActionText(value)
// 连续不达标次数（两档间隔契约）：仅定时检查与计划立即执行写入这两键，
// 其余运行与历史记录缺失（undefined 或 JSON null）统一显示「未记录」；
// 待确认（confirmationPending=true）标注「不达标待确认 n/N」，凑够次数显示「连续不达标 n/N」。
const decisionConsecutiveText = (decision: QualityDecision) => {
  if (decision.consecutiveFailures == null || decision.penaltyFailureThreshold == null) return '未记录'
  return decision.confirmationPending === true
    ? `不达标待确认 ${decision.consecutiveFailures}/${decision.penaltyFailureThreshold}`
    : `连续不达标 ${decision.consecutiveFailures}/${decision.penaltyFailureThreshold}`
}
// 待确认的不达标尚未处罚：执行结果标为「未触发（待确认）」，缺失键仍显示「未记录」。
const decisionResultText = (decision: QualityDecision) => decision.result == null
  ? '未记录'
  : decision.confirmationPending === true && decision.result === 'not_triggered'
    ? '未触发（待确认）'
    : enforcementResultText(decision.result)
const penaltyActionText = (value: ModelQualityPenaltyAction) => ({ fallback: '降级备用', disable: '停用', quality_isolate: '质量隔离' }[value])
const enforcementResultText = (value: ModelQualityEnforcementResult) => ({
  not_triggered: '未触发', applied: '已执行', already_effective: '状态已生效', skipped: '已跳过', stale: '因配置变化忽略', pending_retry: '等待重试', failed: '执行失败'
}[value])
const healthSyncText = (value: NonNullable<ModelCheckRunDetail['qualityDecision']>['healthSyncResult']) => value === undefined
  ? '未记录'
  : value === 'applied' ? '当前小时已标记不可用' : value === 'pending_retry' ? '等待重试' : value === 'failed' ? '同步失败' : '无需同步'

function checkHasScore(check: ModelCheckRunDetail['checks'][number]): boolean {
  return modelCheckCheckHasScore({
    status: check.status,
    maxScore: check.maxScore,
    familyTerminal: check.evidenceSummary?.familyTerminal === true
  })
}

function checkMeta(check: ModelCheckRunDetail['checks'][number]): string {
  const attempts = itemAttempts(check.evidenceSummary)
  if (attempts.length) {
    const duration = check.durationMs === undefined ? '' : ` · ${formatDuration(check.durationMs)}`
    return `${attempts.length} 次尝试${duration}`
  }
  if (!checkHasScore(check)) return '未计分'
  return `${check.score} / ${check.maxScore}`
}

function quizItemKey(item: ModelCheckQuizItem, index: number): string {
  return `${item.questionId || 'unavailable'}-${index}`
}

function quizItemTitle(item: ModelCheckQuizItem): string {
  if (item.title) return item.title
  return item.questionId || '配置的题目'
}

// 逐题小计只带 questionId/reason，不含 attempts；用同 questionId 的原始检测项
// 还原重试时间线，让“请求失败”的题也能看到第几次、失败原因（BUG-0381）。
function quizItemCheckRaw(item: ModelCheckQuizItem) {
  return visibleChecks.value.find((check) => {
    if (check.itemType !== 'custom_quiz') return false
    const questionId = typeof check.evidenceSummary?.questionId === 'string' ? check.evidenceSummary.questionId : ''
    return questionId === item.questionId
  })
}

function quizItemAttempts(item: ModelCheckQuizItem): ModelCheckItemAttempt[] {
  const check = quizItemCheckRaw(item)
  return check ? itemAttempts(check.evidenceSummary) : []
}

function quizItemRequestFailedFor(item: ModelCheckQuizItem): boolean {
  return quizItemRequestFailed(item, quizItemCheckRaw(item)?.evidenceSummary)
}

function quizItemVerdictTextFor(item: ModelCheckQuizItem): string {
  return quizItemVerdictText(item, quizItemRequestFailedFor(item))
}

function quizItemVerdictColorFor(item: ModelCheckQuizItem): string {
  return quizItemVerdictColor(item, quizItemRequestFailedFor(item))
}

// 旧记录没有聚合级 excludedFromScoring：先查原始检测项证据（BUG-0382 前
// 的家族终止会在证据里写 excludedFromScoring），再按 unavailable 回退。
function quizItemExcluded(item: ModelCheckQuizItem): boolean {
  if (typeof item.excludedFromScoring === 'boolean') return item.excludedFromScoring
  const evidence = quizItemCheckRaw(item)?.evidenceSummary
  if (typeof evidence?.excludedFromScoring === 'boolean') return evidence.excludedFromScoring
  return item.verdict === 'unavailable'
}

function attemptSummaryText(attempts: ModelCheckItemAttempt[]): string {
  const outcomes = attempts.map((attempt) => `第 ${attempt.index} 次${attemptOutcomeText(attempt)}`)
  return `共 ${attempts.length} 次尝试：${outcomes.join('，')}。`
}

function attemptOutcomeText(attempt: ModelCheckItemAttempt): string {
  if (attempt.error?.includes('probe timed out')) return '超时'
  if (attempt.error?.includes('account circuit admission blocked')) return '账户短屏蔽'
  if (attempt.error?.includes('admission busy')) return '准入被拒'
  if (attempt.error?.includes('admission blocked')) return '运行态禁止'
  if (attempt.error?.includes('response exceeded limit')) return '响应超限'
  if (attempt.error?.includes('stream ended without terminal')) return '响应未完成'
  if (attempt.error?.includes('response read failed')) return '读取失败'
  if (attempt.error) return '失败'
  if (attempt.httpStatus !== undefined) return `HTTP ${attempt.httpStatus}`
  return '失败'
}

function attemptTagText(attempt: ModelCheckItemAttempt): string {
  return attemptOutcomeText(attempt)
}

function attemptTagColor(attempt: ModelCheckItemAttempt): string {
  if (attempt.error?.includes('account circuit admission blocked')) return 'orange'
  if (attempt.error?.includes('admission busy')) return 'orange'
  if (attempt.error) return 'red'
  if (attempt.httpStatus !== undefined) {
    return attempt.httpStatus >= 200 && attempt.httpStatus < 300 ? 'green' : 'red'
  }
  return 'default'
}

// token_integrity 等诊断项的终态证据可能只有 terminalFailure/httpStatus，没有
// error 与 attempts；默认展开的“需要关注”不能留空面板。
function terminalFailureFallback(evidence: Record<string, unknown>): string {
  const status = typeof evidence.httpStatus === 'number' ? evidence.httpStatus : undefined
  return status === undefined
    ? '终态请求失败（证据未记录原因）'
    : `终态请求失败（证据未记录原因，HTTP ${status}）`
}
</script>

<style scoped>
.model-checks-detail-drawer :deep(.ant-drawer-content-wrapper) {
  max-width: 100vw;
}

/* Tag 形状兜底（2026-12-07 用户实测详情弹窗 tag 文字溢出背景框）：antdv4 的
   Tag 视觉由运行时 cssinjs 注入，产物 CSS 与 reset.css 均不含 .ant-tag 基础
   规则；模型检测页自身不渲染任何 tag 实例，详情 drawer 常是该页首个（甚至
   唯一）Tag 挂载点，注入缺失/滞后时 a-tag 退化为裸 inline——继承 16px、无
   padding，文字撑出 global.css 只着色的 12% 底色框（窄视口截图实证）。此处
   钉回 antdv Tag 默认形状（12px / 0 7px / 20px / nowrap），与 cssinjs 正常
   注入时同值等价，缺失时兜底防溢出；scoped 双类特异性压过运行时单类规则，
   同值不改变正常态观感。 */
.model-checks-detail-drawer :deep(.ant-tag) {
  display: inline-block;
  padding: 0 7px;
  font-size: 12px;
  line-height: 20px;
  white-space: nowrap;
}

.run-detail {
  display: grid;
  gap: 16px;
}

.run-detail-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 14px;
}

.run-detail-title {
  color: var(--juhe-fg);
  font-size: 17px;
  font-weight: 700;
}

.run-detail-subtitle {
  margin-top: 4px;
  color: var(--juhe-muted);
  font-size: 13px;
}

.verdict {
  display: flex;
  gap: 12px;
  padding: 14px 16px;
  border: 1px solid var(--juhe-border);
  border-radius: 10px;
  background: var(--juhe-surface-soft);
}

.verdict-success {
  border-color: var(--juhe-ok-line);
  background: var(--juhe-ok-soft);
}

.verdict-warning {
  border-color: var(--juhe-warn-line);
  background: var(--juhe-warn-soft);
}

.verdict-danger {
  border-color: var(--juhe-danger-line);
  background: var(--juhe-danger-soft);
}

.verdict-icon {
  flex: 0 0 auto;
  width: 26px;
  height: 26px;
  margin-top: 2px;
  color: var(--juhe-fg-invert);
  font-size: 14px;
  font-weight: 700;
  line-height: 26px;
  text-align: center;
  background: var(--juhe-ok-fill);
  border-radius: 50%;
}

.verdict-warning .verdict-icon {
  background: var(--juhe-warn-fill);
}

.verdict-danger .verdict-icon {
  background: var(--juhe-danger-fill);
}

.verdict-body {
  min-width: 0;
}

.verdict-score {
  display: flex;
  align-items: baseline;
  gap: 4px;
  margin-bottom: 4px;
}

.verdict-score-label {
  color: var(--juhe-muted);
  font-size: 12px;
}

.verdict-score-value {
  color: var(--juhe-fg);
  font-size: 24px;
  font-weight: 700;
  line-height: 1;
}

.verdict-score-max {
  color: var(--juhe-muted);
  font-size: 12px;
}

.verdict-score-note {
  margin-left: 6px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.verdict-title {
  margin-bottom: 3px;
  color: var(--juhe-fg);
  font-size: 15px;
  font-weight: 650;
}

.verdict-line {
  color: var(--juhe-fg-soft);
  font-size: 13px;
  line-height: 1.6;
}

.verdict-line + .verdict-line {
  margin-top: 3px;
}

.verdict-foot {
  margin-top: 7px;
  padding-top: 7px;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 1.6;
  border-top: 1px dashed var(--juhe-border-soft);
}

.detail-section {
  display: grid;
  gap: 8px;
}

.section-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
}

.section-title {
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 650;
}

.section-count {
  color: var(--juhe-muted);
  font-size: 12px;
}

.check-collapse,
.rest-collapse,
.more-collapse,
.quiz-items-collapse {
  background: transparent;
}

.check-head {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.check-name {
  overflow: hidden;
  color: var(--juhe-fg);
  font-size: 13.5px;
  font-weight: 550;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.check-meta {
  margin-left: auto;
  color: var(--juhe-muted);
  font-size: 12px;
  white-space: nowrap;
}

.check-body {
  display: grid;
  gap: 8px;
}

.check-message {
  color: var(--juhe-fg-soft);
  font-size: 13px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

.attempt-list {
  overflow: hidden;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
}

.attempt-row {
  display: grid;
  grid-template-columns: 66px 72px 74px minmax(0, 1fr);
  gap: 8px;
  align-items: center;
  padding: 7px 10px;
  font-size: 12.5px;
}

.attempt-row + .attempt-row {
  border-top: 1px solid var(--juhe-border);
}

.attempt-index {
  color: var(--juhe-muted);
  font-variant-numeric: tabular-nums;
}

.attempt-duration {
  color: var(--juhe-fg-soft);
  font-variant-numeric: tabular-nums;
}

.attempt-error {
  overflow: hidden;
  color: var(--juhe-fg-soft);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.evidence-collapse :deep(.ant-collapse-header) {
  padding: 4px 0 !important;
  color: var(--juhe-muted) !important;
  font-size: 12px;
}

.rest-list {
  display: grid;
  gap: 6px;
}

.rest-row {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  font-size: 12.5px;
}

.rest-name {
  overflow: hidden;
  color: var(--juhe-fg-soft);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rest-score {
  margin-left: auto;
  color: var(--juhe-muted);
  font-variant-numeric: tabular-nums;
}

.quiz-skip {
  padding: 12px 14px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface-soft);
}

.quiz-skip-title {
  color: var(--juhe-fg);
  font-size: 13px;
  font-weight: 600;
}

.quiz-skip-reason {
  margin-top: 4px;
  color: var(--juhe-fg-soft);
  font-size: 13px;
  line-height: 1.6;
}

.quiz-item-verdict {
  display: flex;
  margin-bottom: 6px;
}

.quiz-item-reason {
  color: var(--juhe-fg-soft);
  font-size: 13px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

.more-stack {
  display: grid;
  gap: 12px;
}

.raw-collapse :deep(.ant-collapse-header) {
  padding: 4px 0 !important;
  color: var(--juhe-muted) !important;
  font-size: 12px;
}

.json-block {
  max-height: 320px;
  margin: 6px 0 0;
  padding: 12px;
  overflow: auto;
  color: #dbeafe;
  font-family: Consolas, 'Courier New', monospace;
  font-size: 12px;
  line-height: 18px;
  white-space: pre-wrap;
  word-break: break-word;
  background: #0f172a;
  border-radius: 8px;
}

@media (max-width: 900px) {
  .run-detail-head {
    flex-direction: column;
  }

  .check-head {
    align-items: flex-start;
    flex-direction: column;
    gap: 4px;
  }

  .check-meta {
    margin-left: 0;
  }

  .attempt-row {
    grid-template-columns: 60px 68px minmax(0, 1fr);
  }

  .attempt-duration {
    display: none;
  }
}
</style>
