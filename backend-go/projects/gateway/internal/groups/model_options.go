package groups

import (
	"context"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
)

// GroupModelOption 是 CC Switch 导出模型参考候选（分组内启用账户的声明投影）。
// 分组只作为模型参考，不决定客户端类型或供应商；候选与 /v1/models 共用
// accountmodel.ProjectDeclaredModels 投影，只返回具体名，不返回星号模式。
type GroupModelOption struct {
	Name string `json:"name"`
}

// ListGroupModelOptions 返回分组内启用账户的模型声明名字并集（自定义模型与
// 模型映射设计 §7.1；标准分组直接取，超级分组取 enabled 成员并集）：
//   - exact 支持项具体名直接加入（目录外也加入）；
//   - prefix 支持项按自身前缀命中平台目录 status='active' 的具体 upstream_model；
//   - 启用映射的 exact 源直接加入；prefix 源按目标前缀替换目录具体名，目标
//     exact 时无有限投影。
//
// 账户事实主体与调度/并集口径一致：授权实例用来源账户（COALESCE(sa.id, a.id)）
// 的支持项与映射。只读，按 keyword 对投影结果模糊过滤并升序排序；limit 由
// 调用方钳制（1..50，缺省 50）。
func (s *Store) ListGroupModelOptions(ctx context.Context, groupID string, keyword string, limit int, access AccessScope) ([]GroupModelOption, error) {
	ctx = ensureCtx(ctx)
	facts, err := s.loadGroupFacts(ctx, s.db, groupID)
	if err != nil {
		return nil, err
	}
	if !access.canAccessAll() && facts.systemAccountID != access.ViewerID {
		visible, visErr := s.hasActiveGroupAuthorization(ctx, s.db, groupID, access.ViewerID)
		if visErr != nil {
			return nil, visErr
		}
		if !visible {
			return []GroupModelOption{}, nil
		}
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}

	accountQuery := `SELECT DISTINCT COALESCE(sa.id, a.id) AS fact_id
		FROM ` + s.table("group_accounts") + ` ga
		INNER JOIN ` + s.table("accounts") + ` a ON a.id = ga.account_id AND a.deleted_at IS NULL
		LEFT JOIN ` + s.table("accounts") + ` sa ON sa.id = a.authorization_instance_source_account_id
		WHERE ga.enabled = 1
		  AND (a.authorization_instance_source_account_id IS NULL OR sa.deleted_at IS NULL)
		  AND ga.group_id IN (
		    SELECT id FROM ` + s.table("groups") + ` WHERE id = ? AND group_kind = 'standard'
		    UNION
		    SELECT m.member_group_id FROM ` + s.table("super_group_members") + ` m
		      INNER JOIN ` + s.table("groups") + ` mg ON mg.id = m.member_group_id
		      WHERE m.super_group_id = ? AND m.enabled = 1 AND mg.enabled = 1 AND mg.group_kind = 'standard'
		  )`
	rows, err := s.db.QueryContext(ctx, s.bind(accountQuery), groupID, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	factIDs := []string{}
	seenFact := map[string]bool{}
	for rows.Next() {
		var factID string
		if err := rows.Scan(&factID); err != nil {
			return nil, err
		}
		if factID != "" && !seenFact[factID] {
			seenFact[factID] = true
			factIDs = append(factIDs, factID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(factIDs) == 0 {
		return []GroupModelOption{}, nil
	}

	declarations, err := s.loadModelDeclarations(ctx, factIDs)
	if err != nil {
		return nil, err
	}
	catalogModels, err := s.loadActiveCatalogModelNames(ctx)
	if err != nil {
		return nil, err
	}
	projected := accountmodel.ProjectAccounts(declarations, catalogModels)

	trimmedKeyword := strings.ToLower(strings.TrimSpace(keyword))
	out := make([]GroupModelOption, 0, len(projected))
	for _, name := range projected {
		if trimmedKeyword != "" && !strings.Contains(strings.ToLower(name), trimmedKeyword) {
			continue
		}
		out = append(out, GroupModelOption{Name: name})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// loadModelDeclarations 按事实主体 ID 集批量装载支持项与映射（含目标支持项
// 的名字与模式），按账户分桶返回：纯通配账户的 exact 集为空，由
// accountmodel.ProjectAccounts 整体跳过，不得跨账户合并后再判定锚点。
func (s *Store) loadModelDeclarations(ctx context.Context, factIDs []string) ([]accountmodel.AccountDeclarations, error) {
	placeholders := strings.TrimRight(strings.Repeat("?, ", len(factIDs)), ", ")
	args := make([]any, 0, len(factIDs))
	for _, id := range factIDs {
		args = append(args, id)
	}
	byAccount := make(map[string]*accountmodel.AccountDeclarations, len(factIDs))
	for _, id := range factIDs {
		byAccount[id] = &accountmodel.AccountDeclarations{}
	}

	supportQuery := `SELECT account_id, upstream_model, match_mode
		FROM ` + s.table("account_supported_models") + `
		WHERE account_id IN (` + placeholders + `)
		ORDER BY account_id ASC, upstream_model ASC, match_mode ASC`
	rows, err := s.db.QueryContext(ctx, s.bind(supportQuery), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seenSupport := map[string]bool{}
	for rows.Next() {
		var accountID, model, mode string
		if err := rows.Scan(&accountID, &model, &mode); err != nil {
			return nil, err
		}
		normalized, ok := accountmodel.NormalizeMatchMode(mode)
		bucket := byAccount[accountID]
		if !ok || model == "" || bucket == nil || seenSupport[accountID+"\x00"+normalized+"\x00"+model] {
			continue
		}
		seenSupport[accountID+"\x00"+normalized+"\x00"+model] = true
		if normalized == accountmodel.MatchModePrefix {
			bucket.PrefixSupports = append(bucket.PrefixSupports, model)
		} else {
			bucket.ExactSupports = append(bucket.ExactSupports, model)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	mappingQuery := `SELECT em.account_id, em.source_model, em.source_match_mode, em.source_endpoint_family,
			sm.upstream_model, sm.match_mode, em.target_endpoint_family, em.enabled
		FROM ` + s.table("account_entry_mappings") + ` em
		INNER JOIN ` + s.table("account_supported_models") + ` sm
			ON sm.account_id = em.account_id AND sm.id = em.target_supported_model_id
		WHERE em.account_id IN (` + placeholders + `) AND em.enabled = 1
		ORDER BY em.account_id ASC, em.source_model ASC, em.source_endpoint_family ASC, em.id ASC`
	mappingRows, err := s.db.QueryContext(ctx, s.bind(mappingQuery), args...)
	if err != nil {
		return nil, err
	}
	defer mappingRows.Close()
	for mappingRows.Next() {
		var accountID string
		var mapping accountmodel.Mapping
		var enabled int
		if err := mappingRows.Scan(&accountID, &mapping.SourceModel, &mapping.SourceMatchMode,
			&mapping.SourceEndpointFamily, &mapping.TargetModel, &mapping.TargetMatchMode,
			&mapping.TargetEndpointFamily, &enabled); err != nil {
			return nil, err
		}
		mapping.Enabled = enabled == 1
		if bucket := byAccount[accountID]; bucket != nil {
			bucket.Mappings = append(bucket.Mappings, mapping)
		}
	}
	if err := mappingRows.Err(); err != nil {
		return nil, err
	}

	out := make([]accountmodel.AccountDeclarations, 0, len(factIDs))
	for _, id := range factIDs {
		out = append(out, *byAccount[id])
	}
	return out, nil
}

// loadActiveCatalogModelNames 装载平台目录 status='active' 的具体 upstream_model
// 集合（个人模型退役；只看 builtin/global，避免把他人 personal 行投影给当前
// 分组）。目录只服务 prefix 投影，不参与 exact 支持项成员资格。
func (s *Store) loadActiveCatalogModelNames(ctx context.Context) ([]string, error) {
	query := `SELECT DISTINCT upstream_model FROM ` + s.table("models") + `
		WHERE status = 'active' AND scope IN ('builtin', 'global')
		  AND upstream_model IS NOT NULL AND length(btrim(upstream_model)) > 0`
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
		names = append(names, strings.TrimSpace(name))
	}
	sort.Strings(names)
	return names, rows.Err()
}
