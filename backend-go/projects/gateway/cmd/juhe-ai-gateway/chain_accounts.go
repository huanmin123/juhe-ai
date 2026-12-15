package main

// G20 phase-3 composition-root account read seam: the full
// gatewayruntimecache.AccountsSelector implementation the runtime cache needs
// to hydrate dispatchable OpenAI accounts for a group.
//
// Node authority (backend/src/storage):
//   - openai-account-selector.repository.ts (listOpenAIAccountsForGroupResult,
//     resolveGroupUsageAccessMetadata, resolveOpenAIAccountAccess,
//     canScheduleAuthorizedAccount, openAIAccountSecretFromRow,
//     runtimeOpenAIAccountCredentials),
//   - gateway-dispatch-candidate-window.repository.ts
//     (listGatewayDispatchCandidateRows + listGatewayDispatchModelCandidateRows
//     + orderGatewayDispatchCandidateRowsForDispatch + the fresh quality rows),
//   - proxy.repository.ts (resolveProxyUrlsForProfiles + proxyUrlFromRow),
//   - openai-endpoint-modes.ts + provider-protocol.ts (runtime endpoint modes).
//
// 账户内 API Key 池投影（accountApiKeyEntries / pool isolation /
// account_api_key_runtime_states 水合）已随多 key 机制退役删除。
//
// Every field of the Node OpenAIAccountSecret projection is hydrated; nothing
// degrades silently (a missing stats quality table or an undecryptable proxy
// credential surfaces as the Node error / `unavailable` contract).

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayscheduling"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
)

// dispatchCandidateScanLimitFor mirrors
// gatewayDispatchAccountCandidateScanLimit = limit * 2
// (openai-account-selector.types.ts:208). The final limit itself is
// configuration: Node dispatchAccountCandidateLimit =
// integerConfig('JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT',
// concurrency.globalMax, 1, 50_000) (runtime.ts:770) — the candidate windows
// (LIMIT ?), the hydration batching and the diagnostics all consume the
// runtime value instead of a fixed constant.
func dispatchCandidateScanLimitFor(finalLimit int) int { return finalLimit * 2 }

// chainAccountsSelector implements gatewayruntimecache.AccountsSelector over
// the business + stats databases.
type chainAccountsSelector struct {
	db      *sql.DB
	statsDB *sql.DB
	secret  string
	now     func() time.Time
	// candidateFinalLimit mirrors gatewayDispatchAccountCandidateLimit
	// (runtimeConfig.gateway.dispatchAccountCandidateLimit, default
	// concurrency.globalMax); candidateScanLimit = finalLimit * 2.
	candidateFinalLimit int
	candidateScanLimit  int
	// globalConcurrencyMax maps retired high_concurrency policies on read.
	globalConcurrencyMax int
	// proxyTargets 是池绑定候选的只读解析器（代理池设计 §10.1）：
	// 非 nil 时 hydration 批内批量解析池租约成员；nil 保持旧行为（测试/未装配）。
	proxyTargets chainProxyTargetResolver
}

// chainProxyTargetResolver is the read-only pool resolution surface used by
// candidate hydration. The gateway supplies a writer-backed resolver only at
// dispatch preparation, never here: request-time lease repair must not run for
// accounts outside the current request (proxy design §10.1).
type chainProxyTargetResolver interface {
	ResolveBatch(ctx context.Context, accountIDs []string) (map[string]proxyresolve.Target, error)
	CheckMemberHealth(ctx context.Context, profileID string) (proxyresolve.HealthState, string, error)
}

func (s *chainAccountsSelector) SetProxyTargets(resolver chainProxyTargetResolver) {
	s.proxyTargets = resolver
}

// newChainAccountsSelector keeps the phase-2 constructor signature; quality
// reads fall back to the business handle when no separate stats handle is
// supplied (the dual-handle constructor is newChainAccountsSelectorWithStats).
// dispatchAccountCandidateLimit comes from the runtime config (Node default
// concurrency.globalMax, bounded 1..50000); out-of-range values fail the
// constructor like the Node integerConfig range error.
func newChainAccountsSelector(db *sql.DB, secret string, now func() time.Time, dispatchAccountCandidateLimit int) (*chainAccountsSelector, error) {
	return newChainAccountsSelectorWithStats(db, db, secret, now, dispatchAccountCandidateLimit)
}

// newChainAccountsSelectorWithStats wires the stats database the fresh
// account_quality_scores reads run against (Node getStatsDatabase()).
func newChainAccountsSelectorWithStats(db *sql.DB, statsDB *sql.DB, secret string, now func() time.Time, dispatchAccountCandidateLimit int) (*chainAccountsSelector, error) {
	if db == nil {
		return nil, fmt.Errorf("网关链账户选择器需要业务数据库")
	}
	if dispatchAccountCandidateLimit < 1 || dispatchAccountCandidateLimit > 50000 {
		return nil, fmt.Errorf("JUHE_AI_GATEWAY_DISPATCH_ACCOUNT_CANDIDATE_LIMIT 必须在 1-50000 范围内: %d", dispatchAccountCandidateLimit)
	}
	if statsDB == nil {
		statsDB = db
	}
	if now == nil {
		now = time.Now
	}
	return &chainAccountsSelector{
		db:                   db,
		statsDB:              statsDB,
		secret:               secret,
		now:                  now,
		candidateFinalLimit:  dispatchAccountCandidateLimit,
		candidateScanLimit:   dispatchCandidateScanLimitFor(dispatchAccountCandidateLimit),
		globalConcurrencyMax: gatewayscheduling.DefaultGlobalConcurrencyMax,
	}, nil
}

// SetGlobalConcurrencyMax passes the runtime JUHE_AI_CONCURRENCY_GLOBAL_MAX
// value used to map retired high_concurrency policies.
func (s *chainAccountsSelector) SetGlobalConcurrencyMax(value int) {
	if value > 0 {
		s.globalConcurrencyMax = value
	}
}

func (s *chainAccountsSelector) table(name string) string {
	return "juhe_business." + name
}

func (s *chainAccountsSelector) statsTable(name string) string {
	return "juhe_stats." + name
}

