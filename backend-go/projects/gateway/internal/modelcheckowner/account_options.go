package modelcheckowner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
)

// ModelCheckOptions returns the immutable catalog advertised by the Node
// model-check UI. It is derived from the Gateway profile catalog, not from a
// mutable database row.
func (s *BusinessTargetSource) ModelCheckOptions() ModelCheckOptions {
	models := make([]ModelCheckSupportedOption, 0, len(modelcheckprofile.SupportedModels()))
	for _, model := range modelcheckprofile.SupportedModels() {
		models = append(models, ModelCheckSupportedOption{Value: model, Label: model})
	}
	return ModelCheckOptions{
		SupportedModels: models,
		SupportedProfiles: []ModelCheckSupportedOption{
			{Value: "quick", Label: "快速检测", Description: "最多执行 2 个轻量串行探针，快速给出初步判断"},
			{Value: "full", Label: "深度检测", Description: "准确优先，执行多轮协议、行为指纹、长上下文、稳定性和可信对比探针"},
		},
		DefaultModel:   modelcheckprofile.DefaultModel,
		DefaultProfile: modelcheckprofile.DefaultProfile,
		TrustedComparison: map[string]any{
			"enabledByDefault": false,
			"available":        true,
			"message":          "可信对比默认关闭；选择一个你信任的可用同协议账户后，会额外消耗该账户额度",
		},
	}
}

