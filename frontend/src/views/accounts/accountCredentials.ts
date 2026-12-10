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
import { extractApiKeysFromText } from './apiKeyPaste'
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
  // 账户多 key 退役（设计 §4）：解密后 JSON 只保留唯一 `api_key`，多 key 场景
  // 由批量创建多账户承接（提交链见 useAccountEditSaveFlow 创建分支）。
  // `api_key` 必须是解析后的单把 Key（E2E 缺陷 F2 修复）：粘贴原文（多行/带
  // 引号包裹）不能进凭据，否则批量创建时服务端按 `credentials.api_key` +
  // `apiKeys` 合并去重会多出一个以粘贴原文为 Key 的无效账户；单 Key 场景解析
  // 值与 trim 原文一致（清洗引号/尾标点是 apiKeyPaste 的既有泛化语义）。
  return compactAccountCredentials({
    api_key: extractApiKeysFromText(form.apiKey)[0] ?? form.apiKey.trim(),
    // 火山方舟语音单值凭据（2026-10-17 TTS 迁移批）：speech_token 承载
    // X-Api-Key；speech_appid 为退役遗留键，仅原样回传既有值，空值经 compact
    // 丢弃（可选语义）。
    ...(isVolcengineProviderCode(form.providerCode)
      ? { speech_appid: form.speechAppId.trim(), speech_token: form.speechToken.trim() }
      : {})
  })
}
