package directproxymigration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

const (
	// accountsUpdateDirtyTriggerFunction 是可用性项目标脏的 UPDATE 语句级函数。
	accountsUpdateDirtyTriggerFunction = "account_list_availability_accounts_update_dirty_statement_trigger"
	// proxyProfileDirtyTriggerFunction 是代理档案展示列变更的脏标记函数。
	proxyProfileDirtyTriggerFunction = "account_list_availability_proxy_profile_dirty_trigger"

	accountsProxyTargetCheckConstraint = "accounts_proxy_target_single_check"
	accountsProxyProfileFKConstraint   = "accounts_proxy_profile_id_fkey"
	accountsProxyProfileIndexName      = "idx_accounts_proxy_profile"

	projectionDirtyTriggerSource = "account-list-projection-pg-dirty-triggers"
	proxyPoolDirtyTriggerSource  = "proxy-pool-dirty-triggers"
)

// Rev51ApplyDetail 是 revision 51 单事务 Apply 的 detail 字段。
type Rev51ApplyDetail struct {
	ColumnDropped      bool
	CheckDropped       bool
	ForeignKeyDropped  bool
	IndexDropped       bool
	TriggersRefreshed  bool
	AccountsUpdateFunc string
	ProxyProfileFunc   string
}

// Detail 转换为升级账本 detail map。
func (d Rev51ApplyDetail) Detail() map[string]any {
	return map[string]any{
		"columnDropped":     d.ColumnDropped,
		"checkDropped":      d.CheckDropped,
		"foreignKeyDropped": d.ForeignKeyDropped,
		"indexDropped":      d.IndexDropped,
		"triggersRefreshed": d.TriggersRefreshed,
	}
}

// constraintCountOnAccounts 按 schema/表/约束名统计 pg_constraint 行数。
func constraintCountOnAccounts(ctx context.Context, q queryer, constraintName string) (int64, error) {
	var count int64
	if err := q.QueryRowContext(ctx, `SELECT count(*)
		FROM pg_constraint AS c
		JOIN pg_class AS relation ON relation.oid = c.conrelid
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1
		  AND relation.relname = $2
		  AND c.conname = $3`, schemaName, accountsTbl, constraintName).Scan(&count); err != nil {
		return 0, fmt.Errorf("查询 accounts 约束 %s 失败: %w", constraintName, err)
	}
	return count, nil
}

