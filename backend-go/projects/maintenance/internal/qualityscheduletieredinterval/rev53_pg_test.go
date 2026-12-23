// rev53 的 pgtestkit 隔离真库验证（需 JUHE_AI_TEST_EXTERNAL=1 授权后运行；
// 未授权时整文件 SKIP，离线契约由 rev53_test.go 覆盖）：
//   - N-1 形状夹具（只有 interval_minutes，行含 60/180/3/1）：Satisfied 返回
//     (false, nil) 不报错（计划期求值先于加法相，无 42703）；Apply 单事务
//     补列补约束后两档 = max(原值, 5)（60/180/5/5，原间隔不足 5 抬到 5，
//     旧列原值不动）、次数 2、计数 0，Verify 通过、detail 计数准确；重复
//     执行零写入；
//   - fresh 形状（加法相已建列、无行）：Satisfied 为真、Apply 零写入；
//   - fresh 与迁移库五个 CHECK 在 pg_constraint 中 conname 与
//     pg_get_constraintdef 同文同名；
//   - CHECK 生效：空闲间隔小于活跃间隔、次数阈值 6、间隔 0、两档间隔 4
//     被拒，两档间隔 5 被接受。
package qualityscheduletieredinterval

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const (
	pgSeedNowText = "2026-12-22T00:00:00Z"
	pgSeedModel   = "test-model"
)

// pgSeedScheduleAccount 插入计划表外键所需的最小系统账户与账户行（含
// health-check 支持模型复合外键的事务内回填）。
func pgSeedScheduleAccount(t *testing.T, ctx context.Context, db *sql.DB, systemID, accountID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ($1, $1, $1, 'user', 'active', 'x', $2, $2)
		ON CONFLICT (id) DO NOTHING`, systemID, pgSeedNowText); err != nil {
		t.Fatalf("seed system_accounts %s: %v", systemID, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("seed account %s begin: %v", accountID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, credentials_encrypted, protocol_face, created_at, updated_at)
		VALUES ($1, $2, 'gpt', $3, 'sealed', 'chat_completions', $4, $4)`,
		accountID, systemID, accountID, pgSeedNowText); err != nil {
		t.Fatalf("seed account %s insert: %v", accountID, err)
	}
	modelID := "hm_" + accountID
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $4)`,
		accountID, modelID, pgSeedModel, pgSeedNowText); err != nil {
		t.Fatalf("seed account %s support model: %v", accountID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
		SET health_check_supported_model_id = $1 WHERE id = $2`, modelID, accountID); err != nil {
		t.Fatalf("seed account %s backfill health model: %v", accountID, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed account %s commit: %v", accountID, err)
	}
}

// newFreshPGTestDB 建立 EnsurePostgres fresh 形状隔离库（四列与五个 CHECK
// 由建表内联在位）。
func newFreshPGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	return pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
}

// prepareN1ShapeFixture 在 EnsurePostgres 基础上回拨出 revision 52 时代
// （N-1）形状：删除四新列与五个具名 CHECK，只留 interval_minutes 旧列与
// 既有 interval_minutes_range_check 迁移约束。
func prepareN1ShapeFixture(ctx context.Context, db *sql.DB) error {
	if _, err := schema.EnsurePostgres(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, constraint := range tieredCheckConstraints {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE juhe_business.%s DROP CONSTRAINT IF EXISTS %s`, SchedulesTable, constraint)); err != nil {
			return fmt.Errorf("卸载 %s 失败: %w", constraint, err)
		}
	}
	for _, column := range tieredColumns {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE juhe_business.%s DROP COLUMN IF EXISTS %s`, SchedulesTable, column)); err != nil {
			return fmt.Errorf("卸载列 %s 失败: %w", column, err)
		}
	}
	return tx.Commit()
}

