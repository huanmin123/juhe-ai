package accountstransfer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/proxyresolve"
)

// M09 batch edit slice: the POST /accounts/batch-edit-context +
// POST /accounts/batch-update family ported from
// backend/src/modules/accounts/account-batch-edit.routes.ts,
// account-batch-edit.service.ts, storage/account-batch-edit-context.repository.ts
// and storage/account-batch-update.repository.ts.

// BatchAccessError mirrors AccountBatchUpdateAccessError: the default message
// renders 404, the same-owner-scope variant renders 400 (route mapping).
type BatchAccessError struct{ Message string }

func (e *BatchAccessError) Error() string { return e.Message }

func (e *BatchAccessError) SameScope() bool {
	return strings.Contains(e.Message, "同一系统账户作用域")
}

const (
	BatchAccessDefaultMessage  = "批量编辑账户不存在、不可编辑或不属于同一作用域"
	BatchSameScopeMessage      = "批量编辑账户必须属于同一系统账户作用域"
	BatchRangeMessage          = "批量编辑账户数量必须在 2-100 个之间"
	batchRangeUniqueMessage    = "批量编辑账户数量必须在 2-100 个之间且不能重复"
	BatchDuplicateMessage      = "批量编辑账户不能为空或重复"
	batchRevisionInvalidPrompt = "批量编辑账户配置版本无效"
	BatchFieldsPrompt          = "批量编辑参数无效"
	batchContextPrompt         = "批量编辑上下文参数无效"
)

// BatchVersionConflictError mirrors AccountBatchUpdateVersionConflictError
// (409 账户配置已发生变化，请刷新后重试：{id}).
type BatchVersionConflictError struct{ AccountID string }

func (e *BatchVersionConflictError) Error() string {
	return fmt.Sprintf("账户配置已发生变化，请刷新后重试：%s", e.AccountID)
}

// BatchEditContextField is one AccountBatchEditContextField.
var batchEditContextFields = map[string]bool{
	"supportedModels":        true,
	"modelMappings":          true,
	"supportedEndpointModes": true,
}

// BatchEditContextItem mirrors AccountBatchEditContextItem. Requested fields
// are always rendered (empty arrays included); unrequested fields stay
// omitted, exactly like the Node service, so presence rides on pointers.
type BatchEditContextItem struct {
	ID                        string `json:"id"`
	ConfigRevision            int64  `json:"configRevision"`
	ProviderCode              string `json:"providerCode"`
	ProviderProtocolProfileID string `json:"providerProtocolProfileId"`
	ProtocolCode              string `json:"protocolCode"`
	ProtocolVersion           string `json:"protocolVersion"`
	Type                      string `json:"type"`
	// SupportedModels 是 v2 支持项对象数组（{model, matchMode}，自定义模型与
	// 模型映射设计 §11.5/§11.6：管理 API、批量、克隆与导入 v2 统一对象数组，
	// 不再以字符串数组承载 exact-only 子集）。
	SupportedModels        *[]accountscore.SupportedModelInput `json:"supportedModels,omitempty"`
	ModelMappings          *[]accountscore.ModelMapping        `json:"modelMappings,omitempty"`
	SupportedEndpointModes *[]string                           `json:"supportedEndpointModes,omitempty"`
}

// LoadBatchEditContext mirrors loadAccountBatchEditContextAsync: the trimmed
// id set must resolve to scope-visible, non-authorization owner rows that all
// share one owner. Returns the items in request order (owner fields stripped,
// exactly like the Node service).
func (s *Service) LoadBatchEditContext(ctx context.Context, accountIDs []string, fields []string, access accountscore.AccessScope) ([]BatchEditContextItem, error) {
	ctx = accountscore.EnsureCtx(ctx)
	ids := make([]string, 0, len(accountIDs))
	seen := map[string]bool{}
	for _, id := range accountIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		ids = append(ids, trimmed)
	}
	if len(accountIDs) < 2 || len(accountIDs) > 100 || len(ids) != len(accountIDs) {
		return nil, &accountscore.ValidationError{Message: batchRangeUniqueMessage}
	}
	fieldSet := map[string]bool{}
	for _, field := range fields {
		if !batchEditContextFields[field] {
			return nil, &accountscore.ValidationError{Message: "不支持的批量编辑上下文字段：" + field}
		}
		fieldSet[field] = true
	}
	scoped := access.ManageableID()
	if scoped == "" && !access.CanAccessAll() {
		return nil, &BatchAccessError{Message: BatchAccessDefaultMessage}
	}

	scopeClause := ""
	args := accountscore.AnySlice(ids)
	if scoped != "" {
		scopeClause = " AND system_account_id = ?"
		args = append(args, scoped)
	}
	// B4 W2 行为键过渡投影（同 patch.go）：行为键读 COALESCE(vendor, provider)。
	columns := `id, config_revision, system_account_id,
		COALESCE(vendor_code, '') AS provider_code,
		'' AS provider_protocol_profile_id,
		` + accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_code,
		` + accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts")) + ` AS protocol_version,
		account_type AS type,
		COALESCE((SELECT batch_profile_connection.connection_preset_code
			FROM ` + s.store.Table("account_connections") + ` batch_profile_connection
			WHERE batch_profile_connection.id = accounts.health_check_connection_id), '') AS current_health_check_preset`
	if fieldSet["supportedEndpointModes"] {
		columns += ", credentials_encrypted"
	}
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT `+columns+` FROM `+s.store.Table("accounts")+` accounts
		WHERE id IN (`+accountscore.Placeholders(len(ids))+`)
			AND deleted_at IS NULL
			AND authorization_instance_authorization_id IS NULL
			AND authorization_instance_source_account_id IS NULL`+scopeClause+`
		ORDER BY id ASC`), args...)
	if err != nil {
		return nil, err
	}
	type contextRow struct {
		id                       string
		configRevision           int64
		systemAccountID          string
		providerCode             string
		profileID                string
		protocolCode             string
		protocolVersion          string
		accountType              string
		currentHealthCheckPreset string
		credentials              sql.NullString
	}
	records := map[string]*contextRow{}
	for rows.Next() {
		row := &contextRow{}
		targets := []any{&row.id, &row.configRevision, &row.systemAccountID, &row.providerCode,
			&row.profileID, &row.protocolCode, &row.protocolVersion, &row.accountType,
			&row.currentHealthCheckPreset}
		if fieldSet["supportedEndpointModes"] {
			targets = append(targets, &row.credentials)
		}
		if err := rows.Scan(targets...); err != nil {
			rows.Close()
			return nil, err
		}
		if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
			row.profileID = profileID
		}
		records[row.id] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var (
		supports map[string][]accountscore.SupportedModelInput
		mappings map[string][]accountscore.ModelMapping
	)
	if fieldSet["supportedModels"] {
		if supports, err = s.LoadBatchSupportModelItems(ctx, s.store.DB(), ids); err != nil {
			return nil, err
		}
	}
	if fieldSet["modelMappings"] {
		if mappings, err = s.LoadBatchModelMappings(ctx, s.store.DB(), ids); err != nil {
			return nil, err
		}
	}

	items := []BatchEditContextItem{}
	owners := map[string]bool{}
	for _, id := range ids {
		row := records[id]
		if row == nil {
			continue
		}
		owners[row.systemAccountID] = true
		item := BatchEditContextItem{
			ID: row.id, ConfigRevision: row.configRevision,
			ProviderCode: row.providerCode, ProviderProtocolProfileID: row.profileID,
			ProtocolCode: row.protocolCode, ProtocolVersion: row.protocolVersion,
			Type: row.accountType,
		}
		if fieldSet["supportedModels"] {
			fields := supports[row.id]
			if fields == nil {
				fields = []accountscore.SupportedModelInput{}
			}
			item.SupportedModels = &fields
		}
		if fieldSet["modelMappings"] {
			relations := mappings[row.id]
			if relations == nil {
				relations = []accountscore.ModelMapping{}
			}
			item.ModelMappings = &relations
		}
		if fieldSet["supportedEndpointModes"] {
			var credentials accountscore.Credentials
			if row.credentials.Valid && strings.TrimSpace(row.credentials.String) != "" {
				if err := accountscore.DecryptJSON(s.store.Secret(), row.credentials.String, &credentials); err != nil {
					return nil, err
				}
			}
			modes := StoredEndpointModes(credentials["supported_endpoint_modes"])
			item.SupportedEndpointModes = &modes
		}
		items = append(items, item)
	}
	if len(items) != len(ids) {
		return nil, &BatchAccessError{Message: BatchAccessDefaultMessage}
	}
	if len(owners) > 1 {
		return nil, &BatchAccessError{Message: BatchSameScopeMessage}
	}
	return items, nil
}

func StoredEndpointModes(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return []string{}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, item := range list {
		if text, ok := item.(string); ok && !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	return out
}

// LoadBatchSupportedModels mirrors the context repository supported-models
// branch (account_id ASC, model ASC). v27（自定义模型与模型映射设计 §5）：
// 支持项是 account_supported_models.upstream_model 自声明名字（目录不是门禁
// §3，不再 JOIN models）；本读数仅承载名字（编辑上下文 wire 形状），match_mode
// 由 LoadBatchSupportModelItems 承载。The accountscore.Queryer stays explicit
// so transactional callers never touch s.db while a transaction is in flight.
func (s *Service) LoadBatchSupportedModels(ctx context.Context, q accountscore.Queryer, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, s.store.Bind(`SELECT account_supported_models.account_id, account_supported_models.upstream_model FROM `+s.store.Table("account_supported_models")+` account_supported_models
		WHERE account_supported_models.account_id IN (`+accountscore.Placeholders(len(ids))+`) ORDER BY account_id ASC, account_supported_models.upstream_model ASC`), accountscore.AnySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, model string
		if err := rows.Scan(&accountID, &model); err != nil {
			return nil, err
		}
		out[accountID] = append(out[accountID], model)
	}
	return out, rows.Err()
}

// LoadBatchSupportModelItems 读账户支持项（名字 + match_mode，v27）：批量
// 准备段的检查模型成员判定与重派生需要感知匹配模式（prefix 项不能作检查
// 模型锚点）。
func (s *Service) LoadBatchSupportModelItems(ctx context.Context, q accountscore.Queryer, ids []string) (map[string][]accountscore.SupportedModelInput, error) {
	out := map[string][]accountscore.SupportedModelInput{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, s.store.Bind(`SELECT account_id, upstream_model, match_mode FROM `+s.store.Table("account_supported_models")+`
		WHERE account_id IN (`+accountscore.Placeholders(len(ids))+`) ORDER BY account_id ASC, upstream_model ASC`), accountscore.AnySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, model, matchMode string
		if err := rows.Scan(&accountID, &model, &matchMode); err != nil {
			return nil, err
		}
		out[accountID] = append(out[accountID], accountscore.SupportedModelInput{Model: model, MatchMode: matchMode})
	}
	return out, rows.Err()
}

