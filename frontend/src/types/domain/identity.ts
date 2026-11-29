import type { SystemAccountRole, SystemAccountStatus } from './base'

export interface CurrentUserCapabilities {
  /** 审计日志（部署级开关；false 时菜单/路由不展示）。 */
  auditLogs?: boolean
}

export interface CurrentUserSummary {
  id: string
  username: string
  displayName: string
  role: SystemAccountRole
  mustChangePassword: boolean
  capabilities?: CurrentUserCapabilities
}

export interface CaptchaChallengeSummary {
  required: boolean
  captchaId?: string
  image?: string
  expiresAt?: string
}

/**
 * 用户模式菜单显隐偏好（docs/functions/用户菜单功能管理设计.md §7）。
 * updatedAt 只作为 CAS 令牌，前端不解析、不展示。
 */
export interface MenuVisibilitySummary {
  customized: boolean
  hidden: string[]
  updatedAt: string | null
}

export interface MenuVisibilityUpdatePayload {
  hidden: string[]
  /** 首次写入不带；已有记录必须带上一次响应的 updatedAt。 */
  expectedUpdatedAt?: string
}

export interface SystemAccountSummary {
  id: string
  username: string
  displayName: string
  description?: string
  role: SystemAccountRole
  status: SystemAccountStatus
  mustChangePassword: boolean
  imageGenerationEnabled: boolean
  aiAccountLimit?: number
  /** 特供账户上限覆盖；null/缺省表示未覆盖（默认 3），0 = 禁止新增/重新启用。 */
  expeditedAccountLimit?: number | null
  requestLimits?: UserRequestLimits
  lastLoginAt?: string
  createdAt: string
  updatedAt: string
}

export interface UserRequestLimits {
  perMinute?: number
  perDay?: number
  perWeek?: number
  perMonth?: number
  expiresOn?: string
}

export interface EffectiveUserRequestLimitValue {
  limit: number
  source: 'global' | 'user'
}

export interface EffectiveUserRequestLimits {
  perMinute: EffectiveUserRequestLimitValue
  perDay: EffectiveUserRequestLimitValue
  perWeek: EffectiveUserRequestLimitValue
  perMonth: EffectiveUserRequestLimitValue
  timezone: string
  overrideExpiresOn?: string
  overrideActive: boolean
}

export interface CurrentUserProfile extends SystemAccountSummary {
  effectiveRequestLimits: EffectiveUserRequestLimits
  /** 生效 AI 账户数量上限：用户覆盖 → 全局设置 userAiAccountLimit（缺省 100）；0 = 不限制。 */
  effectiveAiAccountLimit: EffectiveUserRequestLimitValue
  /** 生效特供账户名额：用户覆盖 → 内置默认 3；0 = 禁止新增/重新启用。 */
  effectiveExpeditedAccountLimit: EffectiveUserRequestLimitValue
}

export type SystemAccountListItem = Omit<SystemAccountSummary, 'createdAt' | 'updatedAt'> & {
  editVersion: string
}

export type SystemAccountPatchPayload = {
  expectedUpdatedAt: string
} & Partial<Pick<SystemAccountSummary,
  'displayName'
  | 'role'
  | 'status'
  | 'mustChangePassword'
  | 'imageGenerationEnabled'
  | 'aiAccountLimit'
>> & {
  password?: string
  description?: string | null
  aiAccountLimit?: number | null
  /** 三态：键缺省=不修改；显式 null=清除覆盖；整数=设置 0–100。 */
  expeditedAccountLimit?: number | null
  requestLimits?: UserRequestLimits | null
}

export type SystemAccountMutationResult = {
  id: string
  updatedAt: string
  apiKeyValidationCacheInvalidationFailed?: boolean
} & Partial<Pick<SystemAccountSummary,
  'displayName'
  | 'role'
  | 'status'
  | 'mustChangePassword'
  | 'imageGenerationEnabled'
  | 'aiAccountLimit'
>> & {
  description?: string | null
  aiAccountLimit?: number | null
  expeditedAccountLimit?: number | null
  requestLimits?: UserRequestLimits | null
}

export interface SystemAccountOptionSummary {
  id: string
  name: string
  disabledReason?: 'account_disabled'
}

export interface SystemAccountListResult {
  items: SystemAccountListItem[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

export type SystemAccountPrincipalSummary = Pick<SystemAccountSummary, 'id' | 'username' | 'displayName' | 'status'>
