import { providerDisplayName } from '@/shared/providerDisplay'
import type { AccountProtocolFamily, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import { profileSupportsCapabilityDomain } from './accountCapabilityDomains'

type ProviderDisplaySource = Pick<ProviderDefinition, 'code' | 'name'>

/** 协议族展示名（静态协议名；一个厂商一个能力域通常只有一个可选协议）。 */
const PROTOCOL_FAMILY_LABELS: Record<AccountProtocolFamily, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  gemini: 'Gemini',
  media: '媒体'
}

export interface AccountProtocolChoice {
  /** 选择值 = registry 连接 preset（前端身份；提交只发 protocolFamily）。 */
  value: string
  protocolFamily: AccountProtocolFamily
  providerCode: string
  providerProtocolProfileId: string
  label: string
  description: string
  tag: string
}

interface AccountEditModalTitleOptions {
  cloningSourceId?: string
  editingAuthorizedAccount: boolean
  editingId?: string
  editingSystemAccountLabel?: string
  providerCode?: string
  providerProtocolProfileId?: string
  protocolFamily?: AccountProtocolFamily
  providers: ProviderDisplaySource[]
  targetSystemAccountLabel?: string
  protocolTitle?: string
}

export function accountProtocolFamilyText(family: AccountProtocolFamily): string {
  return PROTOCOL_FAMILY_LABELS[family] ?? family
}

export function accountEditProviderName(providerCode: string | undefined, providers: ProviderDisplaySource[]): string {
  return providerDisplayName(providerCode, providers)
}

export function accountEditProtocolTitle(providerCode: string, family: AccountProtocolFamily, providers: ProviderDisplaySource[]): string {
  return `${accountEditProviderName(providerCode, providers)} ${accountProtocolFamilyText(family)}`
}

export function accountEditCreateModalTitle(baseTitle: string, targetLabel?: string): string {
  return targetLabel ? `${baseTitle}（${targetLabel}）` : baseTitle
}

export function accountEditEditingModalTitle(baseTitle: string, accountLabel?: string): string {
  return accountLabel ? `${baseTitle}（系统账户：${accountLabel}）` : baseTitle
}

/**
 * 可选协议：按 vendor 的协议档案与当前能力域过滤。一个厂商在一个能力域下通常
 * 只有一个可选协议；选项只来自 connector-options 投影（`protocolFamily` +
 * `capabilityDomains`），前端不维护第二份清单。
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
  const family = profile.protocolFamily
  return {
    value: profile.id,
    protocolFamily: family,
    providerCode: provider.code,
    providerProtocolProfileId: profile.id,
    label: accountEditProtocolTitle(provider.code, family, [provider]),
    description: profile.capabilityDomains?.length
      ? `可用能力域：${profile.capabilityDomains.join(' / ')}`
      : '端点形态由连接器注册表自动派生',
    tag: accountProtocolFamilyText(family)
  }
}

/** 新建表单标题：已选协议时标题带静态协议名，不重复供应商前缀。 */
export function accountEditModalTitle(options: AccountEditModalTitleOptions): string {
  if (options.editingAuthorizedAccount) {
    return accountEditEditingModalTitle('授权账户详情', options.editingSystemAccountLabel)
  }
  if (options.editingId) {
    return accountEditEditingModalTitle('编辑账户', options.editingSystemAccountLabel)
  }
  if (options.cloningSourceId) return '克隆账户'
  if (!options.providerCode) {
    return accountEditCreateModalTitle('添加账户', options.targetSystemAccountLabel)
  }
  if (!options.protocolFamily) {
    return accountEditCreateModalTitle(`添加 ${accountEditProviderName(options.providerCode, options.providers)} 账户`, options.targetSystemAccountLabel)
  }
  return accountEditCreateModalTitle(
    `添加 ${options.protocolTitle || accountEditProtocolTitle(options.providerCode, options.protocolFamily, options.providers)} 账户`,
    options.targetSystemAccountLabel
  )
}
