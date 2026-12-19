import type { ProxyProfileMutationResult, ProxyProfileSummary } from '@/types/domain'

export interface ProxyFormState {
  name: string
  description: string
  type: string
  host: string
  port: number
  username: string
  password: string
  enabled: boolean
  /** 所属代理池 id 集合（代理侧绑定入口；API 支持 0..N，前端表单新建/编辑要求至少选 1 个池）。 */
  poolIds: string[]
}

export function buildProxyCreatePayload(form: ProxyFormState): Record<string, unknown> {
  const payload: Record<string, unknown> = {
    name: form.name.trim(),
    description: form.description.trim() || null,
    type: form.type,
    host: form.host.trim(),
    port: form.port,
    username: form.username.trim() || null,
    enabled: form.enabled
  }
  if (form.password.trim()) payload.password = form.password
  // create 的 poolIds 可选：空集合不携带，保持既有载荷形状。
  const poolIds = normalizeProxyPoolIds(form.poolIds)
  if (poolIds.length) payload.poolIds = poolIds
  return payload
}

export function buildProxyPatchPayload(baseline: ProxyFormState, current: ProxyFormState): Record<string, unknown> {
  const payload: Record<string, unknown> = {}
  if (baseline.name.trim() !== current.name.trim()) payload.name = current.name.trim()
  if (normalizedNullableText(baseline.description) !== normalizedNullableText(current.description)) {
    payload.description = normalizedNullableText(current.description)
  }
  if (baseline.type !== current.type) payload.type = current.type
  if (baseline.host.trim() !== current.host.trim()) payload.host = current.host.trim()
  if (baseline.port !== current.port) payload.port = current.port
  if (normalizedNullableText(baseline.username) !== normalizedNullableText(current.username)) {
    payload.username = normalizedNullableText(current.username)
  }
  if (baseline.enabled !== current.enabled) payload.enabled = current.enabled
  if (current.password.trim()) payload.password = current.password
  // poolIds 三态：无差量不提交；差量（含 [] 解除全部）提交目标集合完整替换。
  if (!sameProxyPoolIds(baseline.poolIds, current.poolIds)) {
    payload.poolIds = normalizeProxyPoolIds(current.poolIds)
  }
  return payload
}

export function hasProxyPatchChanges(baseline: ProxyFormState, current: ProxyFormState): boolean {
  return Object.keys(buildProxyPatchPayload(baseline, current)).length > 0
}

export function applyProxyMutation(item: ProxyProfileSummary, mutation: ProxyProfileMutationResult): ProxyProfileSummary {
  const values = mutation.values ?? {}
  return {
    ...item,
    ...(values.name !== undefined ? { name: values.name } : {}),
    ...(values.description !== undefined ? { description: values.description ?? undefined } : {}),
    ...(values.type !== undefined ? { type: values.type } : {}),
    ...(values.host !== undefined ? { host: values.host } : {}),
    ...(values.port !== undefined ? { port: values.port } : {}),
    ...(values.username !== undefined ? { username: values.username ?? undefined } : {}),
    ...(values.enabled !== undefined ? { enabled: values.enabled } : {}),
    ...(values.testStatus !== undefined ? { testStatus: values.testStatus } : {}),
    ...(values.latencyMs !== undefined ? { latencyMs: values.latencyMs ?? undefined } : {}),
    ...(values.outboundIp !== undefined ? { outboundIp: values.outboundIp ?? undefined } : {}),
    ...(values.outboundRegion !== undefined ? { outboundRegion: values.outboundRegion ?? undefined } : {}),
    ...(values.lastTestMessage !== undefined ? { lastTestMessage: values.lastTestMessage ?? undefined } : {}),
    ...(values.lastTestedAt !== undefined ? { lastTestedAt: values.lastTestedAt ?? undefined } : {}),
    // PATCH 响应两分支均带 pools/updatedAt：直接以响应覆盖列表行归属摘要。
    ...(mutation.pools !== undefined ? { pools: mutation.pools } : {}),
    updatedAt: mutation.updatedAt
  }
}

export interface ProxyMutationListState {
  keyword: string
  page: number
  pageSize: number
  total: number
  accumulated: boolean
}

export function reconcileProxyMutationList(
  items: ProxyProfileSummary[],
  mutation: ProxyProfileMutationResult,
  state: ProxyMutationListState
): { items: ProxyProfileSummary[]; total: number } {
  const current = items.find((item) => item.id === mutation.id)
  if (!current) return { items, total: state.total }
  const merged = applyProxyMutation(current, mutation)
  const search = state.keyword.trim()
  if (search && !merged.name.startsWith(search)) {
    const remaining = items.filter((item) => item.id !== mutation.id)
    return { items: remaining, total: Math.max(0, state.total - 1) }
  }
  // changed=false（或仅响应 pools/updatedAt 回执）时行未推进 updated_at，
  // 不得按排序契约移动到首位或从后续页误移除，仅原位替换响应字段。
  if (merged.updatedAt === current.updatedAt) {
    return {
      items: items.map((item) => item.id === mutation.id ? merged : item),
      total: state.total
    }
  }
  const remaining = items.filter((item) => item.id !== mutation.id)
  if (state.page !== 1 && !state.accumulated) {
    return { items: remaining, total: state.total }
  }
  const reordered = [merged, ...remaining]
  return {
    items: state.accumulated ? reordered : reordered.slice(0, state.pageSize),
    total: state.total
  }
}

export function reconcileCreatedProxyList(
  items: ProxyProfileSummary[],
  created: ProxyProfileSummary,
  state: ProxyMutationListState
): { items: ProxyProfileSummary[]; total: number } | undefined {
  const search = state.keyword.trim()
  if (search && !created.name.startsWith(search)) return undefined
  if (state.page !== 1 && !state.accumulated) return undefined
  const reordered = [created, ...items.filter((item) => item.id !== created.id)]
  return {
    items: state.accumulated ? reordered : reordered.slice(0, state.pageSize),
    total: state.total + 1
  }
}

function normalizedNullableText(value: string): string | null {
  const text = value.trim()
  return text || null
}

function normalizeProxyPoolIds(values: readonly string[] | undefined): string[] {
  return [...new Set((values ?? [])
    .map((value) => value.trim())
    .filter(Boolean))]
    .sort()
}

function sameProxyPoolIds(left: readonly string[] | undefined, right: readonly string[] | undefined): boolean {
  const leftIds = normalizeProxyPoolIds(left)
  const rightIds = normalizeProxyPoolIds(right)
  if (leftIds.length !== rightIds.length) return false
  return leftIds.every((value, index) => value === rightIds[index])
}
