// rev52 的 pgtestkit 隔离真库验证（计划 §6.4 完成判定必要条件，需
// JUHE_AI_TEST_EXTERNAL=1 授权后运行；未授权时整文件 SKIP，离线契约由
// rev52_test.go 覆盖）：
//   - fresh 形状库 rev52 已满足、Apply 幂等且形状摘要不变、实际
//     proxy_profiles UPDATE（含 test_status）可写不报 42703；
//   - rev51 形状升级夹具（三列 + 到期索引 + 旧触发器文本）经 Preflight 统计、
//     Apply 单事务收敛后终态与 fresh 形状一致、旧触发器不再引用池健康列、
//     重跑幂等；
//   - failed 跃迁标脏（进入/离开 failed 标脏一次）与 passed↔warning↔unknown
//     变化不标脏。
package poolhealthretirement

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const (
	pgSeedNowText = "2026-12-19T00:00:00Z"
	pgSeedModel   = "test-model"
)

// rev51ShapeProxyDirtyTriggerSQL 是 revision 51 时代（本批退役前）的
// proxy-profile dirty 触发器函数文本（pool_health dead 布尔分支），仅作
// rev52 升级夹具；fresh 单源文本已收敛为 test_status failed 跃迁门。
const rev51ShapeProxyDirtyTriggerSQL = `
CREATE OR REPLACE FUNCTION account_list_availability_proxy_profile_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'UPDATE' THEN
    RETURN NULL;
  END IF;
  IF ROW(NEW.name, NEW.type, NEW.enabled) IS NOT DISTINCT FROM ROW(OLD.name, OLD.type, OLD.enabled)
     AND ((OLD.pool_health_status IS NOT DISTINCT FROM 'dead') IS NOT DISTINCT FROM (NEW.pool_health_status IS NOT DISTINCT FROM 'dead')) THEN
    RETURN NULL;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id FROM accounts
    INNER JOIN proxy_pool_members ON proxy_pool_members.pool_id = accounts.proxy_pool_id
    WHERE proxy_pool_members.proxy_profile_id = NEW.id
  ), 'proxy_profile_changed');
  RETURN NULL;
END;
$function$;
`

// newFreshPGTestDB 建立 EnsurePostgres fresh 形状隔离库（无池健康列/索引，
// 触发器为 rev52 目标文本）。
func newFreshPGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	return pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
}

// newRev51ShapePGTestDB 建立带 rev51 时代池健康形态的升级夹具库：
// EnsurePostgres 基础上回拨三条池健康投影列、到期索引与旧触发器文本
// （dead 布尔分支 + AFTER UPDATE OF ... pool_health_status），用于 rev52
// 升级收敛测试。
func newRev51ShapePGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	return pgtestkit.NewTestDatabase(t, prepareRev51ShapeFixture)
}

