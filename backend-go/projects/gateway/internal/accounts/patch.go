package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstransfer"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
)

// PatchChange mirrors AccountManagementPatchChange（REFACTOR-0005 阶段 B 下沉
// accountscore，运行时重置子域审计日志与门面 PATCH 面共用）.
type PatchChange = accountscore.PatchChange

// PatchResult mirrors the PATCH response payload: { id, configRevision,
// changedFields } plus the fields the operation log needs.
type PatchResult struct {
	ID                   string        `json:"id"`
	ConfigRevision       int64         `json:"configRevision"`
	ChangedFields        []string      `json:"changedFields"`
	Name                 string        `json:"-"`
	OwnerSystemAccountID string        `json:"-"`
	Changes              []PatchChange `json:"-"`
	Tags                 []TagSummary  `json:"-"`
	// HealthCheckRequired mirrors the repository outcome the route uses to
	// dispatch the post-commit configuration probe
	// (account-management-patch.repository.ts healthCheckReason).
	HealthCheckRequired bool   `json:"-"`
	HealthCheckReason   string `json:"-"`
	// GroupChanged mirrors groupChanged (the enabled binding row switched);
	// it feeds the gateway runtime invalidation condition
	// (gatewayRuntimeAffected: groupChanged || credentialsChanged || ...).
	GroupChanged bool `json:"-"`
	// DispatchBindingChanged mirrors dispatchBindingChanged（归档
	// account-management-patch.repository.ts:514-516）：调度三字段
	// priority/superPriorityEnabled/fallbackEnabled 的终值偏离行内现值。
	// 与 GroupChanged 一起构成 Node groupStatsAffected 联动条件（授权路径
	// 归档 :1036：groupChanged || dispatchBindingChanged → 提交后分组统计
	// 脏标记 refreshGroupAccountStatsAfterWriteAsync）。
	DispatchBindingChanged bool `json:"-"`
	// BalanceIdentityChanged mirrors balanceIdentityChanged (归档
	// :744-761)：余额查询身份（开关/配置/Key 指纹/base URL/代理）发生变化，
	// 提交后触发余额快照旧代次清理端口。
	BalanceIdentityChanged bool `json:"-"`
	// BackgroundProbeEvent 记录本次补丁的后台自动探测总开关翻转方向：
	// "disabled"（1→0，含状态归一化与特供/锁死/J1 outbox 清理）、"enabled"
	// （0→1）或 ""（未翻转）。路由层据此落专用审计事件，明细在
	// BackgroundProbeDetails。
	BackgroundProbeEvent   string        `json:"-"`
	BackgroundProbeDetails []PatchChange `json:"-"`

	// postCommitBackgroundProbeDisabling / postCommitManualDisableCleanup 是
	// patchBody 在未提交模式下留给父级 fan-out 的提交后动作标记；普通 PATCH
	// 由 patchBody 自己提交并立即消费，不对外暴露。
	postCommitBackgroundProbeDisabling bool
	postCommitManualDisableCleanup     bool
}

// PatchInput is the validated basic-edit payload: the account-edit-basic
// editable field set plus the expectedConfigRevision optimistic lock. Nil
// pointers mean the field was absent (undefined vs null distinction follows
// the Node optional/nullable schema pairs).
type PatchInput struct {
	ExpectedConfigRevision int64
	Name                   *string
	Notes                  *string
	// Status 是用户状态写入：schedulable 由它派生（T91-3 / B1-10），请求体不再
	// 携带 schedulable 入参。
	Status           *string
	ConcurrencyLimit *int
	// RPMLimit 是每分钟请求上限（AI账户每分钟请求上限设计 §6.3）：nil = 缺失键
	// 不改，0 = 显式解除限制；授权实例行提交即 400（与并发同守卫，设计 §3）。
	RPMLimit             *int
	Priority             *int
	SuperPriorityEnabled *bool
	FallbackEnabled      *bool
	Credentials          Credentials
	CredentialsPresent   bool
	// CredentialsPatch marks the credentialsPatch input (BUG-0175 D-164):
	// null patch keys delete fields from the current record, while the legacy
	// credentials input pre-merges through mergeAccountCredentialsForUpdate.
	CredentialsPatch bool
	// SupportedModelItems 是管理 API 的支持项对象载荷（自定义模型与模型映射
	// 设计 §11.2，{model, matchMode}）。SupportedModelsPresent 表示显式提交
	// （整组替换语义）；对象数组是唯一载荷形态。
	SupportedModelItems    []accountscore.SupportedModelInput
	SupportedModelsPresent bool
	HealthCheckModel       *string
	// HealthCheckRederiveOnShrink 与 HealthCheckRegistryDefaultModels 是公开 API
	// （aipublic）更新面的检查模型重派生语义载体（自定义模型与模型映射设计
	// §11.5）：aipublic 更新省略 healthCheckModel 且当前检查模型不在最终 exact
	// 集合内时，不做「模型测试账户拒绝」，而是在同一事务内按
	// HealthCheckRegistryDefaultModels（registry vendor × domain 默认 exact
	// 具体名，由调用方按 vendor + capabilityDomain 取）与最终集合的交集、再退
	// 首个 exact 项重新派生；最终无 exact 项仍 400。管理面 PATCH 不设置这两个
	// 字段，保持 §11.6 收缩语义（连接测试账户首个 exact 重派生、模型测试账户
	// 拒绝）不变。
	HealthCheckRederiveOnShrink      bool
	HealthCheckRegistryDefaultModels []string
	Tags                             []string
	TagsPresent                      bool
	AccountExpiresAt                 *string
	AccountExpiresAtPresent          bool
	AvailabilitySchedule             any
	AvailabilitySchedulePresent      bool
	ClearFailureState                bool
	// ModelMappings mirrors input.modelMappings (accountUpdateSchema).
	ModelMappings        []ModelMapping
	ModelMappingsPresent bool
	// BaseURL 是账户唯一连接的上游版本根（协议单选改造，camelCase baseUrl）：
	// 显式提交时校验该账户 preset 的连接域 URL 契约并写连接行；协议族
	// （preset）不可变，编辑不接受 protocolFamily/connections/端点形态。
	BaseURL *string
	// ProtocolFamily 是协议单选的编辑回显校验入参：携带且 ≠ 行现值 →
	// 400「协议不可更改」；不携带 = 无操作。
	ProtocolFamily        *string
	ProtocolFamilyPresent bool
	// Protocols 是支持协议集合的整替换入参（2026-12-02 账户去供应商化，
	// camelCase protocols，仅 chat 域）：通用账户可跨协议族增删连接；十家
	// 厂商账户限当前 preset 声明面内增减。ProtocolsPresent 表示显式提交。
	Protocols        []string
	ProtocolsPresent bool
	// TestProtocol 是测试协议（camelCase testProtocol）：必须 ∈ 最终支持
	// 协议集合；更新 accounts.protocol_face 与健康检查三件套。
	TestProtocol *string
	// ProxyProfileID mirrors input.proxyProfileId (nullable id tri-state).
	ProxyProfileID        *string
	ProxyProfileIDPresent bool
	// ProxyPoolID mirrors input.proxyPoolId（代理池设计 §8.3，nullable id
	// tri-state）：缺省 = 不修改、null = 清除（含解除绑定）、值 = 设置/改绑。
	// 与 ProxyProfileID 互斥（写入面同时非空 400 proxy_target_conflict）；
	// 绑定/解绑在同一补丁事务内替换/删除粘性租约（§6.1）。
	ProxyPoolID        *string
	ProxyPoolIDPresent bool
	// GroupID mirrors input.groupId (required non-empty string when present).
	GroupID        *string
	GroupIDPresent bool
	// Balance fields mirror input.balanceQueryEnabled / balanceQueryConfig;
	// the config arrives already normalized (canonical JSON) from the body
	// parser, like the Node route.
	BalanceQueryEnabled                        *bool
	BalanceQueryConfigCanonical                *string
	BalanceQueryConfigPresent                  bool
	TemporaryUnavailableContinuousProbeEnabled *bool
	// BackgroundProbeEnabled mirrors the 账户级后台自动探测总开关（总开关设计
	// §2/§4）：nil = 未提交；翻转在补丁事务内做状态归一化（§4）、特供/锁死
	// 自动清理、J1 pending outbox 删除与授权实例传播。授权实例行提交该字段
	// 400（跟随来源账户），媒体域幂等忽略（域不适用）。
	BackgroundProbeEnabled *bool
	// ExpeditedRecoveryEnabled mirrors the expedited-recovery switch (设计
	// §8.1/§9)：false→true 的翻转在补丁事务内做归属名额校验；置 false 与幂等
	// true 不校验。特供消费方是 jobs 恢复道，不进 gatewayRuntimeFields。
	ExpeditedRecoveryEnabled *bool
	// CapabilityDomain 是 M2 域不可变校验的入参（camelCase capabilityDomain）：
	// 携带且 ≠ 行现值 → 400「能力域不可更改」；不携带 = 无操作。域创建后
	// 不可更改（D3），编辑面不允许任何改域路径。
	CapabilityDomain        *string
	CapabilityDomainPresent bool
}

// authorizedInstanceSourceFieldMessage 返回授权实例行被拒绝的来源侧字段文案
// （空串 = 本次补丁只含使用侧字段）。来源账户的资源事实（凭据、连接、代理、
// 模型/映射、健康检查、余额、到期时间、时间计划、探活策略）由来源账户持有，
// 实例只能本地启停、改名/备注/标签、清失败态和绑定自己的分组。
// familyChildBaselineFieldMessage 返回子账户普通 PATCH 中命中父基线字段的
// 第一条提示（空串 = 只改子账户专属字段）。
func familyChildBaselineFieldMessage(input PatchInput) string {
	switch {
	case input.Name != nil:
		return "子账户名称由父账户统一生成，不支持修改"
	case input.BaseURL != nil:
		return "子账户 Base URL 由父账户统一维护，请编辑父账户"
	case input.ProtocolsPresent || input.TestProtocol != nil:
		return "子账户协议配置由父账户统一维护，请编辑父账户"
	case input.GroupIDPresent:
		return "子账户分组由父账户统一维护，请编辑父账户"
	case input.AccountExpiresAtPresent:
		return "子账户到期时间由父账户统一维护，请编辑父账户"
	case input.SupportedModelsPresent:
		return "子账户支持模型由父账户统一维护，请编辑父账户"
	case input.ModelMappingsPresent:
		return "子账户模型别名由父账户统一维护，请编辑父账户"
	case input.HealthCheckModel != nil:
		return "子账户检查模型由父账户统一维护，请编辑父账户"
	case input.ProxyProfileIDPresent || input.ProxyPoolIDPresent:
		return "子账户代理配置由父账户统一维护，请编辑父账户"
	case input.TagsPresent:
		return "子账户标签由父账户统一维护，请编辑父账户"
	case input.AvailabilitySchedulePresent:
		return "子账户时间计划由父账户统一维护，请编辑父账户"
	case input.TemporaryUnavailableContinuousProbeEnabled != nil || input.BackgroundProbeEnabled != nil:
		return "子账户探测开关由父账户统一维护，请编辑父账户"
	case input.CredentialsPresent && familySharedCredentialPresent(input.Credentials):
		return "子账户服务等级、思考级别与错误/响应规则由父账户统一维护，请编辑父账户"
	default:
		return ""
	}
}

func familySharedCredentialPresent(credentials Credentials) bool {
	for _, key := range []string{
		"service_tier_override", "reasoning_effort_override",
		"error_handling_rules", "error_handling_rule_overrides", "response_inspection_rules",
	} {
		if _, exists := credentials[key]; exists {
			return true
		}
	}
	return false
}

func authorizedInstanceSourceFieldMessage(input PatchInput) string {
	switch {
	case input.CredentialsPresent:
		return "授权实例的凭据只读跟随来源账户"
	case input.BaseURL != nil:
		return "授权实例的连接配置只读跟随来源账户"
	case input.ProtocolsPresent || input.TestProtocol != nil:
		return "授权实例的协议配置只读跟随来源账户"
	case input.SupportedModelsPresent:
		return "授权实例的支持模型只读跟随来源账户"
	case input.ModelMappingsPresent:
		return "授权实例的模型映射只读跟随来源账户"
	case input.HealthCheckModel != nil:
		return "授权实例的健康检查配置只读跟随来源账户"
	case input.ProxyProfileIDPresent || input.ProxyPoolIDPresent:
		return "授权实例的代理配置只读跟随来源账户"
	case input.AccountExpiresAtPresent:
		return "授权实例的账户到期时间只读跟随来源账户"
	case input.AvailabilitySchedulePresent:
		return "授权实例的可用时段只读跟随来源账户"
	case input.BalanceQueryEnabled != nil || input.BalanceQueryConfigPresent:
		return "授权实例的余额查询配置只读跟随来源账户"
	case input.TemporaryUnavailableContinuousProbeEnabled != nil:
		return "授权实例的持续恢复探活策略只读跟随来源账户"
	}
	return ""
}

// credentialModesExplicitlyDeclared 判定本次补丁是否显式携带// supported_endpoint_modes 数组（严格声明校验的触发前提）：显式数组 = 声明集
// 的直接提交，归一化结果必须 ⊆ 域允许集；credentialsPatch 删键（present-null）
// 已在补丁准备处就地替换为按域默认集数组（DefaultEndpointModesForDomain），
// 到这里同样以显式数组出现——按域默认集并不保证 ⊆ 域允许集，越界组合由同一
// 严格校验响亮 400；键缺省（absent）= 不重置声明集，不触发本判定。HTTP 面
// 数组解码为 []any；[]string 兼容 store 层直调。
func credentialModesExplicitlyDeclared(input PatchInput) bool {
	if !input.CredentialsPresent {
		return false
	}
	raw, ok := input.Credentials["supported_endpoint_modes"]
	if !ok || raw == nil {
		return false
	}
	switch raw.(type) {
	case []any, []string:
		return true
	}
	return false
}

// accountPatchChangeLabel mirrors accountPatchChangeLabel (credentials.*
// fields collapse to 凭据).
func accountPatchChangeLabel(field string) string {
	if strings.HasPrefix(field, "credentials.") {
		return "凭据"
	}
	switch field {
	case "name":
		return "名称"
	case "notes":
		return "备注"
	case "credentials":
		return "凭据"
	case "status":
		return "状态"
	case "runtimeState":
		return "运行状态"
	case "concurrencyLimit":
		return "并发限制"
	case "rpmLimit":
		return "每分钟请求上限"
	case "priority":
		return "优先级"
	case "superPriorityEnabled":
		return "超级优先"
	case "fallbackEnabled":
		return "降级备用"
	case "supportedModels":
		return "支持模型"
	case "connections":
		return "连接"
	case "healthCheckConnectionPresetCode":
		return "检查连接"
	case "healthCheckModel":
		return "检查模型"
	case "healthCheckEndpointMode":
		return "检查协议"
	case "temporaryUnavailableContinuousProbeEnabled":
		return "持续恢复探活"
	case "backgroundProbeEnabled":
		return "后台自动探测"
	case "expeditedRecoveryEnabled":
		return "特供恢复"
	case "modelMappings":
		return "模型映射"
	case "tags":
		return "标签"
	case "proxyProfileId":
		return "代理"
	case "proxyPoolId":
		return "代理池"
	case "schedulable":
		return "参与调度"
	case "accountExpiresAt":
		return "过期时间"
	case "availabilitySchedule":
		return "时间计划"
	case "groupId":
		return "绑定分组"
	case "balanceQueryEnabled":
		return "余额查询"
	case "balanceQueryConfig":
		return "余额查询配置"
	case "clearFailureState":
		return "异常恢复"
	default:
		return field
	}
}

// Patch mirrors patchAccountManagementAsync restricted to the basic editable
// field set: scope-checked row load, config_revision CAS (409 on mismatch),
// field-wise diff, tags/ models/ search-terms maintenance and the revision
// increment. Returns (nil, nil) when the account is missing or outside the
// access scope.
//
// Patch 外层死锁有界重试（T292）：收缩路径解除引用先于支持项删除，与批量
// 等写口形成「accounts → 支持项」加锁序；同一账户并发 PATCH 理论可 40P01
// 死锁，PG 中止一方。对 40P01 / 40001 做有界重试（与创建事务共用
// retryAccountWriteTx 重试环，T293 抽出），其余错误原样返回。
func (s *Store) Patch(ctx context.Context, accountID string, input PatchInput, access AccessScope) (*PatchResult, error) {
	return retryAccountWriteTx(func() (*PatchResult, error) {
		return s.patchAttempt(ctx, accountID, input, access)
	})
}

