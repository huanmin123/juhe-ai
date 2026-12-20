package statsverify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestClientIPRangeWindowRetryAndLockedDirty(t *testing.T) {
	store := newClientIPWindowTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	now := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	refresh := func() error {
		return store.RefreshClientIPUsageRangeWindows(ctx, ClientIPRangeWindowRefreshOptions{Now: now})
	}
	mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_stats_daily
		(ip_hash, stat_date, request_count, updated_at) VALUES ('a','2026-04-18',1,$1)`, NowIso(now))
	mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_account_range_window_dirty_ips
		(ip_hash, first_dirty_at, updated_at) VALUES ('a',$1,$1)`, NowIso(now))
	check := func(rows, built, ready, dirty int) {
		t.Helper()
		var got [4]int
		err := store.db.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM juhe_stats.client_ip_usage_range_windows),
			COUNT(cursor_id), COUNT(last_success_at),
			(SELECT COUNT(*) FROM juhe_stats.client_ip_account_range_window_dirty_ips)
			FROM juhe_stats.stats_job_state WHERE scope_type='client_ip_range_window'`).
			Scan(&got[0], &got[1], &got[2], &got[3])
		if err != nil || got != [4]int{rows, built, ready, dirty} {
			t.Fatalf("rows/built/ready/dirty = %v, want %d/%d/%d/%d, err=%v", got, rows, built, ready, dirty, err)
		}
	}

	// Fail after replacement and dirty cleanup. The entire refresh must roll back.
	mustExec(t, ctx, store.db, `ALTER TABLE juhe_stats.stats_job_state ADD CONSTRAINT reject_baseline CHECK (cursor_id IS NULL)`)
	if err := refresh(); err == nil || !strings.Contains(err.Error(), "reject_baseline") {
		t.Fatalf("expected baseline write failure, got %v", err)
	}
	check(0, 0, 0, 1)
	mustExec(t, ctx, store.db, `ALTER TABLE juhe_stats.stats_job_state DROP CONSTRAINT reject_baseline`)

	lock, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `SELECT ip_hash FROM juhe_stats.client_ip_account_range_window_dirty_ips FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := refresh(); err != nil {
			t.Fatal(err)
		}
		check(3, 3, 0, 1)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	check(3, 3, 3, 0)
}