func prepareRev51ShapeFixture(ctx context.Context, db *sql.DB) error {
	if _, err := schema.EnsurePostgres(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return err
	}
	legacyDDL := []string{
		`ALTER TABLE juhe_business.proxy_profiles ADD COLUMN IF NOT EXISTS pool_health_status text CHECK (pool_health_status IS NULL OR pool_health_status IN ('healthy','degraded','dead','unknown'))`,
		`ALTER TABLE juhe_business.proxy_profiles ADD COLUMN IF NOT EXISTS pool_health_failure_streak integer NOT NULL DEFAULT 0`,
		`ALTER TABLE juhe_business.proxy_profiles ADD COLUMN IF NOT EXISTS pool_health_checked_at timestamptz`,
		`DROP INDEX IF EXISTS juhe_business.idx_proxy_profiles_pool_health_due`,
		`CREATE INDEX idx_proxy_profiles_pool_health_due ON juhe_business.proxy_profiles(pool_health_checked_at NULLS FIRST, id)`,
	}
	for _, statement := range legacyDDL {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("安装 rev51 池健康形态失败: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, rev51ShapeProxyDirtyTriggerSQL); err != nil {
		return fmt.Errorf("安装旧 proxy-profile dirty 触发器函数失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		`DROP TRIGGER IF EXISTS %s ON juhe_business.proxy_profiles`, proxyProfileDirtyTriggerName)); err != nil {
		return fmt.Errorf("卸载新触发器失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		`CREATE TRIGGER %s AFTER UPDATE OF name, type, enabled, pool_health_status ON juhe_business.proxy_profiles FOR EACH ROW EXECUTE FUNCTION juhe_business.%s()`,
		proxyProfileDirtyTriggerName, proxyProfileDirtyTriggerFunction)); err != nil {
		return fmt.Errorf("安装旧触发器失败: %w", err)
	}
	return tx.Commit()
}

// ---- 夹具种子（本包自足，不依赖 directproxymigration 私有助手） ----

func pgSeedSystemAccount(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ($1, $1, $1, 'user', 'active', 'x', $2, $2)
		ON CONFLICT (id) DO NOTHING`, id, pgSeedNowText); err != nil {
		t.Fatalf("seed system_accounts %s: %v", id, err)
	}
}

func pgSeedProxyProfile(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name, testStatus string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_profiles
		(id, system_account_id, name, type, host, port, test_status, created_at, updated_at)
		VALUES ($1, $2, $3, 'http', '127.0.0.1', 8080, $4, $5, $5)`,
		id, systemID, name, testStatus, pgSeedNowText); err != nil {
		t.Fatalf("seed proxy_profiles %s: %v", id, err)
	}
}

func pgSeedProxyPool(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pools
		(id, system_account_id, name, description, strategy, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, NULL, 'round_robin', true, $4, $4)`,
		id, systemID, name, pgSeedNowText); err != nil {
		t.Fatalf("seed proxy_pools %s: %v", id, err)
	}
}

func pgSeedProxyPoolMember(t *testing.T, ctx context.Context, db *sql.DB, poolID, profileID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pool_members
		(pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ($1, $2, (SELECT COALESCE(MAX(priority) + 1, 0) FROM juhe_business.proxy_pool_members WHERE pool_id = $1), 1, true, $3, $3)`,
		poolID, profileID, pgSeedNowText); err != nil {
		t.Fatalf("seed proxy_pool_members %s/%s: %v", poolID, profileID, err)
	}
}

