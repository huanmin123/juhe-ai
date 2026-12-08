package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
)

// M09 clone-context slice: GET /accounts/{id}/clone-context ported from
// findAccountCloneContextAsync (storage/account-interaction-context.repository.ts).
// The context carries every cloneable field plus credential *options* (counts
// and non-secret configuration only) — raw secret material (api_key values,
// tokens) is never returned.

// CloneCredentialOptions mirrors AccountCloneCredentialOptions.
type CloneCredentialOptions struct {
	APIKeyCount             *int           `json:"api_key_count,omitempty"`
	APIKeyStrategy          *string        `json:"api_key_strategy,omitempty"`
	APIKeyWeights           []int          `json:"api_key_weights,omitempty"`
	BaseURL                 *string        `json:"base_url,omitempty"`
	SupportedEndpointModes  []string       `json:"supported_endpoint_modes,omitempty"`
	TierID                  *string        `json:"tier_id,omitempty"`
	ServiceTierOverride     *string        `json:"service_tier_override,omitempty"`
	ReasoningEffortOverride *string        `json:"reasoning_effort_override,omitempty"`
	ErrorHandlingRules      []any          `json:"error_handling_rules,omitempty"`
	ResponseInspectionRules []any          `json:"response_inspection_rules,omitempty"`
	QuotaRecoveryPolicy     map[string]any `json:"quota_recovery_policy,omitempty"`
}

// CloneContext mirrors AccountCloneContext.
type CloneContext struct {
	ID             string `json:"id"`
	ConfigRevision int64  `json:"configRevision"`
	// DriverCode 是源账户连接驱动身份（账户列表模型系列筛选与 vendor_code 退役
	// 设计 §4.1：克隆上下文读通道由 providerCode 换轨 driverCode，前端
	// AccountCloneContext.driverCode 同名消费）。
	DriverCode                string `json:"driverCode"`
	ProviderProtocolProfileID string `json:"providerProtocolProfileId"`
	ProtocolCode              string `json:"protocolCode"`
	ProtocolVersion           string `json:"protocolVersion"`
	// CapabilityDomain 是源账户能力域（M2 克隆契约：正式克隆客户端按它锚定
	// 目标 capabilityDomain；服务端在创建入口断言两者一致）。
	CapabilityDomain string  `json:"capabilityDomain"`
	Name             string  `json:"name"`
	Notes            *string `json:"notes,omitempty"`
	ProtocolFamily   string  `json:"protocolFamily"`
	// ProtocolFace 是源账户协议（chat 域 = 所选协议面，五域 = 域名，恒非空）；
	// 克隆表单据此回填，与服务端「缺省继承源协议」语义同源。
	ProtocolFace string `json:"protocolFace"`
	// Protocols 是源账户支持协议集合（2026-12-02 多协议克隆契约）：由全部连接
	// modes 派生；五域返回 [域名]。克隆表单据此预填支持协议多选。
	Protocols []string `json:"protocols"`
	// TestProtocol 是源账户测试协议（账户行 protocol_face，revision 41 起恒非空）；
	// 克隆表单据此回填测试协议单选，必须 ∈ Protocols。
	TestProtocol      string                 `json:"testProtocol"`
	BaseURL           string                 `json:"baseUrl"`
	Status            string                 `json:"status"`
	CredentialOptions CloneCredentialOptions `json:"credentialOptions"`
	ConcurrencyLimit  int                    `json:"concurrencyLimit"`
	// RPMLimit 是源账户每分钟请求上限配置值（AI账户每分钟请求上限设计 §3 克隆
	// 契约）：克隆是配置复制，不复制运行态计数。
	RPMLimit             int    `json:"rpmLimit"`
	Priority             int    `json:"priority"`
	SuperPriorityEnabled bool   `json:"superPriorityEnabled"`
	FallbackEnabled      bool   `json:"fallbackEnabled"`
	ClientCompatibility  string `json:"clientCompatibility"`
	// SupportedModels 是源账户支持项集合（自定义模型与模型映射设计 §11.2 克隆
	// 预填形状：{model, matchMode} 对象数组，前端经创建载荷原样回传）。
	SupportedModels         []accountscore.SupportedModelInput `json:"supportedModels"`
	Tags                    []TagSummary                       `json:"tags"`
	HealthCheckModel        string                             `json:"healthCheckModel"`
	HealthCheckEndpointMode string                             `json:"healthCheckEndpointMode"`
	// ConnectionPresetCode 回显健康检查连接的 preset（DR-40）：providerProtocolProfileId
	// 由探针表反查，媒体 preset（ark/openspeech/minimax/qwen）不在表内会得到空串；
	// 前端用本字段经共享反查表补齐供应商身份，避免克隆媒体账户回落供应商默认档案。
	ConnectionPresetCode string         `json:"connectionPresetCode,omitempty"`
	BoundGroupID         *string        `json:"boundGroupId,omitempty"`
	BoundGroupName       *string        `json:"boundGroupName,omitempty"`
	ModelMappings        []ModelMapping `json:"modelMappings"`
	ProxyProfileID       *string        `json:"proxyProfileId,omitempty"`
	// ProxyPoolID / ProxyPoolName 是源账户代理池配置绑定与池名（代理池设计
	// §8.3 克隆契约）：克隆复制 proxyPoolId（或 proxyProfileId），不复制租约
	//（C9 A），新账户由创建事务按池策略重新分配。池名供前端克隆上下文展示。
	ProxyPoolID          *string               `json:"proxyPoolId,omitempty"`
	ProxyPoolName        *string               `json:"proxyPoolName,omitempty"`
	AvailabilitySchedule *AvailabilitySchedule `json:"availabilitySchedule,omitempty"`
	AccountExpiresAt     *string               `json:"accountExpiresAt,omitempty"`
	// BackgroundProbeEnabled 回显源账户后台自动探测总开关（总开关设计 §8 克隆
	// 语义）：克隆创建载荷缺省时由写面继承源账户值，克隆体与源账户同模式。
	BackgroundProbeEnabled                     bool           `json:"backgroundProbeEnabled"`
	TemporaryUnavailableContinuousProbeEnabled bool           `json:"temporaryUnavailableContinuousProbeEnabled"`
	BalanceQueryEnabled                        bool           `json:"balanceQueryEnabled"`
	BalanceQueryConfig                         map[string]any `json:"balanceQueryConfig,omitempty"`
}

