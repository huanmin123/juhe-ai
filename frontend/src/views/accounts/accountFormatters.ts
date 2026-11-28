import {
  formatDateTime,
  formatMillisecondsAsSeconds,
  formatNumber,
  formatServerDateTimeInput,
  parseStrictDatePickerValue,
  serverDateTimeTimestamp
} from '@/shared/formatters'
import type { AccountListItem, AccountStatus, AccountTestResult } from '@/types/domain'
import {
  accountDiagnosticMessageWithoutRepeatedFields,
  accountDiagnosticTooltipLines,
  splitAccountDiagnosticMessage,
  type AccountDiagnosticMessageParts
} from './accountDiagnosticMessages'
import {
  accountBackgroundProbeDisabled,
  accountManualModeStatusColor,
  accountManualModeStatusText,
  accountStatusTooltipLines as accountStatusPresentationTooltipLines,
  isAccountScheduleOutOfWindow
} from './accountStatusPresentation'

export {
  accountBackgroundProbeDisabled,
  accountManualModeStatusColor,
  accountManualModeStatusText,
  accountManualModeTag,
  accountManualModeTooltipText,
  isAccountScheduleOutOfWindow
} from './accountStatusPresentation'

export {
  accountClientCompatibilityText,
  accountDisplayExpiresAt,
  accountDisplayName,
  accountLastUsedAt,
  accountTypeDescription,
  accountTypeText,
  accountTypeTitle,
  asString,
  compareAccountConcurrency,
  compareAccountExpiresAt,
  compareAccountLastUsedAt,
  isAccountDisplayExpired,
  normalizeKeyword
} from './accountBasicFormatters'

export {
  claudeOAuthUsageBars,
  formatAccountUsageSummary,
  formatCost,
  formatGrokPeriodReset,
  formatRelativeReset,
  formatUsageAmount,
  grokOAuthUsageBar,
  grokPeriodLabel,
  grokProductUsageSummary,
  oauthUsageBars,
  type OAuthUsageBar,
  type OAuthUsageDisplayAccount
} from './accountUsageFormatters'

export interface AccountStatusTagInfo {
  color: string
  label: string
}

export function statusColor(status: AccountStatus) {
  if (status === 'active') return 'green'
  if (status === 'pending_test') return 'blue'
  if (status === 'error') return 'red'
  if (status === 'rate_limited') return 'orange'
  if (status === 'temporary_unavailable') return 'gold'
  if (status === 'quality_isolated') return 'red'
  return 'default'
}

export function statusText(status: AccountStatus) {
  if (status === 'active') return '可调度'
  if (status === 'pending_test') return '待检查'
  if (status === 'error') return '异常'
  if (status === 'rate_limited') return '限流中'
  if (status === 'temporary_unavailable') return '临时不可调用'
  if (status === 'quality_isolated') return '质量隔离'
  return '停用'
}

export function formatErrorPolicyAction(action: NonNullable<AccountTestResult['errorPolicyAction']>): string {
  if (action === 'retry_next') return '切换下一个账号'
  if (action === 'cooldown') return '账号冷却'
  if (action === 'disable') return '标记异常'
  return '无'
}

export function accountErrorCodeText(code?: string): string {
  if (code === 'oauth_token_refresh_failed') return 'OAuth Token 刷新失败'
  if (code === 'upstream_failure') return '上游调用失败'
  if (code === 'account_expired') return '账户过期'
  if (code === 'cooldown_retest_failed') return '后台复测失败'
  if (code === 'cooldown_retest_long_term_unavailable') return '长期不可用每小时复测'
  if (code === 'cooldown_retest_observation_timeout') return '长期不可用超过 7 天'
  if (code === 'cooldown_retest_http_failure_timeout') return '上游持续拒绝超过 7 天'
  // 历史存量（J1 结果改名前的行），仅用于读取旧数据。
  if (code === 'cooldown_retest_neutral_timeout') return '上游持续拒绝超过 7 天'
  if (code === 'account_activation_check_timeout') return '激活检查超过 24 小时'
  if (code === 'account_health_check_failed') return '后台健康检测失败'
  return code || '未分类异常'
}