// pgSeedPoolAccount 插入绑定池的活跃账户（含 health-check 支持模型复合外键
// 的事务内回填），返回账户 ID。
func pgSeedPoolAccount(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, poolID string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("seed pool account %s begin: %v", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, credentials_encrypted,
		 protocol_face, proxy_pool_id, created_at, updated_at)
		VALUES ($1, $2, 'gpt', $3, 'sealed', 'chat_completions', $4, $5, $5)`,
		id, systemID, id, poolID, pgSeedNowText); err != nil {
		t.Fatalf("seed pool account %s insert: %v", id, err)
	}
	modelID := "hm_" + id
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $4)`,
		id, modelID, pgSeedModel, pgSeedNowText); err != nil {
		t.Fatalf("seed pool account %s support model: %v", id, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
		SET health_check_supported_model_id = $1 WHERE id = $2`, modelID, id); err != nil {
		t.Fatalf("seed pool account %s backfill health model: %v", id, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed pool account %s commit: %v", id, err)
	}
}

func pgMustExec(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("exec 失败（%s）: %v", query, err)
	}
}

func pgQueryScalarInt(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&value); err != nil {
		t.Fatalf("query 失败（%s）: %v", query, err)
	}
	return value
}

// assertRev52TriggerDefs 在已连接库上执行 rev52 触发器文本断言：函数不含
// 池健康标识、含 NEW/OLD failed 布尔跃迁判定与池成员分支；触发器定义按
// UPDATE OF 监听 test_status 且不监听池健康列。
func assertRev52TriggerDefs(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	profileDefs, err := fetchTriggerFunctionDefs(ctx, db, proxyProfileDirtyTriggerFunction)
	if err != nil {
		t.Fatalf("读取触发器函数定义失败: %v", err)
	}
	if len(profileDefs) == 0 {
		t.Fatalf("缺少函数 %s", proxyProfileDirtyTriggerFunction)
	}
	for _, def := range profileDefs {
		for _, token := range poolHealthColumns {
			if strings.Contains(def, token) {
				t.Fatalf("%s 定义仍含池健康标识 %s:\n%s", proxyProfileDirtyTriggerFunction, token, def)
			}
		}
		if !strings.Contains(def, "(NEW.test_status = 'failed')") || !strings.Contains(def, "(OLD.test_status = 'failed')") {
			t.Fatalf("%s 定义缺 NEW/OLD test_status failed 跃迁判定:\n%s", proxyProfileDirtyTriggerFunction, def)
		}
		if !strings.Contains(def, "proxy_pool_members.proxy_profile_id") {
			t.Fatalf("%s 定义缺池成员分支:\n%s", proxyProfileDirtyTriggerFunction, def)
		}
	}
	triggerDefs, err := fetchTriggerDefs(ctx, db, proxyProfileDirtyTriggerName, ProxyProfilesTable)
	if err != nil {
		t.Fatalf("读取触发器定义失败: %v", err)
	}
	if len(triggerDefs) == 0 {
		t.Fatalf("缺少触发器 %s", proxyProfileDirtyTriggerName)
	}
	for _, def := range triggerDefs {
		if !strings.Contains(def, "UPDATE") || !strings.Contains(def, "test_status") {
			t.Fatalf("触发器 %s 未按 UPDATE OF 监听 test_status: %s", proxyProfileDirtyTriggerName, def)
		}
		for _, token := range poolHealthColumns {
			if strings.Contains(def, token) {
				t.Fatalf("触发器 %s 仍监听池健康列 %s: %s", proxyProfileDirtyTriggerName, token, def)
			}
		}
	}
}

// TestRev52FreshPathPG 验证 fresh 库（EnsurePostgres 后列/索引本就不存在、
// 触发器已是目标文本）的 Satisfied/Apply/Verify、形状不变与实际 UPDATE 可写。
func TestRev52FreshPathPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := newFreshPGTestDB(t)
	ctx := context.Background()
	db := td.DB
	digestBefore, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh 形状摘要失败: %v", err)
	}
	if satisfied, err := Rev52Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("fresh 库 Rev52Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	// fresh 列不存在仍必须重装触发器（fresh 路径确定性），不得跳过。
	detail, err := Rev52Apply(ctx, db)
	if err != nil {
		t.Fatalf("fresh 库 Rev52Apply 失败: %v", err)
	}
	if !detail.TriggerRefreshed || detail.ColumnsDropped != 3 || !detail.IndexDropped {
		t.Fatalf("fresh 库 Rev52Apply detail 不符: %+v", detail)
	}
	if err := Rev52Verify(ctx, db); err != nil {
		t.Fatalf("fresh 库 Rev52Verify 失败: %v", err)
	}
	assertRev52TriggerDefs(t, ctx, db)
	digestAfter, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh 重装后形状摘要失败: %v", err)
	}
	if digestBefore != digestAfter {
		t.Fatalf("fresh 库 Rev52Apply 不应改变形状摘要:\nbefore=%s\nafter=%s", digestBefore, digestAfter)
	}
	// 实际 proxy_profiles UPDATE（test_status 列在触发器监听清单内）不报 42703。
	pgSeedSystemAccount(t, ctx, db, "sys_fresh52")
	pgSeedProxyProfile(t, ctx, db, "prof_fresh52", "sys_fresh52", "fresh 代理", "unknown")
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'failed' WHERE id = 'prof_fresh52'`)
	// Preflight 只读统计在 fresh 库可用（零统计）。
	report, err := Rev52Preflight(ctx, db)
	if err != nil {
		t.Fatalf("fresh 库 Rev52Preflight 失败: %v", err)
	}
	if report.FailedPoolMemberProfiles != 0 || report.AllUnassignablePools != 0 {
		t.Fatalf("fresh 库 Preflight 应零统计: %+v", report)
	}
}

