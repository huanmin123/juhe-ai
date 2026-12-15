import type { AccountStatus, AuthorizationResourceType, AuthorizationSourceType, AuthorizationStatus, ProviderCode, ResourceAccessType, TeamStatus } from './base'
import type { AccountUsageDailyPoint, AccountUsageStatsRange, AccountUsageSummary } from './usage-stats'

export interface SystemTeamMemberSummary {
  id: string
  teamId: string
  systemAccountId: string
  systemAccountName?: string
  systemAccountUsername?: string
  username?: string
  memberRole: 'member'
  joinedAt: string
  createdAt: string
  updatedAt: string
}

export interface SystemTeamSummary {
  id: string
  name: string
  description?: string
  status: TeamStatus
  createdBy: string
  createdAt: string
  updatedAt: string
  memberCount: number
  activeMemberCount: number
  members?: SystemTeamMemberSummary[]
}

export interface SystemTeamListResult {
  items: SystemTeamListItem[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

export interface SystemTeamListItem {
  id: string
  name: string
  description?: string
  status: TeamStatus
  memberCount: number
  /** 创建人（owner）系统账户 ID；my-teams 列表用于判断当前用户是否可解散团队。 */
  createdBy?: string
  createdAt: string
  updatedAt: string
}

export interface SystemTeamMutationResult {
  id: string
  changedFields: Array<'name' | 'description' | 'status'>
  rowPatch: Partial<{
    name: string
    description: string | null
    status: TeamStatus
  }>
  updatedAt: string
}

export interface SystemTeamMemberDetail {
  id: string
  systemAccountId: string
  systemAccountName?: string
  joinedAt: string
}

export interface SystemTeamDetail {
  id: string
  name: string
  description?: string
  status: TeamStatus
  memberCount: number
  createdAt: string
  updatedAt: string
}

export interface SystemTeamMemberListResult {
  id: string
  memberCount: number
  updatedAt: string
  items: SystemTeamMemberDetail[]
}

export interface SystemTeamMembersAddedResult {
  id: string
  memberCount: number
  updatedAt: string
  addedMembers: SystemTeamMemberDetail[]
}

export interface SystemTeamMemberRemovedResult {
  id: string
  memberCount: number
  updatedAt: string
  removedMemberId: string
}

export type SystemTeamPrincipalSummary = Pick<SystemTeamSummary, 'id' | 'name' | 'status'>

export interface AuthorizationGranteeGroupOptionSummary {
  id: string
  name: string
}

export interface AuthorizationSourceSummary {
  id: string
  authorizationId?: string
  sourceType: AuthorizationSourceType
  sourceTeamId?: string
  sourceTeamName?: string
  status: AuthorizationStatus
  activatedAt?: string
  endedAt?: string
  endedReason?: string
  createdBy?: string
  createdAt: string
  revokedBy?: string
  revokedAt?: string
  updatedAt?: string
}

export interface AuthorizationUsageRowSummary {
  requestCount: number
  totalTokens: number
  totalCost: number
}

export interface AuthorizationUsageAggregateSummary extends AuthorizationUsageRowSummary {
  successCount: number
  errorCount: number
  inputTokens: number
  outputTokens: number
  cacheReadTokens: number
  cacheWriteTokens: number
  averageFirstTokenMs: number
  averageDurationMs: number
  lastUsedAt?: string
}

export interface AuthorizationTeamUsageRow {
  id: string
  teamId: string
  teamName: string
  resourceType?: AuthorizationResourceType
  resourceId?: string
  resourceName?: string
  accountOwnerSystemAccountId?: string
  accountOwnerSystemAccountName?: string
  usage: AuthorizationUsageRowSummary
  lastUsedAt?: string
}

export interface AuthorizationTeamUsageRowsResult {
  range: AccountUsageStatsRange
  rows: AuthorizationTeamUsageRow[]
  total: number
  page: number
  pageSize: number
  hasMore: boolean
}

export interface AuthorizationTeamUsageSummary {
  range: AccountUsageStatsRange
  summary: AuthorizationUsageAggregateSummary
}

export interface AuthorizationUserUsageRow {
  id: string
  userName: string
  username?: string
  teamNames?: string[]
  /** 授权当前生效来源：team=团队授权成员使用，manual=直接授权给个人 */
  authorizationSource?: 'team' | 'manual'
  resourceType?: AuthorizationResourceType
  resourceName?: string
  accountOwnerSystemAccountName?: string
  usage: AuthorizationUsageRowSummary
  lastUsedAt?: string
}

export interface AuthorizationUserUsageRowsResult {
  range: AccountUsageStatsRange
  rows: AuthorizationUserUsageRow[]
  total: number
  page: number
  pageSize: number
  hasMore: boolean
}

export interface AuthorizationUserUsageSummary {
  range: AccountUsageStatsRange
  summary: AuthorizationUsageAggregateSummary
}

export interface AccountUsageStatsRow {
  id: string
  systemAccountId?: string
  systemAccountName?: string
  ownerSystemAccountId: string
  ownerSystemAccountName?: string
  providerCode: ProviderCode
  name: string
  status: AccountStatus
  accessType?: ResourceAccessType
  rangeUsage: AccountUsageSummary
  /** 所选窗口缓存读占比，比例 0.1 表示 10%。 */
  cacheReadRate: number
  dailyUsage: AccountUsageDailyPoint[]
  authorizationUsageAvailable: boolean
  authorizationCount: number
  authorizationTeamCount: number
}

export type AccountUsageStatsOption = Pick<AccountUsageStatsRow,
  | 'id'
  | 'systemAccountId'
  | 'systemAccountName'
  | 'ownerSystemAccountId'
  | 'ownerSystemAccountName'
  | 'providerCode'
  | 'name'
  | 'status'
  | 'accessType'
> & { providerName: string }

export interface AccountUsageStatsOverview {
  range: AccountUsageStatsRange
  summary: AccountUsageSummary
  rows: AccountUsageStatsRow[]
  defaultTrendAccountIds: string[]
  total: number
  hasMore: boolean
  page: number
  pageSize: number
}

export type AccountUsageStatsListResult = Omit<AccountUsageStatsOverview, 'summary'>
