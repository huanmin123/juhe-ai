// Package gatewayruntimecache is the Go port of the Node gateway runtime
// read-only cache (work package G10):
//
//   - backend/src/modules/gateway/runtime/runtime-cache.service.ts (core),
//   - backend/src/modules/gateway/runtime/runtime-snapshot.service.ts,
//   - backend/src/modules/gateway/runtime/internal-gateway-registry.ts.
//
// The cache serves the gateway hot path with account / API key / group /
// route-strategy / settings read models. Cache keys, invalidation timing,
// snapshot version semantics, negative caching and TTL behaviour mirror the
// Node service exactly; the exported entity snapshot structs mirror the Node
// return shapes field by field.
//
// Downstream packages (gatewaypreauth/gatewayrouting/gatewayquota) consume the
// exported read-only methods; the underlying
// read-model fetches are behind the ReadModels interface so every cache
// behaviour is testable against mocks and future slices can supply their own
// selectors. SQLReadModels provides the default dual-mode (SQLite +
// PostgreSQL) read-only queries for the reads that had no Go home yet.
package gatewayruntimecache

import (
	"encoding/json"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayscheduling"
)

// Route strategy modes mirror domain/route-strategy.ts RouteStrategyMode.
// merge 已退役（超级分组设计 §5），运行时只承认四种模式。
const (
	RouteStrategyModeNormal     = "normal"
	RouteStrategyModeWeighted   = "weighted"
	RouteStrategyModeFailover   = "failover"
	RouteStrategyModeRoundRobin = "round_robin"
)

// IsDynamicRouteStrategyMode mirrors isDynamicRouteStrategyMode: only
// round_robin and weighted re-select a group per read.
func IsDynamicRouteStrategyMode(mode string) bool {
	switch mode {
	case RouteStrategyModeRoundRobin, RouteStrategyModeWeighted:
		return true
	default:
		return false
	}
}

// NormalizeRouteStrategyMode 归一化路由模式：空值回落 normal；未知值（含已
// 退役的 merge）原样返回，由装载侧按“不支持的路由策略模式”显式拒绝——设计
// §6.5 要求未迁移的 merge 行不得带着旧模式上线，禁止静默降级为 normal。
func NormalizeRouteStrategyMode(value string) string {
	switch value {
	case "", RouteStrategyModeNormal, RouteStrategyModeWeighted,
		RouteStrategyModeFailover, RouteStrategyModeRoundRobin:
		if value == "" {
			return RouteStrategyModeNormal
		}
		return value
	default:
		return value
	}
}

// IsSupportedRouteStrategyMode 报告模式是否属于四种可运行模式。
func IsSupportedRouteStrategyMode(value string) bool {
	switch value {
	case RouteStrategyModeNormal, RouteStrategyModeWeighted,
		RouteStrategyModeFailover, RouteStrategyModeRoundRobin:
		return true
	}
	return false
}

// GatewaySettings mirrors GatewaySettings in
// modules/gateway/policy/account-error-policy.service.ts. streamCircuitBreakerEnabled
// is forced to true by the Node projection (cloneGatewaySettings keeps it true).
type GatewaySettings struct {
	GatewayTextRawBodyLimitMegabytes           int64  `json:"gatewayTextRawBodyLimitMegabytes"`
	AccountCircuitConfirmationFailuresRequired int64  `json:"accountCircuitConfirmationFailuresRequired"`
	GatewayUserRequestLimitPerMinute           *int64 `json:"gatewayUserRequestLimitPerMinute,omitempty"`
	GatewayUserRequestLimitPerDay              *int64 `json:"gatewayUserRequestLimitPerDay,omitempty"`
	GatewayUserRequestLimitPerWeek             *int64 `json:"gatewayUserRequestLimitPerWeek,omitempty"`
	GatewayUserRequestLimitPerMonth            *int64 `json:"gatewayUserRequestLimitPerMonth,omitempty"`
	UsageStatsTimezone                         string `json:"usageStatsTimezone"`
	DefaultTemporaryUnschedulableMinutes       int64  `json:"defaultTemporaryUnschedulableMinutes"`
	TemporaryUnschedulableRetryIntervalSeconds int64  `json:"temporaryUnschedulableRetryIntervalSeconds"`
	TemporaryUnschedulableRetryAttempts        int64  `json:"temporaryUnschedulableRetryAttempts"`
	// 调度慢失败直切与墙钟收尾修复设计 §5：同账户重试快速失败耗时门槛与
	// 新尝试启动最小剩余墙钟窗口（值域与 settings 校验器同源 0~60000）。
	SameAccountRetryFastFailMaxMs             int64 `json:"sameAccountRetryFastFailMaxMs"`
	GatewayAttemptStartMinWindowMs            int64 `json:"gatewayAttemptStartMinWindowMs"`
	StreamCircuitBreakerEnabled               bool  `json:"streamCircuitBreakerEnabled"`
	TextFirstResponseTimeoutSeconds           int64 `json:"textFirstResponseTimeoutSeconds"`
	TextNonStreamFirstResponseTimeoutSeconds  int64 `json:"textNonStreamFirstResponseTimeoutSeconds"`
	TextStreamIdleTimeoutSeconds              int64 `json:"textStreamIdleTimeoutSeconds"`
	TextUncommittedAttemptMaxLifetimeSeconds  int64 `json:"textUncommittedAttemptMaxLifetimeSeconds"`
	ImageFirstResponseTimeoutSeconds          int64 `json:"imageFirstResponseTimeoutSeconds"`
	ImageStreamIdleTimeoutSeconds             int64 `json:"imageStreamIdleTimeoutSeconds"`
	ImageUncommittedAttemptMaxLifetimeSeconds int64 `json:"imageUncommittedAttemptMaxLifetimeSeconds"`
	ImageRequestWallTimeoutSeconds            int64 `json:"imageRequestWallTimeoutSeconds"`
	// 媒体车道独立超时档位（音频视频模型接入设计 §3）：audio 同步端点首响、
	// video 创建请求快速返回 job 对象。
	AudioFirstResponseTimeoutSeconds int64 `json:"audioFirstResponseTimeoutSeconds"`
	VideoCreateTimeoutSeconds        int64 `json:"videoCreateTimeoutSeconds"`
	// M5b realtime 会话生命周期键（Realtime 设计 §3，M5b2 WS 桥接消费）：
	// 空闲超时（双向无帧）、最大会话时长、每 API Key 并发 WS 连接数。取值
	// 域与 settings 校验器同源（idle 10-3600 / max session 60-86400 /
	// max connections 1-100）。
	RealtimeIdleTimeoutSeconds           int64 `json:"realtimeIdleTimeoutSeconds"`
	RealtimeMaxSessionSeconds            int64 `json:"realtimeMaxSessionSeconds"`
	RealtimeMaxConnectionsPerAPIKey      int64 `json:"realtimeMaxConnectionsPerApiKey"`
	NoAvailableAccountWaitTimeoutSeconds int64 `json:"noAvailableAccountWaitTimeoutSeconds"`
	StreamFailureThresholdCount          int64 `json:"streamFailureThresholdCount"`
	StreamFailureThresholdWindowMinutes  int64 `json:"streamFailureThresholdWindowMinutes"`
}