// TestRev52UpgradeFixtureConvergencePG 验证 rev51 形状升级夹具经 Preflight
// 统计与 Apply 单事务收敛后，终态与 fresh 形状一致、旧触发器不再引用池健康
// 列、Apply 重跑幂等。
func TestRev52UpgradeFixtureConvergencePG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	fresh := newFreshPGTestDB(t)
	upgraded := newRev51ShapePGTestDB(t)
	db := upgraded.DB

	// 影响面夹具：① 启用池 pool_conv52 挂两个启用成员（一个 failed、一个 passed）
	// 与一个绑定账户；② 启用池 pool_conv52_bad 仅挂一个 failed 成员与一个绑定
	// 账户 → Preflight 应报 failed 档案 2、涉及池 2、全成员不可分配启用池 1、
	// 绑定账户 1（该池升级后立即不可用）。
	pgSeedSystemAccount(t, ctx, db, "sys_conv52")
	pgSeedProxyProfile(t, ctx, db, "prof_bad52", "sys_conv52", "失败代理", "failed")
	pgSeedProxyProfile(t, ctx, db, "prof_ok52", "sys_conv52", "正常代理", "passed")
	pgSeedProxyProfile(t, ctx, db, "prof_only_bad52", "sys_conv52", "唯一失败代理", "failed")
	pgSeedProxyPool(t, ctx, db, "pool_conv52", "sys_conv52", "收敛池")
	pgSeedProxyPoolMember(t, ctx, db, "pool_conv52", "prof_bad52")
	pgSeedProxyPoolMember(t, ctx, db, "pool_conv52", "prof_ok52")
	pgSeedPoolAccount(t, ctx, db, "acc_conv52", "sys_conv52", "pool_conv52")
	pgSeedProxyPool(t, ctx, db, "pool_conv52_bad", "sys_conv52", "全失败池")
	pgSeedProxyPoolMember(t, ctx, db, "pool_conv52_bad", "prof_only_bad52")
	pgSeedPoolAccount(t, ctx, db, "acc_conv52_bad", "sys_conv52", "pool_conv52_bad")

	// Preflight 只读统计（不阻断），查询错误 fail-closed。
	report, err := Rev52Preflight(ctx, db)
	if err != nil {
		t.Fatalf("升级夹具 Rev52Preflight 失败: %v", err)
	}
	if report.FailedPoolMemberProfiles != 2 || report.PoolsWithFailedMembers != 2 ||
		report.AllUnassignablePools != 1 || report.AccountsOnUnassignablePools != 1 {
		t.Fatalf("升级夹具 Preflight 统计不符: %+v", report)
	}
	t.Log(report.FormatReport())

	// 升级前 Satisfied 未满足（三列与索引仍在位、旧触发器文本）。
	if satisfied, err := Rev52Satisfied(ctx, db); err != nil || satisfied {
		t.Fatalf("升级夹具 Rev52Satisfied = (%v, %v), want (false, nil)", satisfied, err)
	}

	detail, err := Rev52Apply(ctx, db)
	if err != nil {
		t.Fatalf("升级夹具 Rev52Apply 失败: %v", err)
	}
	if !detail.IndexDropped || detail.ColumnsDropped != 3 || !detail.TriggerRefreshed {
		t.Fatalf("升级夹具 Rev52Apply detail 不符: %+v", detail)
	}
	if satisfied, err := Rev52Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("升级后 Rev52Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	if err := Rev52Verify(ctx, db); err != nil {
		t.Fatalf("升级后 Rev52Verify 失败: %v", err)
	}
	assertRev52TriggerDefs(t, ctx, db)
	// 三列与索引均不存在。
	if got := pgQueryScalarInt(t, ctx, db, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'proxy_profiles'
		  AND column_name = ANY($1::text[])`, []string(poolHealthColumns)); got != 0 {
		t.Fatalf("池健康列残留 %d 列", got)
	}
	if got := pgQueryScalarInt(t, ctx, db, `SELECT count(*) FROM pg_class AS relation
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = 'juhe_business' AND relation.relname = $1`, poolHealthDueIndexName); got != 0 {
		t.Fatalf("到期索引仍在位: %d", got)
	}
	// 升级库实际 UPDATE（failed 跃迁）不报 42703。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'warning' WHERE id = 'prof_bad52'`)

	// 升级后形状摘要与 fresh 一致（列/索引/约束三类）。
	upgradedDigest, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("升级库形状摘要失败: %v", err)
	}
	freshDigest, err := schema.PostgresActualShapeDigest(ctx, fresh.DB)
	if err != nil {
		t.Fatalf("fresh 形状摘要失败: %v", err)
	}
	if upgradedDigest != freshDigest {
		t.Fatalf("rev52 升级后形状摘要与 fresh 不一致:\nupgraded=%s\nfresh=%s", upgradedDigest, freshDigest)
	}

	// rev52 重跑幂等（列/索引已删仍重装触发器），Satisfied/Verify 通过。
	if _, err := Rev52Apply(ctx, db); err != nil {
		t.Fatalf("Rev52Apply 重跑失败: %v", err)
	}
	if satisfied, err := Rev52Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("重跑后 Rev52Satisfied = (%v, %v)", satisfied, err)
	}
	if err := Rev52Verify(ctx, db); err != nil {
		t.Fatalf("重跑后 Rev52Verify 失败: %v", err)
	}
	// Preflight 在已升级库上仍可统计（prof_bad52 已改 warning，仅 prof_only_bad52
	// 仍为 failed；pool_conv52_bad 仍全成员不可分配）。
	report2, err := Rev52Preflight(ctx, db)
	if err != nil {
		t.Fatalf("升级后 Rev52Preflight 失败: %v", err)
	}
	if report2.FailedPoolMemberProfiles != 1 || report2.AllUnassignablePools != 1 {
		t.Fatalf("升级后 Preflight 统计不符: %+v", report2)
	}
}

