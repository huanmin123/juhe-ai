import type { AccountListItem, ResourcePermissions } from '@/types/domain'
import { serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountMenuItem } from './accountActionTypes'
import {
  isGatewayTestableAccountProfile
} from './accountProviderCapabilities'
import {
  formatDateTime,
  hasAccountRuntimeRecoveryState,
  isAccountPackageExpiredStatus,
  isAuthorizationBindingUnavailable,
  isAuthorizationExpired,
  isAuthorizationPaused,
  isAuthorizedAccount,
  isPendingHealthCheckFailed,
  isTemporaryAccountStatus
} from './accountFormatters'

export type AccountGroupIdResolver = (accountId: string) => string | undefined
export type AuthorizedAccountSourceTone = 'normal' | 'warning' | 'danger'

/** 父子账户一期：父容器聚合行不是调度实体，也不参与批量/克隆/测试等账户级动作。 */
export function isFamilyAccount(account: AccountListItem): boolean {
  return account.rowType === 'family'
}

export function authorizedAccountOwnerBadgeText(account: AccountListItem): string {
  return `${account.ownerSystemAccountName || '其他用户'}授权`
}

export function authorizedAccountTooltip(account: AccountListItem): string {
  const ownerName = account.ownerSystemAccountName || '其他用户'
  const expiresText = account.authorizationExpiresAt ? formatDateTime(account.authorizationExpiresAt) : '长期有效'
  const lines = [
    `授权自 ${ownerName}。`,
    `授权来源：${authorizedAccountSourceText(account)}`,
    `授权到期：${expiresText}`
  ]
  return lines.join('\n')
}

export function authorizedAccountSourceTone(account: AccountListItem): AuthorizedAccountSourceTone {
  if (hasAuthorizedAccountSourceBlocker(account)) return 'danger'
  if (isAuthorizationExpiringSoon(account)) return 'warning'
  return 'normal'
}

export function authorizedAccountSourceToneClass(account: AccountListItem): string {
  return `source-${authorizedAccountSourceTone(account)}`
}

function authorizedAccountSourceText(account: AccountListItem): string {
  return account.ownerSystemAccountName
    ? `${account.ownerSystemAccountName} 的账户授权`
    : '账户授权'
}

function hasAuthorizedAccountSourceBlocker(account: AccountListItem): boolean {
  if (account.effectiveAvailability?.available === false) return true
  return Boolean(
    account.permissions?.canUse === false
    || !account.boundGroupId
    || isAuthorizationExpired(account)
    || isAuthorizationPaused(account)
    || isAuthorizationBindingUnavailable(account)
    || account.status === 'pending_test'
    || account.status === 'disabled'
    || account.status === 'error'
    || isTemporaryAccountStatus(account)
    || !account.schedulable
  )
}

function isAuthorizationExpiringSoon(account: AccountListItem): boolean {
  if (!account.authorizationExpiresAt) return false
  const timestamp = serverDateTimeTimestamp(account.authorizationExpiresAt)
  if (timestamp === undefined) return false
  const remainingMs = timestamp - Date.now()
  return remainingMs > 0 && remainingMs <= 3 * 24 * 60 * 60 * 1000
}

export function hasAccountEditPermission(account: AccountListItem): boolean {
  return account.permissions?.canEdit !== false
}

export function canEditAccount(account: AccountListItem): boolean {
  if (isAuthorizedAccount(account)) return account.permissions?.canUse !== false
  return hasAccountEditPermission(account)
}

export function canDeleteAccount(account: AccountListItem): boolean {
  if (isAuthorizedAccount(account)) return false
  return account.permissions?.canDelete !== false
}

export function canBatchDeleteAccount(account: AccountListItem): boolean {
  return canDeleteAccount(account)
}

export function canCloneAccount(account: AccountListItem): boolean {
  // 父容器没有账户行，子账户按 2026-12-12 用户裁决不提供克隆；独立账户行为不变。
  if (isFamilyAccount(account) || account.familyId) return false
  return !isAuthorizedAccount(account)
    && canEditAccount(account)
    && account.permissions?.canViewCredentials !== false
}

export function canUseAccountActions(account: AccountListItem): boolean {
  return account.status !== 'error' && canEditAccount(account) && account.permissions?.canViewCredentials !== false
}