// CloneInteractionForbiddenError mirrors AccountInteractionContextForbiddenError.
// 导出类型：oauthmgmt 托管建户克隆预检按 errors.As 类型判别（403 透出 Message），
// 不再做错误文案 Contains 匹配。
type CloneInteractionForbiddenError struct{ Message string }

func (e *CloneInteractionForbiddenError) Error() string { return e.Message }

// CloneInteractionConflictError mirrors AccountInteractionContextConflictError.
type CloneInteractionConflictError struct{}

func (e *CloneInteractionConflictError) Error() string {
	return "账户配置已发生变化，请重试"
}

// FindCloneContext mirrors findAccountCloneContextAsync: the scope-checked
// owner row plus its relations are read twice and the config_revision +
// bound-group triple must stay stable across both reads, otherwise the read
// retries once and then surfaces the conflict error. Authorization instances
// are forbidden (403 授权实例不能克隆). Returns (nil, nil) when the account is
// missing or outside the access scope (404 账户不存在).
// cloneContextBaseURL 回显克隆来源的 Base URL：通用中转账户的连接行持有
// 按协议族派生的版本根，克隆表单/创建载荷的语义是站点根（写面再派生），
// 故读面剥离 /v1、/v1beta；厂商账户原样返回版本根。
func cloneContextBaseURL(providerCode, connectionBaseURL string) string {
	trimmed := strings.TrimSpace(connectionBaseURL)
	if strings.EqualFold(strings.TrimSpace(providerCode), contracts.VendorGeneric) {
		return genericSiteRootFromConnectionBaseURL(trimmed)
	}
	return trimmed
}

