package main

// 声明可见性快照（自定义模型与模型映射设计 §8；权威口径）：
//
//   - 可见 = Key 的 active 分组绑定 + 分组访问/授权臂通过 + 账户未删 +
//     静态状态属于 active/rate_limited/temporary_unavailable + 未过期；
//   - 不读 schedulable、可用性时间计划、cooldown、额度或瞬时健康——这些属于
//     声明之后的候选硬过滤（命中声明但硬过滤无候选 → 503）；
//   - pending_test/disabled/error/quality_isolated/已过期/未授权不贡献声明；
//   - 404/503 的声明判定还按请求域收窄：支持项只在账户 capability_domain
//     等于请求域时算声明（映射源已由 source family 收窄）；/v1/models 成员
//     投影不做域过滤（一个 Key 的列表覆盖其账户的全部域）；
//   - 超级分组按 enabled 成员组展开（成员组各自过访问门），与调度选择器
//     的成员展开口径一致。
//
// 本快照同时服务两类只读判定：普通路由无候选时的 404/503 二分，以及
// /v1/models 的成员投影（成员 = 支持项 ∪ 映射源，prefix 按平台目录 active
// 具体 upstream_model 投影）。二者共用 accountmodel.Declares /
// accountmodel.ProjectAccounts，不得用有限成员的并集缓存代替 404/503 判定。