export function canBatchManageAccount(account: AccountListItem): boolean {
  if (account.status === 'pending_test') return false
  if (isAuthorizedAccount(account)) {
    return Boolean(account.boundGroupId)
      && account.permissions?.canUse !== false
      && !isAuthorizationExpired(account)
      && !isAuthorizationBindingUnavailable(account)
      && !isAccountPackageExpiredStatus(account)
      && account.status !== 'error'
  }
  return canEditAccount(account) && account.status !== 'error'
}

export function canToggleAccountStatus(account: AccountListItem): boolean {
  if (isAuthorizedAccount(account)) return canBatchManageAccount(account)
  return canEditAccount(account) && account.permissions?.canViewCredentials !== false
}

export function canBatchEditAccount(account: AccountListItem): boolean {
  // 父行参与批量编辑走族级批量端点（设计 §13.5）：只要求可编辑，不要求凭据可见。
  if (isFamilyAccount(account)) return account.permissions?.canEdit !== false
  return !isAuthorizedAccount(account)
    && hasAccountEditPermission(account)
    && account.permissions?.canViewCredentials !== false
}

export function canSelectAccountForBatch(account: AccountListItem): boolean {
  if (account.familyId) return false
  if (isFamilyAccount(account)) {
    return canBatchEditAccount(account)
      || canBatchManageAccount(account)
      || canBatchDeleteAccount(account)
  }
  return canBatchEditAccount(account)
    || canBatchManageAccount(account)
    || canBatchRestoreAccount(account)
    || canBatchDeleteAccount(account)
    || canTestAccount(account)
}

export function canBatchRestoreAccount(account: AccountListItem): boolean {
  if (isFamilyAccount(account)) return false
  if (isAccountPackageExpiredStatus(account)) return false
  if (account.status === 'pending_test') return false
  if (isAuthorizedAccount(account)) {
    if (!account.boundGroupId || account.permissions?.canUse === false) return false
    if (account.status === 'disabled') return false
    if (isAuthorizationExpired(account) || isAuthorizationPaused(account) || isAuthorizationBindingUnavailable(account)) return false
    return hasAccountRuntimeRecoveryState(account) || hasAuthorizedInstanceFailureState(account)
  }
  if (account.status === 'disabled') return false
  if (account.status === 'error') return canRestoreException(account)
  if (!canUseAccountActions(account)) return false
  return hasAccountRuntimeRecoveryState(account) || isTemporaryAccountStatus(account) || hasPersistentFailureState(account)
}

export function canRestoreException(account: AccountListItem): boolean {
  return account.status === 'error' && hasAccountEditPermission(account)
}

function hasPersistentFailureState(account: AccountListItem): boolean {
  return Boolean(
    account.cooldownUntil
    || account.lastErrorCode
    || account.lastErrorMessage
    || account.cooldownRetestFailureCount
    || account.cooldownRetestObservationStartedAt
    || account.cooldownRetestLastAt
    || account.cooldownRetestLastStatusCode
    || account.streamFailureCount
    || account.streamFailureWindowStartedAt
  )
}

export function authorizedAccountUnavailableText(account: AccountListItem): string | undefined {
  if (!isAuthorizedAccount(account)) return undefined
  if (account.effectiveAvailability?.available === false) {
    return account.effectiveAvailability.reason ?? account.effectiveAvailability.label
  }
  if (account.permissions?.canUse === false) return '当前授权账户无可用权限'
  if (!account.boundGroupId) return '授权账户需要先绑定到你的分组'
  if (isAuthorizationExpired(account)) return '授权已到期，当前账户不能调用'
  if (isAuthorizationPaused(account)) return '授权已停用，当前账户不能调用'
  if (isAuthorizationBindingUnavailable(account)) return '当前分组绑定的授权已失效，请重新绑定分组或联系授权人'
  if (account.status === 'disabled') return '账户已停用，当前不可用'
  if (account.status === 'pending_test') return '账户正在等待后台健康检查，检查通过前不会参与调度；人工测试不改变账户状态'
  if (account.status === 'error') return '授权账户状态异常，当前不可用'
  if (isTemporaryAccountStatus(account) || isFutureTime(account.cooldownUntil)) return '授权账户实例暂时不可调用，恢复前不会参与调度'
  if (!account.schedulable) return '授权账户实例暂时不可调用，恢复前不会参与调度'
  return undefined
}

