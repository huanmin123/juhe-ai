package circuitstore

// 投影 LoadItems 的账户列表行读面：对照 Node
// storage/account-management-list.repository.ts listAccountManagementItemsPageDirect
// （access={systemAccountId: viewer, role:'user'}，ids 过滤，page=1，
// pageSize=len(ids)，默认 priority 升序）+ accountManagementListItemFromRow +
// listAccountLockStatesAsync（含 DEAD_CONFIRMED → active 恢复写）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/accountops"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
)

// managementRow 是列表行原始列（base item + status seed + 授权实例来源）。
type managementRow struct {
	id                                  string
	configRevision                      sql.NullInt64
	systemAccountID                     string
	ownerSystemAccountID                string
	ownerSystemAccountName              sql.NullString
	providerCode                        string
	providerName                        sql.NullString
	providerProtocolProfileID           string
	protocolCode                        string
	protocolVersion                     string
	protocolFace                        string
	name                                string
	notes                               sql.NullString
	concurrencyLimit                    any
	priority                            any
	superPriorityEnabled                any
	fallbackEnabled                     any
	status                              string
	schedulable                         any
	balanceQueryEnabled                 any
	balanceQueryNextRefreshAt           sql.NullString
	availabilityScheduleJSON            sql.NullString
	accountExpiresAt                    sql.NullString
	cooldownUntil                       sql.NullString
	lastErrorCode                       sql.NullString
	lastErrorMessage                    sql.NullString
	lastHealthCheckAt                   sql.NullString
	nextHealthCheckAt                   sql.NullString
	lastHealthCheckStatusCode           sql.NullInt64
	lastHealthCheckErrorCode            sql.NullString
	lastHealthCheckErrorMessage         sql.NullString
	lastHealthCheckTraceID              sql.NullString
	healthCheckModel                    string
	healthCheckEndpointMode             string
	lastUsedAt                          sql.NullString
	authorizationInstanceOwnerID        sql.NullString
	authorizationInstanceSourceID       sql.NullString
	configuredProxyProfileID            sql.NullString
	authorizationID                     sql.NullString
	authorizationStatus                 sql.NullString
	authorizationExpiresAt              sql.NullString
	authorizationEffectiveSourceType    sql.NullString
	authorizationEffectiveSourceTeamID  sql.NullString
	authorizationResourceOwnerID        sql.NullString
	sourceProviderCode                  sql.NullString
	sourceProviderProfileID             sql.NullString
	sourceProtocolCode                  sql.NullString
	sourceProtocolVersion               sql.NullString
	sourceStatus                        sql.NullString
	sourceSchedulable                   any
	sourceAvailabilityScheduleJSON      sql.NullString
	sourceAccountExpiresAt              sql.NullString
	sourceCooldownUntil                 sql.NullString
	sourceLastErrorCode                 sql.NullString
	sourceLastErrorMessage              sql.NullString
	sourceLastErrorTraceID              sql.NullString
	sourceCooldownRetestLastAt          sql.NullString
	sourceCooldownRetestLastStatusCode  sql.NullInt64
	sourceLastHealthCheckAt             sql.NullString
	sourceNextHealthCheckAt             sql.NullString
	sourceLastHealthCheckStatusCode     sql.NullInt64
	sourceLastHealthCheckErrorCode      sql.NullString
	sourceLastHealthCheckErrorMessage   sql.NullString
	sourceLastHealthCheckTraceID        sql.NullString
	sourceProxyProfileID                sql.NullString
	sourceConcurrencyLimit              any
	bindingSystemAccountID              sql.NullString
	boundGroupID                        sql.NullString
	boundGroupName                      sql.NullString
	boundGroupAccountAuthorizationID    sql.NullString
	boundGroupLocalPriority             any
	boundGroupLocalSuperPriorityEnabled any
	boundGroupLocalFallbackEnabled      any
	resolvedProxyProfileID              sql.NullString
	proxyProfileName                    sql.NullString
	proxyProfileType                    sql.NullString
	proxyProfileEnabled                 any
	// background_probe_enabled 是后台自动探测总开关（accounts 列，总开关设计
	// §9）：前端「手动」标签与状态抑制依据。两列恒 NOT NULL（契约 v20）。
	backgroundProbeEnabled       any
	sourceBackgroundProbeEnabled any
	// 代理池投影字段（代理池设计 §5.2/§8.5）：有效绑定在 account_rows CTE 内
	// 解析；pool/lease/member/lease_profile 来自外层 LEFT JOIN，非池绑定时为
	// NULL。leaseMemberEnabled（proxy_pool_members.enabled）与
	// leaseMemberProfileEnabled（proxy_profiles.enabled）分开保留：成员不可分
	// 配判定需要两者加 pool_health_status（§6.2）。
	effectiveProxyPoolID           sql.NullString
	proxyPoolName                  sql.NullString
	proxyPoolEnabled               any
	proxyPoolAssignableMemberCount sql.NullInt64
	leaseMemberProfileID           sql.NullString
	leaseMemberProfileName         sql.NullString
	leaseMemberProfileType         sql.NullString
	leaseMemberProfileEnabled      any
	leaseMemberEnabled             any
	leaseMemberPoolHealthStatus    sql.NullString
	leaseMemberPoolHealthStreak    sql.NullInt64
}

type managementPage struct {
	rows []managementRow
}

