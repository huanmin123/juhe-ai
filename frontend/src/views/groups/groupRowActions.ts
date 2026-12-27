import type { RowActionItem } from '@/components/rowActions'
import type { GroupListItem, GroupSummary } from '@/types/domain'

type GroupRow = GroupListItem | GroupSummary

export function isAuthorizedGroup(group: GroupRow): boolean {
  return group.accessType === 'authorized'
}

export function canEditGroup(group: GroupRow): boolean {
  return group.canEdit ?? (!group.isDefault && ('permissions' in group ? group.permissions?.canEdit !== false : true))
}

export function canDeleteGroup(group: GroupRow): boolean {
  return group.canDelete ?? (!group.isDefault && ('permissions' in group ? group.permissions?.canDelete !== false : true))
}

export function groupRowActions(group: GroupRow): RowActionItem[] {
  const actions: RowActionItem[] = []
  if (isAuthorizedGroup(group)) {
    // 授权分组行（revision 33）：退订（归还）入口已退役，停用/启用统一在授权中心，
    // 行内仅保留编辑。
    if (canEditGroup(group)) {
      actions.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
    }
    return actions
  }
  if (canEditGroup(group)) {
    actions.push({ key: 'edit', label: '编辑', icon: 'edit', tone: 'primary' })
  }
  if (group.groupKind === 'super' && canEditGroup(group)) {
    actions.push({ key: 'members', label: '成员', icon: 'members', tone: 'primary' })
  }
  if (group.groupKind === 'standard' && group.accessType === 'owner') {
    actions.push({ key: 'model-recovery', label: '模型恢复', icon: 'restore', tone: 'info' })
  }
  if (canDeleteGroup(group)) {
    actions.push(deleteGroupAction(group))
  }
  return actions
}

function deleteGroupAction(group: GroupRow): RowActionItem {
  return {
    key: 'delete',
    label: '删除',
    icon: 'delete',
    tone: 'danger',
    confirmTitle: `确认删除分组 ${group.name}？`,
    confirmOkText: '删除'
  }
}
