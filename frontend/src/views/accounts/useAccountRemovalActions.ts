import type { ComputedRef, Ref } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import type { AccountListItem } from '@/types/domain'
import { accountOperationScopeParams, type AccountScopeParams } from './accountOperationScope'
import { accountBatchConcurrency, runWithConcurrency } from './accountBatchExecution'
import { accountHistoryNotice } from './accountRemovalMessages'
import { canBatchDeleteAccount, isFamilyAccount } from './accountRules'

interface UseAccountRemovalActionsOptions {
  accountById: ComputedRef<Map<string, AccountListItem>>
  accounts: Ref<AccountListItem[]>
  accountScopeParams: ComputedRef<AccountScopeParams>
  clearSelection: () => void
  extractApiErrorMessage: (error: unknown, fallback: string) => string
  isManagementView: ComputedRef<boolean>
  loadData: (options?: { quiet?: boolean }) => Promise<void>
  pruneSelection: (selectableAccountIds: Set<string>) => void
  removeLoadedAccount: (accountId: string) => boolean
  /** 单账户删除成功后的页面钩子（成员页用它刷新成员列表与父行聚合）。 */
  onAccountRemoved?: (accountId: string) => Promise<void> | void
}

export function useAccountRemovalActions(options: UseAccountRemovalActionsOptions) {
  async function removeLoadedRemovedAccount(id: string): Promise<void> {
    options.removeLoadedAccount(id)
    options.pruneSelection(new Set(options.accounts.value.map((account) => account.id)))
    void options.loadData({ quiet: true })
  }

  async function removeAccount(id: string): Promise<void> {
    const account = options.accountById.value.get(id)
    if (account?.accessType === 'authorized') {
      message.warning('授权账户不支持删除，授权到期或被收回后自动移除')
      return
    }
    try {
      if (options.isManagementView.value) {
        await api.accounts.delete(id, options.accountScopeParams.value)
      } else {
        await api.myAccounts.delete(id)
      }
      await removeLoadedRemovedAccount(id)
      await options.onAccountRemoved?.(id)
      message.success(`账户已删除，${accountHistoryNotice}`)
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '删除账户失败'))
    }
  }

  async function batchDeleteSelected(sourceAccounts: AccountListItem[]): Promise<void> {
    const selected = sourceAccounts.filter(canBatchDeleteAccount)
    if (!selected.length) {
      message.warning('所选账户里没有可删除的自有账户')
      return
    }
    if (selected.length !== sourceAccounts.length) {
      message.warning('已跳过授权账户或无权删除的账户')
    }
    const hide = message.loading(`正在批量删除账户（${selected.length} 个）...`, 0)
    try {
      const results = await runWithConcurrency(selected, accountBatchConcurrency, async (account): Promise<unknown> => {
        if (options.isManagementView.value) {
          // 父行整族删除走族级端点，普通账户仍走单账户删除。
          return isFamilyAccount(account)
            ? await api.accounts.deleteFamily(account.id, accountOperationScopeParams(account, options.accountScopeParams.value))
            : await api.accounts.delete(account.id, accountOperationScopeParams(account, options.accountScopeParams.value))
        }
        return await api.myAccounts.delete(account.id)
      })
      const failedCount = results.filter((result) => result.status === 'rejected').length
      if (failedCount === 0) {
        message.success(`账户已批量删除，${accountHistoryNotice}`)
        options.clearSelection()
      } else {
        message.warning(`账户批量删除已执行，成功 ${selected.length - failedCount} 个，失败 ${failedCount} 个`)
      }
      await options.loadData()
    } catch (error) {
      console.error(error)
      message.error('批量删除账户失败')
    } finally {
      hide()
    }
  }

  return {
    batchDeleteSelected,
    removeAccount
  }
}
