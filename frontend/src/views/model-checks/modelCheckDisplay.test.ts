import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { createApp, defineComponent, h } from 'vue'
import { describe, expect, it } from 'vitest'

import {
  modelCheckQualityCompleteText,
  modelCheckQualityScoreText,
  modelCheckQuizPartialHeadline,
  modelCheckQuizScoreHeadline,
  modelCheckRunScoreAvailable,
  modelCheckRunScoreDisplay,
  modelCheckRunScoreText
} from './modelCheckDisplay'
import { modelCheckQuizSummary } from './modelCheckFormatters'

const drawerSource = readFileSync(resolve(import.meta.dirname, 'ModelCheckRunDetailDrawer.vue'), 'utf8')
const viewSource = readFileSync(resolve(import.meta.dirname, 'ModelChecksView.vue'), 'utf8')
const providerCapabilitiesSource = readFileSync(resolve(import.meta.dirname, 'modelCheckProviderCapabilities.ts'), 'utf8')
const pageConfigSource = readFileSync(resolve(import.meta.dirname, 'modelCheckPageConfig.ts'), 'utf8')

describe('modelCheckRunScoreDisplay 运行级分数四态', () => {
  it('scoreAvailable=true 且 maxScore>0 才显示数字分数', () => {
    expect(modelCheckRunScoreDisplay({ status: 'completed', score: 100, maxScore: 100, scoreAvailable: true })).toBe('score')
    expect(modelCheckRunScoreText({ status: 'completed', score: 100, maxScore: 100, scoreAvailable: true })).toBe('100 / 100')
  })

  it('新运行无分（score=0, maxScore=0, scoreAvailable=false）显示未计分，绝不 0 / 0', () => {
    expect(modelCheckRunScoreDisplay({ status: 'completed', score: 0, maxScore: 0, scoreAvailable: false })).toBe('unscored')
    expect(modelCheckRunScoreText({ status: 'completed', score: 0, maxScore: 0, scoreAvailable: false })).toBe('未计分')
  })

  it('显式 scoreAvailable=false 恒判无分（maxScore>0 也不解释为有分）', () => {
    expect(modelCheckRunScoreDisplay({ status: 'completed', score: 0, maxScore: 100, scoreAvailable: false })).toBe('unscored')
    expect(modelCheckRunScoreAvailable({ status: 'completed', score: 0, maxScore: 100, scoreAvailable: false })).toBe(false)
  })

  it('scoreAvailable 缺失（旧记录）按后端同一口径回退派生', () => {
    expect(modelCheckRunScoreDisplay({ status: 'completed', score: 25, maxScore: 31 })).toBe('score')
    expect(modelCheckRunScoreText({ status: 'completed', score: 25, maxScore: 31 })).toBe('25 / 31')
    expect(modelCheckRunScoreDisplay({ status: 'completed', score: 0, maxScore: 0 })).toBe('unscored')
  })

  it('running 显示占位 —，failed/canceled 占位不显示数字', () => {
    expect(modelCheckRunScoreDisplay({ status: 'running', score: 0, maxScore: 0, scoreAvailable: false })).toBe('pending')
    expect(modelCheckRunScoreText({ status: 'running', score: 0, maxScore: 0, scoreAvailable: false })).toBe('—')
    expect(modelCheckRunScoreDisplay({ status: 'failed', score: 0, maxScore: 0, scoreAvailable: false })).toBe('placeholder')
    expect(modelCheckRunScoreText({ status: 'canceled', score: 0, maxScore: 0, scoreAvailable: false })).toBe('—')
  })
})

describe('modelCheckQualityScoreText 质量判定分数三态', () => {
  it('v1 旧记录缺键显示未记录', () => {
    expect(modelCheckQualityScoreText({ score: undefined, threshold: undefined })).toBe('未记录')
    expect(modelCheckQualityScoreText({ score: undefined, threshold: 70 })).toBe('未记录')
  })

  it('v2 无分 score=null 显示未计分（不显示 0）', () => {
    expect(modelCheckQualityScoreText({ score: null, threshold: 70 })).toBe('未计分')
  })

  it('有分显示 score / threshold（百分比口径）', () => {
    expect(modelCheckQualityScoreText({ score: 67, threshold: 70 })).toBe('67 / 70')
  })
})

