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
  AccountSupportedModelInput,
  AccountTagSummary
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
   * 支持协议集合（2026-12-02 账户去供应商化与多协议支持）：chat 域为
   * chat_completions/responses/messages/generate_content 的非空子集（通用账户
   * 可跨协议族，厂商账户限当前 preset 声明面）；五域固定为域名。创建与 PATCH
   * 均提交（PATCH 仅在实际变化时进入差量）。
   */
  protocols: string[]
  /**
   * 测试协议：必须 ∈ protocols，决定 accounts.protocol_face、健康检查形态、
   * 探针连接与手动测试；创建与 PATCH 均提交。
   */
  testProtocol: string
  /**
   * 账户协议只读镜像（= testProtocol，兼容既有展示层：编辑标题徽章、列表身份
   * 文案）。表单编辑写入 protocols/testProtocol 后同步本字段，不再单独提交。
   */
  protocolFace: string
  groupId?: string
  group?: GroupSelection
  /** 唯一上游凭据（账户多 key 退役设计 §4）：创建态粘贴多把 Key 时提交走批量创建。 */
  apiKey: string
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

/** 标签筛选已选项（id + 名称成对，通用组件规范 §3.5）：tagIds 是唯一查询契约，名称只用于候选未加载时的回显。 */
export type AccountTagSelection = Pick<AccountTagSummary, 'id' | 'name'>

export interface AccountFilters {
  keyword: string
  /** 模型系列筛选（模型系列筛选设计 §3.4）：空串 = 不过滤；值为厂商 code 或自由前缀，经服务端 modelPrefix 前缀匹配执行。 */
  modelPrefix: string
  groupId: string
  group?: GroupSelection
  tagIds: string[]
  tagSelections: AccountTagSelection[]
  status: AccountStatusFilterValue[]
  systemAccountId: string
  systemAccount?: PrincipalSelection
}
