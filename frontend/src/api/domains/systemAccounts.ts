import type { SystemAccountListItem, SystemAccountListResult, SystemAccountMutationResult, SystemAccountOptionSummary, SystemAccountPatchPayload, SystemAccountPrincipalSummary } from '@/types/domain'
import type { SystemAccountListParams, SystemAccountOptionsParams } from '../contracts'
import { http, unwrap } from '../http'
import { systemAccountListParams, systemAccountOptionsParams } from '../params'

export const systemAccountsApi = {
  // authorization-suspension 三端点已随 revision 31 额度域退役（授权发送与领取
  // 设计 §6.2 退役清单），前端残留调用与类型一并清除（T234）。
  list: async () => (await unwrap<SystemAccountListResult>(http.get('/system-accounts', { params: systemAccountListParams({ page: 1, pageSize: 100 }) }))).items,
  listPage: (params?: SystemAccountListParams) => unwrap<SystemAccountListResult>(http.get('/system-accounts', { params: systemAccountListParams(params) })),
  options: async (params?: SystemAccountOptionsParams): Promise<SystemAccountPrincipalSummary[]> => {
    const options = await unwrap<SystemAccountOptionSummary[]>(http.get('/system-accounts/options', { params: systemAccountOptionsParams(params) }))
    return options.map((option) => ({
      id: option.id,
      username: option.name,
      displayName: option.name,
      status: option.disabledReason ? 'disabled' : 'active'
    }))
  },
  create: (payload: Record<string, unknown>) => unwrap<SystemAccountListItem>(http.post('/system-accounts', payload)),
  update: (id: string, payload: SystemAccountPatchPayload) => unwrap<SystemAccountMutationResult>(http.patch(`/system-accounts/${id}`, payload))
}
