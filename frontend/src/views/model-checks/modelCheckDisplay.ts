import type { ModelCheckQuizSummary, ModelCheckStatus } from '@/types/domain'
import {
  modelCheckQuizConfiguredCount,
  modelCheckQuizJudgedCount,
  modelCheckQuizPassedCount
} from './modelCheckFormatters'

// 分数/题库展示判定纯函数（题库唯一质量分口径，2026-12-17 起）：
// 详情抽屉、历史列表与 AI 终端共用同一判定，保证“无分绝不显示 0 / 0，
// 显示未计分/—”在所有展示面一致。真实 SFC 的渲染验证受 T397（vitest 无 vue
// 插件/无 @vue/test-utils）限制，由源码级断言 + 本模块单测覆盖。

export interface ModelCheckRunScoreSource {
  status: ModelCheckStatus
  score: number
  maxScore: number
  /** API 派生；缺失表示旧后端/旧记录，按后端同一口径回退派生 */
  scoreAvailable?: boolean
}

// scoreAvailable 缺失（旧记录）时按后端派生口径回退：status='completed' && maxScore>0。
// 新运行无分持久化 score=0, maxScore=0，scoreAvailable=false——占位 0 不解释为 0 分。
export function modelCheckRunScoreAvailable(run: ModelCheckRunScoreSource): boolean {
  if (run.scoreAvailable === true) return true
  if (run.scoreAvailable === false) return false
  return run.status === 'completed' && run.maxScore > 0
}

export type ModelCheckRunScoreDisplay = 'score' | 'unscored' | 'pending' | 'placeholder'

// 运行级分数展示四态：
// - score：scoreAvailable && maxScore>0，显示 `score / maxScore`；
// - unscored：completed 但无质量分（未配置题库/题目失效/全部未判定），显示“未计分”；
// - pending：running，分数未定，显示“—”（不显示 0 / 100 或 0 / 0）；
// - placeholder：failed/canceled 占位，显示“—”且脚注说明占位值。
export function modelCheckRunScoreDisplay(run: ModelCheckRunScoreSource): ModelCheckRunScoreDisplay {
  if (run.status === 'running') return 'pending'
  if (run.status !== 'completed') return 'placeholder'
  return modelCheckRunScoreAvailable(run) ? 'score' : 'unscored'
}

export function modelCheckRunScoreText(run: ModelCheckRunScoreSource): string {
  const display = modelCheckRunScoreDisplay(run)
  if (display === 'score') return `${run.score} / ${run.maxScore}`
  if (display === 'unscored') return '未计分'
  return '—'
}

// 质量判定卡片“分数 / 阈值”：v1 旧记录缺键显示“未记录”；v2 无分（score=null）
// 显示“未计分”；有分显示 `score / threshold`（阈值按百分比口径）。
export function modelCheckQualityScoreText(decision: { score: number | null | undefined; threshold: number | undefined }): string {
  if (decision.score === undefined || decision.threshold === undefined) return '未记录'
  if (decision.score === null) return '未计分'
  return `${decision.score} / ${decision.threshold}`
}

// 质量判定卡片“判定完整性”（scoreComplete；恢复要求 true）；v1 旧记录缺键显示“未记录”。
export function modelCheckQualityCompleteText(scoreComplete: boolean | undefined): string {
  if (scoreComplete === undefined) return '未记录'
  return scoreComplete ? '完整判定' : '部分判定'
}

// 题库完整判定标题：`{score}/100（{passed}/{judged} 题通过）`（「题库测试」区标题由页面自带，避免重复）；
// 无分（score=null，防御旧记录）显示“未计分”。
export function modelCheckQuizScoreHeadline(summary: ModelCheckQuizSummary): string {
  const scoreText = summary.score === null ? '未计分' : `${summary.score}/100`
  return `${scoreText}（${modelCheckQuizPassedCount(summary)}/${modelCheckQuizJudgedCount(summary)} 题通过）`
}

// 题库部分判定标题：`已判定 {judged}/{configured} 题，{score} 分`；无分显示“未计分”。
export function modelCheckQuizPartialHeadline(summary: ModelCheckQuizSummary): string {
  const counts = `已判定 ${modelCheckQuizJudgedCount(summary)}/${modelCheckQuizConfiguredCount(summary)} 题`
  return summary.score === null ? `${counts}，未计分` : `${counts}，${summary.score} 分`
}
