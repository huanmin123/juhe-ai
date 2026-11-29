package accountstransfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// M09 export slice: the POST /accounts/export family ported from
// backend/src/modules/accounts/account-export.routes.ts,
// account-export-request.ts and account-export.service.ts. Export documents
// are the native import protocol (juhe-ai-account-import v2，自定义模型与模型
// 映射设计 §11.5：supportedModels {model, matchMode} + targetSupportedModel；
// 读取侧兼容 v1); credentials are included for exportable owner accounts
// exactly like Node (the document is the sanctioned credential portability
// surface).

const (
	AccountImportProtocolType = "juhe-ai-account-import"
	// AccountImportProtocolVersion 自 v2 起（自定义模型与模型映射设计 §11.5 +
	// AI账户导入协议）：supportedModels 为 {model, matchMode} 对象数组、映射
	// 目标统一 targetSupportedModel 支持项名字；读取侧同时接受 version 1
	// （字符串支持项逐项 exact + 遗留映射键按支持项名字解析）。
	AccountImportProtocolVersion = 2
	AccountExportMaxAccounts     = 500
	AccountExportListPageSize    = 200
)

// ExportProxy mirrors AccountExportProxy.
type ExportProxy struct {
	Ref         string  `json:"ref"`
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	Host        string  `json:"host"`
	Port        int     `json:"port"`
	Username    *string `json:"username,omitempty"`
	Password    *string `json:"password,omitempty"`
	Description *string `json:"description,omitempty"`
	Enabled     bool    `json:"enabled"`
}

// ExportConnection 是导出文档的 §8 连接 wire 行（连接只写 connectionPresetCode，
// 不导出 account_connections.id；导入时服务端重新生成内部 ID）。
type ExportConnection struct {
	ConnectionPresetCode string `json:"connectionPresetCode"`
	// ProtocolSurfaceCode 纯媒体连接导出 null（§8：纯媒体为 null）。
	ProtocolSurfaceCode *string `json:"protocolSurfaceCode"`
	BaseURL             string  `json:"baseUrl"`
	// EndpointModes 仅对话域连接持有（上游接口能力设计 §3：五域退役后连接行
	// 无 modes 行）；空集省略键，导入解析对缺键放行、分域校验。
	EndpointModes []string `json:"endpointModes,omitempty"`
	Enabled       bool     `json:"enabled"`
}

// ExportAccount mirrors AccountExportAccount.
type ExportAccount struct {
	Ref                       string  `json:"ref"`
	Name                      string  `json:"name"`
	ProviderCode              string  `json:"providerCode"`
	ProviderProtocolProfileID *string `json:"providerProtocolProfileId,omitempty"`
	Type                      string  `json:"type"`
	Status                    string  `json:"status"`
	GroupID                   *string `json:"groupId,omitempty"`
	GroupName                 *string `json:"groupName,omitempty"`
	ProxyRef                  *string `json:"proxyRef,omitempty"`
	// ProxyPoolRef 是代理池绑定的 wire 字段（代理池设计 §8.4）：绑池账户写
	// "proxy-pool-<id>"，与 ProxyRef 互斥；池明细在顶层 proxyPools 段。
	ProxyPoolRef     *string `json:"proxyPoolRef,omitempty"`
	ConcurrencyLimit *int    `json:"concurrencyLimit,omitempty"`
	// RPMLimit 是每分钟请求上限的 wire 字段（AI账户每分钟请求上限设计 §6.4）：
	// 仅 >0 时输出，缺省落 0（导入侧），旧版导入包兼容规则与 BackgroundProbe
	// 开关一致按发布说明处理。
	RPMLimit             *int  `json:"rpmLimit,omitempty"`
	Priority             *int  `json:"priority,omitempty"`
	SuperPriorityEnabled *bool `json:"superPriorityEnabled,omitempty"`
	FallbackEnabled      *bool `json:"fallbackEnabled,omitempty"`
	// SupportedModels 是 v2 支持项对象数组（{model, matchMode}，§11.5）；
	// matchMode 恒输出（exact/prefix），目录外名字原样导出（目录不是门禁 §3）。
	SupportedModels                 []accountscore.SupportedModelInput `json:"supportedModels,omitempty"`
	HealthCheckModel                *string                            `json:"healthCheckModel,omitempty"`
	HealthCheckEndpointMode         string                             `json:"healthCheckEndpointMode"`
	HealthCheckConnectionPresetCode *string                            `json:"healthCheckConnectionPresetCode,omitempty"`
	Connections                     []ExportConnection                 `json:"connections,omitempty"`
	// BackgroundProbeEnabled 是后台自动探测总开关的 wire 字段（总开关设计 §2/
	// §8）：仅显式关闭时导出（false），开启或缺省省略与旧版导入包兼容（旧版
	// 未知字段拒绝，见发布说明）。
	BackgroundProbeEnabled                     *bool                              `json:"backgroundProbeEnabled,omitempty"`
	TemporaryUnavailableContinuousProbeEnabled *bool                              `json:"temporaryUnavailableContinuousProbeEnabled,omitempty"`
	ModelMappings                              []accountscore.ModelMapping        `json:"modelMappings,omitempty"`
	Tags                                       []string                           `json:"tags,omitempty"`
	AccountExpiresAt                           *string                            `json:"accountExpiresAt,omitempty"`
	AvailabilitySchedule                       *accountscore.AvailabilitySchedule `json:"availabilitySchedule,omitempty"`
	Credentials                                accountscore.Credentials           `json:"credentials"`
	Notes                                      *string                            `json:"notes,omitempty"`
}