func (s *chainAccountsSelector) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + fmt.Sprint(index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

// ---------------------------------------------------------------------------
// candidate row (OpenAIGroupAccountSelectionRow)
// ---------------------------------------------------------------------------

// chainCandidateRow is the group_accounts + accounts join row the selector
// hydrates (the full Node OpenAIGroupAccountSelectionRow shape).
type chainCandidateRow struct {
	AccountID              string
	BindingSystemAccountID sql.NullString
	GroupID                sql.NullString
	AccountAuthorizationID sql.NullString
	LocalPriority          sql.NullInt64
	LocalSuperPriority     sql.NullInt64
	LocalFallback          sql.NullInt64
	BindingCreatedAt       sql.NullString // model-candidate window only

	ID              string
	SystemAccountID string
	// VendorCode / ConnectionDriverCode 是供应商解耦后的连接身份列（供应商与
	// 上游协议面重构设计 §1.1/§2.1；revision 45 起 accounts.vendor_code 列已
	// 删，CHECK 曾强制两者恒等）：候选窗口只投影 accounts.connection_driver_code，
	// 授权实例经 source_accounts 的 resource_* 别名读取（消费方
	// resourceConnectionDriverCode）。vendor 值域与旧 providerCode 同名，
	// VendorCode/ResourceVendorCode 字段保留旧名仅作连接身份透传，扫描后由
	// driver 列回填（值恒等，派发判定消费方零改动）；driver 列目标形态 NOT NULL，
	// 存量库迁移窗口允许 NULL 行，读取归一为空串。
	VendorCode                   sql.NullString
	ConnectionDriverCode         sql.NullString
	ResourceVendorCode           sql.NullString
	ResourceConnectionDriverCode sql.NullString
	// accounts.provider_protocol_profile_id / client_compatibility（含
	// resource_* 同名两列）已随设计 §9.11 退役，候选窗口不再投影。
	ProtocolCode                             sql.NullString
	ProtocolVersion                          sql.NullString
	Name                                     string
	Status                                   string
	Schedulable                              int
	BackgroundProbeDisabled                  bool
	ConcurrencyLimit                         int
	RPMLimit                                 int
	Priority                                 int
	SuperPriorityEnabled                     int
	FallbackEnabled                          int
	ConfigRevision                           sql.NullInt64
	DispatchRevision                         sql.NullInt64
	CredentialsEncrypted                     sql.NullString
	ProxyProfileID                           sql.NullString
	ProxyPoolID                              sql.NullString
	CooldownUntil                            sql.NullString
	LastErrorMessage                         sql.NullString
	StreamFailureCount                       sql.NullInt64
	StreamFailureWindowStartedAt             sql.NullString
	AccountExpiresAt                         sql.NullString
	HealthCheckModel                         sql.NullString
	HealthCheckEndpointMode                  sql.NullString
	AuthorizationInstanceSourceAccountID     sql.NullString
	AuthorizationInstanceAuthorizationID     sql.NullString
	AuthorizationInstanceOwnerSystemAccountI sql.NullString
	// CapabilityDomain 是账户能力域投影（COALESCE(source_accounts.capability_domain,
	// accounts.capability_domain)：授权实例继承来源账户域，直连账户落自身；
	// 五域退役修订的域闸门输入，五域退役设计 §4）。列 NOT NULL DEFAULT 'chat'，
	// COALESCE 只在 source 行缺失（LEFT JOIN 未命中）时落到账户自身值。
	CapabilityDomain sql.NullString

	// FamilyID / FamilyTier / FamilySuperPriorityEnabled / FamilyFallbackEnabled /
	// FamilyLockEnabled 是候选行所属族容器投影（父子账户设计 §9.2）：资源账户
	// 经 source_accounts.family_id 或 accounts.family_id 命中族行，独立账户
	// LEFT JOIN 未命中时 FamilyID 为零值。族级排序键取父表三列，独立账户在
	// Go 侧按「单账户族」回退到自身 fallback/super/priority；族级锁死供派发
	// 切换边界使用（§16.3）。
	FamilyID                   sql.NullString
	FamilyTier                 sql.NullInt64
	FamilySuperPriorityEnabled sql.NullInt64
	FamilyFallbackEnabled      sql.NullInt64
	FamilyLockEnabled          sql.NullInt64

	// ConnectionBaseURL / ConnectionPresetCode 是单连接事实源投影（B4 第一批，
	// 设计 §2.1「Base URL 属于连接行」）：候选窗口按资源账户（授权实例经
	// source_accounts，直连账户落自身）解析唯一连接事实——
	// health_check_connection_id 指向的 enabled 连接优先，否则 enabled 连接按
	// id 升序首个（与 jobs accounthealth resolved_health_connections 同口径）。
	// 同账户多连接多候选展开留后续批：本批同账户仍单候选（secret 装配按该
	// 单连接事实取 BaseURL 与端点模式集，缺失行 fail closed）。
	ResourceAccountID            sql.NullString
	ConnectionBaseURL            sql.NullString
	ConnectionPresetCode         sql.NullString
	ResourceProtocolCode         sql.NullString
	ResourceProtocolVersion      sql.NullString
	ResourceStatus               sql.NullString
	ResourceSchedulable          sql.NullInt64
	ResourceAccountExpiresAt     sql.NullString
	ResourceCooldownUntil        sql.NullString
	ResourceLastErrorCode        sql.NullString
	ResourceCredentialsEncrypted sql.NullString
	ResourceProxyProfileID       sql.NullString
	ResourceProxyPoolID          sql.NullString
	ResourceConcurrencyLimit     sql.NullInt64
	ResourceRPMLimit             sql.NullInt64

	QualityScore        *float64
	QualityState        *string
	QualityFirstTokenMs *float64

	modelResourceID sql.NullString // model-candidate window only
	ModelRank       int            // -1 when the row did not come from a ranked window
}

// chainCandidateColumns 是候选窗口共享投影。供应商解耦目标 schema 收敛：
// accounts.provider_protocol_profile_id / accounts.client_compatibility（含
// source_accounts 同名两列）已随设计 §9.11 拆除，不再投影。
// health_check_model 不再直读 accounts.health_check_model 旧列（revision 37
// 删除该列）：经 health_check_supported_model_id 复合引用（实例账户取
// source_accounts 同名引用，直连账户落自身）取支持项 upstream_model，读法与
// internal/accounts 读面（clone/export/batch 的 health_check_model_name）同构。
// ConnectionBaseURL / ConnectionPresetCode 是单连接事实源标量子查询（B4 第一
// 批，设计 §2.1「Base URL 属于连接行」）：按资源账户（授权实例经
// source_accounts，直连账户 COALESCE 落自身）取其 enabled 连接——
// health_check_connection_id 指向的连接优先，否则按 id 升序首个（与 jobs
// accounthealth resolved_health_connections 同口径）；同账户多连接多候选展开
// 留后续批，本批同账户仍单候选。端点模式集合经 hydration 批装载
// （loadConnectionEndpointModesByAccountIds，同一选择口径）带出，不在本投影
// 内做方言相关的聚合拼接。
// revision 38（设计 §9.11）：accounts.protocol_code / protocol_version 列已
// 退役，候选投影改由 accountidentity 派生片段投影（授权实例经来源账户连接；
// 直连账户经自身连接）；账户类型维度已随 revision 39 整体退场。
var chainCandidateColumns = `group_accounts.account_id,
			group_accounts.system_account_id AS binding_system_account_id,
			group_accounts.group_id, group_accounts.account_authorization_id,
			group_accounts.local_priority, group_accounts.local_super_priority_enabled, group_accounts.local_fallback_enabled,
			accounts.id, accounts.system_account_id, accounts.connection_driver_code,
			` + accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_code,
			` + accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_version,
			accounts.name, accounts.status,
			accounts.schedulable, accounts.concurrency_limit, accounts.rpm_limit, accounts.priority, accounts.super_priority_enabled,
			accounts.fallback_enabled,
			accounts.config_revision, accounts.dispatch_revision, accounts.credentials_encrypted,
			accounts.proxy_profile_id, accounts.proxy_pool_id, accounts.cooldown_until, accounts.last_error_message,
			accounts.stream_failure_count, accounts.stream_failure_window_started_at,
			accounts.account_expires_at,
			COALESCE((SELECT check_model.upstream_model FROM {supportedModels} check_model
				WHERE check_model.account_id = COALESCE(source_accounts.id, accounts.id)
					AND check_model.id = COALESCE(source_accounts.health_check_supported_model_id, accounts.health_check_supported_model_id)), '') AS health_check_model,
			accounts.health_check_endpoint_mode,
			(CASE WHEN accounts.authorization_instance_authorization_id IS NULL THEN accounts.background_probe_enabled ELSE COALESCE(CASE WHEN source_accounts.deleted_at IS NULL THEN source_accounts.background_probe_enabled END, 1) END = 0) AS background_probe_disabled,
			accounts.authorization_instance_source_account_id, accounts.authorization_instance_authorization_id,
			accounts.authorization_instance_owner_system_account_id,
			source_accounts.id AS resource_account_id,
			(SELECT {connectionsTable}.base_url FROM {connectionsTable}
				WHERE {connectionsTable}.enabled = 1
					AND {connectionsTable}.account_id = COALESCE(source_accounts.id, accounts.id)
				ORDER BY ({connectionsTable}.id = COALESCE(source_accounts.health_check_connection_id, accounts.health_check_connection_id)) DESC, {connectionsTable}.id ASC
				LIMIT 1) AS connection_base_url,
			(SELECT {connectionsTable}.connection_preset_code FROM {connectionsTable}
				WHERE {connectionsTable}.enabled = 1
					AND {connectionsTable}.account_id = COALESCE(source_accounts.id, accounts.id)
				ORDER BY ({connectionsTable}.id = COALESCE(source_accounts.health_check_connection_id, accounts.health_check_connection_id)) DESC, {connectionsTable}.id ASC
				LIMIT 1) AS connection_preset_code,
			source_accounts.connection_driver_code AS resource_connection_driver_code,
			-- revision 38（T246 夹具清扫验证发现）：派生投影自带无行兜底
			-- 'openai'/'v1'，直连账户（无授权实例）的 source_accounts 行为 NULL
			-- 时会把 resource_protocol_code/version 误兜成 openai 族，覆盖 Go 侧
			-- resourceProtocolCode() 的自身派生回退（gemini 账户出站被当 openai
			-- 拼接 /v1beta/v1beta 双拼）。source 行缺席时保持 NULL，让 Go 侧
			-- 回退自身账户派生——与 resource_driver_code 等普通列同形状。
			CASE WHEN source_accounts.id IS NULL THEN NULL ELSE ` + accountidentity.ProtocolCodeSQL("source_accounts.id") + ` END AS resource_protocol_code,
			CASE WHEN source_accounts.id IS NULL THEN NULL ELSE ` + accountidentity.ProtocolVersionSQL("source_accounts.id") + ` END AS resource_protocol_version,
			source_accounts.status AS resource_status,
			source_accounts.schedulable AS resource_schedulable,
			source_accounts.account_expires_at AS resource_account_expires_at,
			source_accounts.cooldown_until AS resource_cooldown_until,
			source_accounts.last_error_code AS resource_last_error_code,
			source_accounts.credentials_encrypted AS resource_credentials_encrypted,
			source_accounts.proxy_profile_id AS resource_proxy_profile_id,
			source_accounts.proxy_pool_id AS resource_proxy_pool_id,
			source_accounts.concurrency_limit AS resource_concurrency_limit,
			source_accounts.rpm_limit AS resource_rpm_limit,
			COALESCE(source_accounts.capability_domain, accounts.capability_domain) AS capability_domain,
			-- 族容器投影（父子账户设计 §9.2）：资源账户归属的族，直连子账户落
			-- accounts.family_id，授权实例经 source_accounts；独立账户族行未命中，
			-- FamilyID 保持 NULL，Go 侧按单账户族回退。
			family.id AS family_id,
			family.family_tier AS family_tier,
			-- account_families 三列是 boolean，候选行与扫描目标是整型；
			-- 在投影处归一，避免 boolean 直接扫进 sql.NullInt64 或在
			-- COALESCE(boolean, 0) 上触发 PG 42883。
			CASE WHEN family.super_priority_enabled THEN 1 ELSE 0 END AS family_super_priority_enabled,
			CASE WHEN family.fallback_enabled THEN 1 ELSE 0 END AS family_fallback_enabled,
			CASE WHEN family.lock_enabled THEN 1 ELSE 0 END AS family_lock_enabled`

// chainCandidateModelTail extends the model-candidate window projection.
const chainCandidateModelTail = `,
			group_accounts.created_at AS binding_created_at,
			COALESCE(source_accounts.id, accounts.id) AS model_resource_account_id`

// chainCandidateWhere mirrors the shared candidate window predicates (the
// availability belt both windows repeat verbatim). {mediaStatusArm} 与
// {mediaCooldownArm} 是冷却到期媒体准入臂占位（chainMediaArmReplacement：
// 非媒体请求恒展开空串，SQL 与实参序列和既有形态逐字节一致）。
// 组内候选不再按 provider 收窄（供应商与上游协议面重构设计 §8；组内模型过滤
// 由后续 FilterAccountsByRequestedModel 承担）。
const chainCandidateWhere = `WHERE group_accounts.group_id = ?
			AND group_accounts.system_account_id = ?
			AND group_accounts.enabled = 1
			AND accounts.deleted_at IS NULL
			AND (accounts.status IN ({statusSet}){mediaStatusArm})
			AND accounts.schedulable = 1
			-- 时间计划闸门（时间计划闸门与账户状态解耦设计 §5.1）：NULL = 无计划
			-- （恒开），1 = 时段内，0 = 时段外（不参与调度，status 保持 active）。
			AND (accounts.availability_schedule_gate IS NULL OR accounts.availability_schedule_gate = 1)
			AND ((? = 1 OR accounts.cooldown_until IS NULL OR accounts.cooldown_until <= ?){mediaCooldownArm})
			AND (
				accounts.authorization_instance_authorization_id IS NULL
				OR (
					accounts.authorization_instance_authorization_id IS NOT NULL
					AND source_accounts.deleted_at IS NULL
					AND source_accounts.status IN ({statusSet})
					AND source_accounts.schedulable = 1
					-- 授权实例不复制来源计划，按来源账户的闸门判定（设计 §2.2/§5.1）。
					AND (source_accounts.availability_schedule_gate IS NULL OR source_accounts.availability_schedule_gate = 1)
					AND (? = 1 OR source_accounts.cooldown_until IS NULL OR source_accounts.cooldown_until <= ?)
					AND (source_accounts.account_expires_at IS NULL OR source_accounts.account_expires_at > ?)
					AND (source_accounts.last_error_code IS NULL OR source_accounts.last_error_code <> 'account_expired')
				)
			)
			AND (accounts.account_expires_at IS NULL OR accounts.account_expires_at > ?)`

// chainMediaAdmissionStatusArm 冷却到期视频异步任务准入臂的 status 扩展：
// 仅 video_create 账户在三个可调度 status 上可被视频创建请求选中。
// 2026-11-26 起 pending_test 不再有请求准入（账户只能经连通性健康/人工测试
// CAS 或管理员恢复转 active）。
const chainMediaAdmissionStatusArm = ` OR (accounts.health_check_endpoint_mode = 'video_create'
				AND accounts.status IN ('active', 'rate_limited', 'temporary_unavailable')
				AND (accounts.availability_schedule_gate IS NULL OR accounts.availability_schedule_gate = 1))`

// chainMediaAdmissionCooldownArm 准入臂的冷却门：媒体账户要求冷却已过期或为
// 空（NULL 视为过期）。占位展开自带 `<= ?` 一个占位符，实参由调用方按
// mediaAdmission 追加一个 now。
const chainMediaAdmissionCooldownArm = ` OR (accounts.health_check_endpoint_mode = 'video_create'
				AND accounts.status IN ('active', 'rate_limited', 'temporary_unavailable')
				AND (accounts.availability_schedule_gate IS NULL OR accounts.availability_schedule_gate = 1)
				AND (accounts.cooldown_until IS NULL OR accounts.cooldown_until <= ?))`

// chainMediaAdmissionArmed 仅为视频异步任务创建请求武装恢复准入；TTS 与
// 长音频转写均不经 video 任务轮询与 CAS，不开放此恢复态准入。
func chainMediaAdmissionArmed(requestedEndpointFamily string) bool {
	return strings.TrimSpace(requestedEndpointFamily) == gatewayopenai.FamilyVideoGeneration
}

// chainMediaArmReplacement 展开准入臂占位：armed=false 时两个占位都是空串
// （默认形态），armed=true 时携带对应 OR 臂。
func chainMediaArmReplacement(armed bool) []string {
	if !armed {
		return []string{"{mediaStatusArm}", "", "{mediaCooldownArm}", ""}
	}
	return []string{"{mediaStatusArm}", chainMediaAdmissionStatusArm, "{mediaCooldownArm}", chainMediaAdmissionCooldownArm}
}

// chainCandidateFrom unlocks the index-free variant of the Node candidate
// window (the INDEXED BY hint is SQLite-specific tuning and omitted here).
// family 是族容器 LEFT JOIN（父子账户设计 §9.2）：资源账户 = 授权实例取
// source_accounts.family_id，直连子账户落 accounts.family_id；独立账户无行。
const chainCandidateFrom = `FROM %s group_accounts
			INNER JOIN %s accounts ON accounts.id = group_accounts.account_id
			LEFT JOIN %s source_accounts ON source_accounts.id = accounts.authorization_instance_source_account_id
			LEFT JOIN %s family ON family.id = COALESCE(source_accounts.family_id, accounts.family_id)`

// chainFamilyOrderBy 是候选窗口的族级复合排序键（父子账户设计 §9.2）：
// 族级 fallback → 族级 super → 族档位，随后族内子账户 fallback → super →
// priority。独立账户视作「档位 = 自身 priority、族内序号 = 0」的单账户族，
// 前三个键回退到自身 fallback/super/priority，后三个键恒 0（与 Go 侧
// orderChainCandidateRowsForDispatch 的比较顺序逐项一致）。
const chainFamilyOrderBy = `(CASE WHEN family.id IS NULL
				THEN (CASE WHEN COALESCE(group_accounts.local_fallback_enabled, 0) = 1 OR COALESCE(accounts.fallback_enabled, 0) = 1 THEN 1 ELSE 0 END)
				ELSE (CASE WHEN family.fallback_enabled THEN 1 ELSE 0 END) END) ASC,
			(CASE WHEN family.id IS NULL
				THEN (CASE WHEN COALESCE(group_accounts.local_super_priority_enabled, 0) = 1 OR COALESCE(accounts.super_priority_enabled, 0) = 1 THEN 1 ELSE 0 END)
				ELSE (CASE WHEN family.super_priority_enabled THEN 1 ELSE 0 END) END) DESC,
			(CASE WHEN family.id IS NULL
				THEN COALESCE(group_accounts.local_priority, accounts.priority, 0)
				ELSE COALESCE(family.family_tier, 0) END) ASC,
			(CASE WHEN family.id IS NULL THEN 0
				WHEN COALESCE(group_accounts.local_fallback_enabled, 0) = 1 OR COALESCE(accounts.fallback_enabled, 0) = 1 THEN 1 ELSE 0 END) ASC,
			(CASE WHEN family.id IS NULL THEN 0
				WHEN COALESCE(group_accounts.local_super_priority_enabled, 0) = 1 OR COALESCE(accounts.super_priority_enabled, 0) = 1 THEN 1 ELSE 0 END) DESC,
			(CASE WHEN family.id IS NULL THEN 0
				ELSE COALESCE(group_accounts.local_priority, accounts.priority, 0) END) ASC`

// chainFamilyOrderByRanked 是模型候选窗口外层 ranked_rows 的同一复合键：
// ranked_rows 只暴露投影别名（family_id / family_* / local_* / accounts 列），
// 不再持有 group_accounts / family 别名，故按别名重写，语义与
// chainFamilyOrderBy 逐项一致。
const chainFamilyOrderByRanked = `(CASE WHEN family_id IS NULL
				THEN (CASE WHEN COALESCE(local_fallback_enabled, 0) = 1 OR COALESCE(fallback_enabled, 0) = 1 THEN 1 ELSE 0 END)
				ELSE COALESCE(family_fallback_enabled, 0) END) ASC,
			(CASE WHEN family_id IS NULL
				THEN (CASE WHEN COALESCE(local_super_priority_enabled, 0) = 1 OR COALESCE(super_priority_enabled, 0) = 1 THEN 1 ELSE 0 END)
				ELSE COALESCE(family_super_priority_enabled, 0) END) DESC,
			(CASE WHEN family_id IS NULL
				THEN COALESCE(local_priority, priority, 0)
				ELSE COALESCE(family_tier, 0) END) ASC,
			(CASE WHEN family_id IS NULL THEN 0
				WHEN COALESCE(local_fallback_enabled, 0) = 1 OR COALESCE(fallback_enabled, 0) = 1 THEN 1 ELSE 0 END) ASC,
			(CASE WHEN family_id IS NULL THEN 0
				WHEN COALESCE(local_super_priority_enabled, 0) = 1 OR COALESCE(super_priority_enabled, 0) = 1 THEN 1 ELSE 0 END) DESC,
			(CASE WHEN family_id IS NULL THEN 0
				ELSE COALESCE(local_priority, priority, 0) END) ASC`

// chainEligibleRow mirrors EligibleOpenAIGroupAccountSelection.
type chainEligibleRow struct {
	row    *chainCandidateRow
	access *chainAccountAccess
}

// ListOpenAIAccountsForGroupResult mirrors listOpenAIAccountsForGroupResult.
// ChatPinnedAccountID 非空时分流到 chat-pinned 专用直取路径
// （listChatPinnedOpenAIAccountResult，AI 问答设计 §5.2 2026-10-10 修订）；
// 零值空串走常规候选窗口，/v1 语义不变。
func (s *chainAccountsSelector) ListOpenAIAccountsForGroupResult(ctx context.Context, groupID, systemAccountID string, opts gatewayruntimecache.OpenAIAccountsForGroupOptions) (gatewayruntimecache.OpenAIAccountsForGroupResult, error) {
	if pinnedID := strings.TrimSpace(opts.ChatPinnedAccountID); pinnedID != "" {
		return s.listChatPinnedOpenAIAccountResult(ctx, groupID, systemAccountID, pinnedID, opts.PreResolvedGroupAccess)
	}
	now := chainNowISO(s.now)
	qualityFreshAfter := chainQualityFreshAfterISO(s.now)
	groupAccess := opts.PreResolvedGroupAccess
	if groupAccess == nil {
		meta, err := s.resolveGroupAccess(ctx, groupID, systemAccountID)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		if meta == nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{Accounts: []gatewayruntimecache.OpenAIAccountSecret{}}, nil
		}
		groupAccess = meta
	}

	// Model candidate window (requested model only) + base window merged in
	// Node order (mergeOpenAIGroupAccountRowsForDispatch).
	requestedModel := strings.TrimSpace(opts.RequestedModel)
	// 冷却到期恢复准入只在 video_generation 的选择查询上生效；其余请求
	// （含同步 TTS、chat/images 与空族）的候选行为不变。
	mediaAdmission := chainMediaAdmissionArmed(opts.RequestedEndpointFamily)
	var modelRows []chainCandidateRow
	var modelRanks map[string]int
	if requestedModel != "" {
		rows, ranks, err := s.listModelCandidateRows(ctx, groupID, groupAccess, now, opts.RequestedModel, opts.RequestedEndpointFamily, opts.IncludeUnavailable, mediaAdmission)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		modelRows, modelRanks = rows, ranks
	}
	baseRows, err := s.listCandidateRows(ctx, groupID, groupAccess, now, opts.IncludeUnavailable, mediaAdmission)
	if err != nil {
		return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
	}
	groupAccountRows := baseRows
	if modelRows != nil {
		groupAccountRows = mergeChainCandidateRows(modelRows, baseRows)
	}

	availabilityGate := func(row *chainCandidateRow) (bool, error) {
		return chainAccountAvailableForSelection(row, now, opts.IncludeUnavailable, mediaAdmission)
	}
	return s.assembleOpenAIAccountsForGroupResult(ctx, groupAccess, groupAccountRows, modelRanks, systemAccountID, qualityFreshAfter, availabilityGate)
}