// CloneGatewaySettings mirrors cloneGatewaySettings: the shallow copy keeps
// streamCircuitBreakerEnabled pinned to true.
func CloneGatewaySettings(settings GatewaySettings) GatewaySettings {
	settings.StreamCircuitBreakerEnabled = true
	return settings
}

// UserRequestLimits mirrors UserRequestLimits (system_accounts.request_limits_json).
type UserRequestLimits struct {
	PerMinute *int64  `json:"perMinute,omitempty"`
	PerDay    *int64  `json:"perDay,omitempty"`
	PerWeek   *int64  `json:"perWeek,omitempty"`
	PerMonth  *int64  `json:"perMonth,omitempty"`
	ExpiresOn *string `json:"expiresOn,omitempty"`
}

// Clone mirrors the JSON round-trip clone semantics.
func (l UserRequestLimits) Clone() UserRequestLimits {
	return UserRequestLimits{
		PerMinute: cloneInt64(l.PerMinute),
		PerDay:    cloneInt64(l.PerDay),
		PerWeek:   cloneInt64(l.PerWeek),
		PerMonth:  cloneInt64(l.PerMonth),
		ExpiresOn: cloneString(l.ExpiresOn),
	}
}

// RouteStrategyNormalRoutingConfig mirrors the stored normal routing config
// object. The runtime cache treats it as an opaque snapshot with one rule from
// Node cloneGatewayApiKeyRow: only schedulingPreference === 'speed_first'
// keeps the full stored object, every other preference collapses to the bare
// 'cost_first' shape. Raw carries every stored field verbatim so downstream
// consumers see the exact row payload; typed decoding lives in G08.
type RouteStrategyNormalRoutingConfig struct {
	SchedulingPreference string          `json:"schedulingPreference,omitempty"`
	Raw                  json.RawMessage `json:"-"`
}

// Clone mirrors cloneGatewayApiKeyRow's normal_routing_config branch.
func (c RouteStrategyNormalRoutingConfig) Clone() RouteStrategyNormalRoutingConfig {
	if c.SchedulingPreference != "speed_first" {
		return RouteStrategyNormalRoutingConfig{SchedulingPreference: "cost_first"}
	}
	return RouteStrategyNormalRoutingConfig{
		SchedulingPreference: c.SchedulingPreference,
		Raw:                  append(json.RawMessage(nil), c.Raw...),
	}
}

// GatewayAPIKeyGroupBindingRow mirrors GatewayApiKeyGroupBindingRow
// (storage/gateway-api-key.repository.ts).
type GatewayAPIKeyGroupBindingRow struct {
	ID              string `json:"id"`
	APIKeyID        string `json:"api_key_id"`
	SystemAccountID string `json:"system_account_id"`
	GroupID         string `json:"group_id"`
	Priority        int    `json:"priority"`
	Weight          int    `json:"weight"`
	Status          string `json:"status"`
	GroupEnabled    int    `json:"group_enabled"`
	// GroupKind / MemberGroupIDs 承载超级分组目标（超级分组设计 §4.2）：
	// standard 组为空；super 组携带按 priority 排序的 enabled 成员组 ID。
	// DisabledMemberGroupIDs 保留同一快照里 enabled=false 的成员行，仅用于
	// 审计成员跳过原因 member_disabled（设计 §4.2），不进入候选展开。
	GroupKind              string   `json:"group_kind,omitempty"`
	MemberGroupIDs         []string `json:"member_group_ids,omitempty"`
	DisabledMemberGroupIDs []string `json:"disabled_member_group_ids,omitempty"`
}

// Clone mirrors the per-binding spread clone.
func (b GatewayAPIKeyGroupBindingRow) Clone() GatewayAPIKeyGroupBindingRow { return b }

