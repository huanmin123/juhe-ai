import type { AccountFormModel } from './accountFormTypes'
import {
  normalizedAccountApiKeys,
  normalizedAccountApiKeyWeights
} from './accountCredentials'
import { normalizeFormTagNames } from './accountEditFormPayload'
import { capabilityDomainSupportsDeclaration } from './accountCapabilityDomains'
import { connectionPresetCodeForProfile } from '@/shared/providerProtocol'
import { normalizeSupportedModelInputs } from './accountSupportedModels'
import {
  buildAccountUpdatePayload,
  type AccountSavePayload
} from './accountSavePayload'

export type AccountCredentialsPatch = Record<string, unknown | null>

export type AccountUpdateDelta = Record<string, unknown> & {
  expectedConfigRevision: number
  credentialsPatch?: AccountCredentialsPatch
}

export interface AccountBasicEditSnapshot {
  credentials: Record<string, unknown>
  values: Record<string, unknown>
}

export function buildAccountBasicEditSnapshot(
  form: AccountFormModel,
  currentCredentials: Record<string, unknown> = {}
): AccountBasicEditSnapshot {
  // PATCH 健康检查三件套必须同现（§8）：基础编辑按档案补齐连接 preset，
  // 账户的档案由健康检查连接反向派生，二者一致；模型为空时三件套整体省略。
  const healthCheckModel = form.healthCheckModel.trim()
  const healthCheckConnectionPresetCode = connectionPresetCodeForProfile(form.providerProtocolProfileId)
  const healthCheckTrio = healthCheckModel && healthCheckConnectionPresetCode
    ? {
        healthCheckModel,
        healthCheckEndpointMode: form.healthCheckEndpointMode,
        healthCheckConnectionPresetCode
      }
    : {}
  // T94：基础编辑与创建链同构携带连接集合，改 Base URL / 请求形态时连接域
  // （account_connections，网关实际拨号事实源）随 credentialsPatch 一并同步。
  // 连接 preset 独立于健康检查三件套求值：三件套可整体省略，连接始终存在。
  // 五域退役（AI账户上游接口能力设计 §3）：连接行不写 account_endpoint_modes，
  // 载荷不携带 endpointModes 键。
  const connections = connectionPresetCodeForProfile(form.providerProtocolProfileId) && form.baseUrl.trim()
    ? [{
        connectionPresetCode: connectionPresetCodeForProfile(form.providerProtocolProfileId)!,
        baseUrl: form.baseUrl.trim(),
        ...(capabilityDomainSupportsDeclaration(form.capabilityDomain)
          ? { endpointModes: [...form.supportedEndpointModes] }
          : {}),
        enabled: true
      }]
    : undefined
  const values = compactRecord({
    name: form.name.trim(),
    concurrencyLimit: Math.trunc(Number(form.concurrencyLimit)),
    // RPM 基础编辑快照键（RPM 设计 §6.3）：0 = 不限制；授权实例只读，载荷不带该键。
    rpmLimit: Math.trunc(Number(form.rpmLimit)),
    priority: Math.trunc(Number(form.priority)),
    ...(form.statusSelectionExplicit ? { status: form.status } : {}),
    superPriorityEnabled: form.privilege === 'super_priority',
    fallbackEnabled: form.privilege === 'fallback',
    groupId: form.groupId,
    tags: normalizeFormTagNames(form.tags).sort(),
    supportedModels: normalizeSupportedModelInputs(form.supportedModels)
      .sort((left, right) => `${left.matchMode}\n${left.model}`.localeCompare(`${right.matchMode}\n${right.model}`)),
    ...healthCheckTrio,
    ...(connections ? { connections } : {})
  })
  values.notes = form.notes
  return {
    credentials: buildBasicEditCredentials(form, currentCredentials),
    values
  }
}

export function buildAccountBasicUpdatePatch(
  current: AccountBasicEditSnapshot,
  baseline: AccountBasicEditSnapshot,
  expectedConfigRevision: number
): AccountUpdateDelta | undefined {
  return buildAccountUpdateDelta(
    { ...current.values, credentials: current.credentials },
    { ...baseline.values, credentials: baseline.credentials },
    expectedConfigRevision
  )
}

export function buildAccountAdvancedUpdatePatch(
  current: AccountSavePayload,
  baseline: AccountSavePayload,
  expectedConfigRevision: number,
  statusSelectionExplicit = false
): AccountUpdateDelta | undefined {
  const currentUpdate = buildAccountUpdatePayload(current, statusSelectionExplicit) as Record<string, unknown>
  const delta = buildAccountUpdateDelta(
    currentUpdate,
    buildAccountUpdatePayload(baseline),
    expectedConfigRevision
  )
  if (!delta) return undefined
  // PATCH 健康检查三件套同现同省（§8）：差量命中任一项时补齐其余两项，
  // 否则只发 endpoint mode/model 会被后端 400 拒绝。
  const healthTrioKeys = ['healthCheckConnectionPresetCode', 'healthCheckEndpointMode', 'healthCheckModel'] as const
  const changesHealthTrio = healthTrioKeys.some((key) => delta[key] !== undefined && delta[key] !== null)
  if (changesHealthTrio) {
    for (const key of healthTrioKeys) {
      if (currentUpdate[key] !== undefined) delta[key] = currentUpdate[key]
    }
  }
  return delta
}

