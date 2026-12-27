import { describe, expect, it, vi } from 'vitest'
import type { ModelQualitySchedule, ModelQualityScheduleMutationInput } from '@/types/domain'
import {
  createScheduleTargets,
  loadAccountSchedules,
  reconcileSchedulePage,
  schedulePageAfterDelete,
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
  it('先发出的列表迟到时保留已保存行，其他目标仍可更新执行状态', async () => {
    const row = plan('A')
    const other = plan('B')
    const running = { ...other, executionState: 'running' as const }
    const saved = { ...row, revision: row.revision + 1, enabled: true }
    const current = [row, other]
    const pending = Promise.resolve([row, running]).then((rows) => reconcileSchedulePage(current, rows))
    current.splice(0, 1, saved)
    expect(await pending).toEqual([saved, running])

    const newer = { ...saved, revision: saved.revision + 1 }
    const ownerChanged = { ...row, systemAccountId: 'owner-2' }
    expect(reconcileSchedulePage(current, [newer])).toEqual([newer])
    expect(reconcileSchedulePage(current, [ownerChanged])).toEqual([ownerChanged])
  })

  it('删除后补齐跨页计划，末页删空时回退，已刷新的列表不重复减总数', () => {
    const rows = Array.from({ length: 11 }, (_, i) => plan(String(i + 1)))
    const first = rows.slice(0, 10)
    expect(schedulePageAfterDelete(first, rows[0].id, 11, 1, 10)).toEqual({
      items: first.slice(1), total: 10, page: 1, reload: true
    })
    expect(schedulePageAfterDelete([rows[10]], rows[10].id, 11, 2, 10)).toEqual({
      items: [], total: 10, page: 1, reload: true
    })
    expect(schedulePageAfterDelete(first, rows[10].id, 10, 1, 10)).toEqual({
      items: first, total: 10, page: 1, reload: true
    })
    expect(schedulePageAfterDelete([rows[0]], rows[0].id, 1, 1, 10)).toEqual({
      items: [], total: 0, page: 1, reload: false
    })
  })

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

  it('协议变更导致计划重合时优先进入原账户计划，不依赖列表排序或改写列表', () => {
    const model = plan('A')
    const original = { ...plan('A', 'account'), id: 'account-plan' }
    for (const legacy of [original, { ...original, scope: undefined }]) {
      for (const schedules of [[model, legacy], [legacy, model]]) {
        const before = [...schedules]
        const targets = scheduleTargets(account(schedules), 'responses', ['A'])
        expect(targets[0].existing).toBe(legacy)
        expect(scheduleCreationInputs(input, targets)).toEqual([])
        expect(schedules).toEqual(before)
      }
    }
    for (const other of [
      { ...original, protocol: 'messages' }, { ...original, accountId: 'account-2' }, { ...original, model: 'B' }
    ]) {
      expect(scheduleTargets(account([other, model]), 'responses', ['A'])[0].existing).toBe(model)
    }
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
