import type { RowActionItem } from '@/components/rowActions'
import type { AccountListItem } from '@/types/domain'
import type { AccountMenuItem } from './accountActionTypes'
import { accountDisplayName } from './accountBasicFormatters'
import { accountRemovalNotice } from './accountRemovalMessages'
import { isAuthorizationInstanceAccount, isAuthorizedAccount } from './accountFormatters'
import { accountMenuItemsWithClone } from './accountRules'

export type AccountRowActionOptions = {
  account: AccountListItem
  canClone: boolean
  canDelete: boolean
  canEdit: boolean
  /** 父子账户父行：成员/编辑保留在操作列，删除与族级操作合并进“更多”。 */
  family?: boolean
  groupName?: string
  menuItems: AccountMenuItem[]
}

export function buildAccountRowActions(options: AccountRowActionOptions): RowActionItem[] {
  const { account } = options
  // 授权只读行两类（T229）：授权接收方视图 accessType='authorized'；管理视图
  // 实例行 accessType 非 'authorized'，按实例标记字段识别。两类行后端
  // edit-basic 凭据面均 403、advanced 不下发凭据：入口语义是详情而非编辑，
  // 弹窗复用编辑表单以只读形态呈现。
  if (isAuthorizedAccount(account) || isAuthorizationInstanceAccount(account)) {
    const authorizedList: RowActionItem[] = []
    if (options.canEdit) {
      authorizedList.push({ key: 'detail', label: '详情', icon: 'detail', tone: 'primary' })
    }
    return authorizedList
  }

  const list: RowActionItem[] = []
  if (options.family) {
    list.push({ key: 'members', label: '成员', icon: 'members', tone: 'info' })
    if (options.canEdit) {
      list.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
    }
    return list
  }
  if (options.canEdit) {
    list.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
  }
  if (options.canDelete) {
    list.push({
      key: 'delete',
      label: '删除',
      icon: 'delete',
      tone: 'danger',
      confirmTitle: `确认删除账户 ${accountDisplayName(account)}？${accountRemovalNotice}`,
      confirmOkText: '删除'
    })
  }
  return list
}

// 整族删除由页面级 handleAccountDelete 统一确认（含父账户 + 成员数），
// 行操作层不再重复弹一次确认框。
function buildFamilyDeleteAction(): RowActionItem {
  return {
    key: 'delete',
    label: '删除整族',
    icon: 'delete',
    tone: 'danger'
  }
}

export function buildAccountMoreActions(options: AccountRowActionOptions): RowActionItem[] {
  if (options.family) {
    return [
      ...options.menuItems,
      ...(options.canDelete ? [buildFamilyDeleteAction()] : [])
    ]
  }
  return accountMenuItemsWithClone(
    options.menuItems,
    !isAuthorizedAccount(options.account) && !isAuthorizationInstanceAccount(options.account) && options.canClone
  )
}
