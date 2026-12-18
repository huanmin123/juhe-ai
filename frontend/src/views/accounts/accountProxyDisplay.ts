import { PROXY_POOL_MISSING_LABEL, rememberProxyPoolLabel } from '@/shared/proxyLabelCache'
import type { AccountListItem } from '@/types/domain'

/** 账户列表代理展示四态（代理池设计 §8.5/§9.3）：normal / pending（待分配或待切换）/ error（无可用成员）。 */
export type AccountProxyPresentationTone = 'normal' | 'pending' | 'error'

export interface AccountProxyPresentation {
  /** 账户只绑代理池；保留 kind 兼容既有展示调用方。 */
  kind: 'pool'
  /** 列表/移动端 tag 主文案；undefined 表示不使用代理（直连）。 */
  text?: string
  tooltip: string
  tone: AccountProxyPresentationTone
  unavailable: boolean
  /** 池绑定但池名缺失（已删除或当前不可见）：保留「代理池已删除或不可见」占位提示。 */
  unknown?: boolean
}

const POOL_NO_MEMBER_TEXT = '无可用成员'

function accountHasPoolBinding(account: AccountListItem): boolean {
  return account.proxyTargetType === 'pool' || Boolean(account.proxyPoolId)
}

/**
 * 池绑定展示规则（§9.3）：
 * - 有租约成员且成员可用：`池名 · 成员名`（normal）；
 * - 无租约且池有可分配成员：`池名 · 待分配`（pending，proxyProfileUnavailable=false）；
 * - 有租约但成员不可用且仍有可分配：`池名 · 当前成员不可用（待切换）`（pending）；
 * - 池停用或无任何可分配成员（或成员不可用且无替代）：`池名 · 无可用成员`（error，标红）；
 * - 池名缺失（池已删除或不可见）：使用统一占位「代理池已删除或不可见」，不展示裸池 ID。
 * 用 proxyPoolAssignableMemberCount + 租约成员可用性区分，不只靠 proxyProfileUnavailable。
 */
export function accountProxyPresentation(account: AccountListItem): AccountProxyPresentation {
  if (accountHasPoolBinding(account)) {
    return poolPresentation(account)
  }
  return { kind: 'pool', tooltip: '', tone: 'normal', unavailable: false }
}

function poolPresentation(account: AccountListItem): AccountProxyPresentation {
  const rawPoolName = account.proxyPoolName?.trim()
  const poolName = rawPoolName || PROXY_POOL_MISSING_LABEL
  const missingPoolName = !rawPoolName
  const assignableCount = account.proxyPoolAssignableMemberCount
  const assignable = assignableCount ?? 0
  const poolDisabled = account.proxyPoolEnabled === false
  const hasMember = Boolean(account.proxyMemberProfileId)
  const memberUnavailable = hasMember
    && (account.proxyMemberProfileEnabled === false || account.proxyProfileUnavailable === true)
  const unavailable = account.proxyProfileUnavailable === true || poolDisabled
  const baseTooltip = account.proxyProfileErrorMessage?.trim()

  // 无租约且池有可分配成员：待分配（下次请求解析时分配）。
  if (!hasMember && !unavailable && assignable > 0) {
    return {
      kind: 'pool',
      text: `${poolName} · 待分配`,
      tooltip: baseTooltip || '代理池尚未分配成员：下次请求解析时自动分配。',
      tone: 'pending',
      unavailable: false,
      ...(missingPoolName ? { unknown: true } : {})
    }
  }
  // 有租约成员但成员不可用，池内仍有可分配成员：待切换（下次请求重新分配）。
  if (hasMember && memberUnavailable && assignable > 0 && !poolDisabled) {
    const memberName = account.proxyMemberProfileName ?? account.proxyMemberProfileId ?? ''
    return {
      kind: 'pool',
      text: `${poolName} · 当前成员不可用（待切换）`,
      tooltip: baseTooltip || `当前成员 ${memberName} 不可用：下次请求会在池内重新分配（还有 ${assignable} 个可分配成员）。`,
      tone: 'pending',
      unavailable: true,
      ...(missingPoolName ? { unknown: true } : {})
    }
  }
  // 池停用、无任何可分配成员（显式计数 0），或成员不可用且无替代：无可用成员（标红）。
  // 父行（family）契约不投影 assignable/member 字段（undefined），按池名正常展示。
  if (unavailable || memberUnavailable || (!hasMember && assignableCount === 0)) {
    return {
      kind: 'pool',
      text: `${poolName} · ${POOL_NO_MEMBER_TEXT}`,
      tooltip: baseTooltip || (poolDisabled
        ? '代理池已停用：请启用代理池或改绑其他代理池。'
        : '代理池没有可分配成员：请先在代理池中添加并启用成员。'),
      tone: 'error',
      unavailable: true,
      ...(missingPoolName ? { unknown: true } : {})
    }
  }
  // 正常：池名 · 成员名（成员健康；即使其余成员不可分配，当前租约仍有效）。
  const memberName = account.proxyMemberProfileName ?? account.proxyMemberProfileId ?? ''
  return {
    kind: 'pool',
    text: memberName ? `${poolName} · ${memberName}` : poolName,
    tooltip: baseTooltip || memberTooltip(poolName, memberName, assignable, account.proxyMemberProfileType),
    tone: 'normal',
    unavailable: false,
    ...(missingPoolName ? { unknown: true } : {})
  }
}

function memberTooltip(poolName: string, memberName: string, assignable: number, memberType?: string): string {
  const parts = [
    memberName && memberType ? `${memberName}（${memberType}）` : memberName || '',
    `代理池：${poolName}，剩余可分配成员 ${assignable} 个`
  ].filter(Boolean)
  return parts.join('\n')
}

/**
 * 打开编辑弹窗前用列表行的代理池展示字段回填池标签缓存（代理池设计 §9.2）。
 *
 * 代理池候选按需加载（页面初始化不预取），冷会话直接打开编辑时下拉没有候选：
 * 列表行/详情返回的 `proxyPoolId` + `proxyPoolName` 先回填纯池名，ProxySelect
 * 按缓存注入选中项，避免首次打开显示原始池 ID；候选加载后由
 * `proxyPoolOptionLabel` 的完整格式（N 个成员，M 个可分配）替换。
 * 池名缺失（池已删除或当前不可见）不写入缓存，避免展示脏名称。
 */
export function rememberAccountProxyLabel(account: AccountListItem): void {
  if (account.proxyPoolId && account.proxyPoolName?.trim()) {
    rememberProxyPoolLabel(account.proxyPoolId, account.proxyPoolName.trim())
  }
}