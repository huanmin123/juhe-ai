import type {
  AuthorizationTeamUsageRowsResult,
  AuthorizationTeamUsageSummary,
  AuthorizationUserUsageRowsResult,
  AuthorizationUserUsageSummary
} from '@/types/domain'
import type {
  AuthorizationTeamUsageSummaryParams,
  AuthorizationUsageRowsParams,
  AuthorizationUserUsageSummaryParams
} from '../contracts'
import { http, unwrap } from '../http'
import { stripSystemAccountParam } from '../params'

export type AuthorizationResourceType = 'account' | 'group'

// 状态词表（授权发送与领取设计 §3.1，revision 33 起 6 值）：直接发送 →
// 接收方领取 → 生效；无审批、无范围快照、无待领取过期；`returned`（归还）
// 已退役，接收方终止使用只有停用（paused）一条路径。
export type AuthorizationStatus =
  | 'pending'
  | 'active'
  | 'paused'
  | 'expired'
  | 'revoked'
  | 'declined'

export interface AuthorizationInboxSummary {
  pendingSources: number
  activeSources?: number
}

export interface AuthorizationSourceSummary {
  sourceId: string
  grantId: string
  authorizationId: string
  resourceType: AuthorizationResourceType
  resourceId: string
  resourceName: string
  resourceOwnerSystemAccountId: string
  resourceOwnerName: string
  granteeType: 'system_account' | 'team'
  teamId?: string
  teamName?: string
  sourceType: 'manual' | 'team'
  status: AuthorizationStatus
  runtimeStatus: string
  // 接收方停用标记（revision 33，授权发送与领取设计 §5.3）：非空表示接收方
  // 停用中，前端据此渲染状态标签与「启用」入口。
  granteePausedAt?: string
  expiresAt?: string
  acceptedAt?: string
  bound: boolean
  createdAt: string
  canAccept: boolean
  canDecline: boolean
}

export interface AuthorizationOfferSummary {
  grantId: string
  resourceType: AuthorizationResourceType
  resourceId: string
  resourceName: string
  resourceOwnerSystemAccountId?: string
  granteeType: 'system_account' | 'team'
  granteeSystemAccountId?: string
  granteeName?: string
  teamId?: string
  teamName?: string
  status: AuthorizationStatus
  statusReason?: string
  remark?: string
  expiresAt?: string
  // 该 grant 任一 runtime 的最早接收方停用标记（revision 33）：非空时
  // 授权方侧展示「接收方已停用」只读提示，无对应操作。
  granteePausedAt?: string
  createdBy: string
  createdByName?: string
  pendingCount: number
  activeCount: number
  acceptedAt?: string
  createdAt: string
  endedAt?: string
  endedReason?: string
}

export interface AuthorizationOfferCreatePayload {
  resourceType: AuthorizationResourceType
  resourceId: string
  granteeType: 'system_account' | 'team'
  granteeUsername?: string
  granteeSystemAccountId?: string
  teamName?: string
  teamId?: string
  remark?: string
  expiresAt?: string
}

export interface AuthorizationOfferCreateResult {
  grantId: string
  sourceId?: string
  status: AuthorizationStatus
  created: boolean
  previousStatus?: string
}