const managementRowColumns = `
      account_rows.id,
      account_rows.config_revision,
      account_rows.system_account_id,
      account_rows.provider_code,
      vendors.name AS provider_name,
      account_rows.provider_protocol_profile_id,
      account_rows.protocol_code,
      account_rows.protocol_version,
      account_rows.protocol_face,
      account_rows.name,
      account_rows.notes,
      account_rows.concurrency_limit,
      account_rows.priority,
      account_rows.super_priority_enabled,
      account_rows.fallback_enabled,
      account_rows.status,
      account_rows.schedulable,
      account_rows.balance_query_enabled,
      account_rows.balance_query_next_refresh_at,
      account_rows.availability_schedule_json,
      account_rows.account_expires_at,
      account_rows.cooldown_until,
      account_rows.last_error_code,
      account_rows.last_error_message,
      account_rows.last_health_check_at,
      account_rows.next_health_check_at,
      account_rows.last_health_check_status_code,
      account_rows.last_health_check_error_code,
      account_rows.last_health_check_error_message,
      account_rows.last_health_check_trace_id,
      account_rows.health_check_model,
      account_rows.health_check_endpoint_mode,
      account_rows.last_used_at,
      account_rows.authorization_instance_owner_system_account_id,
      account_rows.authorization_instance_source_account_id,
      account_rows.configured_proxy_profile_id,
      account_rows.authorization_id,
      account_rows.authorization_status,
      account_rows.authorization_expires_at,
      account_rows.authorization_effective_source_type,
      account_rows.authorization_effective_source_team_id,
      account_rows.authorization_resource_owner_system_account_id,
      account_rows.source_provider_code,
      account_rows.source_provider_protocol_profile_id,
      account_rows.source_protocol_code,
      account_rows.source_protocol_version,
      account_rows.source_status,
      account_rows.source_schedulable,
      account_rows.source_availability_schedule_json,
      account_rows.source_account_expires_at,
      account_rows.source_cooldown_until,
      account_rows.source_last_error_code,
      account_rows.source_last_error_message,
      account_rows.source_last_error_trace_id,
      account_rows.source_cooldown_retest_last_at,
      account_rows.source_cooldown_retest_last_status_code,
      account_rows.source_last_health_check_at,
      account_rows.source_next_health_check_at,
      account_rows.source_last_health_check_status_code,
      account_rows.source_last_health_check_error_code,
      account_rows.source_last_health_check_error_message,
      account_rows.source_last_health_check_trace_id,
      account_rows.source_proxy_profile_id,
      account_rows.source_concurrency_limit,
      COALESCE(
        account_rows.authorization_resource_owner_system_account_id,
        account_rows.authorization_instance_owner_system_account_id,
        account_rows.system_account_id
      ) AS owner_system_account_id,
      COALESCE(
        owner_system_accounts.display_name,
        owner_system_accounts.username,
        account_rows.authorization_resource_owner_system_account_id,
        account_rows.authorization_instance_owner_system_account_id,
        account_rows.system_account_id
      ) AS owner_system_account_name,
      group_bindings.system_account_id AS binding_system_account_id,
      group_bindings.group_id AS bound_group_id,
      bound_groups.name AS bound_group_name,
      group_bindings.account_authorization_id AS bound_group_account_authorization_id,
      group_bindings.local_priority AS bound_group_local_priority,
      group_bindings.local_super_priority_enabled AS bound_group_local_super_priority_enabled,
      group_bindings.local_fallback_enabled AS bound_group_local_fallback_enabled,
      proxy_profiles.id AS resolved_proxy_profile_id,
      proxy_profiles.name AS proxy_profile_name,
      proxy_profiles.type AS proxy_profile_type,
      proxy_profiles.enabled AS proxy_profile_enabled,
      account_rows.background_probe_enabled,
      account_rows.source_background_probe_enabled
`

