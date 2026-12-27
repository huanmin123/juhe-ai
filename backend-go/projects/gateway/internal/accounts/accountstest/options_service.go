package accountstest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/providers"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	platformaccountmodel "github.com/huanminabc/juhe-ai/backend-go-platform/accountmodel"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
)

// Manual test model options surface: the port of
// storage/account-manual-test-context.repository.ts +
// modules/accounts/account-test-endpoint-modes.ts +
// modules/accounts/account-test-options.service.ts plus the catalog read
// subset (provider-model-options.service.ts + model-catalog.service.ts
// findProviderModelTestCatalogItemAsync). The catalog reads query the models
// 单表（B4 ⑧，设计 §4：provider_model_catalog/custom_provider_models 两表已
// 合并为 models，builtin/global/personal scope 承载可见性）与 vendors（§439，
// providers 更名收敛），与 providers slice 同键同谓词；SQL 面自包含、mode 派
// 生复用 providers.DeriveLegacyModeAndProtocols（与管理面目录投影同源不漂移）。

// ManualTestContext mirrors AccountManualTestOptionsContext: the controlled
// account projection the test-options surface consumes. Credentials are
// server-side only (endpoint-mode resolution) and never serialized.
type ManualTestContext struct {
	ID                        string
	FactAccountID             string
	OwnerSystemAccountID      string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	HealthCheckModel          string
	// capabilities-context fields
	HealthCheckEndpointMode string
	CapabilityDomain        string
	SupportedEndpointModes  []string
	// SupportedModels 是本账户（授权实例取来源账户）/草稿的 exact 支持项具体名：
	// 人工测试候选与提交校验取「供应商目录可测模型 ∪ 本集合」（目录是字典不是
	// 门禁，自定义模型与模型映射设计 §3/§5.4）。prefix 项是末尾单星匹配模式而非
	// 具体模型，不进入本集合（§5.4 检测/人工测试候选跳过通配字面量）。
	SupportedModels []string
	ModelMappings   []accountscore.ModelMapping
}

// ManualTestKind 是 test-options / test / test-draft 共用的测试方式派生：
// 媒体域恒连接测试；chat 域只有声明了真实对话生成形态才模型测试。
func ManualTestKind(context *ManualTestContext) string {
	if context == nil {
		return capabilitydomain.TestKindConnection
	}
	return capabilitydomain.TestKindForAccount(context.CapabilityDomain, context.SupportedEndpointModes)
}

// ManualTestOption mirrors AccountManualTestOption.
type ManualTestOption struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	TestEndpointModes []string `json:"testEndpointModes"`
}

// ManualTestModelCapabilities mirrors AccountManualTestModelCapabilities.
type ManualTestModelCapabilities struct {
	ID                string   `json:"id"`
	TestEndpointModes []string `json:"testEndpointModes"`
}

// ManualTestOptionsQuery mirrors normalizeAccountManualTestOptionsQuery
// output (keyword/limit/selectedIds only — the provider code comes from the
// account).
type ManualTestOptionsQuery struct {
	Keyword     string
	Limit       int
	SelectedIDs []string
	// PinnedIDs 是账户/草稿 exact 支持项名（含目录外自定义模型）：参与 keyword
	// 过滤，但不受 limit 截断——账户已声明的模型即使排在目录尾部也必须可见
	//（自定义模型与模型映射设计 §3「目录是字典，不是门禁」）。与 SelectedIDs
	// 不同，pinned 不绕过 keyword，用户搜索时仍按搜索词收敛。
	PinnedIDs []string
}

// NormalizeManualTestOptionsQuery mirrors normalizeAccountManualTestOptionsQuery
// → normalizeProviderModelOptionQuery. A non-empty message means 400.
func NormalizeManualTestOptionsQuery(query map[string][]string) (ManualTestOptionsQuery, string) {
	normalized := ManualTestOptionsQuery{Limit: 50}
	if text := FirstQueryText(query["keyword"]); text != "" {
		normalized.Keyword = text
	}
	limitText := FirstQueryText(query["limit"])
	if limitText != "" {
		limit := 0
		strict := len(limitText) > 0
		for _, char := range limitText {
			if char < '0' || char > '9' {
				strict = false
				break
			}
			limit = limit*10 + int(char-'0')
		}
		if !strict || limit < 1 || limit > 50 {
			return ManualTestOptionsQuery{}, "limit 必须是 1 到 50 的整数"
		}
		normalized.Limit = limit
	}
	normalized.SelectedIDs = NormalizedQueryTextList(query["selectedIds"], query["selectedIds[]"])
	return normalized, ""
}

