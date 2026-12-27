import { describe, expect, it, vi } from 'vitest'
import type { ModelQualitySchedule, ModelQualityScheduleMutationInput } from '@/types/domain'
import {
  createScheduleTargets,
  loadAccountSchedules,
  scheduleCreationInputs,
  scheduleTargets,
  type ScheduleAccountOption
} from './qualityScheduleTargets'

const input: ModelQualityScheduleMutationInput = {
  accountId: 'account-1', model: '', protocol: 'responses', activeIntervalMinutes: 10, idleIntervalMinutes: 60,
  penaltyFailureThreshold: 2, penaltyThreshold: 70, penaltyAction: 'disable', recoveryIntervalMinutes: 10
}

function plan(model: string, scope: 'account' | 'model' = 'model'): ModelQualitySchedule {
  return {
    ...input, model, scope, id: `plan-${model}`, revision: 3, enabled: false, systemAccountId: 'owner-1',
    consecutiveFailures: 0, nextRunAt: '', executionState: 'paused', createdAt: '', updatedAt: ''
  }
}

function account(schedules: ModelQualitySchedule[] = []): ScheduleAccountOption {
  return {
    label: '账户 1', value: input.accountId, modelCheckModels: ['A', 'B', 'C'],
    modelCheckProtocols: ['responses', 'messages'], schedules
  }
}

describe('质量计划精确目标', () => {
  it('跨页找到暂停的账户级、模型级计划，混选只为未覆盖项分别建计划', async () => {
    const existing = [plan('A', 'account'), plan('B')]
    const schedules = await loadAccountSchedules(async (page) => ({
      page, pageSize: 1, total: existing.length, hasMore: page < existing.length, items: [existing[page - 1]]
    }), new AbortController().signal)
    const targets = scheduleTargets(account(schedules), 'responses', ['A', 'B', 'C', 'A'])
    expect(targets.map((item) => item.existing?.id)).toEqual(['plan-A', 'plan-B', undefined])
    expect(scheduleCreationInputs(input, targets)).toEqual([
      { ...input, model: 'C', scope: 'model', penaltyAction: 'quality_isolate' }
    ])
  })

  it('模型相同也区分协议和账户，拒绝目录外候选与未声明协议', () => {
    const options = account([plan('A'), { ...plan('B'), accountId: 'account-2' }])
    expect(scheduleTargets(options, 'messages', ['A'])).toEqual([{ model: 'A', existing: undefined }])
    expect(scheduleTargets(options, 'responses', ['B', 'unknown'])).toEqual([{ model: 'B', existing: undefined }])
    expect(scheduleTargets(options, 'generate_content', ['A'])).toEqual([])
    expect(scheduleCreationInputs({ ...input, protocol: undefined }, scheduleTargets(options, 'messages', ['A']))).toEqual([])
  })

  it('按用户选择顺序提交，保留逐项失败并继续创建其余目标，不重试成功项', async () => {
    const inputs = scheduleCreationInputs(input, scheduleTargets(account(), 'responses', ['A', 'B', 'C']))
    const create = vi.fn(async ({ model }: ModelQualityScheduleMutationInput) => {
      if (model === 'B') throw new Error('目标已有计划，请编辑原计划')
      return plan(model)
    })
    const outcomes = await createScheduleTargets(inputs, create, () => true)
    expect(create.mock.calls.map(([item]) => item.model)).toEqual(['A', 'B', 'C'])
    expect(outcomes).toEqual([
      { model: 'A', protocol: 'responses' },
      { model: 'B', protocol: 'responses', error: '目标已有计划，请编辑原计划' },
      { model: 'C', protocol: 'responses' }
    ])
  })

  it('离开当前上下文后中止后续分页和写入', async () => {
    const controller = new AbortController()
    const fetchPage = vi.fn(async () => {
      controller.abort()
      return { page: 1, pageSize: 1, total: 2, hasMore: true, items: [plan('A')] }
    })
    await loadAccountSchedules(fetchPage, controller.signal)
    expect(fetchPage).toHaveBeenCalledOnce()
    let current = true
    const inputs = scheduleCreationInputs(input, scheduleTargets(account(), 'responses', ['A', 'B']))
    const create = vi.fn(async () => {
      current = false
      return plan('A')
    })
    await createScheduleTargets(inputs, create, () => current)
    expect(create).toHaveBeenCalledOnce()
  })
})