// ListAccountOptions reads only accounts eligible for the requested purpose.
// A concrete tenant is required unless HTTP has already authorized an explicit
// administrator global scope. A concrete tenant's run/history additionally
// include only authorized instances whose grant and viewer binding are
// provable; Node's global scope returns owner accounts only. The query is
// bounded and excludes deleted/un-grouped accounts.
func (s *BusinessTargetSource) ListAccountOptions(ctx context.Context, options AccountOptionsQuery) ([]AccountOption, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("J3b Business account options source is not initialized")
	}
	if options.Purpose != "run" && options.Purpose != "history" && options.Purpose != "schedule" {
		return nil, fmt.Errorf("J3b account options purpose is invalid")
	}
	scope := strings.TrimSpace(options.SystemAccountID)
	if scope == "" && !options.AllSystemAccounts {
		return nil, fmt.Errorf("J3b account options systemAccountId scope is required")
	}
	if scope != "" && options.AllSystemAccounts {
		return nil, fmt.Errorf("J3b account options global scope cannot include systemAccountId")
	}
	limit := options.Limit
	if limit < 1 || limit > 50 {
		return nil, fmt.Errorf("J3b account options limit is invalid")
	}
	queryLimit := limit
	if options.AccountID == "" && (options.Purpose == "run" || options.Purpose == "history") {
		// Node applies the limit after the owner+authorized UNION. Read the
		// bounded catalog first, then merge, sort and truncate below.
		queryLimit = 50
	}
	args := make([]any, 0, 9)
	where := []string{
		"a.deleted_at IS NULL",
		"a.authorization_instance_authorization_id IS NULL",
		"a.authorization_instance_source_account_id IS NULL",
		// 设计 §8 去供应商化：档案启停门与 profile 谓词改由账户的健康检查连接
		// 承载（hc = health_check_connection_id 精确行，探针执行面同一取法）。
		"hc.enabled = " + "1",
		modelCheckProfilePredicate("a.connection_driver_code", "hc.connection_preset_code"),
	}
	if !options.AllSystemAccounts {
		where = append(where, "a.system_account_id="+s.placeholder(len(args)+1))
		args = append(args, scope)
	}
	if options.Purpose == "run" || options.Purpose == "schedule" {
		where = append(where, "a.status = 'active'", "a.schedulable = "+"1", s.accountAvailable("a"))
	}
	where = append(where, "EXISTS (SELECT 1 FROM "+s.table("group_accounts")+" ga JOIN "+s.table("groups")+" g ON g.id=ga.group_id WHERE ga.account_id=a.id AND ga.system_account_id=a.system_account_id AND ga.enabled="+"1"+" AND g.enabled="+"1"+" AND (g.system_account_id=a.system_account_id OR EXISTS (SELECT 1 FROM "+s.table("resource_authorizations")+" group_auth WHERE group_auth.resource_type='group' AND group_auth.resource_id=g.id AND group_auth.resource_owner_system_account_id=g.system_account_id AND group_auth.grantee_system_account_id=a.system_account_id AND group_auth.scope='use' AND group_auth.status='active' AND "+s.expiryAfterNow("group_auth.expires_at")+")))")
	if options.AccountID != "" {
		where = append(where, "a.id="+s.placeholder(len(args)+1))
		args = append(args, options.AccountID)
	} else {
		searchParts := make([]string, 0, 2)
		if options.Keyword != "" {
			searchParts = append(searchParts, "(LOWER(a.name) LIKE "+s.placeholder(len(args)+1)+" OR LOWER(a.id) LIKE "+s.placeholder(len(args)+2)+")")
			needle := "%" + strings.ToLower(options.Keyword) + "%"
			args = append(args, needle, needle)
		}
		if len(options.SelectedID) > 0 {
			placeholders := make([]string, len(options.SelectedID))
			for i, id := range options.SelectedID {
				placeholders[i] = s.placeholder(len(args) + i + 1)
				args = append(args, id)
			}
			searchParts = append(searchParts, "a.id IN ("+strings.Join(placeholders, ",")+")")
		}
		if len(searchParts) > 0 {
			where = append(where, "("+strings.Join(searchParts, " OR ")+")")
		}
	}
	// 设计 §8 去供应商化：账户探针身份 = (连接驱动, 健康检查连接 preset)——
	// revision 45 起 vendor_code 列已删，connection_driver_code 是唯一身份列
	// （CHECK 曾强制两者恒等，vendorCode 变量名保留）；hc 为
	// health_check_connection_id 精确行（INNER JOIN：缺连接行
	// 的账户无法被探针解析，与旧档案行缺失同样失败关闭）。
	// revision 38（设计 §9.11）：protocol 两列退役，由连接 registry surface 派生。
	query := "SELECT a.id,a.name,a.connection_driver_code," +
		accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("a")) + " AS protocol_code," +
		accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("a")) + " AS protocol_version," +
		"COALESCE(a.availability_schedule_json,''),hc.connection_preset_code FROM " + s.table("accounts") + " a JOIN " + s.table("account_connections") + " hc ON hc.account_id=a.id AND hc.id=a.health_check_connection_id WHERE " + strings.Join(where, " AND ") + " ORDER BY LOWER(a.name),a.id LIMIT " + s.placeholder(len(args)+1)
	args = append(args, queryLimit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read J3b account options: %w", err)
	}
	defer rows.Close()
	// 连接池是 MaxOpenConns(1) 的 SQLite 物理文件所有者：外层 rows 未释放时，
	// AccountID 路径的每账户嵌套查询会永远等不到连接（自死锁）。先读完收集
	// 行，显式关闭 rows 后再做富化。
	type accountOptionRow struct {
		option   AccountOption
		schedule string
	}
	candidates := make([]accountOptionRow, 0, limit)
	for rows.Next() {
		var candidate accountOptionRow
		var vendorCode, preset string
		if err := rows.Scan(&candidate.option.ID, &candidate.option.Name, &vendorCode, &candidate.option.ProtocolCode, &candidate.option.ProtocolVersion, &candidate.schedule, &preset); err != nil {
			return nil, fmt.Errorf("scan J3b account option: %w", err)
		}
		// 目录 ID 由 preset 确定性映射得出，下游（modelcheckprofile.Find）
		// 继续消费旧形状的 profile_* 值。
		_, profileID, ok := businessCheckProfile(vendorCode, preset)
		if !ok {
			continue
		}
		candidate.option.DriverCode = vendorCode
		candidate.option.ProviderProtocolProfile = profileID
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate J3b account options: %w", err)
	}
	rows.Close()
	result := make([]AccountOption, 0, limit)
	for _, candidate := range candidates {
		option := candidate.option
		if options.Purpose == "run" || options.Purpose == "schedule" {
			allowed, err := availabilityAllowedGateway(candidate.schedule, s.nowUTC())
			if err != nil {
				return nil, fmt.Errorf("evaluate J3b account option availability schedule: %w", err)
			}
			if !allowed {
				continue
			}
		}
		if options.AccountID != "" {
			models, err := s.configuredModelCheckModels(ctx, option.ID, option.ID, option.DriverCode, option.ProviderProtocolProfile)
			if err != nil {
				return nil, err
			}
			option.ModelCheckModels = models
		}
		result = append(result, option)
	}
	if !options.AllSystemAccounts && (options.Purpose == "run" || options.Purpose == "history") {
		authorizedOptions := options
		if options.AccountID == "" {
			authorizedOptions.Limit = 50
		}
		authorized, err := s.listAuthorizedAccountOptions(ctx, authorizedOptions)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]struct{}, len(result)+len(authorized))
		for _, item := range result {
			seen[item.ID] = struct{}{}
		}
		for _, item := range authorized {
			if _, exists := seen[item.ID]; exists {
				continue
			}
			result = append(result, item)
			seen[item.ID] = struct{}{}
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if strings.ToLower(result[i].Name) == strings.ToLower(result[j].Name) {
			return result[i].ID < result[j].ID
		}
		return strings.ToLower(result[i].Name) < strings.ToLower(result[j].Name)
	})
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// listAuthorizedAccountOptions mirrors the Node access query for the narrow
// model-check surface. The viewer is also the account-instance tenant in the
// current Business schema; the authorization row and viewer group binding
// provide the second, explicit grant check. Source accounts supply the
// provider/profile facts for an authorized instance.
func (s *BusinessTargetSource) listAuthorizedAccountOptions(ctx context.Context, options AccountOptionsQuery) ([]AccountOption, error) {
	scope := strings.TrimSpace(options.SystemAccountID)
	where := []string{
		"a.deleted_at IS NULL",
		"a.authorization_instance_authorization_id IS NOT NULL",
		"ra.id=a.authorization_instance_authorization_id",
		"ra.resource_type='account'",
		"ra.resource_id=source_accounts.id",
		"ra.scope='use'",
		"ra.status IN ('active','paused','expired')",
		"source_accounts.id IS NOT NULL",
		"source_accounts.deleted_at IS NULL",
		"source_accounts.system_account_id=ra.resource_owner_system_account_id",
		// 设计 §8 去供应商化：授权实例的探针身份来自物理 source 账户的
		// (连接驱动 = connection_driver_code, 健康检查连接 preset)；INNER JOIN
		// source_hc 取 health_check_connection_id 精确行，缺连接行的 source
		// 账户无法被探针解析，从选项中剔除。
		modelCheckProfilePredicate("source_accounts.connection_driver_code", "source_hc.connection_preset_code"),
		"bindings.group_id IS NOT NULL",
		"bindings.enabled=" + "1",
		"bindings.account_authorization_id=ra.id",
		"groups.enabled=" + "1",
		"(groups.system_account_id=bindings.system_account_id OR EXISTS (SELECT 1 FROM " + s.table("resource_authorizations") + " group_auth WHERE group_auth.resource_type='group' AND group_auth.resource_id=groups.id AND group_auth.resource_owner_system_account_id=groups.system_account_id AND group_auth.grantee_system_account_id=bindings.system_account_id AND group_auth.scope='use' AND group_auth.status='active' AND " + s.expiryAfterNow("group_auth.expires_at") + "))",
	}
	args := make([]any, 0, 8)
	bindingScope := "bindings.system_account_id=a.system_account_id"
	if options.AllSystemAccounts {
		where = append(where, "ra.grantee_system_account_id=a.system_account_id")
	} else {
		where = append(where,
			"a.system_account_id="+s.placeholder(len(args)+1),
			"ra.grantee_system_account_id="+s.placeholder(len(args)+2),
		)
		args = append(args, scope, scope)
	}
	if options.Purpose == "run" {
		where = append(where,
			"a.status='active'", "a.schedulable="+"1",
			"source_accounts.status='active'", "source_accounts.schedulable="+"1",
			s.accountAvailable("a"), s.accountAvailable("source_accounts"),
			s.expiryAfterNow("ra.expires_at"),
		)
	}
	if options.AccountID != "" {
		where = append(where, "a.id="+s.placeholder(len(args)+1))
		args = append(args, options.AccountID)
	} else {
		search := make([]string, 0, 2)
		if value := strings.TrimSpace(options.Keyword); value != "" {
			search = append(search, "(LOWER(COALESCE(source_accounts.name,a.name)) LIKE "+s.placeholder(len(args)+1)+" OR LOWER(a.id) LIKE "+s.placeholder(len(args)+2)+")")
			needle := "%" + strings.ToLower(value) + "%"
			args = append(args, needle, needle)
		}
		if len(options.SelectedID) > 0 {
			parts := make([]string, len(options.SelectedID))
			for i, id := range options.SelectedID {
				parts[i] = s.placeholder(len(args) + i + 1)
				args = append(args, id)
			}
			search = append(search, "a.id IN ("+strings.Join(parts, ",")+")")
		}
		if len(search) > 0 {
			where = append(where, "("+strings.Join(search, " OR ")+")")
		}
	}
	// options 投影键 driver_code（vendor_code 退役设计 §4.1，wire 键已换
	// driverCode；值 = 连接驱动，CHECK 曾强制与 vendor_code 恒等）。
	query := "SELECT options.id,options.name,options.driver_code,options.preset,options.protocol_code,options.protocol_version,options.instance_schedule,options.source_schedule,options.source_id FROM (SELECT DISTINCT a.id AS id,COALESCE(source_accounts.name,a.name) AS name,COALESCE(source_accounts.connection_driver_code,a.connection_driver_code) AS driver_code,source_hc.connection_preset_code AS preset," + accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("a")) + " AS protocol_code," + accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("a")) + " AS protocol_version,COALESCE(a.availability_schedule_json,'') AS instance_schedule,COALESCE(source_accounts.availability_schedule_json,'') AS source_schedule,source_accounts.id AS source_id FROM " + s.table("accounts") + " a JOIN " + s.table("resource_authorizations") + " ra ON ra.id=a.authorization_instance_authorization_id JOIN " + s.table("accounts") + " source_accounts ON source_accounts.id=a.authorization_instance_source_account_id JOIN " + s.table("account_connections") + " source_hc ON source_hc.account_id=source_accounts.id AND source_hc.id=source_accounts.health_check_connection_id LEFT JOIN " + s.table("group_accounts") + " bindings ON bindings.account_id=a.id AND " + bindingScope + " LEFT JOIN " + s.table("groups") + " groups ON groups.id=bindings.group_id WHERE " + strings.Join(where, " AND ") + ") AS options ORDER BY LOWER(options.name),options.id LIMIT "
	query += s.placeholder(len(args) + 1)
	args = append(args, options.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read J3b authorized account options: %w", err)
	}
	defer rows.Close()
	// 与 ListAccountOptions 同因：单连接所有者池上必须先释放外层 rows，再做
	// AccountID 路径的每账户嵌套查询。
	type authorizedOptionRow struct {
		option           AccountOption
		sourceID         string
		instanceSchedule string
		sourceSchedule   string
	}
	candidates := make([]authorizedOptionRow, 0, options.Limit)
	for rows.Next() {
		var candidate authorizedOptionRow
		var vendorCode, preset string
		if err := rows.Scan(&candidate.option.ID, &candidate.option.Name, &vendorCode, &preset, &candidate.option.ProtocolCode, &candidate.option.ProtocolVersion, &candidate.instanceSchedule, &candidate.sourceSchedule, &candidate.sourceID); err != nil {
			return nil, fmt.Errorf("scan J3b authorized account option: %w", err)
		}
		// WHERE 的 preset 谓词已保证目录内组合，这里同步映射出下游消费的
		// profile_* ID；谓词与映射同源自 map，漂移时丢弃该行（fail closed）。
		_, profileID, ok := businessCheckProfile(vendorCode, preset)
		if !ok {
			continue
		}
		candidate.option.DriverCode = vendorCode
		candidate.option.ProviderProtocolProfile = profileID
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate J3b authorized account option: %w", err)
	}
	rows.Close()
	result := make([]AccountOption, 0, options.Limit)
	for _, candidate := range candidates {
		option := candidate.option
		if options.Purpose == "run" {
			for label, raw := range map[string]string{"instance": candidate.instanceSchedule, "source": candidate.sourceSchedule} {
				allowed, err := availabilityAllowedGateway(raw, s.nowUTC())
				if err != nil {
					return nil, fmt.Errorf("evaluate J3b authorized %s account option availability schedule: %w", label, err)
				}
				if !allowed {
					option = AccountOption{}
					break
				}
			}
			if option.ID == "" {
				continue
			}
		}
		if options.AccountID != "" {
			// 支持模型读物理 source 账户；协议兼容门读授权实例账户的
			// health_check_endpoint_mode，与 run 门的 validateCredentialEndpointMode
			// （business_source.go Resolve）同源，避免 options 与执行两侧判定分歧。
			models, err := s.configuredModelCheckModels(ctx, candidate.sourceID, option.ID, option.DriverCode, option.ProviderProtocolProfile)
			if err != nil {
				return nil, err
			}
			option.ModelCheckModels = models
		}
		result = append(result, option)
	}
	return result, nil
}