describe('modelCheckQualityCompleteText 判定完整性', () => {
  it('缺失显示未记录，布尔按完整/部分展示', () => {
    expect(modelCheckQualityCompleteText(undefined)).toBe('未记录')
    expect(modelCheckQualityCompleteText(true)).toBe('完整判定')
    expect(modelCheckQualityCompleteText(false)).toBe('部分判定')
  })
})

describe('modelCheckQuizScoreHeadline / PartialHeadline 题库标题', () => {
  it('完整判定显示 score/100 与通过数/已判定数', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true, executed: true, scoreAvailable: true, scoreComplete: true,
        configuredCount: 2, judgedCount: 2, passedCount: 2, failedCount: 0,
        unjudgedCount: 0, score: 100,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' },
          { questionId: 'q2', title: '题二', verdict: 'passed', reason: '回答正确' }
        ]
      }
    })!
    expect(modelCheckQuizScoreHeadline(summary)).toBe('100/100（2/2 题通过）')
  })

  it('零分显示 0/100 而不是未计分（有判定即有分）', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true, executed: true, scoreAvailable: true, scoreComplete: true,
        configuredCount: 1, judgedCount: 1, passedCount: 0, failedCount: 1,
        unjudgedCount: 0, score: 0,
        items: [{ questionId: 'q1', title: '题一', verdict: 'failed', reason: '回答不符' }]
      }
    })!
    expect(modelCheckQuizScoreHeadline(summary)).toBe('0/100（0/1 题通过）')
  })

  it('部分判定显示已判定/配置题数与当前得分', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true, executed: true, scoreAvailable: true, scoreComplete: false,
        configuredCount: 3, judgedCount: 1, passedCount: 1, failedCount: 0,
        unjudgedCount: 2, score: 100,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' },
          { questionId: 'q2', title: '题二', verdict: 'unavailable', reason: '请求未完成：上游超时', excludedFromScoring: true, unattempted: true },
          { questionId: 'q3', title: '题三', verdict: 'unavailable', reason: '请求未完成：上游超时', excludedFromScoring: true, unattempted: true }
        ]
      }
    })!
    expect(modelCheckQuizPartialHeadline(summary)).toBe('已判定 1/3 题，100 分')
  })

  it('无分（score=null）防御性显示未计分，不显示 0 / 0', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true, executed: true, scoreAvailable: true, scoreComplete: false,
        configuredCount: 2, judgedCount: 1, passedCount: 1, failedCount: 0,
        unjudgedCount: 1, score: null,
        items: [{ questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' }]
      }
    })!
    expect(modelCheckQuizScoreHeadline(summary)).toBe('未计分（1/1 题通过）')
    expect(modelCheckQuizPartialHeadline(summary)).toBe('已判定 1/2 题，未计分')
  })

  it('旧记录 31 分池保留原值派生（只读兼容，不伪造新字段）', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true, score: 25, maxScore: 31, deduction: 6,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' },
          { questionId: 'q2', title: '题二', verdict: 'unavailable', reason: '请求未完成' }
        ]
      }
    })!
    expect(summary.maxScore).toBe(31)
    expect(summary.deduction).toBe(6)
    expect(summary.scoreAvailable).toBeUndefined()
    // 旧记录无 passedCount/judgedCount：按 items 派生 passed=1, judged=1
    expect(modelCheckQuizScoreHeadline(summary)).toBe('25/100（1/1 题通过）')
  })
})

// —— 内联组件挂载（happy-dom）：验证 helper 驱动的渲染契约 ——
// vitest 未注册 @vitejs/plugin-vue 且无 @vue/test-utils：真实 SFC 渲染由 T397
// 后续核对；此处用 defineComponent/h 挂载验证同一 helper 输出的可见文案。

function mountText(component: ReturnType<typeof defineComponent>): string {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp(component)
  try {
    app.mount(host)
    return host.textContent ?? ''
  } finally {
    app.unmount()
    host.remove()
  }
}

