import { describe, expect, it } from 'vitest'
import type { ModelCheckCheckResult } from '../../types/domain'
import {
  auxiliaryDeductionDetailText,
  checkMessage,
  checkStatusText,
  checkTitleByType,
  compositeScoreText,
  customQuizPartialText,
  customQuizSkipText,
  isCompositeScoreRun,
  isCompositeScoreRunDetail,
  itemAttemptCount,
  itemAttempts,
  modelCheckAuxiliaryScore,
  modelCheckCheckHasScore,
  modelCheckQuizState,
  quizSkipLabel,
  quizUnconfigured,
  modelCheckQuizPenalizedUnjudgedCount,
  modelCheckQuizSummary,
  modelCheckQuizUnjudgedCount,
  modelCheckRunScoreMeta,
  questionBankDateTimeText,
  questionCreatorText,
  questionDraftKey,
  questionTestVerdictColor,
  questionTestVerdictText,
  quizItemReasonText,
  quizItemRequestFailed,
  quizItemVerdictColor,
  quizItemVerdictText,
  redundantRunMessage,
  runConclusionMessage,
  runModelCheckUnverified,
  runStoppingTerminalType,
  selectRunTerminalCheck,
  splitTrustReasonCodes,
  translateProbeMessage,
  trustCoverageCodeText,
  trustReasonCodeText,
  scheduleIntervalRangeViolation,
  scheduleIntervalText,
  scheduleIntervalViolation,
  schedulePenaltyFailureRangeViolation,
  schedulePenaltySummaryText,
  schedulePendingFailuresText
} from './modelCheckFormatters'

describe('modelCheckQuizSummary 未执行判定', () => {
  it('新形状无分（未配置题库/题目失效/全部未判定）score=null 且原样透出', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: { enabled: true, executed: false, score: null, scoreAvailable: false, scoreComplete: false, items: [] }
    })
    expect(summary?.executed).toBe(false)
    expect(summary?.score).toBeNull()
    expect(summary?.scoreAvailable).toBe(false)
    expect(summary?.scoreComplete).toBe(false)
    expect(summary?.maxScore).toBeUndefined()
    expect(summary?.deduction).toBeUndefined()
  })

  it('解析新形状计数与逐题新键（timeoutPenalized/familyTerminal/unattempted）', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: true,
        scoreAvailable: true,
        scoreComplete: false,
        configuredCount: 3,
        judgedCount: 2,
        passedCount: 1,
        failedCount: 1,
        unjudgedCount: 1,
        timeoutPenalizedUnjudgedCount: 1,
        score: 50,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' },
          { questionId: 'q2', title: '题二', verdict: 'failed', reason: '回答不符' },
          { questionId: 'q3', title: '题三', verdict: 'unavailable', reason: '请求未完成：上游超时', excludedFromScoring: true, timeoutPenalized: true, familyTerminal: true }
        ]
      }
    })
    expect(summary?.configuredCount).toBe(3)
    expect(summary?.judgedCount).toBe(2)
    expect(summary?.passedCount).toBe(1)
    expect(summary?.failedCount).toBe(1)
    expect(summary?.scoreAvailable).toBe(true)
    expect(summary?.scoreComplete).toBe(false)
    expect(summary?.items[2]?.timeoutPenalized).toBe(true)
    expect(summary?.items[2]?.familyTerminal).toBe(true)
    expect(summary?.items[2]?.unattempted).toBeUndefined()
  })

  it('skipReason=quiz_questions_unavailable（配置题运行时失效）解析并生成题目不可用文案', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: false,
        scoreAvailable: false,
        score: null,
        skipReason: 'quiz_questions_unavailable',
        items: [{ questionId: '', title: '', verdict: 'unavailable', reason: 'quiz_questions_unavailable', excludedFromScoring: true }]
      }
    })
    expect(summary?.skipReason).toBe('quiz_questions_unavailable')
    expect(customQuizSkipText(summary!)).toBe('配置的题目在运行时全部或部分失效，本轮未形成质量分。')
  })

  it('executed=true 时按后端事实判定已执行（旧记录 31 分池保留只读原值）', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: true,
        score: 25,
        maxScore: 31,
        deduction: 6,
        items: [{ questionId: 'q1', title: '题目一', verdict: 'passed', reason: '回答正确' }]
      }
    })
    expect(summary?.executed).toBe(true)
    expect(summary?.score).toBe(25)
    expect(summary?.maxScore).toBe(31)
    expect(summary?.deduction).toBe(6)
  })

  it('历史缺陷数据（无 executed 字段、执行项空但 score=31）兜底判定为未执行', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: { enabled: true, score: 31, maxScore: 31, deduction: 0, items: [] }
    })
    expect(summary?.executed).toBe(false)
    expect(summary?.score).toBe(31)
    expect(summary?.items).toEqual([])
  })

  it('历史数据无 executed 字段且执行项全部为 unavailable/无 verdict（含全请求失败形态）时兜底判定为未执行', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        score: 31,
        maxScore: 31,
        deduction: 0,
        items: [
          // 后端全请求失败转 skipped 的真实形态：questionId 非空、verdict=unavailable
          { questionId: 'q1', title: 'Q1', verdict: 'unavailable' },
          { questionId: 'q2', title: 'Q2', verdict: 'unavailable' }
        ]
      }
    })
    expect(summary?.executed).toBe(false)
    expect(summary?.score).toBe(31)
  })

  it('历史数据无 executed 字段且存在 passed/failed 判定项时判定已执行', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        score: 31,
        maxScore: 31,
        deduction: 0,
        items: [
          { questionId: 'q1', title: 'Q1', verdict: 'unavailable' },
          { questionId: 'q2', title: 'Q2', verdict: 'failed' }
        ]
      }
    })
    expect(summary?.executed).toBe(true)
  })

  it('历史数据无 executed 字段但保留有效执行项时判定已执行并解析执行项', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        score: 25,
        maxScore: 31,
        deduction: 6,
        items: [
          { questionId: 'q1', title: '题目一', verdict: 'passed', reason: '回答正确' },
          { questionId: 'q2', title: '题目二', verdict: 'unavailable', reason: '无法判定' }
        ]
      }
    })
    expect(summary?.executed).toBe(true)
    expect(summary?.items).toEqual([
      { questionId: 'q1', title: '题目一', verdict: 'passed', reason: '回答正确' },
      { questionId: 'q2', title: '题目二', verdict: 'unavailable', reason: '无法判定' }
    ])
  })

  it('保留无 questionId 的题目失效聚合项，供详情解释“已到达但题目失效”', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: false,
        score: 0,
        maxScore: 31,
        deduction: 0,
        items: [{ questionId: '', title: '', verdict: 'unavailable', reason: 'quiz_questions_unavailable' }]
      }
    })
    expect(summary?.items).toEqual([
      { questionId: '', title: '', verdict: 'unavailable', reason: 'quiz_questions_unavailable' }
    ])
    expect(modelCheckQuizState(summary)).toBe('reached_no_verdict')
  })

  it('customQuiz 缺失时返回 undefined', () => {
    expect(modelCheckQuizSummary(undefined)).toBeUndefined()
    expect(modelCheckQuizSummary({})).toBeUndefined()
  })
})

