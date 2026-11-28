import type { AccountStatusFilterValue } from './accountFormTypes'
import { GPT_VENDOR_CODE } from '@/shared/providerProtocol'

// 账户页通用常量（自定义模型与模型映射设计 §302，2026-11-27 P5c2）：
// 连接器/供应商/协议档案清单已全部改为只读 `GET /accounts/connector-options`
// 投影（见 `accountConnectorProviderDefinitions.ts`），本文件不再保留任何
// ProviderDefinition 常量、默认模型清单或供应商回退表。

export { GPT_VENDOR_CODE }

export const DEFAULT_ACCOUNT_CONCURRENCY_LIMIT = 20
export const ACCOUNT_PAGE_SIZE = 20

export const statusOptions: Array<{ label: string; value: AccountStatusFilterValue }> = [
  { label: '可调度', value: 'active' },
  { label: '待检查', value: 'pending_test' },
  { label: '停用', value: 'disabled' },
  { label: '异常', value: 'error' },
  { label: '限流中', value: 'rate_limited' },
  { label: '临时不可调用', value: 'temporary_unavailable' },
  { label: '质量隔离', value: 'quality_isolated' }
]