// patchAttempt 是 Patch 的单次事务尝试（原 Patch 主体整体改名，内部逻辑、
// CAS 与错误类型保持不变；死锁重试由外层 Patch 承担）。
func (s *Store) patchAttempt(ctx context.Context, accountID string, input PatchInput, access AccessScope) (*PatchResult, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := s.patchBody(ctx, tx, accountID, input, access, true, false)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// patchBody 是账户 PATCH 的单事务主体。commitAndFinish=false 时只写事务并
// 返回结果（提交后动作标记保存在 PatchResult 私有字段），由父级 fan-out 在
// 外层事务提交后统一调用 finishPatchPostCommit；普通 PATCH 直接提交并完成
// 缓存失效/探针投递。
func (s *Store) patchBody(ctx context.Context, tx *sql.Tx, accountID string, input PatchInput, access AccessScope, commitAndFinish bool, allowFamilyBaseline bool) (*PatchResult, error) {
	ctx = ensureCtx(ctx)
	// expectedConfigRevision >= 1 由全部 HTTP 入口先行校验（routes.go
	// patchBody/tagsPatchBody/runtime patchBody、m11_routes.go groupBinding
	// 同判据；aipublic 从行内 config_revision 读入），store 层不再重复。

	scoped := access.ManageableID()
	scopeClause := ""
	args := []any{strings.TrimSpace(accountID)}
	if scoped != "" {
		scopeClause = " AND accounts.system_account_id = ?"
		args = append(args, scoped)
	}
	var row struct {
		id                        string
		configRevision            int64
		systemAccountID           string
		name                      string
		notes                     sql.NullString
		credentialsEncrypted      string
		status                    string
		concurrencyLimit          int
		rpmLimit                  int
		priority                  int
		superPriorityEnabled      int
		fallbackEnabled           int
		schedulable               int
		availabilitySchedule      sql.NullString
		availabilityScheduleGate  sql.NullInt64
		accountExpiresAt          sql.NullString
		lastErrorCode             sql.NullString
		lastErrorMessage          sql.NullString
		lastErrorTraceID          sql.NullString
		cooldownUntil             sql.NullString
		cooldownRetestCount       int
		cooldownRetestObservation sql.NullString
		cooldownRetestGeneration  sql.NullString
		cooldownRetestLastAt      sql.NullString
		cooldownRetestLastCode    sql.NullInt64
		// healthCheckModelID / healthCheckModel：检查模型支持项引用（id）与其
		// 名字反解（自定义模型与模型映射设计 §5.4）。id 由 SQL 直接投影；名字
		// 由支持项 JOIN 反解（NULL 引用 → 空串）。
		healthCheckModelID      sql.NullString
		healthCheckModel        string
		healthCheckEndpointMode string
		// healthCheckConnectionID / currentHealthCheckPreset（B1 断点批）：
		// 行内健康检查连接 id 与其账户内 preset 反解（§8 健康检查三件套的
		// 连接维度现值）。
		healthCheckConnectionID   sql.NullString
		currentHealthCheckPreset  string
		currentBaseURL            string
		providerCode              string
		connectionDriverCode      string
		providerProtocolProfileID string
		protocolCode              string
		protocolVersion           string
		clientCompatibility       string
		proxyProfileID            sql.NullString
		proxyPoolID               sql.NullString
		balanceQueryEnabled       int
		balanceQueryConfigJSON    string
		balanceQueryNextRefreshAt sql.NullString
		temporaryProbeEnabled     int
		nextHealthCheckAt         sql.NullString
		lastHealthCheckAt         sql.NullString
		lastHealthSuccessAt       sql.NullString
		healthCheckFailureCount   int
		healthCheckFailureStart   sql.NullString
		lastHealthStatusCode      sql.NullInt64
		lastHealthErrorCode       sql.NullString
		lastHealthErrorMessage    sql.NullString
		lastHealthTraceID         sql.NullString
		authorizationID           sql.NullString
		expeditedRecoveryEnabled  int
		backgroundProbeEnabled    int
		capabilityDomain          string
		// protocolFace 是账户唯一的协议（revision 41 起 NOT NULL）：凭据影子
		// supported_endpoint_modes 重封时按该协议取完整能力集；COALESCE 投影
		// 使未迁移库 / 原始夹具行按空串走迁移前允许集。
		protocolFace string
		// familyID 非空表示子账户：父基线字段只允许父编辑 fan-out 写入。
		familyID sql.NullString
	}
	err := tx.QueryRowContext(ctx, s.bind(`SELECT accounts.id, accounts.config_revision,
			accounts.system_account_id, accounts.name, accounts.notes,
			accounts.credentials_encrypted, accounts.status, accounts.concurrency_limit,
			accounts.rpm_limit,
			accounts.priority, accounts.super_priority_enabled, accounts.fallback_enabled,
			accounts.schedulable, accounts.availability_schedule_json, accounts.availability_schedule_gate,
			accounts.account_expires_at,
			accounts.last_error_code, accounts.last_error_message, accounts.last_error_trace_id,
			accounts.cooldown_until, accounts.cooldown_retest_failure_count,
			accounts.cooldown_retest_observation_started_at, accounts.cooldown_retest_generation,
			accounts.cooldown_retest_last_at, accounts.cooldown_retest_last_status_code,
			-- 检查模型是支持项引用（自定义模型与模型映射设计 §5.4）：id 列 +
			-- 名字反解（支持项 JOIN；NULL 引用反解为空串）。
			accounts.health_check_supported_model_id,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.health_check_endpoint_mode,
			-- B1 断点批：健康检查连接 id + 其账户内 preset 反解（§8 三件套的
			-- 连接维度现值；id 为 NULL 时反解投影为空串）。
			accounts.health_check_connection_id,
			COALESCE((SELECT account_connections.connection_preset_code
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.id = accounts.health_check_connection_id), '') AS current_health_check_preset,
			COALESCE((SELECT account_connections.base_url
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.account_id = accounts.id
				ORDER BY account_connections.id
				LIMIT 1), '') AS current_base_url,
			-- B4 W2 行为键投影：行为键只读连接驱动列 connection_driver_code
			-- （vendor_code 列停写退役，CHECK 恒等换轨零行为变化）；provider_code
			-- 已退役，不存在旧列回落（驱动值域与旧 providerCode 同名，NULL 归一空串）。
			COALESCE(accounts.connection_driver_code, '') AS provider_code,
			COALESCE(accounts.connection_driver_code, '') AS connection_driver_code,
			`+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
			`+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version, '' AS client_compatibility,
			accounts.proxy_profile_id,
			accounts.proxy_pool_id,
			accounts.balance_query_enabled, accounts.balance_query_config_json,
			accounts.balance_query_next_refresh_at,
			accounts.temporary_unavailable_continuous_probe_enabled, accounts.next_health_check_at,
			accounts.last_health_check_at, accounts.last_health_success_at,
			accounts.health_check_failure_count, accounts.health_check_failure_started_at,
			accounts.last_health_check_status_code, accounts.last_health_check_error_code,
			accounts.last_health_check_error_message, accounts.last_health_check_trace_id,
			accounts.authorization_instance_authorization_id,
			accounts.expedited_recovery_enabled, accounts.background_probe_enabled, accounts.capability_domain,
			COALESCE(accounts.protocol_face, '') AS protocol_face, accounts.family_id
		FROM `+s.table("accounts")+` accounts
		WHERE accounts.id = ?
			AND accounts.deleted_at IS NULL`+scopeClause+`
		LIMIT 1`), args...).Scan(
		&row.id, &row.configRevision, &row.systemAccountID, &row.name, &row.notes,
		&row.credentialsEncrypted, &row.status, &row.concurrencyLimit,
		&row.rpmLimit,
		&row.priority, &row.superPriorityEnabled, &row.fallbackEnabled, &row.schedulable,
		&row.availabilitySchedule, &row.availabilityScheduleGate, &row.accountExpiresAt, &row.lastErrorCode,
		&row.lastErrorMessage, &row.lastErrorTraceID, &row.cooldownUntil,
		&row.cooldownRetestCount, &row.cooldownRetestObservation, &row.cooldownRetestGeneration,
		&row.cooldownRetestLastAt, &row.cooldownRetestLastCode,
		&row.healthCheckModelID, &row.healthCheckModel, &row.healthCheckEndpointMode,
		&row.healthCheckConnectionID, &row.currentHealthCheckPreset, &row.currentBaseURL, &row.providerCode,
		&row.connectionDriverCode,
		&row.protocolCode, &row.protocolVersion,
		&row.clientCompatibility, &row.proxyProfileID, &row.proxyPoolID, &row.balanceQueryEnabled,
		&row.balanceQueryConfigJSON, &row.balanceQueryNextRefreshAt, &row.temporaryProbeEnabled,
		&row.nextHealthCheckAt,
		&row.lastHealthCheckAt, &row.lastHealthSuccessAt, &row.healthCheckFailureCount,
		&row.healthCheckFailureStart, &row.lastHealthStatusCode, &row.lastHealthErrorCode,
		&row.lastHealthErrorMessage, &row.lastHealthTraceID, &row.authorizationID,
		&row.expeditedRecoveryEnabled, &row.backgroundProbeEnabled, &row.capabilityDomain, &row.protocolFace, &row.familyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// 供应商解耦（设计 §2.1）：provider_protocol_profile_id 列已退役，协议档案
	// 由账户健康检查连接的 preset 按 registry 唯一映射派生（20 preset 全覆盖）。
	if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
		row.providerProtocolProfileID = profileID
	}
	// 说明：此处曾有一道 `!access.CanAccessAll() && row.systemAccountID !=
	// access.ViewerID` 的越权守卫，但非管理员查询已带
	// `system_account_id = manageableID()` 过滤、管理员恒可访问，条件恒为
	// 假，属于不可达防御代码，w13a 移除。
	if row.configRevision != input.ExpectedConfigRevision {
		return nil, &RevisionConflictError{Message: RevisionConflictMessage}
	}
	// Binding an authorized instance to the receiver's group is an explicit
	// receiver action; the management surface may never perform it (including
	// unbinding). Administrators use authorization-center governance actions.
	if access.IsAdmin && input.GroupIDPresent && row.authorizationID.Valid {
		return nil, &ValidationError{
			Code:    "authorization_binding_forbidden",
			Message: "管理员不能代接收方绑定或解绑授权账户，请由接收方自行操作",
		}
	}
	// 授权实例的来源侧配置只读跟随来源账户（核心功能设计「授权实例」节）：
	// 通用 PATCH 只接受使用侧字段（名称/备注/状态/标签/清失败态/本地分组绑定），
	// 凭据、连接、代理、模型/映射、健康检查、余额、到期时间、时间计划与探活
	// 策略一旦提交即 400。此前仅调度字段与后台探测开关有守卫，凭据/连接会因
	// 实例占位符不可解密落到 500（安全审计 SEC3），代理/模型/到期时间则被静默
	// 写入实例行。
	if row.authorizationID.Valid {
		if message := authorizedInstanceSourceFieldMessage(input); message != "" {
			return nil, &ValidationError{Message: message, Code: "authorized_instance_source_field_rejected"}
		}
	}
	// 子账户父基线只读（父子账户设计 §7.3/§10.3）：Base URL、分组、到期、
	// 协议/模型/映射/检查模型/代理/标签/时间计划/探测开关与策略与模型凭据
	// 均由父编辑 fan-out 写入；普通账户 PATCH 直写子账户时拒绝。父编辑内部
	// fan-out 以 allowFamilyBaseline=true 调用 patchBody。
	if row.familyID.Valid && !allowFamilyBaseline {
		if message := familyChildBaselineFieldMessage(input); message != "" {
			return nil, &ValidationError{Message: message, Code: "family_baseline_field_rejected"}
		}
	}
	// 归档 patchAccountFailureStateInTransaction（account-management-patch
	// .repository.ts:1116-1119）：clearFailureState=true 是独立的重新检查/
	// 异常恢复命令，只允许伴随 expectedConfigRevision（以及 Go 编辑面不存在的
	// 内部 runtimeResetRequireUnlocked 栅栏），与任何字段修改混交时以归档
	// 文案拒绝（ValidationError → 400，与归档普通 Error → badRequest(400)
	// 一致）。放在 revision CAS 之后对齐归档顺序：过期版本先返回 409。
	if input.ClearFailureState && patchHasMixedEditField(input) {
		return nil, &ValidationError{Message: "重新检查或异常恢复不能与账户字段修改同时提交"}
	}
	// 健康检查仅保留单一检查模型（协议单选改造）：连接与端点形态由账户唯一
	// 连接派生，PATCH 只接受 healthCheckModel，不再要求旧三件套同现。
	// M2 域不可变（D3，计划 §服务端统一校验）：body 携带 capabilityDomain 且
	// ≠ 行现值 → 400；不携带 = 无操作。域创建后不可更改，编辑面没有改域路径。
	if input.CapabilityDomainPresent {
		requested := ""
		if input.CapabilityDomain != nil {
			requested = strings.TrimSpace(*input.CapabilityDomain)
		}
		if requested != row.capabilityDomain {
			return nil, &ValidationError{Message: "能力域不可更改"}
		}
	}
	// 协议编辑（2026-12-02 账户去供应商化）：protocols / testProtocol 走下方
	// 连接整替换；旧 protocolFamily 键仅在未提交新协议键时做回显校验（≠ 当前
	// 测试协议所属族 → 400），提交新协议键时忽略旧校验键。
	if input.ProtocolFamilyPresent && !input.ProtocolsPresent && input.TestProtocol == nil {
		currentFamily, ok := contracts.ProtocolFamilyForPreset(row.currentHealthCheckPreset)
		requested := ""
		if input.ProtocolFamily != nil {
			requested = strings.ToLower(strings.TrimSpace(*input.ProtocolFamily))
		}
		if !ok || requested != currentFamily {
			return nil, &ValidationError{Message: "协议不可更改"}
		}
	}

	now := s.now()
	nowISO := isoMillis(now)

	// 人工恢复目标状态（BUG-0288）：clearFailureState 是显式人工确认——冷却态
	// 直接恢复调度（与授权实例 patchAuthorizedDispatchTx 的 clearFailure→
	// active+schedulable 同语义），error 进入待检查复检；目标仍受时间计划与
	// 套餐到期约束，由既有状态机统一裁定。开启后台探测的账户（含媒体域，
	// 2026-11-21 起由连通性健康检查通道承担）error 人工恢复落 pending_test；
	// 手动模式（总开关设计 §7，二轮复审 Major-1 补漏）异常恢复直接写 active，
	// 不经过 pending_test、不投递后台检查。
	clearFailureRestoreTarget := ""
	if input.ClearFailureState {
		switch row.status {
		case "error":
			if row.backgroundProbeEnabled == 0 {
				clearFailureRestoreTarget = "active"
			} else {
				clearFailureRestoreTarget = "pending_test"
			}
		case "temporary_unavailable", "rate_limited":
			clearFailureRestoreTarget = "active"
		}
	}
	// 2026-11-03 时间计划闸门解耦（《时间计划闸门与账户状态解耦设计》§4.2）：
	// 人工恢复是管理事实，不再受时间计划门限制——status 恢复到目标状态，是否
	// 可调度由派生闸门 availability_schedule_gate 表达（时段外恢复为
	// active+gate=0，展示「正常 · 非时间段」）。

	changes := []PatchChange{}
	addChange := func(field string, before, after any) {
		changes = append(changes, PatchChange{Field: field, Before: before, After: after})
	}
	sets := []string{}
	setArgs := []any{}

	// 后台自动探测总开关翻转（AI账户后台自动探测总开关设计 §2/§4）：授权实例
	// 行只读跟随来源账户，提交即 400（先于域判定——实例只读是无条件契约）；
	// 2026-11-21 起图像/音频/视频统一适用该开关（媒体域由连通性健康检查通道
	// 执行自动探测）。翻转副作用（状态归一化、特供/锁死清理、J1 outbox 删除、
	// 实例传播）在下方各写段按 backgroundProbeDisabling /
	// backgroundProbeEnabling 分臂执行。
	backgroundProbeNext := row.backgroundProbeEnabled
	backgroundProbeDisabling := false
	backgroundProbeEnabling := false
	if input.BackgroundProbeEnabled != nil {
		if row.authorizationID.Valid && row.authorizationID.String != "" {
			return nil, &ValidationError{Message: "授权实例跟随来源账户", Code: "authorized_instance_background_probe_follows_source"}
		}
		next := 0
		if *input.BackgroundProbeEnabled {
			next = 1
		}
		if next != row.backgroundProbeEnabled {
			backgroundProbeNext = next
			backgroundProbeDisabling = next == 0
			backgroundProbeEnabling = next == 1
			addChange("backgroundProbeEnabled", row.backgroundProbeEnabled == 1, *input.BackgroundProbeEnabled)
			sets = append(sets, "background_probe_enabled = ?")
			setArgs = append(setArgs, next)
		}
	}

	// Health-relevant change tracking (Node account-management-patch.repository.ts
	// :356-360, 575-582, 677-694): a connection change (proxy switch, base URL
	// change or API Key pool membership rotation) resets the persisted health
	// projection; credentials/proxy/supported-models/model-mappings/health
	// check config changes clear next_health_check_at and the route dispatches
	// the post-commit configuration probe.
	credentialsChanged := false
	endpointModesChanged := false
	// credentialModesSynced 标记仅提交 connections 时凭据影子副本
	// supported_endpoint_modes 已按最终 enabled 连接集合同步重封；最终凭据
	// 解析必须返回重封后的记录（下方 resolveFinalCredentials）。
	credentialModesSynced := false
	// balanceIdentityChangedFlag 供提交后的余额快照清理端口使用（缺口 2）。
	balanceIdentityChangedFlag := false
	// 连接面拆分（归档 :556-579）：connectionChanged 在凭据/代理两段之后按
	// proxyChanged || baseURLChanged || apiKeyMembershipChanged 组装，见下方
	// 状态机分支。connections 整替换同样是连接事实变化，必须并入终值；
	// resolvedPatchConnections 保留到凭据段外层，供 connections-only 请求同步
	// 凭据影子副本。
	proxyChanged := false
	baseURLChanged := false
	// apiKeyMembershipChanged 在单 Key 契约下承载「api_key 值变化」语义
	// （多 key 退役设计 §5.2），沿用既有 pending_test 联动状态机。
	apiKeyMembershipChanged := false
	connectionChanged := false
	supportedModelsChanged := false
	modelMappingsChanged := false
	healthCheckModelChanged := false

	// 运行态列族单赋值通道：Node 的 mainColumns Map 对同一列后写覆盖先写
	// （runtime-state 归一化先落，bounded recovery 臂随后覆盖）。Go 的
	// sets 是平铺列表，这里用 order+map 复刻"同列仅保留最后一次赋值"。
	runtimeColumnClauses := map[string]string{}
	runtimeColumnArgs := map[string][]any{}
	runtimeColumnOrder := []string{}
	setRuntimeColumn := func(column string, value any) {
		if _, seen := runtimeColumnClauses[column]; !seen {
			runtimeColumnOrder = append(runtimeColumnOrder, column)
		}
		if value == nil {
			runtimeColumnClauses[column] = column + " = NULL"
			runtimeColumnArgs[column] = nil
			return
		}
		runtimeColumnClauses[column] = column + " = ?"
		runtimeColumnArgs[column] = []any{value}
	}

	if input.ClearFailureState {
		addChange("clearFailureState", false, true)
		setRuntimeColumn("last_error_code", nil)
		setRuntimeColumn("last_error_message", nil)
		setRuntimeColumn("last_error_trace_id", nil)
		setRuntimeColumn("cooldown_until", nil)
		setRuntimeColumn("health_check_failure_count", 0)
		setRuntimeColumn("health_check_failure_started_at", nil)
		setRuntimeColumn("cooldown_retest_failure_count", 0)
		setRuntimeColumn("cooldown_retest_observation_started_at", nil)
		// 归档 patchAccountFailureStateInTransaction：观察起点清空时代际同步
		// 清空；悬挂代际会让 jobs direct input 把候选判为 cooldown fence 无效。
		setRuntimeColumn("cooldown_retest_generation", nil)
		setRuntimeColumn("cooldown_retest_last_at", nil)
		setRuntimeColumn("cooldown_retest_last_status_code", nil)
	}

	// 授权实例名称级联的目标名与变更标志（归档 :801-805 的 rename 臂在
	// 事务内读取 row.name !== nextName）。
	nextName := row.name
	nameChanged := false
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			return nil, &ValidationError{Message: "账户名称不能为空"}
		}
		if len([]rune(name)) > maxAccountNameLength {
			return nil, &ValidationError{Message: "账户名称不能超过 128 个字符"}
		}
		if name != row.name {
			nextName = name
			nameChanged = true
			addChange("name", row.name, name)
			sets = append(sets, "name = ?")
			setArgs = append(setArgs, name)
		}
	}
	if input.Notes != nil {
		trimmed := strings.TrimSpace(*input.Notes)
		var next sql.NullString
		if trimmed != "" {
			next = sql.NullString{String: trimmed, Valid: true}
		}
		if next.Valid != row.notes.Valid || next.String != row.notes.String {
			addChange("notes", nullPtrString(row.notes), nullPtrString(next))
			sets = append(sets, "notes = ?")
			setArgs = append(setArgs, next)
		}
	}
	if input.Status != nil {
		if !accountStatusValues[*input.Status] {
			return nil, &ValidationError{Message: "账户状态无效"}
		}
		// 归档 assertStatusMutationAllowed：编辑面只接受 active/pending_test/
		// disabled、同值改写，以及 active → temporary_unavailable 的人工隔离；
		// 状态列写入在连接组装后的状态机分支统一处理。
		if err := assertStatusMutationAllowed(row.status, *input.Status); err != nil {
			return nil, err
		}
		// 手动模式二态校验（总开关设计 §4）：按本次请求翻转后的开关终值判定，
		// 手动模式账户不接受过程态状态（开启翻转 0→1 与 pending_test 提交
		// 同请求时按开启后的语义放行）。
		if backgroundProbeNext == 0 && accountscore.ManualModeForbiddenStatuses[*input.Status] {
			return nil, &ValidationError{Message: "手动模式账户只允许正常、异常或停用状态"}
		}
	}
	// T62 深度排查（2026-10-24）：授权实例的调度字段（并发上限/优先级/超级
	// 优先/降级备用）只允许经 authorized-dispatch 专用接口写入分组绑定的
	// local_*（核心功能设计「授权实例」节；前端对应控件已禁用）——通用 PATCH
	// 对实例行写 accounts.* 调度标记违反「实例不写账户级调度标记」契约，且会
	// 经 BUG-0258 臂把实例 local_* 覆盖成实例 accounts 值，这里统一拒绝。
	if row.authorizationID.Valid {
		if input.ConcurrencyLimit != nil || input.RPMLimit != nil || input.Priority != nil || input.SuperPriorityEnabled != nil || input.FallbackEnabled != nil {
			return nil, &ValidationError{Message: "授权实例的调度配置（并发上限/每分钟请求上限/优先级/超级优先/降级备用）请使用授权实例专用接口修改", Code: "authorized_instance_dispatch_field_rejected"}
		}
	}
	if input.ConcurrencyLimit != nil {
		if *input.ConcurrencyLimit < 1 || *input.ConcurrencyLimit > accountscore.MaxInt4 {
			return nil, &ValidationError{Message: "并发限制必须是 1 到 2147483647 的整数"}
		}
		if *input.ConcurrencyLimit != row.concurrencyLimit {
			addChange("concurrencyLimit", row.concurrencyLimit, *input.ConcurrencyLimit)
			sets = append(sets, "concurrency_limit = ?")
			setArgs = append(setArgs, *input.ConcurrencyLimit)
		}
	}
	// 每分钟请求上限（AI账户每分钟请求上限设计 §6.3）：整数且 0..int4 上界，
	// 0 = 解除限制；缺失键不改（上方 nil 判定），同值幂等不落变更。DR-37：
	// 超出 int4 必须在写面 400，不能落到数据库报错变成 500。
	if input.RPMLimit != nil {
		if *input.RPMLimit < 0 || *input.RPMLimit > accountscore.MaxRPMLimit {
			return nil, &ValidationError{Message: "每分钟请求上限必须是 0 到 2147483647 的整数"}
		}
		if *input.RPMLimit != row.rpmLimit {
			addChange("rpmLimit", row.rpmLimit, *input.RPMLimit)
			sets = append(sets, "rpm_limit = ?")
			setArgs = append(setArgs, *input.RPMLimit)
		}
	}
	if input.Priority != nil {
		if *input.Priority < 0 || *input.Priority > accountscore.MaxInt4 {
			return nil, &ValidationError{Message: "优先级必须是 0 到 2147483647 的整数"}
		}
		if *input.Priority != row.priority {
			addChange("priority", row.priority, *input.Priority)
			sets = append(sets, "priority = ?")
			setArgs = append(setArgs, *input.Priority)
		}
	}
	// 互斥终值校验（核心功能设计：降级备用和超级优先不能同时开启）：请求未
	// 携带的字段并入行内现值后再判，与 m11_authorized_dispatch 同款语义——
	// 只比双输入会漏掉"行内已开 A、请求单开 B"的组合（列表菜单单字段 PATCH
	// 正是只带一个布尔字段的通道）。
	nextSuperPriorityOn := row.superPriorityEnabled == 1
	if input.SuperPriorityEnabled != nil {
		nextSuperPriorityOn = *input.SuperPriorityEnabled
	}
	nextFallbackOn := row.fallbackEnabled == 1
	if input.FallbackEnabled != nil {
		nextFallbackOn = *input.FallbackEnabled
	}
	if nextSuperPriorityOn && nextFallbackOn {
		return nil, &ValidationError{Message: "超级优先和降级备用不能同时开启"}
	}
	if input.SuperPriorityEnabled != nil {
		next := boolInt(*input.SuperPriorityEnabled)
		if next != row.superPriorityEnabled {
			addChange("superPriorityEnabled", row.superPriorityEnabled == 1, *input.SuperPriorityEnabled)
			sets = append(sets, "super_priority_enabled = ?")
			setArgs = append(setArgs, next)
		}
	}
	if input.FallbackEnabled != nil {
		next := boolInt(*input.FallbackEnabled)
		if next != row.fallbackEnabled {
			addChange("fallbackEnabled", row.fallbackEnabled == 1, *input.FallbackEnabled)
			sets = append(sets, "fallback_enabled = ?")
			setArgs = append(setArgs, next)
		}
	}
	// 调度绑定终值派生（归档 account-management-patch.repository.ts:494-516）：
	// 三个终值取输入或行内现值（Go 编辑面无 Node 的互斥自动让位归一化，
	// 双真已由上方互斥终值校验拒绝），任一偏离现值即 dispatchBindingChanged；
	// 未换组时驱动下方 group_accounts 绑定列同步（else 分支），换组时作为
	// replaceGroupBinding 的入参（归档 :830-834 传 next 值）。
	nextPriority := row.priority
	if input.Priority != nil {
		nextPriority = *input.Priority
	}
	nextSuperPriority := row.superPriorityEnabled
	if input.SuperPriorityEnabled != nil {
		nextSuperPriority = boolInt(*input.SuperPriorityEnabled)
	}
	nextFallback := row.fallbackEnabled
	if input.FallbackEnabled != nil {
		nextFallback = boolInt(*input.FallbackEnabled)
	}
	dispatchBindingChanged := nextPriority != row.priority ||
		nextSuperPriority != row.superPriorityEnabled ||
		nextFallback != row.fallbackEnabled
	// schedulable 的写入移到状态机分支（归档 :596-600 的 nextSchedulable
	// 归一化：过期/强制关调度状态压为 false，其余状态变化恢复 true）。
	// 归档 :583-590 的状态机输入：过期时间变化、时间计划变化与其派生状态。
	// 无过期输入时 nextExpiresAt 取行内现值（启用守卫按现值判断）。
	nextExpiresAt := row.accountExpiresAt
	expiresAtChanged := false
	if input.AccountExpiresAtPresent {
		var next sql.NullString
		if input.AccountExpiresAt != nil && strings.TrimSpace(*input.AccountExpiresAt) != "" {
			canonical, valid := canonicalRFC3339(*input.AccountExpiresAt)
			if !valid {
				return nil, &ValidationError{Message: "账户套餐到期时间必须是有效时间字符串"}
			}
			next = sql.NullString{String: canonical, Valid: true}
		}
		nextExpiresAt = next
		if next.Valid != row.accountExpiresAt.Valid || next.String != row.accountExpiresAt.String {
			expiresAtChanged = true
			addChange("accountExpiresAt", nullPtrString(row.accountExpiresAt), nullPtrString(next))
			sets = append(sets, "account_expires_at = ?")
			setArgs = append(setArgs, next)
		}
	}
	if input.AvailabilitySchedulePresent {
		schedule, err := NormalizeSchedule(input.AvailabilitySchedule)
		if err != nil {
			return nil, err
		}
		var next sql.NullString
		if raw, ok := ScheduleJSON(schedule); ok {
			next = sql.NullString{String: raw, Valid: true}
		}
		if next.Valid != row.availabilitySchedule.Valid || next.String != row.availabilitySchedule.String {
			addChange("availabilitySchedule", parseScheduleOrNull(row.availabilitySchedule), schedule)
			// 计划变化只重算闸门（设计 §4.2）：计划清除 / 未启用写 NULL（闸门
			// 恒开），否则按时段落 1/0；status 保持状态机裁定值不变。
			sets = append(sets, "availability_schedule_json = ?", "availability_schedule_next_check_at = ?",
				"availability_schedule_gate = ?")
			setArgs = append(setArgs, next, scheduleNextCheckArg(schedule, now), ScheduleGateValue(schedule, now))
		}
	}
	// 人工恢复（clearFailureState）不带计划入参时，闸门按行内计划现值在当前时刻
	// 重算（设计 §4.2「gate 由计划事实决定」）；与行内现值一致则不写列，避免
	// 无谓的 revision 变化。带计划入参的分支已在上段同事务写入。
	if clearFailureRestoreTarget != "" && !input.AvailabilitySchedulePresent {
		gate := ScheduleGateValue(parseScheduleOrNull(row.availabilitySchedule), now)
		if gate != row.availabilityScheduleGate {
			sets = append(sets, "availability_schedule_gate = ?")
			setArgs = append(setArgs, gate)
		}
	}

	// Proxy profile / proxy pool（代理池设计 §8.3）：各自 nullable id tri-state
	//（缺省 = 不修改、null = 清除该目标、值 = 设置），两者互斥（写入面同时
	// 非空 400 proxy_target_conflict）。设置目标必须解析到 enabled 的代理/池；
	// 池绑定/解绑在同一补丁事务内替换/删除粘性租约（§6.1，锁序 池→账户，
	// 池行 FOR UPDATE 先于下方 accounts UPDATE）；直接代理绑定不得残留租约。
	// 计入连接面变化（connectionChanged）与余额身份（§10.3）。
	profileSubmitted := false
	poolSubmitted := false
	var requestedProfile *string
	var requestedPool *string
	if input.ProxyProfileIDPresent && input.ProxyProfileID != nil {
		trimmed := strings.TrimSpace(*input.ProxyProfileID)
		if trimmed == "" {
			return nil, &ValidationError{Message: "代理配置无效"}
		}
		requestedProfile = &trimmed
		profileSubmitted = true
	}
	if input.ProxyPoolIDPresent && input.ProxyPoolID != nil {
		trimmed := strings.TrimSpace(*input.ProxyPoolID)
		if trimmed == "" {
			return nil, &ValidationError{Message: "代理池配置无效"}
		}
		requestedPool = &trimmed
		poolSubmitted = true
	}
	if profileSubmitted && poolSubmitted {
		return nil, proxyTargetConflictError()
	}
	// proxyLeasePlan 汇总本次补丁的租约动作（在 accounts UPDATE 之后执行，
	// 届时账户行已持有锁且 proxy_pool_id 列已是新值）：
	//   assign = 绑定/改绑池（写/替换租约，reason=pool_reassigned）
	//   clear  = 解绑/改走直接代理（删除租约；直接代理不残留租约）
	proxyLeaseAction := ""
	proxyLeasePoolID := ""
	proxyLeaseMember := ""
	switch {
	case poolSubmitted:
		changed := !row.proxyPoolID.Valid || row.proxyPoolID.String != *requestedPool
		if changed {
			// 池行锁先于账户 UPDATE（锁序 池→账户→租约）；§8.6 校验与成员
			// 选择同事务执行。健康全 dead 允许绑定但无租约（§6.1）。
			if err := s.lockProxyPoolForWrite(ctx, tx, *requestedPool); err != nil {
				return nil, err
			}
			memberID, err := s.selectProxyPoolMemberForWrite(ctx, tx, *requestedPool)
			if err != nil {
				return nil, err
			}
			proxyLeaseAction = "assign"
			proxyLeasePoolID = *requestedPool
			proxyLeaseMember = memberID
			next := sql.NullString{String: *requestedPool, Valid: true}
			proxyChanged = true
			addChange("proxyPoolId", nullPtrString(row.proxyPoolID), nullPtrString(next))
			sets = append(sets, "proxy_pool_id = ?")
			setArgs = append(setArgs, next)
			if row.proxyProfileID.Valid && row.proxyProfileID.String != "" {
				// 至多一个非空（§4.4 CHECK）：改绑池清除既有直接代理。
				sets = append(sets, "proxy_profile_id = NULL")
			}
		}
	case profileSubmitted:
		changed := !row.proxyProfileID.Valid || row.proxyProfileID.String != *requestedProfile
		if changed {
			enabled, err := s.resolveEnabledProxyProfile(ctx, tx, *requestedProfile)
			if err != nil {
				return nil, err
			}
			if !enabled {
				return nil, &ValidationError{Message: "代理不存在或已停用，请选择一个已启用的代理"}
			}
			// 直接代理绑定不得残留池租约（协调人约束 + §4.3/§6.5）：改绑
			// 直接代理时删除既有租约并清空池列。
			proxyChanged = true
			addChange("proxyProfileId", nullPtrString(row.proxyProfileID),
				nullPtrString(sql.NullString{String: *requestedProfile, Valid: true}))
			sets = append(sets, "proxy_profile_id = ?")
			setArgs = append(setArgs, sql.NullString{String: *requestedProfile, Valid: true})
			if row.proxyPoolID.Valid && row.proxyPoolID.String != "" {
				proxyLeaseAction = "clear"
				sets = append(sets, "proxy_pool_id = NULL")
			}
		}
	case input.ProxyProfileIDPresent:
		// proxyProfileId:null = 清除直接代理（旧三态行为）；若同时提交
		// proxyPoolId:null，则两列一起解除绑定（§8.3）。非空值已在
		// profileSubmitted 分支处理。
		if row.proxyProfileID.Valid && row.proxyProfileID.String != "" {
			proxyChanged = true
			addChange("proxyProfileId", nullPtrString(row.proxyProfileID), nil)
			sets = append(sets, "proxy_profile_id = NULL")
		}
		if input.ProxyPoolIDPresent {
			if row.proxyPoolID.Valid && row.proxyPoolID.String != "" {
				proxyLeaseAction = "clear"
				proxyChanged = true
				addChange("proxyPoolId", nullPtrString(row.proxyPoolID), nil)
				sets = append(sets, "proxy_pool_id = NULL")
			}
		}
	case input.ProxyPoolIDPresent:
		// proxyPoolId:null = 清除该目标（与 proxyProfileId:null 同时提交 =
		// 解除绑定，§8.3）。行内无池绑定时为幂等 no-op。
		if row.proxyPoolID.Valid && row.proxyPoolID.String != "" {
			proxyLeaseAction = "clear"
			proxyChanged = true
			addChange("proxyPoolId", nullPtrString(row.proxyPoolID), nil)
			sets = append(sets, "proxy_pool_id = NULL")
		}
	}

	// patchAccountUsesConnectionTest 按补丁后的凭据形态判定账户是否属于连接测试
	// 口径（媒体域恒 true；chat 域看是否只声明非对话形态）。连接测试账户不读
	// 检查模型，检查形态也不参与模型能力校验。
	patchAccountUsesConnectionTest := func() (bool, error) {
		var creds Credentials
		if err := DecryptJSON(s.secret, row.credentialsEncrypted, &creds); err != nil {
			return false, err
		}
		if input.CredentialsPresent {
			for key, value := range input.Credentials {
				creds[key] = value
			}
		}
		return accountscore.UsesConnectionHealthCheck(row.capabilityDomain, credentialEndpointModes(creds)), nil
	}

	// 支持项 / 检查模型（自定义模型与模型映射设计 §5/§11.6 PATCH 收缩规则）：
	//   - 显式提交支持项集合 → 整组替换；语法/数量/exact 锚点由
	//     buildSupportModelSet 校验（目录不是门禁，§3）。
	//   - 收缩三路：本次显式提交的映射引用被移除项 → 409
	//     account_support_item_in_use 整单拒绝；未随单提交的遗留映射引用被移除
	//     项 → 级联删除并在 changedFields 披露（syncAccountSupportedItems 返回
	//     级联清单）；检查模型引用被删 → 模型测试账户未提交新检查模型则拒绝，
	//     连接测试账户由后端在最终 exact 支持项中重派生（派生失败整单拒绝）。
	//   - 新增支持项与未随单提交的遗留映射源同名/通配重叠 → 409
	//     account_public_model_conflict（§11.6：不静默删除映射）。
	// patchFinalItems 是本补丁生效后的最终支持项集合（未提交收缩时为库中现
	// 集合），供映射校验与检查模型成员校验共用；patchCascadedMappings 承载
	// 级联删除的映射源披露。
	patchDeclarationRetired := accountscore.EndpointModesDeclarationRetired(row.capabilityDomain)
	// 协议 / 连接整替换的触发条件提前到支持项装载之前：映射复核与健康三字段
	// 都依赖 patchFinalItems，不能只在提交支持项/映射时装载（带映射账户仅改
	// protocols/testProtocol/通用账户 baseUrl 会被空集合误拒）。
	protocolEditRequested := input.ProtocolsPresent || input.TestProtocol != nil
	genericBaseURLOnly := row.providerCode == contracts.VendorGeneric && input.BaseURL != nil && !protocolEditRequested
	patchFinalItems := []accountscore.SupportedModelInput{}
	patchCascadedMappings := []string{}
	// 消费方前置加载：支持项/检查模型块、既有映射的连接替换重校验（§11.6）
	// 与映射单独保存共用 patchFinalItems——三者任一出现都要先载入库中现集合
	//（SupportedModelsPresent 分支随后覆盖为 next；成本一次 SELECT）。
	if input.HealthCheckModel != nil ||
		input.SupportedModelsPresent || input.ModelMappingsPresent ||
		protocolEditRequested || genericBaseURLOnly {
		currentItems, err := s.currentAccountSupportedItems(ctx, tx, row.id)
		if err != nil {
			return nil, err
		}
		patchFinalItems = currentItems
		if input.SupportedModelsPresent {
			next, err := buildSupportModelSet(input.SupportedModelItems)
			if err != nil {
				return nil, err
			}
			if !supportModelItemsEqual(currentItems, next) {
				nextNames := map[string]bool{}
				for _, item := range next {
					nextNames[item.Model] = true
				}
				removedNames := map[string]bool{}
				for _, item := range currentItems {
					if !nextNames[item.Model] {
						removedNames[item.Model] = true
					}
				}
				// 收缩路一：本次显式提交的映射引用被移除项 → 409 整单拒绝。
				if input.ModelMappingsPresent {
					for _, raw := range input.ModelMappings {
						mapping := normalizeModelMappingForWrite(raw)
						if removedNames[mapping.TargetSupportedModel] {
							return nil, &ValidationError{Code: codeSupportItemInUse, Message: fmt.Sprintf("支持模型 %s 仍被本次提交的模型映射 %s（%s）引用：请保留该支持模型，或先删除/改指该映射", mapping.TargetSupportedModel, mapping.SourceModel, mapping.SourceEndpointFamily)}
						}
					}
				} else {
					// 收缩路二 + 遮蔽门：未随单提交的遗留映射，引用被移除项的
					// 级联删除（sync 内执行），幸存映射源与新增支持项重叠则 409。
					legacyMappings, err := s.loadAccountModelMappings(ctx, tx, row.id)
					if err != nil {
						return nil, err
					}
					for _, mapping := range legacyMappings {
						if removedNames[mapping.TargetSupportedModel] {
							continue
						}
						for _, item := range next {
							if supportNamesOverlap(mapping.SourceMatchMode, mapping.SourceModel, item.MatchMode, item.Model) {
								return nil, &ValidationError{Code: codeAccountPublicModelConflict, Message: fmt.Sprintf("新增支持模型 %s 与既有模型映射源 %s 同名或通配重叠，一个名字在一个账户内只能是直连声明或别名之一，请先删除或改指该映射", item.Model, mapping.SourceModel)}
							}
						}
					}
				}
				addChange("supportedModels", supportModelSetNames(currentItems), supportModelSetNames(next))
				// §5.4 事务序：引用解除先于支持项删除。检查模型引用的支持项将被移除时，
				// 先在同一事务内解除 accounts.health_check_supported_model_id（守护触发器
				// DEFERRABLE INITIALLY DEFERRED，提交前由下方收缩路三或 HealthCheckModel 臂
				// 回填），否则 syncAccountSupportedItems 的 DELETE 会立即触发不可延迟外键
				// accounts_health_check_supported_model_fk（SQLSTATE 23503，生产 PATCH 500）。
				// removedNames 与 syncAccountSupportedItems 内部是同一 current/next 快照按
				// 名字 diff，判定一致（upstream_model 经字符白名单，无首尾空白）；解除带
				// 原引用值守卫，不覆盖并发写入的新引用。
				// 不变量：解除后有意不回写内存 row.healthCheckModelID——下方收缩路三仍按
				// 该旧值判定引用项被删并重派生回填（§11.5 公开更新面的
				// finalizeAccountHealthCheckTrio 与末尾 CAS UPDATE 同样回填）；若置空该
				// 内存值，收缩路三判假、引用悬空，提交时守护触发器 23514 拒绝。
				if row.healthCheckModelID.Valid && removedNames[row.healthCheckModel] {
					if _, err := tx.ExecContext(ctx, s.bind("UPDATE "+s.table("accounts")+" SET health_check_supported_model_id = NULL WHERE id = ? AND health_check_supported_model_id = ?"), row.id, row.healthCheckModelID.String); err != nil {
						return nil, err
					}
				}
				removedItems, cascaded, err := s.syncAccountSupportedItems(ctx, tx, row.id, next, nowISO)
				if err != nil {
					return nil, err
				}
				if len(cascaded) > 0 {
					patchCascadedMappings = cascaded
				}
				patchFinalItems = next
				supportedModelsChanged = true
				// 收缩路三：检查模型引用被删。显式提交新检查模型由下方
				// HealthCheckModel 臂校验；未提交时——连接测试账户按最终 exact
				// 支持项重派生并落库（§5.4：后端重派生），模型测试账户拒绝
				// （检查模型不允许悬空）。
				if input.HealthCheckModel == nil {
					removedIDs := map[string]bool{}
					for _, item := range removedItems {
						removedIDs[item.id] = true
					}
					if row.healthCheckModelID.Valid && removedIDs[row.healthCheckModelID.String] {
						connectionTest, err := patchAccountUsesConnectionTest()
						if err != nil {
							return nil, err
						}
						if connectionTest || input.HealthCheckRederiveOnShrink {
							// 连接测试账户按最终 exact 支持项重派生（§11.6，首个 exact，
							// 管理面语义不变）；公开 API 更新面（HealthCheckRederiveOnShrink，
							// §11.5）不论测试方式都重派生，且优先取 registry connector ×
							// domain 默认 exact 具体名与最终集合的交集（调用方按 vendor +
							// capabilityDomain 传入），再退首个 exact 项。
							nextModel := firstExactSupportModel(next)
							if input.HealthCheckRederiveOnShrink {
								nextModel = pickRegistryDefaultExactModel(input.HealthCheckRegistryDefaultModels, next)
							}
							if nextModel == "" {
								return nil, &ValidationError{Message: "收缩后的最终支持模型集合没有精确（exact）锚点，无法重派生检查模型"}
							}
							nextID, err := s.resolveHealthCheckSupportModelID(ctx, tx, row.id, nextModel)
							if err != nil {
								return nil, err
							}
							addChange("healthCheckModel", strings.TrimSpace(row.healthCheckModel), nextModel)
							sets = append(sets, "health_check_supported_model_id = ?")
							setArgs = append(setArgs, nextID)
							row.healthCheckModelID = sql.NullString{String: nextID, Valid: true}
							row.healthCheckModel = nextModel
							healthCheckModelChanged = true
						} else {
							return nil, &ValidationError{Message: fmt.Sprintf("检查模型 %s 已从支持模型集合移除：模型测试账户必须显式提交新的 healthCheckModel（检查模型不允许悬空）", strings.TrimSpace(row.healthCheckModel))}
						}
					}
				}
			}
		}
		if input.HealthCheckModel != nil {
			nextModel, err := resolveHealthCheckSupportModelName(*input.HealthCheckModel, patchFinalItems)
			if err != nil {
				return nil, err
			}
			if !(row.healthCheckModelID.Valid && row.healthCheckModel == nextModel) {
				nextID, err := s.resolveHealthCheckSupportModelID(ctx, tx, row.id, nextModel)
				if err != nil {
					return nil, err
				}
				addChange("healthCheckModel", strings.TrimSpace(row.healthCheckModel), nextModel)
				sets = append(sets, "health_check_supported_model_id = ?")
				setArgs = append(setArgs, nextID)
				row.healthCheckModelID = sql.NullString{String: nextID, Valid: true}
				row.healthCheckModel = nextModel
				healthCheckModelChanged = true
			}
		}
	}

	// 协议 / 连接整替换（2026-12-02 账户去供应商化与多协议支持计划 §4）：
	//   - 通用中转账户：protocols 整替换支持协议集合，按协议族增删连接（同一
	//     站点根重新派生版本根）；仅改 baseUrl 也走本链，把站点根重新派生到
	//     全部连接行。
	//   - 十家厂商账户：protocols 仅允许当前 preset 声明面内增减，连接仍单条。
	//   - testProtocol 必须 ∈ 最终支持协议集合，决定 accounts.protocol_face、
	//     health_check_connection_id 与 health_check_endpoint_mode。
	// 实际连接写入由 beginAccountConnectionsReplacement 完成；删除动作推迟到
	// 映射整替换与健康三字段更新之后（finish 阶段做引用冲突终裁）。
	var patchConnectionPlan *createConnectionPlan
	var patchRemovedConnections []removedConnection
	patchHealthMode := ""
	if protocolEditRequested || genericBaseURLOnly {
		if row.capabilityDomain != contracts.DomainChat && protocolEditRequested {
			return nil, &ValidationError{Message: "非对话域不支持协议编辑"}
		}
		currentProtocols, currentTest, err := s.loadAccountProtocolSelection(ctx, tx, row.id)
		if err != nil {
			return nil, err
		}
		nextProtocols := currentProtocols
		if input.ProtocolsPresent {
			nextProtocols, err = normalizeChatProtocolSelection(input.Protocols)
			if err != nil {
				return nil, err
			}
		}
		nextTest := strings.ToLower(strings.TrimSpace(currentTest))
		if input.TestProtocol != nil {
			nextTest = strings.ToLower(strings.TrimSpace(*input.TestProtocol))
		}
		if row.capabilityDomain == contracts.DomainChat {
			if len(nextProtocols) == 0 {
				return nil, &ValidationError{Message: "请选择至少一个支持协议"}
			}
			if nextTest == "" {
				nextTest = nextProtocols[0]
			}
			if !containsString(nextProtocols, nextTest) {
				return nil, &ValidationError{Message: "测试协议必须属于支持协议"}
			}
		}

		var plan createConnectionPlan
		if row.providerCode == contracts.VendorGeneric {
			siteRoot := genericSiteRootFromConnectionBaseURL(row.currentBaseURL)
			if input.BaseURL != nil {
				siteRoot, err = normalizeGenericSiteRoot(*input.BaseURL)
				if err != nil {
					return nil, err
				}
			}
			plan, err = resolveCreateConnections(row.capabilityDomain, row.connectionDriverCode,
				"", nextProtocols, "", nextTest, siteRoot)
			if err != nil {
				return nil, err
			}
			if input.BaseURL != nil && strings.TrimSpace(*input.BaseURL) != genericSiteRootFromConnectionBaseURL(row.currentBaseURL) {
				addChange("baseUrl", genericSiteRootFromConnectionBaseURL(row.currentBaseURL), siteRoot)
				baseURLChanged = true
			}
		} else {
			baseURL := strings.TrimSpace(row.currentBaseURL)
			if input.BaseURL != nil {
				baseURL = strings.TrimSpace(*input.BaseURL)
			}
			plan, err = resolveCreateConnections(row.capabilityDomain, row.connectionDriverCode,
				"", nextProtocols, "", nextTest, baseURL)
			if err != nil {
				return nil, err
			}
			// 计划 §4：十家厂商账户只允许在当前连接 preset 声明的面内增减，不
			// 允许跨协议族更换 preset（不新建连接）。resolveCreateConnections 按
			// 协议族唯一解析 preset，这里补当前 preset 不变式，避免多族厂商
			// （deepseek/glm/moonshot）借 PATCH 改协议族。
			if len(plan.connections) != 1 || plan.connections[0].preset != row.currentHealthCheckPreset {
				return nil, &ValidationError{Message: "协议不可更改"}
			}
		}
		removed, _, err := s.beginAccountConnectionsReplacement(ctx, tx, row.id, plan.connections, nowISO)
		if err != nil {
			return nil, err
		}
		patchConnectionPlan = &plan
		patchRemovedConnections = removed
		patchHealthMode = chatTestProtocolHealthCheckMode(nextTest)
		if row.capabilityDomain != contracts.DomainChat {
			patchHealthMode = strings.TrimSpace(row.healthCheckEndpointMode)
		}
		if !protocolSelectionEqual(currentProtocols, nextProtocols) {
			addChange("protocols", currentProtocols, nextProtocols)
		}
		if nextTest != row.protocolFace {
			addChange("testProtocol", row.protocolFace, nextTest)
			sets = append(sets, "protocol_face = ?")
			setArgs = append(setArgs, nextTest)
			row.protocolFace = nextTest
		}
	}

	// 连接维度（协议单选改造）：账户唯一连接的 preset 由协议族派生；PATCH
	// 允许改 Base URL。显式 baseUrl 先校验该 preset 的连接域 URL 契约并写连接
	// 行；凭据层 base_url 与连接行同源，由下方凭据块统一回写，避免「改地址 +
	// 改 Key」同单时被旧凭据地址覆盖。协议整替换链已在上方处理 Base URL，
	// 这里跳过避免单连接路径覆盖多连接派生结果。
	patchBaseURL := ""
	if input.BaseURL != nil && patchConnectionPlan == nil {
		nextBaseURL := strings.TrimSpace(*input.BaseURL)
		templates, ok := connectionURLContract(row.connectionDriverCode, row.currentHealthCheckPreset, row.capabilityDomain)
		if !ok {
			return nil, &ValidationError{Message: "connection_capability_unsupported: 账户连接预设缺少 registry URL 契约"}
		}
		if err := validateConnectionBaseURL(templates, nextBaseURL); err != nil {
			return nil, err
		}
		if nextBaseURL != strings.TrimSpace(row.currentBaseURL) {
			patchBaseURL = nextBaseURL
			addChange("baseUrl", row.currentBaseURL, nextBaseURL)
			baseURLChanged = true
		}
	}

	// Credentials: editable-key merge into the decrypted record, normalize
	// through the ported normalizeAccountCredentialsForWrite family, then
	// re-seal with fresh fingerprint/mask columns when the deep-equal
	// comparison reports a change (Node account-management-patch.repository.ts
	// :336-360). A base URL change or a Key pool membership rotation counts as
	// a connection change; a supported_endpoint_modes change feeds the health
	// reset below.
	var currentCredentials, nextCredentials Credentials
	haveCredentials := false
	if input.CredentialsPresent || patchBaseURL != "" || patchConnectionPlan != nil {
		current := Credentials{}
		if err := DecryptJSON(s.secret, row.credentialsEncrypted, &current); err != nil {
			return nil, err
		}
		// credentialsPatch 删键（present-null）的按域默认集收敛（M2 严格不变
		// 式，2026-11-21 五域退役后收窄为 chat 域不变式）：删键若直通归一化，
		// 会落入写侧供应商缺省默认集，而该缺省集对多个合法组合并不 ⊆ 域允许集
		// （minimax 缺省 audio_speech 对 video 域越界；volcengine/qwen 缺省
		// video_get 对 chat/audio 域越界），D6 域外遗留兼容废除后曾是静默击穿
		// 口。这里在合并前就地把它替换为 DefaultEndpointModesForDomain 的按域
		// 默认集数组（谓词与下方 allowedModes 计算同源，与新建缺省播种
		// write.go 同一收敛点），后续流程把它当显式数组走严格 ⊆ allowed 校验
		// 与持久化，越界组合自然 400 响亮拒绝。legacy credentials 的显式 null
		// （恢复现值语义）不在此列，键缺省（absent）不重置声明集。
		// 五域声明面退役：删键收敛不需要（声明面退役）——合并后统一剥键即可。
		// 归档 patchOwnerAccountInTransaction（account-management-patch
		// .repository.ts:338-345）：credentialsPatch 走 null=删键合并，
		// legacy credentials 走 mergeAccountCredentialsForUpdate 预合并
		//（单 Key 全量语义，池键替换分支随多 Key 退役删除）。
		var next Credentials
		if input.CredentialsPresent {
			requested := input.Credentials
			if input.CredentialsPatch {
				next = applyAccountCredentialsPatch(current, requested)
			} else {
				next = mergeAccountCredentialsForUpdate(current, requested)
			}
		} else {
			// 仅改顶层 baseUrl：以现值凭据为底，只刷新地址。
			next = Credentials{}
			for key, value := range current {
				next[key] = value
			}
		}
		if patchConnectionPlan != nil {
			// 协议整替换：凭据影子 base_url 统一写站点根（通用账户）或唯一
			// 连接版本根（厂商账户）；形态集合取测试协议连接的能力集。
			next["base_url"] = patchConnectionPlan.credentialBaseURL()
		} else if patchBaseURL != "" {
			// 顶层 baseUrl 是连接地址的唯一权威输入（与创建链同源）。
			next["base_url"] = patchBaseURL
		}
		// 五域声明面退役（AI账户上游接口能力设计 §3）：五域 PATCH 对
		// supported_endpoint_modes 键提交按忽略处理——合并结果统一剥键（显式
		// 提交与存量残留一并清除），幂等不报错；落库干净由归一化域上下文兜底
		// （归一化器对五域同样剥键且不播种默认集）。
		if patchDeclarationRetired {
			delete(next, "supported_endpoint_modes")
		} else if patchConnectionPlan != nil {
			// 协议编辑后影子形态 = 测试协议连接的能力集（与 accounts.protocol_face
			// 同源）；其它协议族的形态由各连接 account_endpoint_modes 承载。
			next["supported_endpoint_modes"] = anyStrings(patchConnectionPlan.healthConnection.modes)
		} else {
			// 端点形态自动派生：不带连接整替换的凭据 / Base URL 变更把影子重封为
			// 测试协议面的完整能力集（accountscore.CredentialShadowModes；revision
			// 41 协议单选：不再扩回 preset 全量），不接收调用方提交的
			// supported_endpoint_modes；同族多协议账户的连接 mode 声明不随之收窄。
			next["supported_endpoint_modes"] = anyStrings(accountscore.CredentialShadowModes(
				row.capabilityDomain, row.providerCode, row.currentHealthCheckPreset, row.protocolFace))
		}
		normalizePreset := row.currentHealthCheckPreset
		if patchConnectionPlan != nil {
			normalizePreset = patchConnectionPlan.healthConnection.preset
		}
		normalized, err := NormalizeAccountCredentialsForWrite(next, &EndpointModeDefaultContext{
			ProviderCode:     row.providerCode,
			Preset:           normalizePreset,
			CapabilityDomain: row.capabilityDomain,
		})
		if err != nil {
			return nil, err
		}
		currentCredentials = current
		haveCredentials = true
		if !credentialsDeepEqual(current, normalized) {
			credentialsChanged = true
			nextCredentials = normalized
			if credentialValueJSONText(current["base_url"]) != credentialValueJSONText(normalized["base_url"]) {
				baseURLChanged = true
			}
			// 单 Key 凭据变更语义（多 key 退役设计 §5.2）：api_key 值变化即视同
			// 连接事实变化，进入既有 pending_test + 激活检查联动；池成员比较随
			// 多 Key 退役删除。
			if credentialValueJSONText(current["api_key"]) != credentialValueJSONText(normalized["api_key"]) {
				apiKeyMembershipChanged = true
			}
			if credentialValueJSONText(current["supported_endpoint_modes"]) != credentialValueJSONText(normalized["supported_endpoint_modes"]) {
				endpointModesChanged = true
			}
			source, err := requiredAccountCredentialSource(normalized)
			if err != nil {
				return nil, err
			}
			sealed, err := EncryptJSON(s.secret, map[string]any(normalized))
			if err != nil {
				return nil, err
			}
			fingerprint := accountCredentialFingerprint(source)
			addChange("credentials", "已设置", "已变更")
			sets = append(sets, "credentials_encrypted = ?", "credential_fingerprint = ?", "credential_mask = ?")
			setArgs = append(setArgs, sealed, fingerprint, MaskSecret(source))
			if baseURLChanged && patchConnectionPlan == nil {
				baseURL, _ := normalized["base_url"].(string)
				if err := s.updateAccountConnectionBaseURL(ctx, tx, row.id, baseURL, nowISO); err != nil {
					return nil, err
				}
			}
		}
	}

	// Model mappings（自定义模型与模型映射设计 §6/§11.6）：schema 校验（family
	// 枚举在载荷解析）后对照写前集合 diff，变化时按最终支持项集合校验并整集合
	// 替换（10 pair 矩阵 + 目标支持项名字解析 + 能力域/连接门）。目标引用被移除
	// 支持项的显式拒绝已在上方支持项块前置（409 account_support_item_in_use）。
	if input.ModelMappingsPresent {
		currentMappings, err := s.loadAccountModelMappings(ctx, tx, row.id)
		if err != nil {
			return nil, err
		}
		normalizedInputMappings := make([]ModelMapping, 0, len(input.ModelMappings))
		for _, raw := range input.ModelMappings {
			normalizedInputMappings = append(normalizedInputMappings, normalizeModelMappingForWrite(raw))
		}
		if !patchModelMappingsEqual(currentMappings, normalizedInputMappings) {
			finalConnectionModes, err := s.patchConnectionModes(ctx, tx, row.id, patchConnectionPlan)
			if err != nil {
				return nil, err
			}
			resolved, err := validateAndResolveModelMappings(input.ModelMappings, patchFinalItems, row.capabilityDomain, finalConnectionModes)
			if err != nil {
				return nil, err
			}
			addChange("modelMappings", currentMappings, input.ModelMappings)
			if err := s.syncAccountEntryMappings(ctx, tx, row.id, resolved, nowISO); err != nil {
				return nil, err
			}
			modelMappingsChanged = true
		} else if len(patchCascadedMappings) > 0 {
			// 仅收缩级联（显式映射集合与现值相等仍可能有级联：支持项收缩删除了
			// 遗留映射）。级联删除在支持项块已落库，这里只补变更披露。
			addChange("modelMappings", patchCascadedMappings, []string{})
			modelMappingsChanged = true
		}
	} else if len(patchCascadedMappings) > 0 {
		// 纯收缩级联（本次未提交映射集合）：级联删除已落库，补变更披露。
		addChange("modelMappings", patchCascadedMappings, []string{})
		modelMappingsChanged = true
	}
	// 协议整替换但未提交映射集合：先按删除连接做 409 契约预检（入口映射仍
	// 引用被删协议族连接时 connection_mapping_conflict 必须优先于模式门 400）；
	// 通过后再复核现有映射仍落在新支持协议集合与连接 mode 门内，否则 400 要求
	// 先调整映射（计划 §4）。
	if patchConnectionPlan != nil && !input.ModelMappingsPresent {
		if err := s.assertRemovedConnectionsNotMapped(ctx, tx, patchRemovedConnections); err != nil {
			return nil, err
		}
		currentMappings, err := s.loadAccountModelMappings(ctx, tx, row.id)
		if err != nil {
			return nil, err
		}
		if len(currentMappings) > 0 {
			finalConnectionModes := unionResolvedConnectionModes(patchConnectionPlan.connections)
			if _, err := validateAndResolveModelMappings(currentMappings, patchFinalItems, row.capabilityDomain, finalConnectionModes); err != nil {
				return nil, err
			}
		}
	}

	// 严格声明校验（账户能力域不变式；2026-11-21 五域退役后为 chat 域不变式）：
	// chat 请求显式携带 supported_endpoint_modes 数组时，归一化后的最终声明集
	// 必须 ⊆ 域允许集（allowed 按库中行现值 capability_domain/provider/type/
	// 协议档案现算），越界一律 400 并列出越界值，不存在任何跨域保留状态。modes
	// 键缺省 = 不重置声明集（合并结果 = 现值，域内行天然通过）；credentialsPatch
	// 删键（null）已在补丁准备处替换为按域默认集数组，到这里按显式数组参与校验
	// ——按域默认集不保证 ⊆ allowed（volcengine chat 缺省 video_get 等越界
	// 组合在此响亮 400，不再静默回写）。旧声明一律服务端读库，不信任客户端
	// 标记（I7）。五域声明面退役：不校验声明（键已在合并后剥离，凭据无键）。
	if input.CredentialsPresent && !patchDeclarationRetired && credentialModesExplicitlyDeclared(input) {
		declared := credentialEndpointModes(currentCredentials)
		if credentialsChanged {
			declared = credentialEndpointModes(nextCredentials)
		}
		allowedPreset := row.currentHealthCheckPreset
		if patchConnectionPlan != nil {
			allowedPreset = patchConnectionPlan.healthConnection.preset
		}
		allowedModes := accountscore.AllowedEndpointModes(row.capabilityDomain, row.providerCode, allowedPreset)
		if outliers := accountscore.OutOfDomainModes(declared, allowedModes); len(outliers) > 0 {
			return nil, accountscore.CapabilityDomainOutlierError(row.capabilityDomain, outliers)
		}
	}

	// Provider model-catalog validations (account-management-patch.repository.ts
	// :667 + normalizedModelMappingsForPatch): the mapping assertions ride the
	// final mapping set when modelMappings are present (with an actual change)
	// or the enabled endpoint modes changed. Assertion failures roll the
	// transaction back, so running it after the satellite writes stays
	// observation-equivalent to the Node pre-write ordering. 请求覆盖两字段的
	// 写入面校验（token 形状 + 协议族值域）在 credentials 参与时由
	// NormalizeAccountCredentialsForWrite 执行（2026-10-18 起不再有目录断言）；
	// credentials 未参与时最终凭据为行内存量、写入时已校验，无需重跑。
	//
	// finalCredentials lazily resolves the effective credential record behind
	// the Gemini compatibility guard and the mapping assertions: the
	// normalized next record when the credentials input changed, the decrypted
	// current record otherwise（归档 nextCredentials 语义：无 credentials 输入
	// 时为行内存量凭据）。
	finalCredentials := Credentials{}
	finalCredentialsResolved := false
	resolveFinalCredentials := func() (Credentials, error) {
		if finalCredentialsResolved {
			return finalCredentials, nil
		}
		if credentialModesSynced {
			finalCredentials = nextCredentials
		} else if input.CredentialsPresent && credentialsChanged {
			finalCredentials = nextCredentials
		} else if input.CredentialsPresent {
			finalCredentials = currentCredentials
		} else if err := DecryptJSON(s.secret, row.credentialsEncrypted, &finalCredentials); err != nil {
			return nil, err
		}
		finalCredentialsResolved = true
		return finalCredentials, nil
	}
	// 坏信封早检：请求覆盖目录断言在 2026-10-18 移除，但它顺带提供的
	// 「凭据或支持模型参与变更时最终凭据必须可解密」契约在这里显式保留
	// （坏信封仍按 500 报错），避免在凭据不可读的账户上静默改配置。
	if input.CredentialsPresent || input.SupportedModelsPresent {
		if _, err := resolveFinalCredentials(); err != nil {
			return nil, err
		}
	}
	// M2 Gemini 对话域联动（计划 §服务端统一校验）：chat 域 gemini（native
	// 档案）且 modes 参与变更时保持「至少一种对话能力」；媒体域 gemini 不适
	// 用对话能力要求；chat 域其他供应商不新增任何既有校验之外的拒绝（I3）。
	if endpointModesChanged && row.capabilityDomain == accountscore.CapabilityDomainChat {
		patchProfile := protocolPredicateInput{
			providerCode:              row.providerCode,
			protocolCode:              row.protocolCode,
			protocolVersion:           row.protocolVersion,
			providerProtocolProfileID: row.providerProtocolProfileID,
		}
		if isGeminiProtocolProfileOf(patchProfile) {
			finalCreds, err := resolveFinalCredentials()
			if err != nil {
				return nil, err
			}
			if err := assertGeminiEndpointModesCompatible(credentialEndpointModes(finalCreds)); err != nil {
				// 断言族返回普通 error；编辑链按 ValidationError 渲染 400，
				// 文案保持断言族原文。
				return nil, &ValidationError{Message: err.Error()}
			}
		}
	}
	// 映射目录断言已随目录门退役（自定义模型与模型映射设计 §3/§6.2，2026-11-26）：
	// 支持项/映射/检查模型不再要求 models 目录存在、active 或有价。映射写面
	// 校验（10 pair 矩阵 + 目标支持项 + 能力域/连接门）在上方映射块事务内
	// 执行；endpointModesChanged 不再触发映射目录重校验——目录成员不再是
	// 映射保存契约的一部分（模型测试账户的检查形态/连接 mode 校验仍在）。

	// 连接面组装 + 状态机（归档 account-management-patch.repository.ts
	// :556-637）：connectionChanged = 代理切换 || base_url 变化 || api_key 变化。
	// 单 Key 凭据变更语义（多 key 退役设计 §5.2）：api_key 值变化即推入
	// pending_test，Key 池成员保留臂（retainedActiveAPIKey）随多 Key 退役删除。
	// 当连接变化、没有显式 status 输入且调度后状态不是 disabled 时，账户被推入
	// pending_test 等待后台健康检查；status/schedulable 随后驱动
	// nextRuntimeState 归一化（缺口登记的冷却/错误态归一化分支链）。
	connectionChanged = proxyChanged || baseURLChanged ||
		apiKeyMembershipChanged || patchConnectionPlan != nil

	hasStatusInput := input.Status != nil
	requestedStatus := row.status
	if hasStatusInput {
		requestedStatus = *input.Status
	} else if clearFailureRestoreTarget != "" {
		// 人工恢复目标作为 requestedStatus 参与既有状态机（BUG-0288）；
		// 不经 input.Status 以免触碰混交守卫与 assertStatusMutationAllowed。
		requestedStatus = clearFailureRestoreTarget
	}
	requestedSchedulable := row.schedulable == 1
	if hasStatusInput {
		// T91-3（B1-10 裁决）：schedulable 由用户状态写入派生，不再是独立入参
		// ——active 参与调度，其余状态一律关闭；系统写面（错误策略、冷却复测、
		// 迁移、锁死、到期）保持各自既有的 schedulable 语义。
		requestedSchedulable = derivedSchedulableForStatus(requestedStatus)
	}
	expiredByPackage := expiresAtChanged && isAccountExpired(nextExpiresAt.String, now)
	scheduledStatus := requestedStatus
	if expiredByPackage {
		scheduledStatus = "disabled"
	}
	// 时间计划不再覆盖 status（设计 §4.2）：计划变化只重算派生闸门
	// availability_schedule_gate（scheduleChanged 分支在下方写列），status 只由
	// 用户选择、到期与健康状态机裁定。
	nextStatus := scheduledStatus
	// 连接变化降级臂（2026-11-21 起媒体域同样适用）：开启后台探测时凭据/
	// 代理/连接编辑落 pending_test，由 J1 模型探针或连通性健康检查通道复检；
	// 手动模式（本次翻转后 background_probe_enabled=0）跳过：连接变更不再落
	// pending_test，凭据/代理编辑保持原状态，由真实流量验收（总开关设计 §4）。
	if connectionChanged && scheduledStatus != "disabled" && !hasStatusInput &&
		backgroundProbeNext != 0 {
		nextStatus = "pending_test"
	}
	// 手动模式状态归一化（总开关设计 §4，同事务二态收敛）：按行内现值状态
	// 推导目标态并覆盖状态机终值——pending_test → active（不激活检查）；
	// temporary_unavailable / rate_limited 一律 → error（2026-10-30 复审修订：
	// 来源标记不可靠——显式策略 / 系统额度冷却与探针冷却共用同一
	// cooldown_retest_generation fence（chain_error_policy_effects.go
	// markCooldown 同写 "cooldown:" 代际），无法按 fence 区分来源，全部转异常
	// 以不覆盖用户显式策略意图）；quality_isolated → error（保留质量处罚，
	// 清理 enforcement 由 disable 清理臂执行）；error / disabled 保持。
	// 同请求显式 status 输入优先：本请求已显式提交的状态是该次操作的意图，
	// 不被行内现值推导的归一化覆盖（二态校验已拒绝过程态提交）。
	manualModeStatusTarget := ""
	if backgroundProbeDisabling {
		manualModeStatusTarget = backgroundProbeNormalizedStatus(row.status)
	}
	if manualModeStatusTarget != "" && manualModeStatusTarget != nextStatus && !hasStatusInput {
		nextStatus = manualModeStatusTarget
	}
	statusChanged := row.status != nextStatus
	nextSchedulable := requestedSchedulable
	if expiredByPackage || (statusChanged && accountStatusForcesSchedulableOff(nextStatus)) {
		nextSchedulable = false
	} else if statusChanged {
		// T91-3（B1-10）：状态变化的终值按派生落 schedulable（active=1，其余=0），
		// 覆盖「显式 active 被时间计划改成 disabled」等状态机二次改写，避免
		// disabled + schedulable=1 之类异常组合留存。
		nextSchedulable = derivedSchedulableForStatus(nextStatus)
	}
	explicitActivationRequested := hasStatusInput && requestedStatus == "active" &&
		(row.status != "active" || row.schedulable != 1)
	enablesAccount := explicitActivationRequested ||
		(row.status != "active" && nextStatus == "active") ||
		(row.schedulable != 1 && nextSchedulable)
	if enablesAccount && isAccountExpired(nextExpiresAt.String, now) {
		return nil, &ValidationError{Message: "账户套餐已到期，不能启用或参与调度"}
	}
	if statusChanged {
		addChange("status", row.status, nextStatus)
		sets = append(sets, "status = ?")
		setArgs = append(setArgs, nextStatus)
	}
	if boolInt(nextSchedulable) != row.schedulable {
		addChange("schedulable", row.schedulable == 1, nextSchedulable)
		sets = append(sets, "schedulable = ?")
		setArgs = append(setArgs, boolInt(nextSchedulable))
	}

	// 运行态归一化（归档 nextRuntimeState :619-637 + :1736-1845）：状态变化、
	// 连接变化或套餐过期都会按目标状态重写冷却/错误/重试观察列族；
	// hasStatusInput 传 statusChanged（与归档一致，同值改写不触发归一化）。
	runtimeStateMayChange := statusChanged || connectionChanged || expiredByPackage
	if runtimeStateMayChange {
		before := patchRuntimeStateBefore{
			status:                       row.status,
			cooldownUntil:                row.cooldownUntil,
			lastErrorCode:                row.lastErrorCode,
			lastErrorMessage:             row.lastErrorMessage,
			lastErrorTraceID:             row.lastErrorTraceID,
			cooldownRetestFailureCount:   row.cooldownRetestCount,
			cooldownRetestObservation:    row.cooldownRetestObservation,
			cooldownRetestGeneration:     row.cooldownRetestGeneration,
			cooldownRetestLastAt:         row.cooldownRetestLastAt,
			cooldownRetestLastStatusCode: row.cooldownRetestLastCode,
		}
		state := s.nextRuntimeState(before, patchRuntimeStateInput{
			nextStatus:        nextStatus,
			hasStatusInput:    statusChanged,
			connectionChanged: connectionChanged,
			expiredByPackage:  expiredByPackage,
			now:               now,
		})
		runtimeColumnsBefore := len(runtimeColumnOrder)
		applyRuntimeStateColumns(setRuntimeColumn, before, state)
		// 恢复语义（BUG-0288）：error → pending_test 时归一化会写入“账户配置
		// 已保存，等待后台检查”，对人工恢复不准确——恢复即清错误标记，同列
		// 后写覆盖先写（runtimeColumn 单赋值通道）。
		if input.ClearFailureState && nextStatus == "pending_test" {
			setRuntimeColumn("last_error_message", nil)
		}
		// 归档 :630-636：派生列确实变化且 status/schedulable 都没变时，
		// 以 runtimeState 变更项披露这次归一化。
		if len(runtimeColumnOrder) > runtimeColumnsBefore &&
			!changesHaveField(changes, "status") && !changesHaveField(changes, "schedulable") {
			addChange("runtimeState", "需归一化", "已归一化")
		}
	}

	// Temporary-unavailable continuous probe switch (Node
	// :643-694): absent keeps the current flag; turning it off while the
	// account sits in temporary_unavailable arms the bounded recovery window.
	probeSwitchNext := 0
	probeSwitchChanged := false
	boundedRecoveryActivated := false
	boundedRecoveryGeneration := ""
	if input.TemporaryUnavailableContinuousProbeEnabled != nil {
		next := 0
		if *input.TemporaryUnavailableContinuousProbeEnabled {
			next = 1
		}
		if next != row.temporaryProbeEnabled {
			probeSwitchChanged = true
			probeSwitchNext = next
			// Node boundedRecoveryActivated = current && !next（与来源账户
			// 自身状态无关；实例 UPDATE 的 CASE WHEN 按每行自己的 status 判定）。
			boundedRecoveryActivated = row.temporaryProbeEnabled == 1 && next == 0
			boundedRecoveryGeneration = ""
			if boundedRecoveryActivated {
				boundedRecoveryGeneration = newCooldownGeneration()
			}
			addChange("temporaryUnavailableContinuousProbeEnabled", row.temporaryProbeEnabled == 1, *input.TemporaryUnavailableContinuousProbeEnabled)
			sets = append(sets, "temporary_unavailable_continuous_probe_enabled = ?")
			setArgs = append(setArgs, next)
			if row.temporaryProbeEnabled == 1 && next == 0 && row.status == "temporary_unavailable" {
				// 热修（归档 account-management-patch.repository.ts
				// boundedRecoveryActivated / restartBoundedRecoveryObservation）：
				// bounded recovery 观察窗口重启时写入新生成代际，替代旧的
				// 无条件 NULL——丢失代际会让 jobs 侧冷却恢复候选无法通过
				// fence 认领，恢复任务无法续跑。经 setRuntimeColumn 落列，
				// 覆盖同请求里 runtime-state 归一化先写的同名列（Node Map
				// 后写覆盖语义）。
				setRuntimeColumn("cooldown_retest_failure_count", 0)
				setRuntimeColumn("cooldown_retest_observation_started_at", nowISO)
				setRuntimeColumn("cooldown_retest_generation", boundedRecoveryGeneration)
				setRuntimeColumn("cooldown_retest_last_at", nil)
				setRuntimeColumn("cooldown_retest_last_status_code", nil)
				if cooldown := initialCooldownUntilForStatus("temporary_unavailable", now); cooldown != "" {
					setRuntimeColumn("cooldown_until", cooldown)
				}
			}
		}
	}

	// 手动模式开启/关闭同步臂（总开关设计 §4/§7/§10）。禁用臂与既有 runtime
	// 归一化同事务叠加：经 setRuntimeColumn 单赋值通道覆盖先写的同名列，并
	// 补齐目标态未覆盖的列族（error 目标不自动清 retest 代际与健康失败计数）。
	// 明细经 backgroundProbeCleanupNotes 进入 account_background_probe_disabled
	// 审计事件（设计 §10）。
	backgroundProbeCleanupNotes := []PatchChange{}
	backgroundProbeEnableHealthCheck := false
	if backgroundProbeDisabling {
		setRuntimeColumn("cooldown_until", nil)
		setRuntimeColumn("cooldown_retest_failure_count", 0)
		setRuntimeColumn("cooldown_retest_observation_started_at", nil)
		setRuntimeColumn("cooldown_retest_generation", nil)
		setRuntimeColumn("cooldown_retest_last_at", nil)
		setRuntimeColumn("cooldown_retest_last_status_code", nil)
		setRuntimeColumn("next_health_check_at", nil)
		setRuntimeColumn("health_check_failure_count", 0)
		setRuntimeColumn("health_check_failure_started_at", nil)
		// 归一化生效判定：同请求显式 status 输入优先（复审 Minor），此时归一化
		// 目标不落状态，异常转写原因与审计明细也不得按未生效的目标落。
		manualModeStatusApplied := manualModeStatusTarget != "" && !hasStatusInput
		if manualModeStatusApplied && manualModeStatusTarget == "error" &&
			(row.status == "temporary_unavailable" || row.status == "rate_limited") {
			// 显式策略 / 系统额度派生冷却转异常：last_error_message 保留可读
			// 人工恢复原因（质量隔离转异常保留既有质量处罚原因，不改写）。
			setRuntimeColumn("last_error_message", "手动模式：原冷却/限流状态转为异常，需人工恢复")
		}
		if manualModeStatusApplied && manualModeStatusTarget != row.status {
			backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes, PatchChange{Field: "normalizedStatus", Before: row.status, After: manualModeStatusTarget})
		}
		// 特供恢复建立在后台恢复探针之上：进入手动模式自动取消并释放名额
		// （名额为计数式，列清零即释放；显式提交 false 的翻转由下方特供块
		// 处理，不重复落列）。
		if row.expeditedRecoveryEnabled == 1 && input.ExpeditedRecoveryEnabled == nil {
			addChange("expeditedRecoveryEnabled", true, false)
			sets = append(sets, "expedited_recovery_enabled = 0")
			backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes, PatchChange{Field: "expeditedRecoveryEnabled", Before: true, After: false})
		}
	}
	if backgroundProbeEnabling {
		// 重新开启（总开关设计 §7）：重播种 J1 候选版本行（禁用臂删除了版本
		// 行，J1 直读候选 join 依赖它）；active 账户安排一次即时健康检查，
		// error / disabled 按人工路径恢复，不自动探测。
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_health_jobs_input_versions")+`
			(account_id, current_version, reserved_at) VALUES (?, 1, ?)
			ON CONFLICT (account_id) DO NOTHING`), row.id, nowISO); err != nil {
			return nil, err
		}
		if row.status == "active" {
			backgroundProbeEnableHealthCheck = true
			sets = append(sets, "next_health_check_at = NULL")
		}
	}

	// 特供快速恢复开关（AI账户特供快速恢复通道设计 §8.1/§9）：false→true 的
	// 翻转在同一补丁事务内先锁归属行（FOR UPDATE）再
	// 计数校验，超限整体回滚（ValidationError → 400）；置 false 与幂等 true
	// （本已为特供）不校验、不重复占额。写入随既有无条件 config_revision+1
	// 与 updated_at；特供消费方是 jobs 恢复道，不进
	// accountPatchGatewayRuntimeFields（§8.4）。
	if input.ExpeditedRecoveryEnabled != nil {
		next := 0
		if *input.ExpeditedRecoveryEnabled {
			next = 1
		}
		// 手动模式禁止设置特供（总开关设计 §7）：按翻转后的开关终值判定。
		if next == 1 && backgroundProbeNext == 0 {
			return nil, &ValidationError{Message: "手动模式账户不适用特供快速恢复"}
		}
		if next != row.expeditedRecoveryEnabled {
			if next == 1 {
				// 待翻转行当前计数为 0（尚未特供），翻转后归属名下 +1。
				if err := s.assertExpeditedRecoveryLimit(ctx, tx, row.systemAccountID, 1); err != nil {
					return nil, err
				}
			}
			addChange("expeditedRecoveryEnabled", row.expeditedRecoveryEnabled == 1, *input.ExpeditedRecoveryEnabled)
			sets = append(sets, "expedited_recovery_enabled = ?")
			setArgs = append(setArgs, next)
		}
	}

	// Balance query (Node :712-773): any balance-relevant change revalidates
	// the capability boundary, writes the enabled flag plus the normalized
	// config and refreshes the next-refresh generation when the balance
	// identity changed. balanceRelevant（归档 :712-717）还包括代理切换
	// （currentProxyProfileId !== nextProxyProfileId → proxyChanged）：代理
	// 属于余额身份的一部分（identity 比较含 proxyProfileId），纯代理切换也要
	// 重验能力边界并把启用账户的 next_refresh_at 提前到当下。Node rides
	// nextCredentials, falling back to the decrypted current credentials
	// (accountManagementPatchNeedsCredentials 含 balance 字段)，所以余额相关
	// 的 PATCH 在无凭据输入时也要解密现凭据，否则启用查询会被"至少一个有效
	// 的 API Key"误拒。
	if input.BalanceQueryEnabled != nil || input.BalanceQueryConfigPresent || credentialsChanged || proxyChanged {
		requestedEnabled := row.balanceQueryEnabled == 1
		if input.BalanceQueryEnabled != nil {
			requestedEnabled = *input.BalanceQueryEnabled
		}
		currentCredentialsForBalance := currentCredentials
		_ = haveCredentials
		if credentialsChanged {
			currentCredentialsForBalance = nextCredentials
		} else if len(currentCredentialsForBalance) == 0 {
			decrypted := Credentials{}
			if err := DecryptJSON(s.secret, row.credentialsEncrypted, &decrypted); err != nil {
				return nil, err
			}
			currentCredentialsForBalance = decrypted
		}
		authorizedInstance := row.authorizationID.Valid && strings.TrimSpace(row.authorizationID.String) != ""
		enabled, err := ValidateAccountBalanceCapability(BalanceCapabilityInput{
			Credentials:        currentCredentialsForBalance,
			AuthorizedInstance: authorizedInstance,
		}, requestedEnabled)
		if err != nil {
			return nil, err
		}
		currentBalanceConfig, err := parseStoredBalanceConfig(row.balanceQueryConfigJSON)
		if err != nil {
			return nil, err
		}
		var nextBalanceConfig map[string]any
		if input.BalanceQueryConfigPresent {
			nextBalanceConfig, err = parseStoredBalanceConfig(*input.BalanceQueryConfigCanonical)
			if err != nil {
				return nil, err
			}
		} else {
			nextBalanceConfig = currentBalanceConfig
		}
		if enabled && nextBalanceConfig == nil {
			return nil, &ValidationError{Message: "开启上游余额查询时必须选择查询类型"}
		}
		nextProxyProfileID := row.proxyProfileID.String
		if input.ProxyProfileIDPresent {
			if input.ProxyProfileID == nil {
				nextProxyProfileID = ""
			} else {
				nextProxyProfileID = strings.TrimSpace(*input.ProxyProfileID)
			}
		}
		// 代理池设计 §10.3：池绑定参与余额身份；池列变化重置刷新代次。
		nextProxyPoolID := row.proxyPoolID.String
		if input.ProxyPoolIDPresent {
			if input.ProxyPoolID == nil {
				nextProxyPoolID = ""
			} else {
				nextProxyPoolID = strings.TrimSpace(*input.ProxyPoolID)
			}
		}
		nextProxyValue := any(nil)
		if nextProxyProfileID != "" {
			nextProxyValue = nextProxyProfileID
		}
		nextProxyPoolValue := any(nil)
		if nextProxyPoolID != "" {
			nextProxyPoolValue = nextProxyPoolID
		}
		identityChanged := !balanceIdentityEqual(
			s.balanceIdentityValue(row.balanceQueryEnabled == 1, currentBalanceConfig, row.providerCode,
				currentCredentialsForBalance, row.proxyProfileID.String, row.proxyPoolID.String),
			s.balanceIdentityValue(enabled, nextBalanceConfig, row.providerCode,
				currentCredentialsForBalance, nextProxyValue, nextProxyPoolValue),
		)
		if identityChanged {
			balanceIdentityChangedFlag = true
		}
		if enabled != (row.balanceQueryEnabled == 1) {
			addChange("balanceQueryEnabled", row.balanceQueryEnabled == 1, enabled)
			sets = append(sets, "balance_query_enabled = ?")
			setArgs = append(setArgs, boolInt(enabled))
		}
		if credentialValueJSONText(currentBalanceConfig) != credentialValueJSONText(nextBalanceConfig) {
			addChange("balanceQueryConfig", currentBalanceConfig, nextBalanceConfig)
			raw := "{}"
			if nextBalanceConfig != nil {
				encoded, err := canonicalBalanceConfigJSON(nextBalanceConfig)
				if err != nil {
					return nil, err
				}
				raw = encoded
			}
			sets = append(sets, "balance_query_config_json = ?")
			setArgs = append(setArgs, raw)
		}
		// next refresh generation: a changed identity schedules an immediate
		// refresh, a kept identity preserves the schedule, a disabled query
		// clears it.
		nextRefreshAt := sql.NullString{}
		if enabled {
			if identityChanged {
				nextRefreshAt = sql.NullString{String: nowISO, Valid: true}
			} else if row.balanceQueryNextRefreshAt.Valid {
				nextRefreshAt = row.balanceQueryNextRefreshAt
			}
		}
		if nextRefreshAt.Valid != row.balanceQueryNextRefreshAt.Valid || nextRefreshAt.String != row.balanceQueryNextRefreshAt.String {
			sets = append(sets, "balance_query_next_refresh_at = ?")
			setArgs = append(setArgs, nextRefreshAt)
		}
	}

	// Tags: replace through the shared tag maintenance.
	var savedTags []TagSummary
	if input.TagsPresent {
		tagNames, err := normalizeAccountTagNamesInput(anySliceOrNil(input.Tags))
		if err != nil {
			return nil, err
		}
		currentTags := []TagSummary{}
		tagRows, err := tx.QueryContext(ctx, s.bind(`SELECT account_tags.id, account_tags.name
			FROM `+s.table("account_tag_bindings")+` account_tag_bindings
			INNER JOIN `+s.table("account_tags")+` account_tags
				ON account_tags.id = account_tag_bindings.tag_id
			WHERE account_tag_bindings.account_id = ?
			ORDER BY account_tags.name ASC, account_tags.id ASC`), row.id)
		if err != nil {
			return nil, err
		}
		for tagRows.Next() {
			var tag TagSummary
			if err := tagRows.Scan(&tag.ID, &tag.Name); err != nil {
				tagRows.Close()
				return nil, err
			}
			currentTags = append(currentTags, tag)
		}
		tagRows.Close()
		if err := tagRows.Err(); err != nil {
			return nil, err
		}
		if !tagListsEqual(currentTags, tagNames) {
			addChange("tags", currentTags, tagNames)
			savedTags, err = s.replaceAccountTags(ctx, tx, row.id, row.systemAccountID, tagNames, nowISO)
			if err != nil {
				return nil, err
			}
		}
	}

	// Group binding (Node :701-710, 1589-1603, 1606-1635): the requested
	// group must exist, stay enabled and match the account owner + provider;
	// the enabled binding row is replaced after the CAS update with the
	// account's dispatch fields preserved.
	groupBindingTarget := ""
	groupChanged := false
	if input.GroupIDPresent {
		requested := strings.TrimSpace(*input.GroupID)
		if requested == "" {
			return nil, &ValidationError{Message: "账户分组不能为空"}
		}
		currentGroupID, err := s.loadEnabledGroupBindingID(ctx, tx, row.id, row.systemAccountID)
		if err != nil {
			return nil, err
		}
		if requested != currentGroupID {
			if err := s.assertGroupCanBind(ctx, tx, requested, row.systemAccountID); err != nil {
				return nil, err
			}
			var before any
			if currentGroupID != "" {
				before = currentGroupID
			}
			addChange("groupId", before, requested)
			groupBindingTarget = requested
			groupChanged = true
		}
	}

	// Health state reset (Node :677-694): any health-relevant change clears
	// the next scheduled check; a connection change also wipes the persisted
	// health projection so the next probe starts clean. 2026-11-21 起媒体域由
	// 连通性健康检查通道复检，同样需要清排期与投影。手动模式账户不投递
	// 配置变更复检（总开关设计 §4），last_health_* 保留为「关闭前」历史展示，
	// 不清投影。
	healthCheckRequired := backgroundProbeNext != 0 &&
		(connectionChanged || supportedModelsChanged || modelMappingsChanged ||
			healthCheckModelChanged || endpointModesChanged)
	if healthCheckRequired {
		sets = append(sets, "next_health_check_at = NULL")
	}
	// 恢复到 pending_test 立即复检（BUG-0288）：清掉既有排期让路由尾部按
	// HealthCheckRequired 调 DispatchAccountHealthCheck 走既有探针 outbox，
	// reason 词表不新增（configuration）。
	clearFailurePendingTest := input.ClearFailureState && nextStatus == "pending_test"
	if clearFailurePendingTest {
		sets = append(sets, "next_health_check_at = NULL")
	}
	if connectionChanged && backgroundProbeNext != 0 {
		sets = append(sets,
			"last_health_check_at = NULL",
			"last_health_success_at = NULL",
			"health_check_failure_count = 0",
			"health_check_failure_started_at = NULL",
			"last_health_check_status_code = NULL",
			"last_health_check_error_code = NULL",
			"last_health_check_error_message = NULL",
			"last_health_check_trace_id = NULL")
	}

	// 协议整替换收尾（计划 §4）：先按测试协议连接重落健康三字段（preset /
	// 形态 / 模型），再删除被移除的连接——finish 阶段的 health 引用终裁必须
	// 看到已经改选到新连接的三字段，否则会误报 health_check_connection_conflict。
	if patchConnectionPlan != nil {
		connectionTest := accountscore.UsesConnectionHealthCheck(row.capabilityDomain, patchConnectionPlan.healthConnection.modes)
		if err := s.finalizeAccountHealthCheckTrio(ctx, tx, row.id,
			patchConnectionPlan.healthConnection.preset, patchHealthMode, row.healthCheckModel,
			connectionTest, row.capabilityDomain); err != nil {
			return nil, err
		}
		if err := s.finishAccountConnectionsReplacement(ctx, tx, row.id,
			patchRemovedConnections, patchConnectionPlan.healthConnection.preset); err != nil {
			return nil, err
		}
	}

	result := &PatchResult{
		ID:                     row.id,
		ConfigRevision:         row.configRevision,
		ChangedFields:          []string{},
		Name:                   row.name,
		OwnerSystemAccountID:   row.systemAccountID,
		Changes:                changes,
		BalanceIdentityChanged: balanceIdentityChangedFlag,
	}
	if len(changes) == 0 {
		return result, nil
	}
	// 运行态列族在所有写段之后统一并入 SET（Node mainColumns 在 CAS
	// UPDATE 前组装完毕；同列多次赋值只保留最后一次）。
	for _, column := range runtimeColumnOrder {
		sets = append(sets, runtimeColumnClauses[column])
		if runtimeColumnArgs[column] != nil {
			setArgs = append(setArgs, runtimeColumnArgs[column]...)
		}
	}
	// config_revision = config_revision + 1 with the CAS guard re-checked.
	sets = append(sets, "config_revision = config_revision + 1", "updated_at = ?")
	setArgs = append(setArgs, nowISO)
	updateArgs := append(append([]any{}, setArgs...), row.id, row.configRevision)
	exec, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+` SET
		`+strings.Join(sets, ", ")+`
		WHERE id = ? AND config_revision = ? AND deleted_at IS NULL`), updateArgs...)
	if err != nil {
		if duplicate := duplicateAccountNameError(err, row.name); duplicate != nil {
			return nil, duplicate
		}
		return nil, err
	}
	if affected, _ := exec.RowsAffected(); affected != 1 {
		return nil, &RevisionConflictError{Message: RevisionConflictMessage}
	}
	// 代理池粘性租约替换/删除（代理池设计 §6.1「账户 PATCH 改绑池」）：账户
	// UPDATE 与租约写入同一事务。assign = 绑定/改绑池（reason=pool_reassigned，
	// generation 取共享序列；健康全 dead 时 proxyLeaseMember 为空——绑定生效
	// 无租约，首次请求解析补租约）；clear = 解绑/改走直接代理（删除租约，
	// 直接代理绑定不残留租约）。池行锁已在上方变更探测段获取（锁序
	// 池→账户→租约）；assign 助手内的重入加锁为同事务 no-op。
	switch proxyLeaseAction {
	case "assign":
		if proxyLeaseMember != "" {
			if err := s.assignAccountProxyPoolLease(ctx, tx, row.id, proxyLeasePoolID,
				proxyLeaseMember, proxyresolve.AssignmentPoolReassigned); err != nil {
				return nil, err
			}
		}
	case "clear":
		if err := s.clearAccountProxyPoolLease(ctx, tx, row.id); err != nil {
			return nil, err
		}
	}
	// 禁用臂连带清理（总开关设计 §4/§7，同事务）：锁死自动解除（generation+1
	// 使在途锁租约失效）、质量隔离 enforcement 活动行清理（质量处罚语义由
	// error 状态保留，恢复探针不再运行）。B1-2a：人工 status=disabled 臂与
	// 后台探测关闭臂同口径执行这两项清理（禁用账户不得残留 ENGAGED 锁死或
	// active 质量隔离，否则重新启用后被陈旧运行态挡住）；后台探测臂在此之上
	// 还清 J1 pending outbox 与候选版本行并推进 dispatch fence。
	manualDisableCleanup := nextStatus == "disabled"
	if backgroundProbeDisabling || manualDisableCleanup {
		cleanupNotes, err := s.releaseAccountLockAndQualityEnforcement(ctx, tx, row.id, nowISO)
		if err != nil {
			return nil, err
		}
		if backgroundProbeDisabling {
			backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes, cleanupNotes...)
		}
	}
	if backgroundProbeDisabling {
		outboxDelete, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_health_jobs_input_outbox")+`
			WHERE account_id = ? AND status = 'pending'`), row.id)
		if err != nil {
			return nil, err
		}
		if deleted, _ := outboxDelete.RowsAffected(); deleted > 0 {
			backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes,
				PatchChange{Field: "pendingHealthOutbox", Before: deleted, After: 0})
		}
		if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_health_jobs_input_versions")+`
			WHERE account_id = ?`), row.id); err != nil {
			return nil, err
		}
		// circuit incident 关闭（复审 M1）：同事务推进 dispatch fence 并入队
		// dispatch_revision_changed 事件（既有运行时重置链路
		// AdvanceBatchDispatchRevision 同款）；jobs 控制面投影消费事件时按账户
		// 关闭全部非 CLOSED circuit 运行态（含 key / protocol_model 子 scope），
		// 否则已有 incident 继续以 PrepareBlocked 挡真实流量且恢复探针已关。
		// 事件幂等键为 transitionID（dedupe "dispatch:<id>"）。
		if err := s.advanceBatchDispatchRevision(ctx, tx, row.id,
			newRandomID("bgprobe-disable"), now.UnixMilli()); err != nil {
			return nil, err
		}
		backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes,
			PatchChange{Field: "circuitIncident", Before: "待关闭", After: "关闭事件已入队（dispatch fence 推进）"})
	}
	// 授权实例传播（总开关设计 §2/§4）：来源翻转 backgroundProbeEnabled 时，
	// 实例行同事务跟进开关值并做实例侧二态状态归一化（复用
	// temporaryUnavailableContinuousProbeEnabled 的传播链位置）。
	if backgroundProbeDisabling || backgroundProbeEnabling {
		instances, err := s.propagateBackgroundProbeSwitchToAuthorizationInstances(ctx, tx, row.id, backgroundProbeNext, now, nowISO)
		if err != nil {
			return nil, err
		}
		if len(instances) > 0 {
			backgroundProbeCleanupNotes = append(backgroundProbeCleanupNotes,
				PatchChange{Field: "authorizationInstancesSynced", Before: int64(0), After: int64(len(instances))})
		}
	}
	// 重命名臂（归档 account-management-patch.repository.ts:801-805）：名称
	// 变更在同一事务内把每个授权实例的名称沿唯一性阶梯跟进（:1670-1739）；
	// 搜索直读 accounts.name，名称列更新即生效，无派生词项需要维护。归档侧
	// 还把变更实例 id 归入 renamedAuthorizationInstanceIds 驱动事后
	// per-instance lookup 缓存失效——Go lookup 失效通道是登记过的 no-op hook
	// （invalidation.go），网关运行时缓存经 finishPatchSideEffects 的来源账户
	// 整面失效，无需额外通道。
	if nameChanged {
		if _, err := s.syncAuthorizationInstanceNames(ctx, tx, row.id, nextName, nowISO); err != nil {
			return nil, err
		}
	}
	// 授权实例探活开关传播链（归档 account-management-patch.repository.ts
	// :805-843 continuousProbeChanged 臂）：来源账户翻转
	// temporaryUnavailableContinuousProbeEnabled 时，同一事务内对每个授权
	// 实例（authorization_instance_source_account_id = 来源 id）跟进同款
	// UPDATE——开关值跟随、config_revision +1，且 bounded recovery 激活时
	// 对 temporary_unavailable 实例重置冷却重试观察窗口（CASE WHEN 逐字段
	// 移植；非 temporary_unavailable 实例的冷却列保持原值）。归档侧还将
	// 实例 id 归入 renamedAuthorizationInstanceIds 驱动事后 per-instance
	// lookup 缓存失效——Go lookup 失效通道是登记过的 no-op hook
	// （invalidation.go），网关运行时缓存经来源账户已翻转的
	// gatewayRuntimeAffected 整面失效，无需额外通道。
	if probeSwitchChanged {
		if err := s.propagateProbeSwitchToAuthorizationInstances(ctx, tx, row.id, probeSwitchNext,
			boundedRecoveryActivated, boundedRecoveryGeneration, now, nowISO); err != nil {
			return nil, err
		}
	}
	for _, change := range changes {
		result.ChangedFields = append(result.ChangedFields, change.Field)
	}
	result.ConfigRevision = row.configRevision + 1
	result.Tags = savedTags
	if healthCheckRequired {
		result.HealthCheckRequired = true
		result.HealthCheckReason = "configuration"
	}
	if clearFailurePendingTest {
		result.HealthCheckRequired = true
		result.HealthCheckReason = "configuration"
	}
	if backgroundProbeEnableHealthCheck {
		result.HealthCheckRequired = true
		result.HealthCheckReason = "configuration"
	}
	// 总开关翻转审计事件（总开关设计 §10）：明细随事件落操作日志，由路由层
	// 以专用 operationKey 记录。
	if backgroundProbeDisabling {
		result.BackgroundProbeEvent = "disabled"
		result.BackgroundProbeDetails = backgroundProbeCleanupNotes
	} else if backgroundProbeEnabling {
		result.BackgroundProbeEvent = "enabled"
		result.BackgroundProbeDetails = append([]PatchChange{{Field: "backgroundProbeEnabled", Before: false, After: true}}, backgroundProbeCleanupNotes...)
	}
	result.GroupChanged = groupChanged
	result.DispatchBindingChanged = dispatchBindingChanged
	if groupChanged {
		// 归档 :830-834：换组重建绑定携带调度字段 next 终值（非行内旧值）。
		rebuildPriority, rebuildSuper, rebuildFallback := nextPriority, nextSuperPriority == 1, nextFallback == 1
		if row.authorizationID.Valid {
			// T62 深度排查（2026-10-24）：授权实例换绑时 bind-group 载荷不携带
			// 调度字段，next 终值来自实例 accounts 行（恒为初始 0）——直接重建
			// 会清掉 authorized-dispatch 写入的 local_* 调度编辑。改从既有启用
			// 绑定行保留 local_*（无既有绑定行时落默认 0 值）。
			var localPriority, localSuper, localFallback sql.NullInt64
			err := tx.QueryRowContext(ctx, s.bind(`SELECT local_priority, local_super_priority_enabled, local_fallback_enabled
				FROM `+s.table("group_accounts")+` WHERE account_id = ? AND system_account_id = ? AND enabled = 1
				ORDER BY created_at ASC LIMIT 1`), row.id, row.systemAccountID).Scan(&localPriority, &localSuper, &localFallback)
			if err == nil {
				if localPriority.Valid {
					rebuildPriority = int(localPriority.Int64)
				}
				rebuildSuper = localSuper.Int64 == 1
				rebuildFallback = localFallback.Int64 == 1
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if err := s.replaceGroupBinding(ctx, tx, row.id, row.systemAccountID, row.authorizationID,
			groupBindingTarget, rebuildPriority, rebuildSuper, rebuildFallback, nowISO); err != nil {
			return nil, err
		}
	} else if dispatchBindingChanged {
		// 归档 :835-845 的 else-if 臂（BUG-0258）：未换组但调度字段终值变化时，
		// 同一事务内同步启用绑定行的 local_* 快照——网关调度候选排序只读分组
		// 绑定级字段（chain_accounts.go ORDER BY / chain_accounts_secret.go 合成），
		// 只写 accounts 不同步绑定会让排序永远按创建时旧值。
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("group_accounts")+` SET
			local_priority = ?,
			local_super_priority_enabled = ?,
			local_fallback_enabled = ?,
			updated_at = ?
			WHERE account_id = ?
				AND system_account_id = ?
				AND enabled = 1`),
			nextPriority, nextSuperPriority, nextFallback, nowISO, row.id, row.systemAccountID); err != nil {
			return nil, err
		}
	}
	result.postCommitBackgroundProbeDisabling = backgroundProbeDisabling
	result.postCommitManualDisableCleanup = manualDisableCleanup
	if !commitAndFinish {
		return result, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.finishPatchPostCommit(ctx, result)
	return result, nil
}

// finishPatchPostCommit 执行账户 PATCH 提交后的余额快照旧代次清理、运行态
// 清理与缓存失效；普通 PATCH 与父账户 fan-out 共用，必须在事务提交后调用。
func (s *Store) finishPatchPostCommit(ctx context.Context, result *PatchResult) {
	// 余额快照旧代次清理（归档 accounts.routes.ts:355-364：balanceIdentityChanged
	// 时调用 cleanupAccountBalanceSnapshotAfterSave）。Node 的
	// balanceAutoDisabledForMultipleApiKeys 在归档 validateAccountBalanceCapability
	// 里恒为 false，reason 恒为 balance_configuration_changed；端口未装配
	// （nil）时静默跳过，保持本包自包含。
	if result.BalanceIdentityChanged && s.balanceSnapshotCleaner != nil {
		s.balanceSnapshotCleaner.CleanupBalanceSnapshotAfterSave(BalanceSnapshotCleanupRequest{
			AccountID:      result.ID,
			ConfigRevision: result.ConfigRevision,
			Reason:         BalanceSnapshotCleanupReasonConfigurationChanged,
		})
	}
	// Post-commit invalidation (T2 audit; Node
	// account-management-patch.repository.ts:1877-1896): conditional lookup
	// flush + gateway runtime invalidation, best-effort.
	// 禁用臂运行态清理（总开关设计 §4，复审 M1；B1-2a 人工停用臂同口径）：
	// latency 降级 / 探针派生 Key 运行态池 / 网关运行时缓存投影在提交后经装配
	// 端口清理（circuit 运行态由事务内 dispatch fence 事件经 jobs 控制面投影
	// 关闭）。端口缺席降级为仅数据库侧清理；失败按 best-effort 留痕（禁用已
	// 提交，不回滚业务结果），明细随 account_background_probe_disabled 审计
	// 事件落操作日志。
	if result.postCommitBackgroundProbeDisabling || result.postCommitManualDisableCleanup {
		if cleanup := s.backgroundProbeRuntimeCleanup; cleanup != nil {
			if _, err := cleanup.ClearDisabledBackgroundProbeRuntime(ctx, BackgroundProbeRuntimeCleanupInput{
				AccountID:              result.ID,
				SystemAccountID:        result.OwnerSystemAccountID,
				ExpectedConfigRevision: result.ConfigRevision,
			}); err != nil {
				if result.postCommitBackgroundProbeDisabling {
					slog.Warn("后台自动探测已关闭，但网关运行态清理失败",
						"event", "account_background_probe_disabled_runtime_cleanup_failed",
						"accountId", result.ID, "error", err)
					result.BackgroundProbeDetails = append(result.BackgroundProbeDetails,
						PatchChange{Field: "runtimeCleanup", Before: "待清理", After: "清理失败（错误已留痕）"})
				} else {
					slog.Warn("账户已停用，但网关运行态清理失败",
						"event", "account_disabled_runtime_cleanup_failed",
						"accountId", result.ID, "error", err)
				}
			} else if result.postCommitBackgroundProbeDisabling {
				result.BackgroundProbeDetails = append(result.BackgroundProbeDetails,
					PatchChange{Field: "runtimeCleanup", Before: "待清理", After: "已清理"})
			}
		} else if result.postCommitBackgroundProbeDisabling {
			result.BackgroundProbeDetails = append(result.BackgroundProbeDetails,
				PatchChange{Field: "runtimeCleanup", Before: "待清理", After: "运行态清理端口未装配，仅完成数据库侧清理"})
		}
	}
	s.finishPatchSideEffects(ctx, result)
}

// releaseAccountLockAndQualityEnforcement ends the account's lock state with an
// explicit terminal write (enabled=0 / UNLOCKED and a generation advance so
// in-flight leases stop matching) and clears the active quality-enforcement
// row inside the caller's transaction. Shared by the background-probe disable
// arm and the manual status=disabled arm (B1-2a) so both carry one SQL shape.
// Returns the audit notes the background-probe disable event consumes.
func (s *Store) releaseAccountLockAndQualityEnforcement(ctx context.Context, tx *sql.Tx, accountID, nowISO string) ([]PatchChange, error) {
	notes := []PatchChange{}
	lockRelease, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_lock_states")+` SET
		enabled = 0,
		lock_state = 'UNLOCKED',
		incident_id = NULL,
		incident_started_at = NULL,
		deadline_at = NULL,
		original_status = NULL,
		provenance = NULL,
		next_retry_at_ms = NULL,
		lease_id = NULL,
		lease_until_ms = NULL,
		generation = generation + 1,
		updated_at = ?
		WHERE account_id = ? AND enabled = 1`), nowISO, accountID)
	if err != nil {
		return nil, err
	}
	if released, _ := lockRelease.RowsAffected(); released > 0 {
		notes = append(notes, PatchChange{Field: "lockState", Before: "已锁死", After: "已自动解除"})
	}
	enforcementClear, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_quality_enforcements")+` SET
		state = 'cleared',
		recovery_due_at = NULL,
		recovery_lease_owner = NULL,
		recovery_lease_until = NULL,
		cleared_at = ?,
		updated_at = ?
		WHERE account_id = ? AND state = 'active'`), nowISO, nowISO, accountID)
	if err != nil {
		return nil, err
	}
	if cleared, _ := enforcementClear.RowsAffected(); cleared > 0 {
		notes = append(notes, PatchChange{Field: "qualityEnforcement", Before: "active", After: "cleared"})
	}
	return notes, nil
}

// propagateProbeSwitchToAuthorizationInstances mirrors the Node
// continuousProbeChanged arm (:805-843): lock the authorization instances of
// the source account (Postgres FOR UPDATE), then fan the switch across them
// in the same transaction — flag follows the source, config_revision bumps,
// and an activated bounded recovery window resets the cooldown-retry
// observation fields for temporary_unavailable instances only (CASE WHEN
// keeps other statuses untouched).
func (s *Store) propagateProbeSwitchToAuthorizationInstances(ctx context.Context, tx *sql.Tx, sourceAccountID string, next int, activated bool, generation string, now time.Time, nowISO string) error {
	lockSuffix := " FOR UPDATE"
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
		WHERE authorization_instance_source_account_id = ?
			AND deleted_at IS NULL
		ORDER BY id ASC`+lockSuffix), sourceAccountID)
	if err != nil {
		return err
	}
	instanceIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		instanceIDs = append(instanceIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(instanceIDs) == 0 {
		return nil
	}
	activatedFlag := 0
	if activated {
		activatedFlag = 1
	}
	observationStarted := any(nil)
	if activated {
		observationStarted = nowISO
	}
	cooldownGeneration := any(nil)
	if activated && generation != "" {
		cooldownGeneration = generation
	}
	cooldownUntil := any(nil)
	if activated {
		if cooldown := initialCooldownUntilForStatus("temporary_unavailable", now); cooldown != "" {
			cooldownUntil = cooldown
		}
	}
	_, err = tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+` SET
		temporary_unavailable_continuous_probe_enabled = ?,
		config_revision = config_revision + 1,
		cooldown_retest_failure_count = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN 0 ELSE cooldown_retest_failure_count END,
		cooldown_retest_observation_started_at = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN ? ELSE cooldown_retest_observation_started_at END,
		cooldown_retest_generation = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN ? ELSE cooldown_retest_generation END,
		cooldown_retest_last_at = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN NULL ELSE cooldown_retest_last_at END,
		cooldown_retest_last_status_code = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN NULL ELSE cooldown_retest_last_status_code END,
		cooldown_until = CASE WHEN ? = 1 AND status = 'temporary_unavailable' THEN ? ELSE cooldown_until END,
		updated_at = ?
		WHERE authorization_instance_source_account_id = ?
			AND deleted_at IS NULL`),
		next,
		activatedFlag, activatedFlag, observationStarted,
		activatedFlag, cooldownGeneration,
		activatedFlag,
		activatedFlag,
		activatedFlag, cooldownUntil,
		nowISO,
		sourceAccountID)
	return err
}

