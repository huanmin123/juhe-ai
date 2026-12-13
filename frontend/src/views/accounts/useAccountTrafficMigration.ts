import { message } from '@/lib/antd'
import { computed, reactive, ref, type ComputedRef } from 'vue'

import { api } from '@/api/client'
import { accountSelectionForId, rememberAccountSelection, type AccountSelection } from '@/shared/accountLabelCache'
import type { AccountListItem, AccountTrafficMigrationMode, AccountTrafficMigrationSourceStatus } from '@/types/domain'
import { trafficMigrationTargetOptions as buildTrafficMigrationTargetOptions } from './accountDerivedState'
import { isAuthorizedAccount } from './accountFormatters'
import { accountOperationScopeParams } from './accountOperationScope'
import {
  authorizedAccountUnavailableText,
  canReceiveTrafficInbound,
  canUseAccountActions,
  canUseAsTrafficMigrationTarget,
  canUseBoundAuthorizedAccount,
  type AccountGroupIdResolver
} from './accountRules'

type ReadonlyValue<T> = {
  readonly value: T
}

interface UseAccountTrafficMigrationOptions {
  accountScopeParams: ComputedRef<{ systemAccountId: string } | undefined>
  accounts: ReadonlyValue<AccountListItem[]>
  extractApiErrorMessage: (error: unknown, fallback: string) => string
  groupIdForAccount: AccountGroupIdResolver
  groupNameForAccount: AccountGroupIdResolver
  isManagementView: ComputedRef<boolean>
  loadData: () => Promise<void>
  /**
   * 按来源覆盖迁移候选账户池（缺省只用 accounts）：返回 undefined 表示沿用 accounts。
   * 目标下拉、默认目标与提交校验共用同一候选池。
   */
  candidateAccountsForSource?: (source: AccountListItem) => AccountListItem[] | undefined
  /**
   * 跨页搜索迁移目标（可选）：按关键字返回同分组可调度独立账户，结果并入候选池。
   * 未提供时仍只使用当前已加载列表。
   */
  searchCandidateAccounts?: (source: AccountListItem, keyword: string) => Promise<AccountListItem[]>
}