// listChatPinnedOpenAIAccountResult 是 chat-pinned 直取路径（ChatPinnedAccountID
// 非空，AI 问答设计 §5.2 2026-10-10 修订）：分组 access 解析（分组禁用/不存在
// → 空结果，保持既有「禁用分组空候选」语义）→ 专用直取窗口（含禁用/冷却/过期/
// 禁调度账户）→ 跳过可用性闸的共享装配主体。仅收敛到目标账户单元素。
func (s *chainAccountsSelector) listChatPinnedOpenAIAccountResult(ctx context.Context, groupID, systemAccountID, accountID string, preResolved *gatewayruntimecache.GroupUsageAccessMetadata) (gatewayruntimecache.OpenAIAccountsForGroupResult, error) {
	groupAccess := preResolved
	if groupAccess == nil {
		meta, err := s.resolveGroupAccess(ctx, groupID, systemAccountID)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		if meta == nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{Accounts: []gatewayruntimecache.OpenAIAccountSecret{}}, nil
		}
		groupAccess = meta
	}
	qualityFreshAfter := chainQualityFreshAfterISO(s.now)
	rows, err := s.listChatPinnedCandidateRows(ctx, groupID, groupAccess.GroupOwnerSystemAccountID, accountID)
	if err != nil {
		return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
	}
	return s.assembleOpenAIAccountsForGroupResult(ctx, groupAccess, rows, nil, systemAccountID, qualityFreshAfter, nil)
}

// assembleOpenAIAccountsForGroupResult 是常规候选窗口与 chat-pinned 直取共享
// 的装配主体：authorizations 预取 → 资格闸（access 解析 + 授权调度 + 授权绑定
// 闸；availabilityGate 为 nil 时跳过可用性闸——pinned 直取行来自专用窗口，含
// 非可用状态账户）→ 质量行 → 派发排序 → hydration 批次。
func (s *chainAccountsSelector) assembleOpenAIAccountsForGroupResult(ctx context.Context, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata, groupAccountRows []chainCandidateRow, modelRanks map[string]int, systemAccountID, qualityFreshAfter string, availabilityGate func(row *chainCandidateRow) (bool, error)) (gatewayruntimecache.OpenAIAccountsForGroupResult, error) {
	// Account authorizations for owner-scope accounts
	// (loadAccountAuthorizationsForSelection: nil map for authorized groups —
	// the per-row reads then hit the database like the Node fallback).
	authorizations, err := s.loadAccountAuthorizationsForSelection(ctx, groupAccountRows, groupAccess, systemAccountID)
	if err != nil {
		return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
	}

	// Eligibility: schedulable access + availability gates + binding match.
	eligible := make([]chainEligibleRow, 0, len(groupAccountRows))
	for index := range groupAccountRows {
		row := &groupAccountRows[index]
		access, err := s.resolveChainAccountAccess(ctx, row, systemAccountID, groupAccess, row.AccountAuthorizationID.String, authorizations)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		if access == nil {
			continue
		}
		if !canScheduleChainAuthorizedAccount(row, authorizations, access) {
			continue
		}
		if access.accountAccessType == chainAccountAccessAuthorized && !row.ResourceAccountID.Valid {
			continue
		}
		if availabilityGate != nil {
			available, err := availabilityGate(row)
			if err != nil {
				return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
			}
			if !available {
				continue
			}
		}
		if access.accountAccessType == chainAccountAccessAuthorized {
			// isOpenAIAccountAvailableForSelection binding gate.
			if !row.GroupID.Valid || row.GroupID.String == "" ||
				!row.AccountAuthorizationID.Valid || row.AccountAuthorizationID.String == "" ||
				row.AccountAuthorizationID.String != *access.accountAuthorizationID {
				continue
			}
		}
		eligible = append(eligible, chainEligibleRow{row: row, access: access})
	}

	// Fresh quality rows (stats account_quality_scores, 24h window).
	accountIDs := make([]string, 0, len(eligible))
	for _, item := range eligible {
		accountIDs = append(accountIDs, item.row.AccountID)
	}
	qualityByAccountID, err := s.loadFreshQualityRows(ctx, accountIDs, qualityFreshAfter)
	if err != nil {
		return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
	}
	for index := range eligible {
		row := eligible[index].row
		if quality, ok := qualityByAccountID[row.ID]; ok {
			row.QualityScore = quality.score
			row.QualityState = quality.state
			row.QualityFirstTokenMs = quality.firstTokenMs
		}
	}

	ordered := orderChainCandidateRowsForDispatch(eligible, modelRanks)

	// Hydration batches of gatewayDispatchAccountCandidateLimit.
	accountsOut := make([]gatewayruntimecache.OpenAIAccountSecret, 0, len(ordered))
	hydrationBatchCount := 0
	hydrationDroppedCount := 0
	for offset := 0; offset < len(ordered) && len(accountsOut) < s.candidateFinalLimit; offset += s.candidateFinalLimit {
		end := offset + s.candidateFinalLimit
		if end > len(ordered) {
			end = len(ordered)
		}
		batch := ordered[offset:end]
		hydrationBatchCount++
		resourceIDs := make([]string, 0, len(batch))
		for _, item := range batch {
			resourceIDs = append(resourceIDs, item.row.resourceAccountID())
		}
		supportedModels, err := s.loadSupportedModelsByAccountIds(ctx, resourceIDs)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		modelMappings, err := s.loadModelMappingsByAccountIds(ctx, resourceIDs)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		connectionModes, err := s.loadConnectionEndpointModesByAccountIds(ctx, resourceIDs)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		protocolConnections, err := s.loadProtocolConnectionsByAccountIds(ctx, resourceIDs)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		proxyProfileIDs := make([]string, 0, len(batch))
		poolAccountIDs := make([]string, 0, len(batch))
		for _, item := range batch {
			profileID, poolID := item.row.effectiveProxyBinding()
			if profileID != "" {
				proxyProfileIDs = append(proxyProfileIDs, profileID)
			}
			if poolID != "" {
				poolAccountIDs = append(poolAccountIDs, item.row.ID)
			}
		}
		proxyProfiles, err := s.resolveProxyURLsForProfiles(ctx, proxyProfileIDs)
		if err != nil {
			return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
		}
		// 池绑定候选的只读解析（代理池设计 §10.1）：这里只解析当前租约与 URL，
		// 不写租约；请求时健康门与重分配由 dispatch 准备阶段完成。
		var proxyTargets map[string]proxyresolve.Target
		if s.proxyTargets != nil && len(poolAccountIDs) > 0 {
			proxyTargets, err = s.proxyTargets.ResolveBatch(ctx, poolAccountIDs)
			if err != nil {
				return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
			}
		}
		for _, item := range batch {
			account, err := s.openAIAccountSecretFromRow(ctx, item.row, groupAccess, item.access, chainSecretOptions{
				proxyProfiles:       proxyProfiles,
				proxyTargets:        proxyTargets,
				supportedModels:     supportedModels,
				modelMappings:       modelMappings,
				connectionModes:     connectionModes,
				protocolConnections: protocolConnections,
			})
			if err != nil {
				return gatewayruntimecache.OpenAIAccountsForGroupResult{}, err
			}
			if account != nil {
				accountsOut = append(accountsOut, *account)
				if len(accountsOut) >= s.candidateFinalLimit {
					break
				}
			} else {
				hydrationDroppedCount++
			}
		}
	}

	return gatewayruntimecache.OpenAIAccountsForGroupResult{
		Accounts: accountsOut,
		Diagnostics: &gatewayruntimecache.OpenAIAccountsForGroupDiagnostics{
			ScanLimit:             s.candidateScanLimit,
			FinalLimit:            s.candidateFinalLimit,
			CandidateRowCount:     len(groupAccountRows),
			ScannedRowCount:       len(groupAccountRows),
			EligibleRowCount:      len(eligible),
			HydrationBatchCount:   hydrationBatchCount,
			HydratedAccountCount:  len(accountsOut),
			HydrationDroppedCount: hydrationDroppedCount,
			FinalAccountCount:     len(accountsOut),
			ScanLimitReached:      len(groupAccountRows) >= s.candidateScanLimit,
		},
	}, nil
}

// expandConnectionsTable 展开 chainCandidateColumns 内的 {connectionsTable}
// （方言限定的 account_connections 表名）与 {supportedModels}（方言限定的
// account_supported_models 表名——health_check_model 投影子查询经
// health_check_supported_model_id 复合引用取支持项 upstream_model）。
// NewReplacer 单趟扫描不会重入替换文本，必须在模板替换后二段执行。
func (s *chainAccountsSelector) expandConnectionsTable(query string) string {
	return strings.NewReplacer(
		"{connectionsTable}", s.table("account_connections"),
		"{supportedModels}", s.table("account_supported_models"),
	).Replace(query)
}

