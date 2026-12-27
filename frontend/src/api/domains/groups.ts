import type { AccountGroupOptionSummary, GroupEditDetail, GroupListItem, GroupListResult, GroupMutationResult, GroupOptionSummary, GroupSummary, RouteStrategyGroupOption, SuperGroupMemberInput, SuperGroupMembersSummary } from '@/types/domain'
import type { GroupListParams, GroupOptionParams, ListParams } from '../contracts'
import { http, unwrap } from '../http'
import { groupListParams, groupOptionParams } from '../params'

type MyGroupOptionParams = Pick<GroupOptionParams, 'ids' | 'keyword' | 'groupKind' | 'limit' | 'manageableOnly' | 'preferDefault' | 'purpose'>
type RouteStrategyGroupOptionParams = Pick<GroupOptionParams, 'ids' | 'keyword' | 'groupKind' | 'limit' | 'systemAccountId'>
type MyRouteStrategyGroupOptionParams = Omit<RouteStrategyGroupOptionParams, 'systemAccountId'>
type GroupPatchPayload = Record<string, unknown> & { expectedUpdatedAt: string }

export interface GroupModelOption {
  name: string
}

export interface GroupRecoveryTarget {
  model: string
  family: string
}

export interface GroupRecoveryPriority extends GroupRecoveryTarget {
  priority: boolean
}

export interface GroupRecoveryStatus extends GroupRecoveryTarget {
  mode: 'standby' | 'emergency'
  reason: string
  checked: number
  remaining: number
  running: number
  dispatched: number
  lastRecovery?: 'standby' | 'emergency'
  recoveredAt?: string
  reisolated?: boolean
}

export interface GroupModelRecovery {
  standbyRemaining: number
  emergencyRemaining: number
  emergencyRunning: number
  emergencyRefillAt: string | null
  priority: GroupRecoveryTarget[]
  targets: GroupRecoveryStatus[]
}

export const groupsApi = {
  list: async (params?: GroupListParams) => (await unwrap<GroupListResult>(http.get('/groups', { params: groupListParams({ page: 1, pageSize: 500, ...params }) }))).items,
  listPage: (params?: GroupListParams) => unwrap<GroupListResult>(http.get('/groups', { params: groupListParams(params) })),
  detail: (id: string, params?: ListParams) => unwrap<GroupSummary>(http.get(`/groups/${id}`, { params })),
  editBasicDetail: (id: string, params?: ListParams) => unwrap<GroupEditDetail>(http.get(`/groups/${id}/edit-basic`, { params })),
  options: (params?: GroupOptionParams) => unwrap<GroupOptionSummary[]>(http.get('/groups/options', { params: groupOptionParams(params) })),
  authorizationOptions: async (params?: GroupOptionParams): Promise<GroupOptionSummary[]> => (await unwrap<Array<{ id: string; name: string; canAuthorize: boolean }>>(http.get('/groups/authorization-options', { params: groupOptionParams(params) })))
    .map(({ canAuthorize, ...option }) => ({ ...option, permissions: { canAuthorize } })),
  accountOptions: (params?: GroupOptionParams) => unwrap<AccountGroupOptionSummary[]>(http.get('/groups/account-options', { params: groupOptionParams(params) })),
  routeStrategyOptions: (params?: RouteStrategyGroupOptionParams) => unwrap<RouteStrategyGroupOption[]>(http.get('/groups/route-strategy-options', { params: groupOptionParams(params) })),
  modelOptions: (id: string, params?: { keyword?: string; limit?: number }) => unwrap<GroupModelOption[]>(http.get(`/groups/${id}/model-options`, { params })),
  create: (payload: Record<string, unknown>, params?: ListParams) => unwrap<GroupListItem>(http.post('/groups', payload, { params })),
  update: (id: string, payload: GroupPatchPayload, params?: ListParams) => unwrap<GroupMutationResult>(http.patch(`/groups/${id}`, payload, { params })),
  superMembers: (id: string, params?: ListParams) => unwrap<SuperGroupMembersSummary>(http.get(`/groups/${id}/super-members`, { params })),
  modelRecovery: (id: string, params?: ListParams) => unwrap<GroupModelRecovery>(http.get(`/groups/${id}/model-recovery`, { params })),
  setRecoveryPriority: (id: string, payload: GroupRecoveryPriority, params?: ListParams) => unwrap<GroupRecoveryPriority>(http.patch(`/groups/${id}/model-recovery`, payload, { params })),
  updateSuperMembers: (id: string, payload: { expectedRevision: string; members: SuperGroupMemberInput[] }, params?: ListParams) => unwrap<SuperGroupMembersSummary>(http.patch(`/groups/${id}/super-members`, payload, { params })),
  delete: (id: string, params?: ListParams) => http.delete(`/groups/${id}`, { params })
}

export const myGroupsApi = {
  list: async (params?: Omit<GroupListParams, 'systemAccountId'>) => (await unwrap<GroupListResult>(http.get('/my-groups', { params: groupListParams({ page: 1, pageSize: 500, ...params }, false) }))).items,
  listPage: (params?: GroupListParams) => unwrap<GroupListResult>(http.get('/my-groups', { params: groupListParams(params, false) })),
  detail: (id: string) => unwrap<GroupSummary>(http.get(`/my-groups/${id}`)),
  editBasicDetail: (id: string) => unwrap<GroupEditDetail>(http.get(`/my-groups/${id}/edit-basic`)),
  options: (params?: MyGroupOptionParams) => unwrap<GroupOptionSummary[]>(http.get('/my-groups/options', { params: groupOptionParams(params, false) })),
  authorizationOptions: async (params?: MyGroupOptionParams): Promise<GroupOptionSummary[]> => (await unwrap<Array<{ id: string; name: string; canAuthorize: boolean }>>(http.get('/my-groups/authorization-options', { params: groupOptionParams(params, false) })))
    .map(({ canAuthorize, ...option }) => ({ ...option, permissions: { canAuthorize } })),
  accountOptions: (params?: MyGroupOptionParams) => unwrap<AccountGroupOptionSummary[]>(http.get('/my-groups/account-options', { params: groupOptionParams(params, false) })),
  routeStrategyOptions: (params?: MyRouteStrategyGroupOptionParams) => unwrap<RouteStrategyGroupOption[]>(http.get('/my-groups/route-strategy-options', { params: groupOptionParams(params, false) })),
  modelOptions: (id: string, params?: { keyword?: string; limit?: number }) => unwrap<GroupModelOption[]>(http.get(`/my-groups/${id}/model-options`, { params })),
  create: (payload: Record<string, unknown>) => unwrap<GroupListItem>(http.post('/my-groups', payload)),
  update: (id: string, payload: GroupPatchPayload) => unwrap<GroupMutationResult>(http.patch(`/my-groups/${id}`, payload)),
  superMembers: (id: string) => unwrap<SuperGroupMembersSummary>(http.get(`/my-groups/${id}/super-members`)),
  modelRecovery: (id: string) => unwrap<GroupModelRecovery>(http.get(`/my-groups/${id}/model-recovery`)),
  setRecoveryPriority: (id: string, payload: GroupRecoveryPriority) => unwrap<GroupRecoveryPriority>(http.patch(`/my-groups/${id}/model-recovery`, payload)),
  updateSuperMembers: (id: string, payload: { expectedRevision: string; members: SuperGroupMemberInput[] }) => unwrap<SuperGroupMembersSummary>(http.patch(`/my-groups/${id}/super-members`, payload)),
  delete: (id: string) => http.delete(`/my-groups/${id}`)
}