describe('questionBankDateTimeText 题库时间去毫秒', () => {
  it('去除秒后的毫秒段', () => {
    expect(questionBankDateTimeText('2026-10-08T09:16:02.389Z').endsWith('.389')).toBe(false)
    expect(questionBankDateTimeText('2026-10-08T09:16:02.389Z')).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/)
  })

  it('无毫秒的时间保持不变', () => {
    const value = questionBankDateTimeText('2026-10-08T09:16:02Z')
    expect(value).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/)
  })

  it('空值显示占位符', () => {
    expect(questionBankDateTimeText(undefined)).toBe('-')
  })
})

describe('questionCreatorText 提交人展示', () => {
  it('优先显示管理面透出的显示名', () => {
    expect(questionCreatorText({ createdByName: '造数-管理员用户', createdBy: 'mockdata_user_admin' })).toBe('造数-管理员用户')
  })

  it('显示名缺失时回退创建者 id，不静默消失', () => {
    expect(questionCreatorText({ createdBy: 'mockdata_user_admin' })).toBe('mockdata_user_admin')
    expect(questionCreatorText({ createdByName: '   ', createdBy: 'mockdata_user_admin' })).toBe('mockdata_user_admin')
  })
})

describe('questionTestVerdict 展示映射', () => {
  it('四种 verdict 各有中文文案', () => {
    expect(questionTestVerdictText('pass')).toBe('通过')
    expect(questionTestVerdictText('fail')).toBe('未通过')
    expect(questionTestVerdictText('invalid')).toBe('无法判定')
    expect(questionTestVerdictText('request_failed')).toBe('请求失败')
  })

  it('颜色只作辅助语义：四态各有 tag 色，文案始终保留', () => {
    expect(questionTestVerdictColor('pass')).toBe('green')
    expect(questionTestVerdictColor('fail')).toBe('red')
    expect(questionTestVerdictColor('invalid')).toBe('default')
    expect(questionTestVerdictColor('request_failed')).toBe('warning')
  })
})

describe('questionDraftKey 提交门禁内容指纹', () => {
  it('题面、参考答案或要点变化都导致键变化', () => {
    expect(questionDraftKey('q1', 'a', [])).not.toBe(questionDraftKey('q2', 'a', []))
    expect(questionDraftKey('q', 'a1', [])).not.toBe(questionDraftKey('q', 'a2', []))
    expect(questionDraftKey('q', 'a', ['k1'])).not.toBe(questionDraftKey('q', 'a', ['k2']))
    expect(questionDraftKey('q', 'a', ['k1', 'k2'])).not.toBe(questionDraftKey('q', 'a', ['k2', 'k1']))
  })

  it('题面与参考答案的首尾空白差异归一，不触发重测', () => {
    expect(questionDraftKey('  q  ', 'a', [])).toBe(questionDraftKey('q', 'a', []))
    expect(questionDraftKey('q', '\n a \t', [])).toBe(questionDraftKey('q', 'a', []))
  })
})

describe('splitTrustReasonCodes 覆盖缺口与异常码分组', () => {
  it('生产真实覆盖缺口数组全部归入 coverage，anomalies 为空', () => {
    const codes = ['stability', 'distribution', 'behavior_probe', 'long_context', 'sampling_statistics', 'token_integrity_partial', 'token_integrity_evidence_insufficient']
    const split = splitTrustReasonCodes(codes)
    expect(split.anomalies).toEqual([])
    expect(split.coverage).toEqual(codes)
  })

  it('异常码与未知码归入 anomalies，缺口码归入 coverage，保持输入顺序且不去重', () => {
    const split = splitTrustReasonCodes([
      'proportional_padding',
      'token_integrity_partial',
      'totally_unknown',
      'token_integrity_not_applicable',
      'model_response_evidence_unavailable',
      'cross_model',
      'proportional_padding'
    ])
    expect(split.anomalies).toEqual(['proportional_padding', 'totally_unknown', 'proportional_padding'])
    expect(split.coverage).toEqual(['token_integrity_partial', 'token_integrity_not_applicable', 'model_response_evidence_unavailable', 'cross_model'])
  })
})

describe('trustCoverageCodeText 覆盖缺口文案', () => {
  it('各后缀与裸族名按族名标签生成中文文案', () => {
    expect(trustCoverageCodeText('stability')).toBe('稳定性探针未覆盖')
    expect(trustCoverageCodeText('token_integrity_partial')).toBe('Token 用量诊断未形成完整证据')
    expect(trustCoverageCodeText('token_integrity_evidence_insufficient')).toBe('Token 用量诊断证据不足')
    expect(trustCoverageCodeText('sampling_statistics_not_applicable')).toBe('采样统计分析不适用')
    expect(trustCoverageCodeText('cross_model')).toBe('辅助模型对照未覆盖')
  })

  it('模型响应证据不可用与未知码兜底', () => {
    expect(trustCoverageCodeText('model_response_evidence_unavailable')).toBe('模型响应证据不可用')
    expect(trustCoverageCodeText('totally_unknown')).toBe('未知原因码：totally_unknown')
  })
})