// backgroundProbeNormalizedStatus 推导手动模式二态收敛目标（总开关设计 §4）：
// pending_test → active；temporary_unavailable / rate_limited 一律 → error
// （2026-10-30 复审修订：显式策略 / 系统额度冷却与探针冷却共用同一
// cooldown_retest_generation fence，来源标记不可靠，全部转异常保留人工恢复，
// 不覆盖用户显式策略意图；last_error_message 由禁用清理臂写入）；quality_isolated
// → error（质量处罚语义保留，enforcement 清理由调用方执行）；error / disabled /
// active 返回空串表示无需归一化。
func backgroundProbeNormalizedStatus(status string) string {
	switch status {
	case "pending_test":
		return "active"
	case "temporary_unavailable", "rate_limited", "quality_isolated":
		return "error"
	}
	return ""
}

// propagateBackgroundProbeSwitchToAuthorizationInstances mirrors the Node
// continuousProbeChanged arm's propagation position (归档
// account-management-patch.repository.ts :805-843) for the background-probe
// master switch: every live authorization instance follows the source value in
// the same transaction, and each instance row additionally collapses to the
// two-state manual-mode semantics (二态状态归一化 + 冷却/健康列族清理 + 锁死
// 解除 + dispatch fence 推进入队 circuit 关闭事件 + pending J1 outbox 删除)。
// 实例行数与来源账户授权数同量级，逐行 UPDATE 换取与来源臂一致的逐状态判定；
// 行锁 FOR UPDATE 串行化并发实例写入。
func (s *Store) propagateBackgroundProbeSwitchToAuthorizationInstances(ctx context.Context, tx *sql.Tx, sourceAccountID string, next int, now time.Time, nowISO string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id, status, schedulable, expedited_recovery_enabled
		FROM `+s.table("accounts")+`
		WHERE authorization_instance_source_account_id = ?
			AND deleted_at IS NULL
		ORDER BY id ASC
		FOR UPDATE`), sourceAccountID)
	if err != nil {
		return nil, err
	}
	type instanceRow struct {
		id                       string
		status                   string
		schedulable              int
		expeditedRecoveryEnabled int
	}
	instances := []instanceRow{}
	for rows.Next() {
		var row instanceRow
		if err := rows.Scan(&row.id, &row.status, &row.schedulable, &row.expeditedRecoveryEnabled); err != nil {
			rows.Close()
			return nil, err
		}
		instances = append(instances, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 实例 circuit 关闭事件的幂等基 id（复审 M1）：逐实例经
	// BatchFamilyDispatchTransitionID 派生唯一 transitionID，dedupe 键
	// "dispatch:<derived>" 不冲突。
	instanceTransitionID := newRandomID("bgprobe-disable-instance")
	for _, instance := range instances {
		// 二态归一化仅在「关闭」方向生效（二轮复审 Minor-3）：重开方向状态保持
		// ——手动模式期间被显式策略写成冷却/限流的实例在重新开启时静默转异常
		// 会覆盖可人工处理的现状；与来源臂「归一化仅 backgroundProbeDisabling
		// 时推导」对称。
		target := ""
		if next == 0 {
			target = backgroundProbeNormalizedStatus(instance.status)
		}
		sets := []string{
			"background_probe_enabled = ?",
			"config_revision = config_revision + 1",
			"updated_at = ?",
		}
		args := []any{next, nowISO}
		if next == 0 {
			// 实例侧与来源同款列族清理（§4 禁用同步）。
			sets = append(sets,
				"cooldown_until = NULL",
				"cooldown_retest_failure_count = 0",
				"cooldown_retest_observation_started_at = NULL",
				"cooldown_retest_generation = NULL",
				"cooldown_retest_last_at = NULL",
				"cooldown_retest_last_status_code = NULL",
				"next_health_check_at = NULL",
				"health_check_failure_count = 0",
				"health_check_failure_started_at = NULL")
			if target == "error" && (instance.status == "temporary_unavailable" || instance.status == "rate_limited") {
				sets = append(sets, "last_error_message = ?")
				args = append(args, "手动模式：原冷却/限流状态转为异常，需人工恢复")
			}
			if instance.expeditedRecoveryEnabled == 1 {
				sets = append(sets, "expedited_recovery_enabled = 0")
			}
		}
		if target != "" && target != instance.status {
			sets = append(sets, "status = ?", "schedulable = ?")
			args = append(args, target, boolInt(target == "active"))
		}
		args = append(args, instance.id)
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+` SET
			`+strings.Join(sets, ", ")+`
			WHERE id = ?`), args...); err != nil {
			return nil, err
		}
		if next == 0 {
			// 实例锁死解除（复审 M1 补漏）：与来源臂同款 UPDATE——残留 enabled
			// 行会让实例滞留 ENGAGED 且手动模式禁止重新锁死，generation+1 使
			// 在途锁租约失效。
			if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_lock_states")+` SET
				enabled = 0,
				lock_state = 'UNLOCKED',
				incident_id = NULL,
				incident_started_at = NULL,
				deadline_at = NULL,
				original_status = NULL,
				provenance = NULL,
				next_retry_at_ms = NULL,
				lease_id = NULL,
				lease_until_ms = NULL,
				generation = generation + 1,
				updated_at = ?
				WHERE account_id = ? AND enabled = 1`), nowISO, instance.id); err != nil {
				return nil, err
			}
			// 实例 dispatch fence 推进（复审 M1）：jobs 控制面投影消费事件时
			// 关闭实例名下 circuit 运行态（含 key / protocol_model 子 scope）。
			if err := s.advanceBatchDispatchRevision(ctx, tx, instance.id,
				accountstransfer.BatchFamilyDispatchTransitionID(instanceTransitionID, instance.id),
				now.UnixMilli()); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_health_jobs_input_outbox")+`
				WHERE account_id = ? AND status = 'pending'`), instance.id); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_health_jobs_input_versions")+`
				WHERE account_id = ?`), instance.id); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_quality_enforcements")+` SET
				state = 'cleared',
				recovery_due_at = NULL,
				recovery_lease_owner = NULL,
				recovery_lease_until = NULL,
				cleared_at = ?,
				updated_at = ?
				WHERE account_id = ? AND state = 'active'`), nowISO, nowISO, instance.id); err != nil {
				return nil, err
			}
		} else if instance.status == "active" && instance.schedulable == 1 {
			// 实例重新开启：active 实例清排期由派发臂即时补检查（与来源臂
			// 同款语义；无排期列写入则保持现状）。
			if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_health_jobs_input_versions")+`
				(account_id, current_version, reserved_at) VALUES (?, 1, ?)
				ON CONFLICT (account_id) DO NOTHING`), instance.id, nowISO); err != nil {
				return nil, err
			}
		}
	}
	instanceIDs := make([]string, 0, len(instances))
	for _, instance := range instances {
		instanceIDs = append(instanceIDs, instance.id)
	}
	return instanceIDs, nil
}

// syncAuthorizationInstanceNames mirrors syncAuthorizationInstanceNamesInClient
// (account-management-patch.repository.ts:1670-1708): every live
// authorization instance of the renamed source account follows the new source
// name through the uniqueness ladder inside the caller's transaction. The
// changed ids feed the archived per-instance lookup flush, which Go covers
// through the source-account-wide invalidation in finishPatchSideEffects.
func (s *Store) syncAuthorizationInstanceNames(ctx context.Context, tx *sql.Tx, sourceAccountID, sourceName, nowISO string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id, system_account_id, authorization_instance_authorization_id, name
		FROM `+s.table("accounts")+`
		WHERE authorization_instance_source_account_id = ?
			AND deleted_at IS NULL
		ORDER BY created_at ASC, id ASC`), sourceAccountID)
	if err != nil {
		return nil, err
	}
	type instanceRow struct {
		id, systemAccountID, authorizationID, name string
	}
	instances := []instanceRow{}
	for rows.Next() {
		var row instanceRow
		var authorizationID, name sql.NullString
		if err := rows.Scan(&row.id, &row.systemAccountID, &authorizationID, &name); err != nil {
			rows.Close()
			return nil, err
		}
		row.authorizationID = authorizationID.String
		row.name = name.String
		instances = append(instances, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	changed := []string{}
	for _, row := range instances {
		if row.id == "" || row.systemAccountID == "" || row.authorizationID == "" {
			continue
		}
		nextName, err := s.uniqueAuthorizedInstanceName(ctx, tx, sourceName, row.systemAccountID, row.authorizationID, row.id)
		if err != nil {
			return nil, err
		}
		if row.name == nextName {
			continue
		}
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+`
			SET name = ?, updated_at = ? WHERE id = ?`), nextName, nowISO, row.id); err != nil {
			return nil, err
		}
		changed = append(changed, row.id)
	}
	return changed, nil
}

