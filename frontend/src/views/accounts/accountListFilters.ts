import { mergeSelectedSelectOptions, type SelectOption } from '@/shared/selectLabelCache'
import type { AccountEffectiveAvailabilityStatus, AccountListItem, AccountStatus, AccountTagSummary } from '@/types/domain'
import { matchesSystemAccountFilter } from '@/utils/systemAccountFilter'
import type { AccountFilters, AccountStatusFilterValue, AccountTagSelection } from './accountFormTypes'
import { normalizeKeyword } from './accountBasicFormatters'
import { isAccountScheduleOutOfWindow } from './accountStatusPresentation'

export function filterAccounts(input: {
  accounts: AccountListItem[]
  filters: AccountFilters
  isManagementView: boolean
}): AccountListItem[] {
  const keyword = normalizeKeyword(input.filters.keyword)
  return input.accounts.filter((account) => {
    const normalizedName = normalizeKeyword(account.name)
    const keywordMatched = !keyword || normalizedName.includes(keyword)
    const statusMatched = input.filters.status.length === 0 || input.filters.status.some((status) => accountMatchesStatusFilter(account, status))
    const groupMatched = !input.filters.groupId || account.boundGroupId === input.filters.groupId
    const tagMatched = input.filters.tagIds.length === 0 || (account.tags ?? []).some((tag) => input.filters.tagIds.includes(tag.id))
    const systemAccountMatched = matchesSystemAccountFilter(account, input.filters.systemAccountId, input.isManagementView)
    return keywordMatched && statusMatched && groupMatched && tagMatched && systemAccountMatched
  })
}

function accountMatchesStatusFilter(account: AccountListItem, status: AccountFilters['status'][number]): boolean {
  return accountFilterStatuses(account).has(status)
}

function accountFilterStatuses(account: AccountListItem): Set<AccountStatusFilterValue> {
  const availabilityStatus = account.effectiveAvailability?.status
  const derivedStatus = availabilityStatus ? statusFilterForEffectiveAvailability(availabilityStatus) : undefined
  if (derivedStatus) {
    return new Set([derivedStatus])
  }
  // 时间计划闸门：status='active' 且 gate=0 的时段外是「可调度」的子集（蓝色徽章区分子状态），
  // 筛选归入 active（时间计划闸门设计 §5.4，2026-11-07 裁决）。
  if (isAccountScheduleOutOfWindow(account)) {
    return new Set(['active'])
  }
  if (account.status === 'active' && account.effectiveAvailability?.available === false) {
    return new Set()
  }
  return new Set([account.status])
}

function statusFilterForEffectiveAvailability(status: AccountEffectiveAvailabilityStatus): AccountStatusFilterValue | undefined {
  if (status === 'available' || status === 'runtime_degraded') return 'active'
  // 时间计划闸门（时间计划闸门设计 §5.4，2026-11-07 裁决）：时段外是可调度的子集，归入 active。
  if (status === 'schedule_out_of_window') return 'active'
  if (status === 'source_pending_test' || status === 'instance_pending_test') return 'pending_test'
  if (status === 'source_error' || status === 'instance_error') return 'error'
  if (status === 'source_rate_limited' || status === 'instance_rate_limited') {
    return 'rate_limited'
  }
  if (
    status === 'source_temporary_unavailable'
    || status === 'source_cooldown'
    || status === 'instance_temporary_unavailable'
    || status === 'instance_cooldown'
    || status === 'runtime_local_suppressed'
    || status === 'runtime_half_open'
    || status === 'runtime_precheck_pending'
    || status === 'runtime_precheck_failed'
  ) {
    return 'temporary_unavailable'
  }
  if (
    status === 'authorization_expired'
    || status === 'authorization_paused'
    || status === 'authorization_unavailable'
    || status === 'binding_missing'
    || status === 'permission_denied'
    || status === 'source_deleted'
    || status === 'source_expired'
    || status === 'source_disabled'
    || status === 'source_unschedulable'
    || status === 'instance_expired'
    || status === 'instance_disabled'
    || status === 'instance_unschedulable'
  ) {
    return 'disabled'
  }
  return undefined
}

/** 状态筛选可选项校验：真实账户状态（时段外并入「可调度」，时间计划闸门设计 §5.4，2026-11-07 裁决）。 */
const accountStatusValues = new Set<AccountStatus>([
  'active',
  'pending_test',
  'disabled',
  'error',
  'rate_limited',
  'temporary_unavailable',
  'quality_isolated'
])

export function isAccountStatusFilterValue(value: string): value is AccountStatusFilterValue {
  return accountStatusValues.has(value as AccountStatus)
}

/**
 * 账户状态筛选即列表接口 `status` 参数（多值 OR；时间计划闸门设计 §5.4，2026-11-07 裁决）：
 * 时段外并入 `status='active'` 子集，不再经 `schedulable=out_of_window` 拆分下发。
 */
export function accountStatusFilterQuery(values: AccountStatusFilterValue[]): {
  status?: AccountStatus[]
} {
  return {
    status: values.length ? values : undefined
  }
}

export function countActiveAccountFilters(filters: AccountFilters, isManagementView: boolean, allSystemAccountsValue: string): number {
  return [
    Boolean(filters.modelPrefix.trim()),
    filters.status.length > 0,
    Boolean(filters.groupId),
    filters.tagIds.length > 0,
    isManagementView && filters.systemAccountId !== allSystemAccountsValue
  ].filter(Boolean).length
}

const accountTagSelectCacheKey = 'account-tags'

/**
 * 标签筛选下拉选项（通用组件规范 §3.5，BUG-0388）：候选按需加载，刷新恢复时
 * 已选标签只有 ID——用随页状态持久化的已选名称补齐选项，已选项始终以名称回显。
 * 只补齐仍在 tagIds 内的已选项。
 */
export function accountTagFilterSelectOptions(
  tagOptions: AccountTagSummary[],
  filters: Pick<AccountFilters, 'tagIds' | 'tagSelections'>
): SelectOption[] {
  return mergeSelectedSelectOptions(
    accountTagSelectCacheKey,
    tagOptions.map((tag) => ({ label: tag.name, value: tag.id })),
    filters.tagIds,
    filters.tagSelections
      .filter((tag) => filters.tagIds.includes(tag.id))
      .map((tag) => ({ label: tag.name, value: tag.id }))
  )
}

/** 标签筛选选择变化后重建已选项：按 tagIds 顺序，名称取已加载候选，其次取既有已选项。 */
export function resolveAccountTagSelections(
  tagIds: string[],
  tagOptions: AccountTagSummary[],
  currentSelections: AccountTagSelection[]
): AccountTagSelection[] {
  return tagIds.flatMap((id) => {
    const option = tagOptions.find((tag) => tag.id === id)
    if (option?.name?.trim()) return [{ id, name: option.name.trim() }]
    const selection = currentSelections.find((tag) => tag.id === id)
    return selection?.name?.trim() ? [{ id, name: selection.name.trim() }] : []
  })
}