// ExportProxyPoolMember 是导出池明细的成员引用（代理池设计 §8.4）：成员用
// proxyProfileId（不导出成员密码；成员代理明细随账户 proxyRef 段或缺失时
// 目标环境按已存在代理解析）。
type ExportProxyPoolMember struct {
	ProxyProfileID string `json:"proxyProfileId"`
	Enabled        bool   `json:"enabled"`
}

// ExportProxyPool 是顶层 proxyPools 段条目（§8.4）：池名/策略/成员引用，
// 供文档可读性与一致性校验；第一版导入不据此创建池。
type ExportProxyPool struct {
	Ref      string                  `json:"ref"`
	Name     string                  `json:"name"`
	Strategy string                  `json:"strategy"`
	Enabled  bool                    `json:"enabled"`
	Members  []ExportProxyPoolMember `json:"members"`
}

// ExportDocument mirrors AccountExportDocument.
type ExportDocument struct {
	Type       string            `json:"type"`
	Version    int               `json:"version"`
	Proxies    []ExportProxy     `json:"proxies,omitempty"`
	ProxyPools []ExportProxyPool `json:"proxyPools,omitempty"`
	Accounts   []ExportAccount   `json:"accounts"`
}

// ExportSummary mirrors the result summary block.
type ExportSummary struct {
	Accounts        int   `json:"accounts"`
	Proxies         int   `json:"proxies"`
	ProxyPools      int   `json:"proxyPools"`
	SkippedAccounts int   `json:"skippedAccounts"`
	MatchedAccounts *int  `json:"matchedAccounts,omitempty"`
	Truncated       *bool `json:"truncated,omitempty"`
}

// ExportResult mirrors AccountExportResult.
type ExportResult struct {
	Document ExportDocument `json:"document"`
	Summary  ExportSummary  `json:"summary"`
}

// ExportOptions carries the normalized id selection plus the filter-match
// bookkeeping (matchedAccounts flows into the summary + log).
type ExportOptions struct {
	AccountIDs      []string
	MatchedAccounts *int
}

var apiKeyExportCredentialKeys = []string{
	"api_key", "api_keys", "api_key_strategy", "api_key_weights", "base_url",
	"supported_endpoint_modes", "service_tier_override", "reasoning_effort_override",
	"error_handling_rules", "response_inspection_rules", "quota_recovery_policy",
}

var oauthExportCredentialKeys = []string{
	"refresh_token", "access_token", "expires_at", "client_id", "id_token", "base_url",
	"supported_endpoint_modes", "service_tier_override", "reasoning_effort_override",
	"account_id", "email", "chatgpt_user_id", "plan_type",
	"error_handling_rules", "response_inspection_rules", "quota_recovery_policy",
}

