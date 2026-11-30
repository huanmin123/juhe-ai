import {
  writeAccountErrorPolicyToCredentials
} from './accountErrorPolicyPayload'
import {
  writeAccountResponseInspectionRulesToCredentials
} from './accountResponseInspectionPolicyPayload'
import type { AccountErrorPolicyRuleForm } from './accountErrorPolicyTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import type { AccountFormModel } from './accountFormTypes'
import { loadAccountQuotaRecoveryPolicy } from './accountQuotaRecoveryPolicyTypes'
import { compactAccountCredentials } from './accountFormDefaults'
import { writeAccountGptRequestOverrides } from './accountGptRequestOverrides'
import { isVolcengineProviderCode } from '@/shared/providerProtocol'

/**
 * 账户凭据载荷（OAuth 账户退场后唯一形态）：API Key 凭据 + 请求覆盖/错误与
 * 响应策略。Base URL 由账户顶层 baseUrl 承载，端点形态由 registry 自动派生，
 * credentials 不再写 base_url / supported_endpoint_modes。
 */
export function buildAccountCredentials(input: {
  currentCredentials?: Record<string, unknown>
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  form: AccountFormModel
}): Record<string, unknown> {
  const credentials = buildApiKeyCredentials(input.form)
  writeAccountGptRequestOverrides(credentials, input.form)
  writeAccountErrorPolicyToCredentials(credentials, input.errorPolicyRules)
  if (input.form.errorHandlingRuleOverrides?.length) {
    credentials.error_handling_rule_overrides = input.form.errorHandlingRuleOverrides
  }
  writeAccountResponseInspectionRulesToCredentials(credentials, input.responseInspectionRules)
  if (input.form.quotaRecoveryPolicy && Object.keys(input.form.quotaRecoveryPolicy).length) {
    credentials.quota_recovery_policy = loadAccountQuotaRecoveryPolicy(input.form.quotaRecoveryPolicy)
  }
  return credentials
}

function buildApiKeyCredentials(form: AccountFormModel): Record<string, unknown> {
  const apiKeys = normalizedAccountApiKeys(form)
  const apiKey = apiKeys[0] ?? form.apiKey
  const credentials = compactAccountCredentials({
    api_key: apiKey,
    // 火山方舟语音单值凭据（2026-10-17 TTS 迁移批）：speech_token 承载
    // X-Api-Key；speech_appid 为退役遗留键，仅原样回传既有值，空值经 compact
    // 丢弃（可选语义）。
    ...(isVolcengineProviderCode(form.providerCode)
      ? { speech_appid: form.speechAppId.trim(), speech_token: form.speechToken.trim() }
      : {})
  })
  if (apiKeys.length > 1) {
    credentials.api_keys = apiKeys
    credentials.api_key_strategy = form.apiKeyStrategy
    if (credentials.api_key_strategy === 'weighted_round_robin') {
      credentials.api_key_weights = normalizedAccountApiKeyWeights(form, apiKeys.length)
    }
  }
  return credentials
}

export function normalizedAccountApiKeys(form: AccountFormModel): string[] {
  const values = form.apiKeys?.length ? form.apiKeys : [form.apiKey]
  const output: string[] = []
  const seen = new Set<string>()
  for (const value of values) {
    const key = value.trim()
    if (!key || seen.has(key)) continue
    seen.add(key)
    output.push(key)
  }
  return output
}

export function normalizedAccountApiKeyWeights(form: AccountFormModel, count = normalizedAccountApiKeys(form).length): number[] {
  return Array.from({ length: count }, (_, index) => {
    const value = Number(form.apiKeyWeights?.[index] ?? 1)
    return Number.isInteger(value) ? Math.min(100, Math.max(1, value)) : 1
  })
}
