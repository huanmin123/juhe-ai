import {
  rememberSelectOption,
  selectLabelForValue,
  type SelectOption
} from './selectLabelCache'
import type { ProxyPoolOptionSummary } from '@/types/domain'

export type { SelectOption } from './selectLabelCache'

export const PROXY_POOL_MISSING_LABEL = '代理池已删除或不可见'

export interface ProxyPoolSelection {
  id: string
  name: string
}

export interface ProxyPoolOptionLike {
  id: string
  name: string
  enabled?: boolean
  memberCount?: number
  assignableMemberCount?: number
}

// 池标签独立缓存键（代理池设计 §9.5）：账户只绑代理池，不再存在 profile 标签缓存。
const proxyPoolCacheKey = 'proxyPools'

export function proxyPoolOptionLabel(pool: ProxyPoolOptionLike | ProxyPoolOptionSummary): string {
  const memberCount = pool.memberCount ?? 0
  const assignableCount = pool.assignableMemberCount ?? 0
  const base = `${pool.name}（${memberCount} 个成员，${assignableCount} 个可分配）`
  if (pool.enabled === false) return `${base}，已停用`
  if (memberCount === 0) return `${base}，无成员`
  if (assignableCount === 0) return `${base}，无可分配成员`
  return base
}

export function rememberProxyPoolLabels(pools: ProxyPoolOptionLike[]): void {
  for (const pool of pools) {
    rememberProxyPoolLabel(pool.id, proxyPoolOptionLabel(pool))
  }
}

export function rememberProxyPoolLabel(id: string | undefined, name: string | undefined): void {
  rememberSelectOption(proxyPoolCacheKey, id, name)
}

export function rememberProxyPoolSelection(selection: ProxyPoolSelection | undefined): void {
  rememberProxyPoolLabel(selection?.id, selection?.name)
}

export function proxyPoolLabelForId(id: string | undefined): string | undefined {
  return selectLabelForValue(proxyPoolCacheKey, id)
}

export function proxyPoolSelectionForId(
  id: string | undefined,
  pools: ProxyPoolOptionLike[] = [],
  options: SelectOption[] = []
): ProxyPoolSelection | undefined {
  const normalizedId = id?.trim()
  if (!normalizedId) return undefined
  const pool = pools.find((item) => item.id === normalizedId)
  if (pool?.name?.trim()) return { id: normalizedId, name: proxyPoolOptionLabel(pool) }
  const option = options.find((item) => item.value === normalizedId)
  if (option?.label?.trim()) return { id: normalizedId, name: option.label.trim() }
  const cached = proxyPoolLabelForId(normalizedId)
  return cached ? { id: normalizedId, name: cached } : undefined
}