// ExportAccounts mirrors exportAccountsAsImportDocumentAsync: the requested
// ids resolve to scope-visible owner rows in request order, skipped rows are
// counted, and proxy references are materialized once per profile.
func (s *Service) ExportAccounts(ctx context.Context, options ExportOptions, access accountscore.AccessScope) (*ExportResult, error) {
	ctx = accountscore.EnsureCtx(ctx)
	ids := NormalizeExportAccountIDs(options.AccountIDs)
	rows, err := s.loadExportRows(ctx, ids, access)
	if err != nil {
		return nil, err
	}
	byID := map[string]*ExportAccountRow{}
	for index := range rows {
		byID[rows[index].id] = &rows[index]
	}
	ordered := make([]*ExportAccountRow, 0, len(ids))
	for _, id := range ids {
		if row := byID[id]; row != nil {
			ordered = append(ordered, row)
		}
	}
	if len(ordered) == 0 {
		return nil, &accountscore.ValidationError{Message: "没有可导出的自有 AI 账户"}
	}

	result := &ExportResult{}
	result.Document.Type = AccountImportProtocolType
	result.Document.Version = AccountImportProtocolVersion
	result.Document.Accounts = []ExportAccount{}
	proxyRefs := map[string]string{}
	poolRefs := map[string]bool{}
	for _, row := range ordered {
		exported, err := s.buildExportAccount(ctx, row, proxyRefs, poolRefs,
			&result.Document.Proxies, &result.Document.ProxyPools)
		if err != nil {
			return nil, err
		}
		result.Document.Accounts = append(result.Document.Accounts, exported)
	}
	result.Summary.Accounts = len(result.Document.Accounts)
	result.Summary.Proxies = len(result.Document.Proxies)
	result.Summary.ProxyPools = len(result.Document.ProxyPools)
	result.Summary.SkippedAccounts = len(ids) - len(result.Document.Accounts)
	if result.Summary.SkippedAccounts < 0 {
		result.Summary.SkippedAccounts = 0
	}
	result.Summary.MatchedAccounts = options.MatchedAccounts
	return result, nil
}

