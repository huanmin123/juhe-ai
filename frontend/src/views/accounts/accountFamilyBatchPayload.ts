import type { AccountFamilyBatchUpdatePayload } from '@/types/domain'

/** 父行批量编辑比对所需的族级字段基线。 */
export interface AccountFamilyBatchFamilyFields {
  familyTier: number
  superPriorityEnabled: boolean
  fallbackEnabled: boolean
  lockEnabled: boolean
}

export type AccountFamilyBatchFamilyFieldUpdates = Pick<
  AccountFamilyBatchUpdatePayload['updates'],
  'familyTier' | 'superPriorityEnabled' | 'fallbackEnabled' | 'lockEnabled'
>

/**
 * 父子批量编辑的族级字段差异（复审 B1）：弹窗只用选中第一个父账户回填基线，
 * 直接提交全部族级字段会把第一个父账户的档位/特权/锁死静默覆盖到其他父账户。
 * 与共享配置同一口径，只提交相对基线实际变化的字段；未变化字段保留各族现值。
 */
export function accountFamilyBatchFamilyFieldUpdates(
  before: AccountFamilyBatchFamilyFields,
  after: AccountFamilyBatchFamilyFields
): AccountFamilyBatchFamilyFieldUpdates {
  const updates: AccountFamilyBatchFamilyFieldUpdates = {}
  if (after.familyTier !== before.familyTier) updates.familyTier = after.familyTier
  if (after.superPriorityEnabled !== before.superPriorityEnabled) {
    updates.superPriorityEnabled = after.superPriorityEnabled
  }
  if (after.fallbackEnabled !== before.fallbackEnabled) updates.fallbackEnabled = after.fallbackEnabled
  if (after.lockEnabled !== before.lockEnabled) updates.lockEnabled = after.lockEnabled
  return updates
}