// listChatPinnedCandidateRows 是 chat-pinned 直取专用窗口（AI 问答设计 §5.2
// 2026-10-10 修订）：按账户 ID 直取其在启用分组中的候选行。与共享候选窗
// chainCandidateWhere 的差异只有可用性条件——不限定 status/schedulable/
// cooldown/account_expires_at（含禁用、错误、限流、冷却、过期与禁调度账户，
// 绕过可用性窗口）；保留存在性与凭据结构条件（deleted_at IS NULL、类型集合、
// 分组启用、授权实例戳行排除——chat 绑定口径本就排除实例戳行，LEFT JOIN 仅为
// 维持 chainCandidateColumns 列形状）。provider 匹配谓词已随供应商解耦拆除
// （供应商与上游协议面重构设计 §8；组内候选不再按 provider 收窄）。
// chainCandidateWhere 常量本身不被修改，/v1 常规窗口语义不变。
func (s *chainAccountsSelector) listChatPinnedCandidateRows(ctx context.Context, groupID, groupOwnerSystemAccountID, accountID string) ([]chainCandidateRow, error) {
	query := s.expandConnectionsTable(strings.NewReplacer(
		"{columns}", chainCandidateColumns,
		"{from}", fmt.Sprintf(chainCandidateFrom, s.table("group_accounts"), s.table("accounts"), s.table("accounts"), s.table("account_families")),
	).Replace(`SELECT {columns},
			NULL AS quality_score, NULL AS quality_state, NULL AS quality_ewma_first_token_ms
			{from}
			WHERE group_accounts.group_id = ?
				AND group_accounts.system_account_id = ?
				AND group_accounts.enabled = 1
				AND accounts.deleted_at IS NULL
				AND accounts.id = ?
				AND accounts.authorization_instance_authorization_id IS NULL
			ORDER BY group_accounts.created_at ASC, group_accounts.account_id ASC
			LIMIT 1`))
	rows, err := s.db.QueryContext(ctx, s.bind(query), groupID, groupOwnerSystemAccountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []chainCandidateRow{}
	for rows.Next() {
		var row chainCandidateRow
		dest := candidateScanDest(&row)
		dest = append(dest, &nullStringSink{}, &nullStringSink{}, &nullStringSink{})
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row.normalizeIdentityFromDriver()
		row.ModelRank = -1
		out = append(out, row)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// SQL windows
// ---------------------------------------------------------------------------

// candidateScanDest builds the scan destination for the base window column
// order (chainCandidateColumns)。连接身份投影位与 SELECT 列序逐位对应
// （accounts driver 列在 system_account_id 后、resource driver 别名在
// resource_account_id 后）；provider_code / provider_protocol_profile_id /
// client_compatibility 投影已拆除（B4 W2 收口后 chainCandidateRow 不再保留
// ProviderCode/ResourceProviderCode 过渡字段；ProviderProtocolProfileID 等
// 其余过渡字段恒零值不赋值）；
// 列序尾部为单连接事实源两投影（connection_base_url / connection_preset_code）
// 与能力域投影（capability_domain，五域退役修订的域闸门输入）。
func candidateScanDest(row *chainCandidateRow) []any {
	return []any{
		&row.AccountID, &row.BindingSystemAccountID, &row.GroupID, &row.AccountAuthorizationID,
		&row.LocalPriority, &row.LocalSuperPriority, &row.LocalFallback,
		&row.ID, &row.SystemAccountID, &row.ConnectionDriverCode,
		&row.ProtocolCode, &row.ProtocolVersion, &row.Name, &row.Status,
		&row.Schedulable, &row.ConcurrencyLimit, &row.RPMLimit, &row.Priority, &row.SuperPriorityEnabled,
		&row.FallbackEnabled,
		&row.ConfigRevision, &row.DispatchRevision, &row.CredentialsEncrypted,
		&row.ProxyProfileID, &row.ProxyPoolID, &row.CooldownUntil, &row.LastErrorMessage,
		&row.StreamFailureCount, &row.StreamFailureWindowStartedAt,
		&row.AccountExpiresAt, &row.HealthCheckModel, &row.HealthCheckEndpointMode, &row.BackgroundProbeDisabled,
		&row.AuthorizationInstanceSourceAccountID, &row.AuthorizationInstanceAuthorizationID,
		&row.AuthorizationInstanceOwnerSystemAccountI,
		&row.ResourceAccountID,
		&row.ConnectionBaseURL,
		&row.ConnectionPresetCode,
		&row.ResourceConnectionDriverCode,
		&row.ResourceProtocolCode,
		&row.ResourceProtocolVersion,
		&row.ResourceStatus,
		&row.ResourceSchedulable,
		&row.ResourceAccountExpiresAt,
		&row.ResourceCooldownUntil,
		&row.ResourceLastErrorCode,
		&row.ResourceCredentialsEncrypted,
		&row.ResourceProxyProfileID,
		&row.ResourceProxyPoolID,
		&row.ResourceConcurrencyLimit,
		&row.ResourceRPMLimit,
		&row.CapabilityDomain,
		&row.FamilyID,
		&row.FamilyTier,
		&row.FamilySuperPriorityEnabled,
		&row.FamilyFallbackEnabled,
		&row.FamilyLockEnabled,
	}
}

// listCandidateRows ports listGatewayDispatchCandidateRows. mediaAdmission
// 仅由 video_generation 请求武装视频恢复准入臂。
func (s *chainAccountsSelector) listCandidateRows(ctx context.Context, groupID string, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata, now string, includeUnavailable bool, mediaAdmission bool) ([]chainCandidateRow, error) {
	statusSet := "'active'"
	if includeUnavailable {
		statusSet = "'active', 'rate_limited', 'temporary_unavailable'"
	}
	includeFlag := 0
	if includeUnavailable {
		includeFlag = 1
	}
	replacements := append([]string{"{statusSet}", statusSet}, chainMediaArmReplacement(mediaAdmission)...)
	where := strings.NewReplacer(replacements...).Replace(chainCandidateWhere)
	query := s.expandConnectionsTable(strings.NewReplacer(
		"{columns}", chainCandidateColumns,
		"{from}", fmt.Sprintf(chainCandidateFrom, s.table("group_accounts"), s.table("accounts"), s.table("accounts"), s.table("account_families")),
		"{where}", where,
		"{familyOrder}", chainFamilyOrderBy,
	).Replace(`SELECT {columns},
			NULL AS quality_score, NULL AS quality_state, NULL AS quality_ewma_first_token_ms
			{from} {where}
			ORDER BY
				{familyOrder},
				group_accounts.created_at ASC,
				group_accounts.account_id ASC
			LIMIT ?`))
	args := []any{groupID, groupAccess.GroupOwnerSystemAccountID, includeFlag, now}
	if mediaAdmission {
		// 准入臂占位自带一个 `<= ?`：追加到默认冷却对之后（SQL 文本顺序一致）。
		args = append(args, now)
	}
	args = append(args, includeFlag, now, now, now, s.candidateScanLimit)
	rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []chainCandidateRow{}
	for rows.Next() {
		var row chainCandidateRow
		dest := candidateScanDest(&row)
		dest = append(dest, &nullStringSink{}, &nullStringSink{}, &nullStringSink{})
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row.normalizeIdentityFromDriver()
		row.ModelRank = -1
		out = append(out, row)
	}
	return out, rows.Err()
}

// listModelCandidateRows ports listGatewayDispatchModelCandidateRows: the
// CTE model-rank window（自定义模型与模型映射设计 §6.4 的候选窗口投影）：
// rank 0 = exact 支持项字面相等 / prefix 支持项前缀命中（后缀非空）/ 启用
// 映射源（exact 字面或 prefix 前缀命中，源族 = 请求族、family pair 属十对、
// 目标支持项经复合外键存在且非恒等），2 = 无任何支持项放行档，其余丢弃。
// mediaAdmission 仅由 video_generation 请求武装视频恢复准入臂。
//
// 旧目录（models JOIN / public_model 谓词 / target_model_id）已删除：声明
// 唯一读 account_supported_models.upstream_model + match_mode 与
// account_entry_mappings.source_match_mode + target_supported_model_id。
// prefix 谓词一律带语法守卫（RIGHT(...,1)='*' 且 LENGTH>1）并用
// SUBSTR/LENGTH 字面比较（不经 LIKE，`%`/`_` 无通配语义）；最长前缀不必在
// SQL 里计算，前缀命中即入窗口，排序归 Go 层与既有 priority 语义。计划 P3
// 等价组退役：volcengine TTS 占位名↔现役名展开已删除，exact 分支为字面
// `= ?`，与 gatewayrouting/gatewaydispatch 两层 Go 过滤器同口径。
func (s *chainAccountsSelector) listModelCandidateRows(ctx context.Context, groupID string, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata, now, requestedModel, requestedEndpointFamily string, includeUnavailable bool, mediaAdmission bool) ([]chainCandidateRow, map[string]int, error) {
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return []chainCandidateRow{}, map[string]int{}, nil
	}
	statusSet := "'active'"
	if includeUnavailable {
		statusSet = "'active', 'rate_limited', 'temporary_unavailable'"
	}
	includeFlag := 0
	if includeUnavailable {
		includeFlag = 1
	}
	replacements := append([]string{"{statusSet}", statusSet}, chainMediaArmReplacement(mediaAdmission)...)
	where := strings.NewReplacer(replacements...).Replace(chainCandidateWhere)
	tables := fmt.Sprintf(chainCandidateFrom, s.table("group_accounts"), s.table("accounts"), s.table("accounts"), s.table("account_families"))
	supportedModelsTable := s.table("account_supported_models")
	mappingsTable := s.table("account_entry_mappings")
	query := s.expandConnectionsTable(strings.NewReplacer(
		"{columns}", chainCandidateColumns,
		"{tail}", chainCandidateModelTail,
		"{tables}", tables,
		"{where}", where,
		"{familyOrderRanked}", chainFamilyOrderByRanked,
		"{supportedModels}", supportedModelsTable,
		"{mappings}", mappingsTable,
	).Replace(`WITH eligible_rows AS (
		SELECT {columns}{tail}
		{tables} {where}
		),
		ranked_rows AS (
			SELECT
				CASE
					WHEN EXISTS (
						SELECT 1 FROM {supportedModels} direct_supported
						WHERE direct_supported.account_id = eligible_rows.model_resource_account_id
							AND (
								(direct_supported.match_mode = 'exact'
									AND direct_supported.upstream_model = ?)
								OR (direct_supported.match_mode = 'prefix'
									AND RIGHT(direct_supported.upstream_model, 1) = '*'
									AND LENGTH(direct_supported.upstream_model) > 1
									AND LENGTH(?) > LENGTH(direct_supported.upstream_model) - 1
									AND SUBSTR(?, 1, LENGTH(direct_supported.upstream_model) - 1) = SUBSTR(direct_supported.upstream_model, 1, LENGTH(direct_supported.upstream_model) - 1))
							)
					) THEN 0
					WHEN EXISTS (
						SELECT 1 FROM {mappings} model_mappings
						INNER JOIN {supportedModels} mapped_models
							ON mapped_models.account_id = model_mappings.account_id
							AND mapped_models.id = model_mappings.target_supported_model_id
						WHERE model_mappings.account_id = eligible_rows.model_resource_account_id
							AND model_mappings.enabled = 1
							AND model_mappings.source_endpoint_family = ?
							AND (
								model_mappings.target_endpoint_family = model_mappings.source_endpoint_family
								OR (model_mappings.source_endpoint_family = 'stream_generate_content'
									AND model_mappings.target_endpoint_family = 'generate_content')
							)
							AND (
								(model_mappings.source_match_mode = 'exact'
									AND model_mappings.source_model = ?
									AND mapped_models.match_mode = 'exact')
								OR (model_mappings.source_match_mode = 'prefix'
									AND RIGHT(model_mappings.source_model, 1) = '*'
									AND LENGTH(model_mappings.source_model) > 1
									AND LENGTH(?) > LENGTH(model_mappings.source_model) - 1
									AND SUBSTR(?, 1, LENGTH(model_mappings.source_model) - 1) = SUBSTR(model_mappings.source_model, 1, LENGTH(model_mappings.source_model) - 1)
									AND (
										mapped_models.match_mode = 'exact'
										OR (mapped_models.match_mode = 'prefix'
											AND RIGHT(mapped_models.upstream_model, 1) = '*'
											AND LENGTH(mapped_models.upstream_model) > 1)
									))
							)
							AND NOT (
								(
									(model_mappings.source_match_mode = 'exact'
										AND mapped_models.match_mode = 'exact'
										AND mapped_models.upstream_model = model_mappings.source_model)
									OR (model_mappings.source_match_mode = 'prefix'
										AND mapped_models.match_mode = 'prefix'
										AND RIGHT(model_mappings.source_model, 1) = '*'
										AND RIGHT(mapped_models.upstream_model, 1) = '*'
										AND LENGTH(model_mappings.source_model) > 1
										AND LENGTH(mapped_models.upstream_model) > 1
										AND SUBSTR(mapped_models.upstream_model, 1, LENGTH(mapped_models.upstream_model) - 1) = SUBSTR(model_mappings.source_model, 1, LENGTH(model_mappings.source_model) - 1))
								)
								AND model_mappings.target_endpoint_family = model_mappings.source_endpoint_family
							)
					) THEN 0
					WHEN NOT EXISTS (
						SELECT 1 FROM {supportedModels} limited_models
						WHERE limited_models.account_id = eligible_rows.model_resource_account_id
					) THEN 2
					ELSE 3
				END AS model_rank,
				eligible_rows.*
			FROM eligible_rows
		)
		SELECT * FROM ranked_rows
		WHERE model_rank < 3
		ORDER BY
			model_rank ASC,
			{familyOrderRanked},
			binding_created_at ASC,
			account_id ASC
		LIMIT ?`))
	args := []any{groupID, groupAccess.GroupOwnerSystemAccountID, includeFlag, now}
	if mediaAdmission {
		// 准入臂占位自带一个 `<= ?`：追加到默认冷却对之后（SQL 文本顺序一致）。
		args = append(args, now)
	}
	args = append(args, includeFlag, now, now, now)
	// direct 档参数：exact 字面 1 个 + prefix 长度/前缀体比较 2 个（同为请求名）。
	args = append(args, model, model, model)
	// 映射档参数：source_endpoint_family + exact 源字面 + prefix 源长度/前缀体
	// 比较（模型名 3 个）。
	args = append(args, requestedEndpointFamily, model, model, model)
	args = append(args, s.candidateScanLimit)
	rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []chainCandidateRow{}
	for rows.Next() {
		var row chainCandidateRow
		var modelRank int
		dest := []any{&modelRank}
		dest = append(dest, candidateScanDest(&row)...)
		dest = append(dest, &row.BindingCreatedAt, &row.modelResourceID)
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		row.normalizeIdentityFromDriver()
		row.ModelRank = modelRank
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	modelRankByAccountID := map[string]int{}
	unique := make([]chainCandidateRow, 0, len(out))
	seen := map[string]bool{}
	for _, row := range out {
		accountID := row.AccountID
		if accountID == "" {
			accountID = row.ID
		}
		if seen[accountID] {
			continue
		}
		seen[accountID] = true
		modelRankByAccountID[row.ID] = row.ModelRank
		modelRankByAccountID[accountID] = row.ModelRank
		unique = append(unique, row)
	}
	// 调度排序观测（T62，2026-10-24 引入，长期保留）：候选窗口 SQL 秩逐账户
	// 落盘，是排序问题三段排查链的第一段（后两段见 chain_wiring_w2c.go
	// chain_hotquality_tier_input 与 gateway_dispatch_decision）——0=直连/协议
	// 等价映射（同族改名或 Gemini stream 归一），2=无支持模型放行档；rank 1
	// 跨协议转换已随 2026-11-07 退役不再产生。
	if len(modelRankByAccountID) > 0 {
		slog.Info("chain_model_rank_window",
			"groupId", groupID,
			"model", model,
			"sourceEndpointFamily", requestedEndpointFamily,
			"ranks", modelRankByAccountID)
	}
	return unique, modelRankByAccountID, nil
}

// mergeChainCandidateRows mirrors mergeOpenAIGroupAccountRowsForDispatch:
// model-window rows keep their order, base-window duplicates are dropped.
func mergeChainCandidateRows(preferred, fallback []chainCandidateRow) []chainCandidateRow {
	seen := map[string]bool{}
	rows := make([]chainCandidateRow, 0, len(preferred)+len(fallback))
	for _, row := range preferred {
		accountID := row.AccountID
		if accountID == "" {
			accountID = row.ID
		}
		if seen[accountID] {
			continue
		}
		seen[accountID] = true
		rows = append(rows, row)
	}
	for _, row := range fallback {
		accountID := row.AccountID
		if accountID == "" {
			accountID = row.ID
		}
		if seen[accountID] {
			continue
		}
		seen[accountID] = true
		rows = append(rows, row)
	}
	return rows
}

// ---------------------------------------------------------------------------
// dispatch ordering (orderGatewayDispatchCandidateRowsForDispatch)
// ---------------------------------------------------------------------------

// orderChainCandidateRowsForDispatch orders the eligible rows: model rank,
// fallback, super, priority, then the quality tie-break inside buckets with
// >=2 members and the zh-CN name/id tail.
func orderChainCandidateRowsForDispatch(rows []chainEligibleRow, modelRanks map[string]int) []chainEligibleRow {
	out := append([]chainEligibleRow{}, rows...)
	collator := chainNameCollator()
	sort.SliceStable(out, func(left, right int) bool {
		l, r := out[left].row, out[right].row
		if lr, rr := chainModelRank(l, modelRanks), chainModelRank(r, modelRanks); lr != rr {
			return lr < rr
		}
		// 族级复合键（父子账户设计 §9.2）：族级 fallback → super → 族档位，
		// 再比族内子账户 fallback → super → priority；独立账户按单账户族回退。
		if lf, rf := chainFamilyFallbackRank(l), chainFamilyFallbackRank(r); lf != rf {
			return lf < rf
		}
		if ls, rs := chainFamilySuperRank(l), chainFamilySuperRank(r); ls != rs {
			return ls > rs
		}
		if lt, rt := chainFamilyTierRank(l), chainFamilyTierRank(r); lt != rt {
			return lt < rt
		}
		if lf, rf := chainChildFallbackRank(l), chainChildFallbackRank(r); lf != rf {
			return lf < rf
		}
		if ls, rs := chainChildSuperRank(l), chainChildSuperRank(r); ls != rs {
			return ls > rs
		}
		if lp, rp := chainChildPriorityRank(l), chainChildPriorityRank(r); lp != rp {
			return lp < rp
		}
		// 到达此处时 model/族级键/族内键全平 ⇒ bucket key 相同且桶内行数 >=2
		// ⇒ compareChainQuality 必然执行；它对相异行以 collator（名字）或 ID
		// 收尾恒非零，返回 0 仅剩“名称与 ID 双重复”的行，此时 ID 比较也恒
		// false（稳定序保持原位）。
		if chainBucketKey(l) == chainBucketKey(r) && chainBucketSize(out, chainBucketKey(l)) >= 2 {
			if delta := compareChainQuality(l, r, collator); delta != 0 {
				return delta < 0
			}
		}
		return l.ID < r.ID
	})
	return out
}

func chainModelRank(row *chainCandidateRow, modelRanks map[string]int) int {
	if modelRanks == nil {
		return 0
	}
	if rank, ok := modelRanks[row.ID]; ok {
		return rank
	}
	if rank, ok := modelRanks[row.AccountID]; ok {
		return rank
	}
	return 3
}

// chainFallbackRank / chainSuperRank 与 dispatchPriority 同型回退：自有账户的
// 调度标记写在 accounts.*（核心功能设计「更多」菜单节），local_* 仅授权实例
// 分组绑定的门控；任一为真即生效（2026-10-24 T62 第二层根因修复）。
func chainFallbackRank(row *chainCandidateRow) int {
	return boolToInt((row.LocalFallback.Valid && row.LocalFallback.Int64 == 1) || row.FallbackEnabled == 1)
}

func chainSuperRank(row *chainCandidateRow) int {
	return boolToInt((row.LocalSuperPriority.Valid && row.LocalSuperPriority.Int64 == 1) || row.SuperPriorityEnabled == 1)
}

func chainPriorityRank(row *chainCandidateRow) int {
	if row.LocalPriority.Valid {
		return int(row.LocalPriority.Int64)
	}
	return row.Priority
}

// chainFamilyFallbackRank / chainFamilySuperRank / chainFamilyTierRank 是族级
// 排序键：族成员取父容器三列；独立账户视作单账户族，分别回退到自身
// fallback/super/priority（父子账户设计 §9.2）。
func chainFamilyFallbackRank(row *chainCandidateRow) int {
	if row.FamilyID.Valid {
		return boolToInt(row.FamilyFallbackEnabled.Valid && row.FamilyFallbackEnabled.Int64 == 1)
	}
	return chainFallbackRank(row)
}

func chainFamilySuperRank(row *chainCandidateRow) int {
	if row.FamilyID.Valid {
		return boolToInt(row.FamilySuperPriorityEnabled.Valid && row.FamilySuperPriorityEnabled.Int64 == 1)
	}
	return chainSuperRank(row)
}

func chainFamilyTierRank(row *chainCandidateRow) int {
	if row.FamilyID.Valid {
		if row.FamilyTier.Valid {
			return int(row.FamilyTier.Int64)
		}
		return 0
	}
	return chainPriorityRank(row)
}

// chainChildFallbackRank / chainChildSuperRank / chainChildPriorityRank 是族内
// 子账户排序键：仅族成员参与（子账户自己的特权与 priority 只在同族兄弟之间
// 生效）；独立账户后三个键恒 0（§9.2 复合键的 false/false/0 尾）。
func chainChildFallbackRank(row *chainCandidateRow) int {
	if !row.FamilyID.Valid {
		return 0
	}
	return chainFallbackRank(row)
}

func chainChildSuperRank(row *chainCandidateRow) int {
	if !row.FamilyID.Valid {
		return 0
	}
	return chainSuperRank(row)
}

func chainChildPriorityRank(row *chainCandidateRow) int {
	if !row.FamilyID.Valid {
		return 0
	}
	return chainPriorityRank(row)
}

func chainBucketKey(row *chainCandidateRow) string {
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d",
		chainFamilyFallbackRank(row), chainFamilySuperRank(row), chainFamilyTierRank(row),
		chainChildFallbackRank(row), chainChildSuperRank(row), chainChildPriorityRank(row))
}

func chainBucketSize(rows []chainEligibleRow, key string) int {
	count := 0
	for _, item := range rows {
		if chainBucketKey(item.row) == key {
			count++
		}
	}
	return count
}

// compareChainQuality mirrors compareGatewayDispatchCandidateRowsByQuality:
// rows with a fresh score order first, then ascending score, then name/id.
func compareChainQuality(left, right *chainCandidateRow, collator *collate.Collator) int {
	leftHas, rightHas := left.QualityScore != nil, right.QualityScore != nil
	if leftHas != rightHas {
		if leftHas {
			return -1
		}
		return 1
	}
	if leftHas && rightHas && *left.QualityScore != *right.QualityScore {
		if *left.QualityScore < *right.QualityScore {
			return -1
		}
		return 1
	}
	if delta := collator.CompareString(left.Name, right.Name); delta != 0 {
		return delta
	}
	return strings.Compare(left.ID, right.ID)
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// chainNameCollator builds the zh-CN collator (Node localeCompare('zh-CN')).
func chainNameCollator() *collate.Collator { return collate.New(language.Chinese) }

// ---------------------------------------------------------------------------
// group access metadata (resolveGroupUsageAccessMetadata)
// ---------------------------------------------------------------------------

// resolveGroupAccess mirrors resolveGroupUsageAccessMetadata including the
// authorized-group branch (group authorization row + local settings
// overrides). groups.provider_code 列已随供应商解耦退役（供应商与上游协议面
// 重构设计 §8，fresh DDL 无该列），查询列集与
// internal/gatewayruntimecache/sqlmodels.go 的 ResolveGroupUsageAccessMetadata
// 一致；GroupUsageAccessMetadata.ProviderCode 过渡字段已随 B4 W2 删除。
func (s *chainAccountsSelector) resolveGroupAccess(ctx context.Context, groupID, systemAccountID string) (*gatewayruntimecache.GroupUsageAccessMetadata, error) {
	var ownerID string
	var enabled int
	var groupType, schedulingPolicyJSON sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT system_account_id, enabled, group_type, scheduling_policy_json FROM `+s.table("groups")+` WHERE id = ?`),
		groupID).Scan(&ownerID, &enabled, &groupType, &schedulingPolicyJSON)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ownerID == "" {
		return nil, nil
	}
	if enabled != 1 {
		return nil, nil
	}
	normalizedType, legacyType, err := chainNormalizeGroupType(groupType)
	if err != nil {
		return nil, err
	}
	policy, err := chainParseGroupSchedulingPolicy(schedulingPolicyJSON, legacyType, s.globalConcurrencyMax)
	if err != nil {
		return nil, err
	}
	if ownerID == systemAccountID {
		return &gatewayruntimecache.GroupUsageAccessMetadata{
			GroupOwnerSystemAccountID: ownerID,
			GroupAccessType:           gatewayruntimecache.GroupAccessTypeOwner,
			GroupType:                 normalizedType,
			SchedulingPolicy:          policy,
		}, nil
	}
	authorization, err := s.activeResourceAuthorization(ctx, "group", groupID, systemAccountID)
	if err != nil {
		return nil, err
	}
	if authorization == nil {
		return nil, nil
	}
	// Group settings are fail-closed: a missing claim row or a mismatched
	// owner/group never degrades to "allowed".
	var settingsOwner, settingsGroup string
	err = s.db.QueryRowContext(ctx, s.bind(`SELECT system_account_id, group_id
		FROM `+s.table("group_authorization_settings")+`
		WHERE authorization_id = ? LIMIT 1`), authorization.id).
		Scan(&settingsOwner, &settingsGroup)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if settingsOwner != systemAccountID || settingsGroup != groupID {
		return nil, nil
	}
	allowed, err := s.runtimeSourceRevisionOK(ctx, authorization.id,
		authorization.effectiveSourceType, authorization.effectiveSourceTeamID)
	if err != nil || !allowed {
		return nil, err
	}
	return &gatewayruntimecache.GroupUsageAccessMetadata{
		GroupOwnerSystemAccountID:      ownerID,
		GroupAccessType:                gatewayruntimecache.GroupAccessTypeAuthorized,
		GroupType:                      normalizedType,
		SchedulingPolicy:               policy,
		GroupAuthorizationID:           nullStringPtr(sql.NullString{String: authorization.id, Valid: true}),
		GroupAuthorizationExpiresAt:    authorization.expiresAt,
		GroupAuthorizationSourceType:   authorization.effectiveSourceType,
		GroupAuthorizationSourceTeamID: authorization.effectiveSourceTeamID,
	}, nil
}

// chainAuthorizationRow mirrors the ResourceAuthorizationRow subset the
// selector consumes（授权额度退役：额度列不再投影）.
type chainAuthorizationRow struct {
	id                    string
	resourceID            string
	resourceOwnerID       string
	expiresAt             *string
	effectiveSourceType   *string
	effectiveSourceTeamID *string
}

const chainAuthorizationColumns = `id, resource_id, resource_owner_system_account_id, expires_at, effective_source_type, effective_source_team_id`

// activeResourceAuthorization mirrors activeResourceAuthorization.
func (s *chainAccountsSelector) activeResourceAuthorization(ctx context.Context, resourceType, resourceID, granteeSystemAccountID string) (*chainAuthorizationRow, error) {
	now := chainNowISO(s.now)
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE resource_type = ? AND resource_id = ? AND grantee_system_account_id = ? AND status = 'active' AND (expires_at IS NULL OR expires_at > ?) LIMIT 1`,
		chainAuthorizationColumns, s.table("resource_authorizations"))
	var authorization chainAuthorizationRow
	var resourceOwner sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(query), resourceType, resourceID, granteeSystemAccountID, now).
		Scan(&authorization.id, &authorization.resourceID, &resourceOwner, &authorization.expiresAt,
			&authorization.effectiveSourceType, &authorization.effectiveSourceTeamID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	authorization.resourceOwnerID = resourceOwner.String
	return &authorization, nil
}

// activeResourceAuthorizationByID mirrors activeResourceAuthorizationById.
func (s *chainAccountsSelector) activeResourceAuthorizationByID(ctx context.Context, authorizationID, granteeSystemAccountID string) (*chainAuthorizationRow, error) {
	now := chainNowISO(s.now)
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE id = ? AND grantee_system_account_id = ? AND status = 'active' AND (expires_at IS NULL OR expires_at > ?) LIMIT 1`,
		chainAuthorizationColumns, s.table("resource_authorizations"))
	var authorization chainAuthorizationRow
	var resourceOwner sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(query), authorizationID, granteeSystemAccountID, now).
		Scan(&authorization.id, &authorization.resourceID, &resourceOwner, &authorization.expiresAt,
			&authorization.effectiveSourceType, &authorization.effectiveSourceTeamID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	authorization.resourceOwnerID = resourceOwner.String
	return &authorization, nil
}

// activeResourceAuthorizationsByIDs mirrors activeResourceAuthorizationsByIds
// keyed by both id and resource id (Node builds the merged lookup map).
func (s *chainAccountsSelector) activeResourceAuthorizationsByIDs(ctx context.Context, authorizationIDs []string, granteeSystemAccountID string) (map[string]*chainAuthorizationRow, error) {
	ids := uniqueNonEmpty(authorizationIDs)
	result := map[string]*chainAuthorizationRow{}
	if len(ids) == 0 {
		return result, nil
	}
	now := chainNowISO(s.now)
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE grantee_system_account_id = ? AND status = 'active' AND (expires_at IS NULL OR expires_at > ?) AND id IN (%s)`,
		chainAuthorizationColumns, s.table("resource_authorizations"), placeholders)
	args := []any{granteeSystemAccountID, now}
	args = append(args, rowsArgs(ids)...)
	rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var authorization chainAuthorizationRow
		var resourceOwner sql.NullString
		if err := rows.Scan(&authorization.id, &authorization.resourceID, &resourceOwner, &authorization.expiresAt,
			&authorization.effectiveSourceType, &authorization.effectiveSourceTeamID); err != nil {
			return nil, err
		}
		authorization.resourceOwnerID = resourceOwner.String
		result[authorization.id] = &authorization
		result[authorization.resourceID] = &authorization
	}
	return result, rows.Err()
}