export function accountStatusColor(account: AccountListItem) {
  // 时间计划闸门（时间计划闸门与账户状态解耦设计 §6）：时段外属于正常状态的子集，
  // 非告警蓝色；与手动模式二态映射正交，不能被压成「正常」绿。
  if (isAccountScheduleOutOfWindow(account)) return 'blue'
  // 手动模式（总开关设计 §9）：二态健康状态映射，正交状态（授权/到期/额度）保持现有展示，
  // 过程态（熔断/运行态/可用性投影）标签全部抑制。
  if (accountBackgroundProbeDisabled(account)) {
    if (isAuthorizationPaused(account)) return 'orange'
    if (isAuthorizationExpired(account) || isAuthorizationBindingUnavailable(account)) return 'red'
    if (isAccountPackageExpiredStatus(account)) return 'red'
    return accountManualModeStatusColor(account.status)
  }
  if (shouldDisplayEffectiveAvailabilityAsStatus(account)) return account.effectiveAvailability.color
  if (isAuthorizationPaused(account)) return 'orange'
  if (isAuthorizationExpired(account) || isAuthorizationBindingUnavailable(account)) return 'red'
  if (isAccountPackageExpiredStatus(account)) return 'red'
  const circuitStatus = activeCircuitStatus(account)
  if (circuitStatus === 'avoided') return 'gold'
  if (circuitStatus === 'verifying' || circuitStatus === 'recovering') return 'blue'
  const runtimeStatus = activeRuntimeAvailabilityStatus(account)
  if (runtimeStatus === 'degraded') return 'gold'
  if (runtimeStatus === 'precheck_pending') return 'blue'
  if (runtimeStatus === 'local_suppressed') return 'gold'
  if (runtimeStatus === 'half_open') return 'blue'
  if (runtimeStatus === 'precheck_failed') return 'gold'
  if (account.effectiveAvailability?.available) {
    return account.effectiveAvailability.color
  }
  return statusColor(account.status)
}

export function accountStatusText(account: AccountListItem) {
  // 时间计划闸门（时间计划闸门与账户状态解耦设计 §6）：时段外显示「非时间段」，
  // 不得显示为「停用」，也不能被手动模式二态映射改写成「正常」。
  if (isAccountScheduleOutOfWindow(account)) return '非时间段'
  // 手动模式（总开关设计 §9）：二态健康状态映射，正交状态保持现有展示；
  // 待探针确认/调度降级/恢复中等过程态标签隐藏。
  if (accountBackgroundProbeDisabled(account)) {
    if (isAuthorizationPaused(account)) return '授权停用'
    if (isAuthorizationExpired(account)) return '授权到期'
    if (isAuthorizationBindingUnavailable(account)) return '授权已失效'
    if (isAccountPackageExpiredStatus(account)) return '账户到期'
    return accountManualModeStatusText(account.status)
  }
  if (isAccountInstanceEffectiveAvailability(account) && isDirectAccountStatus(account.effectiveAvailability.status)) {
    return directAccountStatusText(account)
  }
  if (shouldDisplayEffectiveAvailabilityAsStatus(account)) return account.effectiveAvailability.label
  if (isAuthorizationPaused(account)) return '授权停用'
  if (isAuthorizationExpired(account)) return '授权到期'
  if (isAuthorizationBindingUnavailable(account)) return '授权已失效'
  if (isAccountPackageExpiredStatus(account)) return '账户到期'
  const circuitStatus = activeCircuitStatus(account)
  if (circuitStatus === 'avoided') return '熔断避让'
  if (circuitStatus === 'verifying') return '熔断验证'
  if (circuitStatus === 'recovering') return '熔断恢复'
  const runtimeStatus = activeRuntimeAvailabilityStatus(account)
  if (runtimeStatus === 'degraded') return '调度降级'
  if (runtimeStatus === 'precheck_pending') return '待探针确认'
  if (runtimeStatus === 'local_suppressed') return '短暂避让'
  if (runtimeStatus === 'half_open') return '半开探测'
  if (runtimeStatus === 'precheck_failed') return '探针确认失败'
  if (account.effectiveAvailability?.available) {
    return account.effectiveAvailability.label
  }
  return statusText(account.status)
}

export function accountCooldownText(account: AccountListItem) {
  if (!isCoolingDown(account)) return ''
  return `暂停至 ${formatDateTime(account.cooldownUntil)}`
}

