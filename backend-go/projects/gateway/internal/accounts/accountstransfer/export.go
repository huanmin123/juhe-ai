package accountstransfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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
	// v3：账户行以 protocolFamily + baseUrl 表达唯一连接，不再携带 type /
	// providerProtocolProfileId / connections[]。
	// v4（2026-12-01 账户协议单选）：账户行新增 protocolFace（一个账户恰好一个
	// 协议：chat 账户 = chat_completions / responses / messages /
	// generate_content，五域账户 = 域名），读取侧只接受 v4——v3 及更早导入包
	// 没有协议字段（等于已不存在的「全部面」），明确拒绝，不向后兼容。
	AccountImportProtocolVersion = 4
	// AccountImportProtocolVersionFamily 是 v5 嵌套父子账户协议（AI账户父子
	// 账户与多Key容器设计 §10.4）：顶层 families[]，父容器字段 + shared +
	// members[]；独立账户仍写 accounts[]。读取侧同时接受 v4/v5。
	AccountImportProtocolVersionFamily = 5
	AccountExportMaxAccounts           = 500
	AccountExportListPageSize          = 200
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

// ExportAccount mirrors AccountExportAccount.
type ExportAccount struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	// ProviderCode 是导出文件协议 v4 的 provider 字段（v4 字段集不动，账户
	// 列表模型系列筛选与 vendor_code 退役设计 §4.1）：水合源换轨为
	// connection_driver_code（值恒等），payload 字段名/列名保持 providerCode
	// 供导入链推断 preset。
	ProviderCode string `json:"providerCode"`
	// ProtocolFamily 是协议族单选（openai/anthropic/gemini/media），与
	// capabilityDomain 一起唯一解析 preset；端点形态由服务端派生。
	ProtocolFamily string `json:"protocolFamily"`
	// ProtocolFace 是账户协议（v4）：chat 账户 = chat_completions / responses /
	// messages / generate_content，五域账户 = 域名；导入侧 chat 行必填且必须
	// 属于解析出的 preset 声明面。
	ProtocolFace string `json:"protocolFace"`
	// Protocols 是支持协议集合（通用中转多协议账户的加法字段，v4 可选）：
	// 单协议账户缺省省略；导入侧携带时按多协议创建。
	Protocols []string `json:"protocols,omitempty"`
	// BaseURL 是账户唯一连接的上游版本根。
	BaseURL string `json:"baseUrl"`
	// CapabilityDomain 是账户能力域（缺省 chat）；非 chat 账户导出时显式
	// 携带，导入侧按该域重新解析预设。
	CapabilityDomain string  `json:"capabilityDomain,omitempty"`
	Status           string  `json:"status"`
	GroupID          *string `json:"groupId,omitempty"`
	GroupName        *string `json:"groupName,omitempty"`
	ProxyRef         *string `json:"proxyRef,omitempty"`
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
	SupportedModels  []accountscore.SupportedModelInput `json:"supportedModels,omitempty"`
	HealthCheckModel *string                            `json:"healthCheckModel,omitempty"`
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
	// Families 是 v5 父容器嵌套段；独立账户导出保持 v4 形状时省略。
	Families []ExportFamily `json:"families,omitempty"`
}

// ExportSummary mirrors the result summary block.
type ExportSummary struct {
	Accounts        int   `json:"accounts"`
	Families        int   `json:"families,omitempty"`
	Proxies         int   `json:"proxies"`
	ProxyPools      int   `json:"proxyPools"`
	SkippedAccounts int   `json:"skippedAccounts"`
	SkippedFamilies int   `json:"skippedFamilies,omitempty"`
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
	FamilyIDs       []string
	MatchedAccounts *int
}

// apiKeyExportCredentialKeys 是导出凭据白名单：多 Key 池三键随多 Key 退役
// 删除（AI账户多key退役与批量多账户创建设计 §5.8），导出只携带单 Key 凭据。
var apiKeyExportCredentialKeys = []string{
	"api_key", "base_url",
	"supported_endpoint_modes", "service_tier_override", "reasoning_effort_override",
	"error_handling_rules", "response_inspection_rules", "quota_recovery_policy",
}