describe('trustReasonCodeText 异常原因码文案', () => {
  it('既有映射保持不变', () => {
    expect(trustReasonCodeText('proportional_padding')).toBe('差分斜率疑似比例灌水')
    expect(trustReasonCodeText('undeclared_response_model_mismatch')).toBe('响应模型与请求不一致')
    expect(trustReasonCodeText('protocol_check_failed')).toBe('协议探针未通过')
  })

  it('生成侧真实异常码全量映射（trust.go cross_model_mismatch / token_integrity_anomaly）', () => {
    expect(trustReasonCodeText('cross_model_mismatch')).toBe('辅助模型对照不一致')
    expect(trustReasonCodeText('token_integrity_anomaly')).toBe('Token 用量诊断异常')
  })

  it('未知码回退未知原因码', () => {
    expect(trustReasonCodeText('totally_unknown')).toBe('未知原因码：totally_unknown')
  })
})

describe('translateProbeMessage 探针消息翻译', () => {
  it('七类后端英文消息映射为中文', () => {
    expect(translateProbeMessage('J3b probe timed out')).toBe('探针请求超时（上游未在预算内完成响应）')
    expect(translateProbeMessage('J3b probe canceled')).toBe('探针已取消')
    expect(translateProbeMessage('J3b model check canceled without quality evidence')).toBe('检测在形成质量结果前被取消')
    expect(translateProbeMessage('J3b upstream request failed: dial tcp 10.0.0.1:443: connect refused')).toBe('上游请求失败：dial tcp 10.0.0.1:443: connect refused')
    expect(translateProbeMessage('J3b upstream response read failed')).toBe('上游响应读取失败')
    expect(translateProbeMessage('J3b upstream returned HTTP 429')).toBe('上游返回 HTTP 429')
    expect(translateProbeMessage('J3b upstream response exceeded limit')).toBe('上游响应超过大小上限')
    expect(translateProbeMessage('J3b OAuth Codex response stream incomplete')).toBe('OAuth Codex 响应流未完成')
  })

  it('不匹配的消息原样返回', () => {
    expect(translateProbeMessage('some future english message')).toBe('some future english message')
    expect(translateProbeMessage('J3b upstream returned HTTP')).toBe('J3b upstream returned HTTP')
  })

  it('Key 模型准入 busy/blocked 翻译为可区分的用户文案', () => {
    expect(translateProbeMessage('J3b upstream request failed: gateway dispatch key-model admission busy')).toBe(
      '上游请求失败：Key 模型并发槽已满（同账户同模型），等待在途请求结束后可重试'
    )
    expect(translateProbeMessage('J3b upstream request failed: gateway dispatch key-model admission blocked')).toBe(
      '上游请求失败：Key 模型运行态禁止前台请求（屏蔽或冷却中）'
    )
    expect(translateProbeMessage('J3b upstream request failed: gateway dispatch account circuit admission blocked')).toBe(
      '上游请求失败：账户电路短屏蔽中（同账户近期失败退避）'
    )
  })

  it('范围跳过内部码翻译为可读原因', () => {
    expect(translateProbeMessage('protocol_scope_not_applicable')).toBe('当前协议不适用该检测项')
    expect(translateProbeMessage('model_catalog_scope_not_applicable')).toBe('模型不在当前目录，该项不适用')
    expect(translateProbeMessage('tokenizer_snapshot_not_attached')).toBe('缺少 Tokenizer 快照，Token 用量诊断未执行')
    expect(translateProbeMessage('trusted_comparison_not_attached')).toBe('未配置可信对比账户')
    expect(translateProbeMessage('quiz_questions_unavailable')).toBe('配置的题目在运行时全部失效')
  })
})

describe('检测项重试时间线', () => {
  it('解析结构化 attempts[]', () => {
    expect(itemAttempts({
      attempts: [
        { durationMilliseconds: 20000, httpStatus: 0, error: 'J3b probe timed out' },
        { durationMilliseconds: 12, httpStatus: 0, error: 'J3b upstream request failed: gateway dispatch key-model admission busy' }
      ]
    })).toEqual([
      { index: 1, durationMs: 20000, httpStatus: undefined, error: 'J3b probe timed out' },
      { index: 2, durationMs: 12, httpStatus: undefined, error: 'J3b upstream request failed: gateway dispatch key-model admission busy' }
    ])
    expect(itemAttemptCount({ attempts: [{}, {}, {}] })).toBe(3)
  })

  it('旧记录回退 attemptStatusCodes 与 retryAttemptCount', () => {
    expect(itemAttempts({ attemptStatusCodes: [0, 0, 0], retryAttemptCount: 2 })).toEqual([
      { index: 1, httpStatus: undefined },
      { index: 2, httpStatus: undefined },
      { index: 3, httpStatus: undefined }
    ])
    expect(itemAttemptCount({ retryAttemptCount: 2 })).toBe(3)
    expect(itemAttempts({})).toEqual([])
    expect(itemAttemptCount({})).toBe(0)
  })
})

