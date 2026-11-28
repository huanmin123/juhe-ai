package accountconnector

// Verify / Satisfied 同源（upgradepipeline §8.1）：最终形状与数据契约的单一
// 谓词集合。fresh 库（ensure 已建新形状）天然通过 → Satisfied=true 供 adopt；
// 旧形状库不通过 → 进入 Apply 交换与收敛后再由同一谓词复核。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Verify 校验最终形状（旧列/旧表/旧列残留、约束/索引/触发器在位、数据契约）。
func Verify(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 只读事务。
	err = verifyShapeAndData(ctx, tx, true)
	if err != nil {
		return err
	}
	return tx.Rollback()
}

// Satisfied 报告库是否已是目标形状（含数据契约）。关系缺失（fresh 空 schema
// 或加法相未跑）返回 (false, nil)：计划期判定不失败，加法相后执行期再判定。
func Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // 只读事务。
	err = verifyShapeAndData(ctx, tx, false)
	if err != nil {
		if undefinedRelation(err) || errors.Is(err, errOldShapeDetected) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// errOldShapeDetected 标记「旧形状仍在」——Satisfied 视为未达成，Verify 视为
// 失败。
var errOldShapeDetected = errors.New("revision 37 旧形状仍在")

func undefinedRelation(err error) bool {
	if err == nil {
		return false
	}
	// pgx 错误码 42P01（undefined_table）不引入驱动类型依赖，按消息判定；
	// 同时容忍 schema/表缺失的常见文案。
	message := err.Error()
	return strings.Contains(message, "SQLSTATE 42P01") ||
		strings.Contains(message, "does not exist") && strings.Contains(message, "relation")
}

// scalarValue 读单值（找不到/缺失按 def 返回）。
func scalarValue(ctx context.Context, tx *sql.Tx, query string, def int) (int, error) {
	var value int
	err := tx.QueryRowContext(ctx, query).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return def, nil
		}
		return 0, err
	}
	return value, nil
}