describe('内联挂载：无分 run 不出现 0 / 0 且显示未计分', () => {
  const ScoreBlock = defineComponent({
    setup() {
      const runs = [
        { status: 'completed' as const, score: 0, maxScore: 0, scoreAvailable: false },
        { status: 'running' as const, score: 0, maxScore: 0, scoreAvailable: false },
        { status: 'failed' as const, score: 0, maxScore: 0, scoreAvailable: false },
        { status: 'completed' as const, score: 100, maxScore: 100, scoreAvailable: true }
      ]
      return () => h('div', runs.map((run) => h('span', { class: `score-${run.status}-${run.scoreAvailable}`, key: `${run.status}-${run.scoreAvailable}` }, modelCheckRunScoreText(run))))
    }
  })

  it('渲染文本包含未计分与占位 —，不含 0 / 0', () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp(ScoreBlock)
    try {
      app.mount(host)
      const spans = [...host.querySelectorAll('span')].map((el) => el.textContent ?? '')
      expect(spans).toEqual(['未计分', '—', '—', '100 / 100'])
      for (const span of spans) {
        expect(span).not.toBe('0 / 0')
        expect(span).not.toBe('0 / 100')
      }
    } finally {
      app.unmount()
      host.remove()
    }
  })
})

describe('内联挂载：新题库计数与旧记录只读展示', () => {
  const QuizBlock = defineComponent({
    setup() {
      const complete = modelCheckQuizSummary({
        customQuiz: {
          enabled: true, executed: true, scoreAvailable: true, scoreComplete: true,
          configuredCount: 3, judgedCount: 3, passedCount: 2, failedCount: 1,
          unjudgedCount: 0, score: 67,
          items: [
            { questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' },
            { questionId: 'q2', title: '题二', verdict: 'passed', reason: '回答正确' },
            { questionId: 'q3', title: '题三', verdict: 'failed', reason: '回答不符' }
          ]
        }
      })!
      const legacy = modelCheckQuizSummary({
        customQuiz: {
          enabled: true, score: 25, maxScore: 31, deduction: 6,
          items: [{ questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' }]
        }
      })!
      return () => h('div', [
        h('span', { class: 'quiz-complete' }, modelCheckQuizScoreHeadline(complete)),
        h('span', { class: 'quiz-legacy' }, modelCheckQuizScoreHeadline(legacy))
      ])
    }
  })

  it('新题库展示等权百分比计数；旧记录保留历史分值派生且不出现 31 分池字样', () => {
    const text = mountText(QuizBlock)
    expect(text).toContain('67/100（2/3 题通过）')
    expect(text).toContain('25/100（1/1 题通过）')
    expect(text).not.toContain('/31')
    expect(text).not.toContain('扣')
  })
})

// —— 真实 SFC 源码级断言（复用展示 helper、无静态模型表/退役指标）——
// 真实 SFC 渲染验证受 T397（vitest 无 vue 插件/无 @vue/test-utils）限制，
// 在此限制解除前以源码级断言钉住关键契约。

describe('SFC 源码级断言：ModelCheckRunDetailDrawer.vue', () => {
  it('分数区必须复用共享展示判定，无分显示未计分', () => {
    expect(drawerSource).toContain("modelCheckRunScoreDisplay")
    expect(drawerSource).toContain("runScoreDisplay === 'score'")
    expect(drawerSource).toContain('未计分')
    expect(drawerSource).not.toContain('0 / 0')
    expect(drawerSource).not.toContain('已判定题目未参与扣分')
    expect(drawerSource).not.toContain('已判定题目仍参与计分')
    expect(drawerSource).toContain('quizItemExcluded(item)')
    expect(drawerSource).toContain('quizSkipLabel(quizSummary.value?.skipReason)')
    expect(drawerSource).toContain('quizUnconfigured(quizSummary.value?.enabled')
    expect(drawerSource).not.toContain("if (quizNotExecuted.value) return '未配置题库")
  })

  it('不得再展示退役 Token/基线/差分/Tokenizer/长上下文指标与协议一致性标签', () => {
    expect(drawerSource).not.toContain('Token 诚信')
    expect(drawerSource).not.toContain('Token 差分')
    expect(drawerSource).not.toContain('固定开销基线')
    expect(drawerSource).not.toContain('Tokenizer')
    expect(drawerSource).not.toContain('长上下文')
    expect(drawerSource).not.toContain('identityDistance')
    expect(drawerSource).not.toContain('pairedDistance')
    expect(drawerSource).not.toContain('interceptBaseline')
    expect(drawerSource).not.toContain('tokenizerVersion')
    expect(drawerSource).not.toContain('detectionScope')
    expect(drawerSource).not.toContain('协议一致性子集')
  })

  it('题库小节按唯一质量分形状展示，不再 31 分池/扣分', () => {
    expect(drawerSource).toContain('quizScoreHeadline')
    expect(drawerSource).toContain('quizPartialHeadline')
    expect(drawerSource).not.toContain('quizSummary.maxScore')
    expect(drawerSource).not.toContain('quizSummary.deduction')
    expect(drawerSource).not.toContain('扣 ')
    expect(drawerSource).not.toContain('/ 31')
  })

  it('qualityDecision 分数与完整性必须经共享展示判定', () => {
    expect(drawerSource).toContain('modelCheckQualityScoreText')
    expect(drawerSource).toContain('modelCheckQualityCompleteText')
    expect(drawerSource).toContain('decisionCompleteText(run.qualityDecision.scoreComplete)')
  })
})

describe('SFC 源码级断言：ModelChecksView.vue 与无目录契约', () => {
  it('模型候选只来自账户定点补拉，无目录回退与默认模型', () => {
    expect(viewSource).toContain('modelCheckRunModelOptions(accountProfile)')
    expect(viewSource).not.toContain('supportedModels')
    expect(viewSource).not.toContain('.defaultModel')
    expect(viewSource).toContain("model: ''")
    expect(providerCapabilitiesSource).not.toContain('gpt-5.6-sol')
    expect(providerCapabilitiesSource).not.toContain('modelCheckAccountProfileRules')
    // r6 单档检测：/options 空契约，页面不再持有 defaultProfile/档位回退
    expect(pageConfigSource).not.toContain('defaultProfile')
    expect(pageConfigSource).not.toContain('supportedProfiles')
    expect(pageConfigSource).not.toContain('.supportedModels')
  })

  it('历史模型筛选由已加载历史记录与账户缓存模型派生', () => {
    expect(viewSource).toContain('for (const run of runs.value)')
    expect(viewSource).toContain('accountCachedModels.value')
  })

  it('终端终态行分数经共享展示判定，无题库输出无质量分说明', () => {
    expect(viewSource).toContain('modelCheckRunScoreText(summary)')
    expect(viewSource).toContain('未配置题库，本次无质量分')
    expect(viewSource).not.toContain('本题未计分')
    expect(viewSource).toContain('题库未完整评分')
    expect(viewSource.indexOf('quizSkipLabel(summary.customQuizSkipReason)')).toBeGreaterThan(0)
    expect(viewSource.indexOf('quizSkipLabel(summary.customQuizSkipReason)')).toBeLessThan(viewSource.indexOf('} else if (unjudged > 0)'))
  })

  it('r6 单档检测：无档位/超时处罚/可信对比残留，结束行展示综合质量分', () => {
    expect(viewSource).toContain('综合质量分')
    expect(viewSource).toContain('辅助扣分明细')
    expect(viewSource).not.toContain('快速检测')
    expect(viewSource).not.toContain('深度检测')
    expect(viewSource).not.toContain('--profile')
    expect(viewSource).not.toContain('--trusted-account')
    expect(viewSource).not.toContain('trustedComparison')
    expect(viewSource).not.toContain('超时按未通过计入')
    expect(viewSource).not.toContain('form.profile')
  })

  it('composite 终端分数行守卫与 appendModelCheckRunResult 同源，resultSummary 缺 scoreBasis 以 qualityDecision 兜底', () => {
    // 真实后端数据形状（resultSummary 只写 auxiliaryScore/customQuiz，scoreBasis 在
    // qualityDecision）下守卫不得恒 return：终端必须输出综合质量分行与逐项扣分行
    // （设计 §5.3 / AC-11）。判定本体在 modelCheckFormatters.isCompositeScoreRunDetail。
    expect(viewSource).toContain('const composite = isCompositeScoreRunDetail(meta, detail.qualityDecision?.scoreBasis)')
    expect(viewSource).toContain("if (!isCompositeScoreRunDetail(meta, detail.qualityDecision?.scoreBasis) || detail.status !== 'completed') return")
    expect(viewSource).not.toContain('isCompositeScoreRun(meta)')
  })

  it('r6 界面删减：历史列表无账户类型与模式列，详情无检测模式与可信对比', () => {
    expect(pageConfigSource).not.toContain("key: 'targetType'")
    expect(pageConfigSource).not.toContain("key: 'profile'")
    expect(drawerSource).not.toContain('检测模式')
    expect(drawerSource).not.toContain('可信对比')
    expect(drawerSource).not.toContain('profileText')
    expect(drawerSource).toContain('综合质量分')
  })
})