describe('customQuizSkipText 题库未执行原因', () => {
  const base = { enabled: true, executed: false, score: 0, maxScore: 31, deduction: 0, items: [] }

  it('前序终止时点名终止项并解释题库是最后一步', () => {
    expect(customQuizSkipText({ ...base, skipReason: 'prior_terminal_failure' }, '指令完整性复读')).toBe(
      '检测在「指令完整性复读」终止；题库测试是流程最后一步，因此未执行。'
    )
  })

  it('not_reached 时说明未到达题库环节', () => {
    expect(customQuizSkipText({ ...base, skipReason: 'not_reached' })).toBe(
      '检测未到达题库环节（前序检测项未通过或已终止），题库测试未执行。'
    )
  })

  it('旧记录缺失 skipReason 时不臆断未到达原因', () => {
    expect(customQuizSkipText(base)).toBe('该记录未记录题库测试未执行的原因。')
  })

  it('题库已到达但配置题目全部失效时说明题目失效', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: false,
        score: 0,
        maxScore: 31,
        deduction: 0,
        items: [{ questionId: '', title: '', verdict: 'unavailable', reason: 'quiz_questions_unavailable' }]
      }
    })
    expect(customQuizSkipText(summary!)).toBe('配置的题目在运行时全部或部分失效，本轮未形成质量分。')
  })

  it('题库已到达但单题请求失败时说明没有获得判定，不误报前序终止', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: false,
        score: 0,
        maxScore: 31,
        deduction: 0,
        items: [{ questionId: 'q1', title: '题一', verdict: 'unavailable', reason: '请求未完成：上游超时（尝试 3/3 次）' }]
      }
    })
    expect(modelCheckQuizState(summary)).toBe('reached_no_verdict')
    expect(customQuizSkipText(summary!)).toBe('题目请求未完成或判定无效。')
  })

  it('未获得判定且超时处罚扣分时说明扣分事实', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: false,
        score: 0,
        maxScore: 31,
        deduction: 31,
        timeoutPenalizedUnjudgedCount: 1,
        items: [{ questionId: 'q1', title: '题一', verdict: 'unavailable', reason: '请求未完成：上游超时（尝试 3/3 次）' }]
      }
    })
    expect(customQuizSkipText(summary!)).toBe('题目请求未完成或判定无效；其中 1 题按超时处罚计入未通过。')
  })

  it('题库四态区分未到达、已到达无判定、部分执行、完整执行', () => {
    expect(modelCheckQuizState(undefined)).toBeUndefined()
    expect(modelCheckQuizState(mod({}))).toBeUndefined()
    expect(modelCheckQuizState(mod({ enabled: true, executed: false, items: [] }))).toBe('not_reached')
    expect(modelCheckQuizState(mod({ enabled: true, executed: false, items: [{ questionId: 'q1', verdict: 'unavailable' }] }))).toBe('reached_no_verdict')
    expect(modelCheckQuizState(mod({ enabled: true, executed: true, items: [{ questionId: 'q1', verdict: 'passed' }, { questionId: 'q2', verdict: 'unavailable' }] }))).toBe('partial')
    expect(modelCheckQuizState(mod({ enabled: true, executed: true, items: [{ questionId: 'q1', verdict: 'passed' }] }))).toBe('executed')
  })

  it('保留历史逐题计分证据，缺少 enabled 与明确未启用分开处理', () => {
    const old = modelCheckQuizSummary({ customQuiz: { executed: true, items: [
      { verdict: 'passed', familyTerminal: true, excludedFromScoring: true },
      { verdict: 'unavailable', familyTerminal: true, excludedFromScoring: true }
    ] } })
    expect(modelCheckQuizState(old)).toBe('partial')
    expect(old?.items[0].excludedFromScoring).toBe(true)
    const unknown = modelCheckQuizSummary({ customQuiz: {} })
    expect(unknown?.enabled).toBeUndefined()
    expect(modelCheckQuizSummary({ customQuiz: { enabled: false } })?.enabled).toBe(false)
    const reached = modelCheckQuizSummary({ customQuiz: { items: [{ verdict: 'unavailable' }] } })
    expect(modelCheckQuizState(reached)).toBe('reached_no_verdict')
    expect(quizUnconfigured(reached?.enabled, false)).toBe(false)
  })

  it('有配置但前序终止或未到达时，不得说明为未配置', () => {
    for (const [skipReason, expected] of [
      ['prior_terminal_failure', '题库测试未执行（前序终止）'],
      ['not_reached', '题库测试未执行（未到达）'],
      ['quiz_questions_unavailable', '配置的题目已失效']
    ] as const) {
      const quiz = mod({ enabled: true, executed: false, skipReason, items: [] })
      expect(quizUnconfigured(quiz?.enabled, true)).toBe(false)
      expect(quizSkipLabel(quiz?.skipReason)).toBe(expected)
    }
    expect(quizSkipLabel(undefined)).toBe('')
    expect(quizUnconfigured(false, false)).toBe(true)
    expect(quizUnconfigured(undefined, true)).toBe(true)
    expect(quizUnconfigured(undefined, false)).toBe(false)
  })

  it('partial 状态解释已判定、未判定与未计分边界，解析 excludedFromScoring', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: true,
        score: 31,
        maxScore: 31,
        deduction: 0,
        unjudgedCount: 1,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '结论一致', excludedFromScoring: true },
          { questionId: 'q2', title: '题二', verdict: 'unavailable', reason: '请求未完成：上游超时', excludedFromScoring: true }
        ]
      }
    })
    expect(modelCheckQuizState(summary)).toBe('partial')
    expect(modelCheckQuizUnjudgedCount(summary!)).toBe(1)
    expect(summary?.items[0].excludedFromScoring).toBe(true)
    expect(customQuizPartialText(summary!)).toBe('有 1 题未获得判定；未判定题不计入质量分。')
    expect(customQuizPartialText(summary!, '题二')).toBe('题库在「题二」处终止；1 题未获得判定，未判定题不计入质量分。')
  })

  it('超时处罚开启时未判定题按结构化字段说明扣分，不宣称不扣分', () => {
    const summary = modelCheckQuizSummary({
      customQuiz: {
        enabled: true,
        executed: true,
        score: 16,
        maxScore: 31,
        deduction: 15,
        unjudgedCount: 1,
        timeoutPenalizedUnjudgedCount: 1,
        items: [
          { questionId: 'q1', title: '题一', verdict: 'passed', reason: '结论一致' },
          { questionId: 'q2', title: '题二', verdict: 'unavailable', reason: '请求未完成：上游超时', excludedFromScoring: true }
        ]
      }
    })
    expect(modelCheckQuizPenalizedUnjudgedCount(summary!)).toBe(1)
    expect(customQuizPartialText(summary!)).toBe('有 1 题未获得判定；其中 1 题按超时处罚计入未通过，其余未判定题不计入质量分。')
    expect(customQuizPartialText(summary!, '题二')).toBe('题库在「题二」处终止；1 题未获得判定（其中 1 题按超时处罚计入未通过），未判定题不计入质量分。')
  })

  it('旧 partial 记录缺 unjudgedCount 时按 unavailable 项派生', () => {
    const summary = mod({
      enabled: true,
      executed: true,
      items: [
        { questionId: 'q1', verdict: 'passed' },
        { questionId: 'q2', verdict: 'unavailable' }
      ]
    })
    expect(modelCheckQuizUnjudgedCount(summary!)).toBe(1)
    expect(modelCheckQuizState(summary)).toBe('partial')
  })
})

