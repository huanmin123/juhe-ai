import { providerDisplayName } from '@/shared/providerDisplay'
import type { AccountProtocolFamily, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import { profileSupportsCapabilityDomain } from './accountCapabilityDomains'

type ProviderDisplaySource = Pick<ProviderDefinition, 'code' | 'name'>

export interface AccountProtocolChoice {
  /** 选择值 = registry 连接 preset（前端身份；提交发 protocolFamily，chat 域另有 protocolFace）。 */
  value: string
  protocolFamily: AccountProtocolFamily
  providerCode: string
  providerProtocolProfileId: string
  label: string
}

interface AccountEditModalTitleOptions {
  cloningSourceId?: string
  /** 五域厂商原生协议全名（如「火山引擎 · 豆包语音」）；通用中转不传。 */
  domainProtocolLabel?: string
  editingAuthorizedAccount: boolean
  editingId?: string
  editingSystemAccountLabel?: string
  providerCode?: string
  providers: ProviderDisplaySource[]
  targetSystemAccountLabel?: string
}

export function accountEditProviderName(providerCode: string | undefined, providers: ProviderDisplaySource[]): string {
  return providerDisplayName(providerCode, providers)
}

export function accountEditCreateModalTitle(baseTitle: string, targetLabel?: string): string {
  return targetLabel ? `${baseTitle}（${targetLabel}）` : baseTitle
}

export function accountEditEditingModalTitle(baseTitle: string, accountLabel?: string): string {
  return accountLabel ? `${baseTitle}（系统账户：${accountLabel}）` : baseTitle
}

/**
 * 可选档案：按 vendor 的协议档案与当前能力域过滤（同一能力域下可有多个档案，
 * 档案名 = 厂商 · 协议全名）；选项只来自 connector-options 投影
 * （`capabilityDomains`），前端不维护第二份清单。
 */
export function accountProtocolChoicesForProvider(
  provider: ProviderDefinition | undefined,
  capabilityDomain: AccountCapabilityDomain
): AccountProtocolChoice[] {
  if (!provider) return []
  return provider.protocolProfiles
    .filter((profile) => profile.enabled && profileSupportsCapabilityDomain(profile, capabilityDomain))
    .map((profile) => accountProtocolChoice(profile, provider))
}

function accountProtocolChoice(
  profile: ProviderProtocolProfileDefinition,
  provider: ProviderDefinition
): AccountProtocolChoice {
  return {
    value: profile.id,
    protocolFamily: profile.protocolFamily,
    providerCode: provider.code,
    providerProtocolProfileId: profile.id,
    // 档案显示名由 registry 投影（厂商 · 协议全名，如 GPT · Chat Completions）。
    label: profile.name
  }
}

/** 新建表单标题：供应商 + 账户，不再带协议段（协议在检查模型右侧选择）。 */
export function accountEditModalTitle(options: AccountEditModalTitleOptions): string {
  if (options.editingAuthorizedAccount) {
    return accountEditEditingModalTitle('授权账户详情', options.editingSystemAccountLabel)
  }
  if (options.editingId) {
    return accountEditEditingModalTitle('编辑账户', options.editingSystemAccountLabel)
  }
  if (options.cloningSourceId) return '克隆账户'
  const domainProtocolLabel = options.domainProtocolLabel?.trim()
  if (domainProtocolLabel) {
    return accountEditCreateModalTitle(`添加 ${domainProtocolLabel} 账户`, options.targetSystemAccountLabel)
  }
  if (!options.providerCode) {
    return accountEditCreateModalTitle('添加账户', options.targetSystemAccountLabel)
  }
  return accountEditCreateModalTitle(
    `添加 ${accountEditProviderName(options.providerCode, options.providers)} 账户`,
    options.targetSystemAccountLabel
  )
}