export const myAuthorizationCenterApi = {
  create: (body: AuthorizationOfferCreatePayload) =>
    unwrap<AuthorizationOfferCreateResult>(http.post('/my-authorizations', body)),
  inboxSummary: () => unwrap<AuthorizationInboxSummary>(http.get(`/my-authorizations/inbox-summary`)),
  inbound: async () => (await unwrap<{ items: AuthorizationSourceSummary[] }>(http.get('/my-authorizations', { params: { direction: 'inbound' } }))).items,
  outbound: async () => (await unwrap<{ items: AuthorizationOfferSummary[] }>(http.get('/my-authorizations', { params: { direction: 'outbound' } }))).items,
  // 领取即生效：分组授权直接领取（无请求体）；账户授权必选接收方自己的启用
  // 普通分组作为 targetGroupId（绑定完成才是领取，后端不再缺省回落默认分组）。
  accept: (sourceId: string, targetGroupId?: string) =>
    unwrap<unknown>(
      http.post(`/my-authorization-sources/${sourceId}/accept`, targetGroupId ? { targetGroupId } : undefined)
    ),
  // 换绑分组：仅账户授权、仅 active 来源；必填 targetGroupId，同组 no-op、异组移动绑定。
  changeGroup: (sourceId: string, targetGroupId: string) =>
    unwrap<unknown>(http.post(`/my-authorization-sources/${sourceId}/change-group`, { targetGroupId })),
  decline: (sourceId: string) => unwrap<unknown>(http.post(`/my-authorization-sources/${sourceId}/decline`)),
  // 接收方停用（runtime 级，§5.3）：仅 runtime active 可停用，写
  // grantee_paused_at 标记并联动路由摘除/账户解绑。
  pauseSource: (sourceId: string) =>
    unwrap<unknown>(http.post(`/my-authorization-sources/${sourceId}/pause`)),
  // 接收方启用（runtime 级，§5.3）：清 grantee_paused_at 并重算。请求体可选
  // targetGroupId——分组授权直接恢复（省略请求体）；账户授权停用已解绑时
  // 必填（前端弹目标分组选择），仍有绑定时必须省略请求体（带值会被后端
  // state_conflict 拒绝）。
  resumeSource: (sourceId: string, targetGroupId?: string) =>
    unwrap<unknown>(
      http.post(`/my-authorization-sources/${sourceId}/resume`, targetGroupId ? { targetGroupId } : undefined)
    ),
  pause: (grantId: string) => unwrap<unknown>(http.post(`/my-authorizations/${grantId}/pause`)),
  // 启用（resume，§5.3）：请求体可选 targetGroupId——分组授权直接启用；
  // 账户授权停用已解绑时必填（前端弹目标分组选择），存量未解绑数据必须
  // 省略请求体（带值会被后端 state_conflict 拒绝）。
  resume: (grantId: string, targetGroupId?: string) =>
    unwrap<unknown>(
      http.post(`/my-authorizations/${grantId}/resume`, targetGroupId ? { targetGroupId } : undefined)
    ),
  extend: (grantId: string, body: { expiresAt: string }) =>
    unwrap<unknown>(http.post(`/my-authorizations/${grantId}/extend`, body)),
  revoke: (grantId: string) => unwrap<unknown>(http.delete(`/my-authorizations/${grantId}`)),
  teamUsage: (params?: AuthorizationUsageRowsParams) =>
    unwrap<AuthorizationTeamUsageRowsResult>(http.get('/my-authorizations/usage/team-details', { params: stripSystemAccountParam(params) })),
  userUsage: (params?: AuthorizationUsageRowsParams) =>
    unwrap<AuthorizationUserUsageRowsResult>(http.get('/my-authorizations/usage/user-details', { params: stripSystemAccountParam(params) })),
  teamUsageSummary: (params?: AuthorizationTeamUsageSummaryParams) =>
    unwrap<AuthorizationTeamUsageSummary>(http.get('/my-authorizations/usage/team-summary', { params: stripSystemAccountParam(params) })),
  userUsageSummary: (params?: AuthorizationUserUsageSummaryParams) =>
    unwrap<AuthorizationUserUsageSummary>(http.get('/my-authorizations/usage/user-summary', { params: stripSystemAccountParam(params) }))
}

export const adminAuthorizationCenterApi = {
  create: (body: AuthorizationOfferCreatePayload, ownerSystemAccountId: string) =>
    unwrap<AuthorizationOfferCreateResult>(http.post('/authorizations', body, { params: { systemAccountId: ownerSystemAccountId } })),
  list: async (status?: string) =>
    (await unwrap<{ items: AuthorizationOfferSummary[] }>(http.get('/authorizations', { params: status ? { status } : undefined }))).items,
  pause: (grantId: string) => unwrap<unknown>(http.post(`/authorizations/${grantId}/pause`)),
  resume: (grantId: string) => unwrap<unknown>(http.post(`/authorizations/${grantId}/resume`)),
  extend: (grantId: string, body: { expiresAt: string }) =>
    unwrap<unknown>(http.post(`/authorizations/${grantId}/extend`, body)),
  revoke: (grantId: string) => unwrap<unknown>(http.delete(`/authorizations/${grantId}`)),
  teamUsage: (params?: AuthorizationUsageRowsParams) =>
    unwrap<AuthorizationTeamUsageRowsResult>(http.get('/authorizations/usage/team-details', { params })),
  userUsage: (params?: AuthorizationUsageRowsParams) =>
    unwrap<AuthorizationUserUsageRowsResult>(http.get('/authorizations/usage/user-details', { params })),
  teamUsageSummary: (params?: AuthorizationTeamUsageSummaryParams) =>
    unwrap<AuthorizationTeamUsageSummary>(http.get('/authorizations/usage/team-summary', { params })),
  userUsageSummary: (params?: AuthorizationUserUsageSummaryParams) =>
    unwrap<AuthorizationUserUsageSummary>(http.get('/authorizations/usage/user-summary', { params }))
}
