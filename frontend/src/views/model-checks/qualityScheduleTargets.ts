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
  return [...new Set(models)].filter((model) => supported.has(model)).map((model) => ({
    model,
    existing: account.schedules?.find((item) => item.accountId === account.value
      && item.protocol === protocol && item.model === model)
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