export function accountLockTag(account: AccountListItem): AccountStatusTagInfo | undefined {
  if (account.lockState === 'LOCKED_IDLE') return { color: 'volcano', label: '已锁死' }
  if (account.lockState === 'ENGAGED') return { color: 'red', label: '锁死坚持中' }
  if (account.lockState === 'DEAD_CONFIRMED') return { color: 'default', label: '锁死待恢复' }
  return undefined
}

export function accountLockTooltipLines(account: AccountListItem): string[] {
  if (account.lockState === 'LOCKED_IDLE') return ['已锁死：等待真实流量，暂不开始死亡计时']
  // 死亡窗口使用事故开始时的快照，运行时配置可能已改，不把秒数拼进文案以免误导。
  if (account.lockState === 'ENGAGED') return ['锁死生效：失败窗口内不切换其他账户，窗口内无有效成功将判死']
  if (account.lockState === 'DEAD_CONFIRMED') return ['锁死死亡窗口已结算，账户进入临时不可用；探针恢复后锁死策略保留']
  return []
}

export function accountStatusTooltipLines(account: AccountListItem): string[] {
  const lines = accountStatusPresentationTooltipLines(account)
  if (isAccountScheduleOutOfWindow(account)) {
    // 时段外是正常状态的子集：说明自动恢复与健康语义，避免被误读成停用或异常。
    lines.push('当前不在可用时段，到达下一个时间计划边界后自动恢复，不影响账户健康')
    const boundaryAt = scheduleWindowOpenAt(account)
    if (boundaryAt) lines.push(`下一个时间计划边界：${formatDateTime(boundaryAt)}`)
  }
  const circuitStatus = activeCircuitStatus(account)
  if (circuitStatus === 'avoided') {
    lines.push('账户电路正在避让失败作用域，请求不会继续命中该作用域')
  } else if (circuitStatus === 'verifying') {
    lines.push('账户电路正在执行受控验证，验证完成前不会恢复对应作用域')
  } else if (circuitStatus === 'recovering') {
    lines.push('账户电路已收到恢复信号，正在等待恢复流程完成')
  }
  if (circuitStatus && account.circuitSummary?.nextCheckAt) {
    lines.push(`下次电路检查：${formatDateTime(account.circuitSummary.nextCheckAt)}`)
  }
  lines.push(...accountLockTooltipLines(account))
  // 特供只表达恢复道加速节奏，不表达调度优先级或健康状态（设计 §4 展示边界）。
  if (account.expeditedRecoveryEnabled) {
    lines.push('特供恢复：持续失败复测基准 15 秒，实际 7.5–22.5 秒')
  }
  if (account.expeditedOverLimit) {
    lines.push('特供账户数量已超过当前上限')
  }
  return lines
}

/** 时间计划下个边界：状态边界优先，其次 effectiveAvailability.retryAt（设计 §5.4）。 */
function scheduleWindowOpenAt(account: AccountListItem): string | undefined {
  const boundary = account.availabilityPresentation?.statusBoundary
  if (boundary?.kind === 'schedule_window_open') return boundary.at
  return account.effectiveAvailability?.retryAt
}

function shouldDisplayEffectiveAvailabilityAsStatus(account: AccountListItem): account is AccountListItem & { effectiveAvailability: NonNullable<AccountListItem['effectiveAvailability']> } {
  const availability = account.effectiveAvailability
  return Boolean(availability && !availability.available)
}

export function authorizationSourceAccountStatusTag(account: AccountListItem): AccountStatusTagInfo | undefined {
  if (!isAuthorizedAccount(account)) return undefined
  if (isAuthorizationSourceAccountExpired(account)) return { color: 'red', label: '来源到期' }
  const sourceStatus = account.authorizationInstanceSourceAccountStatus
  if (sourceStatus === 'pending_test') return { color: 'blue', label: '来源待检查' }
  if (sourceStatus === 'disabled') return { color: 'orange', label: '来源停用' }
  if (sourceStatus === 'error') return { color: 'red', label: '来源异常' }
  if ((sourceStatus === 'rate_limited' || sourceStatus === 'temporary_unavailable')
    && account.authorizationInstanceSourceAccountLastErrorCode === 'cooldown_retest_long_term_unavailable') {
    return { color: 'gold', label: '来源长期不可用' }
  }
  if (sourceStatus === 'rate_limited') return { color: 'orange', label: '来源限流中' }
  if (sourceStatus === 'temporary_unavailable') return { color: 'gold', label: '来源临时不可调用' }
  if (sourceStatus === 'quality_isolated') return { color: 'red', label: '来源质量隔离' }
  if (isFutureTime(account.authorizationInstanceSourceAccountCooldownUntil)) return { color: 'gold', label: '来源冷却' }
  if (account.authorizationInstanceSourceAccountSchedulable === false) return { color: 'orange', label: '来源停调' }
  return undefined
}