// uniqueAuthorizedInstanceName mirrors uniqueAuthorizedAccountNameInClient
// (:1710-1739): the trimmed source name (fallback 授权账户), the first six
// characters of the authorization id tail, then the `-<shortId>` and
// `-<shortId>-<n>` candidate ladder capped at 1000 before the timestamp
// fallback.
func (s *Store) uniqueAuthorizedInstanceName(ctx context.Context, q queryer, sourceName, systemAccountID, authorizationID, exceptAccountID string) (string, error) {
	baseName := strings.TrimSpace(sourceName)
	if baseName == "" {
		baseName = "授权账户"
	}
	shortID := authorizationID
	if idx := strings.LastIndex(authorizationID, "_"); idx >= 0 {
		shortID = authorizationID[idx+1:]
	}
	if len(shortID) > 6 {
		shortID = shortID[:6]
	}
	if shortID == "" {
		shortID = authorizationID
		if len(shortID) > 6 {
			shortID = shortID[len(shortID)-6:]
		}
	}
	candidates := []string{baseName, baseName + "-" + shortID}
	for _, candidate := range candidates {
		available, err := s.authorizedInstanceNameAvailable(ctx, q, systemAccountID, candidate, exceptAccountID)
		if err != nil {
			return "", err
		}
		if available {
			return candidate, nil
		}
	}
	for index := 2; index <= 1000; index++ {
		candidate := baseName + "-" + shortID + "-" + strconv.Itoa(index)
		available, err := s.authorizedInstanceNameAvailable(ctx, q, systemAccountID, candidate, exceptAccountID)
		if err != nil {
			return "", err
		}
		if available {
			return candidate, nil
		}
	}
	return baseName + "-" + shortID + "-" + strconv.FormatInt(time.Now().UnixMilli(), 10), nil
}