function isFutureTime(value?: string): boolean {
  if (!value) return false
  const time = serverDateTimeTimestamp(value)
  return time !== undefined && time > Date.now()
}

export function canUseAuthorizedAccount(account: AccountListItem): boolean {
  return isAuthorizedAccount(account) && !authorizedAccountUnavailableText(account)
}

export function canUseBoundAuthorizedAccount(account: AccountListItem): boolean {
  return canUseAuthorizedAccount(account) && Boolean(account.boundGroupId)
}

export function canTestAccount(account: AccountListItem): boolean {
  if (isFamilyAccount(account)) return false
  if (!isGatewayTestableAccountProfile(account)) return false
  if (isAuthorizedAccount(account)) {
    if (!account.boundGroupId || account.permissions?.canUse === false) return false
    if (account.effectiveAvailability?.available === false) {
      if (account.effectiveAvailability.blockerScope === 'runtime') return true
      if (account.effectiveAvailability.blockerScope !== 'authorized_instance') return false
      if (account.effectiveAvailability.status === 'instance_disabled') return true
      if (account.effectiveAvailability.status === 'instance_pending_test') return true
      const instanceFailureState = hasAuthorizedInstanceFailureState(account)
      return instanceFailureState && (
        account.effectiveAvailability.status === 'instance_error'
        || account.effectiveAvailability.status === 'instance_rate_limited'
        || account.effectiveAvailability.status === 'instance_temporary_unavailable'
        || account.effectiveAvailability.status === 'instance_cooldown'
      )
    }
    const instanceFailureState = hasAuthorizedInstanceFailureState(account)
    if (isTemporaryAccountStatus(account) && !instanceFailureState) return false
    return account.schedulable || account.status === 'disabled' || instanceFailureState
  }
  return account.permissions?.canUse !== false
}

export function hasAuthorizedInstanceFailureState(account: AccountListItem): boolean {
  return Boolean(
    (account.status !== 'active' && account.status !== 'disabled')
    || account.cooldownUntil
    || account.lastErrorMessage
  )
}

export function canManageGroupAccounts(group: { accessType?: string; permissions?: Pick<ResourcePermissions, 'canManageAccounts'> }): boolean {
  return group.permissions?.canManageAccounts !== false && group.accessType !== 'authorized'
}

export function canUseAsTrafficMigrationTarget(source: AccountListItem, target: AccountListItem, groupIdForAccount: AccountGroupIdResolver): boolean {
  if (target.id === source.id) return false
  // 父容器不是可承接会话的调度实体，普通账户迁移目标候选必须排除父行。
  if (isFamilyAccount(target)) return false
  if (target.providerProtocolProfileId !== source.providerProtocolProfileId) return false
  if (groupIdForAccount(target.id) !== groupIdForAccount(source.id)) return false
  if (isAuthorizedAccount(source)) {
    if (isAuthorizedAccount(target)) return canUseBoundAuthorizedAccount(target) && !hasAccountRuntimeRecoveryState(target)
    return target.permissions?.canUse !== false && target.status === 'active' && target.schedulable && !isTemporaryAccountStatus(target) && !hasAccountRuntimeRecoveryState(target)
  }
  if (isAuthorizedAccount(target)) return false
  if (!canEditAccount(target)) return false
  if (target.ownerSystemAccountId !== source.ownerSystemAccountId) return false
  return target.status === 'active' && target.schedulable && !isTemporaryAccountStatus(target) && !hasAccountRuntimeRecoveryState(target)
}

// 「全部迁入」的目标门：账户本身必须处于可调度状态且已加入启用分组；
// 来源账户由服务端按同分组解析（分组不绑定供应商），前端不枚举、不选择。
export function canReceiveTrafficInbound(account: AccountListItem, groupIdForAccount: AccountGroupIdResolver): boolean {
  if (!groupIdForAccount(account.id)) return false
  if (isAuthorizedAccount(account)) {
    return canUseBoundAuthorizedAccount(account) && !hasAccountRuntimeRecoveryState(account)
  }
  return canEditAccount(account)
    && account.status === 'active'
    && account.schedulable
    && !isTemporaryAccountStatus(account)
    && !hasAccountRuntimeRecoveryState(account)
}