function mod(summary: Record<string, unknown>) {
  return modelCheckQuizSummary({ customQuiz: { score: 0, maxScore: 31, deduction: 0, ...summary } })
}

describe('quizItemReasonText 题库逐题原因', () => {
  it('翻译题目失效内部码并保留已组装的中文原因', () => {
    expect(quizItemReasonText('quiz_questions_unavailable')).toBe('配置的题目在运行时全部失效')
    expect(quizItemReasonText('请求未完成：上游超时（尝试 3/3 次）')).toBe('请求未完成：上游超时（尝试 3/3 次）')
    expect(quizItemReasonText('  ')).toBe('-')
  })

  it('翻译 reason 中嵌入的调度准入内部标识并保留外围上下文', () => {
    expect(quizItemReasonText('请求未完成：上游请求失败：gateway dispatch key-model admission busy（尝试 3/3 次）')).toBe(
      '请求未完成：上游请求失败：Key 模型并发槽已满（同账户同模型）（尝试 3/3 次）'
    )
  })
})

describe('题库逐题判定展示', () => {
  const unavailable = { questionId: 'q1', title: '题一', verdict: 'unavailable' as const, reason: '请求未完成' }
  const passed = { questionId: 'q2', title: '题二', verdict: 'passed' as const, reason: '结论一致' }

  it('只有 unavailable + requestFailure 才标为请求失败，不把判定结论误标', () => {
    expect(quizItemRequestFailed(unavailable, { requestFailure: true })).toBe(true)
    expect(quizItemRequestFailed(passed, { requestFailure: true })).toBe(false)
    expect(quizItemRequestFailed(unavailable, { requestFailure: false })).toBe(false)
    expect(quizItemVerdictText(unavailable, true)).toBe('请求失败')
    expect(quizItemVerdictColor(unavailable, true)).toBe('warning')
    expect(quizItemVerdictText(passed, false)).toBe('通过')
    expect(quizItemVerdictColor(passed, false)).toBe('green')
  })
})

describe('runStoppingTerminalType / selectRunTerminalCheck 终止项判定', () => {
  const check = (overrides: Partial<ModelCheckCheckResult>): ModelCheckCheckResult => ({
    id: overrides.id ?? 'c1',
    runId: 'r1',
    itemKey: overrides.itemType ?? 'protocol_basic',
    itemType: overrides.itemType ?? 'protocol_basic',
    status: overrides.status ?? 'failed',
    score: 0,
    maxScore: 10,
    evidenceSummary: { terminalFailure: true },
    createdAt: '2026-10-12T00:00:00Z',
    updatedAt: '2026-10-12T00:00:00Z',
    ...overrides
  })

  it('token/可信对照家族不终止整轮，核心探针与题库终止整轮', () => {
    expect(runStoppingTerminalType('token_integrity')).toBe(false)
    expect(runStoppingTerminalType('trusted_comparison.protocol_stream')).toBe(false)
    expect(runStoppingTerminalType('comparison')).toBe(false)
    expect(runStoppingTerminalType('protocol_stream')).toBe(true)
    expect(runStoppingTerminalType('custom_quiz')).toBe(true)
  })

  it('只选真正的整轮终止项，忽略 token/可信对照的家族终态', () => {
    expect(selectRunTerminalCheck([])).toBeUndefined()
    expect(selectRunTerminalCheck([
      check({ id: 'token', itemType: 'token_integrity' }),
      check({ id: 'compare', itemType: 'trusted_comparison.protocol_stream' })
    ])).toBeUndefined()
    expect(selectRunTerminalCheck([
      check({ id: 'token', itemType: 'token_integrity' }),
      check({ id: 'core', itemType: 'protocol_stream' })
    ])?.id).toBe('core')
  })

  it('显式 modelCheckUnverified 优先于终止项推断（超时处罚开启时后端显式 false）', () => {
    const terminalChecks = [check({ id: 'core', itemType: 'protocol_stream' })]
    expect(runModelCheckUnverified({ modelCheckUnverified: false }, terminalChecks)).toBe(false)
    expect(runModelCheckUnverified({ modelCheckUnverified: true }, [])).toBe(true)
    expect(runModelCheckUnverified(undefined, terminalChecks)).toBe(true)
    expect(runModelCheckUnverified({}, [])).toBe(false)
  })
})

describe('redundantRunMessage 结论卡消息去重', () => {
  it('通用结论与标题完全相同时不再重复展示', () => {
    expect(redundantRunMessage('检测完成', '检测完成')).toBe(true)
    expect(redundantRunMessage('检测失败', '检测失败')).toBe(true)
    expect(redundantRunMessage('检测已取消', '检测已取消')).toBe(true)
  })

  it('标题已细化时通用“检测完成”仍视为冗余', () => {
    expect(redundantRunMessage('检测完成', '检测完成，题库部分未判定')).toBe(true)
    expect(redundantRunMessage('检测完成', '检测未完整执行')).toBe(true)
    expect(redundantRunMessage('检测完成', '检测完成，发现疑似不符')).toBe(true)
  })

  it('真实原因与未知文案保留', () => {
    expect(redundantRunMessage('响应模型字段与请求模型不一致，目标链路疑似被替换或降级', '检测完成，发现疑似不符')).toBe(false)
    expect(redundantRunMessage('上游账户额度耗尽', '检测完成')).toBe(false)
    expect(redundantRunMessage('', '检测完成')).toBe(true)
    expect(redundantRunMessage(undefined, '检测完成')).toBe(true)
  })

  it('无标题时仍过滤通用终态文案（终端结束行）', () => {
    expect(redundantRunMessage('检测完成')).toBe(true)
    expect(redundantRunMessage('检测失败')).toBe(true)
    expect(redundantRunMessage('目标模型链路不可检测或上游不可用')).toBe(false)
  })
})

