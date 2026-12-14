import { computed, ref, type ComputedRef } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import { extractApiErrorMessage } from '@/shared/apiError'
import type { AccountTagSummary } from '@/types/domain'
import type { AccountScopeParams } from './accountOperationScope'

interface UseAccountFilterTagOptionsConfig {
  accountScopeParams: ComputedRef<AccountScopeParams>
  isManagementView: ComputedRef<boolean>
  /** 当前筛选已选标签 ID：候选加载成功后比对候选，确认已删除的标签同步移除（通用组件规范 §3.5）。 */
  selectedTagIds?: () => string[]
  /** 已选标签经远程确认不存在时回调，页面负责从 tagIds / tagSelections 移除并刷新列表。 */
  onMissingSelectedIds?: (ids: string[]) => void
}

export function useAccountFilterTagOptions(config: UseAccountFilterTagOptionsConfig) {
  const options = ref<AccountTagSummary[]>([])
  const loading = ref(false)
  const scopeKey = ref('')
  let requestToken = 0

  const disabled = computed(() => config.isManagementView.value && !config.accountScopeParams.value?.systemAccountId)

  async function load(force = false): Promise<void> {
    const nextScopeKey = currentScopeKey()
    if (!nextScopeKey) {
      reset()
      return
    }
    if (!force && scopeKey.value === nextScopeKey) return

    const currentRequestToken = ++requestToken
    const scopeParams = config.accountScopeParams.value
    loading.value = true
    try {
      const result = config.isManagementView.value
        ? await api.accounts.tags(scopeParams)
        : await api.myAccounts.tags()
      if (currentRequestToken !== requestToken || currentScopeKey() !== nextScopeKey) return
      options.value = result
      scopeKey.value = nextScopeKey
      pruneMissingSelectedTags(result)
    } catch (error) {
      console.error(error)
      message.error(extractApiErrorMessage(error, '加载账户标签失败'))
    } finally {
      if (currentRequestToken === requestToken) {
        loading.value = false
      }
    }
  }

  // 已选标签在筛选期间被删除后，刷新恢复的旧 ID 不在候选里：同步移除并提示，
  // 避免列表按失效 ID 过滤为空（待办 T356）。加载失败不动已选项。
  function pruneMissingSelectedTags(result: AccountTagSummary[]): void {
    if (!config.onMissingSelectedIds || !config.selectedTagIds) return
    const candidateIds = new Set(result.map((tag) => tag.id))
    const missingIds = [...new Set(config.selectedTagIds()
      .map((id) => id.trim())
      .filter((id) => id && !candidateIds.has(id)))]
    if (!missingIds.length) return
    config.onMissingSelectedIds(missingIds)
    message.warning('已移除不存在的标签，请重新选择')
  }

  function reset(): void {
    requestToken += 1
    options.value = []
    scopeKey.value = ''
    loading.value = false
  }

  function handleDropdown(open: boolean): void {
    if (open) void load()
  }

  function currentScopeKey(): string | undefined {
    if (!config.isManagementView.value) return 'self'
    const systemAccountId = config.accountScopeParams.value?.systemAccountId?.trim()
    return systemAccountId ? `management:${systemAccountId}` : undefined
  }

  return {
    disabled,
    handleDropdown,
    load,
    loading,
    options,
    reset
  }
}