// authorizedInstanceNameAvailable mirrors the :1719-1727 availability probe
// against the partial unique index idx_accounts_owner_name_unique
// (system_account_id, name) WHERE deleted_at IS NULL.
func (s *Store) authorizedInstanceNameAvailable(ctx context.Context, q queryer, systemAccountID, name, exceptAccountID string) (bool, error) {
	var id string
	err := q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
		WHERE system_account_id = ? AND name = ? AND id <> ? AND deleted_at IS NULL
		LIMIT 1`), systemAccountID, name, exceptAccountID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, nil
}

func scheduleNextCheckArg(schedule *AvailabilitySchedule, now time.Time) sql.NullString {
	if raw, ok := NextScheduleCheckAt(schedule, now); ok {
		return sql.NullString{String: raw, Valid: true}
	}
	return sql.NullString{}
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func tagListsEqual(tags []TagSummary, names []string) bool {
	if len(tags) != len(names) {
		return false
	}
	for index := range tags {
		if tags[index].Name != names[index] {
			return false
		}
	}
	return true
}

// loadAccountModelMappings mirrors loadModelMappingsInClient: the persisted
// mapping rows projected in the AccountModelMapping shape（自定义模型与模型映射
// 设计 §6 v27 形态——target_supported_model_id 经支持项 JOIN 反解名字；旧
// UpstreamModel/UpstreamEndpointFamily 字段镜像同一值供 accountstransfer 等
// 旧字段消费者过渡，P2b2 迁移后删除；目标连接是账户唯一启用连接，不再投影）。
func (s *Store) loadAccountModelMappings(ctx context.Context, q queryer, accountID string) ([]ModelMapping, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT account_entry_mappings.source_model, account_entry_mappings.source_match_mode,
			account_entry_mappings.source_endpoint_family,
			account_supported_models.upstream_model, account_entry_mappings.target_endpoint_family,
			account_entry_mappings.enabled
		FROM `+s.table("account_entry_mappings")+` account_entry_mappings
		INNER JOIN `+s.table("account_supported_models")+` account_supported_models
			ON account_supported_models.account_id = account_entry_mappings.account_id
			AND account_supported_models.id = account_entry_mappings.target_supported_model_id
		WHERE account_entry_mappings.account_id = ?
		ORDER BY account_entry_mappings.source_model ASC, account_entry_mappings.source_endpoint_family ASC`), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mappings := []ModelMapping{}
	for rows.Next() {
		var mapping ModelMapping
		var enabled int
		if err := rows.Scan(&mapping.SourceModel, &mapping.SourceMatchMode, &mapping.SourceEndpointFamily,
			&mapping.TargetSupportedModel, &mapping.TargetEndpointFamily, &enabled); err != nil {
			return nil, err
		}
		if strings.TrimSpace(mapping.SourceMatchMode) == "" {
			mapping.SourceMatchMode = accountscore.SupportMatchModeExact
		}
		// 旧字段镜像（过渡期消费者与审计载荷一致性）。
		mapping.UpstreamModel = mapping.TargetSupportedModel
		mapping.UpstreamEndpointFamily = mapping.TargetEndpointFamily
		if enabled == 1 {
			enabledFlag := true
			mapping.Enabled = &enabledFlag
		} else {
			disabledFlag := false
			mapping.Enabled = &disabledFlag
		}
		mappings = append(mappings, mapping)
	}
	return mappings, rows.Err()
}