describe('runConclusionMessage 未完整执行的等级套话过滤', () => {
  it('未完整执行时隐藏软等级结论，保留不可检测原因与 suspicious 硬结论', () => {
    expect(runConclusionMessage('快速检测未发现明显异常，仅形成初步估计；需要更高准确度请开启深度检测', '检测未完整执行', true, 'likely')).toBeUndefined()
    expect(runConclusionMessage('关键行为或稳定性探针未形成完整模型可信度证据', '检测未完整执行', true, 'uncertain')).toBeUndefined()
    expect(runConclusionMessage('目标模型链路不可检测或上游不可用', '检测未完整执行', true, 'unavailable')).toBe(
      '目标模型链路不可检测或上游不可用'
    )
    expect(runConclusionMessage('响应模型字段与请求模型不一致，目标链路疑似被替换或降级', '检测未完整执行', true, 'suspicious')).toBe(
      '响应模型字段与请求模型不一致，目标链路疑似被替换或降级'
    )
  })

  it('完整执行或通用终态文案按既有去重规则处理', () => {
    expect(runConclusionMessage('快速检测未发现明显异常，仅形成初步估计', '检测完成', false, 'likely')).toBe(
      '快速检测未发现明显异常，仅形成初步估计'
    )
    expect(runConclusionMessage('检测完成', '检测完成', false, 'likely')).toBeUndefined()
    expect(runConclusionMessage('', '检测完成', false, 'likely')).toBeUndefined()
  })
})

describe('checkMessage 检测项消息三级回退', () => {
  const baseCheck: ModelCheckCheckResult = {
    id: 'c1',
    runId: 'r1',
    itemKey: 'custom_quiz.q1',
    itemType: 'custom_quiz',
    status: 'failed',
    score: 0,
    maxScore: 1,
    evidenceSummary: {},
    createdAt: '2026-10-12T00:00:00Z',
    updatedAt: '2026-10-12T00:00:00Z'
  }
  const makeCheck = (overrides: Partial<ModelCheckCheckResult>): ModelCheckCheckResult => ({ ...baseCheck, ...overrides })

  it('message 非空时优先消费并翻译探针英文消息', () => {
    expect(checkMessage(makeCheck({ evidenceSummary: { message: 'J3b probe timed out' } }))).toBe('探针请求超时（上游未在预算内完成响应）')
    expect(checkMessage(makeCheck({ evidenceSummary: { message: 'J3b probe timed out', error: 'J3b probe canceled' } }))).toBe('探针请求超时（上游未在预算内完成响应）')
  })

  it('message 空白时回退 error 键（custom_quiz 失败证据）且英文 error 被翻译', () => {
    expect(checkMessage(makeCheck({ evidenceSummary: { error: 'J3b upstream returned HTTP 401' } }))).toBe('上游返回 HTTP 401')
    expect(checkMessage(makeCheck({ evidenceSummary: { message: '   ', error: 'J3b upstream request failed: connect refused' } }))).toBe('上游请求失败：connect refused')
  })

  it('evidence 两级皆空时回退 check.errorMessage，全部为空返回 undefined', () => {
    expect(checkMessage(makeCheck({ evidenceSummary: {}, errorMessage: 'J3b probe canceled' }))).toBe('探针已取消')
    expect(checkMessage(makeCheck({ evidenceSummary: { message: '   ', error: '  ' }, errorMessage: '   ' }))).toBeUndefined()
    expect(checkMessage(makeCheck({ evidenceSummary: {} }))).toBeUndefined()
  })
})

describe('检测项类型中文标题（可信对比家族与分布项）', () => {
  it('覆盖后端真实写入的 itemType（suite.go Evaluation.Kind）', () => {
    expect(checkTitleByType('distribution', 'distribution')).toBe('分布对照')
    expect(checkTitleByType('comparison', 'comparison')).toBe('可信对比')
    expect(checkTitleByType('trusted_comparison.comparison', 'trusted_comparison.comparison')).toBe('可信对比核心探针')
    expect(checkTitleByType('comparison_evidence', 'comparison_evidence')).toBe('可信对比证据核验')
  })

  it('未登记类型仍回退 itemKey（技术键，不虚构标题）', () => {
    expect(checkTitleByType('unknown_type', 'target.basic')).toBe('target.basic')
  })
})

describe('可信度异常原因码映射', () => {
  it('覆盖 trust_store.go upsertTrustLatest 叠加的映射状态码', () => {
    expect(trustReasonCodeText('mapping_status_conflict')).toBe('模型映射状态观测互相冲突')
    expect(trustReasonCodeText('mapping_status_invalid')).toBe('模型映射状态取值异常')
  })

  it('两个新码按异常组分组（不落入覆盖缺口组）', () => {
    const { anomalies, coverage } = splitTrustReasonCodes(['mapping_status_conflict', 'mapping_status_invalid'])
    expect(anomalies).toEqual(['mapping_status_conflict', 'mapping_status_invalid'])
    expect(coverage).toEqual([])
  })
})

