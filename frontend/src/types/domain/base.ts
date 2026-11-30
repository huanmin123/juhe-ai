export type ProviderCode = string
/**
 * 账户协议族单选（OAuth 账户退场与协议单选改造）：由连接器 preset 的协议面
 * 派生；端点形态由 registry 自动派生，不再是账户配置维度。
 */
export type AccountProtocolFamily = 'openai' | 'anthropic' | 'gemini' | 'media'
export type AccountStatus = 'active' | 'pending_test' | 'disabled' | 'error' | 'rate_limited' | 'temporary_unavailable' | 'quality_isolated'
export type AccountTrafficMigrationSourceStatus = 'temporary_unavailable' | 'disabled' | 'unchanged'
export type SystemAccountRole = 'super_admin' | 'admin' | 'user'
export type SystemAccountStatus = 'active' | 'disabled'
export type ResourceAccessType = 'owner' | 'authorized'
// 高并发分组类型已退役（普通分组可选调度策略设计 §2.1）：唯一类型 personal，
// API 响应继续回 groupType: "personal" 兼容字段，废弃类型写入面一律 400 拒绝。
export type GroupType = 'personal'
// 授权状态词表（授权发送与领取设计 §3.1，revision 33 起 6 值，与
// authorizationGovernance 同形）：`returned`（归还）已退役，存量归并为 paused。
export type AuthorizationStatus = 'pending' | 'active' | 'paused' | 'expired' | 'revoked' | 'declined'
export type AccountGroupBindStatus = 'bound' | 'authorization_unavailable'
export type AuthorizationResourceType = 'account' | 'group'
export type AuthorizationSourceType = 'manual' | 'team'
// 团队状态：dissolved 为 owner 解散终态（授权发送与领取设计 §5.4），行保留、列表过滤。
export type TeamStatus = 'active' | 'disabled' | 'dissolved'
