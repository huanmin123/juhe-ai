export type AccountQuotaRecoveryStrategy = 'duration' | 'daily' | 'weekly'

export interface AccountQuotaRecoveryScheduleForm {
  reset_strategy: AccountQuotaRecoveryStrategy
  duration_minutes: number
  daily_reset_hour: number
  weekly_reset_day: number
  weekly_reset_hour: number
  timezone: string
  jitter_minutes: number
}

/**
 * 额度恢复策略只保留 API Key 凭据维度（OAuth 账户退场后账户类型维度删除）。
 * 旧凭据里遗留的 oauth/google_oauth 键在加载时被忽略，保存时不再回传。
 */
export interface AccountQuotaRecoveryPolicyForm {
  api_key?: AccountQuotaRecoveryScheduleForm
}

export function defaultAccountQuotaRecoverySchedule(): AccountQuotaRecoveryScheduleForm {
  return {
    reset_strategy: 'duration',
    duration_minutes: 60,
    daily_reset_hour: 0,
    weekly_reset_day: 0,
    weekly_reset_hour: 0,
    timezone: 'UTC',
    jitter_minutes: 15
  }
}

export function loadAccountQuotaRecoveryPolicy(value: unknown): AccountQuotaRecoveryPolicyForm {
  const input = value && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
  const output: AccountQuotaRecoveryPolicyForm = {}
  const source = input.api_key
  if (!source || typeof source !== 'object' || Array.isArray(source)) return output
  const item = source as Record<string, unknown>
  const base = defaultAccountQuotaRecoverySchedule()
  const strategy = item.reset_strategy === 'duration' || item.reset_strategy === 'daily' || item.reset_strategy === 'weekly'
    ? item.reset_strategy
    : base.reset_strategy
  output.api_key = {
    ...base,
    reset_strategy: strategy,
    duration_minutes: integerOr(item.duration_minutes, base.duration_minutes),
    daily_reset_hour: integerOr(item.daily_reset_hour, base.daily_reset_hour),
    weekly_reset_day: integerOr(item.weekly_reset_day, base.weekly_reset_day),
    weekly_reset_hour: integerOr(item.weekly_reset_hour, base.weekly_reset_hour),
    timezone: typeof item.timezone === 'string' && item.timezone.trim() ? item.timezone.trim() : base.timezone,
    jitter_minutes: 15
  }
  return output
}

function integerOr(value: unknown, fallback: number): number {
  return typeof value === 'number' && Number.isInteger(value) ? value : fallback
}