// GatewayAPIKeyRow mirrors GatewayApiKeyRow: the api_keys row joined with the
// route strategy and the owner's system account, plus the normalized runtime
// route fields and the active group bindings.
type GatewayAPIKeyRow struct {
	ID                      string  `json:"id"`
	SystemAccountID         string  `json:"system_account_id"`
	RouteStrategyID         string  `json:"route_strategy_id"`
	RouteStrategyMode       string  `json:"route_strategy_mode"`
	RouteStrategyConfigJSON *string `json:"route_strategy_config_json"`
	SelectedGroupID         string  `json:"selected_group_id"`
	Status                  string  `json:"status"`
	// AvailabilityScheduleGate 是 api_keys.availability_schedule_gate 派生列
	// （《时间计划闸门与账户状态解耦设计》§5.2）：NULL = 无计划（恒开）/ 1 =
	// 时段内 / 0 = 时段外。status=active 且 gate=0 表示「当前不在可用时段」，
	// 鉴权层据此返回 api_key_outside_schedule，而不是「API Key 无效」。
	AvailabilityScheduleGate *int64  `json:"availability_schedule_gate,omitempty"`
	ExpiresAt                *string `json:"expires_at"`
	QuotaLimitsJSON          *string `json:"quota_limits_json"`
	// ClientIPConcurrencyLimit 是 api_keys.client_ip_concurrency_limit
	// （《API Key 单 IP 并发限制设计》§2.1）：-1 = 不限制；1..1000000 = 生效。
	// 计数作用域仍为 (system_account_id, group_id, api_key_id, client_ip)。
	ClientIPConcurrencyLimit int `json:"client_ip_concurrency_limit"`
	// 调度偏好独立实体 P1 快照三字段（SP-C1/SP-C2 冻结接口）：三者全空 =
	// 历史策略路径（scheduling_preference_id IS NULL 或 purpose=chat，v1 运行
	// 态键，行为与旧版逐项一致）；SchedulingPreferenceFingerprint 非空 = 合成
	// 配置的规范化调度参数 sha256 前 12 位（速度运行态 v2 键材料）；
	// SchedulingPreferenceChatMode 是合成的有效对话形态（成本/速度，仅信息用途）。
	SchedulingPreferenceID          string `json:"scheduling_preference_id,omitempty"`
	SchedulingPreferenceFingerprint string `json:"scheduling_preference_fingerprint,omitempty"`
	SchedulingPreferenceChatMode    string `json:"scheduling_preference_chat_mode,omitempty"`
	// API Key 安全策略绑定快照（API Key 安全策略与出站内容脱敏设计 §4.1/§10，
	// 批B2 运行链接入）：SecurityPolicyID 空 = api_keys.security_policy_id 为
	// NULL（未绑定）= 内置默认行为（请求原样转发）；非空时 SecurityPolicyRules
	// JSON 携带 security_policies.rules_json **原文**（内置行即 `{"rules":[]}`
	// 字面；空规则集语义 = 不处理）。json tag 即 Redis 序列化形态：快照经
	// json.Marshal 跨进程共享，编译产物（regexp.Regexp 不可序列化）绝不进本
	// 结构——编译缓存在 securitypolicy.go，键为 rulesJSON 内容摘要。引用损坏
	// 语义对齐调度偏好 P2：ID 非空但 JOIN 无行 / rules_json 损坏在快照构建
	// （loadGatewayAPIKeyRow）显式上抛，禁止静默回落内置。
	SecurityPolicyID                    string                            `json:"security_policy_id,omitempty"`
	SecurityPolicyRulesJSON             string                            `json:"security_policy_rules_json,omitempty"`
	NormalRoutingConfig                 *RouteStrategyNormalRoutingConfig `json:"normal_routing_config,omitempty"`
	SystemAccountImageGenerationEnabled int                               `json:"system_account_image_generation_enabled"`
	SystemAccountRequestLimitsJSON      *string                           `json:"system_account_request_limits_json,omitempty"`
	SystemAccountRequestLimits          *UserRequestLimits                `json:"system_account_request_limits,omitempty"`
	GroupBindings                       []GatewayAPIKeyGroupBindingRow    `json:"group_bindings,omitempty"`
}

// CloneGatewayAPIKeyRow mirrors cloneGatewayApiKeyRow. 调度偏好快照三字段与
// 安全策略绑定两字段（SecurityPolicyID / SecurityPolicyRulesJSON）都是非指
// 针 string，随 `out := row` 结构体拷贝即为值拷贝（Clone 语义冻结：与 SP-C2
// 约定一致，无需深拷贝；安全策略编译产物不进快照，见 securitypolicy.go）。
func CloneGatewayAPIKeyRow(row GatewayAPIKeyRow) GatewayAPIKeyRow {
	out := row
	out.RouteStrategyConfigJSON = cloneString(row.RouteStrategyConfigJSON)
	out.ExpiresAt = cloneString(row.ExpiresAt)
	out.QuotaLimitsJSON = cloneString(row.QuotaLimitsJSON)
	out.SystemAccountRequestLimitsJSON = cloneString(row.SystemAccountRequestLimitsJSON)
	if row.NormalRoutingConfig != nil {
		cloned := row.NormalRoutingConfig.Clone()
		out.NormalRoutingConfig = &cloned
	}
	if row.SystemAccountRequestLimits != nil {
		cloned := row.SystemAccountRequestLimits.Clone()
		out.SystemAccountRequestLimits = &cloned
	}
	if row.GroupBindings != nil {
		out.GroupBindings = append([]GatewayAPIKeyGroupBindingRow(nil), row.GroupBindings...)
	}
	return out
}

// Account access / type enums mirror domain/types.ts unions; they are kept as
// plain strings so repository rows scan directly.
const (
	AccountAccessTypeOwner             = "owner"
	AccountAccessTypeAccountAuthorized = "account_authorized"
	AccountAccessTypeGroupAuthorized   = "group_authorized"

	GroupAccessTypeOwner      = "owner"
	GroupAccessTypeAuthorized = "authorized"

	AccountStatusActive               = "active"
	AccountStatusTemporaryUnavailable = "temporary_unavailable"
	AccountStatusRateLimited          = "rate_limited"
)