// managementAccountRowsCTE 对齐 Node account_rows CTE。
// revision 38（设计 §9.11）：accounts.protocol_code / protocol_version 列已
// 退役，CTE 改由 accountidentity 派生片段投影（实例投影到来源账户连接；
// 授权实例无自身连接行）；revision 39 起账户类型维度整体退役，
// 来源连接的 type/source_type 投影列一并移除。
// provider_protocol_profile_id / source_provider_protocol_profile_id 不再恒空：
// 投影健康检查连接的 connection_preset_code（T254 与 gateway 列表同源），
// 扫描侧经 contracts.PresetProfileID 反解为历史 profile ID（未注册回落空串）。
func managementAccountRowsCTE(table func(string) string) string {
	return `
    WITH account_rows AS (
      SELECT
        accounts.id,
        accounts.config_revision,
        accounts.system_account_id,
        -- revision 45：vendor_code 列已删，provider 键水合源换 connection_driver_code
        --（CHECK 曾强制两者恒等，值恒等；网关 DTO 键契约保留）。
        COALESCE(accounts.connection_driver_code, '') AS provider_code,
        ` + accountidentity.HealthCheckPresetCodeSQL("accounts.health_check_connection_id") + ` AS provider_protocol_profile_id,
        ` + accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_code,
        ` + accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_version,
        -- revision 41 账户协议单选：protocol_face 全表非空（chat = 所选协议面，
        -- 五域 = 域名），实例行创建/迁移时已继承来源，直接读列。
        COALESCE(accounts.protocol_face, '') AS protocol_face,
        accounts.name,
        accounts.notes,
        accounts.status,
        accounts.concurrency_limit,
        accounts.priority,
        accounts.super_priority_enabled,
        accounts.fallback_enabled,
        accounts.schedulable,
        accounts.balance_query_enabled,
        accounts.balance_query_next_refresh_at,
        accounts.availability_schedule_json,
        accounts.account_expires_at,
        accounts.cooldown_until,
        accounts.last_error_code,
        accounts.last_error_message,
        accounts.last_error_trace_id,
        accounts.last_health_check_at,
        accounts.next_health_check_at,
        accounts.last_health_check_status_code,
        accounts.last_health_check_error_code,
        accounts.last_health_check_error_message,
        accounts.last_health_check_trace_id,
        accounts.cooldown_retest_last_at,
        accounts.cooldown_retest_last_status_code,
        accounts.cooldown_retest_failure_count,
        accounts.cooldown_retest_observation_started_at,
        -- v27 契约（检查模型设计 §2/§5）：health_check_model 文本列已退役，
        -- 经 health_check_supported_model_id 复合引用读支持项 upstream_model；
        -- 授权实例自身引用为 NULL，读来源账户的有效值。引用悬空投影 NULL，
        -- 由扫描侧空串承载，上层按检查模型缺失处理，不回退其他模型名。
        COALESCE(owner_check.upstream_model, source_check.upstream_model) AS health_check_model,
        accounts.health_check_endpoint_mode,
        accounts.last_used_at,
        accounts.last_health_success_at,
        accounts.health_check_failure_count,
        accounts.health_check_failure_started_at,
        accounts.stream_failure_count,
        accounts.stream_failure_window_started_at,
        accounts.created_at,
        accounts.authorization_instance_owner_system_account_id,
        accounts.authorization_instance_source_account_id,
        accounts.proxy_profile_id AS configured_proxy_profile_id,
        authorizations.id AS authorization_id,
        authorizations.status AS authorization_status,
        authorizations.expires_at AS authorization_expires_at,
        authorizations.effective_source_type AS authorization_effective_source_type,
        authorizations.effective_source_team_id AS authorization_effective_source_team_id,
        authorizations.resource_owner_system_account_id AS authorization_resource_owner_system_account_id,
        COALESCE(source_accounts.connection_driver_code, '') AS source_provider_code,
        ` + accountidentity.HealthCheckPresetCodeSQL("source_accounts.health_check_connection_id") + ` AS source_provider_protocol_profile_id,
        -- revision 38（T246 夹具清扫验证发现）：派生投影自带无行兜底
        -- 'openai'/'v1'，直连账户（LEFT JOIN source_accounts 为 NULL）会被误兜成
        -- openai 族，覆盖消费侧「source 非空才优先」的回退语义；source 行缺席
        -- 时保持 NULL，与 source_provider_code 等普通列同形状。
        CASE WHEN source_accounts.id IS NULL THEN NULL ELSE ` + accountidentity.ProtocolCodeSQL("source_accounts.id") + ` END AS source_protocol_code,
        CASE WHEN source_accounts.id IS NULL THEN NULL ELSE ` + accountidentity.ProtocolVersionSQL("source_accounts.id") + ` END AS source_protocol_version,
        source_accounts.status AS source_status,
        source_accounts.schedulable AS source_schedulable,
        source_accounts.availability_schedule_json AS source_availability_schedule_json,
        source_accounts.account_expires_at AS source_account_expires_at,
        source_accounts.cooldown_until AS source_cooldown_until,
        source_accounts.last_error_code AS source_last_error_code,
        source_accounts.last_error_message AS source_last_error_message,
        source_accounts.last_error_trace_id AS source_last_error_trace_id,
        source_accounts.cooldown_retest_last_at AS source_cooldown_retest_last_at,
        source_accounts.cooldown_retest_last_status_code AS source_cooldown_retest_last_status_code,
        source_accounts.last_health_check_at AS source_last_health_check_at,
        source_accounts.next_health_check_at AS source_next_health_check_at,
        source_accounts.last_health_check_status_code AS source_last_health_check_status_code,
        source_accounts.last_health_check_error_code AS source_last_health_check_error_code,
        source_accounts.last_health_check_error_message AS source_last_health_check_error_message,
        source_accounts.last_health_check_trace_id AS source_last_health_check_trace_id,
        source_accounts.proxy_profile_id AS source_proxy_profile_id,
        source_accounts.concurrency_limit AS source_concurrency_limit,
        accounts.proxy_pool_id AS configured_proxy_pool_id,
        source_accounts.proxy_pool_id AS source_proxy_pool_id,
        COALESCE(accounts.authorization_instance_source_account_id, accounts.id) AS proxy_lease_account_id,
        -- 有效绑定解析（代理池设计 §5.2）：source 有池用 source 池；source 有直接
        -- 代理用 source 代理；实例自身既有的池绑定任何情况下都不参与解析（即使
        -- source 行缺失或 source 无绑定）。普通账户使用自身配置。
        CASE
          WHEN source_accounts.proxy_pool_id IS NOT NULL THEN source_accounts.proxy_pool_id
          WHEN accounts.authorization_instance_source_account_id IS NOT NULL THEN NULL
          ELSE accounts.proxy_pool_id
        END AS effective_proxy_pool_id,
        CASE
          WHEN source_accounts.proxy_pool_id IS NOT NULL THEN NULL
          WHEN source_accounts.proxy_profile_id IS NOT NULL THEN source_accounts.proxy_profile_id
          ELSE accounts.proxy_profile_id
        END AS effective_proxy_profile_id,
        accounts.background_probe_enabled,
        source_accounts.background_probe_enabled AS source_background_probe_enabled
      FROM ` + table("accounts") + ` accounts
      LEFT JOIN ` + table("resource_authorizations") + ` authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      LEFT JOIN ` + table("accounts") + ` source_accounts
        ON source_accounts.id = accounts.authorization_instance_source_account_id
        AND source_accounts.deleted_at IS NULL
      LEFT JOIN ` + table("account_supported_models") + ` owner_check
        ON owner_check.account_id = accounts.id
        AND owner_check.id = accounts.health_check_supported_model_id
      LEFT JOIN ` + table("account_supported_models") + ` source_check
        ON source_check.account_id = source_accounts.id
        AND source_check.id = source_accounts.health_check_supported_model_id
      WHERE accounts.deleted_at IS NULL
        AND accounts.system_account_id = ?
        AND (
          accounts.authorization_instance_authorization_id IS NULL
          OR authorizations.status IN ('active', 'paused', 'expired')
        )
    )`
}

// proxyPoolAssignableMemberCountSQL 是池当前可分配成员数子查询（代理池设计
// §6.2/§8.5）：成员行、代理档案、池三者均 enabled 且健康不是 dead；健康 NULL
// 按 unknown 处理（可分配），不消费旧整体 test_status。
func proxyPoolAssignableMemberCountSQL(table func(string) string) string {
	return `(
        SELECT COUNT(*)
        FROM ` + table("proxy_pool_members") + ` assignable_members
        JOIN ` + table("proxy_profiles") + ` assignable_profiles
          ON assignable_profiles.id = assignable_members.proxy_profile_id
        JOIN ` + table("proxy_pools") + ` assignable_pools
          ON assignable_pools.id = assignable_members.pool_id
        WHERE assignable_members.pool_id = account_rows.effective_proxy_pool_id
          AND assignable_members.enabled = TRUE
          AND assignable_profiles.enabled = TRUE
          AND assignable_pools.enabled = TRUE
          AND COALESCE(assignable_profiles.pool_health_status, 'unknown') <> 'dead'
          AND assignable_profiles.pool_health_failure_streak < 3
      )`
}