// accountHealthCheckEndpointMode 读取账户健康检查形态；行缺失返回空串
// （调用方按无形态处理，保持既有的目录候选口径）。
func (s *BusinessTargetSource) accountHealthCheckEndpointMode(ctx context.Context, accountID string) (string, error) {
	var endpointMode string
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(health_check_endpoint_mode,'') FROM "+s.table("accounts")+" WHERE id="+s.placeholder(1), accountID).Scan(&endpointMode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read J3b account options endpoint mode: %w", err)
	}
	return strings.TrimSpace(endpointMode), nil
}

func (s *BusinessTargetSource) configuredModelCheckModels(ctx context.Context, accountID, endpointModeAccountID, providerCode, profileID string) ([]string, error) {
	endpointMode, err := s.accountHealthCheckEndpointMode(ctx, endpointModeAccountID)
	if err != nil {
		return nil, err
	}
	profile, ok := modelcheckprofile.FindForEndpointMode(providerCode, profileID, endpointMode)
	if !ok {
		// 目录未按协议分行的 provider（如 GLM Responses 面）保持旧档案行为。
		profile, ok = modelcheckprofile.Find(providerCode, profileID)
		if !ok {
			return []string{}, nil
		}
	}
	models := make([]string, 0, len(profile.Models))
	for _, model := range profile.Models {
		resolved, err := resolveConfiguredUpstreamModelMapping(ctx, s.db, accountID, profile, model)
		if err != nil {
			return nil, err
		}
		if resolved.UpstreamModel != "" {
			models = append(models, model)
		}
	}
	// Merge the account's protocol-compatible supported models. The catalog
	// prefix above keeps the historical order and resolution unchanged; only
	// account rows outside the catalog are appended (deduplicated, sorted).
	extra, err := s.accountSupportedCheckModels(ctx, accountID, endpointMode, profile)
	if err != nil {
		return nil, err
	}
	if len(extra) > 0 {
		seen := make(map[string]struct{}, len(models)+len(extra))
		for _, model := range models {
			seen[model] = struct{}{}
		}
		for _, model := range extra {
			if _, ok := seen[model]; ok {
				continue
			}
			seen[model] = struct{}{}
			models = append(models, model)
		}
	}
	return models, nil
}