export function authorizationSourceAccountTooltipLines(account: AccountListItem): string[] {
  if (!isAuthorizedAccount(account)) return []
  const sourceStatus = account.authorizationInstanceSourceAccountStatus
  const lines: string[] = []
  if (isAuthorizationSourceAccountExpired(account)) {
    lines.push('授权方原账户已到期，授权实例实际不可调用')
  } else if (sourceStatus === 'pending_test') {
    lines.push('授权方原账户尚未通过后台健康检查，授权实例实际不可调用')
  } else if (sourceStatus === 'disabled') {
    lines.push('授权方原账户已停用，授权实例实际不可调用')
  } else if (sourceStatus === 'error') {
    lines.push('授权方原账户处于异常状态，授权实例实际不可调用')
  } else if (sourceStatus === 'rate_limited' || sourceStatus === 'temporary_unavailable') {
    const sourceStatusText = account.authorizationInstanceSourceAccountLastErrorCode === 'cooldown_retest_long_term_unavailable'
      ? '长期不可用'
      : statusText(sourceStatus)
    lines.push(`授权方原账户状态：${sourceStatusText}，授权实例实际不可调用`)
  } else if (sourceStatus && sourceStatus !== 'active') {
    lines.push(`授权方原账户状态：${statusText(sourceStatus)}，授权实例实际不可调用`)
  }
  if (account.authorizationInstanceSourceAccountSchedulable === false) {
    lines.push('授权方原账户已关闭调度，授权实例实际不可调用')
  }
  if (isFutureTime(account.authorizationInstanceSourceAccountCooldownUntil)) {
    lines.push(`授权方原账户冷却至 ${formatDateTime(account.authorizationInstanceSourceAccountCooldownUntil)}`)
  }
  if (account.authorizationInstanceSourceAccountExpiresAt) {
    lines.push(`授权方原账户到期时间：${formatDateTime(account.authorizationInstanceSourceAccountExpiresAt)}`)
  }
  const sourceLastErrorLines = accountDiagnosticTooltipLines(account.authorizationInstanceSourceAccountLastErrorMessage, {
    reasonLabel: '授权方原账户原因',
    idLabelPrefix: '授权方原账户'
  })
  if (sourceLastErrorLines.length) {
    lines.push(...sourceLastErrorLines)
  } else if (account.authorizationInstanceSourceAccountLastErrorCode) {
    lines.push(`授权方原账户异常类型：${accountErrorCodeText(account.authorizationInstanceSourceAccountLastErrorCode)}`)
  }
  return lines
}

function isAuthorizationSourceAccountExpired(account: AccountListItem): boolean {
  if (!isAuthorizedAccount(account)) return false
  if (account.authorizationInstanceSourceAccountLastErrorCode === 'account_expired') return true
  if (!account.authorizationInstanceSourceAccountExpiresAt) return false
  const time = serverDateTimeTimestamp(account.authorizationInstanceSourceAccountExpiresAt)
  return time !== undefined && time <= Date.now()
}

function activeRuntimeAvailabilityStatus(account: AccountListItem) {
  const status = account.runtimeAvailability?.status
  if (!status || status === 'normal') return undefined
  if (account.status !== 'active') return undefined
  return status
}

function activeCircuitStatus(account: AccountListItem) {
  const status = account.circuitSummary?.status
  if (!status || status === 'normal') return undefined
  if (account.status !== 'active') return undefined
  return status
}

export function hasAccountRuntimeRecoveryState(account: AccountListItem): boolean {
  return Boolean(activeRuntimeAvailabilityStatus(account))
}

export function isTemporaryAccountStatus(account: AccountListItem) {
  return account.status === 'rate_limited' || account.status === 'temporary_unavailable'
}

function isLongTermUnavailableAccount(account: AccountListItem): boolean {
  return isTemporaryAccountStatus(account)
    && account.lastErrorCode === 'cooldown_retest_long_term_unavailable'
}