func NormalizeExportAccountIDs(values []string) []string {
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
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExportAccountRow is the per-account projection the export needs.
type ExportAccountRow struct {
	id                        string
	providerCode              string
	providerProtocolProfileID string
	name                      string
	notes                     sql.NullString
	accountType               string
	Status                    string
	Schedulable               bool
	credentialsEncrypted      string
	healthCheckModel          string
	healthCheckEndpointMode   string
	proxyProfileID            sql.NullString
	proxyPoolID               sql.NullString
	availabilitySchedule      sql.NullString
	accountExpiresAt          sql.NullString
	concurrencyLimit          int
	rpmLimit                  int
	priority                  int
	superPriorityEnabled      bool
	fallbackEnabled           bool
	backgroundProbeEnabled    bool
	continuousProbeEnabled    bool
	boundGroupID              sql.NullString
	boundGroupName            sql.NullString
	// currentHealthCheckPreset 是档案身份投影 T254 的派生输入：导出协议要求
	// providerProtocolProfileId round-trip，值由健康检查连接 preset 经 registry
	// 派生，不在 accounts 行持久化。
	currentHealthCheckPreset string
}

// loadExportRows mirrors findAccountSummaryAsync + isExportableOwnerAccount:
// scope-checked non-authorization rows only; authorization instances are
// silently skipped (counted as skippedAccounts).
func (s *Service) loadExportRows(ctx context.Context, ids []string, access accountscore.AccessScope) ([]ExportAccountRow, error) {
	if len(ids) == 0 {
		return nil, &accountscore.ValidationError{Message: "请选择要导出的 AI 账户"}
	}
	if len(ids) > AccountExportMaxAccounts {
		return nil, &accountscore.ValidationError{Message: fmt.Sprintf("单次最多导出 %d 个 AI 账户", AccountExportMaxAccounts)}
	}
	scopeClause := ""
	args := accountscore.AnySlice(ids)
	if scoped := access.ManageableID(); scoped != "" {
		scopeClause = " AND accounts.system_account_id = ?"
		args = append(args, scoped)
	}
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT accounts.id, COALESCE(accounts.vendor_code, '') AS provider_code,
			'' AS provider_protocol_profile_id, accounts.name, accounts.notes, accounts.account_type,
			accounts.status, accounts.schedulable, accounts.credentials_encrypted,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.store.Table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.health_check_endpoint_mode, accounts.proxy_profile_id,
			accounts.proxy_pool_id,
			accounts.availability_schedule_json, accounts.account_expires_at, accounts.concurrency_limit,
			accounts.rpm_limit,
			accounts.priority, accounts.super_priority_enabled, accounts.fallback_enabled,
			accounts.background_probe_enabled,
			accounts.temporary_unavailable_continuous_probe_enabled,
			accounts.authorization_instance_authorization_id, accounts.authorization_instance_source_account_id,
			group_bindings.group_id AS bound_group_id, bound_groups.name AS bound_group_name,
			COALESCE((SELECT export_profile_connection.connection_preset_code
				FROM `+s.store.Table("account_connections")+` export_profile_connection
				WHERE export_profile_connection.id = accounts.health_check_connection_id), '') AS current_health_check_preset
		FROM `+s.store.Table("accounts")+` accounts
		LEFT JOIN `+s.store.Table("group_accounts")+` group_bindings
			ON group_bindings.account_id = accounts.id
			AND group_bindings.system_account_id = accounts.system_account_id
			AND group_bindings.enabled = 1
		LEFT JOIN `+s.store.Table("groups")+` bound_groups ON bound_groups.id = group_bindings.group_id
		WHERE accounts.id IN (`+accountscore.Placeholders(len(ids))+`)
			AND accounts.deleted_at IS NULL`+scopeClause+`
		ORDER BY accounts.id ASC`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportAccountRow{}
	for rows.Next() {
		var row ExportAccountRow
		var schedulable, superPriority, fallback, backgroundProbe, continuousProbe int64
		var authorizationID, sourceAccountID sql.NullString
		if err := rows.Scan(&row.id, &row.providerCode, &row.providerProtocolProfileID, &row.name,
			&row.notes, &row.accountType, &row.Status, &schedulable, &row.credentialsEncrypted,
			&row.healthCheckModel, &row.healthCheckEndpointMode, &row.proxyProfileID,
			&row.proxyPoolID,
			&row.availabilitySchedule, &row.accountExpiresAt, &row.concurrencyLimit,
			&row.rpmLimit,
			&row.priority, &superPriority, &fallback, &backgroundProbe, &continuousProbe,
			&authorizationID, &sourceAccountID, &row.boundGroupID, &row.boundGroupName,
			&row.currentHealthCheckPreset); err != nil {
			return nil, err
		}
		if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
			row.providerProtocolProfileID = profileID
		}
		// isExportableOwnerAccount: authorization instances never export.
		if authorizationID.Valid && authorizationID.String != "" {
			continue
		}
		if sourceAccountID.Valid && sourceAccountID.String != "" {
			continue
		}
		row.Schedulable = schedulable == 1
		row.superPriorityEnabled = superPriority == 1
		row.fallbackEnabled = fallback == 1
		row.backgroundProbeEnabled = backgroundProbe == 1
		row.continuousProbeEnabled = continuousProbe == 1
		out = append(out, row)
	}
	return out, rows.Err()
}

// buildExportAccount mirrors buildExportAccount + exportAccount's proxy-ref
// materialization（含代理池引用，代理池设计 §8.4）：绑池账户写
// proxyPoolRef="proxy-pool-<id>" 并把池明细去重收集到顶层 proxyPools 段。
func (s *Service) buildExportAccount(ctx context.Context, row *ExportAccountRow, proxyRefs map[string]string, poolRefs map[string]bool, proxies *[]ExportProxy, pools *[]ExportProxyPool) (ExportAccount, error) {
	status := ExportAccountStatus(row)
	exported := ExportAccount{
		Ref:                       row.id,
		Name:                      row.name,
		ProviderCode:              row.providerCode,
		ProviderProtocolProfileID: StrPtrOrNil(row.providerProtocolProfileID),
		Type:                      row.accountType,
		Status:                    status,
		HealthCheckEndpointMode:   row.healthCheckEndpointMode,
	}
	credentials := accountscore.Credentials{}
	if strings.TrimSpace(row.credentialsEncrypted) != "" {
		if err := accountscore.DecryptJSON(s.store.Secret(), row.credentialsEncrypted, &credentials); err != nil {
			return ExportAccount{}, err
		}
	}
	exported.Credentials = ExportCredentials(row.accountType, credentials)
	if row.boundGroupName.Valid && row.boundGroupName.String != "" {
		exported.GroupName = &row.boundGroupName.String
	} else if row.boundGroupID.Valid && row.boundGroupID.String != "" {
		exported.GroupID = &row.boundGroupID.String
	}
	if row.proxyProfileID.Valid && row.proxyProfileID.String != "" {
		if ref, err := s.exportProxyRef(ctx, row.proxyProfileID.String, proxyRefs, proxies); err != nil {
			return ExportAccount{}, err
		} else if ref != nil {
			exported.ProxyRef = ref
		}
	}
	// 代理池绑定（代理池设计 §8.4）：proxyPoolRef 与 ProxyRef 互斥（行级
	// CHECK 至多一个非空）；池明细按池 ID 去重收集一次。
	if row.proxyPoolID.Valid && row.proxyPoolID.String != "" {
		poolID := row.proxyPoolID.String
		ref := "proxy-pool-" + poolID
		exported.ProxyPoolRef = &ref
		if !poolRefs[poolID] {
			pool, err := s.exportProxyPool(ctx, poolID)
			if err != nil {
				return ExportAccount{}, err
			}
			if pool != nil {
				poolRefs[poolID] = true
				*pools = append(*pools, *pool)
			}
		}
	}
	if row.concurrencyLimit > 0 {
		limit := row.concurrencyLimit
		exported.ConcurrencyLimit = &limit
	}
	// rpmLimit 仅在 >0 时输出（设计 §6.4，与 concurrencyLimit 同省略规则）。
	if row.rpmLimit > 0 {
		limit := row.rpmLimit
		exported.RPMLimit = &limit
	}
	if row.priority >= 0 {
		priority := row.priority
		exported.Priority = &priority
	}
	if status == "active" {
		if row.superPriorityEnabled {
			exported.SuperPriorityEnabled = BoolPtr(true)
		}
		if row.fallbackEnabled {
			exported.FallbackEnabled = BoolPtr(true)
		}
	}
	// 支持项 v27 导出（设计 §11.5）：account_supported_models.upstream_model +
	// match_mode 自声明集合（目录不是门禁 §3，不再 JOIN models），目录外名字
	// 原样导出。
	models := []accountscore.SupportedModelInput{}
	modelRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT upstream_model, match_mode FROM `+s.store.Table("account_supported_models")+`
		WHERE account_id = ? ORDER BY upstream_model ASC`), row.id)
	if err != nil {
		return ExportAccount{}, err
	}
	for modelRows.Next() {
		var item accountscore.SupportedModelInput
		if err := modelRows.Scan(&item.Model, &item.MatchMode); err != nil {
			modelRows.Close()
			return ExportAccount{}, err
		}
		models = append(models, item)
	}
	modelRows.Close()
	if err := modelRows.Err(); err != nil {
		return ExportAccount{}, err
	}
	if len(models) > 0 {
		exported.SupportedModels = models
	}
	if trimmed := strings.TrimSpace(row.healthCheckModel); trimmed != "" {
		exported.HealthCheckModel = &trimmed
	}
	// B1 断点批（设计 §8 wire schema）：连接集合与健康检查连接 preset 只写
	// 账户内自然键（preset code），不导出 account_connections.id。
	connections, healthPreset, err := s.exportAccountConnections(ctx, row.id)
	if err != nil {
		return ExportAccount{}, err
	}
	if len(connections) > 0 {
		exported.Connections = connections
	}
	if trimmed := strings.TrimSpace(healthPreset); trimmed != "" {
		exported.HealthCheckConnectionPresetCode = &trimmed
	}
	if !row.backgroundProbeEnabled {
		exported.BackgroundProbeEnabled = BoolPtr(false)
	}
	if !row.continuousProbeEnabled {
		exported.TemporaryUnavailableContinuousProbeEnabled = BoolPtr(false)
	}
	mappings, err := s.LoadBatchModelMappings(ctx, s.store.DB(), []string{row.id})
	if err != nil {
		return ExportAccount{}, err
	}
	if list := mappings[row.id]; len(list) > 0 {
		exported.ModelMappings = list
	}
	tagNames, err := s.exportTagNames(ctx, row.id)
	if err != nil {
		return ExportAccount{}, err
	}
	if len(tagNames) > 0 {
		exported.Tags = tagNames
	}
	if row.accountExpiresAt.Valid && row.accountExpiresAt.String != "" {
		text := row.accountExpiresAt.String
		exported.AccountExpiresAt = &text
	}
	if schedule, err := s.deps.ParseScheduleJSON(row.availabilitySchedule.String); err == nil && schedule != nil {
		exported.AvailabilitySchedule = schedule
	}
	exported.Notes = accountscore.NullPtrString(row.notes)
	return exported, nil
}