// LoadBatchModelMappings mirrors the context repository model-mappings branch
// (account_id ASC, source_model ASC, source_endpoint_family ASC). v27（设计
// §6）：source_match_mode + 目标支持项名字经 target_supported_model_id JOIN
// account_supported_models 解析（目录不是门禁 §3，不再 JOIN models）；目标
// 连接由账户唯一启用连接在写侧解析，批量上下文不投影连接键或内部 ID。
func (s *Service) LoadBatchModelMappings(ctx context.Context, q accountscore.Queryer, ids []string) (map[string][]accountscore.ModelMapping, error) {
	out := map[string][]accountscore.ModelMapping{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, s.store.Bind(`SELECT account_entry_mappings.account_id, account_entry_mappings.source_model,
			account_entry_mappings.source_match_mode, account_entry_mappings.source_endpoint_family,
			account_supported_models.upstream_model, account_entry_mappings.target_endpoint_family,
			account_entry_mappings.enabled
		FROM `+s.store.Table("account_entry_mappings")+` account_entry_mappings
		INNER JOIN `+s.store.Table("account_supported_models")+` account_supported_models
			ON account_supported_models.account_id = account_entry_mappings.account_id
			AND account_supported_models.id = account_entry_mappings.target_supported_model_id
		WHERE account_entry_mappings.account_id IN (`+accountscore.Placeholders(len(ids))+`)
		ORDER BY account_entry_mappings.account_id ASC, account_entry_mappings.source_model ASC, account_entry_mappings.source_endpoint_family ASC`), accountscore.AnySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID string
		var mapping accountscore.ModelMapping
		var enabled int64
		if err := rows.Scan(&accountID, &mapping.SourceModel, &mapping.SourceMatchMode, &mapping.SourceEndpointFamily,
			&mapping.TargetSupportedModel, &mapping.TargetEndpointFamily, &enabled); err != nil {
			return nil, err
		}
		mapping.Enabled = BoolPtr(enabled == 1)
		out[accountID] = append(out[accountID], mapping)
	}
	return out, rows.Err()
}

func BoolPtr(value bool) *bool { return &value }

// BatchUpdateTarget mirrors AccountBatchUpdateTarget.
type BatchUpdateTarget struct {
	AccountID      string
	ConfigRevision int64
}

// BatchUpdateField mirrors the batchUpdateFieldSchema discriminated union.
type BatchUpdateField struct {
	Enabled bool
	Value   any
}

// BatchUpdateInput is the parsed POST /accounts/batch-update payload.
type BatchUpdateInput struct {
	Targets []BatchUpdateTarget
	Updates map[string]BatchUpdateField
}

// BatchUpdateItem mirrors AccountBatchUpdateItemResult.
type BatchUpdateItem struct {
	ID             string   `json:"id"`
	ConfigRevision int64    `json:"configRevision"`
	ChangedFields  []string `json:"changedFields"`
	// Notice 是 T100 连接行同步的逐账户报告：批量改 supportedEndpointModes 时
	// 多连接/无连接行账户跳过连接行写面（凭据域副本照常写，读面回落兜底），
	// 此处披露跳过原因与动作；其余场景恒空（omitempty，响应形状不变）。
	Notice string `json:"notice,omitempty"`
}

// BatchUpdateResult mirrors the route response payload (the owner scope stays
// internal for the operation log, like the Node service destructure).
type BatchUpdateResult struct {
	// BatchID 不进前端类型（列表/响应无 UI 消费），但路由层用它作操作日志
	// ResourceID（m09_routes.go），字段随响应形状保留 Node 时代镜像。
	BatchID       string            `json:"batchId"`
	ChangedFields []string          `json:"changedFields"`
	Items         []BatchUpdateItem `json:"items"`

	OwnerSystemAccountID string `json:"-"`
}

// batchLockedAccount mirrors AccountBatchUpdateLockedAccount.
type batchLockedAccount struct {
	id                                 string
	configRevision                     int64
	systemAccountID                    string
	providerCode                       string
	providerProtocolProfileID          string
	protocolCode                       string
	protocolVersion                    string
	accountType                        string
	status                             string
	credentials                        accountscore.Credentials
	proxyProfileID                     sql.NullString
	proxyPoolID                        sql.NullString
	balanceQueryEnabled                bool
	concurrencyLimit                   int
	rpmLimit                           int
	priority                           int
	superPriorityEnabled               bool
	fallbackEnabled                    bool
	clientCompatibility                string
	schedulable                        bool
	availabilitySchedule               *accountscore.AvailabilitySchedule
	accountExpiresAt                   sql.NullString
	notes                              sql.NullString
	cooldownUntil                      sql.NullString
	lastErrorCode                      sql.NullString
	lastErrorMessage                   sql.NullString
	cooldownRetestFailureCount         int
	cooldownRetestObservationStartedAt sql.NullString
	cooldownRetestLastAt               sql.NullString
	cooldownRetestLastStatusCode       sql.NullInt64
	healthCheckModel                   string
	healthCheckEndpointMode            string
	// healthCheckConnectionID 是 T100 检查形态解析口径的选定连接判定输入：
	// 运行时端点模式事实源按「健康检查连接优先，否则 enabled 连接 id 升序
	// 首个」选定单连接（chain_accounts_secret.go 单连接事实源），多连接账户
	// 跳过连接行写面时以其现行 modes 为解析基准。
	healthCheckConnectionID sql.NullString
	// currentHealthCheckPreset 是档案身份投影 T254 的派生输入；批量准备段与
	// 写段的凭据归一、端点模式校验使用 registry 派生出的 profile ID。
	currentHealthCheckPreset string
	capabilityDomain         string
	// supportedModelItems 是当前支持项（名字 + match_mode，v27）；批量 wire 的
	// supportedModels 自 v2 起是 {model, matchMode} 对象数组（§11.5），准备段
	// 的成员判定、变更比较与重派生都按它进行（prefix 项不能当检查模型锚点）。
	supportedModelItems []accountscore.SupportedModelInput
	modelMappings       []accountscore.ModelMapping
	tags                []string
}

// batchPreparedAccount mirrors AccountBatchUpdatePreparedAccount.
type batchPreparedAccount struct {
	accountID              string
	expectedConfigRevision int64
	changedFields          []string
	sets                   []string
	setArgs                []any
	supportedModelItems    []accountscore.SupportedModelInput
	// healthCheckModelSync 非空 = 批量事务在支持项同步之后按名字回填
	// accounts.health_check_supported_model_id（v27：检查模型是支持项引用，
	// 不再有 health_check_model 列；授权实例被 queryBatchAccountRows 的
	// WHERE 过滤，不会进入本路径）。
	healthCheckModelSync    string
	modelMappings           []accountscore.ModelMapping
	hasModelMappings        bool
	tags                    []string
	hasTags                 bool
	dispatchBinding         *batchDispatchBinding
	dispatchRevisionChanged bool
	groupStatsAffected      bool
	gatewayRuntimeAffected  bool
	// connectionModesSync 非空 = 单连接账户且请求 modes 与连接行现行集合存在
	// 差异，execute 段经 AccountWriter 端口同事务同步（T100）；nil = 无需写。
	connectionModesSync *batchConnectionModesSync
	// connectionModesNotice 是多连接/无连接行账户的逐账户跳过报告（T100）：
	// 凭据域副本照常写，连接行不动，结果项携带原因与动作。
	connectionModesNotice string
	// 代理池租约动作（代理池设计 §8.4）：prepared 段记录目标绑定，execute 段
	// 在账户 CAS UPDATE 之后同事务执行（每账户独立租约）。
	//   leaseAction "assign" = 绑定/改绑池（resolvedProxyPool 非空 + 成员已选）
	//   leaseAction "clear"  = 解绑/改走直接代理（删除既有租约）
	leaseAction        string
	leasePoolID        string
	leaseMemberProfile string
}

// batchConnectionModesSync 携带单连接账户待同步的请求 modes（已过凭据域词表
// 归一化的声明集；registry preset×域词表终裁在门面写端口内执行）。
type batchConnectionModesSync struct {
	modes []string
}

// batchCredentialFieldMap mirrors the Node credentialFieldMap: batch update
// key → credentials record key for the five credential-config overrides.
var batchCredentialFieldMap = [][2]string{
	{"errorHandlingRules", "error_handling_rules"},
	{"responseInspectionRules", "response_inspection_rules"},
	{"supportedEndpointModes", "supported_endpoint_modes"},
	{"serviceTierOverride", "service_tier_override"},
	{"reasoningEffortOverride", "reasoning_effort_override"},
}

type batchDispatchBinding struct {
	priority             int
	superPriorityEnabled bool
	fallbackEnabled      bool
}