// newN1ShapePGTestDB 建立带 N-1 形状与四行存量计划（interval 60/180/3/1，
// 含原间隔不足 5 的 3/1 两行，用于验证回填抬升）的升级夹具库。
func newN1ShapePGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t, prepareN1ShapeFixture)
	ctx := context.Background()
	db := td.DB
	for i, interval := range []int{60, 180, 3, 1} {
		systemID := fmt.Sprintf("sys_n1_%d", i)
		accountID := fmt.Sprintf("acc_n1_%d", i)
		scheduleID := fmt.Sprintf("sched_n1_%d", i)
		pgSeedScheduleAccount(t, ctx, db, systemID, accountID)
		if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.model_quality_schedules
			(id, system_account_id, account_id, model, interval_minutes, next_run_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6, $6)`,
			scheduleID, systemID, accountID, pgSeedModel, interval, pgSeedNowText); err != nil {
			t.Fatalf("seed schedule %s: %v", scheduleID, err)
		}
	}
	return td
}

// fetchConstraintDefs 读取五个具名 CHECK 的 (conname, pg_get_constraintdef)
// 映射（按 conname 排序），供 fresh 与迁移库同文比对。
func fetchConstraintDefs(t *testing.T, ctx context.Context, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT c.conname, pg_get_constraintdef(c.oid)
		FROM pg_constraint AS c
		JOIN pg_class AS relation ON relation.oid = c.conrelid
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1 AND relation.relname = $2 AND c.conname = ANY($3::text[])
		ORDER BY c.conname`, SchemaName, SchedulesTable, "{"+strings.Join(tieredCheckConstraints, ",")+"}")
	if err != nil {
		t.Fatalf("读取 CHECK 约束失败: %v", err)
	}
	defer rows.Close()
	defs := map[string]string{}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatalf("扫描 CHECK 约束失败: %v", err)
		}
		defs[name] = def
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历 CHECK 约束失败: %v", err)
	}
	return defs
}

// assertTieredShape 统一断言：四列在位 + 五 CHECK 在位 + 无未回填行
// （Satisfied 与 Verify 双双通过）。
func assertTieredShape(t *testing.T, ctx context.Context, db *sql.DB, stage string) {
	t.Helper()
	satisfied, err := Rev53Satisfied(ctx, db)
	if err != nil || !satisfied {
		t.Fatalf("%s: Rev53Satisfied = (%v, %v), want (true, nil)", stage, satisfied, err)
	}
	if err := Rev53Verify(ctx, db); err != nil {
		t.Fatalf("%s: Rev53Verify 失败: %v", stage, err)
	}
}

