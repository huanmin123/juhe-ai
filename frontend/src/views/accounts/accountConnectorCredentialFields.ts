import type {
  ConnectorCredentialCondition,
  ConnectorCredentialField,
  ConnectorCredentialOption,
  ConnectorOption
} from '@/api/domains/connectorOptions'
import { api } from '@/api/client'
import { connectionPresetCodeForProfile } from '@/shared/providerProtocol'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'

// 连接器凭据规则读取与判定（自定义模型与模型映射设计 §304）：
// connector-options 是凭据字段键/标签/输入类型/必填/敏感以及条件必填
// （requiredWhen）与枚举取值（options/defaultValue）的唯一来源。表单只按
// 本模块判定，不再维护 oauthType→tier 枚举或“项目 ID 何时必填”的第二份常量。

const connectorOptionsCache = new Map<string, Promise<ConnectorOption[]>>()

export function loadConnectorOptions(domain: AccountCapabilityDomain): Promise<ConnectorOption[]> {
  const cached = connectorOptionsCache.get(domain)
  if (cached) return cached
  const request = api.connectorOptions.list(domain).catch((error) => {
    // 失败不缓存，下一次打开表单可重试。
    connectorOptionsCache.delete(domain)
    throw error
  })
  connectorOptionsCache.set(domain, request)
  return request
}

/** 测试或会话切换后清空投影缓存（只含只读元数据）。 */
export function resetConnectorOptionsCache(): void {
  connectorOptionsCache.clear()
}

export interface ConnectorIdentity {
  vendorCode: string
  accountType: string
  oauthType?: string
  /** 协议档案 id（profile_*）或连接 preset code；空串按 vendor/account/oauth 唯一匹配。 */
  profileId?: string
}

export function connectorOptionForIdentity(
  options: ConnectorOption[],
  identity: ConnectorIdentity
): ConnectorOption | undefined {
  const vendorCode = identity.vendorCode.trim()
  const accountType = identity.accountType.trim()
  const oauthType = (identity.oauthType ?? '').trim()
  const profileId = (identity.profileId ?? '').trim()
  const preset = profileId ? (connectionPresetCodeForProfile(profileId) ?? profileId) : ''
  const candidates = options.filter((option) => (
    option.vendorCode === vendorCode
    && option.accountType === accountType
    && option.oauthType === oauthType
  ))
  if (!preset) return candidates[0]
  return candidates.find((option) => option.protocolProfileId === preset)
}

export function connectorCredentialField(
  fields: ConnectorCredentialField[],
  key: string
): ConnectorCredentialField | undefined {
  return fields.find((field) => field.key === key)
}

/**
 * 条件必填判定：`required` 是无条件必填；`requiredWhen` 内多个条件为 AND，
 * 每个条件自身 values 为 OR。条件引用的上下文键目前为 oauthType / oauthMode。
 */
export function connectorCredentialFieldRequired(
  field: ConnectorCredentialField | undefined,
  context: Record<string, string | undefined>
): boolean {
  if (!field) return false
  if (field.required) return true
  const conditions: ConnectorCredentialCondition[] = field.requiredWhen ?? []
  if (conditions.length === 0) return false
  return conditions.every((condition) => condition.values.includes(context[condition.field] ?? ''))
}

export function connectorCredentialOptions(
  field: ConnectorCredentialField | undefined
): ConnectorCredentialOption[] {
  return field?.options ?? []
}

export function connectorCredentialDefaultValue(field: ConnectorCredentialField | undefined): string {
  return field?.defaultValue || field?.options?.[0]?.value || ''
}