import (
	"context"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// chainVisibilityColumns 是声明可见性行投影：只取访问判定与事实主体装载需要
// 的身份列，不读 schedulable/时间计划/cooldown/健康投影。
const chainVisibilityColumns = `group_accounts.account_id,
			group_accounts.system_account_id AS binding_system_account_id,
			group_accounts.group_id,
			group_accounts.account_authorization_id,
			accounts.id,
			accounts.system_account_id,
			accounts.connection_driver_code,
			accounts.status,
			accounts.account_expires_at,
			accounts.authorization_instance_source_account_id,
			accounts.authorization_instance_authorization_id,
			accounts.authorization_instance_owner_system_account_id,
			source_accounts.id AS resource_account_id,
			source_accounts.status AS resource_status,
			source_accounts.connection_driver_code AS resource_connection_driver_code,
			COALESCE(source_accounts.capability_domain, accounts.capability_domain) AS capability_domain,
			source_accounts.account_expires_at AS resource_account_expires_at`

// chainVisibilityWhere 是 §8 可见性谓词（与 chainCandidateWhere 的差异仅
// 准入语义）：状态三档白名单、未删除、未过期、授权实例的来源账户同门；
// 不包含 schedulable、availability_schedule_gate、cooldown 与视频
// pending_test 恢复准入臂，也不按账户 type 收窄——类型/连接/协议属于声明
// 之后的硬过滤，命中声明但不可执行应表现为 503。
const chainVisibilityWhere = `WHERE group_accounts.group_id = ?
			AND group_accounts.system_account_id = ?
			AND group_accounts.enabled = 1
			AND accounts.deleted_at IS NULL
			AND accounts.status IN ('active', 'rate_limited', 'temporary_unavailable')
			AND (accounts.account_expires_at IS NULL OR accounts.account_expires_at > ?)
			AND (
				accounts.authorization_instance_authorization_id IS NULL
				OR (
					source_accounts.deleted_at IS NULL
					AND source_accounts.status IN ('active', 'rate_limited', 'temporary_unavailable')
					AND (source_accounts.account_expires_at IS NULL OR source_accounts.account_expires_at > ?)
					AND (source_accounts.last_error_code IS NULL OR source_accounts.last_error_code <> 'account_expired')
				)
			)`

// listChainVisibilityRows 装载一个分组内通过声明可见性静态门的账户行（尚未
// 执行授权臂解析）。实参顺序与 SQL 占位符一致：分组、绑定属主域、账户到期
// 参照、来源账户到期参照。
func (s *chainAccountsSelector) listChainVisibilityRows(ctx context.Context, groupID string, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata) ([]chainCandidateRow, error) {
	if groupAccess == nil {
		return nil, nil
	}
	now := chainNowISO(s.now)
	query := fmt.Sprintf(`SELECT %s FROM %s group_accounts
		INNER JOIN %s accounts ON accounts.id = group_accounts.account_id
		LEFT JOIN %s source_accounts ON source_accounts.id = accounts.authorization_instance_source_account_id
		%s`,
		chainVisibilityColumns,
		s.table("group_accounts"), s.table("accounts"), s.table("accounts"),
		chainVisibilityWhere)
	rows, err := s.db.QueryContext(ctx, s.bind(query),
		groupID, groupAccess.GroupOwnerSystemAccountID, now, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []chainCandidateRow{}
	for rows.Next() {
		var row chainCandidateRow
		if err := rows.Scan(
			&row.AccountID,
			&row.BindingSystemAccountID,
			&row.GroupID,
			&row.AccountAuthorizationID,
			&row.ID,
			&row.SystemAccountID,
			&row.ConnectionDriverCode,
			&row.Status,
			&row.AccountExpiresAt,
			&row.AuthorizationInstanceSourceAccountID,
			&row.AuthorizationInstanceAuthorizationID,
			&row.AuthorizationInstanceOwnerSystemAccountI,
			&row.ResourceAccountID,
			&row.ResourceStatus,
			&row.ResourceConnectionDriverCode,
			&row.CapabilityDomain,
			&row.ResourceAccountExpiresAt,
		); err != nil {
			return nil, err
		}
		row.normalizeIdentityFromDriver()
		row.ModelRank = -1
		out = append(out, row)
	}
	return out, rows.Err()
}

// chainVisibleAccountRow 是准入后的可见账户行与其授权行到期点（owner/
// group_authorized 臂为 nil）。并集 validUntil 需要该到期点，判定本身不需要。
type chainVisibleAccountRow struct {
	row             chainCandidateRow
	accessExpiresAt *string
}

// visibleGroupAccountRows 在静态门之上执行授权臂与绑定门，返回该分组内
// 贡献声明的账户行（事实主体可能重复，由调用方按 resourceAccountID 去重）。
func (s *chainAccountsSelector) visibleGroupAccountRows(ctx context.Context, groupID, systemAccountID string, groupAccess *gatewayruntimecache.GroupUsageAccessMetadata) ([]chainVisibleAccountRow, error) {
	rows, err := s.listChainVisibilityRows(ctx, groupID, groupAccess)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	authorizations, err := s.loadAccountAuthorizationsForSelection(ctx, rows, groupAccess, systemAccountID)
	if err != nil {
		return nil, err
	}
	admitted := make([]chainVisibleAccountRow, 0, len(rows))
	for index := range rows {
		row := &rows[index]
		access, err := s.resolveChainAccountAccess(ctx, row, systemAccountID, groupAccess, row.AccountAuthorizationID.String, authorizations)
		if err != nil {
			return nil, err
		}
		if !chainVisibilityRowAdmitted(row, authorizations, access) {
			continue
		}
		admitted = append(admitted, chainVisibleAccountRow{row: *row, accessExpiresAt: access.expiresAt})
	}
	return admitted, nil
}

// chainVisibilityRowAdmitted 是授权臂之后的统一准入判定：授权映射在场
// （canScheduleChainAuthorizedAccount）与 authorized 绑定门逐字对齐并集/
// 调度既有语义；owner 与 group_authorized 臂直接通过。
func chainVisibilityRowAdmitted(row *chainCandidateRow, authorizations map[string]*chainAuthorizationRow, access *chainAccountAccess) bool {
	if access == nil || !canScheduleChainAuthorizedAccount(row, authorizations, access) {
		return false
	}
	if access.accountAccessType != chainAccountAccessAuthorized {
		return true
	}
	return row.GroupID.Valid && row.GroupID.String != "" &&
		row.AccountAuthorizationID.Valid && row.AccountAuthorizationID.String != "" &&
		access.accountAuthorizationID != nil &&
		row.AccountAuthorizationID.String == *access.accountAuthorizationID
}

// chainDeclarationSet 是声明可见性快照：按账户分桶的支持项与映射行，并携带
// 模型事实主体的能力域（§8：支持项只对能力域匹配请求域的账户构成声明）。
// 纯通配账户（无 exact 锚点）由 accountmodel.Declares/ProjectAccounts 整体跳过。
type chainAccountDeclaration struct {
	domain string
	accountmodel.AccountDeclarations
}

type chainDeclarationSet struct {
	accounts []chainAccountDeclaration
}

// accountDeclarations 返回展示投影输入（能力域不参与 /v1/models 成员资格）。
func (d chainDeclarationSet) accountDeclarations() []accountmodel.AccountDeclarations {
	out := make([]accountmodel.AccountDeclarations, 0, len(d.accounts))
	for index := range d.accounts {
		out = append(out, d.accounts[index].AccountDeclarations)
	}
	return out
}

// declares 按 §8 判定任一可见账户是否声明请求名：账户能力域须匹配请求域
// （请求域不可派生时不过滤）；通配命中算声明；启用映射行源族/模式命中算
// 声明（停用映射不算）。
func (d chainDeclarationSet) declares(requestedModel, sourceEndpointFamily, requestCapabilityDomain string) bool {
	for index := range d.accounts {
		account := &d.accounts[index]
		if requestCapabilityDomain != "" && chainDeclarationDomain(account.domain) != requestCapabilityDomain {
			continue
		}
		if accountmodel.Declares(requestedModel, sourceEndpointFamily,
			account.ExactSupports, account.PrefixSupports, account.Mappings) {
			return true
		}
	}
	return false
}

// chainDeclarationDomain 归一账户能力域：列 NOT NULL DEFAULT 'chat'，空值按
// chat 解释（与 gatewaydispatch.AccountCapabilityDomain 同口径）。
func chainDeclarationDomain(value string) string {
	domain := strings.ToLower(strings.TrimSpace(value))
	if domain == "" {
		return "chat"
	}
	return domain
}

// loadDeclarationSet 按事实主体装载支持项与映射行并构造声明快照。支持项
// match_mode 词表外行由装载器 fail closed 跳过；映射行含停用行（Declares
// 只看 Enabled），目标支持项经复合外键 JOIN 保证存在。factDomains 是可选
// 的能力域投影（404/503 判定使用；并集展示不需要）。
func (s *chainAccountsSelector) loadDeclarationSet(ctx context.Context, factIDs []string, factDomains map[string]string) (chainDeclarationSet, error) {
	ids := uniqueNonEmpty(factIDs)
	if len(ids) == 0 {
		return chainDeclarationSet{}, nil
	}
	supports, err := s.loadSupportedModelsByAccountIds(ctx, ids)
	if err != nil {
		return chainDeclarationSet{}, err
	}
	mappings, err := s.loadModelMappingsByAccountIds(ctx, ids)
	if err != nil {
		return chainDeclarationSet{}, err
	}
	accounts := make([]chainAccountDeclaration, 0, len(ids))
	for _, factID := range ids {
		supportSet := supports[factID]
		accounts = append(accounts, chainAccountDeclaration{
			domain: factDomains[factID],
			AccountDeclarations: accountmodel.AccountDeclarations{
				ExactSupports:  append([]string(nil), supportSet.exact...),
				PrefixSupports: append([]string(nil), supportSet.pattern...),
				Mappings:       chainAccountmodelMappingsOf(mappings[factID]),
			},
		})
	}
	return chainDeclarationSet{accounts: accounts}, nil
}

// loadVisibleDeclarationSet 装载调用方在一组分组上的可见声明快照（超级分组
// 由调用方展开为成员组）。分组无访问或账户全被授权门拒绝时不贡献声明。
func (s *chainAccountsSelector) loadVisibleDeclarationSet(ctx context.Context, systemAccountID string, groupIDs []string) (chainDeclarationSet, error) {
	factIDs := []string{}
	factDomains := map[string]string{}
	seenFact := map[string]bool{}
	for _, groupID := range uniqueNonEmpty(groupIDs) {
		groupAccess, err := s.resolveGroupAccess(ctx, groupID, systemAccountID)
		if err != nil {
			return chainDeclarationSet{}, err
		}
		if groupAccess == nil {
			continue
		}
		rows, err := s.visibleGroupAccountRows(ctx, groupID, systemAccountID, groupAccess)
		if err != nil {
			return chainDeclarationSet{}, err
		}
		for index := range rows {
			factID := rows[index].row.resourceAccountID()
			if factID == "" || seenFact[factID] {
				continue
			}
			seenFact[factID] = true
			factIDs = append(factIDs, factID)
			factDomains[factID] = rows[index].row.CapabilityDomain.String
		}
	}
	return s.loadDeclarationSet(ctx, factIDs, factDomains)
}

// chainModelDeclarationVisibility 实现 gatewayrouting.ModelDeclarationVisibility：
// 普通路由无候选终态的 404/503 只读本快照（不含 schedulable/时间计划/
// cooldown），不得回退 models 目录或 /v1/models 有限成员缓存。
type chainModelDeclarationVisibility struct {
	selector *chainAccountsSelector
}

var _ gatewayrouting.ModelDeclarationVisibility = chainModelDeclarationVisibility{}

func (v chainModelDeclarationVisibility) ModelDeclaredForGroups(ctx context.Context, systemAccountID string, groupIDs []string, requestedModel, sourceEndpointFamily string) (bool, error) {
	if v.selector == nil {
		return false, fmt.Errorf("声明可见性判定缺少账户选择器")
	}
	set, err := v.selector.loadVisibleDeclarationSet(ctx, systemAccountID, groupIDs)
	if err != nil {
		return false, err
	}
	return set.declares(requestedModel, sourceEndpointFamily, gatewaypreauth.CapabilityDomainForEndpointFamily(sourceEndpointFamily)), nil
}

// chainAccountmodelMappingsOf 把运行时映射行投影为 accountmodel 解析输入。
func chainAccountmodelMappingsOf(rows []gatewayruntimecache.AccountModelMapping) []accountmodel.Mapping {
	if len(rows) == 0 {
		return nil
	}
	out := make([]accountmodel.Mapping, 0, len(rows))
	for _, row := range rows {
		out = append(out, accountmodel.Mapping{
			SourceModel:          row.SourceModel,
			SourceMatchMode:      row.SourceMatchMode,
			SourceEndpointFamily: row.SourceEndpointFamily,
			TargetModel:          row.UpstreamModel,
			TargetMatchMode:      row.UpstreamMatchMode,
			TargetEndpointFamily: row.UpstreamEndpointFamily,
			Enabled:              row.Enabled,
		})
	}
	return out
}

// chainActiveUpstreamModelNames 装载平台目录 status='active' 的具体
// upstream_model 集合（builtin/global）。目录只服务 prefix 展示投影，不参与
// 声明资格、404/503 或派发；排序保证投影确定性。
func (s *chainAccountsSelector) chainActiveUpstreamModelNames(ctx context.Context) ([]string, error) {
	query := fmt.Sprintf(`SELECT DISTINCT upstream_model FROM %s
		WHERE status = 'active' AND scope IN ('builtin', 'global')
		  AND upstream_model IS NOT NULL AND length(btrim(upstream_model)) > 0
		ORDER BY upstream_model ASC`, s.table("models"))
	rows, err := s.db.QueryContext(ctx, s.bind(query))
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
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}
	return names, rows.Err()
}