// loadAccountAuthorizationsForSelection mirrors loadAccountAuthorizationsForSelection:
// only owner-scope groups prefetch the account authorizations (nil map keeps
// the Node authorized-group fallback semantics at the call sites).
func (s *chainAccountsSelector) loadAccountAuthorizationsForSelection(ctx context.Context, rows []chainCandidateRow, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata, systemAccountID string) (map[string]*chainAuthorizationRow, error) {
	if groupAccess.GroupAccessType == gatewayruntimecache.GroupAccessTypeAuthorized {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if value := strings.TrimSpace(row.AuthorizationInstanceAuthorizationID.String); value != "" {
			ids = append(ids, value)
		}
	}
	return s.activeResourceAuthorizationsByIDs(ctx, ids, systemAccountID)
}

// ---------------------------------------------------------------------------
// access resolution (resolveOpenAIAccountAccess + canScheduleAuthorizedAccount)
// ---------------------------------------------------------------------------

type chainAccountAccessType string

const (
	chainAccountAccessOwner           chainAccountAccessType = "owner"
	chainAccountAccessAuthorized      chainAccountAccessType = "account_authorized"
	chainAccountAccessGroupAuthorized chainAccountAccessType = "group_authorized"
)

// chainAccountAccess mirrors OpenAIAccountAccess.
type chainAccountAccess struct {
	accountAccessType      chainAccountAccessType
	accountOwnerID         *string
	accountAuthorizationID *string
	expiresAt              *string
	sourceType             *string
	sourceTeamID           *string
}