// AccountModelMapping mirrors AccountModelMapping.
type AccountModelMapping struct {
	SourceModel string `json:"sourceModel"`
	// SourceMatchMode 是映射源匹配模式（自定义模型与模型映射设计 §6.1）：
	// "exact" / "prefix"；空值按 exact 解释（历史投影）。
	SourceMatchMode        string  `json:"sourceMatchMode,omitempty"`
	SourceEndpointFamily   string  `json:"sourceEndpointFamily"`
	UpstreamModel          string  `json:"upstreamModel"`
	UpstreamEndpointFamily string  `json:"upstreamEndpointFamily"`
	// UpstreamMatchMode 是目标支持项（UpstreamModel 所属支持项行）的匹配模式：
	// prefix 时 UpstreamModel 带末尾星号；空值按 exact 解释。
	UpstreamMatchMode  string  `json:"upstreamMatchMode,omitempty"`
	Enabled            bool    `json:"enabled"`
	RuntimeSource      *string `json:"runtimeSource,omitempty"`
	RuntimeRouteRuleID *string `json:"runtimeRouteRuleId,omitempty"`
}

// Clone mirrors the per-mapping spread clone in cloneStaticOpenAIAccountSecret.
func (m AccountModelMapping) Clone() AccountModelMapping {
	out := m
	out.RuntimeSource = cloneString(m.RuntimeSource)
	out.RuntimeRouteRuleID = cloneString(m.RuntimeRouteRuleID)
	return out
}

// AccountAPIKeyRuntimeSelectionState mirrors AccountApiKeyRuntimeSelectionState
// (storage/account-api-key-rotation.ts) runtime subset carried on the secret.
type AccountAPIKeyRuntimeSelectionState struct {
	APIKeyID          string  `json:"apiKeyId"`
	Fingerprint       string  `json:"fingerprint"`
	Disabled          bool    `json:"disabled"`
	CooldownUntil     *string `json:"cooldownUntil,omitempty"`
	FailureCount      int     `json:"failureCount"`
	LastErrorCode     *string `json:"lastErrorCode,omitempty"`
	RecoveryStartedAt *string `json:"recoveryStartedAt,omitempty"`
	Generation        *string `json:"generation,omitempty"`
}

// Clone mirrors the per-state spread clone.
func (s AccountAPIKeyRuntimeSelectionState) Clone() AccountAPIKeyRuntimeSelectionState {
	out := s
	out.CooldownUntil = cloneString(s.CooldownUntil)
	out.LastErrorCode = cloneString(s.LastErrorCode)
	out.RecoveryStartedAt = cloneString(s.RecoveryStartedAt)
	out.Generation = cloneString(s.Generation)
	return out
}