// FirstQueryText mirrors the first non-empty query value read
// （原根包私有函数 firstQueryText，子域化导出）.
func FirstQueryText(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

// NormalizedQueryTextList mirrors the comma-split, dedupe, cap-50 list
// normalization（原根包私有函数 normalizedQueryTextList，子域化导出）.
func NormalizedQueryTextList(groups ...[]string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, group := range groups {
		for _, value := range group {
			for _, item := range strings.Split(value, ",") {
				text := strings.TrimSpace(item)
				if text == "" || seen[text] {
					continue
				}
				seen[text] = true
				out = append(out, text)
				if len(out) >= 50 {
					return out
				}
			}
		}
	}
	return out
}

// ---- context reads (account-manual-test-context.repository.ts) ----

// ManualTestContextRow mirrors the manual-test context join row scan target
// （原根包私有类型 manualTestContextRow，类型随子域化导出）.
type ManualTestContextRow struct {
	viewAccountID             string
	factAccountID             string
	ownerSystemAccountID      string
	providerCode              string
	providerProtocolProfileID sql.NullString
	protocolCode              sql.NullString
	protocolVersion           sql.NullString
	healthCheckModel          string
	healthCheckEndpointMode   sql.NullString
	capabilityDomain          string
	// EndpointModes 是有效连接（资源账户取 COALESCE(source_accounts.id,
	// accounts.id)；连接取 COALESCE(source_accounts.health_check_connection_id,
	// accounts.health_check_connection_id) 指向的 enabled 连接优先，否则 enabled
	// 按 id ASC 首个）的 account_endpoint_modes 集合，与账户列表 testKind 同源。
	EndpointModes []string
	// endpointModesRaw 是 SQL array_to_string 的逗号拼接原文（pgx database/sql
	// 不把 text[] 扫进 []string），读出后拆分进 EndpointModes。
	endpointModesRaw     sql.NullString
	credentialsEncrypted sql.NullString
}

// ScopedOwnerID mirrors scopedSystemAccountId: admins pass the filter through
// (empty = unscoped), users are pinned to themselves
// （原根包私有函数 scopedOwnerID，子域化导出）.
func ScopedOwnerID(access *accountscore.AccessScope) string {
	if access == nil {
		return ""
	}
	return access.ManageableID()
}

// FindManualTestContextRow mirrors the raw manual-test context read
// （原根包私有方法 findManualTestContextRow，根包测试经由 Store 转发访问）.
func (s *Service) FindManualTestContextRow(ctx context.Context, accountID string, access *accountscore.AccessScope, includeCredentials bool) (*ManualTestContextRow, error) {
	normalized := strings.TrimSpace(accountID)
	if normalized == "" {
		return nil, nil
	}
	owner := ScopedOwnerID(access)
	restrictOwner := owner != ""
	credentialsColumn := ""
	if includeCredentials {
		credentialsColumn = `, COALESCE(source_accounts.credentials_encrypted, accounts.credentials_encrypted) AS credentials_encrypted`
	}
	// 有效连接形态（与账户列表 testKind 同一事实源）：手工测试上下文不再只看
	// credentials.supported_endpoint_modes，连接行 account_endpoint_modes 集合
	// 优先；无连接/未配形态的老数据保持空集，由调用方回落凭据形态。
	endpointModesColumn := `, (SELECT COALESCE(array_to_string(array_agg(m.endpoint_mode ORDER BY m.endpoint_mode), ','), '')
		FROM ` + s.store.Table("account_endpoint_modes") + ` m
		WHERE m.connection_id = (
			SELECT c.id FROM ` + s.store.Table("account_connections") + ` c
			WHERE c.enabled = 1 AND c.account_id = COALESCE(source_accounts.id, accounts.id)
			ORDER BY (c.id = COALESCE(source_accounts.health_check_connection_id, accounts.health_check_connection_id)) DESC, c.id ASC
			LIMIT 1)) AS endpoint_modes`
	query := `SELECT
		accounts.id,
		COALESCE(source_accounts.id, accounts.id),
		COALESCE(source_accounts.system_account_id, accounts.system_account_id),
		COALESCE(source_accounts.connection_driver_code, accounts.connection_driver_code, ''),
		'',
		` + accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + `,
		` + accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + `,
		-- 检查模型是支持项引用（自定义模型与模型映射设计 §5.4）：名字经支持项
		-- JOIN 反解；授权实例跟随来源账户（引用取来源列，COALESCE 臂保留）。
		COALESCE(
			(SELECT check_model.upstream_model
				FROM ` + s.store.Table("account_supported_models") + ` check_model
				WHERE check_model.account_id = COALESCE(source_accounts.id, accounts.id)
					AND check_model.id = COALESCE(source_accounts.health_check_supported_model_id, accounts.health_check_supported_model_id)),
			''),
		COALESCE(source_accounts.health_check_endpoint_mode, accounts.health_check_endpoint_mode),
		COALESCE(source_accounts.capability_domain, accounts.capability_domain, 'chat')` +
		endpointModesColumn + credentialsColumn + `
	FROM ` + s.store.Table("accounts") + ` accounts
	LEFT JOIN ` + s.store.Table("accounts") + ` source_accounts
		ON source_accounts.id = accounts.authorization_instance_source_account_id
		AND source_accounts.deleted_at IS NULL
	LEFT JOIN ` + s.store.Table("resource_authorizations") + ` authorizations
		ON authorizations.id = accounts.authorization_instance_authorization_id
	WHERE accounts.id = ?
		AND accounts.deleted_at IS NULL
		AND (
			accounts.authorization_instance_authorization_id IS NULL
			OR (
				authorizations.id IS NOT NULL
				AND authorizations.status IN ('active', 'paused', 'expired')
				AND source_accounts.id IS NOT NULL
			)
		)`
	args := []any{normalized}
	if restrictOwner {
		query += ` AND accounts.system_account_id = ?`
		args = append(args, owner)
	}
	query += ` LIMIT 1`

	var row ManualTestContextRow
	scan := func(target ...any) error {
		return s.store.DB().QueryRowContext(ctx, s.store.Bind(query), args...).Scan(target...)
	}
	var err error
	if includeCredentials {
		err = scan(&row.viewAccountID, &row.factAccountID, &row.ownerSystemAccountID, &row.providerCode,
			&row.providerProtocolProfileID, &row.protocolCode, &row.protocolVersion,
			&row.healthCheckModel, &row.healthCheckEndpointMode,
			&row.capabilityDomain, &row.endpointModesRaw, &row.credentialsEncrypted)
	} else {
		err = scan(&row.viewAccountID, &row.factAccountID, &row.ownerSystemAccountID, &row.providerCode,
			&row.providerProtocolProfileID, &row.protocolCode, &row.protocolVersion,
			&row.healthCheckModel, &row.healthCheckEndpointMode,
			&row.capabilityDomain, &row.endpointModesRaw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row.EndpointModes = splitEndpointModes(row.endpointModesRaw.String)
	return &row, nil
}

// splitEndpointModes 拆分 SQL array_to_string 的逗号拼接形态；空串返回 nil
// （无有效连接/连接未配形态）。
func splitEndpointModes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	modes := make([]string, 0, len(parts))
	for _, part := range parts {
		if mode := strings.TrimSpace(part); mode != "" {
			modes = append(modes, mode)
		}
	}
	return modes
}

// FindManualTestOptionsContext mirrors findAccountManualTestOptionsContextAsync.
func (s *Service) FindManualTestOptionsContext(ctx context.Context, accountID string, access *accountscore.AccessScope) (*ManualTestContext, error) {
	ctx = accountscore.EnsureCtx(ctx)
	row, err := s.FindManualTestContextRow(ctx, accountID, access, true)
	if err != nil || row == nil {
		return nil, err
	}
	if !row.credentialsEncrypted.Valid || row.credentialsEncrypted.String == "" {
		return nil, nil
	}
	var credentials accountscore.Credentials
	if err := accountscore.DecryptJSON(s.store.Secret(), row.credentialsEncrypted.String, &credentials); err != nil {
		return nil, nil
	}
	mappings, err := s.LoadTestAccountModelMappings(ctx, s.store.DB(), row.factAccountID, "")
	if err != nil {
		return nil, err
	}
	supported, err := s.LoadTestAccountExactSupportedModels(ctx, s.store.DB(), row.factAccountID)
	if err != nil {
		return nil, err
	}
	context := s.manualTestContextFromRow(row, credentials, mappings)
	context.SupportedModels = supported
	return context, nil
}

// FindManualTestCapabilitiesContext mirrors
// findAccountManualTestCapabilitiesContextAsync (model-scoped mappings).
func (s *Service) FindManualTestCapabilitiesContext(ctx context.Context, accountID, modelID string, access *accountscore.AccessScope) (*ManualTestContext, error) {
	ctx = accountscore.EnsureCtx(ctx)
	row, err := s.FindManualTestContextRow(ctx, accountID, access, true)
	if err != nil || row == nil {
		return nil, err
	}
	if !row.credentialsEncrypted.Valid || row.credentialsEncrypted.String == "" {
		return nil, nil
	}
	var credentials accountscore.Credentials
	if err := accountscore.DecryptJSON(s.store.Secret(), row.credentialsEncrypted.String, &credentials); err != nil {
		return nil, nil
	}
	mappings, err := s.LoadTestAccountModelMappings(ctx, s.store.DB(), row.factAccountID, strings.TrimSpace(modelID))
	if err != nil {
		return nil, err
	}
	supported, err := s.LoadTestAccountExactSupportedModels(ctx, s.store.DB(), row.factAccountID)
	if err != nil {
		return nil, err
	}
	context := s.manualTestContextFromRow(row, credentials, mappings)
	context.SupportedModels = supported
	return context, nil
}

func (s *Service) manualTestContextFromRow(row *ManualTestContextRow, credentials accountscore.Credentials, mappings []accountscore.ModelMapping) *ManualTestContext {
	// 有效连接形态优先（与账户列表 testKind 同源）；连接未配形态的老数据
	// 回落凭据声明，保持既有语义。
	// 五域退役修订（AI 账户上游接口能力设计 §3/§5）：图像 / 音频 / 视频 /
	// 向量 / 重排五域账户不再持有声明（revision 30 清洗后凭据无键、连接行
	// 无 modes），检查形态声明集改按域默认形态集派生
	//（capabilitydomain.LaneModesForDomain）；chat 域保持连接行优先 / 凭据
	// 回落逻辑不变。
	supportedEndpointModes := row.EndpointModes
	if len(supportedEndpointModes) == 0 {
		supportedEndpointModes = SupportedEndpointModesFromCredentials(credentials)
	}
	if lane := capabilitydomainLaneModesForAccount(row.capabilityDomain); lane != nil {
		supportedEndpointModes = lane
	}
	return &ManualTestContext{
		ID:                        row.viewAccountID,
		FactAccountID:             row.factAccountID,
		OwnerSystemAccountID:      row.ownerSystemAccountID,
		ProviderCode:              row.providerCode,
		ProviderProtocolProfileID: row.providerProtocolProfileID.String,
		ProtocolCode:              row.protocolCode.String,
		ProtocolVersion:           row.protocolVersion.String,
		HealthCheckModel:          row.healthCheckModel,
		HealthCheckEndpointMode:   row.healthCheckEndpointMode.String,
		CapabilityDomain:          row.capabilityDomain,
		SupportedEndpointModes:    supportedEndpointModes,
		ModelMappings:             mappings,
	}
}

// capabilitydomainLaneModesForAccount 返回五域账户的域默认形态集（与
// accountprobe 连接测试同一域口径）；chat 域与空值 / 词表外值返回 nil（chat
// 声明不退役，保持既有声明集语义）。
func capabilitydomainLaneModesForAccount(domain string) []string {
	switch capabilitydomain.Domain(strings.ToLower(strings.TrimSpace(domain))) {
	case capabilitydomain.DomainImage, capabilitydomain.DomainAudio,
		capabilitydomain.DomainVideo, capabilitydomain.DomainEmbedding,
		capabilitydomain.DomainRerank:
		return capabilitydomain.LaneModesForDomain(capabilitydomain.Domain(strings.ToLower(strings.TrimSpace(domain))))
	}
	return nil
}

// SupportedEndpointModesFromCredentials mirrors
// accountSupportedEndpointModes(credentials.supported_endpoint_modes)
// （原根包私有函数，根包路由与测试经由转发访问）.
func SupportedEndpointModesFromCredentials(credentials accountscore.Credentials) []string {
	raw, ok := credentials["supported_endpoint_modes"]
	if !ok || raw == nil {
		return []string{}
	}
	list, ok := raw.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, item := range list {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// LoadTestAccountModelMappings mirrors loadModelMappingsByAccountIdsAsync /
// loadModelMappingsForAccountModel (single account; empty model = all).
// Named apart from loadAccountModelMappings (patch.go), which carries the
// write-path projection
// （原根包私有方法 loadTestAccountModelMappings，根包测试经由 Store 转发访问）.
func (s *Service) LoadTestAccountModelMappings(ctx context.Context, q accountscore.Queryer, accountID, model string) ([]accountscore.ModelMapping, error) {
	// account_entry_mappings v27 形态（自定义模型与模型映射设计 §6）：target
	// 名经 target_supported_model_id JOIN 支持项反解；目标连接是账户唯一启用
	// 连接，不再投影。旧 Upstream* 字段镜像同一值（过渡期消费者）。
	query := `SELECT account_entry_mappings.source_model, account_entry_mappings.source_match_mode,
			account_entry_mappings.source_endpoint_family,
			account_supported_models.upstream_model, account_supported_models.match_mode,
			account_entry_mappings.target_endpoint_family,
			account_entry_mappings.enabled
		FROM ` + s.store.Table("account_entry_mappings") + ` account_entry_mappings
		INNER JOIN ` + s.store.Table("account_supported_models") + ` account_supported_models
			ON account_supported_models.account_id = account_entry_mappings.account_id
			AND account_supported_models.id = account_entry_mappings.target_supported_model_id
		WHERE account_entry_mappings.account_id = ?`
	args := []any{accountID}
	if model != "" {
		// 精确源按本次模型预筛；prefix 源可能命中任意具体名，不能按源名字面
		// 过滤，必须全部带出交给 ResolveTestAccountModelMapping 做最长前缀
		// 解析（否则兼容能力接口与批量 test-options 形态会不一致）。
		query += ` AND (account_entry_mappings.source_model = ? OR account_entry_mappings.source_match_mode = ?)`
		args = append(args, model, accountscore.SupportMatchModePrefix)
	}
	query += ` ORDER BY account_entry_mappings.source_endpoint_family ASC, account_entry_mappings.source_model ASC`
	rows, err := q.QueryContext(ctx, s.store.Bind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mappings := []accountscore.ModelMapping{}
	for rows.Next() {
		var mapping accountscore.ModelMapping
		var enabled sql.NullInt64
		if err := rows.Scan(&mapping.SourceModel, &mapping.SourceMatchMode, &mapping.SourceEndpointFamily,
			&mapping.TargetSupportedModel, &mapping.TargetMatchMode, &mapping.TargetEndpointFamily, &enabled); err != nil {
			return nil, err
		}
		if strings.TrimSpace(mapping.SourceMatchMode) == "" {
			mapping.SourceMatchMode = accountscore.SupportMatchModeExact
		}
		mapping.TargetMatchMode = strings.TrimSpace(mapping.TargetMatchMode)
		if mapping.TargetMatchMode == "" {
			// 兼容旧行：目标模式缺失时按目标名字末尾单星推导；合法 v27 行
			// 直接使用支持项的 match_mode，不再从名字猜。
			mapping.TargetMatchMode = testMappingTargetMatchMode(mapping.TargetSupportedModel)
		}
		mapping.UpstreamModel = mapping.TargetSupportedModel
		mapping.UpstreamEndpointFamily = mapping.TargetEndpointFamily
		if enabled.Valid {
			value := enabled.Int64 == 1
			mapping.Enabled = &value
		}
		mappings = append(mappings, mapping)
	}
	return mappings, rows.Err()
}

// LoadTestAccountExactSupportedModels 读取账户（授权实例传来源账户 id）的
// exact 支持项具体名。人工测试候选与提交校验的账户侧事实源：目录是字典不是
// 门禁（自定义模型与模型映射设计 §3/§5.4），账户声明的目录外自定义模型同样
// 可测；prefix 项是末尾单星匹配模式而非具体模型，不进入人工测试（§5.4）。
func (s *Service) LoadTestAccountExactSupportedModels(ctx context.Context, q accountscore.Queryer, accountID string) ([]string, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, nil
	}
	query := `SELECT upstream_model FROM ` + s.store.Table("account_supported_models") +
		` WHERE account_id = ? AND match_mode = ? ORDER BY upstream_model ASC`
	rows, err := q.QueryContext(ctx, s.store.Bind(query), accountID, accountscore.SupportMatchModeExact)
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
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names, rows.Err()
}

// ExactSupportedModelNames 从账户/草稿支持模型名里筛出具体 exact 名：草稿
// 信封只保存名字（matchMode 解析时丢弃，见 parseTestDraftAccountInput），
// prefix 项按支持项契约以末尾单星表达（accountscore.SupportMatchModePrefix），
// 因此含星号的名字一律视为模式、不进入人工测试候选与提交校验；目录外 exact
// 名字（自定义模型）保留。root 包草稿上下文装配与子域上下文读取共用本函数。
func ExactSupportedModelNames(names []string) []string {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		text := strings.TrimSpace(name)
		if text == "" || strings.Contains(text, "*") || seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, text)
	}
	return out
}

// supportsExactSupportedModel 判定目录外模型是否是账户 exact 支持项（人工
// 测试候选 = 供应商目录可测模型 ∪ 账户 exact 支持项）。
func (m ManualTestModeSource) supportsExactSupportedModel(model string) bool {
	target := strings.TrimSpace(model)
	if target == "" || strings.Contains(target, "*") {
		return false
	}
	for _, candidate := range m.SupportedModels {
		if strings.TrimSpace(candidate) == target {
			return true
		}
	}
	return false
}

// ---- endpoint-mode resolution (account-test-endpoint-modes.ts) ----

// ManualTestModeSource carries the account fields
// AccountManualTestEndpointModes consumes
// （原根包私有类型 manualTestModeSource，字段随子域化导出）.
type ManualTestModeSource struct {
	AccountID                 string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	HealthCheckEndpointMode   string
	SupportedEndpointModes    []string
	// SupportedModels 是账户/草稿的 exact 支持项具体名（含目录外自定义模型）：
	// 目录未命中时按它放行（§3/§5.4）；prefix 模式不进本集合。
	SupportedModels []string
	ModelMappings   []accountscore.ModelMapping
}

func (m ManualTestModeSource) predicate() accountscore.ProtocolPredicate {
	return accountscore.ProtocolPredicate{
		ProviderCode:              m.ProviderCode,
		ProtocolCode:              m.ProtocolCode,
		ProtocolVersion:           m.ProtocolVersion,
		ProviderProtocolProfileID: m.ProviderProtocolProfileID,
	}
}

func (m ManualTestModeSource) defaultContext() accountscore.ModeDefaultContext {
	return accountscore.ModeDefaultContext{
		ProviderCode:              m.ProviderCode,
		ProtocolCode:              m.ProtocolCode,
		ProtocolVersion:           m.ProtocolVersion,
		ProviderProtocolProfileID: m.ProviderProtocolProfileID,
	}
}

// NormalizeOpenAIEndpointModesForRuntime (runtime fallback: non-array or
// empty → defaults, unknown values dropped)
// （原根包私有函数，根包测试经由转发访问）.
func NormalizeOpenAIEndpointModesForRuntime(value []string, defaults accountscore.ModeDefaultContext) []string {
	allowed := accountscore.OpenAIEndpointModeValues
	// qwen OpenAI 档案的写侧词表含 rerank_json（OpenAI 公共词表不含）：
	// 手工测试选项归一化必须按供应商切换，否则 qwen 重排能力在测试入口被
	// 静默丢弃。
	if accountscore.IsQwenProviderCodeToken(defaults.ProviderCode) {
		allowed = accountscore.QwenEndpointModeValues
	}
	allowedSet := map[string]bool{}
	for _, mode := range allowed {
		allowedSet[mode] = true
	}
	output := []string{}
	seen := map[string]bool{}
	for _, item := range value {
		if !allowedSet[item] || seen[item] {
			continue
		}
		seen[item] = true
		output = append(output, item)
	}
	if len(output) == 0 {
		return accountscore.DefaultOpenAIEndpointModes(defaults)
	}
	return output
}

// NormalizeAnthropicEndpointModesForRuntime mirrors the anthropic runtime
// normalization（原根包私有函数，根包测试经由转发访问）.
func NormalizeAnthropicEndpointModesForRuntime(value []string, defaults accountscore.ModeDefaultContext) []string {
	output := []string{}
	seen := map[string]bool{}
	for _, item := range value {
		if !accountscore.IsAnthropicEndpointMode(item) || seen[item] {
			continue
		}
		seen[item] = true
		output = append(output, item)
	}
	if len(output) == 0 {
		return accountscore.DefaultAnthropicEndpointModes(defaults)
	}
	return output
}

// NormalizeGeminiEndpointModesForRuntime mirrors the gemini runtime
// normalization（原根包私有函数，根包测试经由转发访问）.
func NormalizeGeminiEndpointModesForRuntime(value []string, defaults accountscore.ModeDefaultContext) []string {
	output := []string{}
	seen := map[string]bool{}
	for _, item := range value {
		if !accountscore.IsGeminiEndpointMode(item) || seen[item] {
			continue
		}
		seen[item] = true
		output = append(output, item)
	}
	if len(output) == 0 {
		return accountscore.DefaultGeminiEndpointModes(defaults)
	}
	return output
}

// AccountManualTestEndpointModes mirrors the same-named helper
// （原根包私有函数，根包测试经由转发访问）.
func AccountManualTestEndpointModes(source ManualTestModeSource) []string {
	enabled := source.SupportedEndpointModes
	switch {
	case accountscore.IsAnthropicProtocolProfileOf(source.predicate()):
		enabled = NormalizeAnthropicEndpointModesForRuntime(source.SupportedEndpointModes, source.defaultContext())
	case accountscore.IsGeminiProtocolProfileOf(source.predicate()):
		enabled = NormalizeGeminiEndpointModesForRuntime(source.SupportedEndpointModes, source.defaultContext())
	case accountscore.IsOpenAIProtocolProfileOf(source.predicate()):
		enabled = NormalizeOpenAIEndpointModesForRuntime(source.SupportedEndpointModes, source.defaultContext())
	default:
		enabled = []string{}
	}
	enabledSet := map[string]bool{}
	for _, mode := range enabled {
		enabledSet[mode] = true
	}
	out := []string{}
	for _, mode := range AccountTestEndpointModeOrder(source) {
		if enabledSet[mode] {
			out = append(out, mode)
		}
	}
	return out
}

// AccountTestEndpointModeOrder mirrors the same-named helper
// （原根包私有函数，根包测试经由转发访问）.
func AccountTestEndpointModeOrder(source ManualTestModeSource) []string {
	defaultMode := source.HealthCheckEndpointMode
	unique := func(modes ...string) []string {
		seen := map[string]bool{}
		out := []string{}
		for _, mode := range modes {
			if mode == "" || seen[mode] {
				continue
			}
			// 2026-11-20 协议补齐批：向量/重排暂无人工测试请求模板（前端
			// testEndpointModeProtocol 同口径不映射），即使被保存为健康检查
			// 形态也不进入手工测试选项，避免 UI 发起未实现的测试请求。
			if mode == "embeddings_json" || mode == "rerank_json" {
				continue
			}
			seen[mode] = true
			out = append(out, mode)
		}
		return out
	}
	// 形态顺序统一流式优先（AI账户检查模型与人工测试设计 §5 2026-10-19 定案）：
	// 同一协议内 _sse 恒先于 _json，账户已保存的 healthCheckEndpointMode 仍置顶。
	switch {
	case accountscore.IsAnthropicProtocolProfileOf(source.predicate()):
		return unique(defaultMode, "messages_sse", "messages_json")
	case accountscore.IsGeminiProtocolProfileOf(source.predicate()):
		return unique(defaultMode, "interactions_sse", "generate_content_sse", "interactions_json", "generate_content_json")
	default:
		return unique(defaultMode, "chat_sse", "responses_sse", "chat_json", "responses_json")
	}
}

// ---- model mapping resolution (openai-v1/model-mapping.ts subset) ----

// GeminiOpenAIChatV1BetaProfile mirrors the pinned gemini openai-chat profile
// token（原根包私有常量，子域化导出）.
const GeminiOpenAIChatV1BetaProfile = "profile_gemini_openai_chat_v1beta"

// ResolvedTestModelMapping mirrors the resolved upstream mapping projection
// （原根包私有类型 resolvedTestModelMapping，字段随子域化导出）.
type ResolvedTestModelMapping struct {
	UpstreamModel          string
	UpstreamEndpointFamily string
	// TargetMatchMode 是映射目标的匹配模式（exact / prefix）。prefix 目标的
	// UpstreamModel 已按请求后缀替换为具体出站名，调用方在目录缺失时可依据
	// 该模式确认目标支持项是账户声明的通配项。
	TargetMatchMode string
}

// IsTestMappingSourceFamily mirrors the source family gate
// （原根包私有函数，根包测试经由转发访问）.
func IsTestMappingSourceFamily(value string) bool {
	switch value {
	case "chat_completions", "responses", "messages", "generate_content", "stream_generate_content":
		return true
	}
	return false
}

// IsOpenAIModelMappingRuntimeConversionSupported mirrors the same-named
// helper (model-mapping.ts; also ported in gatewayopenai/mapping.go)
// （原根包私有函数，根包测试经由转发访问）. 转换支持收敛为 §5.2 7 pair 协议
// 等价判定（同族改名 + Gemini stream_generate_content→generate_content 归一）；
// legacy hybrid 跨协议转换矩阵与 responses→chat_completions bridge 已随协议面
// 收窄（2026-11-05/11-07）退役。
func IsOpenAIModelMappingRuntimeConversionSupported(mapping accountscore.ModelMapping, _ ManualTestModeSource) bool {
	src := mapping.SourceEndpointFamily
	upstream := testMappingUpstreamFamily(mapping)
	return src == upstream || (src == "stream_generate_content" && upstream == "generate_content")
}

// testMappingUpstreamModel 返回映射目标支持项名：保存账户读库已镜像
// UpstreamModel；草稿信封只携带 v27 targetSupportedModel，空值时回退。
func testMappingUpstreamModel(mapping accountscore.ModelMapping) string {
	if value := strings.TrimSpace(mapping.UpstreamModel); value != "" {
		return value
	}
	return strings.TrimSpace(mapping.TargetSupportedModel)
}

// testMappingUpstreamFamily 返回映射目标协议族：UpstreamEndpointFamily 优先，
// 草稿信封回退 targetEndpointFamily。
func testMappingUpstreamFamily(mapping accountscore.ModelMapping) string {
	if value := strings.TrimSpace(mapping.UpstreamEndpointFamily); value != "" {
		return value
	}
	return strings.TrimSpace(mapping.TargetEndpointFamily)
}

// testMappingTargetMatchMode 由目标名末尾单星推导目标模式，仅用于旧行/
// 草稿信封缺失 match_mode 的兼容分支（§5.2/§6.3）。
func testMappingTargetMatchMode(upstreamModel string) string {
	if strings.HasSuffix(strings.TrimSpace(upstreamModel), "*") {
		return accountscore.SupportMatchModePrefix
	}
	return accountscore.SupportMatchModeExact
}

// testMappingTargetMatchModeForRow 优先使用读库投影的支持项 match_mode；
// 字段缺失时回退按目标名推导，词表外值返回空串由调用方跳过该行。
func testMappingTargetMatchModeForRow(mapping accountscore.ModelMapping, upstreamModel string) string {
	mode := strings.TrimSpace(mapping.TargetMatchMode)
	if mode == "" {
		return testMappingTargetMatchMode(upstreamModel)
	}
	switch mode {
	case accountscore.SupportMatchModeExact, accountscore.SupportMatchModePrefix:
		return mode
	}
	return ""
}

// testMappingSourceMatchMode 归一映射源模式：空值按 exact；词表外值返回
// false，调用方跳过该行（与共享 accountmodel.Resolve 的行准入同口径）。
func testMappingSourceMatchMode(mapping accountscore.ModelMapping) (string, bool) {
	switch mode := strings.TrimSpace(mapping.SourceMatchMode); mode {
	case "", accountscore.SupportMatchModeExact:
		return accountscore.SupportMatchModeExact, true
	case accountscore.SupportMatchModePrefix:
		return accountscore.SupportMatchModePrefix, true
	default:
		return "", false
	}
}

func testMappingPrefixBody(pattern string) (string, bool) {
	trimmed := strings.TrimSpace(pattern)
	if !strings.HasSuffix(trimmed, "*") {
		return "", false
	}
	body := trimmed[:len(trimmed)-1]
	if body == "" || strings.Contains(body, "*") {
		return "", false
	}
	return body, true
}

// ResolveTestAccountModelMapping mirrors resolveOpenAIAccountModelMapping for
// the options path (Go ModelMapping rows never carry the runtime-only
// explicit_hybrid_route source, so that guard has no DB-reachable input).
// 解析口径与网关 accountmodel.Resolve 的映射分支一致：exact 源优先，其次最长
// prefix 源；exact 源只能指向 exact 目标，prefix 源可指向 exact 或 prefix 目标
// （prefix 目标做 §6.3 后缀替换）。返回的 UpstreamModel 是具体出站名。
func ResolveTestAccountModelMapping(source ManualTestModeSource, model, sourceFamily string) *ResolvedTestModelMapping {
	if model == "" || sourceFamily == "" || !IsTestMappingSourceFamily(sourceFamily) {
		return nil
	}
	if source.ProviderProtocolProfileID == GeminiOpenAIChatV1BetaProfile && sourceFamily == "messages" {
		return nil
	}
	// 映射侧解析复用共享 accountmodel.ResolveMapping（与网关运行时、探针同一
	// 实现）：exact 源优先，其次最长 prefix 源；exact 源只能指向 exact 目标，
	// prefix 源可指向 exact 或 prefix 目标（§6.3 后缀替换）。
	mappings := make([]platformaccountmodel.Mapping, 0, len(source.ModelMappings))
	for index := range source.ModelMappings {
		mapping := source.ModelMappings[index]
		if mapping.Enabled != nil && !*mapping.Enabled {
			continue
		}
		sourceMode, ok := testMappingSourceMatchMode(mapping)
		if !ok {
			continue
		}
		upstreamModel := testMappingUpstreamModel(mapping)
		targetMode := testMappingTargetMatchModeForRow(mapping, upstreamModel)
		if targetMode == "" {
			continue
		}
		mappings = append(mappings, platformaccountmodel.Mapping{
			SourceModel:          strings.TrimSpace(mapping.SourceModel),
			SourceMatchMode:      sourceMode,
			SourceEndpointFamily: strings.TrimSpace(mapping.SourceEndpointFamily),
			TargetModel:          upstreamModel,
			TargetMatchMode:      targetMode,
			TargetEndpointFamily: testMappingUpstreamFamily(mapping),
			Enabled:              true,
		})
	}
	resolution, ok := platformaccountmodel.ResolveMapping(model, sourceFamily, source.SupportedModels, mappings)
	if !ok {
		return nil
	}
	return &ResolvedTestModelMapping{
		UpstreamModel:          resolution.OutboundModel,
		UpstreamEndpointFamily: resolution.TargetEndpointFamily,
		TargetMatchMode:        resolution.TargetMatchMode,
	}
}

// ---- test catalog reads ----

// Catalog scope tokens（原根包私有常量，子域化导出）.
const (
	CatalogScopeBuiltIn = "built_in"
	CatalogScopeGlobal  = "global"
)

// TestOptionRow mirrors ProviderModelOptionRow (the projection the options
// merge consumes)
// （原根包私有类型 testOptionRow，字段随子域化导出）.
type TestOptionRow struct {
	Provider              string
	Model                 string
	Scope                 string
	Mode                  string
	ReleaseDate           string
	SupportedAPIProtocols []string
}

// TestCatalogItem mirrors ProviderModelTestCatalogItem (protocolsOnly
// projection: model + mode + supported protocols)
// （原根包私有类型 testCatalogItem，字段随子域化导出）.
type TestCatalogItem struct {
	Model                 string
	Mode                  string
	SupportedAPIProtocols []string
}

// TestCatalogSourceCodes mirrors providerModelSourceCodesAsync for the
// providerCode branch (modelCatalogSourceProviderCodesAsync)
// （原根包私有方法 testCatalogSourceCodes，根包测试经由 Store 转发访问）.
// B4 ⑧：与 providers.modelCatalogSourceProviderCodes 同构单值归一（设计 §3：
// vendor_code 即目录归属维度，旧「openai 兼容目标聚合协议子供应商目录」与
// hybrid 三族目录池的源扩展随 providers/provider_protocol_profiles 退役拆除
// ——源码恒为归一化后的单值；hybrid/openai 不在 vendors 值域，目录查询自然
// 返回空）。
func (s *Service) TestCatalogSourceCodes(_ context.Context, providerCode string) ([]string, error) {
	normalized := accountscore.NormalizeProviderToken(providerCode)
	if normalized == "" {
		return []string{}, nil
	}
	return []string{normalized}, nil
}

// DedupeTestStrings keeps first-occurrence order
// （原根包私有函数 dedupeTestStrings，根包测试经由转发访问）.
func DedupeTestStrings(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// testCatalogAvailability mirrors the availability filter shared by the
// test-catalog reads (active + visible + not shutdown).
func (s *Service) testCatalogAvailability() string {
	return ` AND status = 'active'
		AND catalog_visible = TRUE
		AND (shutdown_date IS NULL OR trim(shutdown_date) = '' OR shutdown_date > ` + s.TestTodayText() + `)`
}

// TestTodayText renders the SQL "today" literal (CURRENT_DATE::text),
// mirroring the providers slice helper
// （原根包自由函数 testTodayText(s *Store)，子域化改为 Service 方法）.
func (s *Service) TestTodayText() string {
	return "CURRENT_DATE::text"
}

// NormalizeTestProviderCodeList mirrors the provider-code list normalization
// （原根包私有函数，根包测试经由转发访问）.
func NormalizeTestProviderCodeList(codes []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, code := range codes {
		token := accountscore.NormalizeProviderToken(code)
		if token == "" || seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

// testCatalogOrder 是测试目录 loader 的排序模式（私有枚举，不暴露到 HTTP/JSON）.
type testCatalogOrder int

const (
	// testCatalogOrderOptions 供列表/选项合并：selected 置顶、release date 优先.
	testCatalogOrderOptions testCatalogOrder = iota
	// testCatalogOrderExact 供单模型解析：保持旧 CollectTestCatalogCandidates
	// 的行序，FindTestCatalogItem 的 winner 规则依赖该顺序.
	testCatalogOrderExact
)

// loadBuiltInTestCatalogRows 是 builtin 臂的唯一数据源：列表选项与单模型解析
// 共用同一 WHERE/参数拼装，仅排序模式不同。catalog_visible/status/shutdown
// 可用性过滤由 testCatalogAvailability 承载（与 providers.listBuiltInCatalogModels
// 同键同谓词；列名 public_model 即目录模型名）。
func (s *Service) loadBuiltInTestCatalogRows(ctx context.Context, providerCodes []string, exactModel string, order testCatalogOrder, query ManualTestOptionsQuery) ([]TestOptionRow, error) {
	codes := NormalizeTestProviderCodeList(providerCodes)
	if len(codes) == 0 {
		return []TestOptionRow{}, nil
	}
	clauses := []string{"scope = 'builtin'", "vendor_code IN (" + accountscore.Placeholders(len(codes)) + ")"}
	args := append([]any{}, accountscore.AnySlice(codes)...)
	if trimmed := strings.TrimSpace(exactModel); trimmed != "" {
		clauses = append(clauses, "public_model = ?")
		args = append(args, trimmed)
	}
	args = s.appendTestOptionTextFilter(&clauses, args, query)
	args = append(args, selectedOrderArgs(query)...)
	orderClause := ""
	if order == testCatalogOrderExact {
		// 旧 CollectTestCatalogCandidates 的 builtin 行序；exactModel 精确匹配
		// 后同名字符串一致，lower(public_model) 与旧 public_model 等价。
		orderClause = "vendor_code ASC, catalog_order ASC, lower(public_model) ASC, id ASC"
	} else {
		orderClause = testSelectedOrderClause(query) + `CASE WHEN release_date IS NULL OR trim(release_date) = '' THEN 1 ELSE 0 END ASC,
			release_date DESC, lower(public_model) ASC, vendor_code ASC, id ASC`
	}
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT COALESCE(vendor_code, '') AS provider_code, public_model AS model, supported_endpoint_modes_json, release_date
		FROM `+s.store.Table("models")+`
		WHERE `+strings.Join(clauses, " AND ")+s.testCatalogAvailability()+`
		ORDER BY `+orderClause), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTestOptionRows(rows, CatalogScopeBuiltIn)
}

// loadCustomTestCatalogRows 是 custom 臂（scope='global'）的唯一数据源：
// personal 目录退役后不再读取 models.system_account_id；custom 臂无
// catalog_visible 过滤（沿旧 custom_provider_models 语义）。
func (s *Service) loadCustomTestCatalogRows(ctx context.Context, providerCodes []string, exactModel string, order testCatalogOrder, query ManualTestOptionsQuery) ([]TestOptionRow, error) {
	codes := NormalizeTestProviderCodeList(providerCodes)
	if len(codes) == 0 {
		return []TestOptionRow{}, nil
	}
	clauses := []string{"vendor_code IN (" + accountscore.Placeholders(len(codes)) + ")", "scope = 'global'"}
	args := append([]any{}, accountscore.AnySlice(codes)...)
	if trimmed := strings.TrimSpace(exactModel); trimmed != "" {
		clauses = append(clauses, "public_model = ?")
		args = append(args, trimmed)
	}
	args = s.appendTestOptionTextFilter(&clauses, args, query)
	args = append(args, selectedOrderArgs(query)...)
	orderClause := ""
	if order == testCatalogOrderExact {
		// 旧 CollectTestCatalogCandidates 的 custom 行序。
		orderClause = "vendor_code ASC, scope ASC, lower(public_model) ASC, id ASC"
	} else {
		orderClause = testSelectedOrderClause(query) + `CASE WHEN release_date IS NULL OR trim(release_date) = '' THEN 1 ELSE 0 END ASC,
			release_date DESC, lower(public_model) ASC, vendor_code ASC, scope ASC, id ASC`
	}
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT COALESCE(vendor_code, '') AS provider_code, public_model AS model, scope, supported_endpoint_modes_json, release_date
		FROM `+s.store.Table("models")+`
		WHERE `+strings.Join(clauses, " AND ")+` AND status = 'active'
		AND (shutdown_date IS NULL OR trim(shutdown_date) = '' OR shutdown_date > `+s.TestTodayText()+`)
		ORDER BY `+orderClause), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTestOptionRows(rows, "")
}

// loadTestCatalogRows 是人工测试目录的单一 entry：列表选项与单模型能力解析
// 共用同一组 loader，先 builtin 后 custom（custom 恒为 scope='global'）。
func (s *Service) loadTestCatalogRows(ctx context.Context, builtInCodes, sourceCodes []string, exactModel string, order testCatalogOrder, query ManualTestOptionsQuery) ([]TestOptionRow, error) {
	builtIn, err := s.loadBuiltInTestCatalogRows(ctx, builtInCodes, exactModel, order, query)
	if err != nil {
		return nil, err
	}
	custom, err := s.loadCustomTestCatalogRows(ctx, sourceCodes, exactModel, order, query)
	if err != nil {
		return nil, err
	}
	return append(builtIn, custom...), nil
}

// ListBuiltInTestCatalogOptions mirrors listBuiltInProviderModelOptionsAsync
// （原根包私有方法 listBuiltInTestCatalogOptions，根包测试经由 Store 转发访问）.
// options 模式薄包装，语义与旧实现一致。
func (s *Service) ListBuiltInTestCatalogOptions(ctx context.Context, providerCodes []string, query ManualTestOptionsQuery) ([]TestOptionRow, error) {
	return s.loadBuiltInTestCatalogRows(ctx, providerCodes, "", testCatalogOrderOptions, query)
}

// ListCustomTestCatalogOptions mirrors listCustomProviderModelOptionsAsync
// （原根包私有方法 listCustomTestCatalogOptions，根包测试经由 Store 转发访问）.
// options 模式薄包装，custom 行恒为 scope='global'。
func (s *Service) ListCustomTestCatalogOptions(ctx context.Context, providerCodes []string, query ManualTestOptionsQuery) ([]TestOptionRow, error) {
	return s.loadCustomTestCatalogRows(ctx, providerCodes, "", testCatalogOrderOptions, query)
}

// the (selectedIds OR keyword LIKE) clause is pushed only when a keyword is
// present. models 单表列名 public_model（WHERE 阶段不可引用 SELECT 别名 model）。
func (s *Service) appendTestOptionTextFilter(clauses *[]string, args []any, query ManualTestOptionsQuery) []any {
	if query.Keyword == "" {
		return args
	}
	parts := []string{}
	if len(query.SelectedIDs) > 0 {
		parts = append(parts, "public_model IN ("+accountscore.Placeholders(len(query.SelectedIDs))+")")
		for _, id := range query.SelectedIDs {
			args = append(args, id)
		}
	}
	parts = append(parts, "lower(public_model) LIKE ?")
	args = append(args, "%"+strings.ToLower(query.Keyword)+"%")
	*clauses = append(*clauses, "("+strings.Join(parts, " OR ")+")")
	return args
}

// testSelectedOrderClause 把已选模型置顶。必须用物理列 public_model：PG 的
// ORDER BY 别名只能独立引用、不能出现在表达式里，`CASE WHEN model IN (...)`
// 会按 FROM 表解析 model 列（SQLSTATE 42703）。
func testSelectedOrderClause(query ManualTestOptionsQuery) string {
	if len(query.SelectedIDs) == 0 {
		return ""
	}
	return "CASE WHEN public_model IN (" + accountscore.Placeholders(len(query.SelectedIDs)) + ") THEN 0 ELSE 1 END, "
}

func selectedOrderArgs(query ManualTestOptionsQuery) []any {
	out := []any{}
	for _, id := range query.SelectedIDs {
		out = append(out, id)
	}
	return out
}

func scanTestOptionRows(rows *sql.Rows, fixedScope string) ([]TestOptionRow, error) {
	items := []TestOptionRow{}
	for rows.Next() {
		var row TestOptionRow
		var endpointModesJSON, releaseDate sql.NullString
		var scope sql.NullString
		var err error
		if fixedScope != "" {
			err = rows.Scan(&row.Provider, &row.Model, &endpointModesJSON, &releaseDate)
			row.Scope = fixedScope
		} else {
			err = rows.Scan(&row.Provider, &row.Model, &scope, &endpointModesJSON, &releaseDate)
			row.Scope = scope.String
		}
		if err != nil {
			return nil, err
		}
		// 旧 (mode, supported_api_protocols_json) 物理列已并入 models 单表的
		// supported_endpoint_modes_json，读侧逆映射派生（与 providers 目录投影
		// 同源，管理面/chat 面/测试面不漂移）。
		row.Mode, row.SupportedAPIProtocols = providers.DeriveLegacyModeAndProtocols(TestParseJSONArray(endpointModesJSON))
		row.ReleaseDate = releaseDate.String
		items = append(items, row)
	}
	return items, rows.Err()
}

// FindTestCatalogItem mirrors findProviderModelTestCatalogItemAsync
// (protocolsOnly projection: model + mode + supported protocols; the winner
// of the scope-priority merge ordered by the test-catalog comparator)
// （原根包私有方法 findTestCatalogItem，根包测试经由 Store 转发访问）.
func (s *Service) FindTestCatalogItem(ctx context.Context, providerCode, model string) (*TestCatalogItem, error) {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return nil, nil
	}
	sourceCodes, err := s.TestCatalogSourceCodes(ctx, providerCode)
	if err != nil {
		return nil, err
	}
	if len(sourceCodes) == 0 {
		return nil, nil
	}
	rows, err := s.loadTestCatalogRows(ctx, sourceCodes, sourceCodes, trimmed, testCatalogOrderExact, ManualTestOptionsQuery{})
	if err != nil {
		return nil, err
	}
	return selectTestCatalogItem(rows), nil
}

func selectTestCatalogItem(rows []TestOptionRow) *TestCatalogItem {
	if len(rows) == 0 {
		return nil
	}
	// mergeProviderModelTestCatalogItems: scope priority first, later wins
	// ties; then compareProviderModelTestCatalogItems (release date desc).
	winner := rows[0]
	for _, row := range rows {
		if TestCatalogScopePriority(row.Scope) >= TestCatalogScopePriority(winner.Scope) {
			winner = row
		}
	}
	for _, row := range rows {
		if TestCatalogScopePriority(row.Scope) != TestCatalogScopePriority(winner.Scope) {
			continue
		}
		leftDate, rightDate := TestCatalogReleaseDate(row.ReleaseDate), TestCatalogReleaseDate(winner.ReleaseDate)
		if leftDate != "" && rightDate != "" && leftDate != rightDate && leftDate > rightDate {
			winner = row
		}
	}
	return &TestCatalogItem{
		Model:                 winner.Model,
		Mode:                  winner.Mode,
		SupportedAPIProtocols: winner.SupportedAPIProtocols,
	}
}

// ModelHealthCatalog reads just the provider/model pairs needed on the page.
// Use the same builtin/global visibility, ordering and winner as exact lookup.
func ModelHealthCatalog(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, requested map[string]map[string]bool) (map[string]map[string]*TestCatalogItem, error) {
	out := map[string]map[string]*TestCatalogItem{}
	if len(requested) == 0 {
		return out, nil
	}
	input, err := json.Marshal(requested)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT m.vendor_code, m.public_model, m.scope, m.supported_endpoint_modes_json, m.release_date
		FROM jsonb_each($1::jsonb) vendor
		CROSS JOIN LATERAL jsonb_object_keys(vendor.value) name(model)
		JOIN juhe_business.models m ON m.vendor_code=vendor.key AND m.public_model=name.model
		WHERE (m.scope='global' OR (m.scope='builtin' AND m.catalog_visible))
		  AND m.status='active' AND (m.shutdown_date IS NULL OR trim(m.shutdown_date)='' OR m.shutdown_date>CURRENT_DATE::text)
		ORDER BY m.vendor_code, m.public_model, m.scope, CASE WHEN m.scope='builtin' THEN m.catalog_order END, m.id`, string(input))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries, err := scanTestOptionRows(rows, "")
	if err != nil {
		return nil, err
	}
	for len(entries) > 0 {
		key, n := entries[0], 1
		for n < len(entries) && entries[n].Provider == key.Provider && entries[n].Model == key.Model {
			n++
		}
		if out[key.Provider] == nil {
			out[key.Provider] = map[string]*TestCatalogItem{}
		}
		out[key.Provider][key.Model] = selectTestCatalogItem(entries[:n])
		entries = entries[n:]
	}
	return out, nil
}

// TestCatalogScopePriority mirrors the scope priority of the merge
// （原根包私有函数，根包测试经由转发访问）.
func TestCatalogScopePriority(scope string) int {
	if scope == CatalogScopeGlobal {
		return 2
	}
	return 1
}

// TestCatalogReleaseDate normalizes the release-date prefix
// （原根包私有函数，根包测试经由转发访问）.
func TestCatalogReleaseDate(value string) string {
	normalized := strings.TrimSpace(value)
	if len(normalized) >= 10 {
		normalized = normalized[:10]
	}
	if len(normalized) != 10 {
		return ""
	}
	return normalized
}

// ---- options assembly (account-test-options.service.ts) ----

// AccountManualTestOptions mirrors accountManualTestOptionsAsync.
func (s *Service) AccountManualTestOptions(ctx context.Context, account *ManualTestContext, query ManualTestOptionsQuery) ([]ManualTestOption, error) {
	options, _, err := s.AccountManualTestOptionsWithTotal(ctx, account, query)
	return options, err
}

// AccountManualTestOptionsWithTotal 是 AccountManualTestOptions 的元数据变体
// （T23）：total 为目录合并/去重后、limit 截断前的候选总数（与 providers
// /models/options 同口径），供端点顶层 hasMore 使用。
func (s *Service) AccountManualTestOptionsWithTotal(ctx context.Context, account *ManualTestContext, query ManualTestOptionsQuery) ([]ManualTestOption, int, error) {
	systemAccountID := account.OwnerSystemAccountID
	if systemAccountID == "" {
		return nil, 0, &accountscore.ValidationError{Message: "账户归属数据异常，无法读取测试模型"}
	}
	selectedIDs := append([]string{}, query.SelectedIDs...)
	if healthModel := strings.TrimSpace(account.HealthCheckModel); healthModel != "" {
		if !accountscore.ContainsString(selectedIDs, healthModel) {
			selectedIDs = append(selectedIDs, healthModel)
		}
	}
	sourceCodes, err := s.TestCatalogSourceCodes(ctx, account.ProviderCode)
	if err != nil {
		return nil, 0, err
	}
	optionQuery := ManualTestOptionsQuery{Keyword: query.Keyword, Limit: query.Limit, SelectedIDs: selectedIDs}
	// 目录来源恒为账户 vendor 的 builtin 目录：generic_http 账户的
	// account_supported_models 回落来源已随通用连接器退场删除（供应商与上游
	// 协议面重构设计 §3/§4）。vendor 缺失的历史账户得到空候选。
	catalogRows, err := s.loadTestCatalogRows(ctx, sourceCodes, sourceCodes, "", testCatalogOrderOptions, optionQuery)
	if err != nil {
		return nil, 0, err
	}
	source := account.ModeSource()
	eligible := []TestOptionRow{}
	// known 覆盖全部目录行（含不满足测试形态的行）：目录里已有的模型由其目录
	// 行决定资格（audio 行整体排除等），不得因账户声明而合成空协议行绕开。
	known := map[string]bool{}
	for _, row := range catalogRows {
		known[row.Model] = true
		if IsAccountManualTestModel(TestCatalogItem{Model: row.Model, Mode: row.Mode, SupportedAPIProtocols: row.SupportedAPIProtocols}, source) {
			eligible = append(eligible, row)
		}
	}
	// 账户/草稿 exact 支持项（含目录外自定义模型）并入候选：目录是字典不是
	// 门禁（自定义模型与模型映射设计 §3/§5.4）。与目录行同名时以目录行为准
	// （目录行携带真实 mode/协议，请求形态按目录能力收敛）；目录外名合成空
	// 协议行，形态由账户声明集推导。prefix 模式不是具体模型，不进入候选。
	pinned := []string{}
	for _, name := range ExactSupportedModelNames(source.SupportedModels) {
		if known[name] {
			continue
		}
		if !IsAccountManualTestModel(TestCatalogItem{Model: name}, source) {
			continue
		}
		known[name] = true
		pinned = append(pinned, name)
		eligible = append(eligible, TestOptionRow{Provider: account.ProviderCode, Model: name})
	}
	optionQuery.PinnedIDs = pinned
	options, total := MergeTestOptionRowsWithTotal(eligible, optionQuery)
	cache := map[string]*TestCatalogItem{}
	resolved := []ManualTestOption{}
	for _, option := range options {
		modes, err := s.manualTestEndpointModesForTargetModel(ctx, source, TestCatalogItem{
			Model:                 option.Model,
			Mode:                  option.Mode,
			SupportedAPIProtocols: option.Protocols,
		}, cache)
		if err != nil {
			return nil, 0, err
		}
		if len(modes) > 0 {
			resolved = append(resolved, ManualTestOption{ID: option.Model, Name: option.Model, TestEndpointModes: modes})
		}
	}
	return resolved, total, nil
}

// ModeSource projects the context onto the endpoint-mode resolution input
// （原根包私有方法 modeSource，根包路由经由转发访问）.
func (a *ManualTestContext) ModeSource() ManualTestModeSource {
	return ManualTestModeSource{
		AccountID:                 a.FactAccountID,
		ProviderCode:              a.ProviderCode,
		ProviderProtocolProfileID: a.ProviderProtocolProfileID,
		ProtocolCode:              a.ProtocolCode,
		ProtocolVersion:           a.ProtocolVersion,
		HealthCheckEndpointMode:   a.HealthCheckEndpointMode,
		SupportedEndpointModes:    a.SupportedEndpointModes,
		SupportedModels:           a.SupportedModels,
		ModelMappings:             a.ModelMappings,
	}
}

// MergedTestOption mirrors the merged option row of the options assembly
// （原根包私有类型 mergedTestOption，字段随子域化导出）.
type MergedTestOption struct {
	Model     string
	Mode      string
	Protocols []string
}

// MergeTestOptionRows mirrors mergeProviderModelOptionRows (keyword/selected
// filter, dedupe with scope priority, release-date ordering, selected-aware
// limit)
// （原根包私有函数，根包测试经由转发访问）.
func MergeTestOptionRows(rows []TestOptionRow, query ManualTestOptionsQuery) []MergedTestOption {
	options, _ := MergeTestOptionRowsWithTotal(rows, query)
	return options
}

// MergeTestOptionRowsWithTotal 是 MergeTestOptionRows 的元数据变体（T23）：
// total 为 keyword/selected 过滤与去重后、limit 截断前的候选总数，供
// test-options 端点顶层 hasMore = total > 返回条数。旧函数保持数组返回值，
// 既有调用方与断言零破坏。
func MergeTestOptionRowsWithTotal(rows []TestOptionRow, query ManualTestOptionsQuery) ([]MergedTestOption, int) {
	selected := map[string]bool{}
	for _, id := range query.SelectedIDs {
		selected[id] = true
	}
	keyword := strings.ToLower(query.Keyword)
	byModel := map[string]TestOptionRow{}
	order := []string{}
	for _, row := range rows {
		row.Provider = strings.TrimSpace(row.Provider)
		row.Model = strings.TrimSpace(row.Model)
		// 只以 model 身份判空（registry 注册厂商的目录行 provider 恒非空；空 vendor
		// 历史行也不因 provider 投影为空串被整行丢弃）。
		if row.Model == "" {
			continue
		}
		if keyword != "" && !strings.Contains(strings.ToLower(row.Model), keyword) && !selected[row.Model] {
			continue
		}
		existing, ok := byModel[row.Model]
		if !ok {
			order = append(order, row.Model)
			byModel[row.Model] = row
			continue
		}
		if OptionScopePriorityValue(row.Scope) > OptionScopePriorityValue(existing.Scope) {
			byModel[row.Model] = row
		}
	}
	sort.SliceStable(order, func(left, right int) bool {
		leftRow, rightRow := byModel[order[left]], byModel[order[right]]
		leftDate, rightDate := NormalizedOptionReleaseDate(leftRow.ReleaseDate), NormalizedOptionReleaseDate(rightRow.ReleaseDate)
		if leftDate != "" && rightDate != "" && leftDate != rightDate {
			return leftDate > rightDate
		}
		if leftDate != "" && rightDate == "" {
			return true
		}
		if leftDate == "" && rightDate != "" {
			return false
		}
		if cmp := strings.Compare(leftRow.Model, rightRow.Model); cmp != 0 {
			return cmp < 0
		}
		return strings.Compare(leftRow.Provider, rightRow.Provider) < 0
	})
	// pinned（账户/草稿 exact 支持项）参与排序与 keyword 过滤，但不受 limit
	// 截断：账户已声明的模型即使排在目录尾部也必须可见，且不占用目录名额。
	pinned := map[string]bool{}
	for _, id := range query.PinnedIDs {
		pinned[id] = true
	}
	visible := map[string]bool{}
	for id := range selected {
		visible[id] = true
	}
	admitted := 0
	for _, model := range order {
		if visible[model] || (admitted >= query.Limit && !pinned[model]) {
			continue
		}
		visible[model] = true
		if !pinned[model] {
			admitted++
		}
	}
	options := []MergedTestOption{}
	for _, model := range order {
		if !visible[model] {
			continue
		}
		options = append(options, MergedTestOption{Model: model, Mode: byModel[model].Mode, Protocols: byModel[model].SupportedAPIProtocols})
	}
	return options, len(order)
}

// OptionScopePriorityValue mirrors the option scope priority
// （原根包私有函数，根包测试经由转发访问）.
func OptionScopePriorityValue(scope string) int {
	if scope == CatalogScopeGlobal {
		return 2
	}
	return 1
}

// NormalizedOptionReleaseDate validates the YYYY-MM-DD prefix
// （原根包私有函数，根包测试经由转发访问）.
func NormalizedOptionReleaseDate(value string) string {
	normalized := strings.TrimSpace(value)
	if len(normalized) > 10 {
		normalized = normalized[:10]
	}
	if len(normalized) != 10 || normalized[4] != '-' || normalized[7] != '-' {
		return ""
	}
	for index, char := range normalized {
		if index == 4 || index == 7 {
			continue
		}
		if char < '0' || char > '9' {
			return ""
		}
	}
	month := (int(normalized[5]-'0') * 10) + int(normalized[6]-'0')
	day := (int(normalized[8]-'0') * 10) + int(normalized[9]-'0')
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return ""
	}
	return normalized
}

// AccountManualTestModelCapabilities mirrors
// accountManualTestModelCapabilitiesAsync.
func (s *Service) AccountManualTestModelCapabilities(ctx context.Context, account *ManualTestContext, modelInput string) (*ManualTestModelCapabilities, error) {
	model := strings.TrimSpace(modelInput)
	if model == "" {
		return nil, &accountscore.ValidationError{Message: "请选择测试模型"}
	}
	systemAccountID := account.OwnerSystemAccountID
	if systemAccountID == "" {
		return nil, &accountscore.ValidationError{Message: "账户归属数据异常，无法读取测试模型"}
	}
	item, err := s.FindTestCatalogItem(ctx, account.ProviderCode, model)
	if err != nil {
		return nil, err
	}
	source := account.ModeSource()
	if item == nil {
		// 目录外 exact 支持项（自定义模型）：目录是字典不是门禁（自定义模型与
		// 模型映射设计 §3/§5.4），账户已声明即允许人工测试；名字能力未知，按
		// 账户声明形态推导测试形态。
		if !source.supportsExactSupportedModel(model) {
			return nil, &accountscore.ValidationError{Message: fmt.Sprintf("模型不在当前账户供应商可用目录中：%s", model)}
		}
		item = &TestCatalogItem{Model: model}
	}
	if !IsAccountManualTestModel(*item, source) {
		return nil, &accountscore.ValidationError{Message: fmt.Sprintf("模型不在当前账户供应商可用目录中：%s", model)}
	}
	modes, err := s.manualTestEndpointModesForTargetModel(ctx, source, *item, map[string]*TestCatalogItem{})
	if err != nil {
		return nil, err
	}
	if len(modes) == 0 {
		return nil, &accountscore.ValidationError{Message: "账户上游接口能力中没有可用于连接测试的请求形态"}
	}
	return &ManualTestModelCapabilities{ID: item.Model, TestEndpointModes: modes}, nil
}

// ResolveAccountManualTestSelection mirrors resolveAccountManualTestSelectionAsync.
func (s *Service) ResolveAccountManualTestSelection(ctx context.Context, account *ManualTestContext, modelInput, testEndpointMode string) (model, resolvedMode string, err error) {
	model = strings.TrimSpace(modelInput)
	if model == "" {
		return "", "", &accountscore.ValidationError{Message: "请选择测试模型"}
	}
	option, err := s.AccountManualTestModelCapabilities(ctx, account, model)
	if err != nil {
		return "", "", err
	}
	resolvedMode = testEndpointMode
	if resolvedMode == "" && len(option.TestEndpointModes) > 0 {
		resolvedMode = option.TestEndpointModes[0]
	}
	if resolvedMode == "" || !accountscore.ContainsString(option.TestEndpointModes, resolvedMode) {
		requested := testEndpointMode
		if requested == "" {
			requested = "未选择"
		}
		return "", "", &accountscore.ValidationError{Message: fmt.Sprintf("模型 %s 不支持本次检查协议：%s", model, requested)}
	}
	return model, resolvedMode, nil
}

// manualTestEndpointModesForTargetModel mirrors
// accountManualTestEndpointModesForTargetModelAsync.
func (s *Service) manualTestEndpointModesForTargetModel(ctx context.Context, source ManualTestModeSource, item TestCatalogItem, cache map[string]*TestCatalogItem) ([]string, error) {
	return testModesForCatalogItem(source, item, cache, func(model string) (*TestCatalogItem, error) {
		return s.FindTestCatalogItem(ctx, source.ProviderCode, model)
	})
}

// ModelHealthModes uses the same resolution as manual tests, but every lookup
// comes from the current page's catalog batch, including mapped public names.
func ModelHealthModes(source ManualTestModeSource, model string, catalog map[string]*TestCatalogItem) ([]string, error) {
	item := catalog[model]
	if item == nil {
		item = &TestCatalogItem{Model: model}
	}
	if !IsAccountManualTestModel(*item, source) {
		return nil, nil
	}
	return testModesForCatalogItem(source, *item, map[string]*TestCatalogItem{}, func(name string) (*TestCatalogItem, error) {
		return catalog[name], nil
	})
}

func testModesForCatalogItem(source ManualTestModeSource, item TestCatalogItem, cache map[string]*TestCatalogItem, lookup func(string) (*TestCatalogItem, error)) ([]string, error) {
	out := []string{}
	// v8-C 对话协议面排除：图像/视频目录行（mode ∈ {image_generation, video}）
	// 不参与 chat_completions/responses/messages/generate_content 族（含
	// interactions）测试形态；images_json 测试面的图像模型分支不受影响。
	// AccountManualTestEndpointModes 只产出对话族模式，整段跳过等价于逐族排除。
	itemMode := strings.ToLower(strings.TrimSpace(item.Mode))
	itemModeBlocksChatFace := itemMode == "image_generation" || itemMode == "video"
	if !itemModeBlocksChatFace {
		for _, mode := range AccountManualTestEndpointModes(source) {
			if mode == "interactions_json" || mode == "interactions_sse" {
				if testModelSupportsProtocol(item, "interactions") {
					out = append(out, mode)
				}
				continue
			}
			sourceFamily, err := EndpointModeProtocolFamily(mode)
			if err != nil {
				return nil, err
			}
			mapping := ResolveTestAccountModelMapping(source, item.Model, sourceFamily)
			if mapping == nil {
				if testModelSupportsProtocol(item, sourceFamily) {
					out = append(out, mode)
				}
				continue
			}
			upstream := cache[mapping.UpstreamModel]
			if upstream == nil {
				loaded, err := lookup(mapping.UpstreamModel)
				if err != nil {
					return nil, err
				}
				if loaded == nil && (source.supportsExactSupportedModel(mapping.UpstreamModel) ||
					mapping.TargetMatchMode == accountscore.SupportMatchModePrefix) {
					// 映射目标是目录外 exact 支持项（自定义模型）或账户声明的 prefix
					// 支持项（已按请求后缀替换为具体名）：目标已声明即可测，目录缺失
					// 不阻断（自定义模型与模型映射设计 §3/§5.4）。
					loaded = &TestCatalogItem{Model: mapping.UpstreamModel}
				}
				cache[mapping.UpstreamModel] = loaded
				upstream = loaded
			}
			if upstream != nil && testModelSupportsProtocol(*upstream, mapping.UpstreamEndpointFamily) {
				out = append(out, mode)
			}
		}
	}
	if testModelSupportsImagesProtocol(item, source) {
		out = append(out, "images_json")
	}
	// 媒体域连通性测试形态（2026-11-01 用户裁决）：视频目录行经 video_create
	// 密钥连通性探测进入人工测试候选（探针不真实生成视频任务）。
	if testModelSupportsVideoProtocol(item, source) {
		out = append(out, "video_create")
	}
	return out, nil
}

// EndpointModeProtocolFamily mirrors endpointModeProtocol
// （原根包私有函数，根包测试经由转发访问）.
func EndpointModeProtocolFamily(mode string) (string, error) {
	switch mode {
	case "images_json":
		return "", errors.New("图片生成测试不使用文本模型映射协议")
	case "chat_json", "chat_sse":
		return "chat_completions", nil
	case "responses_json", "responses_sse":
		return "responses", nil
	case "messages_json", "messages_sse":
		return "messages", nil
	case "generate_content_sse":
		return "stream_generate_content", nil
	default:
		return "generate_content", nil
	}
}

func testModelSupportsProtocol(item TestCatalogItem, protocol string) bool {
	protocols := item.SupportedAPIProtocols
	return len(protocols) == 0 || accountscore.ContainsString(protocols, protocol)
}

func testModelSupportsImagesProtocol(item TestCatalogItem, source ManualTestModeSource) bool {
	return accountscore.IsOpenAIProtocolProfileOf(source.predicate()) &&
		accountscore.ContainsString(item.SupportedAPIProtocols, "images")
}

// testModelSupportsVideoProtocol 是 2026-11-01 媒体域连通性裁决的视频分支
// （镜像 images 门形状）：api_key + openai 族档案 + 目录行声明 video 协议的
// 行经 video_create 连通性探测保持可测。gemini 原生 google_oauth 视频账户
// 不在本裁决放开面（其上游视频任务寻址非 /contents/generations/tasks 形态）。
func testModelSupportsVideoProtocol(item TestCatalogItem, source ManualTestModeSource) bool {
	return accountscore.IsOpenAIProtocolProfileOf(source.predicate()) &&
		accountscore.ContainsString(item.SupportedAPIProtocols, "video")
}

// IsAccountManualTestModel mirrors the same-named helper
// （原根包私有函数，根包测试经由转发访问）.
func IsAccountManualTestModel(item TestCatalogItem, source ManualTestModeSource) bool {
	// v8-C：目录行模式词表六值（chat/responses/embedding/audio/video/
	// image_generation）。audio 行仍整体排除（既有契约）；image_generation 行
	// 只能经 images_json 测试面的图像分支（images 协议 + api_key 门）或启用
	// 的模型映射进入候选；video 行自 2026-11-01 媒体域连通性裁决起经 video
	// 协议 + api_key 门（video_create 连通性探测）进入候选——对话协议族
	// （chat_completions/responses/messages/generate_content/interactions）与
	// 空协议默认放行不接纳 image_generation/video 行。
	itemMode := strings.ToLower(strings.TrimSpace(item.Mode))
	if itemMode == "audio" {
		return false
	}
	itemModeBlocksChatFace := itemMode == "image_generation" || itemMode == "video"
	if HasEnabledTestModelMapping(source.ModelMappings, item.Model) {
		return true
	}
	protocols := item.SupportedAPIProtocols
	if len(protocols) == 0 {
		return !itemModeBlocksChatFace && itemMode != "image"
	}
	switch {
	case accountscore.IsOpenAIProtocolProfileOf(source.predicate()):
		for _, protocol := range protocols {
			switch protocol {
			case "chat_completions", "responses":
				if !itemModeBlocksChatFace {
					return true
				}
			case "images", "video":
				return true
			}
		}
		return false
	case accountscore.IsAnthropicProtocolProfileOf(source.predicate()):
		return !itemModeBlocksChatFace && accountscore.ContainsString(protocols, "messages")
	case accountscore.IsGeminiProtocolProfileOf(source.predicate()):
		if itemModeBlocksChatFace {
			return false
		}
		for _, protocol := range protocols {
			if protocol == "generate_content" || protocol == "stream_generate_content" || protocol == "interactions" {
				return true
			}
		}
		return false
	}
	return false
}

// HasEnabledTestModelMapping mirrors the enabled-mapping gate
// （原根包私有函数，根包测试经由转发访问）.
func HasEnabledTestModelMapping(mappings []accountscore.ModelMapping, model string) bool {
	for _, mapping := range mappings {
		if mapping.Enabled != nil && !*mapping.Enabled {
			continue
		}
		sourceMode, ok := testMappingSourceMatchMode(mapping)
		if !ok {
			continue
		}
		if sourceMode == accountscore.SupportMatchModeExact {
			if mapping.SourceModel == model {
				return true
			}
			continue
		}
		body, ok := testMappingPrefixBody(mapping.SourceModel)
		if ok && strings.HasPrefix(model, body) && len(model) > len(body) {
			return true
		}
	}
	return false
}

// TestParseJSONArray decodes a JSON string column into the string list
// （原根包私有函数 testParseJSONArray，根包测试经由转发访问）.
func TestParseJSONArray(value sql.NullString) []string {
	out := []string{}
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return out
	}
	var raw []any
	if err := json.Unmarshal([]byte(value.String), &raw); err != nil {
		return out
	}
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}