// chainAccountAccessFromAuthorization mirrors the authorized arm of
// resolveOpenAIAccountAccess.
func chainAccountAccessFromAuthorization(authorization *chainAuthorizationRow) *chainAccountAccess {
	return &chainAccountAccess{
		accountAccessType:      chainAccountAccessAuthorized,
		accountOwnerID:         strPtr(authorization.resourceOwnerID),
		accountAuthorizationID: strPtr(authorization.id),
		expiresAt:              authorization.expiresAt,
		sourceType:             authorization.effectiveSourceType,
		sourceTeamID:           authorization.effectiveSourceTeamID,
	}
}

// resolveChainAccountAccess mirrors resolveOpenAIAccountAccess: the prefetch
// map is authoritative for owner-scope groups (nil map = authorized group,
// the per-row database read then applies like the Node fallback).
func (s *chainAccountsSelector) resolveChainAccountAccess(ctx context.Context, row *chainCandidateRow, callerSystemAccountID string, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata, boundAccountAuthorizationID string, authorizations map[string]*chainAuthorizationRow) (*chainAccountAccess, error) {
	accountOwnerID := row.SystemAccountID
	if authID := strings.TrimSpace(row.AuthorizationInstanceAuthorizationID.String); authID != "" {
		if accountOwnerID != callerSystemAccountID {
			return nil, nil
		}
		var authorization *chainAuthorizationRow
		var err error
		if authorizations != nil {
			authorization = authorizations[authID]
		} else {
			authorization, err = s.activeResourceAuthorizationByID(ctx, authID, callerSystemAccountID)
			if err != nil {
				return nil, err
			}
		}
		if authorization == nil {
			return nil, nil
		}
		if boundAccountAuthorizationID != "" && authorization.id != boundAccountAuthorizationID {
			return nil, nil
		}
		allowed, err := s.runtimeSourceRevisionOK(ctx, authorization.id,
			authorization.effectiveSourceType, authorization.effectiveSourceTeamID)
		if err != nil || !allowed {
			return nil, err
		}
		return chainAccountAccessFromAuthorization(authorization), nil
	}
	if accountOwnerID == callerSystemAccountID {
		return &chainAccountAccess{accountAccessType: chainAccountAccessOwner}, nil
	}
	if groupAccess.GroupAccessType == gatewayruntimecache.GroupAccessTypeAuthorized {
		if accountOwnerID == groupAccess.GroupOwnerSystemAccountID {
			authorizationID := ""
			if groupAccess.GroupAuthorizationID != nil {
				authorizationID = strings.TrimSpace(*groupAccess.GroupAuthorizationID)
			}
			groupAllowed, err := s.runtimeSourceRevisionOK(ctx, authorizationID,
				groupAccess.GroupAuthorizationSourceType, groupAccess.GroupAuthorizationSourceTeamID)
			if err != nil || !groupAllowed {
				return nil, err
			}
			allowed, err := s.groupSnapshotAllows(ctx, authorizationID)
			if err != nil || !allowed {
				return nil, err
			}
			return &chainAccountAccess{accountAccessType: chainAccountAccessGroupAuthorized}, nil
		}
		return nil, nil
	}
	var authorization *chainAuthorizationRow
	var err error
	if authorizations != nil {
		lookup := boundAccountAuthorizationID
		if lookup == "" {
			lookup = row.ID
		}
		authorization = authorizations[lookup]
	} else {
		authorization, err = s.activeResourceAuthorization(ctx, "account", row.ID, callerSystemAccountID)
		if err != nil {
			return nil, err
		}
	}
	if boundAccountAuthorizationID != "" && (authorization == nil || authorization.id != boundAccountAuthorizationID) {
		return nil, nil
	}
	if authorization == nil {
		return nil, nil
	}
	allowed, err := s.runtimeSourceRevisionOK(ctx, authorization.id,
		authorization.effectiveSourceType, authorization.effectiveSourceTeamID)
	if err != nil || !allowed {
		return nil, err
	}
	return chainAccountAccessFromAuthorization(authorization), nil
}

// runtimeSourceRevisionOK is the runtime source gate (send-and-claim model):
// the runtime must still have an active source of the effective type backed by
// an active, unexpired grant. Runtime status alone is not sufficient.
func (s *chainAccountsSelector) runtimeSourceRevisionOK(ctx context.Context, runtimeID string,
	effectiveSourceType, effectiveSourceTeamID *string) (bool, error) {
	if strings.TrimSpace(runtimeID) == "" {
		return false, nil
	}
	sourceType := ""
	if effectiveSourceType != nil {
		sourceType = strings.TrimSpace(*effectiveSourceType)
	}
	if sourceType != "manual" && sourceType != "team" {
		return false, nil
	}
	teamID := ""
	if effectiveSourceTeamID != nil {
		teamID = strings.TrimSpace(*effectiveSourceTeamID)
	}
	if sourceType == "team" && teamID == "" {
		return false, nil
	}
	now := chainNowISO(s.now)
	// The source gate must not trust a stale runtime projection: the runtime,
	// its parent grant and the effective source all have to agree at request
	// time. A source without grant_id fails closed because the inner JOIN
	// cannot match it.
	var one int
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT 1
		FROM `+s.table("resource_authorization_sources")+` s
		JOIN `+s.table("resource_authorization_grants")+` g ON g.id = s.grant_id
		JOIN `+s.table("resource_authorizations")+` ra ON ra.id = s.authorization_id
		WHERE s.authorization_id = ? AND s.status = 'active'
		  AND ra.status = 'active'
		  AND (COALESCE(ra.expires_at, '') = '' OR ra.expires_at > ?)
		  AND g.status = 'active'
		  AND (COALESCE(g.expires_at, '') = '' OR g.expires_at > ?)
		  AND ((? = 'manual' AND s.source_type = 'manual')
		    OR (? = 'team' AND s.source_type = 'team' AND s.source_team_id = ?))
		LIMIT 1`), runtimeID, now, now, sourceType, sourceType, teamID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// groupSnapshotAllows enforces the group-authorization claim at request time
// (send-and-claim model): the claim row in group_authorization_settings is the
// whole visibility contract. Group membership is resolved live from the
// group_accounts rows of the owner's group, so no per-account snapshot is
// involved.
func (s *chainAccountsSelector) groupSnapshotAllows(ctx context.Context, authorizationID string) (bool, error) {
	if strings.TrimSpace(authorizationID) == "" {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT 1
		FROM `+s.table("group_authorization_settings")+`
		WHERE authorization_id = ? LIMIT 1`), authorizationID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// canScheduleChainAuthorizedAccount mirrors canScheduleAuthorizedAccount.
func canScheduleChainAuthorizedAccount(row *chainCandidateRow, authorizations map[string]*chainAuthorizationRow, access *chainAccountAccess) bool {
	if access.accountAccessType == chainAccountAccessOwner || access.accountAccessType == chainAccountAccessGroupAuthorized {
		return true
	}
	if access.accountAuthorizationID == nil || *access.accountAuthorizationID == "" {
		return false
	}
	authorizationID := *access.accountAuthorizationID
	if authorizations != nil {
		authorization := authorizations[authorizationID]
		if authorization == nil {
			authorization = authorizations[row.ID]
		}
		return authorization != nil && authorization.id == authorizationID
	}
	return false
}

// ---------------------------------------------------------------------------
// availability gates (isOpenAIAccountAvailableForSelection)
// ---------------------------------------------------------------------------

func (row *chainCandidateRow) resourceAccountID() string {
	if row.ResourceAccountID.Valid && row.ResourceAccountID.String != "" {
		return row.ResourceAccountID.String
	}
	return row.ID
}

func (row *chainCandidateRow) resourceProxyProfileID() string {
	if row.ResourceProxyProfileID.Valid && row.ResourceProxyProfileID.String != "" {
		return row.ResourceProxyProfileID.String
	}
	if row.ProxyProfileID.Valid {
		return row.ProxyProfileID.String
	}
	return ""
}