export function accountMenuItems(account: AccountListItem): AccountMenuItem[] {
  // 父容器的操作由 accountFamilyMenuItems 单独建模，不继承账户测试/迁移/锁死等运行态动作。
  if (isFamilyAccount(account)) return []
  const items: AccountMenuItem[] = []
  if (isAuthorizedAccount(account)) {
    if (canTestAccount(account)) {
      items.push({ key: 'test', label: '测试' })
    }
    if (account.status === 'error') {
      if (canBatchRestoreAccount(account)) {
        items.push({ key: 'restore-normal', label: '异常恢复' })
      }
      pushDispatchFlagItems(items, account)
      pushExpeditedRecoveryItem(items, account)
      pushAccountMaintenanceItems(items, account)
      return items.map(normalizeAccountMenuItem)
    }
    if (account.status !== 'pending_test' && (hasAccountRuntimeRecoveryState(account) || (account.boundGroupId && hasAuthorizedInstanceFailureState(account)))) {
      items.push({ key: 'restore-normal', label: '恢复可调度' })
    }
    pushDispatchFlagItems(items, account)
    pushExpeditedRecoveryItem(items, account)
    if (canUseBoundAuthorizedAccount(account)) {
      items.push({ key: 'migrate-traffic', label: '迁移流量' })
    }
    pushAccountMaintenanceItems(items, account)
    if (canBatchManageAccount(account)) {
      const instanceDisabled = account.status === 'disabled'
      items.push({
        key: 'toggle-status',
        label: instanceDisabled ? '启用账户' : '停用账户',
        danger: !instanceDisabled,
        icon: instanceDisabled ? 'enable' : 'stop',
        tone: instanceDisabled ? 'success' : 'danger',
        confirmTitle: instanceDisabled
          ? `确认启用账户「${account.name}」？启用后只恢复你这里的授权账户实例。`
          : `确认停用账户「${account.name}」？停用后只影响你这里的授权账户实例。`,
        confirmOkText: instanceDisabled ? '启用' : '停用'
      })
    }
    return items.map(normalizeAccountMenuItem)
  }
  if (canTestAccount(account)) {
    items.push({ key: 'test', label: '测试' })
  }
  if (account.status === 'error') {
    if (canRestoreException(account)) {
      items.push({ key: 'restore-normal', label: '异常恢复' })
    }
    pushDispatchFlagItems(items, account)
    pushExpeditedRecoveryItem(items, account)
    pushAccountMaintenanceItems(items, account)
    if (canToggleAccountStatus(account)) {
      pushAccountStatusToggleItem(items, account)
    }
    return items.map(normalizeAccountMenuItem)
  }
  if (isPendingHealthCheckFailed(account) && canToggleAccountStatus(account)) {
    items.push({ key: 'recheck-health', label: '重新检查' })
  }
  if (canUseAccountActions(account)) {
    if (account.status === 'pending_test' || hasAccountRuntimeRecoveryState(account) || isTemporaryAccountStatus(account)) {
      items.push({ key: 'restore-normal', label: '恢复可调度' })
    }
    pushDispatchFlagItems(items, account)
    pushExpeditedRecoveryItem(items, account)
    if (account.status !== 'pending_test') {
      items.push({ key: 'migrate-traffic', label: '迁移流量' })
    }
    pushAccountMaintenanceItems(items, account)
    if (account.status === 'active') {
      items.push({
        key: 'manual-isolate',
        label: '人工隔离',
        icon: 'pause',
        tone: 'warning'
      })
    }
    if (canToggleAccountStatus(account)) {
      pushAccountStatusToggleItem(items, account)
    }
  }
  return items.map(normalizeAccountMenuItem)
}