// TestRev53N1ShapeBackfillPG 验证 N-1 形状夹具：Satisfied 容忍列缺席返回
// (false, nil)；Apply 单事务补列补约束并按 max(原值, 5) 回填（原间隔不足
// 5 的行抬到 5）；Verify 通过；重跑零写入。
func TestRev53N1ShapeBackfillPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	td := newN1ShapePGTestDB(t)
	db := td.DB

	// 计划期求值先于加法相：四列缺席时 Satisfied 未满足且不报错
	//（报错会让 --dry-run 都过不了，含 42703 的探测必须短路）。
	satisfied, err := Rev53Satisfied(ctx, db)
	if err != nil {
		t.Fatalf("N-1 形状 Rev53Satisfied 报错（应容忍列缺席返回 false, nil）: %v", err)
	}
	if satisfied {
		t.Fatal("N-1 形状 Rev53Satisfied = true, want false")
	}

	detail, err := Rev53Apply(ctx, db)
	if err != nil {
		t.Fatalf("N-1 形状 Rev53Apply 失败: %v", err)
	}
	if detail.BackfilledRows != 4 || detail.LegacyIntervalBelow5 != 2 || detail.TotalRows != 4 {
		t.Fatalf("N-1 形状 Rev53Apply detail = %+v, want backfilledRows=4 legacyIntervalBelow5=2 totalRows=4", detail)
	}

	// 回填结果：两档 = max(interval_minutes, 5)（60/180/5/5，原间隔不足 5
	// 抬到 5）、次数阈值 = 2、计数 = 0。
	rows := map[string]struct {
		interval, active, idle, threshold, failures int
	}{}
	recordRows, err := db.QueryContext(ctx, `SELECT id, interval_minutes, active_interval_minutes,
		idle_interval_minutes, penalty_failure_threshold, consecutive_failures
		FROM juhe_business.model_quality_schedules ORDER BY id`)
	if err != nil {
		t.Fatalf("读回填结果失败: %v", err)
	}
	defer recordRows.Close()
	for recordRows.Next() {
		var id string
		var interval, active, idle, threshold, failures int
		if err := recordRows.Scan(&id, &interval, &active, &idle, &threshold, &failures); err != nil {
			t.Fatalf("扫描回填结果失败: %v", err)
		}
		rows[id] = struct{ interval, active, idle, threshold, failures int }{interval, active, idle, threshold, failures}
	}
	if err := recordRows.Err(); err != nil {
		t.Fatalf("遍历回填结果失败: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("回填后行数 = %d, want 4", len(rows))
	}
	// 两档期望 = max(原值, 5)：sched_n1_0=60、sched_n1_1=180、
	// sched_n1_2=3→5、sched_n1_3=1→5（原间隔不足 5 的两行抬到 5）。
	wantTiered := map[string]int{"sched_n1_0": 60, "sched_n1_1": 180, "sched_n1_2": 5, "sched_n1_3": 5}
	for id, row := range rows {
		want, ok := wantTiered[id]
		if !ok {
			t.Fatalf("出现非预期计划行 %s", id)
		}
		if row.active != want || row.idle != want {
			t.Fatalf("%s: 两档 (%d, %d) 未按 max(interval_minutes=%d, 5)=%d 回填", id, row.active, row.idle, row.interval, want)
		}
		if row.threshold != 2 || row.failures != 0 {
			t.Fatalf("%s: 次数阈值/计数 = (%d, %d), want (2, 0)", id, row.threshold, row.failures)
		}
	}
	// 旧列 interval_minutes 原值不动（60/180/3/1），抬升只发生在新列。
	wantLegacy := map[string]int{"sched_n1_0": 60, "sched_n1_1": 180, "sched_n1_2": 3, "sched_n1_3": 1}
	for id, want := range wantLegacy {
		if rows[id].interval != want {
			t.Fatalf("%s: interval_minutes = %d, want 原值 %d 不变", id, rows[id].interval, want)
		}
	}

	assertTieredShape(t, ctx, db, "N-1 Apply 后")

	// 重复执行零写入：未回填行已清零，UPDATE 零命中，legacy 计数归零。
	detail2, err := Rev53Apply(ctx, db)
	if err != nil {
		t.Fatalf("Rev53Apply 重跑失败: %v", err)
	}
	if detail2.BackfilledRows != 0 || detail2.LegacyIntervalBelow5 != 0 || detail2.TotalRows != 4 {
		t.Fatalf("重跑 detail = %+v, want backfilledRows=0 legacyIntervalBelow5=0 totalRows=4（零写入）", detail2)
	}
	assertTieredShape(t, ctx, db, "重跑后")
}

// TestRev53FreshShapePG 验证 fresh 形状（加法相已建列、无行）：Satisfied
// 为真、Apply 零写入、形状摘要不变。
func TestRev53FreshShapePG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	td := newFreshPGTestDB(t)
	db := td.DB
	digestBefore, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh 形状摘要失败: %v", err)
	}
	assertTieredShape(t, ctx, db, "fresh")
	detail, err := Rev53Apply(ctx, db)
	if err != nil {
		t.Fatalf("fresh Rev53Apply 失败: %v", err)
	}
	if detail.BackfilledRows != 0 || detail.LegacyIntervalBelow5 != 0 || detail.TotalRows != 0 {
		t.Fatalf("fresh Rev53Apply detail = %+v, want 全零（零写入）", detail)
	}
	digestAfter, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh Apply 后形状摘要失败: %v", err)
	}
	if digestBefore != digestAfter {
		t.Fatalf("fresh 库 Rev53Apply 不应改变形状摘要:\nbefore=%s\nafter=%s", digestBefore, digestAfter)
	}
}