// accountSupportedCheckModels returns the account's account_supported_models
// rows that can execute as model-check candidates. Only exact rows qualify:
// prefix patterns are wildcard declarations, not probeable targets, so they
// never enter the candidate list. Compatibility reads
// health_check_endpoint_mode from endpointModeAccountID — the account whose
// mode the runtime resolver validates against the same protocol before
// issuing a probe (owner accounts pass the same ID twice; authorized
// instances read the mode from the instance while supported models stay
// source-scoped). The protocol gate is tiered by catalog scope:
// catalog-internal models keep the existing profile gate (a Responses-profile
// model requires a responses-family mode), while catalog-external models are
// admitted when the account's mode belongs to the protocol-consistency
// checkable set — the subset executes on the protocol the account's own mode
// speaks (chat shapes run the Chat Completions suite), and
// images/interactions or cross-family shapes stay excluded. An absent mode
// keeps the catalog-only candidates unchanged.
func (s *BusinessTargetSource) accountSupportedCheckModels(ctx context.Context, accountID, endpointMode string, profile modelcheckprofile.ProtocolProfile) ([]string, error) {
	// v27 契约：检查模型候选只取 exact 支持项名（upstream_model 自持，不再
	// JOIN models 取 public_model）；prefix 模式是通配声明，不是可探测目标，
	// 不得进入候选。
	rows, err := s.db.QueryContext(ctx, "SELECT upstream_model FROM "+s.table("account_supported_models")+" WHERE account_id="+s.placeholder(1)+" AND match_mode='exact' ORDER BY upstream_model", accountID)
	if err != nil {
		return nil, fmt.Errorf("read J3b account options supported models: %w", err)
	}
	defer rows.Close()
	mode := strings.TrimSpace(endpointMode)
	modeProtocol, modeCheckable := modelcheckprofile.ProtocolForEndpointMode(mode)
	models := make([]string, 0)
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			return nil, fmt.Errorf("scan J3b account options supported model: %w", err)
		}
		if model = strings.TrimSpace(model); model == "" {
			continue
		}
		if profileSupportsModel(profile, model) {
			if !modelcheckprofile.EndpointModeMatchesProtocol(profile.Protocol, mode) {
				continue
			}
		} else if !modeCheckable || !catalogExternalEndpointModeCheckable(profile.Protocol, modeProtocol) {
			continue
		}
		models = append(models, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate J3b account options supported models: %w", err)
	}
	return models, nil
}