// verifyShapeAndData 是 Satisfied/Verify 的同源谓词。strict=true 时全部不满足
// 都报错；strict=false 时「旧形状仍在」返回 errOldShapeDetected（Satisfied 用）。
func verifyShapeAndData(ctx context.Context, tx *sql.Tx, strict bool) error {
	// ---------- 形状 ----------
	oldHealth, err := columnExists(ctx, tx, "juhe_business", "accounts", "health_check_model")
	if err != nil {
		return err
	}
	newHealth, err := columnExists(ctx, tx, "juhe_business", "accounts", "health_check_supported_model_id")
	if err != nil {
		return err
	}
	supportModelID, err := columnExists(ctx, tx, "juhe_business", "account_supported_models", "model_id")
	if err != nil {
		return err
	}
	supportUpstream, err := columnExists(ctx, tx, "juhe_business", "account_supported_models", "upstream_model")
	if err != nil {
		return err
	}
	mappingTargetModel, err := columnExists(ctx, tx, "juhe_business", "account_entry_mappings", "target_model_id")
	if err != nil {
		return err
	}
	mappingTargetSupport, err := columnExists(ctx, tx, "juhe_business", "account_entry_mappings", "target_supported_model_id")
	if err != nil {
		return err
	}
	vendorDefault, err := columnExists(ctx, tx, "juhe_business", "vendors", "default_supported_models_json")
	if err != nil {
		return err
	}
	modelsOwner, err := columnExists(ctx, tx, "juhe_business", "models", "system_account_id")
	if err != nil {
		return err
	}
	nextSupport, err := tableExists(ctx, tx, "juhe_business", "account_supported_models_next")
	if err != nil {
		return err
	}
	nextMappings, err := tableExists(ctx, tx, "juhe_business", "account_entry_mappings_next")
	if err != nil {
		return err
	}

	if oldHealth || supportModelID || !supportUpstream || mappingTargetModel || !mappingTargetSupport ||
		vendorDefault || modelsOwner || nextSupport || nextMappings || !newHealth {
		message := fmt.Sprintf(
			"旧形状残留: accounts.health_check_model=%v health_check_supported_model_id=%v "+
				"support.model_id=%v support.upstream_model=%v mapping.target_model_id=%v "+
				"mapping.target_supported_model_id=%v vendors.default_supported_models_json=%v "+
				"models.system_account_id=%v nextSupport=%v nextMappings=%v",
			oldHealth, newHealth, supportModelID, supportUpstream, mappingTargetModel,
			mappingTargetSupport, vendorDefault, modelsOwner, nextSupport, nextMappings)
		if strict {
			return fmt.Errorf("%s: %w", message, errOldShapeDetected)
		}
		return fmt.Errorf("%s: %w", message, errOldShapeDetected)
	}

	// ---------- 存量形状收敛（T248） ----------
	// 生产 revision 26 的运行时表/旧唯一索引/授权域外键漂移由第 9 步收敛；
	// fresh 库由 EnsurePostgres 直接建出同一形状。
	if err := verifyConvergedShape(ctx, tx); err != nil {
		return err
	}

	// ---------- 对象 ----------
	const constraintsQuery = `SELECT count(*) FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
      JOIN pg_namespace n ON n.oid = t.relnamespace
      WHERE n.nspname = 'juhe_business' AND c.conname = $1`
	const indexQuery = `SELECT count(*) FROM pg_indexes WHERE schemaname = 'juhe_business' AND indexname = $1`

	requiredConstraints := []string{
		"account_supported_models_pkey",
		"account_supported_models_account_upstream_key",
		"account_supported_models_match_mode_check",
		"account_supported_models_upstream_model_nonempty_check",
		"account_supported_models_account_id_fkey",
		"account_supported_models_catalog_model_id_fkey",
		"account_entry_mappings_pkey",
		"account_entry_mappings_source_natural_key",
		"account_entry_mappings_source_match_mode_check",
		"account_entry_mappings_enabled_check",
		"account_entry_mappings_account_id_fkey",
		"account_entry_mappings_target_connection_fkey",
		"account_entry_mappings_target_support_fkey",
		"accounts_health_check_supported_model_fk",
		"models_scope_check",
	}
	for _, name := range requiredConstraints {
		var count int
		if err := tx.QueryRowContext(ctx, constraintsQuery, name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("约束 %s 缺失: %w", name, errOldShapeDetected)
		}
	}
	for _, name := range []string{"idx_account_supported_models_upstream_account", "idx_models_identity_unique"} {
		var count int
		if err := tx.QueryRowContext(ctx, indexQuery, name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("索引 %s 缺失: %w", name, errOldShapeDetected)
		}
	}
	var triggerCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pg_trigger t
      JOIN pg_class c ON c.oid = t.tgrelid
      JOIN pg_namespace n ON n.oid = c.relnamespace
      WHERE n.nspname = 'juhe_business' AND c.relname = 'accounts' AND t.tgname = 'accounts_health_check_supported_model_guard'`).Scan(&triggerCount); err != nil {
		return err
	}
	if triggerCount == 0 {
		return fmt.Errorf("accounts 延迟约束触发器缺失: %w", errOldShapeDetected)
	}
	var functionSource string
	if err := tx.QueryRowContext(ctx, `SELECT pg_get_functiondef(p.oid) FROM pg_proc p
      JOIN pg_namespace n ON n.oid = p.pronamespace
      WHERE n.nspname = 'juhe_business'
        AND p.proname = 'account_list_availability_accounts_update_dirty_statement_trigger'`).Scan(&functionSource); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("可用性更新 dirty 函数缺失: %w", errOldShapeDetected)
		}
		return err
	}
	if !strings.Contains(functionSource, "health_check_supported_model_id") ||
		strings.Contains(functionSource, "health_check_model") {
		return fmt.Errorf("可用性更新 dirty 函数仍引用旧检查模型列: %w", errOldShapeDetected)
	}

	// ---------- 数据契约 ----------
	dataChecks := []struct {
		label string
		query string
	}{
		{
			// 非软删资源账户必须持有 exact 支持项。
			label: "exact-anchor",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.deleted_at IS NULL
          AND a.authorization_instance_authorization_id IS NULL
          AND NOT EXISTS (
            SELECT 1 FROM juhe_business.account_supported_models s
            WHERE s.account_id = a.id AND s.match_mode = 'exact'
          )`,
		},
		{
			// 非软删资源账户检查模型必须非 NULL 且指向 exact 支持项。
			label: "health-check",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.deleted_at IS NULL
          AND a.authorization_instance_authorization_id IS NULL
          AND (
            a.health_check_supported_model_id IS NULL
            OR NOT EXISTS (
              SELECT 1 FROM juhe_business.account_supported_models s
              WHERE s.account_id = a.id
                AND s.id = a.health_check_supported_model_id
                AND s.match_mode = 'exact'
            )
          )`,
		},
		{
			label: "authorized-null",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.authorization_instance_authorization_id IS NOT NULL
          AND a.health_check_supported_model_id IS NOT NULL`,
		},
		{
			label: "support-empty",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.deleted_at IS NULL
          AND a.authorization_instance_authorization_id IS NULL
          AND NOT EXISTS (
            SELECT 1 FROM juhe_business.account_supported_models s WHERE s.account_id = a.id
          )`,
		},
		{
			label: "dangling-mapping-target",
			query: `SELECT count(*) FROM juhe_business.account_entry_mappings m
        WHERE NOT EXISTS (
          SELECT 1 FROM juhe_business.account_supported_models s
          WHERE s.account_id = m.account_id AND s.id = m.target_supported_model_id
        )`,
		},
		{
			// 映射源不得与本账户支持项同名/通配重叠（遮蔽直连，目标态禁止；
			// 设计 §6.2 四类判定全象限）：
			//   精确源 S vs 精确支持项 T：S = T；
			//   精确源 S vs 通配支持项 P*：S 以 P 开头且 len(S) > len(P)；
			//   通配源 Q* vs 精确支持项 T：T 以 Q 开头且 len(T) > len(Q)；
			//   通配源 Q* vs 通配支持项 P*：Q 以 P 开头或 P 以 Q 开头（相等也算）。
			// 名字白名单不含 %，前缀比较用 left()/= 而非 LIKE（_ 在白名单内，
			// LIKE 会把它当单字符通配）。
			label: "shadow-source",
			query: `SELECT count(*) FROM juhe_business.account_entry_mappings m
        WHERE EXISTS (
          SELECT 1 FROM juhe_business.account_supported_models s
          WHERE s.account_id = m.account_id
            AND (
              (m.source_match_mode = 'exact' AND s.match_mode = 'exact'
               AND s.upstream_model = m.source_model)
              OR (m.source_match_mode = 'exact' AND s.match_mode = 'prefix'
                  AND length(m.source_model) > length(s.upstream_model) - 1
                  AND left(m.source_model, length(s.upstream_model) - 1) = left(s.upstream_model, length(s.upstream_model) - 1))
              OR (m.source_match_mode = 'prefix' AND s.match_mode = 'exact'
                  AND length(s.upstream_model) > length(m.source_model) - 1
                  AND left(s.upstream_model, length(m.source_model) - 1) = left(m.source_model, length(m.source_model) - 1))
              OR (m.source_match_mode = 'prefix' AND s.match_mode = 'prefix'
                  AND (left(m.source_model, length(s.upstream_model) - 1) = left(s.upstream_model, length(s.upstream_model) - 1)
                       OR left(s.upstream_model, length(m.source_model) - 1) = left(m.source_model, length(m.source_model) - 1)))
            )
        )`,
		},
		{
			label: "personal-rows",
			query: `SELECT count(*) FROM juhe_business.models WHERE scope = 'personal'`,
		},
		{
			label: "media-snapshot-target",
			query: `SELECT count(*) FROM juhe_business.media_jobs
        WHERE status IN ('queued', 'in_progress')
          AND COALESCE(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb->>'target_upstream_model', '') = ''`,
		},
		{
			// match_mode 词表由 CHECK 约束兜底；exact 行不得含星号（写事务断言
			// 的契约，迁移后逐行断言一次）。
			label: "exact-star",
			query: `SELECT count(*) FROM juhe_business.account_supported_models
        WHERE match_mode = 'exact' AND upstream_model LIKE '%*%'`,
		},
		{
			// prefix 形态：末尾单星 + 星号前至少一个字符。
			label: "prefix-shape",
			query: `SELECT count(*) FROM juhe_business.account_supported_models
        WHERE match_mode = 'prefix'
          AND (upstream_model NOT LIKE '%*'
               OR upstream_model LIKE '%*%*'
               OR btrim(left(upstream_model, length(upstream_model) - 1)) = '')`,
		},
		{
			// 授权实例不得持有支持项（领取/回收不复制资源事实）。
			label: "authorized-support",
			query: `SELECT count(*) FROM juhe_business.account_supported_models s
        JOIN juhe_business.accounts a ON a.id = s.account_id
        WHERE a.authorization_instance_authorization_id IS NOT NULL`,
		},
	}
	for _, check := range dataChecks {
		value, err := scalarValue(ctx, tx, check.query, 0)
		if err != nil {
			if undefinedRelation(err) && !strict {
				return errOldShapeDetected
			}
			return err
		}
		if value != 0 {
			return fmt.Errorf("契约 %s 违规 %d 行: %w", check.label, value, errOldShapeDetected)
		}
	}
	return nil
}