// isAuthorizationInstance reports whether the row is an authorization
// instance. Its own proxy_pool_id never participates in target resolution
// (proxy design §5.2), even when the source account row is missing.
func (row *chainCandidateRow) isAuthorizationInstance() bool {
	return row.AuthorizationInstanceSourceAccountID.Valid &&
		strings.TrimSpace(row.AuthorizationInstanceSourceAccountID.String) != ""
}

func (row *chainCandidateRow) configuredProxyPoolID() string {
	if row.ProxyPoolID.Valid {
		return strings.TrimSpace(row.ProxyPoolID.String)
	}
	return ""
}

// effectiveProxyBinding applies the §5.2 precedence without mixing the two
// target kinds:
//   - source pool wins (a source pool+profile pair is a conflict for the
//     resolver to reject, not to silently choose);
//   - otherwise source profile wins;
//   - authorization instances fall back to their own direct profile and never
//     to their own pool;
//   - ordinary accounts prefer their own pool, then their own profile.
func (row *chainCandidateRow) effectiveProxyBinding() (profileID, poolID string) {
	sourcePoolID := ""
	if row.ResourceProxyPoolID.Valid {
		sourcePoolID = strings.TrimSpace(row.ResourceProxyPoolID.String)
	}
	sourceProfileID := ""
	if row.ResourceProxyProfileID.Valid {
		sourceProfileID = strings.TrimSpace(row.ResourceProxyProfileID.String)
	}
	if sourcePoolID != "" {
		return "", sourcePoolID
	}
	if sourceProfileID != "" {
		return sourceProfileID, ""
	}
	configuredProfileID := ""
	if row.ProxyProfileID.Valid {
		configuredProfileID = strings.TrimSpace(row.ProxyProfileID.String)
	}
	if row.isAuthorizationInstance() {
		return configuredProfileID, ""
	}
	if ownPoolID := row.configuredProxyPoolID(); ownPoolID != "" {
		return "", ownPoolID
	}
	return configuredProfileID, ""
}

// normalizeIdentityFromDriver 用连接驱动列回填 vendor 透传字段（revision 45
// 起 accounts.vendor_code 列已删，CHECK 曾强制两者恒等，值恒等；派发判定与
// 观测消费方零改动）。
func (row *chainCandidateRow) normalizeIdentityFromDriver() {
	row.VendorCode = row.ConnectionDriverCode
	row.ResourceVendorCode = row.ResourceConnectionDriverCode
}

// resourceVendorCode / resourceConnectionDriverCode 返回模型事实主体的连接
// 身份（供应商与上游协议面重构设计 §2.1：授权实例的连接列物理为空，读取经
// 来源账户 resource_account_id 投影；直连账户落回自身列）。vendor 值域与旧
// providerCode 同名（gpt/xai/deepseek/anthropic/gemini/glm/minimax/volcengine/
// qwen，generic 账户为空串）；身份列已换 connection_driver_code，两读法值恒等。
func (row *chainCandidateRow) resourceVendorCode() string {
	if row.ResourceVendorCode.Valid && row.ResourceVendorCode.String != "" {
		return row.ResourceVendorCode.String
	}
	if row.VendorCode.Valid {
		return row.VendorCode.String
	}
	return ""
}

func (row *chainCandidateRow) resourceConnectionDriverCode() string {
	if row.ResourceConnectionDriverCode.Valid && row.ResourceConnectionDriverCode.String != "" {
		return row.ResourceConnectionDriverCode.String
	}
	if row.ConnectionDriverCode.Valid {
		return row.ConnectionDriverCode.String
	}
	return ""
}

func (row *chainCandidateRow) resourceProtocolCode() string {
	if row.ResourceProtocolCode.Valid && row.ResourceProtocolCode.String != "" {
		return row.ResourceProtocolCode.String
	}
	return row.ProtocolCode.String
}

func (row *chainCandidateRow) resourceProtocolVersion() string {
	if row.ResourceProtocolVersion.Valid && row.ResourceProtocolVersion.String != "" {
		return row.ResourceProtocolVersion.String
	}
	return row.ProtocolVersion.String
}

func (row *chainCandidateRow) resourceCredentialsEncrypted() string {
	if row.ResourceCredentialsEncrypted.Valid && row.ResourceCredentialsEncrypted.String != "" {
		return row.ResourceCredentialsEncrypted.String
	}
	return row.CredentialsEncrypted.String
}

func (row *chainCandidateRow) resourceConcurrencyLimit() int {
	if row.ResourceConcurrencyLimit.Valid {
		return int(row.ResourceConcurrencyLimit.Int64)
	}
	return row.ConcurrencyLimit
}

// resourceRPMLimit 返回模型事实主体的每分钟请求上限（AI 账户每分钟请求上限
// 设计 §3：授权实例的计数与配置都落在来源账户，来源列存在取来源值，否则本行
// 值；0 视为不限制，与 resourceConcurrencyLimit 同规则）。
func (row *chainCandidateRow) resourceRPMLimit() int {
	if row.ResourceRPMLimit.Valid {
		return int(row.ResourceRPMLimit.Int64)
	}
	return row.RPMLimit
}

// chainAccountAvailableForSelection mirrors isOpenAIAccountAvailableForSelection
// (physical gates + resource-account gates; the authorized-binding gate runs
// in the eligibility loop where the access object is known). mediaAdmission
// 武装视频异步任务恢复臂，与候选窗口 SQL 谓词对应。
func chainAccountAvailableForSelection(row *chainCandidateRow, now string, includeUnavailable bool, mediaAdmission bool) (bool, error) {
	nowMillis, err := chainRFC3339Millis(now)
	if err != nil {
		return false, fmt.Errorf("账户选择当前时间必须是带 Z 或数值 offset 的 RFC3339 时间")
	}
	physical, err := chainPhysicalAccountAvailable(row, nowMillis, includeUnavailable, mediaAdmission)
	if err != nil {
		return false, err
	}
	if !physical {
		return false, nil
	}
	return chainResourceAccountAvailable(row, nowMillis, includeUnavailable)
}

// chainMediaAdmissionAccountEligible 是冷却到期视频准入臂的行级判定（与
// chainMediaAdmissionStatusArm/CooldownArm 的 SQL 谓词镜像）：video_create
// 账户处于三个可调度 status 且冷却已过期或为空（NULL 视为过期）。pending_test
// 不在准入集内（2026-11-26 起请求不再准入未测活账户）。套餐过期与 schedulable
// 门不在本判定内——由调用方的既有闸先行裁定，准入臂不豁免它们。
//
// 与 SQL 臂的镜像边界：includeUnavailable=true 的恢复专用读（preflight 等
// 待）若与准入臂组合，SQL status 臂会先放行 rate_limited/temporary_unavailable
// 等行、冷却门由本判定最终裁定——行级为契约语义权威，SQL 臂仅作候选预过滤。
func chainMediaAdmissionAccountEligible(row *chainCandidateRow, nowMillis int64) bool {
	if !row.HealthCheckEndpointMode.Valid {
		return false
	}
	if strings.TrimSpace(row.HealthCheckEndpointMode.String) != "video_create" {
		return false
	}
	switch row.Status {
	case "active", "rate_limited", "temporary_unavailable":
	default:
		return false
	}
	if !row.CooldownUntil.Valid || strings.TrimSpace(row.CooldownUntil.String) == "" {
		return true
	}
	cooldown, err := chainRFC3339Millis(row.CooldownUntil.String)
	if err != nil {
		return false
	}
	return cooldown <= nowMillis
}

func chainPhysicalAccountAvailable(row *chainCandidateRow, nowMillis int64, includeUnavailable bool, mediaAdmission bool) (bool, error) {
	if row.AccountExpiresAt.Valid && strings.TrimSpace(row.AccountExpiresAt.String) != "" {
		expires, err := chainRFC3339Millis(row.AccountExpiresAt.String)
		if err != nil {
			return false, fmt.Errorf("AI 账户 accountExpiresAt必须是带 Z 或数值 offset 的 RFC3339 时间")
		}
		if expires <= nowMillis {
			return false, nil
		}
	}
	if row.Schedulable != 1 {
		return false, nil
	}
	// 冷却到期视频恢复臂：armed 的视频创建查询上，冷却已过期/为空的
	// video_create 账户直接可用——不改变套餐过期与 schedulable 门。
	if mediaAdmission && chainMediaAdmissionAccountEligible(row, nowMillis) {
		return true, nil
	}
	if includeUnavailable {
		return row.Status == "active" || row.Status == "rate_limited" || row.Status == "temporary_unavailable", nil
	}
	if row.Status != "active" {
		return false, nil
	}
	if !row.CooldownUntil.Valid || strings.TrimSpace(row.CooldownUntil.String) == "" {
		return true, nil
	}
	cooldown, err := chainRFC3339Millis(row.CooldownUntil.String)
	if err != nil {
		return false, fmt.Errorf("AI 账户 cooldownUntil必须是带 Z 或数值 offset 的 RFC3339 时间")
	}
	return cooldown <= nowMillis, nil
}

func chainResourceAccountAvailable(row *chainCandidateRow, nowMillis int64, includeUnavailable bool) (bool, error) {
	if !row.AuthorizationInstanceAuthorizationID.Valid || strings.TrimSpace(row.AuthorizationInstanceAuthorizationID.String) == "" {
		return true, nil
	}
	if !row.ResourceAccountID.Valid || row.ResourceAccountID.String == "" || !row.ResourceStatus.Valid || row.ResourceStatus.String == "" {
		return false, nil
	}
	if row.ResourceAccountExpiresAt.Valid && strings.TrimSpace(row.ResourceAccountExpiresAt.String) != "" {
		expires, err := chainRFC3339Millis(row.ResourceAccountExpiresAt.String)
		if err != nil {
			return false, fmt.Errorf("授权来源账户 accountExpiresAt必须是带 Z 或数值 offset 的 RFC3339 时间")
		}
		if expires <= nowMillis {
			return false, nil
		}
	}
	if row.ResourceLastErrorCode.Valid && row.ResourceLastErrorCode.String == "account_expired" {
		return false, nil
	}
	if !row.ResourceSchedulable.Valid || row.ResourceSchedulable.Int64 != 1 {
		return false, nil
	}
	if includeUnavailable {
		status := row.ResourceStatus.String
		return status == "active" || status == "rate_limited" || status == "temporary_unavailable", nil
	}
	if row.ResourceStatus.String != "active" {
		return false, nil
	}
	if !row.ResourceCooldownUntil.Valid || strings.TrimSpace(row.ResourceCooldownUntil.String) == "" {
		return true, nil
	}
	cooldown, err := chainRFC3339Millis(row.ResourceCooldownUntil.String)
	if err != nil {
		return false, fmt.Errorf("授权来源账户 cooldownUntil必须是带 Z 或数值 offset 的 RFC3339 时间")
	}
	return cooldown <= nowMillis, nil
}

// ---------------------------------------------------------------------------
// fresh quality rows (loadFreshGatewayDispatchCandidateQualityRows)
// ---------------------------------------------------------------------------

type chainQualityRow struct {
	score        *float64
	state        *string
	firstTokenMs *float64
}