export function useAccountTrafficMigration(options: UseAccountTrafficMigrationOptions) {
  const trafficMigrationModalOpen = ref(false)
  const trafficMigrationSaving = ref(false)
  const trafficMigrationSourceAccount = ref<AccountListItem>()
  const trafficMigrationModeState = ref<AccountTrafficMigrationMode>('outbound')
  const trafficMigrationForm = reactive({
    targetAccountId: '',
    targetAccount: undefined as AccountSelection | undefined,
    sourceStatus: 'unchanged' as AccountTrafficMigrationSourceStatus
  })
  const trafficMigrationSearchRows = ref<AccountListItem[]>([])
  const trafficMigrationTargetSearching = ref(false)
  let trafficMigrationSearchSeq = 0
  let trafficMigrationSearchTimer: number | undefined

  const trafficMigrationTargetOptions = computed(() => (
    trafficMigrationTargetOptionsForSource(trafficMigrationSourceAccount.value)
  ))
  const trafficInboundAvailable = computed(() => {
    const account = trafficMigrationSourceAccount.value
    return Boolean(account && canReceiveTrafficInbound(account, options.groupIdForAccount))
  })
  // 迁入是默认方向：目标账户只需自身可调度；迁出不满足时保留原表单。
  // 方向切换仍走同一个「迁移流量」入口，不新增账户菜单按钮。
  const trafficMigrationMode = computed<AccountTrafficMigrationMode>({
    get: () => trafficMigrationModeState.value,
    set: (mode) => {
      if (mode === 'inbound' && !trafficInboundAvailable.value) {
        message.warning('当前账户不满足迁入条件，需正常可调度且已加入启用分组')
        return
      }
      trafficMigrationModeState.value = mode
      if (mode === 'outbound') {
        if (!trafficMigrationForm.targetAccountId) {
          selectDefaultTrafficTarget(trafficMigrationSourceAccount.value)
        }
        if (options.searchCandidateAccounts) void searchTrafficMigrationTargets()
      }
    }
  })

  function candidateAccounts(source?: AccountListItem): AccountListItem[] {
    const base = (source && options.candidateAccountsForSource?.(source)) || options.accounts.value
    if (!trafficMigrationSearchRows.value.length) return base
    const seen = new Set(base.map((account) => account.id))
    return [
      ...base,
      ...trafficMigrationSearchRows.value.filter((account) => !seen.has(account.id))
    ]
  }

  // 跨页搜索结果不在 accounts 里：分组解析回退到搜索行，否则目标会被分组门误过滤。
  function groupIdForMigrationAccount(id: string): string | undefined {
    return trafficMigrationSearchRows.value.find((account) => account.id === id)?.boundGroupId
      ?? options.groupIdForAccount(id)
  }

  function groupNameForMigrationAccount(id: string): string | undefined {
    return trafficMigrationSearchRows.value.find((account) => account.id === id)?.boundGroupName
      ?? options.groupNameForAccount(id)
  }

  function trafficMigrationTargetOptionsForSource(source?: AccountListItem) {
    return buildTrafficMigrationTargetOptions(
      candidateAccounts(source),
      source,
      groupIdForMigrationAccount,
      groupNameForMigrationAccount
    )
  }

  async function searchTrafficMigrationTargets(keyword = ''): Promise<void> {
    const source = trafficMigrationSourceAccount.value
    if (!source || !options.searchCandidateAccounts) return
    const seq = ++trafficMigrationSearchSeq
    trafficMigrationTargetSearching.value = true
    try {
      const rows = await options.searchCandidateAccounts(source, keyword.trim())
      if (seq !== trafficMigrationSearchSeq) return
      trafficMigrationSearchRows.value = rows
    } catch (error) {
      if (seq !== trafficMigrationSearchSeq) return
      console.error(error)
      message.error('目标账户加载失败')
    } finally {
      if (seq === trafficMigrationSearchSeq) trafficMigrationTargetSearching.value = false
    }
  }

  function handleTrafficMigrationTargetSearch(keyword: string): void {
    clearTrafficMigrationSearchTimer()
    trafficMigrationSearchTimer = window.setTimeout(() => {
      trafficMigrationSearchTimer = undefined
      void searchTrafficMigrationTargets(keyword)
    }, 250)
  }

  function clearTrafficMigrationSearchTimer(): void {
    if (trafficMigrationSearchTimer !== undefined) {
      window.clearTimeout(trafficMigrationSearchTimer)
      trafficMigrationSearchTimer = undefined
    }
  }

  function resetTrafficMigrationSearch(): void {
    trafficMigrationSearchSeq += 1
    trafficMigrationSearchRows.value = []
    trafficMigrationTargetSearching.value = false
    clearTrafficMigrationSearchTimer()
  }

  function selectDefaultTrafficTarget(source?: AccountListItem): AccountListItem | undefined {
    if (!source) {
      trafficMigrationForm.targetAccountId = ''
      trafficMigrationForm.targetAccount = undefined
      return undefined
    }
    const candidates = candidateAccounts(source)
    const target = candidates.find((candidate) => (
      canUseAsTrafficMigrationTarget(source, candidate, groupIdForMigrationAccount)
    ))
    trafficMigrationForm.targetAccountId = target?.id ?? ''
    trafficMigrationForm.targetAccount = target ? accountSelectionForId(target.id, candidates, trafficMigrationTargetOptions.value) : undefined
    rememberAccountSelection(trafficMigrationForm.targetAccount)
    return target
  }

  function closeTrafficMigration() {
    trafficMigrationModalOpen.value = false
    trafficMigrationSourceAccount.value = undefined
    trafficMigrationForm.targetAccountId = ''
    trafficMigrationForm.targetAccount = undefined
    resetTrafficMigrationSearch()
  }

  function openTrafficMigration(account: AccountListItem) {
    if (account.status === 'error') {
      message.warning('异常账户除编辑、删除外，只支持测试、异常恢复和停用')
      return
    }
    if (account.status === 'pending_test') {
      message.warning('待检查账户需等待后台健康检查通过后才能参与调度')
      return
    }
    if (!canUseAccountActions(account) && !isAuthorizedAccount(account)) {
      message.warning('授权账户不能迁移流量')
      return
    }
    if (isAuthorizedAccount(account) && !account.boundGroupId) {
      message.warning('请先把授权账户绑定到你的分组')
      return
    }
    if (isAuthorizedAccount(account) && !canUseBoundAuthorizedAccount(account)) {
      message.warning(authorizedAccountUnavailableText(account) ?? '授权账户当前不可用，不能迁移流量')
      return
    }
    trafficMigrationSourceAccount.value = account
    trafficMigrationForm.sourceStatus = 'unchanged'
    trafficMigrationForm.targetAccountId = ''
    trafficMigrationForm.targetAccount = undefined
    resetTrafficMigrationSearch()
    const inbound = canReceiveTrafficInbound(account, options.groupIdForAccount)
    trafficMigrationModeState.value = inbound ? 'inbound' : 'outbound'
    const target = inbound ? undefined : selectDefaultTrafficTarget(account)
    trafficMigrationModalOpen.value = true
    if (!inbound) {
      if (options.searchCandidateAccounts) void searchTrafficMigrationTargets()
      if (!target) {
        message.warning('当前没有可迁移到的同分组可用账户')
      }
    }
  }

  async function saveTrafficMigration() {
    const source = trafficMigrationSourceAccount.value
    if (!source) return
    if (!trafficMigrationForm.targetAccountId) {
      message.warning('请选择目标账户')
      return
    }
    const candidates = candidateAccounts(source)
    const target = candidates.find((account) => account.id === trafficMigrationForm.targetAccountId)
    if (!target || !canUseAsTrafficMigrationTarget(source, target, groupIdForMigrationAccount)) {
      message.warning('请选择同分组内正常可用的目标账户')
      return
    }
    trafficMigrationSaving.value = true
    try {
      const payload = {
        targetAccountId: trafficMigrationForm.targetAccountId,
        sourceStatus: trafficMigrationForm.sourceStatus
      }
      const result = options.isManagementView.value
        ? await api.accounts.migrateTraffic(source.id, payload, accountOperationScopeParams(source, options.accountScopeParams.value))
        : await api.myAccounts.migrateTraffic(source.id, payload)
      const sourceText = isAuthorizedAccount(source) ? '当前授权实例' : '原账户'
      if (result.sourceStatus === 'unchanged') {
        message.success(`已把当前命中${sourceText}的客户端会话迁到 ${result.targetAccount.name}；${sourceText}状态不变，会话迁移 ${result.migratedSessionCount} 个`)
      } else {
        const statusText = result.sourceStatus === 'disabled' ? '停用账户' : '临时不可调用'
        const routeText = isAuthorizedAccount(source) ? '在你的分组内短期优先' : '短期优先'
        message.success(`后续请求将${routeText}切到 ${result.targetAccount.name}，当前连接不中断；${sourceText}已设为${statusText}，会话迁移 ${result.migratedSessionCount} 个`)
      }
      closeTrafficMigration()
      await options.loadData()
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '迁移流量失败'))
    } finally {
      trafficMigrationSaving.value = false
    }
  }

  async function saveTrafficMigrationInbound() {
    const target = trafficMigrationSourceAccount.value
    if (!target) return
    if (!canReceiveTrafficInbound(target, options.groupIdForAccount)) {
      message.warning('当前账户不满足迁入条件，需正常可调度且已加入启用分组')
      return
    }
    trafficMigrationSaving.value = true
    try {
      const result = options.isManagementView.value
        ? await api.accounts.migrateTrafficInbound(target.id, accountOperationScopeParams(target, options.accountScopeParams.value))
        : await api.myAccounts.migrateTrafficInbound(target.id)
      if (result.failedSourceCount > 0) {
        const firstFailure = result.failures?.[0]?.message
        message.warning(`已迁入 ${result.migratedSessionCount} 个会话；${result.failedSourceCount} 个来源账户处理失败${firstFailure ? `：${firstFailure}` : ''}`)
      } else if (result.migratedSessionCount > 0) {
        message.success(`已把 ${result.migratedSessionCount} 个客户端会话改绑到 ${result.targetAccount.name}；其他账户状态不变`)
      } else if (result.sourceAccountCount > 0) {
        message.success(`已检查 ${result.sourceAccountCount} 个同组账户，当前没有已绑定的客户端会话`)
      } else {
        message.success('当前分组内没有其他账户，无需迁入')
      }
      closeTrafficMigration()
      await options.loadData()
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '迁入流量失败'))
    } finally {
      trafficMigrationSaving.value = false
    }
  }

  async function submitTrafficMigration() {
    if (trafficMigrationMode.value === 'inbound') {
      await saveTrafficMigrationInbound()
      return
    }
    await saveTrafficMigration()
  }

  return {
    handleTrafficMigrationTargetSearch,
    openTrafficMigration,
    saveTrafficMigration,
    searchTrafficMigrationTargets,
    submitTrafficMigration,
    trafficInboundAvailable,
    trafficMigrationForm,
    trafficMigrationMode,
    trafficMigrationModalOpen,
    trafficMigrationSaving,
    trafficMigrationSourceAccount,
    trafficMigrationTargetOptions,
    trafficMigrationTargetSearching
  }
}
