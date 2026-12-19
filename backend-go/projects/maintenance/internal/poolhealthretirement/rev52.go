package poolhealthretirement

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// queryer 是 *sql.DB（只读 Preflight/Satisfied/Verify）与 *sql.Tx（单事务
// Apply）的公共 SQL 面。
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// isUndefinedRelationOrSchema 判定 PG 42P01（表/关系不存在）与 3F000
// （schema 不存在）。
func isUndefinedRelationOrSchema(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// relationPresent 判定 juhe_business 下指定表/关系是否存在。
func relationPresent(ctx context.Context, q queryer, table string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, SchemaName+"."+table).Scan(&present); err != nil {
		return false, fmt.Errorf("探测 %s.%s 表失败: %w", SchemaName, table, err)
	}
	return present, nil
}

// tableColumnPresent 判定指定 schema/table/column 是否存在。
func tableColumnPresent(ctx context.Context, q queryer, schemaName, table, column string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 AND column_name = $3)`,
		schemaName, table, column).Scan(&present); err != nil {
		return false, fmt.Errorf("探测列 %s.%s.%s 失败: %w", schemaName, table, column, err)
	}
	return present, nil
}

// indexPresentOnSchema 判定指定 schema 下的索引（relkind='i'）是否存在。
func indexPresentOnSchema(ctx context.Context, q queryer, indexName string) (bool, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_class AS relation
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1 AND relation.relname = $2 AND relation.relkind = 'i')`,
		SchemaName, indexName).Scan(&exists); err != nil {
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
		ORDER BY p.oid`, SchemaName, functionName)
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

// fetchTriggerDefs 读取 juhe_business.proxy_profiles 上指定触发器名的
// pg_get_triggerdef 文本；触发器缺失返回空切片。
func fetchTriggerDefs(ctx context.Context, q queryer, triggerName, tableName string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT pg_get_triggerdef(t.oid)
		FROM pg_trigger AS t
		WHERE t.tgrelid = to_regclass($1) AND t.tgname = $2 AND NOT t.tgisinternal`,
		SchemaName+"."+tableName, triggerName)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取触发器 %s 定义失败: %w", triggerName, err)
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

// ---------- Preflight（只读统计，不阻断） ----------

// PreflightReport 是 revision 52 Preflight 的只读统计报告（升级影响面）。
// 统计值不用于阻断：failed 不可分配是用户已确认的目标语义；报告供发布窗
// 人工复核与上线观察基线（完整解析次数/proxy_pool_unavailable 占比的预期
// 增量按这些池的发布前请求量占比折算）。
type PreflightReport struct {
	// FailedPoolMemberProfiles 是池成员中 test_status='failed' 的代理档案数
	//（去重档案）。
	FailedPoolMemberProfiles int
	// PoolsWithFailedMembers 是上述 failed 档案涉及的池数（去重池）。
	PoolsWithFailedMembers int
	// AllUnassignablePools 是「至少有一个成员且全成员不可分配」的启用池数
	//（成员可分配谓词 = 成员启用 + 代理启用 + test_status IS DISTINCT FROM
	// 'failed'；升级后这些池立即不可用）。
	AllUnassignablePools int
	// AccountsOnUnassignablePools 是绑定到上述池的未删除账户数。
	AccountsOnUnassignablePools int
}

// FormatReport 生成供操作者人工复核的单行报告摘要。
func (r PreflightReport) FormatReport() string {
	return fmt.Sprintf("revision 52 Preflight 报告（只读统计，不阻断）：池成员 failed 代理 %d 个（涉及池 %d 个）；全成员不可分配启用池 %d 个（绑定未删除账户 %d 个）",
		r.FailedPoolMemberProfiles, r.PoolsWithFailedMembers,
		r.AllUnassignablePools, r.AccountsOnUnassignablePools)
}

// unassignablePoolPredicate 是「全成员不可分配的启用池」谓词（成员可分配
// 谓词与目标态契约一致：成员启用 + 代理启用 + test_status IS DISTINCT FROM
// 'failed'；只统计至少有一个成员的池——空池在升级前已不可用，不计入增量）。
// 全部关系显式 juhe_business 限定（Preflight/Satisfied/Verify 跑在连接默认
// search_path 上，不依赖会话级 SET）。
const unassignablePoolPredicate = `pl.enabled
  AND EXISTS (SELECT 1 FROM juhe_business.proxy_pool_members present WHERE present.pool_id = pl.id)
  AND NOT EXISTS (
    SELECT 1 FROM juhe_business.proxy_pool_members m
    JOIN juhe_business.proxy_profiles p ON p.id = m.proxy_profile_id
    WHERE m.pool_id = pl.id
      AND m.enabled
      AND p.enabled
      AND p.test_status IS DISTINCT FROM 'failed')`