func (s *BusinessTargetSource) expiryAfterNow(column string) string {
	return "(" + column + " IS NULL OR " + column + "::timestamptz > CURRENT_TIMESTAMP)"
}

func (s *BusinessTargetSource) accountAvailable(alias string) string {
	return s.expiryAfterNow(alias+".account_expires_at") + " AND " + s.cooldownClear(alias+".cooldown_until") + " AND COALESCE(" + alias + ".last_error_code,'') <> 'account_expired'"
}

func (s *BusinessTargetSource) cooldownClear(column string) string {
	return "(" + column + " IS NULL OR " + column + "::timestamptz <= CURRENT_TIMESTAMP)"
}

// modelCheckProfilePredicate keeps the options query aligned with the
// immutable Gateway model-check catalog. 设计 §8 去供应商化：谓词由目录
// (ProviderCode, profile ID) 经 preset 反查表投影到新列——每个目录组合生成
// 一条 (connection_driver_code, connection_preset_code) 等值子句（revision 45
// 起 vendor_code 列已删，CHECK 曾强制两者恒等；列名由调用方全限定
// 传入）；无 preset 映射的目录行（旧 openai 供应商）自然不生成子句。The
// values come only from compiled profile definitions, so the generated SQL
// remains parameter-free and does not widen the query with caller-controlled
// identifiers.
func modelCheckProfilePredicate(vendorColumn, presetColumn string) string {
	seen := make(map[string]struct{})
	clauses := make([]string, 0, len(modelcheckprofile.Profiles()))
	for _, profile := range modelcheckprofile.Profiles() {
		vendor := escapeSQLLiteral(profile.ProviderCode)
		for _, profileID := range profile.ProviderProtocolProfileIDs {
			preset, ok := businessCheckPresetForProfileID(profileID)
			if !ok {
				continue
			}
			key := vendor + "\x00" + profileID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			clauses = append(clauses, "("+vendorColumn+"='"+vendor+"' AND "+presetColumn+"='"+escapeSQLLiteral(preset)+"')")
		}
	}
	if len(clauses) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(clauses, " OR ") + ")"
}

// businessCheckPresetForProfileID 反查 registry 的 preset↔profile 唯一映射
// （T254）；供 SQL 谓词生成使用，保持谓词与解析同一映射源。
func businessCheckPresetForProfileID(profileID string) (string, bool) {
	return contracts.PresetForProfileID(profileID)
}

func escapeSQLLiteral(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}