// ExportAccounts mirrors exportAccountsAsImportDocumentAsync: the requested
// ids resolve to scope-visible owner rows in request order, skipped rows are
// counted, and proxy references are materialized once per profile.
func (s *Service) ExportAccounts(ctx context.Context, options ExportOptions, access accountscore.AccessScope) (*ExportResult, error) {
	ctx = accountscore.EnsureCtx(ctx)
	accountIDs := NormalizeExportAccountIDs(options.AccountIDs)
	familyIDs := NormalizeExportAccountIDs(options.FamilyIDs)
	if len(accountIDs) == 0 && len(familyIDs) == 0 {
		return nil, &accountscore.ValidationError{Message: "请选择要导出的 AI 账户"}
	}
	if len(accountIDs)+len(familyIDs) > AccountExportMaxAccounts {
		return nil, &accountscore.ValidationError{Message: fmt.Sprintf("单次最多导出 %d 个项目", AccountExportMaxAccounts)}
	}
	rows := []ExportAccountRow{}
	if len(accountIDs) > 0 {
		var err error
		rows, err = s.loadExportRows(ctx, accountIDs, access)
		if err != nil {
			return nil, err
		}
	}
	byID := map[string]*ExportAccountRow{}
	for index := range rows {
		byID[rows[index].id] = &rows[index]
	}
	ordered := make([]*ExportAccountRow, 0, len(accountIDs))
	for _, id := range accountIDs {
		if row := byID[id]; row != nil {
			// 子账户不按独立账户平铺导出（AI账户父子账户设计 §10.1）：
			// 直接选择子账户 ID 或筛选命中子账户时跳过并计入 skipped，
			// 族关系只能通过父行 families[] 导出保留。
			if row.familyID.Valid && row.familyID.String != "" {
				continue
			}
			ordered = append(ordered, row)
		}
	}
	families, memberProjection, err := s.loadExportFamilies(ctx, familyIDs, access)
	if err != nil {
		return nil, err
	}
	memberCount := 0
	for index := range families {
		memberCount += len(families[index].memberIDs)
	}
	if len(families) > 0 && len(ordered)+memberCount > MaxImportedAccounts {
		return nil, &accountscore.ValidationError{Message: fmt.Sprintf("父子账户导出单次最多 %d 个账户（成员计入上限）", MaxImportedAccounts)}
	}
	if len(ordered) == 0 && len(families) == 0 {
		if len(accountIDs) > 0 {
			return nil, &accountscore.ValidationError{Message: "没有可导出的自有 AI 账户（子账户请通过父账户导出）"}
		}
		return nil, &accountscore.ValidationError{Message: "没有可导出的自有 AI 账户"}
	}

	result := &ExportResult{}
	result.Document.Type = AccountImportProtocolType
	result.Document.Version = AccountImportProtocolVersion
	if len(families) > 0 {
		result.Document.Version = AccountImportProtocolVersionFamily
	}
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
	for index := range families {
		exported, err := s.buildExportFamily(ctx, &families[index], memberProjection, proxyRefs, poolRefs,
			&result.Document.Proxies, &result.Document.ProxyPools)
		if err != nil {
			return nil, err
		}
		result.Document.Families = append(result.Document.Families, exported)
	}
	result.Summary.Accounts = len(result.Document.Accounts) + memberCount
	result.Summary.Families = len(result.Document.Families)
	result.Summary.Proxies = len(result.Document.Proxies)
	result.Summary.ProxyPools = len(result.Document.ProxyPools)
	result.Summary.SkippedAccounts = len(accountIDs) - len(result.Document.Accounts)
	if result.Summary.SkippedAccounts < 0 {
		result.Summary.SkippedAccounts = 0
	}
	result.Summary.SkippedFamilies = len(familyIDs) - len(result.Document.Families)
	if result.Summary.SkippedFamilies < 0 {
		result.Summary.SkippedFamilies = 0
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
	id                     string
	familyID               sql.NullString
	providerCode           string
	name                   string
	notes                  sql.NullString
	Status                 string
	Schedulable            bool
	credentialsEncrypted   string
	healthCheckModel       string
	capabilityDomain       string
	proxyProfileID         sql.NullString
	proxyPoolID            sql.NullString
	availabilitySchedule   sql.NullString
	accountExpiresAt       sql.NullString
	concurrencyLimit       int
	rpmLimit               int
	priority               int
	superPriorityEnabled   bool
	fallbackEnabled        bool
	backgroundProbeEnabled bool
	continuousProbeEnabled bool
	boundGroupID           sql.NullString
	boundGroupName         sql.NullString
	// currentHealthCheckPreset 是档案身份投影 T254 的派生输入：导出协议要求
	// providerProtocolProfileId round-trip，值由健康检查连接 preset 经 registry
	// 派生，不在 accounts 行持久化。
	currentHealthCheckPreset string
	// currentBaseURL 是账户健康检查连接（唯一连接契约下即账户唯一连接）的
	// base_url，导出为 v3 的 baseUrl。
	currentBaseURL string
	// protocolFace 是 accounts.protocol_face（revision 41 起全表非空），2026-12-02
	// 起语义为测试协议，导出为 v4 的 protocolFace。
	protocolFace string
	// protocols 是支持协议集合（通用中转多协议账户），由全部启用连接 modes
	// 反向投影；五域/单协议账户为单元素集合。
	protocols []string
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
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT accounts.id, accounts.family_id, COALESCE(accounts.connection_driver_code, '') AS provider_code,
				accounts.name, accounts.notes,
			accounts.status, accounts.schedulable, accounts.credentials_encrypted,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.store.Table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.capability_domain, accounts.proxy_profile_id,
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
				WHERE export_profile_connection.id = accounts.health_check_connection_id), '') AS current_health_check_preset,
			COALESCE((SELECT export_profile_connection.base_url
				FROM `+s.store.Table("account_connections")+` export_profile_connection
				WHERE export_profile_connection.id = accounts.health_check_connection_id), '') AS current_base_url,
			COALESCE(accounts.protocol_face, '')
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
		if err := rows.Scan(&row.id, &row.familyID, &row.providerCode, &row.name,
			&row.notes, &row.Status, &schedulable, &row.credentialsEncrypted,
			&row.healthCheckModel, &row.capabilityDomain, &row.proxyProfileID,
			&row.proxyPoolID,
			&row.availabilitySchedule, &row.accountExpiresAt, &row.concurrencyLimit,
			&row.rpmLimit,
			&row.priority, &superPriority, &fallback, &backgroundProbe, &continuousProbe,
			&authorizationID, &sourceAccountID, &row.boundGroupID, &row.boundGroupName,
			&row.currentHealthCheckPreset, &row.currentBaseURL, &row.protocolFace); err != nil {
			return nil, err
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.hydrateExportProtocols(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// hydrateExportProtocols 批量投影支持协议集合（去供应商化导出契约）：全部
// 启用连接的 endpoint modes 并集按 preset 反向投影；五域无 modes 保持
// protocol_face 单元素兜底。
func (s *Service) hydrateExportProtocols(ctx context.Context, rows []ExportAccountRow) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.id)
	}
	modeRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT account_connections.account_id,
			COALESCE(account_connections.connection_preset_code, ''),
			COALESCE(endpoint_modes.endpoint_mode, '')
		FROM `+s.store.Table("account_connections")+` account_connections
		LEFT JOIN `+s.store.Table("account_endpoint_modes")+` endpoint_modes
			ON endpoint_modes.connection_id = account_connections.id
		WHERE account_connections.account_id IN (`+accountscore.Placeholders(len(ids))+`)
			AND account_connections.enabled = 1
		ORDER BY account_connections.account_id, account_connections.id`), accountscore.AnySlice(ids)...)
	if err != nil {
		return err
	}
	defer modeRows.Close()
	modesByAccountPreset := map[string]map[string][]string{}
	for modeRows.Next() {
		var accountID, preset, mode string
		if err := modeRows.Scan(&accountID, &preset, &mode); err != nil {
			return err
		}
		if modesByAccountPreset[accountID] == nil {
			modesByAccountPreset[accountID] = map[string][]string{}
		}
		if strings.TrimSpace(mode) != "" {
			modesByAccountPreset[accountID][preset] = append(modesByAccountPreset[accountID][preset], mode)
		} else if _, ok := modesByAccountPreset[accountID][preset]; !ok {
			modesByAccountPreset[accountID][preset] = nil
		}
	}
	if err := modeRows.Err(); err != nil {
		return err
	}
	for index := range rows {
		faces := []string{}
		seen := map[string]bool{}
		for _, family := range []string{contracts.ProtocolFamilyOpenAI, contracts.ProtocolFamilyAnthropic, contracts.ProtocolFamilyGemini} {
			for preset, modes := range modesByAccountPreset[rows[index].id] {
				if presetFamily, ok := contracts.ProtocolFamilyForPreset(preset); !ok || presetFamily != family {
					continue
				}
				for _, face := range contracts.ProtocolFacesForPresetModes(preset, modes) {
					if !seen[face] {
						seen[face] = true
						faces = append(faces, face)
					}
				}
			}
		}
		if len(faces) == 0 && strings.TrimSpace(rows[index].protocolFace) != "" {
			faces = []string{strings.TrimSpace(rows[index].protocolFace)}
		}
		rows[index].protocols = faces
	}
	return nil
}

// buildExportAccount mirrors buildExportAccount + exportAccount's proxy-ref
// materialization（含代理池引用，代理池设计 §8.4）：绑池账户写
// proxyPoolRef="proxy-pool-<id>" 并把池明细去重收集到顶层 proxyPools 段。
func (s *Service) buildExportAccount(ctx context.Context, row *ExportAccountRow, proxyRefs map[string]string, poolRefs map[string]bool, proxies *[]ExportProxy, pools *[]ExportProxyPool) (ExportAccount, error) {
	status := ExportAccountStatus(row)
	protocolFamily, ok := contracts.ProtocolFamilyForPreset(row.currentHealthCheckPreset)
	if !ok {
		return ExportAccount{}, fmt.Errorf("账户 %s 的连接协议无法识别，无法导出", row.id)
	}
	// 协议是账户不可变事实（revision 41 起全表非空）；缺值只可能是未升级到
	// revision 41 的库，fail-closed 而不是导出一个没有协议的 v4 行。
	if strings.TrimSpace(row.protocolFace) == "" {
		return ExportAccount{}, fmt.Errorf("账户 %s 的协议缺失，无法导出（库未完成 revision 41 账户协议单选迁移）", row.id)
	}
	exported := ExportAccount{
		Ref:              row.id,
		Name:             row.name,
		ProviderCode:     row.providerCode,
		ProtocolFamily:   protocolFamily,
		ProtocolFace:     strings.TrimSpace(row.protocolFace),
		BaseURL:          row.currentBaseURL,
		CapabilityDomain: row.capabilityDomain,
		Status:           status,
	}
	if row.providerCode == contracts.VendorGeneric {
		// 通用中转账户导回站点根（连接行存的是按族派生的版本根），导入侧按
		// 协议族重新派生，保证导出/导入 round-trip 同一地址。
		exported.BaseURL = contracts.GenericSiteRootFromConnectionBaseURL(row.currentBaseURL)
		if len(row.protocols) > 1 {
			exported.Protocols = append([]string{}, row.protocols...)
		}
	}
	credentials := accountscore.Credentials{}
	if strings.TrimSpace(row.credentialsEncrypted) != "" {
		if err := accountscore.DecryptJSON(s.store.Secret(), row.credentialsEncrypted, &credentials); err != nil {
			return ExportAccount{}, err
		}
	}
	exported.Credentials = ExportCredentials(credentials)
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

// ExportCredentials mirrors ExportCredentials: the API Key credential whitelist
// with only present, defined keys（OAuth 凭据已退场）。
func ExportCredentials(credentials accountscore.Credentials) accountscore.Credentials {
	keys := apiKeyExportCredentialKeys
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
	FamilyIDs  []string
	Filters    map[string]any
}

// parseExportBody parses the POST /accounts/export request body with the
// accountExportRequestSchema union contract: strict {accountIds} or strict
// {filters}; a body carrying both keys fails both strict branches and renders
// the shared 400 (the registered deferral is closed).
func ParseExportBody(body map[string]any) (ExportBody, bool) {
	for key := range body {
		switch key {
		case "accountIds", "familyIds", "filters":
		default:
			return ExportBody{}, false
		}
	}
	_, hasAccountIDs := body["accountIds"]
	_, hasFamilyIDs := body["familyIds"]
	_, hasFilters := body["filters"]
	if hasFilters && (hasAccountIDs || hasFamilyIDs) {
		// accountExportByIdsRequestSchema / accountExportByFiltersRequestSchema
		// are both .strict(): a body with both keys matches neither branch.
		return ExportBody{}, false
	}
	parseIDs := func(key string) ([]string, bool) {
		raw, exists := body[key]
		if !exists || raw == nil {
			return nil, true
		}
		list, ok := raw.([]any)
		if !ok || len(list) < 1 || len(list) > AccountExportMaxAccounts {
			return nil, false
		}
		ids := []string{}
		for _, item := range list {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, false
			}
			ids = append(ids, text)
		}
		return ids, true
	}
	accountIDs, ok := parseIDs("accountIds")
	if !ok {
		return ExportBody{}, false
	}
	familyIDs, ok := parseIDs("familyIds")
	if !ok {
		return ExportBody{}, false
	}
	if hasAccountIDs || hasFamilyIDs {
		if len(accountIDs)+len(familyIDs) == 0 || len(accountIDs)+len(familyIDs) > AccountExportMaxAccounts {
			return ExportBody{}, false
		}
		return ExportBody{ByIDs: true, AccountIDs: accountIDs, FamilyIDs: familyIDs}, true
	}
	rawFilters, ok := body["filters"].(map[string]any)
	if !ok {
		return ExportBody{}, false
	}
	allowed := map[string]bool{
		"sorts": true, "keyword": true, "modelPrefix": true, "groupId": true,
		"tagIds": true, "status": true, "schedulable": true,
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
	// modelPrefix（模型系列前缀过滤，替代退役的 providerCode 等值键，账户列表
	// 模型系列筛选与 vendor_code 退役设计 §3.1）：字符串类型门，空 / all =
	// 不过滤；长度界 3..60（按字符数，与列表 / options / 公开面同口径；下界 3
	// 为 2026-12-08 用户裁决，见设计 §3.1），越界 400。值语义（厂商展开 /
	// 字面前缀）由列表查询链统一承载。
	if text, ok := rawFilters["modelPrefix"]; ok && text != nil {
		value, isString := text.(string)
		if !isString {
			return ExportBody{}, false
		}
		trimmed := strings.TrimSpace(value)
		if trimmed != "" && trimmed != "all" && (utf8.RuneCountInString(trimmed) < 3 || utf8.RuneCountInString(trimmed) > 60) {
			return ExportBody{}, false
		}
	}
	if text, ok := rawFilters["groupId"]; ok && text != nil {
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
		Page:        page,
		PageSize:    AccountExportListPageSize,
		Keyword:     text("keyword"),
		ModelPrefix: allText("modelPrefix"),
		GroupID:     text("groupId"),
		Status:      s.deps.StatusQueryValue(TextValueOrJoin(filters["status"])),
		Schedulable: s.deps.SchedulableQueryValue(TextValueOrJoin(filters["schedulable"])),
		TagIDs:      TextListOrSingle(filters["tagIds"]),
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