// BatchUpdate mirrors updateAccountsBatchAsync + prepareBatchUpdatesAsync:
// scope/revision-checked locked load, per-account field preparation with
// change tracking, per-account config_revision CAS increments and the
// satellite writes. Any failure aborts the whole transaction (all-or-nothing
// per request, exactly like the Node repository transaction).
func (s *Service) BatchUpdate(ctx context.Context, input BatchUpdateInput, access accountscore.AccessScope) (*BatchUpdateResult, error) {
	ctx = accountscore.EnsureCtx(ctx)
	if err := AssertBatchTargets(input.Targets); err != nil {
		return nil, err
	}
	requestedFields := make([]string, 0, len(input.Updates))
	for field, update := range input.Updates {
		if update.Enabled {
			requestedFields = append(requestedFields, field)
		}
	}
	if len(requestedFields) == 0 {
		return nil, &accountscore.ValidationError{Message: "请至少选择一项需要覆盖的配置"}
	}
	accountscore.SortStrings(requestedFields)

	scoped := access.ManageableID()
	if scoped == "" && !access.CanAccessAll() {
		return nil, &BatchAccessError{Message: BatchAccessDefaultMessage}
	}

	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	accounts, err := s.loadBatchLockedAccounts(ctx, tx, input.Targets, requestedFields, scoped, access)
	if err != nil {
		return nil, err
	}
	if err := assertLockedAccountsMatchTargets(accounts, input.Targets); err != nil {
		return nil, err
	}
	// M2 批量同域校验（计划 §服务端统一校验）：整批目标域不一致 → 拒绝整批。
	if err := assertBatchAccountsSameCapabilityDomain(accounts); err != nil {
		return nil, err
	}
	prepared, err := s.prepareBatchUpdates(ctx, tx, accounts, input.Updates)
	if err != nil {
		return nil, err
	}
	if err := assertPreparedAccountsMatchTargets(prepared, input.Targets); err != nil {
		return nil, err
	}

	now := s.store.Now()
	nowISO := accountscore.IsoMillis(now)
	batchID := s.store.NewID("account_batch")
	revisionByAccount := map[string]int64{}
	for _, target := range input.Targets {
		revisionByAccount[target.AccountID] = target.ConfigRevision
	}
	items := []BatchUpdateItem{}
	changedFields := map[string]bool{}
	// Post-commit side-effect audiences (Node transactionResult
	// changedAccountIds/statsAccountIds/gatewayAccountIds,
	// account-batch-update.repository.ts:195-213).
	changedAccountIDs := []string{}
	statsAccountIDs := []string{}
	gatewayAccountIDs := []string{}
	owner := ""
	if len(accounts) > 0 {
		owner = accounts[0].systemAccountID
	}
	byID := map[string]*batchLockedAccount{}
	for index := range accounts {
		byID[accounts[index].id] = &accounts[index]
	}
	for _, account := range prepared {
		current := byID[account.accountID]
		if current == nil {
			return nil, &BatchAccessError{Message: BatchAccessDefaultMessage}
		}
		expected, ok := revisionByAccount[account.accountID]
		if !ok || expected != account.expectedConfigRevision {
			return nil, &BatchVersionConflictError{AccountID: account.accountID}
		}
		if len(account.changedFields) == 0 {
			items = append(items, BatchUpdateItem{ID: account.accountID, ConfigRevision: current.configRevision, ChangedFields: []string{}, Notice: account.connectionModesNotice})
			continue
		}
		if err := s.executeBatchCasUpdate(ctx, tx, &account, current.systemAccountID, nowISO); err != nil {
			return nil, err
		}
		// 代理池粘性租约（代理池设计 §6.1/§8.4「批量编辑绑池」）：账户 CAS
		// UPDATE 与租约写入同一批事务；每账户独立选成员与租约（round_robin/
		// weighted 按当前租约数逐账户分配）。assign = 绑定/改绑池（reason=
		// pool_reassigned，generation 取共享序列；成员为空 = 健康全 dead，
		// 允许绑定但无租约）；clear = 解绑/改走直接代理（删除旧租约）。池行
		// 锁已在 prepareBatchUpdates 获取（锁序 池→账户→租约）。
		switch account.leaseAction {
		case "assign":
			memberID, err := s.deps.SelectProxyPoolMemberForWrite(ctx, tx, account.leasePoolID)
			if err != nil {
				return nil, err
			}
			if memberID != "" {
				if err := s.deps.AssignAccountProxyPoolLease(ctx, tx, account.accountID,
					account.leasePoolID, memberID, proxyresolve.AssignmentPoolReassigned); err != nil {
					return nil, err
				}
			}
		case "clear":
			if err := s.deps.ClearAccountProxyPoolLease(ctx, tx, account.accountID); err != nil {
				return nil, err
			}
		}
		if account.supportedModelItems != nil {
			if err := s.deps.Writer.ReplaceAccountSupportedModels(ctx, tx, account.accountID, current.providerCode, account.supportedModelItems, nowISO); err != nil {
				return nil, err
			}
		}
		if account.healthCheckModelSync != "" {
			// v27 检查模型回填（设计 §5.4 事务序）：支持项同步之后按名字解析
			// exact 支持项 ID，写 health_check_supported_model_id；名字不在最终
			// 集合（并发漂移）按 400 回滚整批。
			if err := s.deps.ReplaceAccountHealthCheckModel(ctx, tx, account.accountID, account.healthCheckModelSync, nowISO); err != nil {
				return nil, err
			}
		}
		if account.hasModelMappings {
			if err := s.deps.Writer.ReplaceAccountModelMappings(ctx, tx, account.accountID, current.providerCode, account.modelMappings, nowISO); err != nil {
				return nil, err
			}
		}
		if account.hasTags {
			if err := s.deps.Writer.ReplaceTags(ctx, tx, account.accountID, current.systemAccountID, account.tags, nowISO); err != nil {
				return nil, err
			}
		}
		if account.connectionModesSync != nil {
			// T100 连接行 modes 同事务同步（单连接账户）：与单账户编辑同一套
			// 连接写函数；端口写侧终裁连接行数，与准备段决策矛盾即整批回滚
			// （all-or-nothing）。
			if err := s.deps.Writer.SyncSingleConnectionEndpointModes(ctx, tx, account.accountID, account.connectionModesSync.modes, nowISO); err != nil {
				return nil, err
			}
		}
		if account.dispatchRevisionChanged {
			// In-transaction dispatch family advance (Node
			// account-batch-update.repository.ts:167-174): any error aborts
			// the whole batch with the transaction.
			if err := s.AdvanceBatchDispatchRevisionFamily(ctx, tx, BatchDispatchRevision{
				AccountID:    account.accountID,
				TransitionID: batchID + ":" + account.accountID,
				NowMS:        now.UnixMilli(),
			}); err != nil {
				return nil, err
			}
		}
		if account.dispatchBinding != nil {
			if _, err := tx.ExecContext(ctx, s.store.Bind(`UPDATE `+s.store.Table("group_accounts")+`
				SET local_priority = ?, local_super_priority_enabled = ?, local_fallback_enabled = ?, updated_at = ?
				WHERE account_id = ? AND system_account_id = ? AND enabled = 1`),
				account.dispatchBinding.priority, accountscore.BoolInt(account.dispatchBinding.superPriorityEnabled),
				accountscore.BoolInt(account.dispatchBinding.fallbackEnabled), nowISO,
				account.accountID, current.systemAccountID); err != nil {
				return nil, err
			}
		}
		item := BatchUpdateItem{ID: account.accountID, ConfigRevision: account.expectedConfigRevision + 1, ChangedFields: []string{}, Notice: account.connectionModesNotice}
		for _, field := range account.changedFields {
			item.ChangedFields = append(item.ChangedFields, field)
			changedFields[field] = true
		}
		items = append(items, item)
		changedAccountIDs = append(changedAccountIDs, account.accountID)
		if account.groupStatsAffected {
			statsAccountIDs = append(statsAccountIDs, account.accountID)
		}
		if account.gatewayRuntimeAffected {
			gatewayAccountIDs = append(gatewayAccountIDs, account.accountID)
		}
	}

	result := &BatchUpdateResult{BatchID: batchID, Items: items, OwnerSystemAccountID: owner}
	for field := range changedFields {
		result.ChangedFields = append(result.ChangedFields, field)
	}
	accountscore.SortStrings(result.ChangedFields)
	if result.ChangedFields == nil {
		result.ChangedFields = []string{}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// Post-commit best-effort chain (Node account-batch-update.repository.ts:
	// 216-241): lookup + stats + runtime invalidation, failures logged only.
	// Node also calls cleanupChangedBalanceSnapshots here for proxy-changed
	// accounts (account-batch-edit.service.ts:97,398-412); the Go side has no
	// balance snapshot mechanism, so that step stays unported.
	s.FinishBatchUpdateSideEffects(ctx, batchID, changedAccountIDs, statsAccountIDs, gatewayAccountIDs)
	return result, nil
}

// AssertBatchTargets mirrors AssertBatchTargets.
func AssertBatchTargets(targets []BatchUpdateTarget) error {
	if len(targets) < 2 || len(targets) > 100 {
		return &accountscore.ValidationError{Message: BatchRangeMessage}
	}
	seen := map[string]bool{}
	for _, target := range targets {
		id := strings.TrimSpace(target.AccountID)
		if id == "" || seen[id] {
			return &accountscore.ValidationError{Message: BatchDuplicateMessage}
		}
		seen[id] = true
		if target.ConfigRevision < 1 {
			return &accountscore.ValidationError{Message: batchRevisionInvalidPrompt}
		}
	}
	return nil
}

// loadBatchLockedAccounts mirrors loadLockedAccountsAsync (full column
// projection; the Node field projection is a read-optimization only).
func (s *Service) loadBatchLockedAccounts(ctx context.Context, q accountscore.Queryer, targets []BatchUpdateTarget, requestedFields []string, scoped string, access accountscore.AccessScope) ([]batchLockedAccount, error) {
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, strings.TrimSpace(target.AccountID))
	}
	rows, err := s.queryBatchAccountRows(ctx, q, ids, scoped)
	if err != nil {
		return nil, err
	}
	fields := map[string]bool{}
	for _, field := range requestedFields {
		fields[field] = true
	}
	needModels := fields["supportedModels"] || fields["healthCheckModel"] || fields["modelMappings"] ||
		fields["supportedEndpointModes"] || fields["serviceTierOverride"] || fields["reasoningEffortOverride"]
	needMappings := fields["modelMappings"] || fields["supportedModels"] || fields["supportedEndpointModes"]
	needTags := fields["tags"]
	items := map[string][]accountscore.SupportedModelInput{}
	mappings := map[string][]accountscore.ModelMapping{}
	tags := map[string][]string{}
	if needModels {
		if items, err = s.LoadBatchSupportModelItems(ctx, q, ids); err != nil {
			return nil, err
		}
	}
	if needMappings {
		if mappings, err = s.LoadBatchModelMappings(ctx, q, ids); err != nil {
			return nil, err
		}
	}
	if needTags {
		if tags, err = s.LoadBatchTags(ctx, q, ids); err != nil {
			return nil, err
		}
	}
	for index := range rows {
		rows[index].supportedModelItems = items[rows[index].id]
		rows[index].modelMappings = mappings[rows[index].id]
		rows[index].tags = tags[rows[index].id]
		if rows[index].tags == nil {
			rows[index].tags = []string{}
		}
	}
	return rows, nil
}

