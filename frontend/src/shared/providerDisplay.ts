import type { ProviderDefinition } from '@/types/domain'
import {
  ANTHROPIC_PROVIDER_CODE,
  DEEPSEEK_PROVIDER_CODE,
  GEMINI_PROVIDER_CODE,
  GENERIC_VENDOR_CODE,
  GLM_PROVIDER_CODE,
  GPT_VENDOR_CODE,
  MINIMAX_PROVIDER_CODE,
  MOONSHOT_PROVIDER_CODE,
  QWEN_PROVIDER_CODE,
  VOLCENGINE_PROVIDER_CODE,
  XAI_PROVIDER_CODE,
  normalizeProviderToken
} from './providerProtocol'

// 内置展示名（P5c2）：账户表单的供应商清单已改为 connector-options 投影，用量
// 统计等没有供应商清单上下文的页面靠本表回退显示名，避免出现「未知供应商」。
// 只补展示名，不是连接器清单；权威名称仍以 `/providers/*` 与投影为准。
const builtinProviderNames = new Map<string, string>([
  [GPT_VENDOR_CODE, 'GPT'],
  [XAI_PROVIDER_CODE, 'xAI / Grok'],
  [DEEPSEEK_PROVIDER_CODE, 'DeepSeek'],
  [GLM_PROVIDER_CODE, '智谱 GLM'],
  [ANTHROPIC_PROVIDER_CODE, 'Anthropic'],
  [GEMINI_PROVIDER_CODE, 'Google Gemini'],
  [MINIMAX_PROVIDER_CODE, 'MiniMax'],
  [VOLCENGINE_PROVIDER_CODE, '火山引擎'],
  [QWEN_PROVIDER_CODE, '通义千问'],
  [MOONSHOT_PROVIDER_CODE, 'Kimi'],
  // generic 通用中转行（2026-12-02 起登记为 vendor，Base URL 用户自填）。
  [GENERIC_VENDOR_CODE, '通用中转']
])

type ProviderDisplaySource = Pick<ProviderDefinition, 'code' | 'name'>

export function providerDisplayName(providerCode?: string, providers: ProviderDisplaySource[] = []): string {
  const code = normalizeProviderToken(providerCode)
  if (!code) return '未知供应商'
  const provider = providers.find((item) => normalizeProviderToken(item.code) === code)
  return provider?.name?.trim() || builtinProviderNames.get(code) || '未知供应商'
}