// TestRev52FailedTransitionDirtyMarkingPG 验证 failed 布尔跃迁标脏语义：
// 进入/离开 failed 各标脏一次，passed↔warning↔unknown 变化与同值 UPDATE
// 不标脏。
func TestRev52FailedTransitionDirtyMarkingPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := newFreshPGTestDB(t)
	ctx := context.Background()
	db := td.DB

	pgSeedSystemAccount(t, ctx, db, "sys_dirty52")
	pgSeedProxyProfile(t, ctx, db, "prof_dirty52", "sys_dirty52", "脏标记代理", "unknown")
	pgSeedProxyPool(t, ctx, db, "pool_dirty52", "sys_dirty52", "脏标记池")
	pgSeedProxyPoolMember(t, ctx, db, "pool_dirty52", "prof_dirty52")
	pgSeedPoolAccount(t, ctx, db, "acc_dirty52", "sys_dirty52", "pool_dirty52")

	// dirty 行的 generation 变化即「标脏一次」（同账户 ON CONFLICT DO UPDATE
	// 递增 generation，行数恒 1）。
	dirtyGeneration := func() (sql.NullInt64, bool) {
		var generation sql.NullInt64
		err := db.QueryRowContext(ctx,
			`SELECT generation FROM juhe_business.account_list_availability_dirty
			 WHERE account_id = 'acc_dirty52'`).Scan(&generation)
		if errors.Is(err, sql.ErrNoRows) {
			return sql.NullInt64{}, false
		}
		if err != nil {
			t.Fatalf("读 dirty 行失败: %v", err)
		}
		return generation, generation.Valid
	}
	expectGeneration := func(wantPresent bool, wantGeneration int64, stage string) {
		t.Helper()
		generation, present := dirtyGeneration()
		if present != wantPresent {
			t.Fatalf("%s: dirty 行 presence = %v, want %v", stage, present, wantPresent)
		}
		if present && generation.Int64 != wantGeneration {
			t.Fatalf("%s: dirty generation = %d, want %d", stage, generation.Int64, wantGeneration)
		}
	}

	// 播种 accounts INSERT/UPDATE 会按既有语句级触发器标脏；清除播种痕迹后
	// 从干净基线测 test_status 跃迁的增量。
	pgMustExec(t, ctx, db, `DELETE FROM juhe_business.account_list_availability_dirty WHERE account_id = 'acc_dirty52'`)
	expectGeneration(false, 0, "初始")
	// unknown → warning：其余 test_status 变化不标脏。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'warning' WHERE id = 'prof_dirty52'`)
	expectGeneration(false, 0, "unknown→warning")
	// warning → passed：不标脏。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'passed' WHERE id = 'prof_dirty52'`)
	expectGeneration(false, 0, "warning→passed")
	// passed → failed：进入 failed 标脏一次。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'failed' WHERE id = 'prof_dirty52'`)
	expectGeneration(true, 1, "passed→failed")
	var reason string
	if err := db.QueryRowContext(ctx,
		`SELECT reason FROM juhe_business.account_list_availability_dirty
		 WHERE account_id = 'acc_dirty52'`).Scan(&reason); err != nil {
		t.Fatalf("读 dirty reason 失败: %v", err)
	}
	if reason != "proxy_profile_changed" {
		t.Fatalf("dirty reason = %q, want proxy_profile_changed", reason)
	}
	// failed → failed（同值 UPDATE，仍命中 UPDATE OF 列清单但布尔未跃迁）：不标脏。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'failed' WHERE id = 'prof_dirty52'`)
	expectGeneration(true, 1, "failed→failed")
	// failed → passed：离开 failed 标脏一次。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET test_status = 'passed' WHERE id = 'prof_dirty52'`)
	expectGeneration(true, 2, "failed→passed")
	// name 变化：ROW 守卫命中，标脏一次。
	pgMustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles
		SET name = '脏标记代理-改名' WHERE id = 'prof_dirty52'`)
	expectGeneration(true, 3, "name 变化")
}

// TestRev52PreflightFailClosedPG 验证查询错误 fail-closed：空库（无
// juhe_business schema）上 Preflight 返回错误而非零统计。
func TestRev52PreflightFailClosedPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t)
	if _, err := Rev52Preflight(context.Background(), td.DB); err == nil {
		t.Fatal("空库 Rev52Preflight 应 fail-closed 返回错误")
	}
}