// Rev52Preflight 只读复算 revision 52 升级影响面：池成员 failed 代理/池统计
// 与全成员不可分配启用池及其绑定账户数。统计值不阻断（恒返回 nil 错误），
// 查询错误 fail-closed（返回错误，发布流程中止）；不修改任何数据/账本。
func Rev52Preflight(ctx context.Context, db *sql.DB) (PreflightReport, error) {
	report := PreflightReport{}

	if err := db.QueryRowContext(ctx, `
		SELECT count(DISTINCT m.proxy_profile_id), count(DISTINCT m.pool_id)
		  FROM juhe_business.proxy_pool_members m
		  JOIN juhe_business.proxy_profiles p ON p.id = m.proxy_profile_id
		 WHERE p.test_status = 'failed'`).Scan(
		&report.FailedPoolMemberProfiles, &report.PoolsWithFailedMembers); err != nil {
		return PreflightReport{}, fmt.Errorf("统计池成员 failed 代理失败: %w", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT count(*)
		  FROM juhe_business.proxy_pools pl
		 WHERE `+unassignablePoolPredicate).Scan(&report.AllUnassignablePools); err != nil {
		return PreflightReport{}, fmt.Errorf("统计全成员不可分配启用池失败: %w", err)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT count(*)
		  FROM juhe_business.accounts a
		 WHERE a.deleted_at IS NULL
		   AND a.proxy_pool_id IS NOT NULL
		   AND EXISTS (
		     SELECT 1 FROM juhe_business.proxy_pools pl
		      WHERE pl.id = a.proxy_pool_id
		        AND `+unassignablePoolPredicate+`)`).Scan(&report.AccountsOnUnassignablePools); err != nil {
		return PreflightReport{}, fmt.Errorf("统计不可分配池绑定账户失败: %w", err)
	}

	return report, nil
}

// ---------- 终态判据（Satisfied/Verify 同源） ----------

// rev52Problems 评估 rev52 终态偏差：三列与到期索引不存在 + 代理档案 dirty
// 触发器逐函数/逐触发器精确断言（函数不含池健康标识、含 NEW.test_status
// failed 判定与池成员分支；触发器 UPDATE OF 列清单含 test_status）。
// proxy_profiles 表缺席由调用方处理（Satisfied 未满足、Verify 报错）。
func rev52Problems(ctx context.Context, q queryer) ([]string, error) {
	problems := []string{}

	for _, column := range poolHealthColumns {
		present, err := tableColumnPresent(ctx, q, SchemaName, ProxyProfilesTable, column)
		if err != nil {
			return nil, err
		}
		if present {
			problems = append(problems, fmt.Sprintf("proxy_profiles.%s 列仍在位", column))
		}
	}

	indexPresent, err := indexPresentOnSchema(ctx, q, poolHealthDueIndexName)
	if err != nil {
		return nil, err
	}
	if indexPresent {
		problems = append(problems, fmt.Sprintf("索引 %s 仍在位", poolHealthDueIndexName))
	}

	profileDefs, err := fetchTriggerFunctionDefs(ctx, q, proxyProfileDirtyTriggerFunction)
	if err != nil {
		return nil, err
	}
	if len(profileDefs) == 0 {
		problems = append(problems, fmt.Sprintf("触发器函数 %s 缺失", proxyProfileDirtyTriggerFunction))
	} else {
		for _, def := range profileDefs {
			for _, token := range poolHealthColumns {
				if strings.Contains(def, token) {
					problems = append(problems, fmt.Sprintf(
						"触发器函数 %s 源码仍含池健康标识 %s", proxyProfileDirtyTriggerFunction, token))
				}
			}
			if !strings.Contains(def, "(NEW.test_status = 'failed')") ||
				!strings.Contains(def, "(OLD.test_status = 'failed')") {
				problems = append(problems, fmt.Sprintf(
					"触发器函数 %s 源码缺少 NEW/OLD test_status failed 布尔跃迁判定",
					proxyProfileDirtyTriggerFunction))
			}
			if !strings.Contains(def, "proxy_pool_members.proxy_profile_id") {
				problems = append(problems, fmt.Sprintf(
					"触发器函数 %s 源码缺少 proxy_pool_members.proxy_profile_id 池成员分支",
					proxyProfileDirtyTriggerFunction))
			}
		}
	}

	triggerDefs, err := fetchTriggerDefs(ctx, q, proxyProfileDirtyTriggerName, ProxyProfilesTable)
	if err != nil {
		return nil, err
	}
	if len(triggerDefs) == 0 {
		problems = append(problems, fmt.Sprintf("触发器 %s 缺失", proxyProfileDirtyTriggerName))
	} else {
		for _, def := range triggerDefs {
			if !strings.Contains(def, "UPDATE") || !strings.Contains(def, "test_status") {
				problems = append(problems, fmt.Sprintf(
					"触发器 %s 定义未按 UPDATE OF 监听 test_status: %s",
					proxyProfileDirtyTriggerName, def))
			}
			for _, token := range poolHealthColumns {
				if strings.Contains(def, token) {
					problems = append(problems, fmt.Sprintf(
						"触发器 %s 定义仍监听池健康列 %s", proxyProfileDirtyTriggerName, token))
				}
			}
		}
	}

	return problems, nil
}

// Rev52Satisfied 判定 revision 52 达成：proxy_profiles 表不存在 → 未满足
// （空库语义，引擎 ensure 建表后重求值）；表存在时要求三列与到期索引不存在
// 且触发器函数/触发器文本断言成立。
func Rev52Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	tablePresent, err := relationPresent(ctx, db, ProxyProfilesTable)
	if err != nil {
		return false, err
	}
	if !tablePresent {
		return false, nil
	}
	problems, err := rev52Problems(ctx, db)
	if err != nil {
		return false, err
	}
	return len(problems) == 0, nil
}