func (s *Store) FindCloneContext(ctx context.Context, accountID string, access AccessScope) (*CloneContext, error) {
	ctx = ensureCtx(ctx)
	id := strings.TrimSpace(accountID)
	if id == "" {
		return nil, nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		context, retry, err := s.readCloneContextOnce(ctx, id, access)
		if err != nil {
			return nil, err
		}
		if !retry {
			return context, nil
		}
	}
	return nil, &CloneInteractionConflictError{}
}

// boundGroupProjection mirrors accountInteractionContextCloneGroupProjection:
// the enabled binding wins, then the most recent updated_at, then the id.
func (s *Store) boundGroupProjection(column string) string {
	return `(
		SELECT ` + column + `
		FROM ` + s.table("group_accounts") + ` group_accounts
		INNER JOIN ` + s.table("groups") + ` groups
			ON groups.id = group_accounts.group_id
			AND groups.system_account_id = accounts.system_account_id
		WHERE group_accounts.account_id = accounts.id
			AND group_accounts.system_account_id = accounts.system_account_id
		ORDER BY CASE WHEN group_accounts.enabled = 1 THEN 0 ELSE 1 END,
			group_accounts.updated_at DESC, group_accounts.group_id ASC
		LIMIT 1
	)`
}

func (s *Store) boundGroupBindingUpdatedAtProjection() string {
	return `(
		SELECT group_accounts.updated_at
		FROM ` + s.table("group_accounts") + ` group_accounts
		INNER JOIN ` + s.table("groups") + ` groups
			ON groups.id = group_accounts.group_id
			AND groups.system_account_id = accounts.system_account_id
		WHERE group_accounts.account_id = accounts.id
			AND group_accounts.system_account_id = accounts.system_account_id
		ORDER BY CASE WHEN group_accounts.enabled = 1 THEN 0 ELSE 1 END,
			group_accounts.updated_at DESC, group_accounts.group_id ASC
		LIMIT 1
	)`
}