// parseStoredBalanceConfig decodes a stored/canonical balance config JSON
// payload; "{}" and empty text decode to nil (the Node parseBalanceConfig
// fallback for a disabled config).
func parseStoredBalanceConfig(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, nil
	}
	if len(parsed) == 0 {
		return nil, nil
	}
	return parsed, nil
}

// balanceIdentityValue mirrors accountBalanceQueryIdentity: the observable
// balance query identity (enabled flag, normalized config, provider/type,
// effective Key fingerprints, normalized base URL and proxy reference).
// proxyPoolID 是代理池设计 §10.3 的池绑定维度：池绑定/改绑改变有效出口，
// 身份比较必须包含配置池 ID（租约成员迁移的代次重置由余额读面承载，本写面
// 以配置绑定参与身份，任何池列变化都会重置刷新代次）。
func (s *Store) balanceIdentityValue(enabled bool, config map[string]any, providerCode string, credentials Credentials, proxyProfileID any, proxyPoolID any) map[string]any {
	fingerprints := []any{}
	for _, key := range EffectiveAccountApiKeys(credentials) {
		fingerprints = append(fingerprints, s.balanceAPIKeyFingerprint(key))
	}
	identity := map[string]any{
		"enabled":                     enabled,
		"providerCode":                providerCode,
		"effectiveApiKeyFingerprints": fingerprints,
	}
	if config != nil {
		identity["normalizedConfig"] = config
	}
	identity["normalizedBaseUrl"] = normalizedBalanceBaseURL(credentials["base_url"])
	if text, ok := proxyProfileID.(string); ok && strings.TrimSpace(text) != "" {
		identity["proxyProfileId"] = strings.TrimSpace(text)
	}
	if text, ok := proxyPoolID.(string); ok && strings.TrimSpace(text) != "" {
		identity["proxyPoolId"] = strings.TrimSpace(text)
	}
	return identity
}

