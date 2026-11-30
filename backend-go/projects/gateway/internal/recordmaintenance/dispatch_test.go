package recordmaintenance

// record_maintenance_jobs 交接表 schema 定向测试。快照入队通道
// （account_usage_snapshot_upsert，含 EnqueueAccountUsageSnapshotUpsert /
// RecordMaintenanceSnapshotJob）已随 OAuth 用量快照退场删除，本文件只保留
// 仍由生产 ensureSchema 承担的旧表加法式升级语义：
//   - 对既有 6 列旧表的列补齐（快照载荷列 + 重试语义列）；
//   - ensureSchema 幂等双跑（两个 DurableDispatch 实例各自 ensure，模拟
//     gateway/jobs 两侧先到先建、各自升级）。
//
// 夹具走 pgtestkit 隔离 PG 库（SQLite 与内存模式退役后唯一形态）：表名/
// 占位符/升级路径即生产 juhe_dataset 形态。

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// newDispatchPG 创建 pgtestkit 隔离 PG 测试库（预建 juhe_dataset schema，
// 表由生产 ensureSchema 路径幂等创建）并返回 PG 单形态 dispatch。
func newDispatchPG(t *testing.T) (*DurableDispatch, *sql.DB) {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS juhe_dataset`)
		return err
	})
	dispatch, err := NewDurableRecordMaintenanceDispatch(db, nil)
	if err != nil {
		t.Fatalf("new dispatch: %v", err)
	}
	return dispatch, db
}

// createLegacyRecordMaintenanceTable 按契约 v1（6 列）建表，模拟升级前的
// gateway/jobs 旧表。
func createLegacyRecordMaintenanceTable(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE juhe_dataset.record_maintenance_jobs (
  id TEXT PRIMARY KEY,
  type TEXT NOT NULL,
  cutoff_at TEXT NOT NULL,
  batch_size INTEGER NOT NULL,
  max_batches INTEGER NOT NULL,
  created_at TEXT NOT NULL
)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
}

// datasetTableColumns 经 information_schema 列出既有列名（与生产
// existingColumns 同一查询形态）。
func datasetTableColumns(t *testing.T, db *sql.DB, schema, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT column_name FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2`, schema, table)
	if err != nil {
		t.Fatalf("information_schema.columns: %v", err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column row: %v", err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("column rows: %v", err)
	}
	return columns
}

// 旧表升级 + 幂等双跑：v1 表与既有行保留（清理行家族由 jobs drain 消费）；
// 两个 dispatch 实例各自 ensureSchema（第二跑等价 jobs 侧/重启后的再次
// ensure），列集收敛到当前契约。
func TestDurableDispatchUpgradesLegacyTableAndIsIdempotent(t *testing.T) {
	_, db := newDispatchPG(t)
	createLegacyRecordMaintenanceTable(t, db)
	legacyRowID := "recmaint_1757000000000_abcdef01"
	if _, err := db.Exec(`INSERT INTO juhe_dataset.record_maintenance_jobs (id, type, cutoff_at, batch_size, max_batches, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, legacyRowID, RecordMaintenanceJobTypeNonBusinessDataCleanup,
		"2026-09-01T00:00:00.000Z", 1, 1, "2026-09-04T00:00:00.000Z"); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	first, err := NewDurableRecordMaintenanceDispatch(db, nil)
	if err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if err := first.ensureSchema(context.Background()); err != nil {
		t.Fatalf("first ensureSchema: %v", err)
	}
	second, err := NewDurableRecordMaintenanceDispatch(db, nil)
	if err != nil {
		t.Fatalf("second dispatch: %v", err)
	}
	if err := second.ensureSchema(context.Background()); err != nil {
		t.Fatalf("second ensureSchema must stay idempotent: %v", err)
	}

	columns := datasetTableColumns(t, db, recordMaintenancePGSchema, recordMaintenanceTableName)
	for _, column := range append(append([]string{}, recordMaintenanceSnapshotColumns...),
		"attempt_count", "next_attempt_at_ms", "status") {
		if !columns[column] {
			t.Fatalf("column %q not upgraded", column)
		}
	}
	// 既有行不受升级影响，新列按默认值补齐。
	var accountID, kind, source, snapshotJSON, updatedAt, status string
	var attemptCount, nextAttemptAt int64
	if err := db.QueryRow(`SELECT account_id, kind, source, snapshot_json, updated_at, attempt_count, next_attempt_at_ms, status
		FROM juhe_dataset.record_maintenance_jobs WHERE id = $1`, legacyRowID).
		Scan(&accountID, &kind, &source, &snapshotJSON, &updatedAt, &attemptCount, &nextAttemptAt, &status); err != nil {
		t.Fatalf("legacy row after upgrade: %v", err)
	}
	if accountID != "" || kind != "" || source != "" || snapshotJSON != "" || updatedAt != "" {
		t.Fatalf("legacy row snapshot defaults = %q %q %q %q %q", accountID, kind, source, snapshotJSON, updatedAt)
	}
	if attemptCount != 0 || nextAttemptAt != 0 || status != "pending" {
		t.Fatalf("legacy row retry defaults = %d %d %q", attemptCount, nextAttemptAt, status)
	}
}