func (s *Store) readCloneContextOnce(ctx context.Context, id string, access AccessScope) (*CloneContext, bool, error) {
	scopeClause := ""
	args := []any{id}
	if scoped := access.ManageableID(); scoped != "" {
		scopeClause = " AND accounts.system_account_id = ?"
		args = append(args, scoped)
	}
	var row struct {
		id                        string
		configRevision            int64
		systemAccountID           string
		providerCode              string
		providerProtocolProfileID string
		protocolCode              string
		protocolVersion           string
		name                      string
		notes                     sql.NullString
		status                    string
		credentialsEncrypted      string
		concurrencyLimit          int
		rpmLimit                  int
		priority                  int
		superPriorityEnabled      int64
		fallbackEnabled           int64
		clientCompatibility       string
		healthCheckModel          string
		healthCheckEndpointMode   string
		// 供应商解耦（设计 §9.11）：provider_protocol_profile_id 列已退役，
		// 克隆面档案由健康检查连接的 preset 确定性派生（与编辑面读侧同源）。
		healthCheckConnectionID  sql.NullString
		currentHealthCheckPreset string
		currentBaseURL           string
		proxyProfileID           sql.NullString
		proxyPoolID              sql.NullString
		proxyPoolName            sql.NullString
		availabilitySchedule     sql.NullString
		accountExpiresAt         sql.NullString
		backgroundProbeEnabled   int64
		continuousProbeEnabled   int64
		balanceQueryEnabled      int64
		balanceQueryConfigJSON   string
		authorizationID          sql.NullString
		sourceAccountID          sql.NullString
		capabilityDomain         string
		protocolFace             string
		boundGroupID             sql.NullString
		boundGroupName           sql.NullString
		boundGroupBindingUpdAt   sql.NullString
		boundGroupRecordUpdAt    sql.NullString
	}
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT accounts.id, accounts.config_revision,
			accounts.system_account_id, COALESCE(accounts.connection_driver_code, '') AS provider_code,
			'' AS provider_protocol_profile_id,
			accounts.health_check_connection_id,
			COALESCE((SELECT account_connections.connection_preset_code
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.id = accounts.health_check_connection_id), '') AS current_health_check_preset,
			COALESCE((SELECT account_connections.base_url
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.id = accounts.health_check_connection_id), '') AS current_base_url,
			`+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
			`+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version,
			accounts.capability_domain,
			COALESCE(accounts.protocol_face, ''),
			accounts.name, accounts.notes,
			accounts.status, accounts.credentials_encrypted,
			accounts.concurrency_limit,
			accounts.rpm_limit,
			accounts.priority, accounts.super_priority_enabled, accounts.fallback_enabled,
			'' AS client_compatibility,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.health_check_endpoint_mode,
			accounts.proxy_profile_id, accounts.proxy_pool_id,
			clone_pools.name AS proxy_pool_name,
			accounts.availability_schedule_json, accounts.account_expires_at,
			accounts.background_probe_enabled,
			accounts.temporary_unavailable_continuous_probe_enabled, accounts.balance_query_enabled,
			accounts.balance_query_config_json,
			accounts.authorization_instance_authorization_id, accounts.authorization_instance_source_account_id,
			`+s.boundGroupProjection("group_accounts.group_id")+` AS bound_group_id,
			`+s.boundGroupProjection("groups.name")+` AS bound_group_name,
			`+s.boundGroupBindingUpdatedAtProjection()+` AS bound_group_binding_updated_at,
			`+s.boundGroupProjection("groups.updated_at")+` AS bound_group_record_updated_at
		FROM `+s.table("accounts")+` accounts
		LEFT JOIN `+s.table("proxy_pools")+` clone_pools
			ON clone_pools.id = accounts.proxy_pool_id
		WHERE accounts.id = ?
			AND accounts.deleted_at IS NULL`+scopeClause+`
		LIMIT 1`), args...).Scan(
		&row.id, &row.configRevision, &row.systemAccountID, &row.providerCode,
		&row.providerProtocolProfileID, &row.healthCheckConnectionID, &row.currentHealthCheckPreset,
		&row.currentBaseURL,
		&row.protocolCode, &row.protocolVersion, &row.capabilityDomain,
		&row.protocolFace,
		&row.name,
		&row.notes, &row.status, &row.credentialsEncrypted,
		&row.concurrencyLimit, &row.rpmLimit,
		&row.priority, &row.superPriorityEnabled, &row.fallbackEnabled,
		&row.clientCompatibility, &row.healthCheckModel, &row.healthCheckEndpointMode,
		&row.proxyProfileID, &row.proxyPoolID, &row.proxyPoolName,
		&row.availabilitySchedule, &row.accountExpiresAt,
		&row.backgroundProbeEnabled, &row.continuousProbeEnabled, &row.balanceQueryEnabled, &row.balanceQueryConfigJSON,
		&row.authorizationID, &row.sourceAccountID, &row.boundGroupID, &row.boundGroupName,
		&row.boundGroupBindingUpdAt, &row.boundGroupRecordUpdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	// 供应商解耦（设计 §2.1/§9.11）：克隆面档案由健康检查连接 preset 派生，
	// 空 preset（无健康检查连接）保持空串，前端按不完整配置拒绝提交。
	// 映射只读 registry（14 preset 全覆盖，含纯媒体），与编辑面
	// FindEditBasicDetail（BUG-0332）同源。
	if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
		row.providerProtocolProfileID = profileID
	}
	// canManageResourceOwner: users only ever manage their own rows.
	if !access.CanAccessAll() && row.systemAccountID != access.ViewerID {
		return nil, false, nil
	}
	if row.authorizationID.Valid && row.authorizationID.String != "" ||
		row.sourceAccountID.Valid && row.sourceAccountID.String != "" {
		return nil, false, &CloneInteractionForbiddenError{Message: "授权实例不能克隆"}
	}

	// Relations: supported items, tags and mappings in the Node UNION ordering.
	// v27 形态（自定义模型与模型映射设计 §5/§6/§11）：支持项携带 {model,
	// matchMode}；映射行走 account_entry_mappings——target_supported_model_id
	// 经支持项 JOIN 反解名字（目标连接是账户唯一启用连接，不再投影）。克隆
	// 语义：读出的支持项/映射行属于源账户——克隆体写入时映射目标按克隆体
	// 自身最终支持项集合重新解析（validateAndResolveModelMappings）。
	relationRows, err := s.db.QueryContext(ctx, s.bind(`SELECT 'mapping' AS relation_kind,
			account_entry_mappings.source_model AS value_a,
			account_entry_mappings.source_endpoint_family AS value_b,
			account_supported_models.upstream_model AS value_c,
			account_entry_mappings.target_endpoint_family AS value_d,
			account_entry_mappings.enabled AS enabled,
			account_entry_mappings.source_match_mode AS value_e
		FROM `+s.table("account_entry_mappings")+` account_entry_mappings
		INNER JOIN `+s.table("account_supported_models")+` account_supported_models
			ON account_supported_models.account_id = account_entry_mappings.account_id
			AND account_supported_models.id = account_entry_mappings.target_supported_model_id
		WHERE account_entry_mappings.account_id = ?
		UNION ALL
		SELECT 'model' AS relation_kind, account_supported_models.upstream_model AS value_a,
			account_supported_models.match_mode AS value_b, NULL AS value_c, NULL AS value_d, NULL AS enabled, NULL AS value_e
		FROM `+s.table("account_supported_models")+` account_supported_models
		WHERE account_supported_models.account_id = ?
		UNION ALL
		SELECT 'tag' AS relation_kind, account_tags.id AS value_a, account_tags.name AS value_b,
			NULL AS value_c, NULL AS value_d, NULL AS enabled, NULL AS value_e
		FROM `+s.table("account_tag_bindings")+` account_tag_bindings
		INNER JOIN `+s.table("account_tags")+` account_tags
			ON account_tags.id = account_tag_bindings.tag_id
		WHERE account_tag_bindings.account_id = ?
			AND account_tag_bindings.system_account_id = ?
		ORDER BY relation_kind ASC, value_a ASC, value_b ASC`),
		row.id, row.id, row.id, row.systemAccountID)
	if err != nil {
		return nil, false, err
	}
	models := []accountscore.SupportedModelInput{}
	tags := []TagSummary{}
	mappings := []ModelMapping{}
	for relationRows.Next() {
		var kind, valueA string
		var valueB, valueC, valueD, valueE sql.NullString
		var enabled sql.NullInt64
		if err := relationRows.Scan(&kind, &valueA, &valueB, &valueC, &valueD, &enabled, &valueE); err != nil {
			relationRows.Close()
			return nil, false, err
		}
		switch kind {
		case "model":
			matchMode := valueB.String
			if strings.TrimSpace(matchMode) == "" {
				matchMode = accountscore.SupportMatchModeExact
			}
			models = append(models, accountscore.SupportedModelInput{Model: valueA, MatchMode: matchMode})
		case "tag":
			tags = append(tags, TagSummary{ID: valueA, Name: valueB.String})
		case "mapping":
			sourceMatchMode := valueE.String
			if strings.TrimSpace(sourceMatchMode) == "" {
				sourceMatchMode = accountscore.SupportMatchModeExact
			}
			mappings = append(mappings, ModelMapping{
				SourceModel:          valueA,
				SourceMatchMode:      sourceMatchMode,
				SourceEndpointFamily: valueB.String,
				TargetSupportedModel: valueC.String,
				TargetEndpointFamily: valueD.String,
				Enabled:              boolPtr(enabled.Int64 == 1),
			})
		}
	}
	relationRows.Close()
	if err := relationRows.Err(); err != nil {
		return nil, false, err
	}

	// Revision stability re-read (config_revision + bound-group triple).
	var revision struct {
		configRevision        int64
		boundGroupID          sql.NullString
		bindingUpdatedAt      sql.NullString
		boundGroupRecordUpdAt sql.NullString
	}
	err = s.db.QueryRowContext(ctx, s.bind(`SELECT accounts.config_revision,
			`+s.boundGroupProjection("group_accounts.group_id")+` AS bound_group_id,
			`+s.boundGroupBindingUpdatedAtProjection()+` AS bound_group_binding_updated_at,
			`+s.boundGroupProjection("groups.updated_at")+` AS bound_group_record_updated_at
		FROM `+s.table("accounts")+` accounts
		WHERE accounts.id = ?
			AND accounts.deleted_at IS NULL`+scopeClause+`
		LIMIT 1`), args...).Scan(
		&revision.configRevision, &revision.boundGroupID,
		&revision.bindingUpdatedAt, &revision.boundGroupRecordUpdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if revision.configRevision != row.configRevision ||
		!nullableTextEqual(nullPtrString(revision.boundGroupID), nullPtrString(row.boundGroupID)) ||
		!nullableTextEqual(nullPtrString(revision.bindingUpdatedAt), nullPtrString(row.boundGroupBindingUpdAt)) ||
		!nullableTextEqual(nullPtrString(revision.boundGroupRecordUpdAt), nullPtrString(row.boundGroupRecordUpdAt)) {
		return nil, true, nil
	}

	credentials := Credentials{}
	if strings.TrimSpace(row.credentialsEncrypted) != "" {
		if err := DecryptJSON(s.secret, row.credentialsEncrypted, &credentials); err != nil {
			return nil, false, err
		}
	}
	// 支持协议集合（多协议克隆）：连接 modes 反向投影；读取失败直接上抛，
	// 不静默降级为单协议（克隆会丢配置）。
	sourceProtocols, _, err := s.loadAccountProtocolSelection(ctx, s.db, row.id)
	if err != nil {
		return nil, false, err
	}
	context := &CloneContext{
		ID:                        row.id,
		ConfigRevision:            row.configRevision,
		DriverCode:                row.providerCode,
		ProviderProtocolProfileID: row.providerProtocolProfileID,
		ProtocolCode:              row.protocolCode,
		ProtocolVersion:           row.protocolVersion,
		CapabilityDomain:          row.capabilityDomain,
		Name:                      row.name,
		Notes:                     nullPtrString(row.notes),
		ProtocolFamily:            listProtocolFamily(row.currentHealthCheckPreset),
		ProtocolFace:              strings.TrimSpace(row.protocolFace),
		Protocols:                 sourceProtocols,
		TestProtocol:              strings.TrimSpace(row.protocolFace),
		BaseURL:                   cloneContextBaseURL(row.providerCode, row.currentBaseURL),
		Status:                    row.status,
		CredentialOptions:         projectCloneCredentialOptions(row.capabilityDomain, credentials),
		ConcurrencyLimit:          row.concurrencyLimit,
		RPMLimit:                  row.rpmLimit,
		Priority:                  row.priority,
		SuperPriorityEnabled:      row.superPriorityEnabled == 1,
		FallbackEnabled:           row.fallbackEnabled == 1,
		ClientCompatibility:       normalizeClientCompatibility(row.clientCompatibility),
		SupportedModels:           models,
		Tags:                      tags,
		HealthCheckModel:          strings.TrimSpace(row.healthCheckModel),
		HealthCheckEndpointMode:   row.healthCheckEndpointMode,
		ConnectionPresetCode:      strings.TrimSpace(row.currentHealthCheckPreset),
		BoundGroupID:              nullPtrString(row.boundGroupID),
		BoundGroupName:            nullPtrString(row.boundGroupName),
		ModelMappings:             mappings,
		ProxyProfileID:            nullPtrString(row.proxyProfileID),
		ProxyPoolID:               nullPtrString(row.proxyPoolID),
		ProxyPoolName:             nullPtrString(row.proxyPoolName),
		AccountExpiresAt:          nullPtrString(row.accountExpiresAt),
		BackgroundProbeEnabled:    row.backgroundProbeEnabled == 1,
		TemporaryUnavailableContinuousProbeEnabled: row.continuousProbeEnabled == 1,
		BalanceQueryEnabled:                        row.balanceQueryEnabled == 1,
		BalanceQueryConfig:                         parseCloneBalanceConfig(row.balanceQueryConfigJSON),
	}
	if schedule, err := ParseScheduleJSON(row.availabilitySchedule.String); err == nil {
		context.AvailabilitySchedule = schedule
	}
	return context, false, nil
}

// projectCloneCredentialOptions mirrors projectCloneCredentialOptions: counts
// and configuration survive, secret material does not. OAuth 专属字段已随
// 账户形态退场删除。
// capabilityDomain 用于五域退役分路（2026-11-21 五域退役设计 §3）：五域克隆
// 不透传 supported_endpoint_modes（凭据现值键不进克隆预填，历史残留键一并
// 忽略）；chat 保留凭据现值透传。
func projectCloneCredentialOptions(capabilityDomain string, credentials Credentials) CloneCredentialOptions {
	out := CloneCredentialOptions{}
	if count := cloneCredentialAPIKeyCount(credentials); count > 0 {
		out.APIKeyCount = &count
	}
	if strategy, ok := credentials["api_key_strategy"].(string); ok {
		switch strategy {
		case "round_robin", "weighted_round_robin", "failover":
			text := strategy
			out.APIKeyStrategy = &text
		}
	}
	if list, ok := credentials["api_key_weights"].([]any); ok {
		weights := []int{}
		for _, item := range list {
			number, ok := item.(float64)
			if !ok || number != float64(int(number)) || int(number) < 1 || int(number) > 100 {
				continue
			}
			weights = append(weights, int(number))
		}
		out.APIKeyWeights = weights
	}
	out.BaseURL = credentialTextPointer(credentials, "base_url")
	if !accountscore.EndpointModesDeclarationRetired(capabilityDomain) {
		if modes := storedEndpointModes(credentials["supported_endpoint_modes"]); len(modes) > 0 {
			out.SupportedEndpointModes = modes
		}
	}
	out.ServiceTierOverride = credentialTextPointer(credentials, "service_tier_override")
	out.ReasoningEffortOverride = credentialTextPointer(credentials, "reasoning_effort_override")
	if list, ok := credentials["error_handling_rules"].([]any); ok {
		out.ErrorHandlingRules = list
	}
	if list, ok := credentials["response_inspection_rules"].([]any); ok {
		out.ResponseInspectionRules = list
	}
	if policy, ok := credentials["quota_recovery_policy"].(map[string]any); ok {
		out.QuotaRecoveryPolicy = policy
	}
	return out
}

func cloneCredentialAPIKeyCount(credentials Credentials) int {
	if list, ok := credentials["api_keys"].([]any); ok {
		count := 0
		for _, item := range list {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				count++
			}
		}
		if count > 50 {
			return 50
		}
		return count
	}
	if text, ok := credentials["api_key"].(string); ok && strings.TrimSpace(text) != "" {
		return 1
	}
	return 0
}

func credentialTextPointer(credentials Credentials, key string) *string {
	if text, ok := credentials[key].(string); ok {
		return &text
	}
	return nil
}

// parseCloneBalanceConfig mirrors parseAccountCloneBalanceConfig: a non-empty
// stored object passes through (the write path already normalized it).
func parseCloneBalanceConfig(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil
	}
	object, ok := parsed.(map[string]any)
	if !ok || len(object) == 0 {
		return nil
	}
	return object
}
