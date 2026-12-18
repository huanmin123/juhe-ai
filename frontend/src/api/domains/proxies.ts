import type { ProxyOptionItem, ProxyPoolDetail, ProxyPoolListResult, ProxyPoolMutationResult, ProxyProfileListResult, ProxyProfileMutationResult, ProxyProfileSummary, ProxyTestReport } from '@/types/domain'
import type { ProxyPoolCreatePayload, ProxyPoolPatchPayload, ProxyListParams, ProxyOptionParams, ProxyPoolListParams } from '../contracts'
import { http, unwrap } from '../http'

export const proxiesApi = {
  list: (params?: ProxyListParams) => unwrap<ProxyProfileListResult>(http.get('/proxies', { params })),
  // 2026-12-18 关系反转 D3：端点仅返回代理池选项；kinds/selectedIds 已退役不发送。
  options: (params?: ProxyOptionParams) => unwrap<ProxyOptionItem[]>(http.get('/proxies/options', {
    params: proxyPoolOptionParams(params),
    paramsSerializer: {
      // selectedPoolIds=a&selectedPoolIds=b (bare repeated keys)
      indexes: null
    }
  })),
  create: (payload: Record<string, unknown>) => unwrap<ProxyProfileSummary>(http.post('/proxies', payload)),
  update: (id: string, payload: Record<string, unknown>) => unwrap<ProxyProfileMutationResult>(http.patch(`/proxies/${id}`, payload)),
  test: (id: string) => unwrap<ProxyTestReport>(http.post(`/proxies/${id}/test`, {}, { timeout: 120000 })),
  delete: (id: string) => http.delete(`/proxies/${id}`)
}

// 代理池管理面（代理池设计 §8.1）：PATCH 必须带 expectedUpdatedAt；成员集合完整替换。
// member-options 已于 2026-12-18 关系反转退役，成员入口在代理档案表单的所属代理池。
export const proxyPoolsApi = {
  list: (params?: ProxyPoolListParams) => unwrap<ProxyPoolListResult>(http.get('/proxy-pools', { params })),
  detail: (id: string) => unwrap<ProxyPoolDetail>(http.get(`/proxy-pools/${id}`)),
  create: (payload: ProxyPoolCreatePayload) => unwrap<ProxyPoolDetail>(http.post('/proxy-pools', payload)),
  // PATCH 响应是 mutation result（{id, updatedAt, changed, values}），不是完整 detail；
  // 2026-12-18 E2E 实证：按 detail 消费会把残缺对象写进列表行（名称/策略/启用全空）。
  update: (id: string, payload: ProxyPoolPatchPayload) => unwrap<ProxyPoolMutationResult>(http.patch(`/proxy-pools/${id}`, payload)),
  delete: (id: string) => http.delete(`/proxy-pools/${id}`)
}

function proxyPoolOptionParams(params?: ProxyOptionParams): Record<string, unknown> | undefined {
  if (!params) return undefined
  const output: Record<string, unknown> = {}
  if (params.keyword?.trim()) output.keyword = params.keyword.trim()
  if (params.limit) output.limit = params.limit
  const selectedPoolIds = [...new Set(params.selectedPoolIds?.map((id) => id.trim()).filter(Boolean) ?? [])].sort()
  if (selectedPoolIds.length) output.selectedPoolIds = selectedPoolIds
  return Object.keys(output).length ? output : undefined
}