// loadFreshQualityRows mirrors loadFreshGatewayDispatchCandidateQualityRows:
// one chunked read against the stats account_quality_scores table with the
// 24h freshness window.
func (s *chainAccountsSelector) loadFreshQualityRows(ctx context.Context, accountIDs []string, freshAfter string) (map[string]chainQualityRow, error) {
	ids := uniqueNonEmpty(accountIDs)
	result := map[string]chainQualityRow{}
	if len(ids) == 0 {
		return result, nil
	}
	for start := 0; start < len(ids); start += 900 {
		end := start + 900
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := strings.TrimRight(strings.Repeat("?, ", len(chunk)), ", ")
		query := fmt.Sprintf(`SELECT account_id, quality_score, quality_state, ewma_first_token_ms
			FROM %s WHERE account_id IN (%s) AND last_sample_at >= ?`, s.statsTable("account_quality_scores"), placeholders)
		args := rowsArgs(chunk)
		args = append(args, freshAfter)
		rows, err := s.statsDB.QueryContext(ctx, s.bind(query), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var accountID string
			var quality chainQualityRow
			if err := rows.Scan(&accountID, &quality.score, &quality.state, &quality.firstTokenMs); err != nil {
				rows.Close()
				return nil, err
			}
			result[accountID] = quality
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return result, nil
}

// chainQualityFreshAfterISO mirrors gatewayDispatchCandidateQualityFreshAfterIso.
func chainQualityFreshAfterISO(now func() time.Time) string {
	return now().UTC().Add(-24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// ---------------------------------------------------------------------------
// hydration loads (models / mappings / rotation states / proxy profiles)
// ---------------------------------------------------------------------------

// chainSupportedModelSet 是单账户支持项的 exact/prefix 两组装载结果（自定义
// 模型与模型映射设计 §5.1）：exact 为具体名；pattern 为 prefix 带末尾星号的
// 完整模式原名。分桶严格按 match_mode='prefix' 判定；数据异常行（prefix 无
// 星 / exact 带星）原样进桶，由解析层（accountmodel）语法守卫跳过，不在此
// 静默改名。
type chainSupportedModelSet struct {
	exact   []string
	pattern []string
}

// loadSupportedModelsByAccountIds mirrors loadSupportedModelsByAccountIds.
// B4 第一批目标形态（供应商与上游协议面重构设计 §4）已被自定义模型与模型
// 映射设计 §5.1 取代：account_supported_models 直读 (upstream_model,
// match_mode)，不再 JOIN models / public_model——支持项只保存上游原名，目录
// 行仅是可选展示元数据。prefix 行的 upstream_model 带末尾星号原名进 pattern
// 桶。资格门（目录 status、请求级 mode 交集）归派发消费方（W2 runtime
// gating），本装载只做数据链名字解析。
func (s *chainAccountsSelector) loadSupportedModelsByAccountIds(ctx context.Context, accountIDs []string) (map[string]chainSupportedModelSet, error) {
	result := map[string]chainSupportedModelSet{}
	ids := uniqueNonEmpty(accountIDs)
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT asm.account_id, asm.upstream_model, asm.match_mode
		FROM %s asm
		WHERE asm.account_id IN (%s)
		ORDER BY asm.created_at ASC, asm.upstream_model ASC`, s.table("account_supported_models"), placeholders)
	rows, err := s.db.QueryContext(ctx, s.bind(query), rowsArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, upstreamModel, matchMode string
		if err := rows.Scan(&accountID, &upstreamModel, &matchMode); err != nil {
			return nil, err
		}
		// 词表外 match_mode 属数据异常行，fail closed 跳过（不当 exact 名使
		// 用）；空值按 exact 解释（列默认 'exact'，历史投影可能为空串）。
		switch matchMode {
		case "", "exact":
			set := result[accountID]
			set.exact = append(set.exact, upstreamModel)
			result[accountID] = set
		case "prefix":
			set := result[accountID]
			set.pattern = append(set.pattern, upstreamModel)
			result[accountID] = set
		default:
			continue
		}
	}
	return result, rows.Err()
}

// chainSupportedModelSet 是单账户支持项的 exact/prefix 两组装载结果（自定义
// 模型与模型映射设计 §5.1）：exact 为具体名；pattern 为 prefix 带末尾星号的
// 完整模式原名。分桶严格按 match_mode='prefix' 判定；数据异常行（prefix 无
// 星 / exact 带星）原样进桶，由解析层（accountmodel）语法守卫跳过，不在此
// 静默改名。

// loadModelMappingsByAccountIds 按账户 ID 集读 account_entry_mappings：映射
// 源带 source_match_mode，目标经 target_supported_model_id 复合外键 JOIN
// account_supported_models 取目标支持项 upstream_model（prefix 带星）与
// match_mode（自定义模型与模型映射设计 §6.1）——不再 target_model_id JOIN
// models。INNER JOIN 表达「目标支持项存在」这一候选硬过滤事实（外键世界恒
// 成立，异常数据行不入映射集）。enabled 行与 disabled 行都读并投影
// （secret.ModelMappings.Enabled 契约保持不变，派发侧启用过滤归消费方）。
func (s *chainAccountsSelector) loadModelMappingsByAccountIds(ctx context.Context, accountIDs []string) (map[string][]gatewayruntimecache.AccountModelMapping, error) {
	result := map[string][]gatewayruntimecache.AccountModelMapping{}
	ids := uniqueNonEmpty(accountIDs)
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT em.account_id, em.source_model, em.source_match_mode, em.source_endpoint_family,
			tst.upstream_model, tst.match_mode, em.target_endpoint_family, em.enabled
		FROM %s em
		INNER JOIN %s tst ON tst.account_id = em.account_id AND tst.id = em.target_supported_model_id
		WHERE em.account_id IN (%s)
		ORDER BY em.account_id ASC, em.source_model ASC, em.source_endpoint_family ASC, em.id ASC`,
		s.table("account_entry_mappings"), s.table("account_supported_models"), placeholders)
	rows, err := s.db.QueryContext(ctx, s.bind(query), rowsArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID string
		var mapping gatewayruntimecache.AccountModelMapping
		var enabled int
		if err := rows.Scan(&accountID, &mapping.SourceModel, &mapping.SourceMatchMode, &mapping.SourceEndpointFamily,
			&mapping.UpstreamModel, &mapping.UpstreamMatchMode, &mapping.UpstreamEndpointFamily, &enabled); err != nil {
			return nil, err
		}
		mapping.Enabled = enabled == 1
		result[accountID] = append(result[accountID], mapping)
	}
	return result, rows.Err()
}

// loadConnectionEndpointModesByAccountIds 按模型事实主体 ID 集装载单连接事实源
// 的 account_endpoint_modes 实际集合（secret 端点模式投影的连接行事实源）。
// 连接选择口径与候选窗口 connection_base_url/connection_preset_code 标量子
// 查询及 jobs accounthealth resolved_health_connections 完全一致：
// health_check_connection_id 指向的 enabled 连接优先，否则 enabled 连接按 id
// 升序首个——SQL 按该确定性排序取每账户首连接分组，模式集合在 Go 侧收敛
// （同账户多连接多候选展开留后续批，本批同账户仍单候选）。连接未配 mode 的
// 老数据产出空集，secret 投影回落既有 vendor 默认分支（chain_accounts_secret.go
// 兼容分支）。
func (s *chainAccountsSelector) loadConnectionEndpointModesByAccountIds(ctx context.Context, accountIDs []string) (map[string][]string, error) {
	result := map[string][]string{}
	ids := uniqueNonEmpty(accountIDs)
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT c.account_id, c.id, m.endpoint_mode
		FROM %s c
		INNER JOIN %s a ON a.id = c.account_id
		LEFT JOIN %s m ON m.connection_id = c.id
		WHERE c.enabled = 1 AND c.account_id IN (%s)
		ORDER BY c.account_id ASC, (c.id = COALESCE(a.health_check_connection_id, '')) DESC, c.id ASC, m.endpoint_mode ASC`,
		s.table("account_connections"), s.table("accounts"), s.table("account_endpoint_modes"), placeholders)
	rows, err := s.db.QueryContext(ctx, s.bind(query), rowsArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	chosen := map[string]string{}
	for rows.Next() {
		var accountID, connectionID string
		var mode sql.NullString
		if err := rows.Scan(&accountID, &connectionID, &mode); err != nil {
			return nil, err
		}
		if seen, ok := chosen[accountID]; !ok {
			// 排序首位即该账户的选定连接（hc 优先 / id 升序），只收它的分组。
			chosen[accountID] = connectionID
		} else if seen != connectionID {
			continue
		}
		if mode.Valid && mode.String != "" {
			result[accountID] = append(result[accountID], mode.String)
		}
	}
	return result, rows.Err()
}

// loadProtocolConnectionsByAccountIds 按模型事实主体 ID 集装载通用中转账户的
// 全部启用连接事实（每协议族一条）：key = 协议族（openai/anthropic/gemini）。
// 十家厂商账户在派发面不使用该表（none-generic 账户返回 nil）。连接 base_url
// 与 endpoint modes 一并带出，供请求级协议族覆写使用（计划 §6.1）。
func (s *chainAccountsSelector) loadProtocolConnectionsByAccountIds(ctx context.Context, accountIDs []string) (map[string]map[string]gatewayruntimecache.AccountProtocolConnection, error) {
	result := map[string]map[string]gatewayruntimecache.AccountProtocolConnection{}
	ids := uniqueNonEmpty(accountIDs)
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT c.account_id, c.connection_preset_code, c.base_url, m.endpoint_mode
		FROM %s c
		LEFT JOIN %s m ON m.connection_id = c.id
		WHERE c.enabled = 1 AND c.account_id IN (%s)
		ORDER BY c.account_id ASC, c.id ASC, m.endpoint_mode ASC`,
		s.table("account_connections"), s.table("account_endpoint_modes"), placeholders)
	rows, err := s.db.QueryContext(ctx, s.bind(query), rowsArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, preset, baseURL string
		var mode sql.NullString
		if err := rows.Scan(&accountID, &preset, &baseURL, &mode); err != nil {
			return nil, err
		}
		family, ok := contracts.ProtocolFamilyForPreset(preset)
		if !ok {
			continue
		}
		if result[accountID] == nil {
			result[accountID] = map[string]gatewayruntimecache.AccountProtocolConnection{}
		}
		connection := result[accountID][family]
		if connection.Preset == "" {
			connection.Preset = preset
			connection.BaseURL = strings.TrimSpace(baseURL)
			if profileID, ok := contracts.PresetProfileID(preset); ok {
				connection.ProviderProtocolProfileID = profileID
			}
			if surface, ok := contracts.PresetProtocolSurface(preset); ok {
				switch surface {
				case contracts.SurfaceAnthropicV1:
					connection.ProtocolCode, connection.ProtocolVersion = "anthropic", "v1"
				case contracts.SurfaceGeminiV1Beta:
					connection.ProtocolCode, connection.ProtocolVersion = "gemini", "v1beta"
				default:
					connection.ProtocolCode, connection.ProtocolVersion = "openai", "v1"
				}
			}
		}
		if mode.Valid && strings.TrimSpace(mode.String) != "" {
			connection.EndpointModes = append(connection.EndpointModes, mode.String)
		}
		result[accountID][family] = connection
	}
	return result, rows.Err()
}

// chainProxyProfileResolution mirrors ProxyProfileUrlResolution.
type chainProxyProfileResolution struct {
	proxyURL     *string
	unavailable  *bool
	errorMessage *string
}

// resolveProxyURLsForProfiles mirrors resolveProxyUrlsForProfiles: the proxy
// profiles table read with the AES-GCM password decryption; disabled or
// missing profiles surface the Node unavailable contract (never an error).
func (s *chainAccountsSelector) resolveProxyURLsForProfiles(ctx context.Context, proxyProfileIDs []string) (map[string]chainProxyProfileResolution, error) {
	ids := uniqueNonEmpty(proxyProfileIDs)
	output := map[string]chainProxyProfileResolution{}
	if len(ids) == 0 {
		return output, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(ids)), ", ")
	query := fmt.Sprintf(`SELECT id, type, host, port, username, password_encrypted, enabled FROM %s WHERE id IN (%s)`, s.table("proxy_profiles"), placeholders)
	rows, err := s.db.QueryContext(ctx, s.bind(query), rowsArgs(ids)...)
	if err != nil {
		return nil, err
	}
	type proxyRow struct {
		id                string
		proxyType         string
		host              string
		port              int
		username          sql.NullString
		passwordEncrypted sql.NullString
		// proxy_profiles.enabled 在权威 PG DDL 中是 boolean（sqlite 为
		// INTEGER 0/1）：NullBool 经 database/sql 可扫（int64 0/1 经
		// driver.Bool 转换），NullInt64 会在 PG 上 bool→int64 扫描失败。
		enabled sql.NullBool
	}
	rowsByID := map[string]*proxyRow{}
	for rows.Next() {
		proxy := &proxyRow{}
		if err := rows.Scan(&proxy.id, &proxy.proxyType, &proxy.host, &proxy.port, &proxy.username, &proxy.passwordEncrypted, &proxy.enabled); err != nil {
			rows.Close()
			return nil, err
		}
		rowsByID[proxy.id] = proxy
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, id := range ids {
		proxy := rowsByID[id]
		if proxy == nil || !proxy.enabled.Valid || !proxy.enabled.Bool {
			output[id] = chainProxyUnavailable("代理不存在或已停用，请选择一个已启用的代理")
			continue
		}
		url, err := chainProxyURLFromRow(s.secret, proxy.proxyType, proxy.host, proxy.port, proxy.username.String, proxy.passwordEncrypted.String)
		if err != nil {
			output[id] = chainProxyUnavailable("代理凭据不可解密，请检查代理配置")
			continue
		}
		output[id] = chainProxyProfileResolution{proxyURL: &url}
	}
	return output, nil
}

func chainProxyUnavailable(message string) chainProxyProfileResolution {
	unavailable := true
	return chainProxyProfileResolution{unavailable: &unavailable, errorMessage: &message}
}

// chainProxyURLFromRow mirrors proxyUrlFromRow + proxyPassword.
func chainProxyURLFromRow(secret, proxyType, host string, port int, username, passwordEncrypted string) (string, error) {
	protocol := proxyType
	if proxyType == "socks5h" || proxyType == "socks5" {
		protocol = "socks5h"
	}
	password := ""
	if passwordEncrypted != "" {
		var envelope struct {
			Password *string `json:"password"`
		}
		if err := accounts.DecryptJSON(secret, passwordEncrypted, &envelope); err != nil {
			return "", err
		}
		if envelope.Password != nil {
			password = *envelope.Password
		}
	}
	credentials := ""
	if username != "" {
		credentials = chainURIEncode(username)
		if password != "" {
			credentials += ":" + chainURIEncode(password)
		}
		credentials += "@"
	}
	return fmt.Sprintf("%s://%s%s:%d", protocol, credentials, host, port), nil
}

// ---------------------------------------------------------------------------
// shared small helpers
// ---------------------------------------------------------------------------

func chainNowISO(now func() time.Time) string {
	return now().UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

func uniqueNonEmpty(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func rowsArgs(values []string) []any {
	args := make([]any, 0, len(values))
	for _, value := range values {
		args = append(args, value)
	}
	return args
}

func strPtr(value string) *string { return &value }

func nullStringPtr(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

type nullStringSink = sql.NullString
