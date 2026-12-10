package schema

// T336/BUG-0386 PG 门测试：usage_records 存量分区的 aggressive autovacuum
// reloptions 回填（设计基线
// docs/functions/PostgreSQL与Redis高性能模式设计.md §PostgreSQL 调优基线；
// 父表为 relkind='p' 无存储参数可设，不属回填范围）。
// 隔离测试库 + EnsurePostgres prepare 沿 t207/w-plan 系列现行形态
//（JUHE_AI_TEST_EXTERNAL=1 授权，pgtestkit 提供独立库；PG 不可达显式失败）。
// 覆盖五个契约面：fresh ensure 空分区集 no-op（父表无 reloptions）、
// 存量分区回填生效、重复执行幂等、EnsurePostgresFiltered 非破坏相挂点生效、
// EnsurePostgres 全入口对存量含数据分区库的回填与重跑幂等
//（TestBug0386EnsurePostgresBackfillsExistingDataPartitionOnPostgres）。
import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// bug0386QueryReloptionsText 查询指定对象的 reloptions 数组文本（无
// reloptions 时空串）。
func bug0386QueryReloptionsText(t *testing.T, db *sql.DB, schemaName, relation string) string {
	t.Helper()
	var reloptionsText sql.NullString
	err := db.QueryRowContext(context.Background(), `
		SELECT c.reloptions::text
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2`, schemaName, relation).Scan(&reloptionsText)
	if err != nil {
		t.Fatalf("查询 %s.%s reloptions 失败: %v", schemaName, relation, err)
	}
	return reloptionsText.String
}

// bug0386AssertReloptions 断言 reloptions 文本包含设计基线三参数。
func bug0386AssertReloptions(t *testing.T, reloptionsText string, where string) {
	t.Helper()
	for _, wantOption := range []string{
		"autovacuum_vacuum_scale_factor=0.05",
		"autovacuum_vacuum_threshold=5000",
		"autovacuum_analyze_scale_factor=0.02",
	} {
		if !strings.Contains(reloptionsText, wantOption) {
			t.Fatalf("%s reloptions 缺少 %s（实际 %s）", where, wantOption, reloptionsText)
		}
	}
}

// bug0386CountUsagePartitions 枚举 usage_records 当前分区数。
func bug0386CountUsagePartitions(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	err := db.QueryRowContext(context.Background(), `
		SELECT count(*)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_inherits i ON i.inhrelid = c.oid
		WHERE i.inhparent = 'juhe_usage.usage_records'::regclass`).Scan(&count)
	if err != nil {
		t.Fatalf("枚举 usage_records 分区失败: %v", err)
	}
	return count
}