// managementPageSQL 组装完整列表行查询（PG 用 LATERAL 选绑定）。
//
// 池绑定面（代理池设计 §5.2/§8.5）：直接代理 join 改用
// effective_proxy_profile_id（source 覆盖后），池/租约/成员/租约成员档案按
// effective pool + 租约键（source account 优先）join，可分配数走子查询。
func (l *ProjectionItemLoader) managementPageSQL(idCount int) string {
	table := func(name string) string {
		return "juhe_business." + name
	}
	groupBindingsJoin := `LEFT JOIN LATERAL (
      SELECT
        group_accounts.system_account_id,
        group_accounts.group_id,
        group_accounts.account_authorization_id,
        group_accounts.local_priority,
        group_accounts.local_super_priority_enabled,
        group_accounts.local_fallback_enabled
      FROM ` + table("group_accounts") + ` group_accounts
      WHERE group_accounts.account_id = account_rows.id
        AND group_accounts.system_account_id = account_rows.system_account_id
        AND group_accounts.enabled = 1
      ORDER BY group_accounts.updated_at DESC, group_accounts.group_id ASC, group_accounts.account_id ASC
      LIMIT 1
    ) group_bindings ON true`
	return managementAccountRowsCTE(table) + `
    SELECT ` + managementRowColumns + `,
      account_rows.effective_proxy_pool_id,
      proxy_pools.name AS proxy_pool_name,
      proxy_pools.enabled AS proxy_pool_enabled,
      ` + proxyPoolAssignableMemberCountSQL(table) + ` AS proxy_pool_assignable_member_count,
      lease.proxy_profile_id AS lease_member_profile_id,
      lease_profile.name AS lease_member_profile_name,
      lease_profile.type AS lease_member_profile_type,
      lease_profile.enabled AS lease_member_profile_enabled,
      lease_member.enabled AS lease_member_enabled,
      lease_profile.pool_health_status AS lease_member_pool_health_status,
      lease_profile.pool_health_failure_streak AS lease_member_pool_health_streak
    FROM account_rows
    ` + groupBindingsJoin + `
    LEFT JOIN ` + table("groups") + ` bound_groups
      ON bound_groups.id = group_bindings.group_id
    LEFT JOIN ` + table("system_accounts") + ` system_accounts
      ON system_accounts.id = account_rows.system_account_id
    LEFT JOIN ` + table("system_accounts") + ` owner_system_accounts
      ON owner_system_accounts.id = COALESCE(
        account_rows.authorization_resource_owner_system_account_id,
        account_rows.authorization_instance_owner_system_account_id,
        account_rows.system_account_id
      )
    LEFT JOIN ` + table("proxy_profiles") + ` proxy_profiles
      ON proxy_profiles.id = account_rows.effective_proxy_profile_id
    LEFT JOIN ` + table("proxy_pools") + ` proxy_pools
      ON proxy_pools.id = account_rows.effective_proxy_pool_id
    LEFT JOIN ` + table("account_proxy_leases") + ` lease
      ON lease.account_id = account_rows.proxy_lease_account_id
      AND lease.pool_id = account_rows.effective_proxy_pool_id
    LEFT JOIN ` + table("proxy_pool_members") + ` lease_member
      ON lease_member.pool_id = lease.pool_id
      AND lease_member.proxy_profile_id = lease.proxy_profile_id
    LEFT JOIN ` + table("proxy_profiles") + ` lease_profile
      ON lease_profile.id = lease.proxy_profile_id
    LEFT JOIN ` + table("vendors") + ` vendors
      ON vendors.code = account_rows.provider_code
    WHERE account_rows.id IN (` + placeholdersFor(idCount) + `)
    ORDER BY
      CASE WHEN account_rows.authorization_id IS NOT NULL
        THEN COALESCE(group_bindings.local_priority, account_rows.priority)
        ELSE account_rows.priority END ASC,
      account_rows.created_at ASC,
      account_rows.id ASC`
}

