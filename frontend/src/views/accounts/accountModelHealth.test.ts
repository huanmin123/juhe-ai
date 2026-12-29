import { describe, expect, it } from 'vitest'
import { formatDateTime } from '@/shared/formatters'
import { healthTime, healthVerificationResult, modelHealthSummaryFromResponse, pathRecoveryHint, verificationResultMessage, visibleHealthModels, type ModelHealthSummary } from './accountModelHealth'

const models: ModelHealthSummary['models'] = [
  { model: 'new', status: 'unverified', paths: [] },
  { model: 'old', status: 'normal', paths: [], lastUsedAt: '2026-12-27T08:00:00Z' },
  { model: 'demo-A', status: 'partial', paths: [] },
  { model: 'recent', status: 'normal', paths: [], lastUsedAt: '2026-12-27T09:00:00Z' },
  { model: 'demo-B', status: 'isolated', paths: [] },
  { model: 'custom', status: 'abnormal', paths: [] }
]

describe('模型健康明细预览', () => {
	it('健康验证复用人工测试的安全诊断字段，但不带响应正文', () => {
		const result = healthVerificationResult({
			result: {
				accountId: 'a-1',
				accountName: '账户',
				providerCode: 'openai',
				success: true,
				message: '上游消息',
				traceId: 'trace-health',
				statusCode: 200,
				model: 'gpt-5.1',
				testEndpointMode: 'chat_sse',
				durationMs: 780,
				firstTokenMs: 640,
				responseText: 'raw response must be ignored'
			}
		}, {
			accountId: 'a-1',
			accountName: '账户',
			providerCode: 'openai',
			success: true,
			message: '验证通过',
			model: 'gpt-5.1',
			testEndpointMode: 'chat_sse'
		})
		expect(result).toMatchObject({
			message: '验证通过',
			traceId: 'trace-health',
			statusCode: 200,
			durationMs: 780,
			firstTokenMs: 640
		})
		expect(result.responseText).toBeUndefined()
	})

  it('任务上游成功但结果过期、取消或未知时，提示健康未更新', () => {
    const task = {
      status: 'success',
      message: 'OpenAI Chat Completions 测试通过',
      health: { model: 'demo', protocol: 'chat_completions', mode: 'chat_json', outcome: 'unknown', healthStatus: 'unchanged' }
    } as const
    expect(verificationResultMessage({ ...task, healthWriteback: 'skipped_stale' })).toContain('已过期，健康状态未更新')
    expect(verificationResultMessage({ ...task, healthWriteback: 'skipped_canceled' })).toContain('已取消，健康状态未更新')
    expect(verificationResultMessage(task)).not.toContain('测试通过')
    expect(verificationResultMessage({ ...task, status: 'failed', message: '上游超时' })).toContain('上游超时，健康状态未更新')
    expect(verificationResultMessage({
      ...task, healthWriteback: 'applied', health: { ...task.health, outcome: 'success', healthStatus: 'normal' }
    })).toBe(task.message)
  })

  it('异常排在正常和未验证之前，同类按使用时间排序，不改变摘要顺序', () => {
    expect(visibleHealthModels(models, '', 'all').map(row => row.model))
      .toEqual(['demo-A', 'demo-B', 'custom', 'recent', 'old', 'new'])
    expect(models[0].model).toBe('new')
  })

  it('三种异常均计入异常筛选，名称搜索忽略大小写并叠加筛选', () => {
    expect(visibleHealthModels(models, '', 'abnormal')).toHaveLength(3)
    expect(visibleHealthModels(models, ' DEMO- ', 'abnormal')).toHaveLength(2)
    expect(visibleHealthModels(models, 'demo', 'normal')).toEqual([])
    expect(visibleHealthModels(models, 'new', 'unverified')).toEqual([models[0]])
  })

  it('无记录不填时间，区分最近成功与恢复资格', () => {
    const now = Date.parse('2026-12-27T09:00:00Z')
    expect(healthTime(undefined, now)).toBe('—')
    expect(healthTime('2026-12-27T08:50:00Z', now)).toBe('10 分钟前')
    expect(healthTime('2026-12-27T09:08:00Z', now, true)).toBe('约 8 分钟后具备重试资格')
    expect(healthTime('2026-12-27T09:00:00Z', now, true)).toBe('已具备重试资格')
  })

  it('真实使用与路径观察分开显示，同名映射不重复展示，不从成功时间填补缺失事实', () => {
    const lastUsedAt = '2026-12-27T07:00:00Z'
    const lastCheckedAt = '2026-12-27T08:00:00Z'
    const retryEligibleAt = '2026-12-27T09:00:00Z'
    const summary = modelHealthSummaryFromResponse({
      accountId: 'a-1',
      configRevision: 3,
      exactOnly: true,
      summary: { total: 2, normal: 1, abnormal: 1, unverified: 0 },
      items: [{
        model: 'gpt-4o',
        status: 'isolated',
        lastUsedAt,
        paths: [{
          protocol: 'chat_completions', mode: 'chat_json', upstreamModel: 'vendor/model-a',
          status: 'isolated', reason: '上游超时', lastCheckedAt, recoveryStatus: 'waiting', retryEligibleAt
        }]
      }, {
        model: 'model-b',
        status: 'normal',
        lastSuccessAt: lastCheckedAt,
        paths: [{ protocol: 'chat_completions', mode: 'chat_sse', status: 'normal', upstreamModel: 'model-b' }]
      }],
      page: 1,
      pageSize: 200,
      hasMore: false
    })
    expect(summary.normal).toBe(1)
    expect(summary.abnormal).toBe(1)
    expect(summary.models[0].lastUsedAt).toBe(lastUsedAt)
    expect(summary.models[0].paths[0]).toMatchObject({
      mode: 'chat_json', status: 'isolated', reason: '上游超时', upstreamModel: 'vendor/model-a', lastCheckedAt
    })
    expect(pathRecoveryHint(summary.models[0].paths[0])).toBe('等待复测，最早可复测时间 ' + formatDateTime(retryEligibleAt))
    expect(summary.models[1].lastUsedAt).toBeUndefined()
    expect(summary.models[1].paths[0].upstreamModel).toBeUndefined()
    expect(summary.models[1].paths[0].lastCheckedAt).toBeUndefined()
  })

  it('仅隔离路径按明确的恢复状态提示，不由冷却时间推断待复测', () => {
    const path = { protocol: 'chat_completions', mode: 'chat_json', status: 'isolated' } as const
    expect(pathRecoveryHint({ ...path, recoveryStatus: 'waiting' })).toBe('等待复测')
    const cooled = { ...path, retryEligibleAt: '2026-12-27T09:00:00Z' }
    expect(pathRecoveryHint(cooled)).toBe('')
    expect(pathRecoveryHint({ ...cooled, recoveryStatus: 'verifying' })).toBe('正在验证')
    expect(pathRecoveryHint({ ...cooled, recoveryStatus: 'dormant' })).toBe('常规复测已停止')
    expect(pathRecoveryHint({ ...cooled, recoveryStatus: 'disabled' })).toBe('自动恢复已关闭')
    expect(pathRecoveryHint({ ...cooled, status: 'normal', recoveryStatus: 'waiting' })).toBe('')
    expect(pathRecoveryHint({ ...cooled, status: 'unverified', recoveryStatus: 'waiting' })).toBe('')
  })
})
