package qualityscheduletieredinterval

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// queryer 是 *sql.DB（只读 Satisfied/Verify）与 *sql.Tx（单事务 Apply）的
// 公共 SQL 面。
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// relationPresent 判定 juhe_business.model_quality_schedules 是否存在
// （空库/bootstrap 前语义：缺席不是错误，由调用方分别按未满足/报错处理）。
func relationPresent(ctx context.Context, q queryer) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, SchemaName+"."+SchedulesTable).Scan(&present); err != nil {
		return false, fmt.Errorf("探测 %s.%s 表失败: %w", SchemaName, SchedulesTable, err)
	}
	return present, nil
}

// columnPresent 判定四列之一是否在位。
func columnPresent(ctx context.Context, q queryer, column string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 AND column_name = $3)`,
		SchemaName, SchedulesTable, column).Scan(&present); err != nil {
		return false, fmt.Errorf("探测列 %s.%s.%s 失败: %w", SchemaName, SchedulesTable, column, err)
	}
	return present, nil
}

// constraintPresent 判定五个具名 CHECK 之一是否在位。
func constraintPresent(ctx context.Context, q queryer, constraint string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_constraint AS c
		JOIN pg_class AS relation ON relation.oid = c.conrelid
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1
		  AND relation.relname = $2
		  AND c.contype = 'c'
		  AND c.conname = $3)`, SchemaName, SchedulesTable, constraint).Scan(&present); err != nil {
		return false, fmt.Errorf("查询约束 %s 失败: %w", constraint, err)
	}
	return present, nil
}