// Rev52Verify 终态核验（与 Satisfied 同口径，失败给出逐项偏差）。
func Rev52Verify(ctx context.Context, db *sql.DB) error {
	tablePresent, err := relationPresent(ctx, db, ProxyProfilesTable)
	if err != nil {
		return err
	}
	if !tablePresent {
		return errors.New("revision 52 终态核验失败：proxy_profiles 表不存在")
	}
	problems, err := rev52Problems(ctx, db)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 52 终态核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// ---------- Apply（单事务，Destructive） ----------

// Rev52ApplyDetail 是 revision 52 单事务 Apply 的 detail 字段。布尔/计数语义
// 为「对应 DROP 语句已执行」（IF EXISTS 幂等，列/索引已删时语句零写入，
// detail 不区分实际命中数）。
type Rev52ApplyDetail struct {
	IndexDropped     bool
	ColumnsDropped   int
	TriggerRefreshed bool
	ProxyProfileFunc string
}

// Detail 转换为升级账本 detail map。
func (d Rev52ApplyDetail) Detail() map[string]any {
	return map[string]any{
		"indexDropped":     d.IndexDropped,
		"columnsDropped":   d.ColumnsDropped,
		"triggerRefreshed": d.TriggerRefreshed,
		"proxyProfileFunc": d.ProxyProfileFunc,
	}
}

// Rev52Apply 在单事务内完成 revision 52 的结构收敛与触发器重装：先执行
// fresh 目标文本 proxy-pool-dirty-triggers（新函数只引用 test_status 与
// proxy_pool_members，不再引用待删列——确保删列时旧触发器不再引用待删列），
// 随后 DROP INDEX 到期索引、DROP 三条池健康投影列。失败整体回滚；重跑幂等
//（列/索引已删时 DROP IF EXISTS 零写入，触发器文本仍重装）。
func Rev52Apply(ctx context.Context, db *sql.DB) (Rev52ApplyDetail, error) {
	detail := Rev52ApplyDetail{}
	tablePresent, err := relationPresent(ctx, db, ProxyProfilesTable)
	if err != nil {
		return detail, err
	}
	if !tablePresent {
		return detail, errors.New("revision 52 Apply 需要 proxy_profiles 表（bootstrap/ensure 后再执行）")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return detail, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return detail, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	// 1) fresh 单源触发器语句重装（同事务，先于删列）：proxy-pool-dirty-triggers
	//    文本重装后，旧触发器不再引用待删三列。
	proxyPoolSQL := schema.SchemaStatementSQLBySource(proxyPoolDirtyTriggerSource)
	if proxyPoolSQL == "" {
		return detail, fmt.Errorf("fresh DDL 清单缺少 %s 语句", proxyPoolDirtyTriggerSource)
	}
	if _, err := tx.ExecContext(ctx, proxyPoolSQL); err != nil {
		return detail, fmt.Errorf("重装 %s 触发器失败: %w", proxyPoolDirtyTriggerSource, err)
	}
	detail.TriggerRefreshed = true
	detail.ProxyProfileFunc = proxyProfileDirtyTriggerFunction

	// 2) DROP INDEX 到期索引（IF EXISTS 幂等）。
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		`DROP INDEX IF EXISTS %s.%s`, SchemaName, poolHealthDueIndexName)); err != nil {
		return detail, fmt.Errorf("revision 52 dropIndex 失败: %w", err)
	}
	detail.IndexDropped = true

	// 3) DROP COLUMN 三条池健康投影列（IF EXISTS 幂等，顺序与
	//    DestructiveTargets/poolHealthColumns 一致）。
	for _, column := range poolHealthColumns {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE %s.%s DROP COLUMN IF EXISTS %s`, SchemaName, ProxyProfilesTable, column)); err != nil {
			return detail, fmt.Errorf("revision 52 dropColumn %s 失败: %w", column, err)
		}
		detail.ColumnsDropped++
	}

	if err := tx.Commit(); err != nil {
		return Rev52ApplyDetail{}, err
	}
	return detail, nil
}
