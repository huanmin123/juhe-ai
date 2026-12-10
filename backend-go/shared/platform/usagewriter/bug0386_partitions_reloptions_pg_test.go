package usagewriter

// T336/BUG-0386 PG 门测试：写入路径新建分区在真实 PostgreSQL 上必须携带
// aggressive autovacuum reloptions（设计基线
// docs/functions/PostgreSQL与Redis高性能模式设计.md §PostgreSQL 调优基线）。
// 门禁与隔离库沿 pgtestkit 现行形态（JUHE_AI_TEST_EXTERNAL=1 授权；
// usagewriter_pgkit_test.go 的母表装配，PG 不可达显式失败而非 skip）。
import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// bug0386QueryReloptionsText 查询指定分区/表的 reloptions 数组文本（形如
// {autovacuum_enabled=true,autovacuum_vacuum_scale_factor=0.05,...}；无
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

// TestBug0386CreatedPartitionCarriesAutovacuumReloptionsOnRealPG 在隔离
// PostgreSQL 测试库上验证：ensure 链新建的每日分区带 aggressive autovacuum
// reloptions；重复 ensure（IF NOT EXISTS + 进程内备忘）幂等且 reloptions 不变。
func TestBug0386CreatedPartitionCarriesAutovacuumReloptionsOnRealPG(t *testing.T) {
	db := openKitPostgresDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 前置自证：pgkit 母表装配 DDL 不带 reloptions，新建分区之外不产生假阳。
	parentReloptions := bug0386QueryReloptionsText(t, db, "juhe_usage", "usage_records")
	if strings.Contains(parentReloptions, "autovacuum_vacuum_scale_factor") {
		t.Fatalf("前置自证失效：pgkit 母表不应自带 scale_factor reloptions（实际 %s）", parentReloptions)
	}

	ensured := &ensuredPartitionDateKeys{}
	today := time.Now().UTC().Format("2006-01-02")
	createdAts := []string{today + "T00:00:00.000Z", today + "T12:00:00.000Z"}
	if err := ensurePostgresUsageRecordPartitions(ctx, db, ensured, createdAts); err != nil {
		t.Fatalf("first ensure: %v", err)
	}

	dateKey := today[0:4] + today[5:7] + today[8:10]
	partitionName := usageRecordPartitionPrefix + dateKey
	first := bug0386QueryReloptionsText(t, db, "juhe_usage", partitionName)
	bug0386AssertReloptions(t, first, "新建分区 juhe_usage."+partitionName)

	// 重复 ensure 幂等：分区存在性/备忘命中，reloptions 必须保持不变。
	if err := ensurePostgresUsageRecordPartitions(ctx, db, ensured, createdAts); err != nil {
		t.Fatalf("repeat ensure must be idempotent: %v", err)
	}
	second := bug0386QueryReloptionsText(t, db, "juhe_usage", partitionName)
	if second != first {
		t.Fatalf("重复 ensure 后 reloptions 变化: %q -> %q", first, second)
	}
}