// loadManagementPage 拉取可见范围行（Node listAccountManagementItemsPageDirect
// 的 worker 消费面：ids 过滤、无 keyword/其他过滤器）。
func (l *ProjectionItemLoader) loadManagementPage(ctx context.Context, viewer string, ids []string) (*managementPage, error) {
	query := l.managementPageSQL(len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, viewer)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &managementPage{rows: []managementRow{}}
	for rows.Next() {
		row, scanErr := scanManagementRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		page.rows = append(page.rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, convertScanError(err)
	}
	// Node takePageRows：请求 pageSize=len(ids)，越界 id 静默缺失；
	// service 层对缺失 id 抛错（缺行 → loadItems 错误 → 释放重放）。
	return page, nil
}

func scanManagementRow(rows *sql.Rows) (managementRow, error) {
	var row managementRow
	err := rows.Scan(
		&row.id,
		&row.configRevision,
		&row.systemAccountID,
		&row.providerCode,
		&row.providerName,
		&row.providerProtocolProfileID,
		&row.protocolCode,
		&row.protocolVersion,
		&row.protocolFace,
		&row.name,
		&row.notes,
		&row.concurrencyLimit,
		&row.priority,
		&row.superPriorityEnabled,
		&row.fallbackEnabled,
		&row.status,
		&row.schedulable,
		&row.balanceQueryEnabled,
		&row.balanceQueryNextRefreshAt,
		&row.availabilityScheduleJSON,
		&row.accountExpiresAt,
		&row.cooldownUntil,
		&row.lastErrorCode,
		&row.lastErrorMessage,
		&row.lastHealthCheckAt,
		&row.nextHealthCheckAt,
		&row.lastHealthCheckStatusCode,
		&row.lastHealthCheckErrorCode,
		&row.lastHealthCheckErrorMessage,
		&row.lastHealthCheckTraceID,
		&row.healthCheckModel,
		&row.healthCheckEndpointMode,
		&row.lastUsedAt,
		&row.authorizationInstanceOwnerID,
		&row.authorizationInstanceSourceID,
		&row.configuredProxyProfileID,
		&row.authorizationID,
		&row.authorizationStatus,
		&row.authorizationExpiresAt,
		&row.authorizationEffectiveSourceType,
		&row.authorizationEffectiveSourceTeamID,
		&row.authorizationResourceOwnerID,
		&row.sourceProviderCode,
		&row.sourceProviderProfileID,
		&row.sourceProtocolCode,
		&row.sourceProtocolVersion,
		&row.sourceStatus,
		&row.sourceSchedulable,
		&row.sourceAvailabilityScheduleJSON,
		&row.sourceAccountExpiresAt,
		&row.sourceCooldownUntil,
		&row.sourceLastErrorCode,
		&row.sourceLastErrorMessage,
		&row.sourceLastErrorTraceID,
		&row.sourceCooldownRetestLastAt,
		&row.sourceCooldownRetestLastStatusCode,
		&row.sourceLastHealthCheckAt,
		&row.sourceNextHealthCheckAt,
		&row.sourceLastHealthCheckStatusCode,
		&row.sourceLastHealthCheckErrorCode,
		&row.sourceLastHealthCheckErrorMessage,
		&row.sourceLastHealthCheckTraceID,
		&row.sourceProxyProfileID,
		&row.sourceConcurrencyLimit,
		&row.ownerSystemAccountID,
		&row.ownerSystemAccountName,
		&row.bindingSystemAccountID,
		&row.boundGroupID,
		&row.boundGroupName,
		&row.boundGroupAccountAuthorizationID,
		&row.boundGroupLocalPriority,
		&row.boundGroupLocalSuperPriorityEnabled,
		&row.boundGroupLocalFallbackEnabled,
		&row.resolvedProxyProfileID,
		&row.proxyProfileName,
		&row.proxyProfileType,
		&row.proxyProfileEnabled,
		&row.backgroundProbeEnabled,
		&row.sourceBackgroundProbeEnabled,
		&row.effectiveProxyPoolID,
		&row.proxyPoolName,
		&row.proxyPoolEnabled,
		&row.proxyPoolAssignableMemberCount,
		&row.leaseMemberProfileID,
		&row.leaseMemberProfileName,
		&row.leaseMemberProfileType,
		&row.leaseMemberProfileEnabled,
		&row.leaseMemberEnabled,
		&row.leaseMemberPoolHealthStatus,
		&row.leaseMemberPoolHealthStreak,
	)
	if err != nil {
		return row, err
	}
	// 投影列携带健康检查连接的 connection_preset_code（见
	// managementAccountRowsCTE 注释），此处经 registry 反解为历史 profile ID；
	// 未注册 preset / 连接行缺失回落空串，与 gateway 列表 T254 同语义。
	if profileID, ok := contracts.PresetProfileID(row.providerProtocolProfileID); ok {
		row.providerProtocolProfileID = profileID
	} else {
		row.providerProtocolProfileID = ""
	}
	if profileID, ok := contracts.PresetProfileID(row.sourceProviderProfileID.String); ok {
		row.sourceProviderProfileID = sql.NullString{String: profileID, Valid: true}
	} else {
		row.sourceProviderProfileID = sql.NullString{}
	}
	return row, nil
}

// ---- base item 映射（accountManagementListItemFromRow）----

// buildBasePayload 把列表行映射为 AccountManagementListBaseItem 的 JSON 形状
// （role='user'：includeSystemAccountFields=false，无
// systemAccountId/systemAccountName；canAccessAll=false，
// proxyProfileErrorMessage 恒省略）。Node undefined 字段不写入。
func buildBasePayload(row managementRow, tags []map[string]any, lock *accountLockView) map[string]any {
	authorized := row.authorizationID.Valid && strings.TrimSpace(row.authorizationID.String) != ""
	providerCode := row.providerCode
	profileID := row.providerProtocolProfileID
	protocolCode := row.protocolCode
	protocolVersion := row.protocolVersion
	concurrencyLimit := numberValue(row.concurrencyLimit)
	if authorized {
		if row.sourceProviderCode.Valid && row.sourceProviderCode.String != "" {
			providerCode = row.sourceProviderCode.String
		}
		if row.sourceProviderProfileID.Valid && row.sourceProviderProfileID.String != "" {
			profileID = row.sourceProviderProfileID.String
		}
		if row.sourceProtocolCode.Valid && row.sourceProtocolCode.String != "" {
			protocolCode = row.sourceProtocolCode.String
		}
		if row.sourceProtocolVersion.Valid && row.sourceProtocolVersion.String != "" {
			protocolVersion = row.sourceProtocolVersion.String
		}
		if row.sourceConcurrencyLimit != nil {
			concurrencyLimit = numberValue(row.sourceConcurrencyLimit)
		}
	}
	// client_compatibility 物理列随供应商解耦退役（设计 §2.1/§8.11）：配置值
	// 恒 nil，兼容键全量由派生函数回退（gpt+openai 协议 → codex_responses，
	// 其余 openai_standard）。
	compatibility := normalizeOpenAIAccountClientCompatibility(
		providerCode,
		nil,
		protocolCode, protocolVersion, profileID,
	)
	payload := map[string]any{
		"id":                        row.id,
		"configRevision":            nullInt64Number(row.configRevision, 1),
		"ownerSystemAccountId":      row.ownerSystemAccountID,
		"providerCode":              providerCode,
		"providerProtocolProfileId": profileID,
		"protocolCode":              protocolCode,
		"protocolVersion":           protocolVersion,
		"name":                      row.name,
		"concurrencyLimit":          concurrencyLimit,
		"clientCompatibility":       compatibility,
		"tags":                      tags,
		"healthCheckModel":          strings.TrimSpace(row.healthCheckModel),
		"healthCheckEndpointMode":   row.healthCheckEndpointMode,
		"protocolFace":              row.protocolFace,
		"accessType":                accessTypeOf(authorized),
		"permissions":               permissionsOf(authorized),
	}
	// providerName?: string（网关 DTO 为 *string + omitempty）：provider 键空串
	// 的 generic_http 账户没有厂商行，LEFT JOIN 结果为 NULL，载荷必须省略该键
	//（此前恒写 string 会因 Scan NULL 失败使整个投影批次重放）。
	if row.providerName.Valid && row.providerName.String != "" {
		payload["providerName"] = row.providerName.String
	}
	// notes?: string | null → undefined 省略。
	if row.notes.Valid && row.notes.String != "" {
		payload["notes"] = row.notes.String
	}
	if row.ownerSystemAccountName.Valid && row.ownerSystemAccountName.String != "" {
		payload["ownerSystemAccountName"] = row.ownerSystemAccountName.String
	}
	// priority/super/fallback：authorized 行取 group local 值。
	if authorized {
		payload["priority"] = numberValue(coalesceAny(row.boundGroupLocalPriority, row.priority))
		payload["superPriorityEnabled"] = booleanValue(row.boundGroupLocalSuperPriorityEnabled)
		payload["fallbackEnabled"] = booleanValue(row.boundGroupLocalFallbackEnabled)
	} else {
		payload["priority"] = numberValue(row.priority)
		payload["superPriorityEnabled"] = booleanValue(row.superPriorityEnabled)
		payload["fallbackEnabled"] = booleanValue(row.fallbackEnabled)
	}
	// 代理目标判别（代理池设计 §5.2/§8.5）：池绑定写 proxyPool*/proxyMember*
	// 字段族；直接代理保持现有 proxyProfile* 行为并补 proxyTargetType="profile"；
	// 无池无直接代理时不写 proxyTargetType。池绑定时下方 direct 展示列经
	// effective NULL join 天然缺省，proxyUnavailable 因有效 profile 为空恒
	// false，不可用标记由池分支负责。
	if poolID := effectiveProxyPoolID(row); poolID != "" {
		applyProxyPoolPayload(payload, row, poolID)
	} else if proxyProfileID := resolvedProxyProfileID(row, authorized); proxyProfileID != "" {
		payload["proxyTargetType"] = "profile"
		payload["proxyProfileId"] = proxyProfileID
	}
	if row.proxyProfileName.Valid && row.proxyProfileName.String != "" {
		payload["proxyProfileName"] = row.proxyProfileName.String
	}
	if proxyType := proxyProfileType(row.proxyProfileType); proxyType != "" {
		payload["proxyProfileType"] = proxyType
	}
	if row.proxyProfileEnabled != nil {
		payload["proxyProfileEnabled"] = booleanValue(row.proxyProfileEnabled)
	}
	proxyUnavailable := proxyUnavailable(row, authorized)
	if proxyUnavailable {
		payload["proxyProfileUnavailable"] = true
		// proxyProfileErrorMessage 仅 canAccessAll 行携带（role='user' 无）。
	}
	if schedule := parseScheduleText(row.availabilityScheduleJSON.String, row.availabilityScheduleJSON.Valid); schedule != nil {
		payload["availabilitySchedule"] = schedule
	}
	if row.boundGroupID.Valid && row.boundGroupID.String != "" {
		payload["boundGroupId"] = row.boundGroupID.String
	}
	if row.boundGroupName.Valid && row.boundGroupName.String != "" {
		payload["boundGroupName"] = row.boundGroupName.String
	}
	if groupBindStatus := groupBindStatusOf(row); groupBindStatus != "" {
		payload["groupBindStatus"] = groupBindStatus
	}
	if authorized && row.boundGroupID.Valid && row.boundGroupID.String != "" &&
		row.bindingSystemAccountID.Valid && row.bindingSystemAccountID.String != "" {
		payload["bindingSystemAccountId"] = row.bindingSystemAccountID.String
	}
	if authorized && row.authorizationID.Valid {
		payload["accountAuthorizationId"] = row.authorizationID.String
	}
	if row.authorizationInstanceSourceID.Valid && row.authorizationInstanceSourceID.String != "" {
		payload["authorizationInstanceSourceAccountId"] = row.authorizationInstanceSourceID.String
	}
	if lock != nil {
		payload["lockEnabled"] = lock.enabled
		if lock.lockState != "" {
			payload["lockState"] = lock.lockState
		}
		if lock.lockDeathTimeoutSeconds != nil {
			payload["lockDeathTimeoutSeconds"] = *lock.lockDeathTimeoutSeconds
		}
		if lock.lockRetryIntervalSeconds != nil {
			payload["lockRetryIntervalSeconds"] = *lock.lockRetryIntervalSeconds
		}
	}
	// backgroundProbeEnabled：手动模式标记的数据源（总开关设计 §9）。实例行
	// 取来源账户值（授权行展示跟随来源语义，两列本就由 W1 同步，此处投影
	// 仍按行型取数以保证来源直改时的瞬时一致）。
	backgroundProbeEnabled := row.backgroundProbeEnabled
	if authorized && row.sourceBackgroundProbeEnabled != nil {
		backgroundProbeEnabled = row.sourceBackgroundProbeEnabled
	}
	payload["backgroundProbeEnabled"] = booleanValue(backgroundProbeEnabled)
	return payload
}

// effectiveProxyPoolID 返回行上解析出的有效池绑定（代理池设计 §5.2，SQL 侧
// effective_proxy_pool_id）；空串表示非池绑定（直接代理或无代理）。
func effectiveProxyPoolID(row managementRow) string {
	if row.effectiveProxyPoolID.Valid && row.effectiveProxyPoolID.String != "" {
		return row.effectiveProxyPoolID.String
	}
	return ""
}

// applyProxyPoolPayload 写入池绑定账户的 §8.5 字段族：proxyTargetType/proxyPool*
// 恒写（池绑定时）；proxyMember* 仅当前租约存在时写；proxyPoolAssignableMemberCount
// 恒写用于区分“待分配/待切换/无可用成员”；proxyProfileUnavailable 与
// proxyProfileErrorMessage 按池可用性状态写（无租约且存在可分配成员时为
// “待分配”，必须保持不可用标记缺省）。
func applyProxyPoolPayload(payload map[string]any, row managementRow, poolID string) {
	payload["proxyTargetType"] = "pool"
	payload["proxyPoolId"] = poolID
	if row.proxyPoolName.Valid && row.proxyPoolName.String != "" {
		payload["proxyPoolName"] = row.proxyPoolName.String
	}
	if row.proxyPoolEnabled != nil {
		payload["proxyPoolEnabled"] = booleanValue(row.proxyPoolEnabled)
	}
	payload["proxyPoolAssignableMemberCount"] = nullInt64Number(row.proxyPoolAssignableMemberCount, 0)
	if row.leaseMemberProfileID.Valid && row.leaseMemberProfileID.String != "" {
		payload["proxyMemberProfileId"] = row.leaseMemberProfileID.String
		if row.leaseMemberProfileName.Valid && row.leaseMemberProfileName.String != "" {
			payload["proxyMemberProfileName"] = row.leaseMemberProfileName.String
		}
		if memberType := proxyProfileType(row.leaseMemberProfileType); memberType != "" {
			payload["proxyMemberProfileType"] = memberType
		}
		if row.leaseMemberProfileEnabled != nil {
			payload["proxyMemberProfileEnabled"] = booleanValue(row.leaseMemberProfileEnabled)
		}
	}
	poolStatus := proxyPoolAvailability(row)
	if poolStatus.unavailable {
		payload["proxyProfileUnavailable"] = true
		payload["proxyProfileErrorMessage"] = poolStatus.message
	}
}

// proxyPoolAvailabilityStatus 是池绑定有效目标的可用性判定结果。
type proxyPoolAvailabilityStatus struct {
	unavailable bool
	message     string
}

// proxyPoolAvailability 按代理池设计 §8.5 区分池级不可用状态并给出对应文案：
// 池停用 → “已停用”；无任何可分配成员 → “无可用成员”；已有租约但成员不可分配
// （成员行/代理档案停用或健康 dead，§6.2）→ “当前成员不可用，将在下次请求
// 重新分配”。无租约且存在可分配成员时为待分配，不可用为 false。
func proxyPoolAvailability(row managementRow) proxyPoolAvailabilityStatus {
	poolEnabled := row.proxyPoolEnabled != nil && booleanValue(row.proxyPoolEnabled)
	assignableCount := int(nullInt64Number(row.proxyPoolAssignableMemberCount, 0))
	hasLease := row.leaseMemberProfileID.Valid && row.leaseMemberProfileID.String != ""
	memberUnavailable := hasLease &&
		(row.leaseMemberEnabled == nil || !booleanValue(row.leaseMemberEnabled) ||
			row.leaseMemberProfileEnabled == nil || !booleanValue(row.leaseMemberProfileEnabled) ||
			row.leaseMemberPoolHealthStreak.Valid && row.leaseMemberPoolHealthStreak.Int64 >= 3 ||
			strings.TrimSpace(row.leaseMemberPoolHealthStatus.String) == "dead")
	label := "代理池"
	if row.proxyPoolName.Valid && strings.TrimSpace(row.proxyPoolName.String) != "" {
		label = "代理池「" + strings.TrimSpace(row.proxyPoolName.String) + "」"
	}
	switch {
	case !poolEnabled:
		return proxyPoolAvailabilityStatus{unavailable: true, message: label + "已停用"}
	case assignableCount == 0:
		return proxyPoolAvailabilityStatus{unavailable: true, message: label + "无可用成员"}
	case memberUnavailable:
		return proxyPoolAvailabilityStatus{unavailable: true, message: label + "当前成员不可用，将在下次请求重新分配"}
	}
	return proxyPoolAvailabilityStatus{}
}

func resolvedProxyProfileID(row managementRow, authorized bool) string {
	// 池绑定时直接代理配置不参与有效目标（代理池设计 §5.2）：proxyProfileId
	// 只写直接代理有效 profile，池绑定一律不写。
	if effectiveProxyPoolID(row) != "" {
		return ""
	}
	if authorized {
		if row.sourceProxyProfileID.Valid && row.sourceProxyProfileID.String != "" {
			return row.sourceProxyProfileID.String
		}
		// source 无池无直接代理时回落到实例自身的直接代理绑定（§5.2），
		// 实例自身的池绑定已在 effectiveProxyPoolID 处排除。
		if row.configuredProxyProfileID.Valid && row.configuredProxyProfileID.String != "" {
			return row.configuredProxyProfileID.String
		}
		return ""
	}
	if row.configuredProxyProfileID.Valid && row.configuredProxyProfileID.String != "" {
		return row.configuredProxyProfileID.String
	}
	return ""
}

func proxyUnavailable(row managementRow, authorized bool) bool {
	proxyProfileID := resolvedProxyProfileID(row, authorized)
	if proxyProfileID == "" {
		return false
	}
	if !row.resolvedProxyProfileID.Valid || row.resolvedProxyProfileID.String == "" {
		return true
	}
	return !booleanValue(row.proxyProfileEnabled)
}

func proxyProfileType(value sql.NullString) string {
	switch value.String {
	case "http", "https", "socks5", "socks5h":
		return value.String
	}
	return ""
}

func accessTypeOf(authorized bool) string {
	if authorized {
		return "authorized"
	}
	return "owner"
}

// permissionsOf 投影管理列表权限位。canReturnAuthorization 已随 revision 33
// 归还退役删除（接收方终止使用走授权方停用）。
func permissionsOf(authorized bool) map[string]any {
	if authorized {
		return map[string]any{
			"canUse":             true,
			"canEdit":            false,
			"canDelete":          false,
			"canAuthorize":       false,
			"canViewCredentials": false,
			"canLock":            true,
		}
	}
	return map[string]any{
		"canUse":             true,
		"canEdit":            true,
		"canDelete":          true,
		"canAuthorize":       true,
		"canViewCredentials": true,
		"canLock":            true,
	}
}

func groupBindStatusOf(row managementRow) string {
	if !row.boundGroupID.Valid || row.boundGroupID.String == "" {
		return ""
	}
	if row.bindingSystemAccountID.String != row.systemAccountID {
		return ""
	}
	if row.boundGroupAccountAuthorizationID.String != row.authorizationID.String {
		return "authorization_unavailable"
	}
	return "bound"
}

func parseScheduleText(raw string, valid bool) map[string]any {
	if !valid || raw == "" {
		return nil
	}
	schedule, err := accountops.ParseScheduleJSON(raw)
	if err != nil {
		return nil
	}
	return schedulePayload(schedule)
}

// schedulePayload 把规范化后的计划文档序列化为 payload 形状（Node
// parseAccountAvailabilityScheduleJson 输出对象等价）。
func schedulePayload(schedule *accountops.AvailabilitySchedule) map[string]any {
	if schedule == nil {
		return nil
	}
	encoded, err := json.Marshal(schedule)
	if err != nil {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return nil
	}
	return payload
}

// normalizeOpenAIAccountClientCompatibility 对齐 Node 同名函数
// （domain/account-client-compatibility.ts）：gpt vendor + openai 协议 profile
// 时沿用配置并回退 codex_responses；其余一律 openai_standard。OAuth 账户形态
// 已退场，原 oauth 固定 codex_responses 分支删除（PLAN-20261130T030430596Z）。
func normalizeOpenAIAccountClientCompatibility(providerCode string, configured any, protocolCode, protocolVersion, profileID string) string {
	if normalizeProviderToken(providerCode) == "gpt" && isOpenAIProtocolProfile(protocolCode, protocolVersion) {
		if text, ok := configured.(string); ok && isValidClientCompatibility(text) {
			return text
		}
		return "codex_responses"
	}
	return "openai_standard"
}

func isOpenAIProtocolProfile(protocolCode, protocolVersion string) bool {
	return normalizeProviderToken(protocolCode) == "openai" && normalizeProviderToken(protocolVersion) == "v1"
}

func isValidClientCompatibility(value string) bool {
	switch value {
	case "openai_standard", "codex_responses", "anthropic_native", "claude_code":
		return true
	}
	return false
}

// ---- 锁状态（listAccountLockStatesAsync + DEAD_CONFIRMED 恢复写）----

type accountLockView struct {
	enabled                  bool
	lockState                string
	lockDeathTimeoutSeconds  *int
	lockRetryIntervalSeconds *int
}

// loadAccountLockViews 对齐 listAccountLockStatesAsync：逐 id 查询（含
// active+schedulable 账户的 DEAD_CONFIRMED → LOCKED_IDLE 恢复写，与 Node
// findAccountLockStateAsync 相同的 generation 围栏）。
func (l *ProjectionItemLoader) loadAccountLockViews(ctx context.Context, accountIDs []string) (map[string]*accountLockView, error) {
	output := map[string]*accountLockView{}
	for _, id := range accountIDs {
		lock, recovered, err := l.loadAccountLockView(ctx, id)
		if err != nil {
			return nil, err
		}
		_ = recovered
		if lock != nil {
			output[id] = lock
		}
	}
	return output, nil
}

func (l *ProjectionItemLoader) loadAccountLockView(ctx context.Context, accountID string) (*accountLockView, bool, error) {
	const columns = `enabled, lock_state, lock_death_timeout_seconds, lock_retry_interval_seconds, generation`
	row := l.db.QueryRowContext(ctx, `SELECT `+columns+` FROM `+l.table("account_lock_states")+` WHERE account_id = ?`, accountID)
	var (
		enabled       any
		lockState     string
		deathTimeout  sql.NullInt64
		retryInterval sql.NullInt64
		generation    sql.NullInt64
	)
	if err := row.Scan(&enabled, &lockState, &deathTimeout, &retryInterval, &generation); err != nil {
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, err
	}
	view := &accountLockView{
		enabled:                  booleanValue(enabled),
		lockState:                lockState,
		lockDeathTimeoutSeconds:  nullableInt(deathTimeout),
		lockRetryIntervalSeconds: nullableInt(retryInterval),
	}
	if !view.enabled || lockState != "DEAD_CONFIRMED" {
		return view, false, nil
	}
	// Node recovery：账户 active 且 schedulable 时回写 LOCKED_IDLE。
	var (
		status      string
		schedulable any
	)
	accountRow := l.db.QueryRowContext(ctx,
		`SELECT status, schedulable FROM `+l.table("accounts")+` WHERE id = ? AND deleted_at IS NULL`, accountID)
	if err := accountRow.Scan(&status, &schedulable); err != nil {
		if err == sql.ErrNoRows {
			return view, false, nil
		}
		return nil, false, err
	}
	if status != "active" || !booleanValue(schedulable) {
		return view, false, nil
	}
	result, err := l.db.ExecContext(ctx, `
      UPDATE `+l.table("account_lock_states")+`
      SET lock_state = 'LOCKED_IDLE', incident_id = NULL, incident_started_at = NULL, deadline_at = NULL,
          original_status = NULL, provenance = NULL, next_retry_at_ms = NULL, lease_id = NULL,
          lease_until_ms = NULL, updated_at = ?
      WHERE account_id = ? AND lock_state = 'DEAD_CONFIRMED' AND generation = ?`,
		timeParamText(l.now().UTC()), accountID, generation.Int64)
	if err != nil {
		return nil, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if changed == 1 {
		view.lockState = "LOCKED_IDLE"
		return view, true, nil
	}
	// generation 已变：重读一次（Node findAccountLockStateAsync 重入）。
	return l.loadAccountLockView(ctx, accountID)
}

func nullableInt(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	converted := int(value.Int64)
	return &converted
}

// loadAccountTags 对齐 loadAccountTagsByAccountIdsAsync（PG/SQLite 同 SQL，
// order name ASC, id ASC）。行形状经 accountTagSummaryFromRow 输出完整
// AccountTagSummary JSON（id/name/accountCount/createdAt/updatedAt）；SELECT
// 与 Node 一致载入五列（id, system_account_id, name, created_at, updated_at），
// system_account_id 仅随行载入不进输出（Node 同）。
//
// D4 登记（常驻审查第五轮）已清偿：本查询曾只物化 {id,name} 子集，现按
// 归档 account-tags.repository.ts 补齐五列与完整 AccountTagSummary 形状。
// account_count 不在该查询 SELECT 内，accountTagSummaryFromRow 的
// Number(row.account_count ?? 0) 恒为 0，故 accountCount 恒写 0。
func (l *ProjectionItemLoader) loadAccountTags(ctx context.Context, accountIDs []string) (map[string][]map[string]any, error) {
	output := map[string][]map[string]any{}
	if len(accountIDs) == 0 {
		return output, nil
	}
	args := make([]any, 0, len(accountIDs))
	for _, id := range accountIDs {
		args = append(args, id)
	}
	query := `
      SELECT account_tag_bindings.account_id,
        account_tags.id, account_tags.system_account_id, account_tags.name,
        account_tags.created_at, account_tags.updated_at
      FROM ` + l.table("account_tag_bindings") + ` account_tag_bindings
      INNER JOIN ` + l.table("account_tags") + ` account_tags
        ON account_tags.id = account_tag_bindings.tag_id
      WHERE account_tag_bindings.account_id IN (` + placeholdersFor(len(accountIDs)) + `)
      ORDER BY account_tags.name ASC, account_tags.id ASC`
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, tagID, tagSystemAccountID, tagName, createdAt, updatedAt string
		if err := rows.Scan(&accountID, &tagID, &tagSystemAccountID, &tagName, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		output[accountID] = append(output[accountID], map[string]any{
			"id":           tagID,
			"name":         tagName,
			"accountCount": 0,
			"createdAt":    createdAt,
			"updatedAt":    updatedAt,
		})
	}
	return output, rows.Err()
}

func (l *ProjectionItemLoader) table(name string) string {
	return "juhe_business." + name
}

// normalizeProviderToken 对齐 normalizeProviderToken（provider/protocol 小写
// 归一；原 listavailability_sources.go 定义，随 apiKeyRuntime 汇总段退役迁入
// 本文件的消费点旁）。
func normalizeProviderToken(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