// exportAccountConnections 读取账户连接行（§8 wire 投影）与健康检查连接
// preset（行内反解），供导出文档携带。
func (s *Service) exportAccountConnections(ctx context.Context, accountID string) ([]ExportConnection, string, error) {
	connectionRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT connection_preset_code, protocol_surface_code, base_url, enabled
		FROM `+s.store.Table("account_connections")+` WHERE account_id = ? ORDER BY connection_preset_code`), accountID)
	if err != nil {
		return nil, "", err
	}
	presets := []string{}
	baseURLs := map[string]string{}
	surfaces := map[string]sql.NullString{}
	enabled := map[string]int64{}
	for connectionRows.Next() {
		var preset, baseURL string
		var surface sql.NullString
		var enabledFlag int64
		if err := connectionRows.Scan(&preset, &surface, &baseURL, &enabledFlag); err != nil {
			connectionRows.Close()
			return nil, "", err
		}
		presets = append(presets, preset)
		baseURLs[preset] = baseURL
		surfaces[preset] = surface
		enabled[preset] = enabledFlag
	}
	if err := connectionRows.Err(); err != nil {
		return nil, "", err
	}
	connectionRows.Close()
	modesByPreset := map[string][]string{}
	modeRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT account_connections.connection_preset_code, account_endpoint_modes.endpoint_mode
		FROM `+s.store.Table("account_endpoint_modes")+` account_endpoint_modes
		INNER JOIN `+s.store.Table("account_connections")+` account_connections
			ON account_connections.id = account_endpoint_modes.connection_id
		WHERE account_connections.account_id = ?
		ORDER BY account_connections.connection_preset_code, account_endpoint_modes.endpoint_mode`), accountID)
	if err != nil {
		return nil, "", err
	}
	defer modeRows.Close()
	for modeRows.Next() {
		var preset, mode string
		if err := modeRows.Scan(&preset, &mode); err != nil {
			return nil, "", err
		}
		modesByPreset[preset] = append(modesByPreset[preset], mode)
	}
	if err := modeRows.Err(); err != nil {
		return nil, "", err
	}
	connections := []ExportConnection{}
	for _, preset := range presets {
		connection := ExportConnection{
			ConnectionPresetCode: preset,
			BaseURL:              baseURLs[preset],
			EndpointModes:        append([]string(nil), modesByPreset[preset]...),
			Enabled:              enabled[preset] == 1,
		}
		if surfaces[preset].Valid && surfaces[preset].String != "" {
			surface := surfaces[preset].String
			connection.ProtocolSurfaceCode = &surface
		}
		connections = append(connections, connection)
	}
	var healthPreset string
	if err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT account_connections.connection_preset_code
		FROM `+s.store.Table("accounts")+` accounts
		INNER JOIN `+s.store.Table("account_connections")+` account_connections
			ON account_connections.id = accounts.health_check_connection_id
		WHERE accounts.id = ?`), accountID).Scan(&healthPreset); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			healthPreset = ""
		} else {
			return nil, "", err
		}
	}
	return connections, healthPreset, nil
}

func (s *Service) exportTagNames(ctx context.Context, accountID string) ([]string, error) {
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT account_tags.name
		FROM `+s.store.Table("account_tag_bindings")+` account_tag_bindings
		INNER JOIN `+s.store.Table("account_tags")+` account_tags
			ON account_tags.id = account_tag_bindings.tag_id
		WHERE account_tag_bindings.account_id = ?
		ORDER BY account_tags.name ASC, account_tags.id ASC`), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names, rows.Err()
}

