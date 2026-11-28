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
import { capabilityDomainSupportsDeclaration } from './accountCapabilityDomains'
import { compactAccountCredentials } from './accountFormDefaults'
import { writeAccountGptRequestOverrides } from './accountGptRequestOverrides'
import { isVolcengineProviderCode } from '@/shared/providerProtocol'

const oauthCredentialMetadataKeys = [
  'expires_at',
  'client_id',
  'id_token',
  'token_type',
  'scope',
  'email',
  'account_id',
  'organization_id',
  'chatgpt_user_id',
  'plan_type',
  'sub',
  'team_id',
  'subscription_tier',
  'entitlement_status',
  'base_url',
  'supported_endpoint_modes'
] as const

export function buildAccountCredentials(input: {
  currentCredentials?: Record<string, unknown>
  errorPolicyRules: AccountErrorPolicyRuleForm[]
  responseInspectionRules: AccountResponseInspectionRuleForm[]
  form: AccountFormModel
}): Record<string, unknown> {
  const credentials: Record<string, unknown> = input.form.type === 'api_key'
    ? buildApiKeyCredentials(input.form)
    : input.form.type === 'google_oauth'
      ? buildGoogleOAuthCredentials(input.form)
      : buildOAuthCredentials(input.form, input.currentCredentials ?? {})
  // 五域退役（AI账户上游接口能力设计 §3）：非对话域凭据归一化不落
  // `supported_endpoint_modes` 键——包括 OAuth 元数据回填路径从存量凭据带入的
  // 该键（存量值已随 schema revision 30 清洗，此处兜底剥离）。
  if (!capabilityDomainSupportsDeclaration(input.form.capabilityDomain)) {
    delete credentials.supported_endpoint_modes
  }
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
    base_url: form.baseUrl,
    supported_endpoint_modes: [...form.supportedEndpointModes],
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

function normalizeCredentialText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function buildOAuthCredentials(form: AccountFormModel, currentCredentials: Record<string, unknown>): Record<string, unknown> {
  return compactAccountCredentials({
    ...pickOAuthCredentialMetadata(currentCredentials),
    base_url: form.baseUrl || normalizeCredentialText(currentCredentials.base_url),
    access_token: form.accessToken.trim(),
    refresh_token: form.refreshToken.trim(),
    supported_endpoint_modes: [...form.supportedEndpointModes]
  })
}

function buildGoogleOAuthCredentials(form: AccountFormModel): Record<string, unknown> {
  return compactAccountCredentials({
    access_token: form.accessToken.trim(),
    refresh_token: form.refreshToken.trim(),
    client_id: form.googleClientId,
    client_secret: form.googleClientSecret.trim(),
    quota_project_id: form.googleQuotaProjectId,
    oauth_type: form.oauthType,
    tier_id: form.tierId,
    project_id: form.projectId,
    base_url: form.baseUrl,
    supported_endpoint_modes: [...form.supportedEndpointModes]
  })
}

function pickOAuthCredentialMetadata(currentCredentials: Record<string, unknown>): Record<string, unknown> {
  const output: Record<string, unknown> = {}
  for (const key of oauthCredentialMetadataKeys) {
    if (Object.prototype.hasOwnProperty.call(currentCredentials, key)) {
      output[key] = currentCredentials[key]
    }
  }
  return output
}