// 父容器的“更多”操作（父子账户一期）：族级动作与子账户动作分开建模，
// 不把父行当成普通账户套用账户级菜单。族级特权统一带「整族」前缀点名作用维度
//（与父行状态标签、父编辑“特权”下拉一致），子账户沿用账户级名称。
export function accountFamilyMenuItems(account: AccountListItem): AccountMenuItem[] {
  if (!isFamilyAccount(account)) return []
  const memberCount = account.memberCount ?? 0
  const availableCount = account.availableCount ?? 0
  const canEnableDispatchFlag = account.status === 'active' || account.status === 'pending_test'
  const canEnableSuperPriority = canEnableDispatchFlag || account.status === 'temporary_unavailable'
  const items: AccountMenuItem[] = []
  if ((canEnableSuperPriority && !account.fallbackEnabled) || account.superPriorityEnabled) {
    items.push({
      key: account.superPriorityEnabled ? 'family-super-priority-off' : 'family-super-priority-on',
      label: account.superPriorityEnabled ? '取消整族超级优先' : '整族超级优先',
      icon: 'superPriority',
      tone: account.superPriorityEnabled ? 'default' : 'warning'
    })
  }
  if ((canEnableDispatchFlag && !account.superPriorityEnabled) || account.fallbackEnabled) {
    items.push({
      key: account.fallbackEnabled ? 'family-fallback-off' : 'family-fallback-on',
      label: account.fallbackEnabled ? '取消整族降级备用' : '整族降级备用',
      icon: 'fallback',
      tone: account.fallbackEnabled ? 'default' : 'purple'
    })
  }
  if (availableCount > 0) {
    items.push({ key: 'family-migrate-traffic', label: '迁移整族流量', icon: 'migrate', tone: 'purple' })
  }
  const locked = Boolean(account.familyLockEnabled)
  items.push({
    key: locked ? 'family-unlock' : 'family-lock',
    label: locked ? '解除整族锁死' : '锁死整族',
    icon: locked ? 'enable' : 'pause',
    tone: locked ? 'success' : 'danger',
    confirmTitle: locked
      ? `确认解除「${account.name}」的整族锁死？`
      : `确认锁死整族「${account.name}」？锁死期间请求只在族内子账户之间切换，不切出该族。`,
    confirmOkText: locked ? '解除锁死' : '锁死整族'
  })
  const allDisabled = account.status === 'disabled'
  items.push({
    key: 'family-toggle-status',
    label: allDisabled ? '启用整族' : '停用整族',
    danger: !allDisabled,
    icon: allDisabled ? 'enable' : 'stop',
    tone: allDisabled ? 'success' : 'danger',
    confirmTitle: allDisabled
      ? `确认启用「${account.name}」已停用的子账户？`
      : `确认停用整族「${account.name}」的 ${memberCount} 个子账户？停用后整族不再参与调度。`,
    confirmOkText: allDisabled ? '启用整族' : '停用整族'
  })
  return items
}

// 锁死与清理运行状态是低频运维操作，统一放在常用操作之后、人工隔离/停用账户之前，避免挤占菜单头部。
function pushAccountMaintenanceItems(items: AccountMenuItem[], account: AccountListItem): void {
  pushAccountLockItems(items, account)
  if (canClearAccountRuntimeState(account)) {
    items.push({ key: 'runtime-reset', label: '清理运行状态' })
  }
}

function canClearAccountRuntimeState(account: AccountListItem): boolean {
  return isAuthorizedAccount(account)
    ? Boolean(account.boundGroupId) && account.permissions?.canUse !== false
    : canEditAccount(account)
}

function pushAccountStatusToggleItem(items: AccountMenuItem[], account: AccountListItem): void {
  items.push({
    key: 'toggle-status',
    label: account.status === 'disabled' ? '启用账户' : '停用账户',
    danger: account.status !== 'disabled',
    icon: account.status === 'disabled' ? 'enable' : 'stop',
    tone: account.status === 'disabled' ? 'success' : 'danger',
    confirmTitle: account.status === 'disabled'
      ? `确认启用账户「${account.name}」？`
      : `确认停用账户「${account.name}」？停用后该账户将不再参与调度。`,
    confirmOkText: account.status === 'disabled' ? '启用' : '停用'
  })
}

export function accountMenuItemsWithClone(menuItems: AccountMenuItem[], canClone: boolean): AccountMenuItem[] {
  if (!canClone) return menuItems
  const cloneItem: AccountMenuItem = { key: 'clone', label: '克隆', icon: 'copy', tone: 'info' }
  const testIndex = menuItems.findIndex((item) => item.key === 'test')
  if (testIndex < 0) return [...menuItems, cloneItem]
  return [
    ...menuItems.slice(0, testIndex + 1),
    cloneItem,
    ...menuItems.slice(testIndex + 1)
  ]
}