func (s *Service) queryBatchAccountRows(ctx context.Context, q accountscore.Queryer, ids []string, scoped string) ([]batchLockedAccount, error) {
	scopeClause := ""
	args := accountscore.AnySlice(ids)
	if scoped != "" {
		scopeClause = " AND accounts.system_account_id = ?"
		args = append(args, scoped)
	}
	rows, err := q.QueryContext(ctx, s.store.Bind(`SELECT accounts.id, accounts.config_revision, accounts.system_account_id,
			COALESCE(accounts.vendor_code, '') AS provider_code,
			'' AS provider_protocol_profile_id,
			`+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
			`+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version,
			accounts.account_type AS type, accounts.status, accounts.credentials_encrypted,
			accounts.proxy_profile_id, accounts.proxy_pool_id, accounts.balance_query_enabled, accounts.concurrency_limit,
			accounts.rpm_limit,
			accounts.priority, accounts.super_priority_enabled, accounts.fallback_enabled,
			'' AS client_compatibility, accounts.schedulable, accounts.availability_schedule_json,
			accounts.account_expires_at, accounts.notes, accounts.cooldown_until, accounts.last_error_code,
			accounts.last_error_message, accounts.cooldown_retest_failure_count,
			accounts.cooldown_retest_observation_started_at, accounts.cooldown_retest_last_at,
			accounts.cooldown_retest_last_status_code,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.store.Table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.health_check_endpoint_mode, accounts.capability_domain,
			accounts.health_check_connection_id,
			COALESCE((SELECT batch_lock_profile_connection.connection_preset_code
				FROM `+s.store.Table("account_connections")+` batch_lock_profile_connection
				WHERE batch_lock_profile_connection.id = accounts.health_check_connection_id), '') AS current_health_check_preset
		FROM `+s.store.Table("accounts")+` accounts
		WHERE accounts.id IN (`+accountscore.Placeholders(len(ids))+`)
			AND accounts.deleted_at IS NULL
			AND accounts.authorization_instance_authorization_id IS NULL
			AND accounts.authorization_instance_source_account_id IS NULL`+scopeClause+`
		ORDER BY accounts.id ASC`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []batchLockedAccount{}
	for rows.Next() {
		var account batchLockedAccount
		var credentialsEncrypted string
		var superPriority, fallback, schedulable, balanceEnabled int64
		var scheduleJSON sql.NullString
		if err := rows.Scan(&account.id, &account.configRevision, &account.systemAccountID,
			&account.providerCode, &account.providerProtocolProfileID, &account.protocolCode,
			&account.protocolVersion, &account.accountType, &account.status, &credentialsEncrypted,
			&account.proxyProfileID, &account.proxyPoolID, &balanceEnabled, &account.concurrencyLimit,
			&account.rpmLimit,
			&account.priority, &superPriority, &fallback,
			&account.clientCompatibility, &schedulable, &scheduleJSON,
			&account.accountExpiresAt, &account.notes, &account.cooldownUntil, &account.lastErrorCode,
			&account.lastErrorMessage, &account.cooldownRetestFailureCount,
			&account.cooldownRetestObservationStartedAt, &account.cooldownRetestLastAt,
			&account.cooldownRetestLastStatusCode, &account.healthCheckModel,
			&account.healthCheckEndpointMode, &account.capabilityDomain,
			&account.healthCheckConnectionID, &account.currentHealthCheckPreset); err != nil {
			return nil, err
		}
		if profileID, ok := contracts.PresetProfileID(account.currentHealthCheckPreset); ok {
			account.providerProtocolProfileID = profileID
		}
		account.credentials = accountscore.Credentials{}
		if strings.TrimSpace(credentialsEncrypted) != "" {
			if err := accountscore.DecryptJSON(s.store.Secret(), credentialsEncrypted, &account.credentials); err != nil {
				return nil, err
			}
		}
		account.balanceQueryEnabled = balanceEnabled == 1
		account.superPriorityEnabled = superPriority == 1
		account.fallbackEnabled = fallback == 1
		account.schedulable = schedulable == 1
		if schedule, err := s.deps.ParseScheduleJSON(scheduleJSON.String); err == nil {
			account.availabilitySchedule = schedule
		}
		out = append(out, account)
	}
	return out, rows.Err()
}

// LoadBatchTags mirrors the repository tags branch (binding join, name ASC).
func (s *Service) LoadBatchTags(ctx context.Context, q accountscore.Queryer, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, s.store.Bind(`SELECT account_tag_bindings.account_id, account_tags.name
		FROM `+s.store.Table("account_tag_bindings")+` account_tag_bindings
		INNER JOIN `+s.store.Table("account_tags")+` account_tags
			ON account_tags.id = account_tag_bindings.tag_id
		WHERE account_tag_bindings.account_id IN (`+accountscore.Placeholders(len(ids))+`)
		ORDER BY account_tag_bindings.account_id ASC, account_tags.name ASC`), accountscore.AnySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID, name string
		if err := rows.Scan(&accountID, &name); err != nil {
			return nil, err
		}
		out[accountID] = append(out[accountID], name)
	}
	return out, rows.Err()
}

// assertBatchAccountsSameCapabilityDomain 是 M2 批量同域校验：请求内全部
// 账户的 capability_domain（各自库中现值）必须一致，否则整批拒绝。
func assertBatchAccountsSameCapabilityDomain(accounts []batchLockedAccount) error {
	if len(accounts) < 2 {
		return nil
	}
	domain := accounts[0].capabilityDomain
	for _, account := range accounts[1:] {
		if account.capabilityDomain != domain {
			return &accountscore.ValidationError{Message: "批量编辑仅支持同一能力域的账户"}
		}
	}
	return nil
}

// assertLockedAccountsMatchTargets mirrors the repository target assertions.
func assertLockedAccountsMatchTargets(accounts []batchLockedAccount, targets []BatchUpdateTarget) error {
	if len(accounts) != len(targets) {
		return &BatchAccessError{Message: BatchAccessDefaultMessage}
	}
	byID := map[string]BatchUpdateTarget{}
	for _, target := range targets {
		byID[strings.TrimSpace(target.AccountID)] = target
	}
	owners := map[string]bool{}
	for _, account := range accounts {
		target, ok := byID[account.id]
		if !ok {
			return &BatchAccessError{Message: BatchAccessDefaultMessage}
		}
		if account.configRevision != target.ConfigRevision {
			return &BatchVersionConflictError{AccountID: account.id}
		}
		owners[account.systemAccountID] = true
	}
	if len(owners) > 1 {
		return &BatchAccessError{Message: BatchSameScopeMessage}
	}
	return nil
}

func assertPreparedAccountsMatchTargets(prepared []batchPreparedAccount, targets []BatchUpdateTarget) error {
	if len(prepared) != len(targets) {
		return &accountscore.ValidationError{Message: "批量编辑最终配置数量不匹配"}
	}
	ids := map[string]bool{}
	for _, account := range prepared {
		ids[account.accountID] = true
	}
	for _, target := range targets {
		if !ids[strings.TrimSpace(target.AccountID)] {
			return &accountscore.ValidationError{Message: "批量编辑最终配置目标不匹配"}
		}
	}
	return nil
}

// batchModelConfigurationFields mirrors modelConfigurationFields.
var batchModelConfigurationFields = map[string]bool{
	"supportedModels": true, "healthCheckModel": true, "healthCheckEndpointMode": true,
	"modelMappings": true, "supportedEndpointModes": true,
	"serviceTierOverride": true, "reasoningEffortOverride": true,
}

// prepareBatchUpdates mirrors prepareBatchUpdatesAsync: all 16 request fields
// are honored (the five credential-config overrides landed with the
// credential-normalization slice); the provider-catalog validations Node runs
// for model mappings and the gpt request overrides ride the
// model-catalog-validation slice (model_catalog_validation.go, narrow
// AccountModelCatalogReader port).
func (s *Service) prepareBatchUpdates(ctx context.Context, q accountscore.Queryer, accounts []batchLockedAccount, updates map[string]BatchUpdateField) ([]batchPreparedAccount, error) {
	homogeneous := false
	for field := range updates {
		if updates[field].Enabled && batchModelConfigurationFields[field] {
			homogeneous = true
			break
		}
	}
	if homogeneous {
		signatures := map[string]bool{}
		for _, account := range accounts {
			signatures[strings.Join([]string{account.providerCode, account.providerProtocolProfileID, account.accountType}, "\x00")] = true
		}
		if len(signatures) > 1 {
			return nil, &accountscore.ValidationError{Message: "模型与协议配置只能批量覆盖到相同供应商、协议档案和账户类型的账户"}
		}
	}
	resolvedProxy := ""
	resolveProxy := false
	if update, ok := updates["proxyProfileId"]; ok && update.Enabled {
		resolveProxy = true
		if update.Value != nil {
			text := strings.TrimSpace(textString(update.Value))
			if text == "" {
				return nil, &accountscore.ValidationError{Message: "代理配置不能为空"}
			}
			owner := ""
			if len(accounts) > 0 {
				owner = accounts[0].systemAccountID
			}
			if strings.TrimSpace(owner) == "" {
				return nil, &accountscore.ValidationError{Message: "账户归属不能为空"}
			}
			var id string
			// proxy_profiles.enabled 在 PostgreSQL 为 boolean，扫描目标用
			// bool 对齐驱动类型。
			var enabled bool
			err := q.QueryRowContext(ctx, s.store.Bind(`SELECT id, enabled FROM `+s.store.Table("proxy_profiles")+`
				WHERE id = ? AND system_account_id = ? LIMIT 1`), text, owner).Scan(&id, &enabled)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
				return nil, &accountscore.ValidationError{Message: "代理不存在或已停用，请选择一个已启用的代理"}
			}
			if err != nil {
				return nil, err
			}
			resolvedProxy = id
		}
	}
	// 代理池绑定（代理池设计 §8.4）：三态与 proxyProfileId 一致，互斥（设置
	// 值同时非空整批 400 proxy_target_conflict）；池为全局资源（不按 owner
	// 过滤，§8.7）。绑定值整批统一：先锁池行（锁序 池→账户→租约，先于下方
	// 全部账户 CAS UPDATE），再校验池存在/enabled 与成员；逐账户成员分配在
	// execute 段同事务执行（每账户独立租约）。
	resolvedPool := ""
	resolvePool := false
	profileUpdate, hasProfileUpdate := updates["proxyProfileId"]
	poolUpdate, hasPoolUpdate := updates["proxyPoolId"]
	if hasProfileUpdate && hasPoolUpdate && profileUpdate.Enabled && poolUpdate.Enabled &&
		profileUpdate.Value != nil && poolUpdate.Value != nil {
		return nil, &accountscore.ValidationError{Message: "代理与代理池不能同时选择", Code: accountscore.ProxyTargetConflictCode}
	}
	if update, ok := updates["proxyPoolId"]; ok && update.Enabled {
		resolvePool = true
		if update.Value != nil {
			text := strings.TrimSpace(textString(update.Value))
			if text == "" {
				return nil, &accountscore.ValidationError{Message: "代理池配置不能为空"}
			}
			if err := s.deps.LockProxyPoolForWrite(ctx, q, text); err != nil {
				return nil, err
			}
			if _, err := s.deps.SelectProxyPoolMemberForWrite(ctx, q, text); err != nil {
				return nil, err
			}
			resolvedPool = text
		}
	}

	prepared := make([]batchPreparedAccount, 0, len(accounts))
	for index := range accounts {
		result, err := s.prepareBatchAccount(ctx, q, &accounts[index], updates, resolvedProxy, resolveProxy, resolvedPool, resolvePool)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, result)
	}
	return prepared, nil
}

// ApplyNullableCredentialOverride mirrors ApplyNullableCredentialOverride: a
// null/” batch value deletes the credential key, everything else copies.
func ApplyNullableCredentialOverride(credentials accountscore.Credentials, updates map[string]BatchUpdateField, updateKey, credentialKey string) {
	update, ok := updates[updateKey]
	if !ok || !update.Enabled {
		return
	}
	if update.Value == nil || update.Value == "" {
		delete(credentials, credentialKey)
		return
	}
	credentials[credentialKey] = update.Value
}

// JSONValueDeepEqual mirrors Node isDeepStrictEqual for decoded-JSON values:
// both sides render through a canonical JSON round-trip before comparison.
func JSONValueDeepEqual(left, right any) bool {
	leftEncoded, err := json.Marshal(accountscore.CanonicalizeJSONValue(left))
	if err != nil {
		return false
	}
	rightEncoded, err := json.Marshal(accountscore.CanonicalizeJSONValue(right))
	if err != nil {
		return false
	}
	return string(leftEncoded) == string(rightEncoded)
}

