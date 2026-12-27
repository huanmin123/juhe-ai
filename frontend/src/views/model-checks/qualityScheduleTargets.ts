import { extractApiErrorMessage } from '@/shared/apiError'
import type {
  ModelQualitySchedule,
  ModelQualityScheduleListResult,
  ModelQualityScheduleMutationInput
} from '@/types/domain'

export interface ScheduleAccountOption {
  label: string
  value: string
  modelCheckModels: string[]
  modelCheckProtocols?: string[]
  schedules?: ModelQualitySchedule[]
}

export interface ScheduleCreationOutcome {
  model: string
  protocol: string
  error?: string
}

// 翻页或立即执行触发的列表读取可能早于 PATCH。保留已提交的新版本，
// 其余行和同版本的执行状态仍用本次列表响应。
export function reconcileSchedulePage(current: ModelQualitySchedule[], incoming: ModelQualitySchedule[]) {
  return incoming.map((row) => {
    const saved = current.find((item) => item.id === row.id && item.systemAccountId === row.systemAccountId)
    return saved && saved.revision > row.revision ? saved : row
  })
}

export function schedulePageAfterDelete(
  current: ModelQualitySchedule[], id: string, total: number, page: number, pageSize: number
) {
  const items = current.filter((item) => item.id !== id)
  const removed = items.length < current.length
  const remaining = removed ? Math.max(0, total - 1) : total
  const nextPage = Math.min(page, Math.max(1, Math.ceil(remaining / pageSize)))
  // 当前页之外的删除可能改变分页位置，不能仅按本地行数推算。
  const reload = !removed || nextPage !== page || total > page * pageSize
  return { items, page: nextPage, total: remaining, reload }
}

// 账户可有多页计划。已有目标包含暂停项和原账户级计划，不受当前列表页限制。
export async function loadAccountSchedules(
  fetchPage: (page: number) => Promise<ModelQualityScheduleListResult>,
  signal: AbortSignal
): Promise<ModelQualitySchedule[]> {
  const result: ModelQualitySchedule[] = []
  for (let page = 1; !signal.aborted; page++) {
    const response = await fetchPage(page)
    result.push(...response.items)
    if (!response.hasMore) break
  }
  return result
}

export function scheduleTargets(account: ScheduleAccountOption | undefined, protocol: string, models: string[]) {
  if (!account?.modelCheckProtocols?.includes(protocol)) return []
  const supported = new Set(account.modelCheckModels)
  const existing = new Map<string, ModelQualitySchedule>()
  for (const item of account.schedules ?? []) {
    if (item.accountId !== account.value || item.protocol !== protocol) continue
    // 旧账户计划可随协议变更与模型计划重合，按 D-150 优先打开原计划。
    if (item.scope !== 'model' || !existing.has(item.model)) existing.set(item.model, item)
  }
  return [...new Set(models)].filter((model) => supported.has(model)).map((model) => ({
    model, existing: existing.get(model)
  }))
}

export function scheduleCreationInputs(
  input: ModelQualityScheduleMutationInput,
  targets: ReturnType<typeof scheduleTargets>
): ModelQualityScheduleMutationInput[] {
  if (!input.protocol) return []
  return targets.filter((item) => !item.existing).map(({ model }) => ({
    ...input, model, scope: 'model', penaltyAction: 'quality_isolate'
  }))
}

// 逐个提交，局部失败不回滚已建计划。切换身份、所有者或离开页面后停止后续写入。
export async function createScheduleTargets(
  inputs: ModelQualityScheduleMutationInput[],
  create: (input: ModelQualityScheduleMutationInput) => Promise<ModelQualitySchedule>,
  current: () => boolean
): Promise<ScheduleCreationOutcome[]> {
  const outcomes: ScheduleCreationOutcome[] = []
  for (const input of inputs) {
    if (!current()) break
    const target = { model: input.model, protocol: input.protocol ?? '' }
    try {
      await create(input)
      outcomes.push(target)
    } catch (error) {
      outcomes.push({ ...target, error: extractApiErrorMessage(error, '创建计划失败') })
    }
  }
  return outcomes
}
