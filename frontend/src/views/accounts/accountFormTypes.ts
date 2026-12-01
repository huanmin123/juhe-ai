import type { Dayjs } from 'dayjs'

import type {
  AccountClientCompatibility,
  AccountBalanceBuiltinAdapter,
  AccountHealthCheckEndpointMode,
  AccountGptReasoningEffortOverride,
  AccountGptServiceTierOverride,
  AccountModelMapping,
  AccountProtocolFamily,
  AccountStatus,
  AccountSupportedEndpointMode,
  AccountSupportedModelInput
} from '@/types/domain'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import type { GroupSelection } from '@/shared/groupLabelCache'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import type { AccountAvailabilityScheduleForm } from './accountAvailabilitySchedule'
import type { AccountQuotaRecoveryPolicyForm } from './accountQuotaRecoveryPolicyTypes'
import type { AccountErrorPolicyRuleOverrideForm } from './accountErrorPolicyTypes'

export interface AccountFormModel {
  providerCode: string
  /** registry 连接预设（前端查表身份；不作为创建/PATCH 入参）。 */
  providerProtocolProfileId: string
  /** 当前档案对应的 connection preset；由 connector 投影/账户详情带入。 */
  connectionPresetCode: string
  name: string
  /** 协议族单选（openai/anthropic/gemini/media）；端点形态自动派生。 */
  protocolFamily: AccountProtocolFamily
  /**
   * 账户协议（chat_completions/responses/messages/generate_content）：一个账户恰好
   * 一个协议，chat 域必填（2026-12-01 用户裁决，无「全部面」）。仅创建载荷提交，
   * 编辑不可变，PATCH 永不携带；非 chat 域表单取域名，保存载荷不提交。
   */
  protocolFace: string
  groupId?: string
  group?: GroupSelection
  apiKey: string
  apiKeys: string[]
  apiKeyStrategy: 'round_robin' | 'weighted_round_robin' | 'failover'
  apiKeyWeights: number[]
  baseUrl: string
  accountExpiresAt?: Dayjs | null
  concurrencyLimit: number
  /** 每分钟请求上限（RPM 设计 §6.3）：0 表示不限制；授权实例只读，载荷不带该键。 */
  rpmLimit: number
  priority: number
  privilege: 'normal' | 'super_priority' | 'fallback'
  status: 'active' | 'pending_test' | 'disabled'
  statusSelectionExplicit: boolean
  clientCompatibility: AccountClientCompatibility
  /** 内部派生值：档案 chat 可声明 modes，用于模型映射/测试形态；表单不渲染、不提交。 */
  supportedEndpointModes: AccountSupportedEndpointMode[]
  supportedModels: AccountSupportedModelInput[]
  healthCheckModel: string
  /** 内部派生值：后台健康检查形态（按域/模型自动派生）；不渲染、不提交。 */
  healthCheckEndpointMode: AccountHealthCheckEndpointMode
  temporaryUnavailableContinuousProbeEnabled: boolean
  /** 后台自动探测总开关（总开关设计 §4）：关闭即手动模式；媒体域不适用，不渲染不提交。 */
  backgroundProbeEnabled: boolean
  lockDeathTimeoutSeconds: number
  lockRetryIntervalSeconds: number
  serviceTierOverride: AccountGptServiceTierOverride
  reasoningEffortOverride: AccountGptReasoningEffortOverride
  modelMappings: AccountModelMapping[]
  tags: string[]
  proxyProfileId?: string
  /**
   * 代理池绑定（代理池设计 §9.2）：与 proxyProfileId 互斥，由 ProxySelect 复合值
   * 拆分写入；保存 payload 只输出裸 id，复合值绝不发给 API。
   */
  proxyPoolId?: string
  availabilitySchedule: AccountAvailabilityScheduleForm
  notes: string
  balanceQueryEnabled: boolean
  balanceQueryAdapter: 'builtin' | 'custom'
  balanceQueryPreferredBuiltinAdapter?: AccountBalanceBuiltinAdapter
  balanceQueryIntervalMinutes: number
  balanceQueryCustomPath: string
  balanceQueryRemainingPointer: string
  balanceQueryTotalPointer: string
  balanceQueryUsedPointer: string
  balanceQueryDivisor: string
  quotaRecoveryPolicy?: AccountQuotaRecoveryPolicyForm
  errorHandlingRuleOverrides?: AccountErrorPolicyRuleOverrideForm[]
  /**
   * 当前能力域上下文（M2 域拆分，D3）：由 AccountEditModal 按路由域注入，
   * 不是可编辑字段；创建 payload 携带该值，编辑 payload 不携带（域不可变）。
   */
  capabilityDomain: AccountCapabilityDomain
  /** 火山方舟语音应用双值凭据（M6 契约 §9.2）：仅 volcengine + audio 域表单渲染并提交。 */
  speechAppId: string
  speechToken: string
}

/**
 * 账户列表状态筛选值：真实账户状态。时段外并入「可调度」子集（蓝色徽章区分子状态），
 * 不再设独立筛选值（时间计划闸门设计 §5.4，2026-11-07 裁决）。
 */
export type AccountStatusFilterValue = AccountStatus

export interface AccountFilters {
  keyword: string
  providerCode: string
  groupId: string
  group?: GroupSelection
  tagIds: string[]
  status: AccountStatusFilterValue[]
  systemAccountId: string
  systemAccount?: PrincipalSelection
}