// prepareBatchAccount mirrors prepareAccountUpdateAsync for the supported
// field subset. changedFields are collected and sorted; main-column writes use
// the same physical columns the Node repository assigns.
func (s *Service) prepareBatchAccount(ctx context.Context, q accountscore.Queryer, account *batchLockedAccount, updates map[string]BatchUpdateField, resolvedProxy string, resolveProxy bool, resolvedPool string, resolvePool bool) (batchPreparedAccount, error) {
	result := batchPreparedAccount{
		accountID:              account.id,
		expectedConfigRevision: account.configRevision,
		changedFields:          []string{},
	}
	addChange := func(field string) { result.changedFields = append(result.changedFields, field) }
	setColumn := func(column string, value any) {
		result.sets = append(result.sets, column+" = ?")
		result.setArgs = append(result.setArgs, value)
	}
	hasOwn := func(field string) bool {
		update, ok := updates[field]
		return ok && update.Enabled
	}
	fieldValue := func(field string) any {
		return updates[field].Value
	}

	// Credential-config overrides (account-batch-edit.service.ts:139-183):
	// merge the five fields into the decrypted credentials record, normalize
	// through NormalizeAccountCredentialsForWrite and re-seal on change.
	// 2026-11-21 五域退役（AI账户上游接口能力设计 §3）：supportedEndpointModes
	// 覆盖字段对五域账户按忽略处理（merged 不吃该字段，归一化按域上下文剥键且
	// 不播种）；历史残留键随归一化剥离并按凭据变更披露。chat 语义不变。
	batchDeclarationRetired := accountscore.EndpointModesDeclarationRetired(account.capabilityDomain)
	nextCredentials := account.credentials
	credentialsChangedFields := map[string]bool{}
	credentialsChanged := false
	hasCredentialConfigUpdate := false
	for _, pair := range batchCredentialFieldMap {
		if hasOwn(pair[0]) {
			hasCredentialConfigUpdate = true
			break
		}
	}
	if hasCredentialConfigUpdate {
		merged := accountscore.Credentials{}
		for key, value := range account.credentials {
			merged[key] = value
		}
		if hasOwn("errorHandlingRules") {
			rules, err := s.deps.NormalizeErrorHandlingRules(fieldValue("errorHandlingRules"))
			if err != nil {
				return result, err
			}
			merged["error_handling_rules"] = rules
		}
		if hasOwn("responseInspectionRules") {
			rules, err := s.deps.NormalizeResponseInspectionRules(fieldValue("responseInspectionRules"))
			if err != nil {
				return result, err
			}
			merged["response_inspection_rules"] = rules
		}
		if hasOwn("supportedEndpointModes") && !batchDeclarationRetired {
			merged["supported_endpoint_modes"] = fieldValue("supportedEndpointModes")
		}
		ApplyNullableCredentialOverride(merged, updates, "serviceTierOverride", "service_tier_override")
		ApplyNullableCredentialOverride(merged, updates, "reasoningEffortOverride", "reasoning_effort_override")
		normalized, err := s.deps.NormalizeCredentialsForWrite(account.accountType, merged, &accountscore.EndpointModeDefaultContext{
			ProviderCode:              account.providerCode,
			AccountType:               account.accountType,
			ClientCompatibility:       account.clientCompatibility,
			ProviderProtocolProfileID: account.providerProtocolProfileID,
			ProtocolCode:              account.protocolCode,
			ProtocolVersion:           account.protocolVersion,
			CapabilityDomain:          account.capabilityDomain,
		})
		if err != nil {
			return result, err
		}
		nextCredentials = normalized
		for _, pair := range batchCredentialFieldMap {
			if !hasOwn(pair[0]) {
				continue
			}
			if !JSONValueDeepEqual(account.credentials[pair[1]], nextCredentials[pair[1]]) {
				credentialsChangedFields[pair[0]] = true
				credentialsChanged = true
			}
		}
		if credentialsChanged {
			sealed, err := accountscore.EncryptJSON(s.store.Secret(), map[string]any(nextCredentials))
			if err != nil {
				return result, err
			}
			setColumn("credentials_encrypted", sealed)
		}
		// 严格声明校验（账户能力域不变式；2026-11-21 五域退役后为 chat 域不变
		// 式，与单账户 PATCH 同一规则，逐账户以各自库中现值为基准）：
		// supportedEndpointModes 参与覆盖时，归一化后的最终声明集必须 ⊆ 该账户
		// 域允许集（按行内 capability_domain/provider/type/协议档案现算），任一
		// 账户越界即整批 400（批量原子语义）。唯一触发路径是显式数组提交越界值；
		// 删键（present-null）不重置默认集——merged 记录携带显式 null 进入写侧
		// 归一化时即被「上游接口能力必须是数组」拒绝（normalizeEndpointModeList
		// 的数组断言），到不了本校验；域内值增减照常。五域声明面退役：不校验
		// 声明（键已剥，凭据无键）。
		if hasOwn("supportedEndpointModes") && !batchDeclarationRetired {
			allowedModes := accountscore.AllowedEndpointModes(account.capabilityDomain, account.providerCode, account.accountType, accountscore.ProtocolPredicate{
				ProviderCode:              account.providerCode,
				ProtocolCode:              account.protocolCode,
				ProtocolVersion:           account.protocolVersion,
				ProviderProtocolProfileID: account.providerProtocolProfileID,
			})
			if outliers := accountscore.OutOfDomainModes(StoredEndpointModes(nextCredentials["supported_endpoint_modes"]), allowedModes); len(outliers) > 0 {
				return result, accountscore.CapabilityDomainOutlierError(account.capabilityDomain, outliers)
			}
		}
	}

	// T100 连接行同步决策（运行时事实源，设计 §2.1）：批量改
	// supportedEndpointModes 时，凭据域副本之外的连接行事实源按账户连接行数
	// 三档处理——单连接在事务内同步（execute 段经 AccountWriter 端口复用单
	// 账户编辑的同一套连接写函数 resolveConnectionSet +
	// beginAccountConnectionsReplacement）；多连接与无连接行账户跳过并逐账户
	// 报告（不做猜默认的隐式行为）；凭据域副本三档照旧写（读面回落兜底）。
	// 仅凭据副本同值而连接行漂移（本缺陷遗留状态）的再运行同样命中差异臂：
	// supportedEndpointModes 仍按变更披露，CAS + 运行时失效链照走，漂移自愈。
	// 五域声明面退役（2026-11-21 五域退役设计 §3）：五域连接行不写
	// account_endpoint_modes，连接行三档同步整体退役（不同步、不报告）。
	var (
		connectionModesSync    *batchConnectionModesSync
		connectionModesNotice  string
		healthModesOverride    []string
		connectionModesChanged bool
	)
	if hasOwn("supportedEndpointModes") && !batchDeclarationRetired {
		requestedModes := StoredEndpointModes(nextCredentials["supported_endpoint_modes"])
		type connectionFact struct {
			id      string
			enabled bool
		}
		factRows, err := q.QueryContext(ctx, s.store.Bind(`SELECT id, enabled FROM `+s.store.Table("account_connections")+`
			WHERE account_id = ? ORDER BY id ASC`), account.id)
		if err != nil {
			return result, err
		}
		facts := []connectionFact{}
		for factRows.Next() {
			var fact connectionFact
			var enabled int64
			if err := factRows.Scan(&fact.id, &enabled); err != nil {
				factRows.Close()
				return result, err
			}
			fact.enabled = enabled == 1
			facts = append(facts, fact)
		}
		if err := factRows.Err(); err != nil {
			factRows.Close()
			return result, err
		}
		factRows.Close()
		modesByConnection := map[string][]string{}
		if len(facts) > 0 {
			modeRows, err := q.QueryContext(ctx, s.store.Bind(`SELECT account_endpoint_modes.connection_id, account_endpoint_modes.endpoint_mode
				FROM `+s.store.Table("account_endpoint_modes")+` account_endpoint_modes
				INNER JOIN `+s.store.Table("account_connections")+` account_connections
					ON account_connections.id = account_endpoint_modes.connection_id
				WHERE account_connections.account_id = ?
				ORDER BY account_endpoint_modes.connection_id ASC, account_endpoint_modes.endpoint_mode ASC`), account.id)
			if err != nil {
				return result, err
			}
			for modeRows.Next() {
				var connectionID, mode string
				if err := modeRows.Scan(&connectionID, &mode); err != nil {
					modeRows.Close()
					return result, err
				}
				modesByConnection[connectionID] = append(modesByConnection[connectionID], mode)
			}
			if err := modeRows.Err(); err != nil {
				modeRows.Close()
				return result, err
			}
			modeRows.Close()
		}
		switch {
		case len(facts) == 1:
			if !UnorderedStringListEqual(modesByConnection[facts[0].id], requestedModes) {
				connectionModesChanged = true
				connectionModesSync = &batchConnectionModesSync{modes: append([]string(nil), requestedModes...)}
			}
		case len(facts) == 0:
			connectionModesNotice = "无连接行，未改能力，请单独编辑"
		default:
			connectionModesNotice = "多连接，未改能力，请单独编辑"
			// 检查形态解析口径切运行时事实源：选定连接（健康检查连接优先，
			// 否则 enabled 连接 id 升序首个）现行 modes 非空时以其为准——运行时
			// 桶非空即独占生效（chain_accounts_secret.go 单连接事实源），避免
			// 按新凭据集放行连接行未声明的检查形态、探针侧 fail closed。modes
			// 为空（迁移窗口老行）回落凭据集，与运行时回落同口径。
			selectedID := ""
			if healthID := strings.TrimSpace(account.healthCheckConnectionID.String); healthID != "" {
				for _, fact := range facts {
					if fact.enabled && fact.id == healthID {
						selectedID = healthID
						break
					}
				}
			}
			if selectedID == "" {
				for _, fact := range facts {
					if fact.enabled {
						selectedID = fact.id
						break
					}
				}
			}
			if len(modesByConnection[selectedID]) > 0 {
				healthModesOverride = modesByConnection[selectedID]
			}
		}
	}

	// supportedModels.
	nextSupportedItems := account.supportedModelItems
	supportedModelsChanged := false
	if hasOwn("supportedModels") {
		items, err := s.deps.NormalizeSupportedModels(fieldValue("supportedModels"))
		if err != nil {
			return result, err
		}
		nextSupportedItems = items
		if nextSupportedItems == nil {
			nextSupportedItems = []accountscore.SupportedModelInput{}
		}
	}
	// Node asserts the required supported-model set only when a model
	// configuration field participates in the batch.
	modelConfigurationRelevant := hasOwn("supportedModels") || hasOwn("healthCheckModel") ||
		hasOwn("modelMappings") || hasOwn("supportedEndpointModes") ||
		hasOwn("serviceTierOverride") || hasOwn("reasoningEffortOverride")
	if modelConfigurationRelevant {
		if err := s.deps.AssertSupportedModelsRequired(supportModelNames(account.supportedModelItems)); err != nil {
			return result, err
		}
	}
	supportedModelsChanged = hasOwn("supportedModels") && !supportModelItemsEqualSlice(account.supportedModelItems, nextSupportedItems)
	if supportedModelsChanged {
		// 支持项集合校验（目录不是门禁，自定义模型与模型映射设计 §3/§11.5）：
		// 语法、非空、exact 锚点与同名跨模式冲突经 ValidateSupportModelSet
		// （buildSupportModelSet 同源端口）在准备段执行；目录存在性/active/价格
		// 不再阻断。校验失败使整个批量事务回滚（all-or-nothing）。
		if err := s.deps.ValidateSupportModelSet(nextSupportedItems); err != nil {
			return result, err
		}
		addChange("supportedModels")
		result.supportedModelItems = nextSupportedItems
	}

	// 请求覆盖两字段（serviceTierOverride / reasoningEffortOverride）不再有
	// 独立的目录断言臂（2026-10-18 简化定案）：值域与形状校验由上方
	// NormalizeCredentialsForWrite 在批量事务内执行（token 形状 + 协议族值域
	// 全集），最终上游模型是否支持该档位由运行时降级/跳过。

	// healthCheckModel（v27：检查模型是支持项引用 health_check_supported_model_id，
	// 读取经支持项 JOIN 回填名字；写侧在应用段经 ReplaceAccountHealthCheckModel
	// 按 (账户, 名字) 解析 exact 支持项回填 ID，不再有 health_check_model 列）。
	nextHealthCheckModel := strings.TrimSpace(account.healthCheckModel)
	if hasOwn("healthCheckModel") {
		text := strings.TrimSpace(textString(fieldValue("healthCheckModel")))
		if text == "" {
			return result, &accountscore.ValidationError{Message: "账户检查模型不能为空"}
		}
		nextHealthCheckModel = text
	}
	if hasOwn("healthCheckModel") || supportedModelsChanged {
		// 最终支持项集合：批量改支持模型时是新字符串集合（逐项 exact），否则是
		// 当前集合（含 match_mode）。成员判定必须感知 match_mode（§5.4：检查
		// 模型必须是 exact 项，prefix 名义命中不算）。
		finalItems := nextSupportedItems
		found := false
		for _, item := range finalItems {
			if item.MatchMode == accountscore.SupportMatchModeExact && item.Model == nextHealthCheckModel {
				found = true
				break
			}
		}
		if !found {
			// 连接测试账户（媒体域与仅声明输入型形态的 chat 账户）的检查模型
			// 只是落库记录值，前端批量编辑不暴露该字段（测试方式分层，2026-11-21）。
			// 批量改支持模型时重新派生：registry vendor × domain 默认 exact
			// 具体名 ∩ 新集合，再退首个 exact（设计 §11.5），避免用户因隐藏字段
			// 的旧值不在新集合内而整批失败；显式提交 healthCheckModel 仍按严格
			// 成员校验拒绝。
			connectionTest := !hasOwn("healthCheckModel") &&
				accountscore.UsesConnectionHealthCheck(account.capabilityDomain, StoredEndpointModes(nextCredentials["supported_endpoint_modes"]))
			if connectionTest && len(finalItems) > 0 {
				nextHealthCheckModel = batchDeriveHealthCheckModel(account.providerCode, account.capabilityDomain, finalItems)
				if nextHealthCheckModel == "" {
					return result, &accountscore.ValidationError{Message: "账户 " + account.id + " 的最终支持模型集合没有精确（exact）锚点，无法重派生检查模型"}
				}
			} else {
				return result, &accountscore.ValidationError{Message: "账户 " + account.id + " 的检查模型必须属于最终支持模型"}
			}
		}
	}
	healthCheckModelChanged := nextHealthCheckModel != strings.TrimSpace(account.healthCheckModel) &&
		(hasOwn("healthCheckModel") || supportedModelsChanged)
	if healthCheckModelChanged {
		addChange("healthCheckModel")
		result.healthCheckModelSync = nextHealthCheckModel
	}

	// healthCheckEndpointMode (account-batch-edit.service.ts:223-253): the
	// explicit value resolves against the final enabled endpoint modes. The
	// images_json model-catalog confirmation stays with the model-validation
	// companion slice, so the pre-slice fallback
	// (account.healthCheckEndpointMode === 'images_json') stands in.
	nextHealthCheckEndpointMode := account.healthCheckEndpointMode
	// 五域声明面退役（2026-11-21 五域退役设计 §3/§5）：supportedEndpointModes
	// 不再触发检查形态解析（无声明集可派生）；显式提交的 healthCheckEndpointMode
	// 只是记录值，白名单校验保留、不做声明集成员解析。
	resolveHealthMode := hasOwn("healthCheckEndpointMode") || (hasOwn("supportedEndpointModes") && !batchDeclarationRetired)
	if hasOwn("healthCheckEndpointMode") {
		nextHealthCheckEndpointMode = textString(fieldValue("healthCheckEndpointMode"))
	}
	if resolveHealthMode {
		if batchDeclarationRetired {
			if !accountscore.AccountHealthCheckEndpointModes[nextHealthCheckEndpointMode] {
				return result, &accountscore.ValidationError{Message: "账户健康检查请求形态无效"}
			}
		} else {
			// T100 解析口径：默认仍以归一化凭据集为源（单连接更新后集合与凭据集
			// 一致、无连接行运行时本就回落凭据）；多连接跳过臂以选定连接现行
			// modes 覆写（见上方 T100 决策块）。
			healthModesSource := StoredEndpointModes(nextCredentials["supported_endpoint_modes"])
			if len(healthModesOverride) > 0 {
				healthModesSource = healthModesOverride
			}
			modeInput := &nextHealthCheckEndpointMode
			// 连接测试账户未显式提交检查形态时，按最终 modes 重新派生：批量修改
			// supportedEndpointModes 后旧记录值可能已失效（qwen 音频取消
			// audio_speech、仅转写账户等），隐藏字段不得整批 400。
			if !hasOwn("healthCheckEndpointMode") &&
				accountscore.UsesConnectionHealthCheck(account.capabilityDomain, healthModesSource) {
				modeInput = nil
			}
			resolved, err := s.deps.ResolveHealthCheckEndpointMode(
				modeInput,
				account.providerCode,
				account.providerProtocolProfileID,
				healthModesSource,
				BoolPtr(account.healthCheckEndpointMode == "images_json"),
			)
			if err != nil {
				return result, err
			}
			nextHealthCheckEndpointMode = resolved
		}
	}
	if nextHealthCheckEndpointMode != account.healthCheckEndpointMode {
		addChange("healthCheckEndpointMode")
		setColumn("health_check_endpoint_mode", nextHealthCheckEndpointMode)
	}

	// modelMappings.
	nextModelMappings := account.modelMappings
	shouldValidateMappings := hasOwn("modelMappings") || hasOwn("supportedEndpointModes")
	if hasOwn("modelMappings") {
		mappings, err := NormalizeBatchModelMappings(fieldValue("modelMappings"))
		if err != nil {
			return result, err
		}
		nextModelMappings = mappings
	}
	// 映射校验收敛到写侧事务内路径（目录不是门禁，自定义模型与模型映射设计
	// §3/§11.5；P2b2 拆除断言端口）：应用段 ReplaceAccountModelMappings 经
	// validateAndResolveModelMappings 执行 10 pair 矩阵 + 文本族目标连接 mode
	// 门 + 五域 capability_domain 门 + 目标支持项名字解析 + 遮蔽 409 + 自然键
	// 唯一。准备段只做形状归一与 diff；校验失败在应用段显式回滚整批
	// （all-or-nothing 不变，错误从 prepare 前移到 apply 不影响原子性）。
	// Node also runs assertEndpointModesCompatible here against the final
	// credential endpoint modes. 五域声明面退役：声明兼容断言按域跳过
	// （五域凭据无声明集，OAuth/Codex Responses 收窄不适用）。
	if (shouldValidateMappings || hasOwn("healthCheckEndpointMode")) && !batchDeclarationRetired {
		if err := s.deps.AssertEndpointModesCompatible(account.providerCode, account.accountType, account.clientCompatibility,
			accountscore.ProtocolPredicate{
				ProviderCode:              account.providerCode,
				ProtocolCode:              account.protocolCode,
				ProtocolVersion:           account.protocolVersion,
				ProviderProtocolProfileID: account.providerProtocolProfileID,
			},
			StoredEndpointModes(nextCredentials["supported_endpoint_modes"])); err != nil {
			return result, err
		}
	}
	modelMappingsChanged := shouldValidateMappings && !ModelMappingsEqual(account.modelMappings, nextModelMappings)
	if modelMappingsChanged {
		addChange("modelMappings")
		result.modelMappings = nextModelMappings
		result.hasModelMappings = true
	}

	// tags.
	nextTags := account.tags
	if hasOwn("tags") {
		names, err := s.deps.NormalizeTagNames(fieldValue("tags"))
		if err != nil {
			return result, err
		}
		nextTags = names
		if nextTags == nil {
			nextTags = []string{}
		}
	}
	tagsChanged := hasOwn("tags") && !UnorderedStringListEqual(account.tags, nextTags)
	if tagsChanged {
		addChange("tags")
		result.tags = nextTags
		result.hasTags = true
	}

	// proxyProfileId / proxyPoolId（代理池设计 §8.4）：三态与单账户编辑一致，
	// 互斥（设置值同时非空已在 prepareBatchUpdates 统一拒绝）；至多一个非空
	//（§4.4 CHECK）由各臂的对侧清列承载；池绑定变化在 execute 段同事务为每
	// 账户独立分配/删除租约（leaseAction）。
	var nextProxy *string
	proxyChanged := false
	if resolveProxy {
		if resolvedProxy != "" {
			text := resolvedProxy
			nextProxy = &text
		}
		currentProxy := accountscore.NullPtrString(account.proxyProfileID)
		proxyChanged = !NullableTextEqual(nextProxy, currentProxy)
		if proxyChanged {
			addChange("proxyProfileId")
			if nextProxy == nil {
				setColumn("proxy_profile_id", nil)
			} else {
				setColumn("proxy_profile_id", *nextProxy)
				// 改绑直接代理清空既有池绑定；execute 段删除旧租约（直接代理
				// 绑定不得残留租约）。
				if account.proxyPoolID.Valid && account.proxyPoolID.String != "" && !resolvePool {
					setColumn("proxy_pool_id", nil)
					result.leaseAction = "clear"
				}
			}
			if account.balanceQueryEnabled {
				setColumn("balance_query_next_refresh_at", accountscore.IsoMillis(s.store.Now()))
			}
		}
	}
	poolChanged := false
	if resolvePool {
		var nextPool *string
		if resolvedPool != "" {
			text := resolvedPool
			nextPool = &text
		}
		currentPool := accountscore.NullPtrString(account.proxyPoolID)
		poolChanged = !NullableTextEqual(nextPool, currentPool)
		if poolChanged {
			addChange("proxyPoolId")
			if nextPool == nil {
				setColumn("proxy_pool_id", nil)
				if result.leaseAction == "" {
					result.leaseAction = "clear"
				}
			} else {
				setColumn("proxy_pool_id", *nextPool)
				result.leaseAction = "assign"
				result.leasePoolID = resolvedPool
				// 改绑池清空既有直接代理（至多一个非空）。
				if account.proxyProfileID.Valid && account.proxyProfileID.String != "" && !resolveProxy {
					setColumn("proxy_profile_id", nil)
				}
			}
			if account.balanceQueryEnabled {
				setColumn("balance_query_next_refresh_at", accountscore.IsoMillis(s.store.Now()))
			}
		}
	}
	// Node account-batch-edit.service.ts:391: dispatchRevisionChanged: proxyChanged —
	// the same field comparison that drives the changedFields entry.
	result.dispatchRevisionChanged = proxyChanged || poolChanged

	// Dispatch fields.
	nextConcurrency := account.concurrencyLimit
	if hasOwn("concurrencyLimit") {
		nextConcurrency = IntValue(fieldValue("concurrencyLimit"), account.concurrencyLimit)
	}
	concurrencyChanged := hasOwn("concurrencyLimit") && nextConcurrency != account.concurrencyLimit
	if concurrencyChanged {
		addChange("concurrencyLimit")
		setColumn("concurrency_limit", nextConcurrency)
	}
	// 每分钟请求上限（AI账户每分钟请求上限设计 §6.4 批量编辑）：整数 >= 0 由
	// ValidateBatchUpdateValue 校验，0 = 不限制；不属于组统计字段（组统计无此列），
	// 但属于网关运行时缓存字段（见下方 gatewayFields）。
	nextRPM := account.rpmLimit
	if hasOwn("rpmLimit") {
		nextRPM = IntValue(fieldValue("rpmLimit"), account.rpmLimit)
	}
	rpmChanged := hasOwn("rpmLimit") && nextRPM != account.rpmLimit
	if rpmChanged {
		addChange("rpmLimit")
		setColumn("rpm_limit", nextRPM)
	}
	nextPriority := account.priority
	if hasOwn("priority") {
		nextPriority = IntValue(fieldValue("priority"), account.priority)
	}
	nextSuper := account.superPriorityEnabled
	if hasOwn("superPriorityEnabled") {
		nextSuper = BoolValue(fieldValue("superPriorityEnabled"), account.superPriorityEnabled)
	}
	nextFallback := account.fallbackEnabled
	if hasOwn("fallbackEnabled") {
		nextFallback = BoolValue(fieldValue("fallbackEnabled"), account.fallbackEnabled)
	}
	if nextSuper && nextFallback {
		if hasOwn("superPriorityEnabled") && BoolValue(fieldValue("superPriorityEnabled"), false) && !hasOwn("fallbackEnabled") {
			nextFallback = false
		} else if hasOwn("fallbackEnabled") && BoolValue(fieldValue("fallbackEnabled"), false) && !hasOwn("superPriorityEnabled") {
			nextSuper = false
		} else {
			return result, &accountscore.ValidationError{Message: "超级优先和降级备用不能同时开启"}
		}
	}
	priorityChanged := nextPriority != account.priority
	superChanged := nextSuper != account.superPriorityEnabled
	fallbackChanged := nextFallback != account.fallbackEnabled
	if priorityChanged {
		addChange("priority")
		setColumn("priority", nextPriority)
	}
	if superChanged {
		addChange("superPriorityEnabled")
		setColumn("super_priority_enabled", accountscore.BoolInt(nextSuper))
	}
	if fallbackChanged {
		addChange("fallbackEnabled")
		setColumn("fallback_enabled", accountscore.BoolInt(nextFallback))
	}
	dispatchChanged := priorityChanged || superChanged || fallbackChanged
	if dispatchChanged {
		result.dispatchBinding = &batchDispatchBinding{
			priority: nextPriority, superPriorityEnabled: nextSuper, fallbackEnabled: nextFallback,
		}
	}

	// accountExpiresAt.
	nextExpiresAt := account.accountExpiresAt
	if hasOwn("accountExpiresAt") {
		value := fieldValue("accountExpiresAt")
		if value == nil {
			nextExpiresAt = sql.NullString{}
		} else {
			canonical, valid := accountscore.CanonicalRFC3339(textString(value))
			if !valid {
				return result, &accountscore.ValidationError{Message: "账户套餐到期时间必须是有效时间字符串"}
			}
			nextExpiresAt = sql.NullString{String: canonical, Valid: true}
		}
	}
	expiresAtChanged := hasOwn("accountExpiresAt") &&
		(nextExpiresAt.Valid != account.accountExpiresAt.Valid || nextExpiresAt.String != account.accountExpiresAt.String)
	if expiresAtChanged {
		addChange("accountExpiresAt")
		if nextExpiresAt.Valid {
			setColumn("account_expires_at", nextExpiresAt.String)
		} else {
			setColumn("account_expires_at", nil)
		}
	}

	// availabilitySchedule.
	nextSchedule := account.availabilitySchedule
	scheduleChanged := false
	if hasOwn("availabilitySchedule") {
		schedule, err := s.deps.NormalizeSchedule(fieldValue("availabilitySchedule"))
		if err != nil {
			return result, AccountScheduleError(err)
		}
		nextSchedule = schedule
		currentJSON, _ := s.deps.ScheduleJSON(account.availabilitySchedule)
		nextJSON, _ := s.deps.ScheduleJSON(nextSchedule)
		scheduleChanged = currentJSON != nextJSON
		if scheduleChanged {
			addChange("availabilitySchedule")
			if raw, ok := s.deps.ScheduleJSON(nextSchedule); ok {
				setColumn("availability_schedule_json", raw)
			} else {
				setColumn("availability_schedule_json", nil)
			}
			if nextCheck, ok := s.deps.NextScheduleCheckAt(nextSchedule, s.store.Now()); ok {
				setColumn("availability_schedule_next_check_at", nextCheck)
			} else {
				setColumn("availability_schedule_next_check_at", nil)
			}
			// 计划变化只重算派生闸门（时间计划闸门与账户状态解耦设计 §4.2）：
			// 无计划 / 计划未启用写 NULL（闸门恒开），否则按当前时刻落 1/0；
			// status 不再被计划覆盖。
			if status, ok := s.deps.ScheduleStatus(nextSchedule, s.store.Now()); ok {
				if status == "active" {
					setColumn("availability_schedule_gate", 1)
				} else {
					setColumn("availability_schedule_gate", 0)
				}
			} else {
				setColumn("availability_schedule_gate", nil)
			}
		}
	}

	// notes.
	if hasOwn("notes") {
		text := strings.TrimSpace(textString(fieldValue("notes")))
		var next sql.NullString
		if text != "" {
			next = sql.NullString{String: text, Valid: true}
		}
		if next.Valid != account.notes.Valid || next.String != account.notes.String {
			addChange("notes")
			if next.Valid {
				setColumn("notes", next.String)
			} else {
				setColumn("notes", nil)
			}
		}
	}

	// Package expiry / schedule driven runtime state. 时间计划不再改写 status
	// （时间计划闸门与账户状态解耦设计 §4.2）：计划变化只在上方写派生闸门列。
	nextStatus := account.status
	nextSchedulable := account.schedulable
	expiredByChangedPackage := expiresAtChanged && accountscore.IsAccountExpired(nextExpiresAt.String, s.store.Now())
	if expiredByChangedPackage {
		nextStatus = "disabled"
		nextSchedulable = false
		setColumn("cooldown_until", nil)
		setColumn("last_error_code", "account_expired")
		setColumn("last_error_message", "账户套餐已过期，已自动停用")
		setColumn("cooldown_retest_failure_count", 0)
		setColumn("cooldown_retest_observation_started_at", nil)
		// 与单账户路径 nextRuntimeState 的 expiredByPackage 臂对齐：观察起点
		// 清空时代际同步清空，悬挂代际会让 jobs 冷却恢复候选被判 fence 无效。
		setColumn("cooldown_retest_generation", nil)
		setColumn("cooldown_retest_last_at", nil)
		setColumn("cooldown_retest_last_status_code", nil)
	}
	if nextStatus != account.status {
		addChange("status")
		setColumn("status", nextStatus)
	}
	if nextSchedulable != account.schedulable {
		addChange("schedulable")
		setColumn("schedulable", accountscore.BoolInt(nextSchedulable))
	}

	// Health check reschedule marker (column exists in the maintenance schema).
	// T100：连接行 modes 变化同样改变运行时能力面，与凭据域变更同臂清排期。
	// 五域声明面退役：supportedEndpointModes 对五域按忽略处理，不触发清排期。
	shouldScheduleHealthCheck := proxyChanged || supportedModelsChanged || healthCheckModelChanged ||
		nextHealthCheckEndpointMode != account.healthCheckEndpointMode || modelMappingsChanged ||
		((credentialsChanged || connectionModesChanged) && hasOwn("supportedEndpointModes") && !batchDeclarationRetired)
	if shouldScheduleHealthCheck && nextStatus != "disabled" {
		setColumn("next_health_check_at", nil)
	}

	// Record the credential-config field changes after the status/health block
	// so changedFields stay sorted with the rest (Node collects into a Set and
	// sorts at the end).
	for _, pair := range batchCredentialFieldMap {
		if credentialsChangedFields[pair[0]] || (pair[0] == "supportedEndpointModes" && connectionModesChanged) {
			addChange(pair[0])
		}
	}

	accountscore.SortStrings(result.changedFields)
	// 组统计无 rpm_limit 列：rpmLimit 刻意不进 groupStatsFields（设计 §6.4）。
	groupStatsFields := map[string]bool{"status": true, "schedulable": true, "concurrencyLimit": true}
	gatewayFields := map[string]bool{
		"status": true, "schedulable": true, "concurrencyLimit": true, "rpmLimit": true, "priority": true,
		"superPriorityEnabled": true, "fallbackEnabled": true, "proxyProfileId": true, "proxyPoolId": true,
		"supportedModels": true, "modelMappings": true, "healthCheckModel": true,
		"healthCheckEndpointMode": true, "availabilitySchedule": true, "accountExpiresAt": true,
		"errorHandlingRules": true, "responseInspectionRules": true, "supportedEndpointModes": true,
		"serviceTierOverride": true, "reasoningEffortOverride": true,
	}
	for _, field := range result.changedFields {
		if groupStatsFields[field] {
			result.groupStatsAffected = true
		}
		if gatewayFields[field] {
			result.gatewayRuntimeAffected = true
		}
	}
	result.connectionModesSync = connectionModesSync
	result.connectionModesNotice = connectionModesNotice
	return result, nil
}