function isDirectAccountStatus(status: NonNullable<AccountListItem['effectiveAvailability']>['status']): boolean {
  return status.startsWith('instance_')
}

function isAccountInstanceEffectiveAvailability(account: AccountListItem): account is AccountListItem & { effectiveAvailability: NonNullable<AccountListItem['effectiveAvailability']> } {
  const scope = account.effectiveAvailability?.blockerScope
  return scope === 'account' || scope === 'authorized_instance'
}

function directAccountStatusText(account: AccountListItem): string {
  const status = account.effectiveAvailability?.status
  if (status === 'instance_expired') return '账户到期'
  if (status === 'instance_pending_test') return isPendingHealthCheckFailed(account) ? '检查失败' : '待检查'
  if (status === 'instance_disabled') return '停用'
  if (status === 'instance_error') return '异常'
  if (isLongTermUnavailableAccount(account)) return '长期不可用'
  if (status === 'instance_rate_limited') return '限流中'
  if (status === 'instance_temporary_unavailable') return '临时不可调用'
  if (status === 'instance_quality_isolated') return '质量隔离'
  if (status === 'instance_cooldown') return '冷却中'
  if (status === 'instance_unschedulable') return '停调'
  return statusText(account.status)
}

export function isPendingHealthCheckFailed(account: AccountListItem): boolean {
  return account.status === 'pending_test'
    && Boolean(account.lastHealthCheckAt)
    && Boolean(account.lastHealthCheckErrorCode || account.lastHealthCheckErrorMessage)
}

export function isCoolingDown(account: AccountListItem) {
  if (!account.cooldownUntil) return false
  return isFutureTime(account.cooldownUntil)
}

function isFutureTime(value?: string): boolean {
  if (!value) return false
  const time = serverDateTimeTimestamp(value)
  return time !== undefined && time > Date.now()
}

export function isAccountPackageExpired(account: AccountListItem) {
  if (!account.accountExpiresAt) return false
  const time = serverDateTimeTimestamp(account.accountExpiresAt)
  return time !== undefined && time <= Date.now()
}

export function isAccountPackageExpiredStatus(account: AccountListItem): boolean {
  return isAccountPackageExpired(account)
    || account.lastErrorCode === 'account_expired'
}

export function isAuthorizationExpired(account: AccountListItem): boolean {
  if (!isAuthorizedAccount(account)) return false
  if (account.authorizationStatus === 'expired') return true
  if (!account.authorizationExpiresAt) return false
  const time = serverDateTimeTimestamp(account.authorizationExpiresAt)
  return time !== undefined && time <= Date.now()
}

export function isAuthorizationPaused(account: AccountListItem): boolean {
  return isAuthorizedAccount(account) && account.authorizationStatus === 'paused'
}

export function isAuthorizationBindingUnavailable(account: AccountListItem): boolean {
  return isAuthorizedAccount(account)
    && account.groupBindStatus === 'authorization_unavailable'
    && !isAuthorizationExpired(account)
    && !isAuthorizationPaused(account)
}

export function isAuthorizedAccount(account: AccountListItem): boolean {
  return account.accessType === 'authorized'
}

// 授权实例行识别（T229）：管理视图（/accounts/chat 管理列表）的实例行
// accessType 不是 'authorized'（authorized 投影只出现在授权接收方视图），
// 后端按实例标记列 authorization_instance_source_account_id 投影
// authorizationInstanceSourceAccountId；该字段非空即实例行，与
// accessType='authorized' 同样只读（edit-basic 凭据面无条件 403，
// gateCredentialRow M10 契约）。
export function isAuthorizationInstanceAccount(account: AccountListItem): boolean {
  return Boolean(account.authorizationInstanceSourceAccountId)
}

export { formatDateTime, formatNumber, formatServerDateTimeInput, parseStrictDatePickerValue }

export function formatTestTerminalResult(result: AccountTestResult): string {
  if (result.outputText?.trim()) return result.outputText.trim()
  if (result.success) return ''
  const rawText = result.responseText?.trim()
  if (!rawText || rawText === result.message.trim()) return ''
  return rawText
}

export function formatAccountTestDuration(value?: number): string {
  return formatMillisecondsAsSeconds(value)
}

export { accountDiagnosticMessageWithoutRepeatedFields, splitAccountDiagnosticMessage, type AccountDiagnosticMessageParts }