describe('检测项逐项计分判定', () => {
  it('仅已计分项展示分数，不计分项与 familyTerminal 未计分项不展示', () => {
    expect(modelCheckCheckHasScore({ status: 'passed', maxScore: 15 })).toBe(true)
    expect(modelCheckCheckHasScore({ status: 'failed', maxScore: 10 })).toBe(true)
    expect(modelCheckCheckHasScore({ status: 'warning', maxScore: 10 })).toBe(true)
    expect(modelCheckCheckHasScore({ status: 'passed', maxScore: 0 })).toBe(false)
    expect(modelCheckCheckHasScore({ status: 'skipped', maxScore: 10 })).toBe(false)
    expect(modelCheckCheckHasScore({ status: 'warning', maxScore: 0 })).toBe(false)
    expect(modelCheckCheckHasScore({ status: 'skipped', maxScore: 0 })).toBe(false)
    expect(modelCheckCheckHasScore({ status: 'warning', maxScore: 10, familyTerminal: true })).toBe(false)
    expect(modelCheckCheckHasScore({ status: 'failed', maxScore: 10, familyTerminal: true })).toBe(false)
  })
})

describe('r6 综合计分解析与展示（auxiliaryScore / scoreBasis）', () => {
  it('checkStatusText 的 skipped 文案为「未执行」（r6 起不再写「未计分」）', () => {
    expect(checkStatusText('skipped')).toBe('未执行')
    expect(checkStatusText('passed')).toBe('通过')
    expect(checkStatusText('warning')).toBe('需关注')
    expect(checkStatusText('failed')).toBe('失败')
  })

  it('解析 resultSummary.auxiliaryScore 的 deduction/maxDeduction/items', () => {
    const auxiliary = modelCheckAuxiliaryScore({
      auxiliaryScore: {
        deduction: 6,
        maxDeduction: 20,
        items: [
          { kind: 'protocol_stream', status: 'failed', weight: 4, deducted: 4 },
          { kind: 'behavior_probe', status: 'warning', weight: 4, deducted: 2 },
          { kind: 'identity_anchor', status: 'passed', weight: 4, deducted: 0 }
        ]
      }
    })
    expect(auxiliary?.deduction).toBe(6)
    expect(auxiliary?.maxDeduction).toBe(20)
    expect(auxiliary?.items).toEqual([
      { kind: 'protocol_stream', status: 'failed', weight: 4, deducted: 4 },
      { kind: 'behavior_probe', status: 'warning', weight: 4, deducted: 2 },
      { kind: 'identity_anchor', status: 'passed', weight: 4, deducted: 0 }
    ])
  })

  it('历史运行无 auxiliaryScore 键返回 undefined；坏键不伪造 0 值明细', () => {
    expect(modelCheckAuxiliaryScore(undefined)).toBeUndefined()
    expect(modelCheckAuxiliaryScore({})).toBeUndefined()
    expect(modelCheckAuxiliaryScore({ auxiliaryScore: { deduction: 3 } })).toBeUndefined()
    expect(modelCheckAuxiliaryScore({ auxiliaryScore: { deduction: 3, maxDeduction: 20, items: [{ status: 'failed' }] } })?.items).toEqual([])
  })

  it('scoreBasis 判别 composite 运行；历史 custom_quiz/缺失不进入综合分支', () => {
    expect(isCompositeScoreRun({ scoreBasis: 'composite' })).toBe(true)
    expect(isCompositeScoreRun({ scoreBasis: 'custom_quiz' })).toBe(false)
    expect(isCompositeScoreRun({})).toBe(false)
    const meta = modelCheckRunScoreMeta({ scoreBasis: 'composite', quizScore: 100, auxDeduction: 6 })
    expect(meta.scoreBasis).toBe('composite')
    expect(meta.quizScore).toBe(100)
    expect(meta.auxDeduction).toBe(6)
    expect(modelCheckRunScoreMeta({}).quizScore).toBeUndefined()
    expect(modelCheckRunScoreMeta({ quizScore: null }).quizScore).toBeNull()
    expect(modelCheckRunScoreMeta({ auxDeduction: 'x' }).auxDeduction).toBeUndefined()
  })

  it('真实后端数据形状：resultSummary 不含 scoreBasis 时守卫以 qualityDecision.scoreBasis 兜底，终端输出综合分行', () => {
    // v7+ 综合分运行（runtime.go finalize）：resultSummary 只写 auxiliaryScore/
    // customQuiz，scoreBasis/quizScore/auxDeduction 写在 qualityDecision。
    const resultSummary = {
      auxiliaryScore: {
        deduction: 6,
        maxDeduction: 20,
        items: [
          { kind: 'identity_selfreport', status: 'failed', weight: 4, deducted: 4 },
          { kind: 'behavior_probe', status: 'warning', weight: 4, deducted: 2 }
        ]
      },
      customQuiz: {
        enabled: true,
        executed: true,
        scoreAvailable: true,
        scoreComplete: true,
        configuredCount: 1,
        judgedCount: 1,
        passedCount: 1,
        failedCount: 0,
        unjudgedCount: 0,
        score: 100,
        items: [{ questionId: 'q1', title: '题一', verdict: 'passed', reason: '回答正确' }]
      }
    }
    const qualityDecision = { scoreBasis: 'composite' as const, quizScore: 100, auxDeduction: 6 }
    const meta = modelCheckRunScoreMeta(resultSummary)
    expect(meta.scoreBasis).toBeUndefined()
    // 修复前守卫 isCompositeScoreRun(meta) 恒 false：appendCompositeResultLine 恒 return，
    // 终端永不输出综合质量分行与逐项扣分行（设计 §5.3 / AC-11）。
    expect(isCompositeScoreRun(meta)).toBe(false)
    // appendModelCheckRunResult / appendCompositeResultLine 共用守卫；status='completed'
    // 为守卫另一半条件；历史/缺失 scoreBasis 不进入综合分支。
    expect(isCompositeScoreRunDetail(meta, qualityDecision.scoreBasis)).toBe(true)
    expect(isCompositeScoreRunDetail(meta, undefined)).toBe(false)
    // 守卫通过后按 appendCompositeResultLine 的既有兜底链（保持不动）解析并输出两行：
    const auxiliary = modelCheckAuxiliaryScore(resultSummary)
    const auxDeduction = meta.auxDeduction ?? auxiliary?.deduction ?? qualityDecision.auxDeduction
    const quizScore = meta.quizScore !== undefined ? meta.quizScore : modelCheckQuizSummary(resultSummary)?.score ?? null
    expect(compositeScoreText(94, quizScore, auxDeduction)).toBe('综合质量分 94/100（题库分 100，辅助扣分 −6）')
    expect(`辅助扣分明细：${auxiliaryDeductionDetailText(auxiliary?.items ?? [])}`)
      .toBe('辅助扣分明细：身份自报一致性 −4 分；行为探针 −2 分')
  })

  it('综合质量分展示段含题库分与辅助扣分；无分不显示数字', () => {
    expect(compositeScoreText(94, 100, 6)).toBe('综合质量分 94/100（题库分 100，辅助扣分 −6）')
    expect(compositeScoreText(80, 100, 20)).toBe('综合质量分 80/100（题库分 100，辅助扣分 −20）')
    expect(compositeScoreText(null, null, 0)).toBe('综合质量分 未计分（题库分 未计分，辅助扣分 −0）')
    expect(compositeScoreText(88, undefined, undefined)).toBe('综合质量分 88/100（题库分 未计分，辅助扣分 −0）')
  })

  it('逐项扣分明细只列 deducted>0 的计分项并带族名标签', () => {
    expect(auxiliaryDeductionDetailText([
      { kind: 'protocol_stream', status: 'failed', weight: 4, deducted: 4 },
      { kind: 'identity_selfreport', status: 'passed', weight: 4, deducted: 0 },
      { kind: 'behavior_probe', status: 'warning', weight: 4, deducted: 2 }
    ])).toBe('协议流式 −4 分；行为探针 −2 分')
    expect(auxiliaryDeductionDetailText([{ kind: 'identity_anchor', status: 'passed', weight: 4, deducted: 0 }])).toBe('')
  })
})