// ExportAccountStatus mirrors ExportAccountStatus. 时间计划闸门与账户状态解耦
// （设计 §5.4）：导出以 status 为准，时段外账户（active + gate=0）仍导出
// active——计划只限制可用时段，不改变账户的管理状态。
func ExportAccountStatus(row *ExportAccountRow) string {
	if row.Status == "pending_test" {
		return "pending_test"
	}
	if row.Status == "active" {
		return "active"
	}
	return "disabled"
}

// ExportCredentials mirrors ExportCredentials: the credential whitelist per
// account type with only present, defined keys.
func ExportCredentials(accountType string, credentials accountscore.Credentials) accountscore.Credentials {
	keys := OrderedKeys(credentials)
	switch accountType {
	case "api_key":
		keys = apiKeyExportCredentialKeys
	case "oauth":
		keys = oauthExportCredentialKeys
	}
	out := accountscore.Credentials{}
	for _, key := range keys {
		if value, ok := credentials[key]; ok && value != nil {
			out[key] = value
		}
	}
	return out
}

// OrderedKeys keeps map iteration deterministic for the "other types" branch.
// （原为 accountscore.Credentials 方法；accountscore.Credentials 阶段 0 起为 accountscore 类型别名，
// 方法无法留在根包，改为自由函数。）
func OrderedKeys(c accountscore.Credentials) []string {
	keys := make([]string, 0, len(c))
	for key := range c {
		keys = append(keys, key)
	}
	accountscore.SortStrings(keys)
	return keys
}