func BatchStatusForcesSchedulableOff(status string) bool {
	return status == "pending_test" || status == "error" || status == "rate_limited" || status == "temporary_unavailable"
}

// NullableTextEqual compares two optional text values (nil vs empty collapse
// is avoided: SQL NULL and ” compare as written).
func NullableTextEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

// AccountScheduleError mirrors normalizeAccountAvailabilitySchedule: the API
// Key schedule copy is rebranded to the account copy.
func AccountScheduleError(err error) error {
	var validation *accountscore.ValidationError
	if errors.As(err, &validation) {
		return &accountscore.ValidationError{Message: strings.ReplaceAll(validation.Message, "API Key 时间计划", "账户时间计划")}
	}
	return err
}

// executeBatchCasUpdate mirrors executeAccountBatchCasUpdate.
func (s *Service) executeBatchCasUpdate(ctx context.Context, q accountscore.Queryer, prepared *batchPreparedAccount, ownerSystemAccountID, updatedAt string) error {
	assignments := append([]string{}, prepared.sets...)
	args := append([]any{}, prepared.setArgs...)
	assignments = append(assignments, "config_revision = config_revision + 1", "updated_at = ?")
	args = append(args, updatedAt, prepared.accountID, prepared.expectedConfigRevision, ownerSystemAccountID)
	exec, err := q.ExecContext(ctx, s.store.Bind(`UPDATE `+s.store.Table("accounts")+` SET
		`+strings.Join(assignments, ", ")+`
		WHERE id = ?
			AND config_revision = ?
			AND system_account_id = ?
			AND deleted_at IS NULL
			AND authorization_instance_authorization_id IS NULL
			AND authorization_instance_source_account_id IS NULL`), args...)
	if err != nil {
		return err
	}
	if affected, _ := exec.RowsAffected(); affected != 1 {
		return &BatchVersionConflictError{AccountID: prepared.accountID}
	}
	return nil
}