// —— 定时计划两档间隔与连续不达标处罚（两档间隔契约）——
describe('定时计划两档间隔与连续不达标处罚展示', () => {
  it('检查频率两档不等时显示活跃/空闲两档，相等时只显示一档', () => {
    expect(scheduleIntervalText({ activeIntervalMinutes: 10, idleIntervalMinutes: 60 }))
      .toBe('活跃每 10 分钟 / 空闲每 60 分钟')
    expect(scheduleIntervalText({ activeIntervalMinutes: 30, idleIntervalMinutes: 30 }))
      .toBe('每 30 分钟')
  })

  it('两档间隔范围校验：整数 5..10080 之外返回提示文案', () => {
    expect(scheduleIntervalRangeViolation(10)).toBeUndefined()
    expect(scheduleIntervalRangeViolation(5)).toBeUndefined()
    expect(scheduleIntervalRangeViolation(10080)).toBeUndefined()
    expect(scheduleIntervalRangeViolation(4)).toBe('请输入 5 到 10080 的整数')
    expect(scheduleIntervalRangeViolation(10081)).toBe('请输入 5 到 10080 的整数')
    expect(scheduleIntervalRangeViolation(10.5)).toBe('请输入 5 到 10080 的整数')
  })

  it('联合校验：空闲间隔小于活跃间隔时提示，相等或更大通过', () => {
    expect(scheduleIntervalViolation(10, 5)).toBe('空闲间隔不能小于活跃间隔')
    expect(scheduleIntervalViolation(10, 10)).toBeUndefined()
    expect(scheduleIntervalViolation(10, 60)).toBeUndefined()
  })

  it('连续不达标处罚次数范围校验：整数 1..5 之外返回提示文案', () => {
    expect(schedulePenaltyFailureRangeViolation(1)).toBeUndefined()
    expect(schedulePenaltyFailureRangeViolation(5)).toBeUndefined()
    expect(schedulePenaltyFailureRangeViolation(0)).toBe('请输入 1 到 5 的整数')
    expect(schedulePenaltyFailureRangeViolation(6)).toBe('请输入 1 到 5 的整数')
    expect(schedulePenaltyFailureRangeViolation(2.5)).toBe('请输入 1 到 5 的整数')
  })

  it('输入框清空（null / undefined）时两档间隔与处罚次数都按越界提示，不放行', () => {
    expect(scheduleIntervalRangeViolation(null as unknown as number)).toBe('请输入 5 到 10080 的整数')
    expect(scheduleIntervalRangeViolation(undefined as unknown as number)).toBe('请输入 5 到 10080 的整数')
    expect(schedulePenaltyFailureRangeViolation(null as unknown as number)).toBe('请输入 1 到 5 的整数')
    expect(schedulePenaltyFailureRangeViolation(undefined as unknown as number)).toBe('请输入 1 到 5 的整数')
  })

  it('不达标处理摘要：次数为 1 保持「低于 X 分」，大于 1 显示「连续 N 次低于 X 分」', () => {
    expect(schedulePenaltySummaryText({ penaltyThreshold: 70, penaltyFailureThreshold: 1 })).toBe('低于 70 分')
    expect(schedulePenaltySummaryText({ penaltyThreshold: 70, penaltyFailureThreshold: 2 })).toBe('连续 2 次低于 70 分')
  })

  it('待确认不达标：consecutiveFailures>0 显示 n/N，否则不显示', () => {
    expect(schedulePendingFailuresText({ consecutiveFailures: 1, penaltyFailureThreshold: 2 })).toBe('不达标待确认 1/2')
    expect(schedulePendingFailuresText({ consecutiveFailures: 0, penaltyFailureThreshold: 2 })).toBeUndefined()
  })

  it('待确认计数不会停在 n=N：凑够次数后计数归零，函数对 n=N 只负责按输入格式化', () => {
    expect(schedulePendingFailuresText({ consecutiveFailures: 2, penaltyFailureThreshold: 2 })).toBe('不达标待确认 2/2')
    expect(schedulePendingFailuresText({ consecutiveFailures: 4, penaltyFailureThreshold: 5 })).toBe('不达标待确认 4/5')
  })
})
