package recordmaintenance

import (
	"database/sql"
	"testing"
)

func seedRow(t *testing.T, db *sql.DB, id, jobType, cutoffAt string, batchSize, maxBatches int, createdAt string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO record_maintenance_jobs (id, type, cutoff_at, batch_size, max_batches, created_at)
VALUES (?, ?, ?, ?, ?, ?)`, id, jobType, cutoffAt, batchSize, maxBatches, createdAt); err != nil {
		t.Fatalf("seed row: %v", err)
	}
}

func createLegacyRecordMaintenanceTable(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE record_maintenance_jobs (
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

// seedGatewaySnapshotRow 已随 OAuth 用量快照通道退场删除
//（PLAN-20261130T030430596Z）。