// indexPresentOnSchema 判定指定 schema 下的索引（relkind='i'）是否存在。
func indexPresentOnSchema(ctx context.Context, q queryer, indexName string) (bool, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_class AS relation
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1 AND relation.relname = $2 AND relation.relkind = 'i')`,
		schemaName, indexName).Scan(&exists); err != nil {
		return false, fmt.Errorf("查询索引 %s 失败: %w", indexName, err)
	}
	return exists, nil
}

// fetchTriggerFunctionDefs 读取 juhe_business 中指定函数名的全部
// pg_get_functiondef 文本；函数缺失返回空切片。
func fetchTriggerFunctionDefs(ctx context.Context, q queryer, functionName string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT pg_get_functiondef(p.oid)
		FROM pg_proc AS p
		JOIN pg_namespace AS namespace ON namespace.oid = p.pronamespace
		WHERE namespace.nspname = $1 AND p.proname = $2
		ORDER BY p.oid`, schemaName, functionName)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取函数 %s 定义失败: %w", functionName, err)
	}
	defer rows.Close()
	defs := []string{}
	for rows.Next() {
		var def string
		if err := rows.Scan(&def); err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

// rev51TriggerProblems 执行 D7 规定的逐函数精确断言（其余函数不做裸子串
// 否定断言）：accounts UPDATE 语句触发器不得引用旧 accounts 直连列；代理档案
// 脏标记触发器不得含直连分支且必须保留池成员分支。
func rev51TriggerProblems(ctx context.Context, q queryer) ([]string, error) {
	problems := []string{}
	updateDefs, err := fetchTriggerFunctionDefs(ctx, q, accountsUpdateDirtyTriggerFunction)
	if err != nil {
		return nil, err
	}
	if len(updateDefs) == 0 {
		problems = append(problems, fmt.Sprintf("触发器函数 %s 缺失", accountsUpdateDirtyTriggerFunction))
	} else {
		forbidden := []string{
			"new_accounts." + legacyDirectProxyColumn,
			"old_accounts." + legacyDirectProxyColumn,
			"accounts." + legacyDirectProxyColumn,
		}
		for _, def := range updateDefs {
			for _, token := range forbidden {
				if strings.Contains(def, token) {
					problems = append(problems, fmt.Sprintf(
						"触发器函数 %s 源码仍含旧 accounts 直连列引用 %s", accountsUpdateDirtyTriggerFunction, token))
				}
			}
		}
	}

	profileDefs, err := fetchTriggerFunctionDefs(ctx, q, proxyProfileDirtyTriggerFunction)
	if err != nil {
		return nil, err
	}
	if len(profileDefs) == 0 {
		problems = append(problems, fmt.Sprintf("触发器函数 %s 缺失", proxyProfileDirtyTriggerFunction))
	} else {
		for _, def := range profileDefs {
			if strings.Contains(def, "accounts."+legacyDirectProxyColumn) {
				problems = append(problems, fmt.Sprintf(
					"触发器函数 %s 源码仍含 accounts 直连分支引用 accounts.%s",
					proxyProfileDirtyTriggerFunction, legacyDirectProxyColumn))
			}
			if !strings.Contains(def, "proxy_pool_members."+legacyDirectProxyColumn) {
				problems = append(problems, fmt.Sprintf(
					"触发器函数 %s 源码缺少 proxy_pool_members.%s 池成员分支",
					proxyProfileDirtyTriggerFunction, legacyDirectProxyColumn))
			}
		}
	}
	return problems, nil
}

// rev51Problems 评估 accounts 表存在时的 rev51 终态偏差：直连列、CHECK、
// 外键、索引不存在 + 逐函数断言。accounts 表缺席由调用方处理（Satisfied
// 未满足、Verify 报错）。
func rev51Problems(ctx context.Context, q queryer) ([]string, error) {
	problems := []string{}
	columnPresent, err := tableColumnPresent(ctx, q, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil {
		return nil, err
	}
	if columnPresent {
		problems = append(problems, fmt.Sprintf("accounts.%s 列仍在位", legacyDirectProxyColumn))
	}
	checkCount, err := constraintCountOnAccounts(ctx, q, accountsProxyTargetCheckConstraint)
	if err != nil {
		return nil, err
	}
	if checkCount > 0 {
		problems = append(problems, fmt.Sprintf("CHECK %s 仍在位", accountsProxyTargetCheckConstraint))
	}
	fkCount, err := constraintCountOnAccounts(ctx, q, accountsProxyProfileFKConstraint)
	if err != nil {
		return nil, err
	}
	if fkCount > 0 {
		problems = append(problems, fmt.Sprintf("FOREIGN KEY %s 仍在位", accountsProxyProfileFKConstraint))
	}
	indexPresent, err := indexPresentOnSchema(ctx, q, accountsProxyProfileIndexName)
	if err != nil {
		return nil, err
	}
	if indexPresent {
		problems = append(problems, fmt.Sprintf("索引 %s 仍在位", accountsProxyProfileIndexName))
	}
	triggerProblems, err := rev51TriggerProblems(ctx, q)
	if err != nil {
		return nil, err
	}
	problems = append(problems, triggerProblems...)
	return problems, nil
}

// Rev51Satisfied 判定 revision 51 达成：accounts 表不存在 → 未满足（空库语义）；
// 表存在时要求列/CHECK/外键/索引不存在且逐函数触发器断言成立。
func Rev51Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	tablePresent, err := relationPresent(ctx, db, accountsTbl)
	if err != nil {
		return false, err
	}
	if !tablePresent {
		return false, nil
	}
	problems, err := rev51Problems(ctx, db)
	if err != nil {
		return false, err
	}
	return len(problems) == 0, nil
}

// Rev51Verify 终态核验（与 Satisfied 同口径，失败给出逐项偏差）。
func Rev51Verify(ctx context.Context, db *sql.DB) error {
	tablePresent, err := relationPresent(ctx, db, accountsTbl)
	if err != nil {
		return err
	}
	if !tablePresent {
		return errors.New("revision 51 终态核验失败：accounts 表不存在")
	}
	problems, err := rev51Problems(ctx, db)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 51 终态核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// Rev51Apply 在单事务内完成 revision 51 的结构收敛与触发器重装：删除直连列、
// CHECK、外键、索引，并无论列是否已不存在都重装
// account-list-projection-pg-dirty-triggers（shape guard 选 rev51 臂文本）与
// proxy-pool-dirty-triggers（rev51 收敛文本），避免 fresh 路径被 rev39/rev45
// 旧文本残留或半成品库。失败整体回滚。
func Rev51Apply(ctx context.Context, db *sql.DB) (Rev51ApplyDetail, error) {
	detail := Rev51ApplyDetail{}
	tablePresent, err := relationPresent(ctx, db, accountsTbl)
	if err != nil {
		return detail, err
	}
	if !tablePresent {
		return detail, errors.New("revision 51 Apply 需要 accounts 表（bootstrap/ensure 后再执行）")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return detail, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return detail, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	ddl := []struct {
		name string
		sql  string
	}{
		{
			name: "dropCheck",
			sql: fmt.Sprintf(`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS %s`,
				accountsProxyTargetCheckConstraint),
		},
		{
			name: "dropForeignKey",
			sql: fmt.Sprintf(`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS %s`,
				accountsProxyProfileFKConstraint),
		},
		{
			name: "dropColumn",
			sql: fmt.Sprintf(`ALTER TABLE juhe_business.accounts DROP COLUMN IF EXISTS %s`,
				legacyDirectProxyColumn),
		},
		{
			name: "dropIndex",
			sql:  fmt.Sprintf(`DROP INDEX IF EXISTS %s.%s`, schemaName, accountsProxyProfileIndexName),
		},
	}
	for _, item := range ddl {
		if _, err := tx.ExecContext(ctx, item.sql); err != nil {
			return detail, fmt.Errorf("revision 51 %s 失败: %w", item.name, err)
		}
		switch item.name {
		case "dropCheck":
			detail.CheckDropped = true
		case "dropForeignKey":
			detail.ForeignKeyDropped = true
		case "dropColumn":
			detail.ColumnDropped = true
		case "dropIndex":
			detail.IndexDropped = true
		}
	}

	// fresh 单源触发器语句重装（同事务）：projection 语句为形状自适应 DO 块
	// （rev51 臂判定列缺席，这里同时覆盖删列后与 fresh 列本就不存在的场景）；
	// proxy-pool 裸文本已收敛为 rev51 版本（无直连分支，保留池成员分支）。
	projectionSQL := schema.SchemaStatementSQLBySource(projectionDirtyTriggerSource)
	if projectionSQL == "" {
		return detail, fmt.Errorf("fresh DDL 清单缺少 %s 语句", projectionDirtyTriggerSource)
	}
	if _, err := tx.ExecContext(ctx, projectionSQL); err != nil {
		return detail, fmt.Errorf("重装 %s 触发器失败: %w", projectionDirtyTriggerSource, err)
	}
	proxyPoolSQL := schema.SchemaStatementSQLBySource(proxyPoolDirtyTriggerSource)
	if proxyPoolSQL == "" {
		return detail, fmt.Errorf("fresh DDL 清单缺少 %s 语句", proxyPoolDirtyTriggerSource)
	}
	if _, err := tx.ExecContext(ctx, proxyPoolSQL); err != nil {
		return detail, fmt.Errorf("重装 %s 触发器失败: %w", proxyPoolDirtyTriggerSource, err)
	}
	detail.TriggersRefreshed = true
	detail.AccountsUpdateFunc = accountsUpdateDirtyTriggerFunction
	detail.ProxyProfileFunc = proxyProfileDirtyTriggerFunction

	if err := tx.Commit(); err != nil {
		return Rev51ApplyDetail{}, err
	}
	return detail, nil
}