// NormalizeBatchModelMappings 解析批量载荷的映射数组（自定义模型与模型映射
// 设计 §11.5 管理统一形状）：条目键 sourceModel / sourceMatchMode /
// sourceEndpointFamily / targetSupportedModel / targetEndpointFamily /
// enabled，其余键（含退役 upstreamModel / upstreamEndpointFamily /
// targetConnectionPresetCode）一律拒绝。恒等条目丢弃、自然键去重；
// sourceMatchMode 省略默认 exact；目标连接由写侧按账户唯一启用连接解析。
// family 枚举/矩阵/遮蔽/目标支持项校验统一在应用段
// ReplaceAccountModelMappings → validateAndResolveModelMappings 事务内执行，
// 本函数不再前置白名单。
func NormalizeBatchModelMappings(value any) ([]accountscore.ModelMapping, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, &accountscore.ValidationError{Message: "账户 modelMappings 必须是模型映射数组"}
	}
	out := []accountscore.ModelMapping{}
	seenSources := map[string]bool{}
	for _, item := range list {
		record, ok := item.(map[string]any)
		if !ok {
			return nil, &accountscore.ValidationError{Message: "账户 modelMappings 条目必须是对象"}
		}
		for key := range record {
			switch key {
			case "sourceModel", "sourceMatchMode", "sourceEndpointFamily",
				"targetSupportedModel", "targetEndpointFamily", "enabled":
			default:
				return nil, &accountscore.ValidationError{Message: "账户 modelMappings 条目包含未知字段：" + key}
			}
		}
		mapping := accountscore.ModelMapping{
			SourceModel:          strings.TrimSpace(textString(record["sourceModel"])),
			SourceMatchMode:      strings.TrimSpace(textString(record["sourceMatchMode"])),
			SourceEndpointFamily: strings.TrimSpace(textString(record["sourceEndpointFamily"])),
			TargetSupportedModel: strings.TrimSpace(textString(record["targetSupportedModel"])),
			TargetEndpointFamily: strings.TrimSpace(textString(record["targetEndpointFamily"])),
		}
		if mapping.SourceModel == "" || mapping.SourceEndpointFamily == "" ||
			mapping.TargetSupportedModel == "" || mapping.TargetEndpointFamily == "" {
			return nil, &accountscore.ValidationError{Message: "账户 modelMappings 条目必须包含 sourceModel、sourceEndpointFamily、targetSupportedModel 和 targetEndpointFamily"}
		}
		if mapping.SourceModel == mapping.TargetSupportedModel && mapping.SourceEndpointFamily == mapping.TargetEndpointFamily {
			continue
		}
		sourceKey := mapping.SourceEndpointFamily + "\n" + mapping.SourceModel
		if seenSources[sourceKey] {
			return nil, &accountscore.ValidationError{Message: "账户 modelMappings 不能重复配置同一个 sourceModel 和 sourceEndpointFamily：" + mapping.SourceModel + " / " + mapping.SourceEndpointFamily}
		}
		seenSources[sourceKey] = true
		enabled := true
		if value, ok := record["enabled"].(bool); ok {
			enabled = value
		}
		mapping.Enabled = &enabled
		out = append(out, mapping)
	}
	return out, nil
}

// supportModelItemsEqualSlice 比较两组支持项（名字 + 模式，顺序无关）。
func supportModelItemsEqualSlice(left, right []accountscore.SupportedModelInput) bool {
	if len(left) != len(right) {
		return false
	}
	seen := map[accountscore.SupportedModelInput]int{}
	for _, item := range left {
		seen[item]++
	}
	for _, item := range right {
		seen[item]--
		if seen[item] < 0 {
			return false
		}
	}
	return true
}

// supportModelNames 取支持项名字集合（批量「不修改」时的非空前置检查输入）。
func supportModelNames(items []accountscore.SupportedModelInput) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Model)
	}
	return names
}

// supportModelItemsFromBatchStrings 把批量 wire 的字符串支持项按原样解释
// （逐项继承提交的模式；空白项丢弃，与字符串归一化行为一致）。
func supportModelItemsFromBatchStrings(models []string) []accountscore.SupportedModelInput {
	items := make([]accountscore.SupportedModelInput, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		items = append(items, accountscore.SupportedModelInput{Model: model, MatchMode: accountscore.SupportMatchModeExact})
	}
	return items
}

// batchDeriveHealthCheckModel 是批量重派生的检查模型选取（设计 §11.5）：
// registry vendor × domain 默认 exact 具体名与最终集合 exact 项的交集按
// registry 顺序取首个命中，无 registry 默认或交集为空退首个 exact 项；集合
// 无 exact 返回空串（调用方按锚点缺失拒绝整批）。
func batchDeriveHealthCheckModel(vendorCode, domain string, items []accountscore.SupportedModelInput) string {
	if names, ok := contracts.ConnectorDefaultExactModelNames(vendorCode, domain); ok {
		exactNames := map[string]bool{}
		for _, item := range items {
			if item.MatchMode == accountscore.SupportMatchModeExact {
				exactNames[item.Model] = true
			}
		}
		for _, name := range names {
			if exactNames[name] {
				return name
			}
		}
	}
	for _, item := range items {
		if item.MatchMode == accountscore.SupportMatchModeExact {
			return item.Model
		}
	}
	return ""
}