// exportProxyPool 是顶层 proxyPools 段的池明细收集器（代理池设计 §8.4）：
// 池名/策略/启用 + 成员引用（成员用 proxyProfileId，不重复导出成员密码；
// 成员代理明细由账户 proxyRef 段承载）。池行缺失返回 nil（FK 保证存在，
// 兜底静默跳过）。
func (s *Service) exportProxyPool(ctx context.Context, poolID string) (*ExportProxyPool, error) {
	var pool struct {
		name     string
		strategy string
		enabled  bool
	}
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT name, strategy, enabled
		FROM `+s.store.Table("proxy_pools")+` WHERE id = ? LIMIT 1`), poolID).
		Scan(&pool.name, &pool.strategy, &pool.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	memberRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT proxy_pool_members.proxy_profile_id,
			proxy_pool_members.enabled, proxy_profiles.enabled
		FROM `+s.store.Table("proxy_pool_members")+` proxy_pool_members
		INNER JOIN `+s.store.Table("proxy_profiles")+` proxy_profiles
			ON proxy_profiles.id = proxy_pool_members.proxy_profile_id
		WHERE proxy_pool_members.pool_id = ?
		ORDER BY proxy_pool_members.priority ASC, proxy_pool_members.proxy_profile_id ASC`), poolID)
	if err != nil {
		return nil, err
	}
	defer memberRows.Close()
	members := []ExportProxyPoolMember{}
	for memberRows.Next() {
		var profileID string
		var memberEnabled, profileEnabled bool
		if err := memberRows.Scan(&profileID, &memberEnabled, &profileEnabled); err != nil {
			return nil, err
		}
		members = append(members, ExportProxyPoolMember{ProxyProfileID: profileID, Enabled: memberEnabled && profileEnabled})
	}
	if err := memberRows.Err(); err != nil {
		return nil, err
	}
	return &ExportProxyPool{
		Ref:      "proxy-pool-" + poolID,
		Name:     pool.name,
		Strategy: pool.strategy,
		Enabled:  pool.enabled,
		Members:  members,
	}, nil
}