// OpenAIAccountSecret mirrors OpenAIAccountSecret
// (storage/openai-account-selector.types.ts) field by field. It carries
// decrypted upstream credentials and therefore never leaves the process:
// exactly like the Node service, it is only cached process-locally.
type OpenAIAccountSecret struct {
	ID                               string  `json:"id"`
	ConfigRevision                   *int64  `json:"configRevision,omitempty"`
	DispatchRevision                 *int64  `json:"dispatchRevision,omitempty"`
	ProviderProtocolProfileID        string  `json:"providerProtocolProfileId"`
	ProtocolCode                     string  `json:"protocolCode"`
	ProtocolVersion                  string  `json:"protocolVersion"`
	SystemAccountID                  string  `json:"systemAccountId"`
	AccountOwnerSystemAccountID      string  `json:"accountOwnerSystemAccountId"`
	GroupOwnerSystemAccountID        string  `json:"groupOwnerSystemAccountId"`
	AccountAccessType                string  `json:"accountAccessType"`
	GroupAccessType                  string  `json:"groupAccessType"`
	AccountAuthorizationID           *string `json:"accountAuthorizationId,omitempty"`
	AccountAuthorizationExpiresAt    *string `json:"accountAuthorizationExpiresAt,omitempty"`
	AccountAuthorizationSourceType   *string `json:"accountAuthorizationSourceType,omitempty"`
	AccountAuthorizationSourceTeamID *string `json:"accountAuthorizationSourceTeamId,omitempty"`
	BindingSystemAccountID           *string `json:"bindingSystemAccountId,omitempty"`
	BoundGroupID                     *string `json:"boundGroupId,omitempty"`
	GroupAuthorizationID             *string `json:"groupAuthorizationId,omitempty"`
	GroupAuthorizationExpiresAt      *string `json:"groupAuthorizationExpiresAt,omitempty"`
	GroupAuthorizationSourceType     *string `json:"groupAuthorizationSourceType,omitempty"`
	GroupAuthorizationSourceTeamID   *string `json:"groupAuthorizationSourceTeamId,omitempty"`
	Name                             string  `json:"name"`
	Status                           string  `json:"status"`
	ConcurrencyLimit                 int     `json:"concurrencyLimit"`
	// RPMLimit 是账户每分钟请求上限（AI 账户每分钟请求上限设计 §3，0 视为不
	// 限制）；授权实例经来源账户 resource_rpm_limit 投影，与 ConcurrencyLimit
	// 同规则。
	RPMLimit               int      `json:"rpmLimit"`
	Priority               int      `json:"priority"`
	SuperPriorityEnabled   bool     `json:"superPriorityEnabled"`
	FallbackEnabled        bool     `json:"fallbackEnabled"`
	ClientCompatibility    string   `json:"clientCompatibility"`
	SupportedEndpointModes []string `json:"supportedEndpointModes,omitempty"`
	// CapabilityDomain 是账户能力域六值投影（accounts.capability_domain，
	// 授权实例按来源账户 COALESCE 语义；五域退役修订：派发候选按「账户域 =
	// 请求域」域闸门圈定，域为空（历史投影/测试零值）按 chat 语义处理）。
	CapabilityDomain string `json:"capabilityDomain,omitempty"`
	// SupportedModels 是 exact 支持项具体名（account_supported_models
	// match_mode='exact' 的 upstream_model，自定义模型与模型映射设计 §5.1）。
	SupportedModels []string `json:"supportedModels,omitempty"`
	// SupportedPatterns 是 prefix 支持项的带星完整模式（match_mode='prefix'
	// 的 upstream_model 原名，末尾单星）；解析按前缀体匹配、后缀非空才命中。
	SupportedPatterns []string              `json:"supportedPatterns,omitempty"`
	ModelMappings     []AccountModelMapping `json:"modelMappings,omitempty"`
	HealthCheckModel                  string                               `json:"healthCheckModel"`
	HealthCheckEndpointMode           string                               `json:"healthCheckEndpointMode"`
	QualityScore                      *float64                             `json:"qualityScore,omitempty"`
	QualityState                      *string                              `json:"qualityState,omitempty"`
	QualityEwmaFirstTokenMs           *float64                             `json:"qualityEwmaFirstTokenMs,omitempty"`
	CurrentConcurrency                *int                                 `json:"currentConcurrency,omitempty"`
	BaseURL                           string                               `json:"baseUrl"`
	APIKey                            string                               `json:"apiKey"`
	APIKeys                           []string                             `json:"apiKeys,omitempty"`
	APIKeyRuntimeStates               []AccountAPIKeyRuntimeSelectionState `json:"apiKeyRuntimeStates,omitempty"`
	SelectedAPIKeyFingerprint         *string                              `json:"selectedApiKeyFingerprint,omitempty"`
	SelectedAPIKeyIndex               *int                                 `json:"selectedApiKeyIndex,omitempty"`
	SelectedAPIKeyTransientGeneration *string                              `json:"selectedApiKeyTransientGeneration,omitempty"`
	SelectedAPIKeyRecoveryStartedAt   *string                              `json:"selectedApiKeyRecoveryStartedAt,omitempty"`
	APIKeyRuntimeStateDisabled        bool                                 `json:"apiKeyRuntimeStateDisabled,omitempty"`
	CredentialSourceAccountID         *string                              `json:"credentialSourceAccountId,omitempty"`
	ProxyProfileID                    *string                              `json:"proxyProfileId,omitempty"`
	// ProxyPoolID / ProxyMemberProfileID 是池绑定账户的运行态判别与有效成员
	// （代理池设计 §10.1）：池绑定账户的 ProxyProfileID 为有效成员档案；直接
	// 代理账户两字段为空。ProxyPoolID 非空触发 dispatch 准备阶段的请求时健康门
	// 与租约修复。
	ProxyPoolID                  *string        `json:"proxyPoolId,omitempty"`
	ProxyMemberProfileID         *string        `json:"proxyMemberProfileId,omitempty"`
	ProxyURL                     *string        `json:"proxyUrl,omitempty"`
	ProxyProfileUnavailable      *bool          `json:"proxyProfileUnavailable,omitempty"`
	ProxyProfileErrorMessage     *string        `json:"proxyProfileErrorMessage,omitempty"`
	CooldownUntil                *string        `json:"cooldownUntil,omitempty"`
	LastErrorMessage             *string        `json:"lastErrorMessage,omitempty"`
	StreamFailureCount           int            `json:"streamFailureCount"`
	StreamFailureWindowStartedAt *string        `json:"streamFailureWindowStartedAt,omitempty"`
	AccountExpiresAt             *string        `json:"accountExpiresAt,omitempty"`
	Credentials                  map[string]any `json:"credentials"`

	// VendorCode / ConnectionDriverCode 是供应商解耦后的账户连接身份（供应商
	// 与上游协议面重构设计 §1.1/§2.1）：组合根按账户行 vendor_code /
	// connection_driver_code 投影（授权实例经来源账户 resource_* 列）。vendor
	// 值域与旧 providerCode 同名（gpt/xai/deepseek/anthropic/gemini/glm/
	// minimax/volcengine/qwen），九家真实厂商的 VendorCode 恒非空。
	VendorCode           string `json:"vendorCode"`
	ConnectionDriverCode string `json:"connectionDriverCode"`

	// ProtocolConnections 是通用中转账户（connection_driver_code = generic）
	// 各协议族连接事实，key = openai / anthropic / gemini：2026-12-02 去供应商
	// 化派发契约要求按入站请求协议族覆写 ProtocolCode/Version、BaseURL、
	// SupportedEndpointModes 与档案 ID（计划 §6.1），使能力判定、mode 门、
	// 认证头、出站 URL 与协议模型键看到同一族连接。十家厂商账户为 nil。
	ProtocolConnections map[string]AccountProtocolConnection `json:"protocolConnections,omitempty"`
}

// AccountProtocolConnection 是通用中转账户单协议族的连接事实（运行时投影）。
type AccountProtocolConnection struct {
	Preset                    string   `json:"preset"`
	ProtocolCode              string   `json:"protocolCode"`
	ProtocolVersion           string   `json:"protocolVersion"`
	ProviderProtocolProfileID string   `json:"providerProtocolProfileId"`
	BaseURL                   string   `json:"baseUrl"`
	EndpointModes             []string `json:"endpointModes,omitempty"`
}

// CloneStaticOpenAIAccountSecret mirrors cloneStaticOpenAIAccountSecret: the
// per-request volatile fields (currentConcurrency, selected api key placement)
// are stripped so the cached snapshot stays static.
func CloneStaticOpenAIAccountSecret(account OpenAIAccountSecret) OpenAIAccountSecret {
	out := account
	out.CurrentConcurrency = nil
	out.SelectedAPIKeyFingerprint = nil
	out.SelectedAPIKeyIndex = nil
	out.SelectedAPIKeyTransientGeneration = nil
	out.SelectedAPIKeyRecoveryStartedAt = nil
	if account.SupportedEndpointModes != nil {
		out.SupportedEndpointModes = append([]string(nil), account.SupportedEndpointModes...)
	}
	out.SupportedModels = append([]string(nil), account.SupportedModels...)
	out.SupportedPatterns = append([]string(nil), account.SupportedPatterns...)
	if account.APIKeys != nil {
		out.APIKeys = append([]string(nil), account.APIKeys...)
	}
	if account.APIKeyRuntimeStates != nil {
		out.APIKeyRuntimeStates = make([]AccountAPIKeyRuntimeSelectionState, len(account.APIKeyRuntimeStates))
		for i, state := range account.APIKeyRuntimeStates {
			out.APIKeyRuntimeStates[i] = state.Clone()
		}
	}
	out.ModelMappings = make([]AccountModelMapping, len(account.ModelMappings))
	for i, mapping := range account.ModelMappings {
		out.ModelMappings[i] = mapping.Clone()
	}
	out.Credentials = cloneCredentials(account.Credentials)
	if account.ProtocolConnections != nil {
		out.ProtocolConnections = make(map[string]AccountProtocolConnection, len(account.ProtocolConnections))
		for family, connection := range account.ProtocolConnections {
			if connection.EndpointModes != nil {
				connection.EndpointModes = append([]string(nil), connection.EndpointModes...)
			}
			out.ProtocolConnections[family] = connection
		}
	}
	return out
}

