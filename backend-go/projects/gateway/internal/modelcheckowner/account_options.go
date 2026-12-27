package modelcheckowner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
)

// ModelCheckOptions 返回模型检测页静态摘要。2026-12-18 综合计分与单档检测
// 契约（设计 §5.1）：单一档 standard 仅后端内部值，档位文案、缺省档位与
// 可信对比摘要随双档/开关/可信对比退役删除，响应体恒为空对象。项目已无内
// 置模型目录：不返回 supportedModels/defaultModel 或任何全局模型清单；模型
// 候选只能经 ListAccountOptions（accountId 定点补拉）按账户 exact 支持项解析。
func (s *BusinessTargetSource) ModelCheckOptions() ModelCheckOptions {
	return ModelCheckOptions{}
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
		// 通用化准入：健康检查连接启停门 + registry 组合谓词（8 个标准文本
		// 模式 × (driver, preset)）。hc = health_check_connection_id 精确行，
		// 探针执行面同一取法；mode 门取账户自身 health_check_endpoint_mode。
		// 启停门与 8 模式谓词只约束可发起检测的用途（run/schedule）；history
		// 是只读历史筛选，不得因账户当前形态不可检测而隐藏旧运行。INNER JOIN
		// 与 preset 派生仍是所有用途共用的身份/协议可解析性前提（缺连接行或
		// preset 漂移的账户无法给出稳定选项投影）。
	}
	if options.Purpose == "run" || options.Purpose == "schedule" {
		where = append(where, "hc.enabled = "+"1", modelCheckEndpointModePredicate("a.connection_driver_code", "hc.connection_preset_code", "a.health_check_endpoint_mode"))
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
		// 连接 preset 派生身份 providerProtocolProfileId（registry 唯一映射）；
		// WHERE 谓词已保证组合内 preset，映射失败按漂移丢弃该行（fail closed）。
		profileID, ok := businessCheckProfileID(preset)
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
			models, err := s.configuredModelCheckModels(ctx, option.ID, option.ID)
			if err != nil {
				return nil, err
			}
			option.ModelCheckModels = models
			if options.Purpose == "schedule" {
				choices, err := qualityConnections(ctx, s.db, option.ID, scope, s.credentialSecret)
				if errors.Is(err, errInvalidCredentialBaseURL) {
					return nil, &RequestError{StatusCode: http.StatusBadRequest, Message: "该账户的上游地址不符合质量检测要求，请检查 Base URL。质量检测不支持本机或内网地址。"}
				}
				if err != nil {
					return nil, err
				}
				for _, choice := range choices {
					if len(option.ModelCheckProtocols) == 0 || option.ModelCheckProtocols[len(option.ModelCheckProtocols)-1] != choice.family {
						option.ModelCheckProtocols = append(option.ModelCheckProtocols, choice.family)
					}
				}
			}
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
		// 通用化准入：授权实例的探针身份来自物理 source 账户的 (连接驱动 =
		// connection_driver_code, 健康检查连接 preset)；INNER JOIN source_hc 取
		// health_check_connection_id 精确行，缺连接行的 source 账户无法被探针
		// 解析，从选项中剔除。8 模式谓词在下方只对可发起检测的用途追加（与普通
		// 账户分支同口径），history 只读筛选不被当前形态隐藏；模式门取授权实例
		// 账户本身 a.health_check_endpoint_mode（与执行门 Resolve 同源：模式/
		// 凭据门取实例账户，支持项取 source 账户）。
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
	if options.Purpose == "run" || options.Purpose == "schedule" {
		where = append(where, modelCheckEndpointModePredicate("source_accounts.connection_driver_code", "source_hc.connection_preset_code", "a.health_check_endpoint_mode"))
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
		// WHERE 的 registry 组合谓词已保证 (driver, preset, mode) 允许组合，
		// 这里同步映射出下游消费的 profile_* ID；谓词与映射同源自 registry，
		// 漂移时丢弃该行（fail closed）。
		profileID, ok := businessCheckProfileID(preset)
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
			// 支持模型读物理 source 账户；检测协议读授权实例账户的
			// health_check_endpoint_mode（双形态契约下协议派生与 JSON/SSE
			// 形态无关，派生流式与非流式均须声明），与 run 门的
			// validateCredentialEndpointMode（business_source.go Resolve）同源，
			// 避免 options 与执行两侧判定分歧。
			models, err := s.configuredModelCheckModels(ctx, candidate.sourceID, option.ID)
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
// （调用方按无形态处理：非 8 标准文本模式即无检测候选）。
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

// configuredModelCheckModels 是账户候选模型的唯一定点补拉入口：读取
// modeAccountID（模式门账户：普通账户 = 自身；授权实例 = 实例账户）的
// health_check_endpoint_mode 派生检测协议，仅取 supportAccountID（支持项
// 账户：普通账户 = 自身；授权实例 = 物理 source 账户）的
// account_supported_models match_mode='exact' 具体项，逐模型按当前协议解析
// 映射，可解析者按字典序返回。prefix 通配项永不进入候选；无目录前缀顺序、
// 无默认模型、无目录外分支。
func (s *BusinessTargetSource) configuredModelCheckModels(ctx context.Context, supportAccountID, modeAccountID string) ([]string, error) {
	endpointMode, err := s.accountHealthCheckEndpointMode(ctx, modeAccountID)
	if err != nil {
		return nil, err
	}
	protocol, ok := modelcheckprotocol.ProtocolForEndpointMode(endpointMode)
	if !ok {
		// 非 8 标准文本模式账户没有可检候选（页面提示由账户支持模型配置
		// 决定，不自动补全）。
		return []string{}, nil
	}
	declarations, err := loadAccountModelDeclarations(ctx, s.db, supportAccountID)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(declarations.ExactSupports))
	for _, model := range exactSupportedModelNames(declarations) {
		if _, ok := declarations.resolveExactMapping(protocol, model); ok {
			models = append(models, model)
		}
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

// modelCheckEndpointModePredicate 生成账户候选 SQL 谓词：由
// contracts.AllowedEndpointModeCombos() 中属于 8 个标准文本模式的组合生成
// `(driver='...' AND preset='...' AND modeColumn IN ('...'))` 等值子句（
// revision 45 起 vendor_code 列已删，连接身份唯一载体为 connection_driver_
// code，列名由调用方全限定传入；modeColumn 是账户健康检查形态列——授权实
// 例传实例账户列，模式门取实例账户本身）。组合值全部来自编译期 registry，
// 生成的 SQL 保持参数无关，不放大调用方可控标识。保留 SQL LIMIT/排序分页
// 口径：过滤在 SQL 内完成，不把候选拉到内存再分页。
func modelCheckEndpointModePredicate(driverColumn, presetColumn, modeColumn string) string {
	type comboKey struct{ driver, preset string }
	order := make([]comboKey, 0)
	modes := make(map[comboKey][]string)
	for _, combo := range businessCheckEndpointModeCombos() {
		key := comboKey{driver: combo.Driver, preset: combo.Preset}
		if _, ok := modes[key]; !ok {
			order = append(order, key)
		}
		modes[key] = append(modes[key], combo.Mode)
	}
	clauses := make([]string, 0, len(order))
	for _, key := range order {
		quotedModes := make([]string, 0, len(modes[key]))
		for _, mode := range modes[key] {
			quotedModes = append(quotedModes, "'"+escapeSQLLiteral(mode)+"'")
		}
		clauses = append(clauses, "("+driverColumn+"='"+escapeSQLLiteral(key.driver)+"' AND "+presetColumn+"='"+escapeSQLLiteral(key.preset)+"' AND "+modeColumn+" IN ("+strings.Join(quotedModes, ",")+"))")
	}
	if len(clauses) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(clauses, " OR ") + ")"
}

func escapeSQLLiteral(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}