// 特供快速恢复是恢复道属性标记（非调度标记）：入口沿用账户编辑权限面，
// 走账户 PATCH 通道（authorized-dispatch 白名单不含该字段，不经其提交）。
function pushExpeditedRecoveryItem(items: AccountMenuItem[], account: AccountListItem): void {
  if (!canEditAccount(account)) return
  items.push({
    key: account.expeditedRecoveryEnabled ? 'expedited-off' : 'expedited-on',
    label: account.expeditedRecoveryEnabled ? '取消特供' : '设为特供'
  })
}

function pushDispatchFlagItems(items: AccountMenuItem[], account: AccountListItem): void {
  const canEnableDispatchFlag = isAuthorizedAccount(account)
    ? canUseBoundAuthorizedAccount(account)
    : account.status === 'active' || account.status === 'pending_test'
  // 超级优先是可保留的配置标记：临时不可调用的自有账户也允许预置，恢复可
  // 调度后自动生效；降级备用仍按调度可用面放开（核心功能设计 超级优先节）。
  const canEnableSuperPriority = canEnableDispatchFlag
    || (!isAuthorizedAccount(account) && account.status === 'temporary_unavailable')
  // 两个标记互斥（核心功能设计：降级备用和超级优先不能同时开启）：新设入口
  // 只在另一标记未开启时显示；已开标记保留取消入口，历史双开数据可经此自愈。
  if ((canEnableSuperPriority && !account.fallbackEnabled) || account.superPriorityEnabled) {
    items.push({
      key: account.superPriorityEnabled ? 'super-priority-off' : 'super-priority-on',
      label: account.superPriorityEnabled ? '取消超级优先' : '超级优先'
    })
  }
  if ((canEnableDispatchFlag && !account.superPriorityEnabled) || account.fallbackEnabled) {
    items.push({
      key: account.fallbackEnabled ? 'fallback-off' : 'fallback-on',
      label: account.fallbackEnabled ? '取消降级备用' : '降级备用'
    })
  }
}

function pushAccountLockItems(items: AccountMenuItem[], account: AccountListItem): void {
  if (account.permissions?.canLock === false) return
  const locked = account.lockState === 'LOCKED_IDLE' || account.lockState === 'ENGAGED' || account.lockState === 'DEAD_CONFIRMED'
  items.push({
    key: locked ? 'unlock' : 'lock',
    label: locked ? '解除锁死' : '锁死',
    icon: locked ? 'enable' : 'pause',
    tone: locked ? 'success' : 'danger',
    confirmTitle: locked
      ? `确认解除账户「${account.name}」的锁死？`
      : `确认锁死账户「${account.name}」？锁死期间请求不会切换到其他账户。`,
    confirmOkText: locked ? '解除锁死' : '锁死'
  })
}

function normalizeAccountMenuItem(item: AccountMenuItem): AccountMenuItem {
  if (item.icon || item.tone) return item
  if (item.key === 'test') return { ...item, icon: 'test', tone: 'info' }
  if (item.key === 'restore-normal') return { ...item, icon: 'restore', tone: 'success' }
  if (item.key === 'recheck-health') return { ...item, icon: 'refresh', tone: 'info' }
  if (item.key === 'runtime-reset') return { ...item, icon: 'reset', tone: 'info' }
  if (item.key === 'super-priority-on') return { ...item, icon: 'superPriority', tone: 'warning' }
  if (item.key === 'super-priority-off') return { ...item, icon: 'superPriority', tone: 'default' }
  if (item.key === 'expedited-on') return { ...item, icon: 'restore', tone: 'warning' }
  if (item.key === 'expedited-off') return { ...item, icon: 'restore', tone: 'default' }
  if (item.key === 'fallback-on') return { ...item, icon: 'fallback', tone: 'purple' }
  if (item.key === 'fallback-off') return { ...item, icon: 'fallback', tone: 'default' }
  if (item.key === 'migrate-traffic') return { ...item, icon: 'migrate', tone: 'purple' }
  if (item.key === 'lock') return { ...item, icon: 'pause', tone: 'danger' }
  if (item.key === 'unlock') return { ...item, icon: 'enable', tone: 'success' }
  return item
}