// Node drops nested credential identity via structuredClone-safe spreads;
// credentials are shallow-copied per key exactly like { ...account.credentials }.
func cloneCredentials(input map[string]any) map[string]any {
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

// GroupSchedulingPolicy is the closed ordinary-group policy shared with the
// management plane and dispatch (single-key defaultSoftConcurrency).
type GroupSchedulingPolicy = gatewayscheduling.Policy

// GroupUsageAccessMetadata mirrors GroupUsageAccessMetadata
// (storage/openai-account-selector.types.ts).
type GroupUsageAccessMetadata struct {
	GroupOwnerSystemAccountID      string                 `json:"groupOwnerSystemAccountId"`
	GroupAccessType                string                 `json:"groupAccessType"`
	GroupType                      *string                `json:"groupType,omitempty"`
	SchedulingPolicy               *GroupSchedulingPolicy `json:"schedulingPolicy,omitempty"`
	GroupAuthorizationID           *string                `json:"groupAuthorizationId,omitempty"`
	GroupAuthorizationExpiresAt    *string                `json:"groupAuthorizationExpiresAt,omitempty"`
	GroupAuthorizationSourceType   *string                `json:"groupAuthorizationSourceType,omitempty"`
	GroupAuthorizationSourceTeamID *string                `json:"groupAuthorizationSourceTeamId,omitempty"`
}

// CloneGroupUsageAccessMetadata mirrors cloneGroupUsageAccessMetadata.
func CloneGroupUsageAccessMetadata(value GroupUsageAccessMetadata) GroupUsageAccessMetadata {
	out := value
	if value.SchedulingPolicy != nil {
		policy := *value.SchedulingPolicy
		out.SchedulingPolicy = &policy
	}
	return out
}

// OpenAIAccountsForGroupDiagnostics mirrors OpenAIAccountsForGroupDiagnostics.
type OpenAIAccountsForGroupDiagnostics struct {
	ScanLimit             int  `json:"scanLimit"`
	FinalLimit            int  `json:"finalLimit"`
	CandidateRowCount     int  `json:"candidateRowCount"`
	ScannedRowCount       int  `json:"scannedRowCount"`
	EligibleRowCount      int  `json:"eligibleRowCount"`
	HydrationBatchCount   int  `json:"hydrationBatchCount"`
	HydratedAccountCount  int  `json:"hydratedAccountCount"`
	HydrationDroppedCount int  `json:"hydrationDroppedCount"`
	FinalAccountCount     int  `json:"finalAccountCount"`
	ScanLimitReached      bool `json:"scanLimitReached"`
}

// OpenAIAccountsForGroupResult mirrors OpenAIAccountsForGroupResult.
type OpenAIAccountsForGroupResult struct {
	Accounts    []OpenAIAccountSecret              `json:"accounts"`
	Diagnostics *OpenAIAccountsForGroupDiagnostics `json:"diagnostics,omitempty"`
}

// CachedOpenAIAccountsForGroupOptions mirrors CachedOpenAIAccountsForGroupOptions.
type CachedOpenAIAccountsForGroupOptions struct {
	RequestedModel          string
	RequestedEndpointFamily string
}

// ResponseInspectionPolicyMatch mirrors ResponseInspectionPolicyMatch; the
// gateway runtime consumers only read known keys.
type ResponseInspectionPolicyMatch struct {
	ClientProfiles        []string `json:"clientProfiles,omitempty"`
	OutputTextIncludes    []string `json:"outputTextIncludes,omitempty"`
	OutputTextExcludes    []string `json:"outputTextExcludes,omitempty"`
	ErrorCodes            []string `json:"errorCodes,omitempty"`
	ErrorTypes            []string `json:"errorTypes,omitempty"`
	ErrorMessagesIncludes []string `json:"errorMessageIncludes,omitempty"`
	FinishReasons         []string `json:"finishReasons,omitempty"`
	JSONPathsExists       []string `json:"jsonPathsExists,omitempty"`
	RawTextIncludes       []string `json:"rawTextIncludes,omitempty"`
}

// CloneResponseInspectionPolicyMatch mirrors { ...policy.match } plus list copies.
func (m ResponseInspectionPolicyMatch) Clone() ResponseInspectionPolicyMatch {
	return ResponseInspectionPolicyMatch{
		ClientProfiles:        append([]string(nil), m.ClientProfiles...),
		OutputTextIncludes:    append([]string(nil), m.OutputTextIncludes...),
		OutputTextExcludes:    append([]string(nil), m.OutputTextExcludes...),
		ErrorCodes:            append([]string(nil), m.ErrorCodes...),
		ErrorTypes:            append([]string(nil), m.ErrorTypes...),
		ErrorMessagesIncludes: append([]string(nil), m.ErrorMessagesIncludes...),
		FinishReasons:         append([]string(nil), m.FinishReasons...),
		JSONPathsExists:       append([]string(nil), m.JSONPathsExists...),
		RawTextIncludes:       append([]string(nil), m.RawTextIncludes...),
	}
}

// ResponseInspectionPolicySummary mirrors ResponseInspectionPolicySummary
// (storage/response-inspection-policy.repository.ts).
type ResponseInspectionPolicySummary struct {
	ID           string                        `json:"id"`
	DefaultRule  bool                          `json:"defaultRule"`
	Editable     bool                          `json:"editable"`
	Name         string                        `json:"name"`
	Enabled      bool                          `json:"enabled"`
	Priority     int                           `json:"priority"`
	ScopeType    string                        `json:"scopeType"`
	ProtocolCode string                        `json:"protocolCode"`
	ProviderCode *string                       `json:"providerCode,omitempty"`
	Match        ResponseInspectionPolicyMatch `json:"match"`
	Action       string                        `json:"action"`
	Notes        *string                       `json:"notes,omitempty"`
	CreatedAt    *string                       `json:"createdAt,omitempty"`
	UpdatedAt    *string                       `json:"updatedAt,omitempty"`
}

// CloneResponseInspectionPolicy mirrors cloneResponseInspectionPolicy.
func CloneResponseInspectionPolicy(policy ResponseInspectionPolicySummary) ResponseInspectionPolicySummary {
	out := policy
	out.ProviderCode = cloneString(policy.ProviderCode)
	out.Notes = cloneString(policy.Notes)
	out.CreatedAt = cloneString(policy.CreatedAt)
	out.UpdatedAt = cloneString(policy.UpdatedAt)
	out.Match = policy.Match.Clone()
	return out
}

// CloneResponseInspectionPolicies clones a summary list.
func CloneResponseInspectionPolicies(policies []ResponseInspectionPolicySummary) []ResponseInspectionPolicySummary {
	out := make([]ResponseInspectionPolicySummary, len(policies))
	for i, policy := range policies {
		out[i] = CloneResponseInspectionPolicy(policy)
	}
	return out
}

// ProviderModelRouteResolution mirrors ProviderModelRouteResolution. 供应商
// 解耦后（供应商与上游协议面重构设计 §2.1/§3/§6.1）该分辨率承载 models 单表目
// 录语义：matched = 请求模型存在 builtin/global 且 status='active' 的目录行，
// missing = 无任何可见 active 行（终态 404 model_not_found 数据面）。
type ProviderModelRouteResolution struct {
	Outcome  ProviderModelRouteOutcome `json:"outcome"`
	ModelKey string                    `json:"modelKey"`
}

// ProviderModelRouteOutcome mirrors the discriminated union outcome strings.
type ProviderModelRouteOutcome string

const (
	ProviderModelRouteMatched ProviderModelRouteOutcome = "matched"
	ProviderModelRouteMissing ProviderModelRouteOutcome = "missing"
)

// GatewayRuntime mirrors DbServiceGatewayRuntime
// (modules/db-service/db-service-types.ts): the full validated runtime
// snapshot served to the dispatch path.
type GatewayRuntime struct {
	APIKey                     *GatewayAPIKeyRow                  `json:"apiKey,omitempty"`
	Settings                   GatewaySettings                    `json:"settings"`
	GroupAccess                *GroupUsageAccessMetadata          `json:"groupAccess,omitempty"`
	Accounts                   []OpenAIAccountSecret              `json:"accounts"`
	AccountDispatchDiagnostics *OpenAIAccountsForGroupDiagnostics `json:"accountDispatchDiagnostics,omitempty"`
	ResponseInspectionPolicies []ResponseInspectionPolicySummary  `json:"responseInspectionPolicies,omitempty"`
	// StaticResolutionOnly 标记本次 runtime 由静态解析产出（策略路由分组
	// 会话亲和设计 §4 三阶段第 1 步）：动态模式的分组选择尚未发生、模式状态
	// 未消费，preflight 在身份解析后须调用 SelectGatewayRuntimeForDispatchAsync
	// 完成选择。缓存载入路径不设置该标记（克隆时显式赋值）。
	StaticResolutionOnly bool `json:"-"`
}

// ProviderModelCatalogItem mirrors ProviderModelCatalogItem
// (modules/model-pricing/model-catalog.service.ts = ProviderModelPricing minus
// defaultReasoningEffort plus the catalog extension fields). The runtime cache
// is a pass-through carrier for these items (route resolution only reads
// Model), so the deep billing structures stay raw JSON exactly as delivered by
// the loader; the flat pricing fields are mirrored field by field.
type ProviderModelCatalogItem struct {
	ID           *string `json:"id,omitempty"`
	Scope        string  `json:"scope"`
	Status       string  `json:"status"`
	ProviderCode string  `json:"providerCode"`
	Model        string  `json:"model"`
	// UpstreamModel 只在账户作用域目录（account_supported_models JOIN models）
	// 中填充：计价按实际目标模型行解析 vendor 时必须区分 public_model 与
	// 上游真实模型名（供应商与上游协议面重构设计 §3/§4）。
	UpstreamModel         string   `json:"upstreamModel,omitempty"`
	Mode                  *string  `json:"mode,omitempty"`
	CatalogOrder          *int     `json:"catalogOrder,omitempty"`
	ReleaseDate           *string  `json:"releaseDate,omitempty"`
	ShutdownDate          *string  `json:"shutdownDate,omitempty"`
	SupportedAPIProtocols []string `json:"supportedApiProtocols"`
	InputModalities       []string `json:"inputModalities"`
	OutputModalities      []string `json:"outputModalities"`
	// SupportedToolsByProtocol 是「协议 × 工具」矩阵（工具体系设计 6.4）：键为
	// 该行协议枚举，值为该协议下可用的工具集。一维 SupportedTools 已随阶段 2
	// 全链退场。
	SupportedToolsByProtocol        map[string][]string `json:"supportedToolsByProtocol"`
	GenerationParameterCapabilities json.RawMessage     `json:"generationParameterCapabilities,omitempty"`
	InputUsdPer1M                   *float64            `json:"inputUsdPer1M,omitempty"`
	OutputUsdPer1M                  *float64            `json:"outputUsdPer1M,omitempty"`
	CachedInputUsdPer1M             *float64            `json:"cachedInputUsdPer1M,omitempty"`
	CacheWriteUsdPer1M              *float64            `json:"cacheWriteUsdPer1M,omitempty"`
	CacheWrite1hUsdPer1M            *float64            `json:"cacheWrite1hUsdPer1M,omitempty"`
	CacheStorageUsdPer1MPerHour     *float64            `json:"cacheStorageUsdPer1MPerHour,omitempty"`
	ServiceTierPrices               json.RawMessage     `json:"serviceTierPrices,omitempty"`
	ImageInputUsdPer1M              *float64            `json:"imageInputUsdPer1M,omitempty"`
	CachedImageInputUsdPer1M        *float64            `json:"cachedImageInputUsdPer1M,omitempty"`
	ImageOutputUsdPer1M             *float64            `json:"imageOutputUsdPer1M,omitempty"`
	AudioInputUsdPer1M              *float64            `json:"audioInputUsdPer1M,omitempty"`
	AudioOutputUsdPer1M             *float64            `json:"audioOutputUsdPer1M,omitempty"`
	OutputUsdPerImage               *float64            `json:"outputUsdPerImage,omitempty"`
	// MediaPricing 是 models.media_pricing_json 的原始严格 JSON；
	// HasMediaPricing 区分「有效 0 价」与「无价/非法价」（设计 §5.2）。
	// MediaPricingInvalid 表示该列存在但不能解析为合法模板：按无价处理，
	// 禁止回落 legacy 维度（AC-016）。
	MediaPricing                            json.RawMessage `json:"mediaPricing,omitempty"`
	HasMediaPricing                         bool            `json:"hasMediaPricing"`
	MediaPricingInvalid                     bool            `json:"mediaPricingInvalid,omitempty"`
	ContextWindowTokens                     *int64          `json:"contextWindowTokens,omitempty"`
	MaxInputTokens                          *int64          `json:"maxInputTokens,omitempty"`
	MaxOutputTokens                         *int64          `json:"maxOutputTokens,omitempty"`
	MaxTokens                               *int64          `json:"maxTokens,omitempty"`
	LongContextInputTokenThreshold          *int64          `json:"longContextInputTokenThreshold,omitempty"`
	LongContextInputTokenThresholdInclusive *bool           `json:"longContextInputTokenThresholdInclusive,omitempty"`
	LongContextInputCostMultiplier          *float64        `json:"longContextInputCostMultiplier,omitempty"`
	LongContextOutputCostMultiplier         *float64        `json:"longContextOutputCostMultiplier,omitempty"`
	SupportsPromptCaching                   bool            `json:"supportsPromptCaching"`
	SupportedServiceTiers                   []string        `json:"supportedServiceTiers"`
	SupportedReasoningEfforts               []string        `json:"supportedReasoningEfforts"`
	DefaultReasoningEffort                  *string         `json:"defaultReasoningEffort,omitempty"`
	CodexSupportedReasoningLevels           json.RawMessage `json:"codexSupportedReasoningLevels,omitempty"`
	CodexDefaultReasoningLevel              json.RawMessage `json:"codexDefaultReasoningLevel,omitempty"`
	CodexMultiAgentVersion                  *string         `json:"codexMultiAgentVersion,omitempty"`
	SupportsServiceTier                     bool            `json:"supportsServiceTier"`
	CatalogVisible                          *bool           `json:"catalogVisible,omitempty"`
	SourcePricingCurrency                   *string         `json:"sourcePricingCurrency,omitempty"`
	SourceExchangeRateToUsd                 *float64        `json:"sourceExchangeRateToUsd,omitempty"`
	SourceExchangeRateDate                  *string         `json:"sourceExchangeRateDate,omitempty"`
	SourcePricingNote                       *string         `json:"sourcePricingNote,omitempty"`
	Source                                  string          `json:"source"`
	PricingNotes                            *string         `json:"pricingNotes,omitempty"`
	CapabilityNotes                         *string         `json:"capabilityNotes,omitempty"`
	Notes                                   *string         `json:"notes,omitempty"`
	CreatedAt                               *string         `json:"createdAt,omitempty"`
	UpdatedAt                               *string         `json:"updatedAt,omitempty"`
	CatalogDisplay                          json.RawMessage `json:"catalogDisplay,omitempty"`
}

// CloneProviderModelCatalogItems mirrors the per-item {...item} shallow clone.
func CloneProviderModelCatalogItems(items []ProviderModelCatalogItem) []ProviderModelCatalogItem {
	out := make([]ProviderModelCatalogItem, len(items))
	for i, item := range items {
		cloned := item
		if item.SupportedAPIProtocols != nil {
			cloned.SupportedAPIProtocols = append([]string(nil), item.SupportedAPIProtocols...)
		}
		if item.InputModalities != nil {
			cloned.InputModalities = append([]string(nil), item.InputModalities...)
		}
		if item.OutputModalities != nil {
			cloned.OutputModalities = append([]string(nil), item.OutputModalities...)
		}
		if item.SupportedToolsByProtocol != nil {
			cloned.SupportedToolsByProtocol = make(map[string][]string, len(item.SupportedToolsByProtocol))
			for protocol, tools := range item.SupportedToolsByProtocol {
				cloned.SupportedToolsByProtocol[protocol] = append([]string(nil), tools...)
			}
		}
		if item.SupportedServiceTiers != nil {
			cloned.SupportedServiceTiers = append([]string(nil), item.SupportedServiceTiers...)
		}
		if item.SupportedReasoningEfforts != nil {
			cloned.SupportedReasoningEfforts = append([]string(nil), item.SupportedReasoningEfforts...)
		}
		if item.MediaPricing != nil {
			cloned.MediaPricing = append(json.RawMessage(nil), item.MediaPricing...)
		}
		out[i] = cloned
	}
	return out
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
