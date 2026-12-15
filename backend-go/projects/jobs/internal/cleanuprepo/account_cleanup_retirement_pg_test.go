package cleanuprepo

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 只建旧目标表，确保退役不依赖任何历史表。隔离库由 pgtestkit 管理。
func TestPGAccountCleanupRetirementWithoutHistoryTables(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db := openKitPostgres(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA juhe_dataset;
 CREATE TABLE juhe_dataset.account_record_cleanup_targets (account_id text PRIMARY KEY, system_account_id text NOT NULL, created_at text NOT NULL, last_attempt_at text);
 INSERT INTO juhe_dataset.account_record_cleanup_targets VALUES ('acc-1','sys-1','1',NULL), ('acc-2','sys-2','2',NULL)`)
		return err
	})
	store := &RecordCleanupStore{Dataset: db}
	target := retentionTarget()
	for i := 0; i < 2; i++ {
		if _, err := store.CleanupAccountRelatedPostgres(context.Background(), target); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := store.CleanupPendingAccountTargetsPostgres(context.Background(), 10)
	if err != nil || summary.Attempted != 1 || summary.Completed != 1 || summary.DeletedRows != 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	var count int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM juhe_dataset.account_record_cleanup_targets`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestPGAccountCleanupRetirementPreservesHistory(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db := openKitPostgres(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA juhe_dataset; CREATE SCHEMA juhe_usage; CREATE SCHEMA juhe_stats;
 CREATE TABLE juhe_dataset.account_record_cleanup_targets (account_id text PRIMARY KEY, system_account_id text NOT NULL, created_at text NOT NULL, last_attempt_at text);
 CREATE TABLE juhe_usage.usage_records (account_id text, value text);
 CREATE TABLE juhe_dataset.audit_logs (account_id text, value text);
 CREATE TABLE juhe_stats.usage_stats_totals (scope_id text, value text);
 INSERT INTO juhe_dataset.account_record_cleanup_targets VALUES ('acc-1','sys-1','1',NULL);
 INSERT INTO juhe_usage.usage_records VALUES ('acc-1','usage');
 INSERT INTO juhe_dataset.audit_logs VALUES ('acc-1','audit');
 INSERT INTO juhe_stats.usage_stats_totals VALUES ('acc-1','stats')`)
		return err
	})
	store := &RecordCleanupStore{Dataset: db}
	summary, err := store.CleanupPendingAccountTargetsPostgres(context.Background(), 10)
	if err != nil || summary.Completed != 1 || summary.DeletedRows != 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	for _, query := range []string{`SELECT value FROM juhe_usage.usage_records WHERE account_id='acc-1'`, `SELECT value FROM juhe_dataset.audit_logs WHERE account_id='acc-1'`, `SELECT value FROM juhe_stats.usage_stats_totals WHERE scope_id='acc-1'`} {
		var value string
		if err := db.QueryRowContext(context.Background(), query).Scan(&value); err != nil || value == "" {
			t.Fatalf("history %s: value=%q err=%v", query, value, err)
		}
	}
}
