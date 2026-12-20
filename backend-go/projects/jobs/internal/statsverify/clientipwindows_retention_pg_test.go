package statsverify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestClientIPRangeWindowRetryAfterDirtyRetention(t *testing.T) {
	store := newClientIPWindowTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	refresh := func(at time.Time) error {
		return store.RefreshClientIPUsageRangeWindows(ctx, ClientIPRangeWindowRefreshOptions{Now: at})
	}
	if err := refresh(now); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_stats_daily
		(ip_hash, stat_date, request_count, updated_at) VALUES ('a','2026-05-01',7,$1)`, NowIso(now))
	mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_account_stats_daily
		(ip_hash, account_id, stat_date, request_count, updated_at) VALUES ('a','acct','2026-05-01',7,$1)`, NowIso(now))
	tables := []string{"juhe_stats.client_ip_range_window_dirty_ips", "juhe_stats.client_ip_account_range_window_dirty_ips"}
	for _, table := range tables {
		mustExec(t, ctx, store.db, "INSERT INTO "+table+" (ip_hash, first_dirty_at, updated_at) VALUES ('a',$1,$1)",
			NowIso(now.AddDate(0, 0, -30)))
	}
	mustExec(t, ctx, store.db, `UPDATE juhe_stats.stats_job_state SET last_success_at=NULL WHERE scope_type='client_ip_range_window'`)
	// Fail after claiming both dirty rows but before clearing either generation.
	mustExec(t, ctx, store.db, `ALTER TABLE juhe_stats.client_ip_usage_range_windows ADD CONSTRAINT reject_refresh CHECK (ip_hash <> 'a')`)
	if err := refresh(now); err == nil || !strings.Contains(err.Error(), "reject_refresh") {
		t.Fatalf("expected window insert failure, got %v", err)
	}
	mustExec(t, ctx, store.db, `ALTER TABLE juhe_stats.client_ip_usage_range_windows DROP CONSTRAINT reject_refresh`)

	// Simulate retention before the same worker retries. RETURNING verifies rollback.
	retry := now.Add(time.Minute)
	for _, table := range tables {
		var hash string
		err := store.db.QueryRowContext(ctx, "DELETE FROM "+table+" WHERE updated_at < $1 RETURNING ip_hash",
			NowIso(retry.AddDate(0, 0, -30))).Scan(&hash)
		if err != nil || hash != "a" {
			t.Fatalf("%s: expected rolled-back dirty row, got %q, err=%v", table, hash, err)
		}
	}
	for day := 0; day <= 1; day++ {
		at := retry.AddDate(0, 0, day)
		if err := refresh(at); err != nil {
			t.Fatal(err)
		}
		end := DateKeyIn(at, time.UTC)
		var ready int
		err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_stats.stats_job_state
			WHERE scope_type='client_ip_range_window' AND scope_id LIKE $1 AND last_success_at IS NOT NULL`, "%:"+end).Scan(&ready)
		if err != nil || ready != 3 {
			t.Fatalf("%s: ready=%d, want 3, err=%v", end, ready, err)
		}
		for _, table := range []string{"juhe_stats.client_ip_usage_range_windows", "juhe_stats.client_ip_account_usage_range_windows"} {
			var count int
			err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE end_date=$1 AND ip_hash='a' AND request_count=7", end).Scan(&count)
			// Today's usage drops out of the one-day window tomorrow.
			if err != nil || count != 3-day {
				t.Fatalf("%s %s: count=%d, want %d, err=%v", table, end, count, 3-day, err)
			}
		}
	}
}