// TestRev53ChecksSameTextBetweenFreshAndMigratedPG 验证五个具名 CHECK 在
// fresh 库与迁移库（N-1 Apply 收敛）中 conname 与 pg_get_constraintdef
// 逐条一致。
func TestRev53ChecksSameTextBetweenFreshAndMigratedPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	fresh := newFreshPGTestDB(t)
	migrated := newN1ShapePGTestDB(t)
	if _, err := Rev53Apply(ctx, migrated.DB); err != nil {
		t.Fatalf("迁移夹具 Rev53Apply 失败: %v", err)
	}
	freshDefs := fetchConstraintDefs(t, ctx, fresh.DB)
	migratedDefs := fetchConstraintDefs(t, ctx, migrated.DB)
	if len(freshDefs) != len(tieredCheckConstraints) || len(migratedDefs) != len(tieredCheckConstraints) {
		t.Fatalf("CHECK 约束数 fresh=%d migrated=%d, want %d", len(freshDefs), len(migratedDefs), len(tieredCheckConstraints))
	}
	for _, constraint := range tieredCheckConstraints {
		freshDef, okFresh := freshDefs[constraint]
		migratedDef, okMigrated := migratedDefs[constraint]
		if !okFresh || !okMigrated {
			t.Fatalf("约束 %s 缺失（fresh=%v migrated=%v）", constraint, okFresh, okMigrated)
		}
		if freshDef != migratedDef {
			t.Fatalf("约束 %s 定义 fresh 与迁移库不同文:\nfresh=%s\nmigrated=%s", constraint, freshDef, migratedDef)
		}
	}
}

// TestRev53ChecksEnforcedPG 验证 CHECK 生效：空闲间隔小于活跃间隔、次数
// 阈值越界（6）、间隔 0、两档间隔低于新下限（4）均被对应具名约束拒绝；
// 两档间隔恰为下限 5 被接受（事务内回滚清理）。
func TestRev53ChecksEnforcedPG(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	td := newFreshPGTestDB(t)
	db := td.DB
	pgSeedScheduleAccount(t, ctx, db, "sys_check53", "acc_check53")
	cases := []struct {
		name       string
		active     int
		idle       int
		threshold  int
		failures   int
		constraint string
	}{
		{"空闲间隔小于活跃间隔", 60, 30, 2, 0, "model_quality_schedules_interval_tiers_check"},
		{"次数阈值越界", 60, 60, 6, 0, "model_quality_schedules_penalty_failure_threshold_check"},
		{"活跃间隔为 0", 0, 0, 2, 0, "model_quality_schedules_active_interval_minutes_check"},
		{"连续计数为负", 60, 60, 2, -1, "model_quality_schedules_consecutive_failures_check"},
		{"活跃间隔为 4", 4, 60, 2, 0, "model_quality_schedules_active_interval_minutes_check"},
		{"空闲间隔为 4", 60, 4, 2, 0, "model_quality_schedules_idle_interval_minutes_check"},
	}
	for _, tc := range cases {
		// interval_minutes 取合法值 60，保证拒绝只归因于四新列的 CHECK。
		_, err := db.ExecContext(ctx, `INSERT INTO juhe_business.model_quality_schedules
			(id, system_account_id, account_id, model, interval_minutes,
			 active_interval_minutes, idle_interval_minutes, penalty_failure_threshold, consecutive_failures,
			 next_run_at, created_at, updated_at)
			VALUES ('sched_check53', 'sys_check53', 'acc_check53', $1, 60, $2, $3, $4, $5, $6, $6, $6)`,
			pgSeedModel, tc.active, tc.idle, tc.threshold, tc.failures, pgSeedNowText)
		if err == nil {
			t.Fatalf("%s: INSERT 应被 %s 拒绝，却成功", tc.name, tc.constraint)
		}
		if !strings.Contains(err.Error(), tc.constraint) {
			t.Fatalf("%s: 错误应归因 %s，got %v", tc.name, tc.constraint, err)
		}
	}
	// 两档间隔恰为下限 5 应被接受（active=5/idle=8 同时满足下限与 tiers）；
	// 用独立事务插入成功后回滚，不留残留行。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.model_quality_schedules
		(id, system_account_id, account_id, model, interval_minutes,
		 active_interval_minutes, idle_interval_minutes, penalty_failure_threshold, consecutive_failures,
		 next_run_at, created_at, updated_at)
		VALUES ('sched_check53_floor', 'sys_check53', 'acc_check53', $1, 60, 5, 8, 2, 0, $2, $2, $2)`,
		pgSeedModel, pgSeedNowText); err != nil {
		t.Fatalf("两档间隔为下限 5 的 INSERT 应被接受，却失败: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("回滚清理失败: %v", err)
	}
}