// balanceIdentityEqual deep-compares two identity records via the canonical
// JSON shapes (Node isDeepStrictEqual).
func balanceIdentityEqual(left, right map[string]any) bool {
	return credentialValueJSONText(left) == credentialValueJSONText(right)
}

// credentialValueJSONText renders a decoded-JSON value's canonical text so
// deep-equality checks compare deterministic JSON text (mirrors
// isDeepStrictEqual over decoded records; plain == would panic on slices).
func credentialValueJSONText(value any) string {
	raw, err := json.Marshal(canonicalizeJSONValue(value))
	if err != nil {
		return "unmarshalable"
	}
	return string(raw)
}

// healthCheckTrioPresentFields 统计健康检查配置在补丁载荷中的出现字段数
// （协议单选改造后只剩检查模型一个可编辑字段；连接与形态自动派生）。
// patchHasMixedEditField mirrors the archive mixed-commit allowlist
// (account-management-patch.repository.ts:1116-1119): every editable field
// beyond expectedConfigRevision/clearFailureState counts as a mixed commit.
// The third whitelisted key runtimeResetRequireUnlocked is an internal
// runtime-reset fence that never appears on the Go edit surface (the Go
// runtime-reset path does not route through Store.Patch).
func patchHasMixedEditField(input PatchInput) bool {
	return input.Name != nil ||
		input.Notes != nil ||
		input.Status != nil ||
		input.ConcurrencyLimit != nil ||
		input.RPMLimit != nil ||
		input.Priority != nil ||
		input.SuperPriorityEnabled != nil ||
		input.FallbackEnabled != nil ||
		input.CredentialsPresent ||
		input.SupportedModelsPresent ||
		input.HealthCheckModel != nil ||
		input.TagsPresent ||
		input.AccountExpiresAtPresent ||
		input.AvailabilitySchedulePresent ||
		input.ModelMappingsPresent ||
		input.ProxyProfileIDPresent ||
		input.ProxyPoolIDPresent ||
		input.GroupIDPresent ||
		input.BalanceQueryEnabled != nil ||
		input.BalanceQueryConfigPresent ||
		input.TemporaryUnavailableContinuousProbeEnabled != nil ||
		input.BackgroundProbeEnabled != nil ||
		input.ExpeditedRecoveryEnabled != nil
}

