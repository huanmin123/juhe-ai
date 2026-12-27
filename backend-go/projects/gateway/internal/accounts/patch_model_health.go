package accounts

import (
	"context"
	"database/sql"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountmodel"
)

// advanceUnchangedModelHealth 只沿用上一版仍匹配的已观测路径，不创建新事实。
// 账户行已由 patchBody 的 CAS 锁定，业务和验证写回也先锁同一行。
func (s *Store) advanceUnchangedModelHealth(ctx context.Context, tx *sql.Tx, id string, revision int64,
	supports []accountscore.SupportedModelInput, plan *createConnectionPlan) error {
	table := s.table("account_model_health_states")
	// 加法迁移前没有模型事实可迁移。不能在事务中吞掉 undefined_table。
	var installed bool
	if err := tx.QueryRowContext(ctx, s.bind("SELECT to_regclass(?) IS NOT NULL"), table).Scan(&installed); err != nil || !installed {
		return err
	}
	query := "UPDATE " + table + " SET config_revision = config_revision + 1 WHERE account_id = ? AND config_revision = ?"
	args := []any{id, revision}
	if plan != nil {
		query += " AND upstream_endpoint_mode = ANY(?::text[])"
		args = append(args, unionResolvedConnectionModes(plan.connections))
	}
	if supports != nil {
		// 只对有观测的客户端路径重新解析，复用网关的 exact/prefix 优先级。
		// 用最终模型参与匹配，避免 alias 换目标后继承旧目标的健康状态。
		mappings, err := s.loadAccountModelMappings(ctx, tx, id)
		if err != nil {
			return err
		}
		var exact, prefixes []string
		modes := make(map[string]string, len(supports))
		for _, item := range supports {
			modes[item.Model] = item.MatchMode
			if item.MatchMode == accountscore.SupportMatchModePrefix {
				prefixes = append(prefixes, item.Model)
			} else {
				exact = append(exact, item.Model)
			}
		}
		rules := make([]accountmodel.Mapping, 0, len(mappings))
		for _, m := range mappings {
			rules = append(rules, accountmodel.Mapping{
				SourceModel: m.SourceModel, SourceMatchMode: m.SourceMatchMode, SourceEndpointFamily: m.SourceEndpointFamily,
				TargetModel: m.TargetSupportedModel, TargetMatchMode: modes[m.TargetSupportedModel], TargetEndpointFamily: m.TargetEndpointFamily,
				Enabled: m.Enabled == nil || *m.Enabled,
			})
		}
		rows, err := tx.QueryContext(ctx, s.bind("SELECT DISTINCT client_model, client_endpoint_family FROM "+table+
			" WHERE account_id = ? AND config_revision = ?"), id, revision)
		if err != nil {
			return err
		}
		defer rows.Close()
		var models, families, targets []string
		for rows.Next() {
			var model, family string
			if err := rows.Scan(&model, &family); err != nil {
				return err
			}
			if path, ok := accountmodel.Resolve(model, family, exact, prefixes, rules); ok {
				models = append(models, model)
				families = append(families, family)
				targets = append(targets, path.OutboundModel)
			}
		}
		if err := rows.Err(); err != nil || len(models) == 0 {
			return err
		}
		query += " AND (client_model, client_endpoint_family, final_upstream_model) IN (SELECT * FROM unnest(?::text[], ?::text[], ?::text[]))"
		args = append(args, models, families, targets)
	}
	_, err := tx.ExecContext(ctx, s.bind(query), args...)
	return err
}