func UnorderedStringListEqual(left, right []string) bool {
	sortedLeft := append([]string{}, left...)
	sortedRight := append([]string{}, right...)
	sort.Strings(sortedLeft)
	sort.Strings(sortedRight)
	if len(sortedLeft) != len(sortedRight) {
		return false
	}
	for index := range sortedLeft {
		if sortedLeft[index] != sortedRight[index] {
			return false
		}
	}
	return true
}

// ModelMappingsEqual 是批量 diff 的映射集合等价判定（自定义模型与模型映射
// 设计 §11.5 v27 canonical 键：source_model、source_match_mode（省略 exact）、
// source_endpoint_family、target_supported_model（旧字段兜底）、
// target_endpoint_family（旧字段兜底）+ enabled，无序）。与 accounts 根
// patchModelMappingsEqual 同规则。
func ModelMappingsEqual(left, right []accountscore.ModelMapping) bool {
	keys := func(mappings []accountscore.ModelMapping) []string {
		out := make([]string, 0, len(mappings))
		for _, mapping := range mappings {
			sourceMode := strings.TrimSpace(mapping.SourceMatchMode)
			if sourceMode == "" {
				sourceMode = accountscore.SupportMatchModeExact
			}
			target := strings.TrimSpace(mapping.TargetSupportedModel)
			if target == "" {
				target = strings.TrimSpace(mapping.UpstreamModel)
			}
			targetFamily := strings.TrimSpace(mapping.TargetEndpointFamily)
			if targetFamily == "" {
				targetFamily = strings.TrimSpace(mapping.UpstreamEndpointFamily)
			}
			enabled := "1"
			if mapping.Enabled != nil && !*mapping.Enabled {
				enabled = "0"
			}
			out = append(out, strings.Join([]string{
				strings.TrimSpace(mapping.SourceModel), sourceMode,
				strings.TrimSpace(mapping.SourceEndpointFamily), target, targetFamily, enabled,
			}, "\x00"))
		}
		sort.Strings(out)
		return out
	}
	leftKeys, rightKeys := keys(left), keys(right)
	if len(leftKeys) != len(rightKeys) {
		return false
	}
	for index := range leftKeys {
		if leftKeys[index] != rightKeys[index] {
			return false
		}
	}
	return true
}

func IntValue(value any, fallback int) int {
	if number, ok := value.(float64); ok && number == float64(int(number)) {
		return int(number)
	}
	return fallback
}

func BoolValue(value any, fallback bool) bool {
	if enabled, ok := value.(bool); ok {
		return enabled
	}
	return fallback
}

// BatchUpdateBody mirrors accountBatchEditSchema.strict(): strict target and
// update key sets with the discriminated {enabled, value} union per field.
func BatchUpdateBody(body map[string]any) (BatchUpdateInput, string) {
	input := BatchUpdateInput{Updates: map[string]BatchUpdateField{}}
	for key := range body {
		switch key {
		case "targets", "updates":
		default:
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
	}
	rawTargets, ok := body["targets"].([]any)
	if !ok {
		return BatchUpdateInput{}, BatchFieldsPrompt
	}
	if len(rawTargets) < 2 || len(rawTargets) > 100 {
		return BatchUpdateInput{}, "批量编辑账户不能重复"
	}
	seen := map[string]bool{}
	for _, item := range rawTargets {
		record, ok := item.(map[string]any)
		if !ok {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		for key := range record {
			switch key {
			case "accountId", "configRevision":
			default:
				return BatchUpdateInput{}, BatchFieldsPrompt
			}
		}
		accountID := strings.TrimSpace(textString(record["accountId"]))
		if accountID == "" {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		revision, ok := record["configRevision"].(float64)
		if !ok || revision != float64(int64(revision)) || revision < 1 {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		if seen[accountID] {
			return BatchUpdateInput{}, "批量编辑账户不能重复"
		}
		seen[accountID] = true
		input.Targets = append(input.Targets, BatchUpdateTarget{AccountID: accountID, ConfigRevision: int64(revision)})
	}
	rawUpdates, ok := body["updates"].(map[string]any)
	if !ok {
		return BatchUpdateInput{}, BatchFieldsPrompt
	}
	anyEnabled := false
	for field, value := range rawUpdates {
		if !BatchUpdateFields[field] {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		record, ok := value.(map[string]any)
		if !ok {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		for key := range record {
			switch key {
			case "enabled", "value":
			default:
				return BatchUpdateInput{}, BatchFieldsPrompt
			}
		}
		enabled, ok := record["enabled"].(bool)
		if !ok {
			return BatchUpdateInput{}, BatchFieldsPrompt
		}
		field2 := BatchUpdateField{Enabled: enabled}
		if enabled {
			rawValue, exists := record["value"]
			if !exists {
				return BatchUpdateInput{}, BatchFieldsPrompt
			}
			if message := ValidateBatchUpdateValue(field, rawValue); message != "" {
				return BatchUpdateInput{}, message
			}
			field2.Value = rawValue
			anyEnabled = true
		}
		input.Updates[field] = field2
	}
	if !anyEnabled {
		return BatchUpdateInput{}, "请至少选择一项需要覆盖的配置"
	}
	return input, ""
}

var BatchUpdateFields = map[string]bool{
	"tags": true, "proxyProfileId": true, "proxyPoolId": true, "concurrencyLimit": true, "rpmLimit": true, "priority": true,
	"superPriorityEnabled": true, "fallbackEnabled": true, "accountExpiresAt": true,
	"availabilitySchedule": true, "notes": true, "errorHandlingRules": true,
	"responseInspectionRules": true, "supportedModels": true, "healthCheckModel": true,
	"healthCheckEndpointMode": true, "modelMappings": true, "supportedEndpointModes": true,
	"serviceTierOverride": true, "reasoningEffortOverride": true,
}

// batchHealthCheckEndpointModes 已退役：健康检查形态白名单统一复用
// accountscore.AccountHealthCheckEndpointModes，避免批量编辑出现「UI 可选、
// 后端 400」的词表漂移（含 2026-11-20 新增 embeddings_json/rerank_json 与
// 既有 audio/video/realtime 形态）。

// ValidateBatchUpdateValue mirrors the per-field value schema subset the store
// consumes (the credential-config fields keep their structural checks here and
// are rejected in the store with the companion-slice notice).
func ValidateBatchUpdateValue(field string, value any) string {
	switch field {
	case "tags":
		list, ok := value.([]any)
		if !ok || len(list) > 24 {
			return BatchFieldsPrompt
		}
	case "proxyProfileId", "proxyPoolId":
		if value == nil {
			return ""
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return BatchFieldsPrompt
		}
	case "concurrencyLimit":
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 1 || number > float64(accountscore.MaxInt4) {
			return BatchFieldsPrompt
		}
	// 每分钟请求上限（设计 §6.4）：整数且 0..int4 上界，0 = 不限制（DR-37）。
	case "rpmLimit":
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 0 || number > float64(accountscore.MaxRPMLimit) {
			return BatchFieldsPrompt
		}
	case "priority":
		number, ok := value.(float64)
		if !ok || number != float64(int(number)) || number < 0 || number > float64(accountscore.MaxInt4) {
			return BatchFieldsPrompt
		}
	case "superPriorityEnabled", "fallbackEnabled":
		if _, ok := value.(bool); !ok {
			return BatchFieldsPrompt
		}
	case "accountExpiresAt":
		if value == nil {
			return ""
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return BatchFieldsPrompt
		}
	case "availabilitySchedule":
		if value == nil {
			return ""
		}
		if _, ok := value.(map[string]any); !ok {
			return BatchFieldsPrompt
		}
	case "notes":
		if _, ok := value.(string); !ok {
			return BatchFieldsPrompt
		}
	case "errorHandlingRules":
		list, ok := value.([]any)
		if !ok || len(list) > 100 {
			return BatchFieldsPrompt
		}
	case "responseInspectionRules":
		list, ok := value.([]any)
		if !ok || len(list) > 20 {
			return BatchFieldsPrompt
		}
	case "supportedModels":
		// v2 对象数组（§11.5）：每项 {model, matchMode}；字符串项不再兼容。
		list, ok := value.([]any)
		if !ok || len(list) < 1 || len(list) > 500 {
			return BatchFieldsPrompt
		}
		for _, item := range list {
			object, ok := item.(map[string]any)
			if !ok {
				return BatchFieldsPrompt
			}
			if strings.TrimSpace(textString(object["model"])) == "" {
				return BatchFieldsPrompt
			}
			matchMode := strings.TrimSpace(textString(object["matchMode"]))
			if matchMode != "" && matchMode != accountscore.SupportMatchModeExact && matchMode != accountscore.SupportMatchModePrefix {
				return BatchFieldsPrompt
			}
		}
	case "healthCheckModel":
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return BatchFieldsPrompt
		}
	case "healthCheckEndpointMode":
		text, ok := value.(string)
		if !ok || !accountscore.AccountHealthCheckEndpointModes[text] {
			return BatchFieldsPrompt
		}
	case "modelMappings":
		if _, ok := value.([]any); !ok {
			return BatchFieldsPrompt
		}
	case "supportedEndpointModes":
		list, ok := value.([]any)
		// 27 是 schema CHECK 的全量 endpoint mode 词表（含 2026-11-20 新增
		// embeddings_json/rerank_json）；上限随词表扩容同步，避免合法的多能力
		// 账户在批量编辑时被旧 13 值上限拒绝。
		if !ok || len(list) < 1 || len(list) > 27 {
			return BatchFieldsPrompt
		}
		for _, item := range list {
			if _, ok := item.(string); !ok {
				return BatchFieldsPrompt
			}
		}
	}
	// serviceTierOverride / reasoningEffortOverride 无字段预检臂（2026-10-18
	// 简化定案）：形状与值域全部交由写入面归一化
	// NormalizeCredentialsForWrite 在批量事务内判定（token 形状 + 协议族值域
	// 全集），预检层不再保留任何覆盖字段形状/枚举逻辑。
	return ""
}

// BatchEditContextBody mirrors accountBatchEditContextSchema.strict().
func BatchEditContextBody(body map[string]any) ([]string, []string, string) {
	for key := range body {
		switch key {
		case "accountIds", "fields":
		default:
			return nil, nil, batchContextPrompt
		}
	}
	rawIDs, ok := body["accountIds"].([]any)
	if !ok {
		return nil, nil, batchContextPrompt
	}
	if len(rawIDs) < 2 || len(rawIDs) > 100 {
		return nil, nil, "批量编辑账户不能重复"
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, item := range rawIDs {
		text := strings.TrimSpace(textString(item))
		if text == "" {
			return nil, nil, batchContextPrompt
		}
		if seen[text] {
			return nil, nil, "批量编辑账户不能重复"
		}
		seen[text] = true
		ids = append(ids, text)
	}
	fields := []string{}
	rawFields, hasFields := body["fields"]
	if !hasFields || rawFields == nil {
		return nil, nil, batchContextPrompt
	}
	{
		list, ok := rawFields.([]any)
		if !ok {
			return nil, nil, batchContextPrompt
		}
		if len(list) > 3 {
			return nil, nil, batchContextPrompt
		}
		fieldSeen := map[string]bool{}
		for _, item := range list {
			text, ok := item.(string)
			if !ok || !batchEditContextFields[text] {
				return nil, nil, batchContextPrompt
			}
			if fieldSeen[text] {
				return nil, nil, "批量编辑上下文字段不能重复"
			}
			fieldSeen[text] = true
			fields = append(fields, text)
		}
	}
	return ids, fields, ""
}

// MarshalJSONValue is a small helper used by handlers that embed structured
// values into log entries.
func MarshalJSONValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}