// initialCooldownUntilForStatus mirrors initialCooldownUntilForStatus
// (account-runtime-mutation-helpers.ts:36-55): temporary_unavailable arms the
// bounded-recovery initial backoff of 3 seconds
// (temporaryUnavailableInitialBackoffSeconds = 3，与冷却重试退避表首项一致：
// 归档 JUHE_AI_GATEWAY_ACCOUNT_CIRCUIT_BACKOFF_MS 默认 [3s, 5s, ...] / Go jobs
// opsjobs.CircuitBackoffMS[0] = 3s)。仅被两个 bounded-recovery 臂使用（归档
// :664 来源账户观察窗口重启、:837 授权实例传播 CASE WHEN），两处在归档中都是
// 3 秒初始退避，非 5 分钟标准冷却语义。
func initialCooldownUntilForStatus(status string, now time.Time) string {
	if status == "temporary_unavailable" {
		return isoMillis(now.Add(3 * time.Second))
	}
	return ""
}

// loadEnabledGroupBindingID mirrors loadEnabledGroupIdInClient.
func (s *Store) loadEnabledGroupBindingID(ctx context.Context, q queryer, accountID, systemAccountID string) (string, error) {
	var groupID string
	err := q.QueryRowContext(ctx, s.bind(`SELECT group_id
		FROM `+s.table("group_accounts")+`
		WHERE account_id = ?
			AND system_account_id = ?
			AND enabled = 1
		ORDER BY updated_at DESC, group_id ASC, account_id ASC
		LIMIT 1`), accountID, systemAccountID).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return groupID, nil
}

// assertGroupCanBind mirrors assertGroupCanBindInClient: same owner, still
// enabled — otherwise the route renders 400 账户分组无效（组无 provider 维度，
// 供应商解耦设计 §8）.
func (s *Store) assertGroupCanBind(ctx context.Context, q queryer, groupID, systemAccountID string) error {
	var groupOwner string
	var enabled int64
	var groupKind string
	lockSuffix := " FOR UPDATE"
	err := q.QueryRowContext(ctx, s.bind(`SELECT system_account_id, enabled, group_kind
		FROM `+s.table("groups")+`
		WHERE id = ?`+lockSuffix), groupID).Scan(&groupOwner, &enabled, &groupKind)
	if errors.Is(err, sql.ErrNoRows) {
		return &ValidationError{Message: "账户分组无效"}
	}
	if err != nil {
		return err
	}
	if groupKind == "super" {
		return &ValidationError{Message: "超级分组不能直接绑定账户", Code: "group_kind_conflict"}
	}
	if groupOwner != systemAccountID || enabled != 1 {
		return &ValidationError{Message: "账户分组无效"}
	}
	return nil
}

// replaceGroupBinding mirrors replaceGroupBindingInClient: delete the enabled
// binding rows for the account, then upsert the target binding with the
// account's dispatch fields preserved (local_priority family).
func (s *Store) replaceGroupBinding(ctx context.Context, q queryer, accountID, systemAccountID string, authorizationID sql.NullString, groupID string, priority int, superPriority, fallback bool, nowISO string) error {
	if authorizationID.Valid && strings.TrimSpace(authorizationID.String) != "" {
		// 接收方绑定授权实例：实例必须属于当前用户且 runtime 仍为 active。
		// 授权接收方以来源材料实时跟随，这里直接拒绝。
		var status string
		err := q.QueryRowContext(ctx, s.bind(`SELECT status FROM `+s.table("resource_authorizations")+`
			WHERE id = ? AND grantee_system_account_id = ? AND resource_type = 'account'
			LIMIT 1`), authorizationID.String, systemAccountID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return &ValidationError{Message: "授权账户当前不可绑定"}
		}
		if err != nil {
			return err
		}
		if status != "active" {
			return &ValidationError{Message: "授权账户当前不可绑定，请先在授权中心处理来源状态"}
		}
	}
	if _, err := q.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("group_accounts")+`
		WHERE account_id = ?
			AND system_account_id = ?`), accountID, systemAccountID); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("group_accounts")+`
		(system_account_id, group_id, account_id, account_authorization_id,
		 local_priority, local_super_priority_enabled, local_fallback_enabled,
		 enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(group_id, account_id) DO UPDATE SET
			system_account_id = excluded.system_account_id,
			account_authorization_id = excluded.account_authorization_id,
			local_priority = excluded.local_priority,
			local_super_priority_enabled = excluded.local_super_priority_enabled,
			local_fallback_enabled = excluded.local_fallback_enabled,
			enabled = 1,
			updated_at = excluded.updated_at`),
		systemAccountID, groupID, accountID, authorizationID,
		priority, boolInt(superPriority), boolInt(fallback), nowISO, nowISO); err != nil {
		return err
	}
	return nil
}
