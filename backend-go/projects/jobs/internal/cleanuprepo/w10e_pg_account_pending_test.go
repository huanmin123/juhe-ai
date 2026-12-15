package cleanuprepo

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
)

func TestAccountCleanupRetiresOnlyTarget(t *testing.T) {
	rec := newPGRecorder()
	store := &RecordCleanupStore{Dataset: openRecorderPG(rec)}
	for i := 0; i < 2; i++ {
		result, err := store.CleanupAccountRelatedPostgres(context.Background(), retentionTarget())
		if err != nil || result.DeletedRows != 0 || result.HasMore || result.BlockedReason != "" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
	for _, q := range rec.all() {
		if !strings.Contains(q.query, "DELETE FROM juhe_dataset.account_record_cleanup_targets") {
			t.Fatalf("unexpected statement: %s", q.query)
		}
	}
	if len(rec.all()) != 2 {
		t.Fatalf("statements = %d", len(rec.all()))
	}
}

func TestPendingAccountCleanupRetiresTargets(t *testing.T) {
	rec := newPGRecorder()
	rec.script("FROM juhe_dataset.account_record_cleanup_targets", []string{"account_id", "system_account_id"}, [][]driver.Value{{"acc-1", "sys-1"}, {"acc-2", "sys-2"}})
	store := &RecordCleanupStore{Dataset: openRecorderPG(rec)}
	summary, err := store.CleanupPendingAccountTargetsPostgres(context.Background(), 2)
	if err != nil || summary.Attempted != 2 || summary.Completed != 2 || summary.Failed != 0 || summary.DeletedRows != 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	for _, q := range rec.all() {
		if !strings.Contains(q.query, "juhe_dataset.account_record_cleanup_targets") {
			t.Fatalf("unexpected statement: %s", q.query)
		}
	}
}

func TestPendingAccountCleanupErrors(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		rec := newPGRecorder()
		store := &RecordCleanupStore{Dataset: openKitFailingRecorderPG(rec, "FROM juhe_dataset.account_record_cleanup_targets")}
		if _, err := store.CleanupPendingAccountTargetsPostgres(context.Background(), 2); err == nil {
			t.Fatal("list error lost")
		}
	})
	t.Run("delete", func(t *testing.T) {
		rec := newPGRecorder()
		rec.script("FROM juhe_dataset.account_record_cleanup_targets", []string{"account_id", "system_account_id"}, [][]driver.Value{{"acc-1", "sys-1"}})
		store := &RecordCleanupStore{Dataset: openKitFailingRecorderPG(rec, "DELETE FROM juhe_dataset.account_record_cleanup_targets")}
		summary, err := store.CleanupPendingAccountTargetsPostgres(context.Background(), 2)
		if err == nil || summary.Attempted != 1 || summary.Failed != 1 || summary.Completed != 0 {
			t.Fatalf("summary=%+v err=%v", summary, err)
		}
	})
}
