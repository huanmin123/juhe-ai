import type { AccountFormModel } from './accountFormTypes'
import {
  normalizedAccountApiKeys,
  normalizedAccountApiKeyWeights
} from './accountCredentials'
import { normalizeFormTagNames } from './accountEditFormPayload'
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
  const values = compactRecord({
    name: form.name.trim(),
    // v3 账户形态：Base URL 是账户顶层字段（不再写 credentials.base_url）。
    baseUrl: form.baseUrl.trim(),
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
    ...(form.healthCheckModel.trim() ? { healthCheckModel: form.healthCheckModel.trim() } : {})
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
  _currentCredentials: Record<string, unknown>
): Record<string, unknown> {
  const credentials: Record<string, unknown> = {}
  const apiKeys = normalizedAccountApiKeys(form)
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