function buildAccountUpdateDelta(
  current: Record<string, unknown>,
  baseline: Record<string, unknown>,
  expectedConfigRevision: number
): AccountUpdateDelta | undefined {
  if (!Number.isInteger(expectedConfigRevision) || expectedConfigRevision < 1) {
    throw new Error('账户配置版本无效，请刷新列表后重试')
  }
  const delta: Record<string, unknown> = {}
  for (const key of new Set([...Object.keys(current), ...Object.keys(baseline)])) {
    if (key === 'credentials') continue
    const currentHasKey = hasDefinedOwn(current, key)
    const baselineHasKey = hasDefinedOwn(baseline, key)
    const currentValue = currentHasKey ? current[key] : undefined
    const baselineValue = baselineHasKey ? baseline[key] : undefined
    if (sameValue(currentValue, baselineValue)) continue
    if (key === 'balanceQueryConfig' && !currentHasKey) continue
    // 连接集合只在编辑明确提供时提交：current 缺席（如 OAuth 清空 Base URL）
    // 不得回发 null——后端 connections 全集合替换不接受空集合，会 400。
    if (key === 'connections' && !currentHasKey) continue
    delta[key] = currentHasKey ? currentValue : null
  }

  const credentialsPatch = diffCredentials(
    credentialRecord(current.credentials),
    credentialRecord(baseline.credentials)
  )
  if (Object.keys(credentialsPatch).length) delta.credentialsPatch = credentialsPatch
  if (!Object.keys(delta).length) return undefined
  return { ...delta, expectedConfigRevision }
}

function diffCredentials(
  current: Record<string, unknown>,
  baseline: Record<string, unknown>
): AccountCredentialsPatch {
  const patch: AccountCredentialsPatch = {}
  for (const key of new Set([...Object.keys(current), ...Object.keys(baseline)])) {
    const currentHasKey = hasDefinedOwn(current, key)
    const currentValue = currentHasKey ? current[key] : undefined
    const baselineValue = hasDefinedOwn(baseline, key) ? baseline[key] : undefined
    if (sameValue(currentValue, baselineValue)) continue
    patch[key] = currentHasKey ? currentValue : null
  }
  return patch
}

function buildBasicEditCredentials(
  form: AccountFormModel,
  currentCredentials: Record<string, unknown>
): Record<string, unknown> {
  // 五域退役（AI账户上游接口能力设计 §3）：非对话域基础编辑不写声明集键，
  // credentialsPatch 与五域基线（同样无键）差量恒为空。
  const credentials: Record<string, unknown> = capabilityDomainSupportsDeclaration(form.capabilityDomain)
    ? { supported_endpoint_modes: normalizedTextList(form.supportedEndpointModes).sort() }
    : {}
  if (form.type === 'api_key') {
    const apiKeys = normalizedAccountApiKeys(form)
    credentials.base_url = form.baseUrl.trim()
    if (apiKeys.length) credentials.api_key = apiKeys[0]
    if (apiKeys.length > 1) {
      credentials.api_keys = apiKeys
      credentials.api_key_strategy = form.apiKeyStrategy
      if (credentials.api_key_strategy === 'weighted_round_robin') {
        credentials.api_key_weights = normalizedAccountApiKeyWeights(form, apiKeys.length)
      }
    }
    return compactRecord(credentials)
  }

  credentials.base_url = form.baseUrl.trim() || credentialText(currentCredentials.base_url)
  if (form.type === 'oauth') {
    credentials.access_token = form.accessToken.trim() || credentialText(currentCredentials.access_token)
    credentials.refresh_token = form.refreshToken.trim() || credentialText(currentCredentials.refresh_token)
    return compactRecord(credentials)
  }

  credentials.access_token = form.accessToken.trim() || credentialText(currentCredentials.access_token)
  credentials.refresh_token = form.refreshToken.trim() || credentialText(currentCredentials.refresh_token)
  credentials.client_id = form.googleClientId.trim() || credentialText(currentCredentials.client_id)
  credentials.client_secret = form.googleClientSecret.trim() || credentialText(currentCredentials.client_secret)
  credentials.quota_project_id = form.googleQuotaProjectId.trim() || credentialText(currentCredentials.quota_project_id)
  credentials.oauth_type = form.oauthType
  credentials.tier_id = form.tierId.trim()
  credentials.project_id = form.projectId.trim() || credentialText(currentCredentials.project_id)
  return compactRecord(credentials)
}

function compactRecord(input: Record<string, unknown>): Record<string, unknown> {
  const output: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(input)) {
    if (value === undefined || value === '') continue
    output[key] = value
  }
  return output
}

function credentialRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

function credentialText(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value.trim() : undefined
}

function normalizedTextList(values: readonly string[] | undefined): string[] {
  return [...new Set((values ?? []).map((value) => value.trim()).filter(Boolean))]
}

function hasDefinedOwn(value: Record<string, unknown>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(value, key) && value[key] !== undefined
}

function sameValue(left: unknown, right: unknown): boolean {
  return stableValue(left) === stableValue(right)
}

function stableValue(value: unknown): string {
  return JSON.stringify(sortValue(value))
}

function sortValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortValue)
  if (!value || typeof value !== 'object') return value
  return Object.fromEntries(
    Object.entries(value as Record<string, unknown>)
      .filter(([, item]) => item !== undefined)
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([key, item]) => [key, sortValue(item)])
  )
}