// TestBug0386UsageRecordsAutovacuumReloptionsBackfillOnPostgres 验证：
//  1. fresh 库 EnsurePostgres 后空分区集是 no-op（父表无存储参数可设）；
//  2. 无 reloptions 的存量分区（模拟升级前的旧分区）经回填后 reloptions 生效；
//  3. EnsurePostgresFiltered 非破坏相挂点同样完成回填（非 online 且未短路
//     的 expand 路径）；
//  4. 重复执行幂等（reloptions 与分区集合不变）。
func TestBug0386UsageRecordsAutovacuumReloptionsBackfillOnPostgres(t *testing.T) {
	ctx := context.Background()
	db := pgtestkit.NewTestDatabase(t, func(ctx context.Context, target *sql.DB) error {
		_, err := EnsurePostgres(ctx, target)
		return err
	}).DB

	// 1. fresh ensure 后空分区集是 no-op；父表（relkind='p'）无存储参数可设
	//    （PG 42809 平台事实，见 pg_schema_usage_reloptions.go）——父表必须
	//    保持无 reloptions 且 ensure 不报错。
	if partitions := bug0386CountUsagePartitions(t, db); partitions != 0 {
		t.Fatalf("fresh 库分区数 = %d, want 0（空分区集前置）", partitions)
	}
	parentReloptions := bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records")
	if strings.Contains(parentReloptions, "autovacuum_vacuum_scale_factor") {
		t.Fatalf("父表不应携带 autovacuum reloptions（PG 分区父表不支持存储参数，实际 %s）", parentReloptions)
	}

	// 2. 建一个无 WITH 的分区（模拟升级前存量分区），回填后生效。
	legacyPartition := `CREATE TABLE juhe_usage.usage_records_20260101 PARTITION OF juhe_usage.usage_records FOR VALUES FROM ('2026-01-01') TO ('2026-01-02')`
	if _, err := db.ExecContext(ctx, legacyPartition); err != nil {
		t.Fatalf("建存量分区失败: %v", err)
	}
	before := bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260101")
	if strings.Contains(before, "autovacuum_vacuum_scale_factor") {
		t.Fatalf("前置自证失效：存量分区不应自带 scale_factor reloptions（实际 %s）", before)
	}
	if err := ensureUsageRecordsAutovacuumReloptions(ctx, db); err != nil {
		t.Fatalf("存量分区回填失败: %v", err)
	}
	afterBackfill := bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260101")
	bug0386AssertReloptions(t, afterBackfill, "回填后的存量分区 juhe_usage.usage_records_20260101")

	// 3. EnsurePostgresFiltered 非破坏相挂点（非 online 且未短路的 expand
	//    路径；online expand 与已最新短路不进回填，见
	//    pg_schema_usage_reloptions.go）：新建的第二个分区在分相执行后同样
	//    生效。
	secondPartition := `CREATE TABLE juhe_usage.usage_records_20260102 PARTITION OF juhe_usage.usage_records FOR VALUES FROM ('2026-01-02') TO ('2026-01-03')`
	if _, err := db.ExecContext(ctx, secondPartition); err != nil {
		t.Fatalf("建第二个存量分区失败: %v", err)
	}
	result, err := EnsurePostgresFiltered(ctx, db, EnsureAdditive)
	if err != nil {
		t.Fatalf("EnsurePostgresFiltered(EnsureAdditive) 失败: %v", err)
	}
	if result.StatementCount == 0 {
		t.Fatal("EnsurePostgresFiltered(EnsureAdditive) 未执行任何语句")
	}
	bug0386AssertReloptions(t, bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260102"), "加法相后新建的存量分区 juhe_usage.usage_records_20260102")

	// 4. 幂等：重复回填后两分区 reloptions 逐字节一致，父表保持无
	//    reloptions，分区集合不变。
	snapshots := map[string]string{
		"usage_records_20260101": bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260101"),
		"usage_records_20260102": bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260102"),
	}
	if partitions := bug0386CountUsagePartitions(t, db); partitions != 2 {
		t.Fatalf("回填后分区数 = %d, want 2", partitions)
	}
	if err := ensureUsageRecordsAutovacuumReloptions(ctx, db); err != nil {
		t.Fatalf("重复回填失败: %v", err)
	}
	for name, beforeSnapshot := range snapshots {
		afterSnapshot := bug0386QueryReloptionsText(t, db, "juhe_usage", name)
		if afterSnapshot != beforeSnapshot {
			t.Fatalf("重复回填改变 %s reloptions: %q -> %q", name, beforeSnapshot, afterSnapshot)
		}
		bug0386AssertReloptions(t, afterSnapshot, "幂等重放后的 "+name)
	}
	parentReloptionsAfter := bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records")
	if strings.Contains(parentReloptionsAfter, "autovacuum_vacuum_scale_factor") {
		t.Fatalf("重复回填后父表不应携带 autovacuum reloptions（实际 %s）", parentReloptionsAfter)
	}
	if partitions := bug0386CountUsagePartitions(t, db); partitions != 2 {
		t.Fatalf("重复回填后分区数 = %d, want 2（不得新增/删除分区）", partitions)
	}
}

// TestBug0386EnsurePostgresBackfillsExistingDataPartitionOnPostgres 入口级
// 断言：存量库形态（生产形状父表 + 含数据分区，分区不带 WITH 模拟升级前的
// 旧分区）下，整条 EnsurePostgres 入口（与 ensure-schema CLI 同路径）即完成
// 存量分区回填；重跑一次 EnsurePostgres 仍生效（入口级重跑幂等），回填不动
// 存量数据行。父表用语句清单原文（Source=usage-records）按 EnsurePostgres
// 同形态（SET search_path 前缀）建立，保证后续全部清单语句在真实生产形状上
// 幂等重放。
func TestBug0386EnsurePostgresBackfillsExistingDataPartitionOnPostgres(t *testing.T) {
	ctx := context.Background()
	createTableSQL := ""
	for _, statement := range postgresSchemaStatements {
		if statement.Source == "usage-records" {
			createTableSQL = statement.SQL
			break
		}
	}
	if createTableSQL == "" {
		t.Fatal("schema 语句清单缺少 usage-records 建表语句")
	}
	db := pgtestkit.NewTestDatabase(t,
		func(ctx context.Context, target *sql.DB) error {
			// 存量形态：生产形状父表 + 含数据分区（无 WITH）。schema 先建
			//（与 EnsurePostgres 的 CREATE SCHEMA 步骤同口径），否则父表会
			// 落到 search_path 回退的 public。
			if _, err := target.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS "juhe_usage"`); err != nil {
				return fmt.Errorf("建 juhe_usage schema: %w", err)
			}
			createParent := `SET search_path TO "juhe_usage", public;` + "\n" + createTableSQL
			if _, err := target.ExecContext(ctx, createParent); err != nil {
				return fmt.Errorf("建存量父表: %w", err)
			}
			if _, err := target.ExecContext(ctx, `CREATE TABLE juhe_usage.usage_records_20260101 PARTITION OF juhe_usage.usage_records FOR VALUES FROM ('2026-01-01') TO ('2026-01-02')`); err != nil {
				return fmt.Errorf("建存量分区: %w", err)
			}
			if _, err := target.ExecContext(ctx, `INSERT INTO juhe_usage.usage_records (id, system_account_id, trace_id, traffic_source, created_at)
				VALUES ('bug0386-row-1', 'sa_bug0386', 'trace_bug0386', 'gateway', '2026-01-01T00:00:00.000Z')`); err != nil {
				return fmt.Errorf("插存量数据行: %w", err)
			}
			return nil
		},
		func(ctx context.Context, target *sql.DB) error {
			_, err := EnsurePostgres(ctx, target)
			return err
		},
	).DB

	bug0386AssertReloptions(t, bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260101"), "EnsurePostgres 后的存量分区")

	// 入口级重跑幂等：reloptions 保持、存量数据行不受回填影响。
	if _, err := EnsurePostgres(ctx, db); err != nil {
		t.Fatalf("重跑 EnsurePostgres: %v", err)
	}
	bug0386AssertReloptions(t, bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records_20260101"), "重跑 EnsurePostgres 后的存量分区")
	var rowCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_usage.usage_records WHERE id = 'bug0386-row-1'`).Scan(&rowCount); err != nil {
		t.Fatalf("查询存量数据行失败: %v", err)
	}
	if rowCount != 1 {
		t.Fatalf("存量数据行数 = %d, want 1（回填不得动数据）", rowCount)
	}
}