// unbackfilledCount 统计任一新列为 NULL 的未回填行数（列缺席时调用方先
// 短路，不会跑到这里）。
func unbackfilledCount(ctx context.Context, q queryer) (int, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM `+SchemaName+`.`+SchedulesTable+`
		WHERE active_interval_minutes IS NULL OR idle_interval_minutes IS NULL
		   OR penalty_failure_threshold IS NULL OR consecutive_failures IS NULL`).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计 %s 未回填行失败: %w", SchedulesTable, err)
	}
	return count, nil
}

// rev53Problems 评估 rev53 终态偏差：逐列、逐约束点名缺失，未回填行计数
// 大于 0 报偏差。表/列缺席也进偏差清单（表缺席时列探测逐项失败，文案已
// 可归因；Satisfied 见到非空偏差即返回 false）。
func rev53Problems(ctx context.Context, q queryer) ([]string, error) {
	problems := []string{}

	for _, column := range tieredColumns {
		present, err := columnPresent(ctx, q, column)
		if err != nil {
			return nil, err
		}
		if !present {
			problems = append(problems, fmt.Sprintf("%s.%s 列缺失", SchedulesTable, column))
		}
	}

	for _, constraint := range tieredCheckConstraints {
		present, err := constraintPresent(ctx, q, constraint)
		if err != nil {
			return nil, err
		}
		if !present {
			problems = append(problems, fmt.Sprintf("%s 缺 CHECK 约束 %s", SchedulesTable, constraint))
		}
	}

	if len(problems) == 0 {
		count, err := unbackfilledCount(ctx, q)
		if err != nil {
			return nil, err
		}
		if count > 0 {
			problems = append(problems, fmt.Sprintf("仍有 %d 行未回填（任一新列为 NULL）", count))
		}
	}

	return problems, nil
}

// Rev53Satisfied 判定 revision 53 达成：表或任一新列缺席 → 未满足（不报
// 错——upgrade 计划期求值先于加法相，库还是 N-1 形状，报错会让 --dry-run
// 都过不了，先例 accountProtocolFaceSatisfied 的列探测短路）；四列在位时
// 要求五个具名 CHECK 在位且无未回填行。fresh 库建表即目标形状，Satisfied
// 即真。与 Verify 同判据。
func Rev53Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	tablePresent, err := relationPresent(ctx, db)
	if err != nil {
		return false, err
	}
	if !tablePresent {
		return false, nil
	}
	for _, column := range tieredColumns {
		present, err := columnPresent(ctx, db, column)
		if err != nil {
			return false, err
		}
		if !present {
			return false, nil
		}
	}
	problems, err := rev53Problems(ctx, db)
	if err != nil {
		return false, err
	}
	return len(problems) == 0, nil
}

// Rev53Verify 终态核验（与 Satisfied 同判据，失败给出逐项偏差）。
func Rev53Verify(ctx context.Context, db *sql.DB) error {
	tablePresent, err := relationPresent(ctx, db)
	if err != nil {
		return err
	}
	if !tablePresent {
		return fmt.Errorf("revision 53 终态核验失败：%s.%s 表不存在", SchemaName, SchedulesTable)
	}
	problems, err := rev53Problems(ctx, db)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 53 终态核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// Rev53ApplyDetail 是 revision 53 单事务 Apply 的 detail 字段。
type Rev53ApplyDetail struct {
	// BackfilledRows 是本次回填 UPDATE 实际写入的行数（幂等重跑为 0）。
	BackfilledRows int64
	// LegacyIntervalBelow5 是回填前未回填行中 interval_minutes < 5 的行数，
	// 即本次回填被抬到 5 分钟下限的行数（回填后原值 < 5 与被抬到 5 一一
	// 对应；观察计数，不阻断）。
	LegacyIntervalBelow5 int
	// TotalRows 是回填前计划表总行数（每账户一行，量级小）。
	TotalRows int
}

// Detail 转换为升级账本 detail map。
func (d Rev53ApplyDetail) Detail() map[string]any {
	return map[string]any{
		"backfilledRows":       d.BackfilledRows,
		"legacyIntervalBelow5": d.LegacyIntervalBelow5,
		"totalRows":            d.TotalRows,
	}
}

// Rev53Apply 在单事务内完成 revision 53：先执行加法相同一文本的幂等补列
// 补约束（单源提取 fresh DDL，四列可空 + CHECK 对 NULL 恒通过，不拦存量行），
// 再统计未回填行中 interval_minutes < 5 的行数（即被抬到 5 的行数），最后
// 把未回填行的两档间隔回填为 GREATEST(interval_minutes, 5)（原间隔不足
// 5 分钟的抬到 5，与存储 CHECK 5..10080 及管理面下限对齐）、次数阈值回填 2、
// 计数回填 0。失败整体回滚；重跑时未回填行已清零，UPDATE 零写入。
func Rev53Apply(ctx context.Context, db *sql.DB) (Rev53ApplyDetail, error) {
	detail := Rev53ApplyDetail{}
	tablePresent, err := relationPresent(ctx, db)
	if err != nil {
		return detail, err
	}
	if !tablePresent {
		return detail, fmt.Errorf("revision 53 Apply 需要 %s.%s 表（bootstrap/ensure 后再执行）", SchemaName, SchedulesTable)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return detail, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return detail, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	// 1) 幂等补列补约束（与加法相同一 DDL 文本：单源整组提取 fresh 语句）。
	for _, source := range []string{tieredColumnsSource, tieredChecksSource} {
		statementSQLs := schema.SchemaStatementSQLsBySource(source)
		if len(statementSQLs) == 0 {
			return detail, fmt.Errorf("fresh DDL 清单缺少 %s 语句", source)
		}
		for _, statementSQL := range statementSQLs {
			if _, err := tx.ExecContext(ctx, statementSQL); err != nil {
				return detail, fmt.Errorf("revision 53 执行 %s 失败: %w", source, err)
			}
		}
	}

	// 2) 回填前统计：未回填行中 interval_minutes < 5（回填将被抬到 5）的
	//    行数与总行数。
	var below5 int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+SchemaName+`.`+SchedulesTable+`
		WHERE (active_interval_minutes IS NULL OR idle_interval_minutes IS NULL
		       OR penalty_failure_threshold IS NULL OR consecutive_failures IS NULL)
		  AND interval_minutes < 5`).Scan(&below5); err != nil {
		return detail, fmt.Errorf("统计存量 interval_minutes < 5 行失败: %w", err)
	}
	detail.LegacyIntervalBelow5 = below5
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+SchemaName+`.`+SchedulesTable).Scan(&detail.TotalRows); err != nil {
		return detail, fmt.Errorf("统计 %s 总行数失败: %w", SchedulesTable, err)
	}

	// 3) 回填未回填行：两档间隔 = GREATEST(interval_minutes, 5)（原间隔不足
	//    5 分钟的抬到 5），次数阈值 = 2、计数 = 0。
	result, err := tx.ExecContext(ctx, `UPDATE `+SchemaName+`.`+SchedulesTable+`
		SET active_interval_minutes = GREATEST(interval_minutes, 5),
		    idle_interval_minutes = GREATEST(interval_minutes, 5),
		    penalty_failure_threshold = 2,
		    consecutive_failures = 0
		WHERE active_interval_minutes IS NULL OR idle_interval_minutes IS NULL
		   OR penalty_failure_threshold IS NULL OR consecutive_failures IS NULL`)
	if err != nil {
		return detail, fmt.Errorf("revision 53 回填 %s 失败: %w", SchedulesTable, err)
	}
	detail.BackfilledRows, _ = result.RowsAffected()

	if err := tx.Commit(); err != nil {
		return Rev53ApplyDetail{}, err
	}
	return detail, nil
}