// exportProxyRef mirrors exportProxyRef: one shared ref per enabled profile.
func (s *Service) exportProxyRef(ctx context.Context, proxyProfileID string, proxyRefs map[string]string, proxies *[]ExportProxy) (*string, error) {
	if existing, ok := proxyRefs[proxyProfileID]; ok {
		return &existing, nil
	}
	var row struct {
		name        string
		proxyType   string
		host        string
		port        int
		username    sql.NullString
		password    sql.NullString
		description sql.NullString
		// proxy_profiles.enabled 在 PostgreSQL 为 boolean，扫描目标用 bool
		// 对齐驱动类型。
		enabled bool
	}
	err := s.store.DB().QueryRowContext(ctx, s.store.Bind(`SELECT name, type, host, port, username, password_encrypted,
			description, enabled FROM `+s.store.Table("proxy_profiles")+` WHERE id = ? LIMIT 1`), proxyProfileID).
		Scan(&row.name, &row.proxyType, &row.host, &row.port, &row.username, &row.password,
			&row.description, &row.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !row.enabled {
		return nil, nil
	}
	ref := "proxy-" + proxyProfileID
	proxy := ExportProxy{
		Ref: ref, Name: row.name, Type: row.proxyType, Host: row.host, Port: row.port,
		Username: accountscore.NullPtrString(row.username), Description: accountscore.NullPtrString(row.description),
		Enabled: true,
	}
	if row.password.Valid && strings.TrimSpace(row.password.String) != "" {
		var secret accountscore.Credentials
		if err := accountscore.DecryptJSON(s.store.Secret(), row.password.String, &secret); err == nil {
			if password, ok := secret["password"].(string); ok && password != "" {
				proxy.Password = &password
			}
		}
	}
	proxyRefs[proxyProfileID] = ref
	*proxies = append(*proxies, proxy)
	return &ref, nil
}

func StrPtrOrNil(value string) *string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// ExportBody is the parsed POST /accounts/export request (either shape).
type ExportBody struct {
	ByIDs      bool
	AccountIDs []string
	Filters    map[string]any
}

// parseExportBody parses the POST /accounts/export request body with the
// accountExportRequestSchema union contract: strict {accountIds} or strict
// {filters}; a body carrying both keys fails both strict branches and renders
// the shared 400 (the registered deferral is closed).
func ParseExportBody(body map[string]any) (ExportBody, bool) {
	for key := range body {
		switch key {
		case "accountIds", "filters":
		default:
			return ExportBody{}, false
		}
	}
	_, hasAccountIDs := body["accountIds"]
	_, hasFilters := body["filters"]
	if hasAccountIDs && hasFilters {
		// accountExportByIdsRequestSchema / accountExportByFiltersRequestSchema
		// are both .strict(): a body with both keys matches neither branch.
		return ExportBody{}, false
	}
	if raw, ok := body["accountIds"]; ok && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return ExportBody{}, false
		}
		if len(list) < 1 || len(list) > AccountExportMaxAccounts {
			return ExportBody{}, false
		}
		ids := []string{}
		for _, item := range list {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return ExportBody{}, false
			}
			ids = append(ids, text)
		}
		return ExportBody{ByIDs: true, AccountIDs: ids}, true
	}
	rawFilters, ok := body["filters"].(map[string]any)
	if !ok {
		return ExportBody{}, false
	}
	allowed := map[string]bool{
		"sorts": true, "keyword": true, "providerCode": true, "groupId": true,
		"tagIds": true, "type": true, "status": true, "schedulable": true,
		// M2 域过滤：前端按域上送 filters.domain（与列表 domain 参数同词表）。
		"domain": true,
	}
	for key := range rawFilters {
		if !allowed[key] {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["keyword"]; ok && text != nil {
		if _, ok := text.(string); !ok {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["domain"]; ok && text != nil {
		value, ok := text.(string)
		if !ok {
			return ExportBody{}, false
		}
		// 与列表 domain 过滤同一严格语义：空串/all 之外的越界值直接拒绝，
		// 不让导出静默退化成全量。
		if trimmed := strings.TrimSpace(value); trimmed != "" && trimmed != "all" {
			if _, ok := accountscore.NormalizeAccountCapabilityDomain(trimmed); !ok {
				return ExportBody{}, false
			}
		}
	}
	if text, ok := rawFilters["providerCode"]; ok && text != nil {
		if _, ok := text.(string); !ok {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["groupId"]; ok && text != nil {
		if _, ok := text.(string); !ok {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["type"]; ok && text != nil {
		if _, ok := text.(string); !ok {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["schedulable"]; ok && text != nil {
		value, _ := text.(string)
		switch value {
		case "all", "enabled", "disabled", "cooling", "":
		default:
			return ExportBody{}, false
		}
	}
	return ExportBody{Filters: rawFilters}, true
}

// ExportFiltersOptions mirrors accountExportListOptions: the filter subset the
// shared management list already implements.
func (s *Service) ExportFiltersOptions(filters map[string]any, page int) accountscore.ListOptions {
	text := func(key string) string {
		if value, ok := filters[key].(string); ok {
			return strings.TrimSpace(value)
		}
		return ""
	}
	allText := func(key string) string {
		value := text(key)
		if value != "" && value != "all" {
			return value
		}
		return ""
	}
	options := accountscore.ListOptions{
		Page:         page,
		PageSize:     AccountExportListPageSize,
		Keyword:      text("keyword"),
		ProviderCode: allText("providerCode"),
		GroupID:      text("groupId"),
		Type:         allText("type"),
		Status:       s.deps.StatusQueryValue(TextValueOrJoin(filters["status"])),
		Schedulable:  s.deps.SchedulableQueryValue(TextValueOrJoin(filters["schedulable"])),
		TagIDs:       TextListOrSingle(filters["tagIds"]),
	}
	// M2 域过滤映射（filters["domain"] → ListOptions.Domain）：空/"all" = 不
	// 过滤；四枚举值原样传入（解析层已拒绝越界值）。
	if domain, ok := accountscore.NormalizeAccountCapabilityDomain(allText("domain")); ok {
		options.Domain = domain
	}
	if sorts, ok := filters["sorts"].([]any); ok {
		for _, item := range sorts {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			field, _ := record["field"].(string)
			order, _ := record["order"].(string)
			if accountscore.AccountListSortFields[field] && (order == "asc" || order == "desc") {
				options.Sorts = append(options.Sorts, accountscore.ListSort{Field: field, Order: order})
			}
		}
	}
	return options
}

func TextValueOrJoin(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []any:
		parts := []string{}
		for _, item := range typed {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, strings.TrimSpace(text))
			}
		}
		return strings.Join(parts, ",")
	default:
		return ""
	}
}

func TextListOrSingle(value any) []string {
	switch typed := value.(type) {
	case string:
		return textListQuery([]string{typed})
	case []any:
		out := []string{}
		for _, item := range typed {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	default:
		return nil
	}
}

// CollectExportIDs mirrors collectAccountExportIdsAsync: page the filtered
// list until exhausted, enforcing the 500-account export ceiling.
func (s *Service) CollectExportIDs(ctx context.Context, filters map[string]any, access accountscore.AccessScope) ([]string, error) {
	accountIDs := []string{}
	page := 1
	for {
		pageIDs, hasMore, err := s.deps.ListExportPage(ctx, access, s.ExportFiltersOptions(filters, page))
		if err != nil {
			return nil, err
		}
		accountIDs = append(accountIDs, pageIDs...)
		if len(accountIDs) > AccountExportMaxAccounts {
			return nil, &accountscore.ValidationError{Message: fmt.Sprintf("当前筛选匹配 %d 个 AI 账户，超过单次导出上限 %d 个，请先筛选或分批次导出", len(accountIDs), AccountExportMaxAccounts)}
		}
		if !hasMore {
			break
		}
		page++
	}
	return accountIDs, nil
}
