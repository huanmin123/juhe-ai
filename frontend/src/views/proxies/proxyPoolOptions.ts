import { onBeforeUnmount, reactive, ref } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import { extractApiErrorMessage } from '@/shared/apiError'
import { proxyPoolOptionLabel } from '@/shared/proxyLabelCache'
import type { ProxyPoolOptionSummary, ProxyProfilePoolSummary } from '@/types/domain'
import { PROXY_POOL_MISSING_LABEL, proxyPoolBindingLabel } from './proxyDisplay'

export interface ProxyPoolSelectOption {
  label: string
  value: string
}

/**
 * 代理表单「所属代理池」多选项（D2）：
 * 选项 = options 主窗口（启用池，按名称搜索）∪ 当前已选池（列表行 pools，含停用池）。
 * 已选项从行/已加载候选回填，不受 selectedPoolIds 上限截断。
 */
export function buildProxyPoolSelectOptions(input: {
  selectedIds: readonly string[]
  loaded: readonly ProxyPoolOptionSummary[]
  known: ReadonlyMap<string, ProxyPoolOptionSummary>
  selectedPools: readonly ProxyProfilePoolSummary[]
}): ProxyPoolSelectOption[] {
  const output: ProxyPoolSelectOption[] = []
  const seen = new Set<string>()
  for (const pool of input.loaded) {
    const id = pool.id?.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    output.push({ label: proxyPoolOptionLabel(pool), value: id })
  }
  const selectedPoolsById = new Map(input.selectedPools.map((pool) => [pool.id, pool]))
  for (const rawId of input.selectedIds) {
    const id = rawId?.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    const known = input.known.get(id)
    if (known) {
      output.push({ label: proxyPoolOptionLabel(known), value: id })
      continue
    }
    const selectedPool = selectedPoolsById.get(id)
    if (selectedPool) {
      output.push({ label: proxyPoolBindingLabel(selectedPool), value: id })
      continue
    }
    output.push({ label: PROXY_POOL_MISSING_LABEL, value: id })
  }
  return output
}

export function useProxyPoolOptions(config: { errorMessage?: string; limit?: number } = {}) {
  const options = ref<ProxyPoolOptionSummary[]>([])
  const loading = ref(false)
  const keyword = ref('')
  const knownPools = reactive(new Map<string, ProxyPoolOptionSummary>())
  const limit = optionLimit(config.limit)
  let requestId = 0
  let searchTimer: ReturnType<typeof setTimeout> | undefined

  async function load(nextKeyword = keyword.value, force = false): Promise<void> {
    keyword.value = nextKeyword
    const requestKeyword = keyword.value.trim() || undefined
    if (!force && loading.value) return
    const currentRequestId = ++requestId
    loading.value = true
    try {
      const items = await api.proxies.options({ keyword: requestKeyword, limit })
      if (currentRequestId !== requestId) return
      const nextOptions = (items ?? []).filter((item): item is ProxyPoolOptionSummary => item.kind === 'pool')
      for (const item of nextOptions) knownPools.set(item.id, item)
      options.value = nextOptions
    } catch (error) {
      if (currentRequestId !== requestId) return
      console.error(error)
      message.error(extractApiErrorMessage(error, config.errorMessage ?? '加载代理池选项失败'))
    } finally {
      if (currentRequestId === requestId) loading.value = false
    }
  }

  function handleDropdown(open: boolean): void {
    if (open) {
      keyword.value = ''
      void load('', true)
      return
    }
    cancelPendingSearch()
  }

  function handleSearch(value: string): void {
    keyword.value = value
    cancelPendingSearch()
    searchTimer = setTimeout(() => {
      searchTimer = undefined
      void load(keyword.value, true)
    }, 250)
  }

  function reset(): void {
    cancelPendingSearch()
    requestId += 1
    keyword.value = ''
    loading.value = false
    options.value = []
  }

  function cancelPendingSearch(): void {
    if (searchTimer) {
      clearTimeout(searchTimer)
      searchTimer = undefined
    }
  }

  onBeforeUnmount(cancelPendingSearch)

  return {
    keyword,
    knownPools,
    loading,
    options,
    handleDropdown,
    handleSearch,
    load,
    reset
  }
}

function optionLimit(value?: number): number {
  const limit = Number(value ?? 50)
  return Number.isFinite(limit) ? Math.min(50, Math.max(1, Math.trunc(limit))) : 50
}