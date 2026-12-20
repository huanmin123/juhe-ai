package statsverify

import (
	"context"
	"testing"
	"time"
)

func newClientIPWindowTestStore(t *testing.T) *Store {
	t.Helper()
	store, _ := w10cSvOpenKitStore(t)
	ctx := context.Background()
	mustExec(t, ctx, store.db, `INSERT INTO juhe_business.system_settings
		(system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'usageStatsTimezone', $1, $2)`, mustJSONString("UTC"), NowIso(time.Now()))
	// The shared schema gate only needs the window keys. Exercise the real aggregate writes here.
	for _, prefix := range []string{"client_ip_", "client_ip_account_"} {
		mustExec(t, ctx, store.db, `ALTER TABLE juhe_stats.`+prefix+`usage_range_windows
			ADD request_count bigint, ADD success_count bigint, ADD error_count bigint,
			ADD input_tokens bigint, ADD output_tokens bigint,
			ADD cache_read_tokens bigint, ADD cache_read_cost_usd double precision,
			ADD cache_write_tokens bigint, ADD cache_write_1h_tokens bigint,
			ADD cache_write_cost_usd double precision, ADD thinking_tokens bigint,
			ADD input_image_tokens bigint, ADD output_image_tokens bigint, ADD total_cost_usd double precision,
			ADD duration_ms_sum bigint, ADD duration_ms_count bigint, ADD duration_ms_max bigint,
			ADD average_duration_ms double precision, ADD first_token_ms_sum bigint,
			ADD first_token_ms_count bigint, ADD average_first_token_ms double precision,
			ADD active_days bigint, ADD last_used_at text, ADD last_error_at text`)
	}
	return store
}

func TestClientIPRangeWindowRollover(t *testing.T) {
	for _, scenario := range []string{"quiet", "dirty", "legacy-ready"} {
		t.Run(scenario, func(t *testing.T) {
			store := newClientIPWindowTestStore(t)
			ctx := context.Background()
			now := time.Date(2026, 5, 1, 0, 1, 0, 0, time.UTC)
			refresh := func(at time.Time) {
				t.Helper()
				if err := store.RefreshClientIPUsageRangeWindows(ctx, ClientIPRangeWindowRefreshOptions{Now: at}); err != nil {
					t.Fatal(err)
				}
			}
			mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_stats_daily
				(ip_hash, stat_date, request_count, updated_at) VALUES
				('old','2026-03-31',10000,$1), ('old','2026-04-01',1000,$1),
				('old','2026-04-24',100,$1), ('old','2026-04-25',10,$1),
				('old','2026-04-30',1,$1)`, NowIso(now))
			mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_account_stats_daily
				(ip_hash, account_id, stat_date, request_count, updated_at)
				SELECT ip_hash, 'acct', stat_date, request_count, updated_at FROM juhe_stats.client_ip_stats_daily`)
			refresh(now.Add(-time.Hour))

			changeToday := func(count int) {
				t.Helper()
				mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_stats_daily
					(ip_hash, stat_date, request_count, updated_at) VALUES ('new','2026-05-01',$1,$2)
					ON CONFLICT (ip_hash, stat_date) DO UPDATE SET request_count=excluded.request_count`, count, NowIso(now))
				mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_account_stats_daily
					(ip_hash, account_id, stat_date, request_count, updated_at) VALUES ('new','acct','2026-05-01',$1,$2)
					ON CONFLICT (ip_hash, account_id, stat_date) DO UPDATE SET request_count=excluded.request_count`, count, NowIso(now))
				mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.client_ip_range_window_dirty_ips
					(ip_hash, first_dirty_at, updated_at) VALUES ('new',$1,$1)`, NowIso(now))
				mustExec(t, ctx, store.db, `UPDATE juhe_stats.stats_job_state SET last_success_at=NULL
					WHERE scope_type='client_ip_range_window' AND scope_id LIKE '%:2026-05-01'`)
			}
			switch scenario {
			case "dirty":
				changeToday(2)
			case "legacy-ready":
				mustExec(t, ctx, store.db, `INSERT INTO juhe_stats.stats_job_state
					(scope_type, scope_id, job_name, last_success_at, updated_at)
					SELECT 'client_ip_range_window', d || ':2026-05-01', 'client_ip_range_window_refresh', $1, $1
					FROM unnest(ARRAY['2026-05-01','2026-04-25','2026-04-01']) d`, NowIso(now))
			}
			refresh(now)

			check := func(wantNew string) {
				t.Helper()
				for _, prefix := range []string{"client_ip_", "client_ip_account_"} {
					var old, recent string
					var unchanged bool
					err := store.db.QueryRowContext(ctx, `SELECT
						string_agg(start_date || '=' || request_count, ',' ORDER BY start_date) FILTER (WHERE ip_hash='old'),
						COALESCE(string_agg(start_date || '=' || request_count, ',' ORDER BY start_date) FILTER (WHERE ip_hash='new'), ''),
						bool_and(updated_at=$1) FILTER (WHERE ip_hash='old')
						FROM juhe_stats.`+prefix+`usage_range_windows WHERE end_date='2026-05-01'`, NowIso(now)).
						Scan(&old, &recent, &unchanged)
					if err != nil || old != "2026-04-01=1111,2026-04-25=11" || recent != wantNew || !unchanged {
						t.Fatalf("%s old=%q new=%q wantNew=%q unchanged=%v err=%v", prefix, old, recent, wantNew, unchanged, err)
					}
				}
				var ready int
				err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_stats.stats_job_state
					WHERE scope_type='client_ip_range_window' AND scope_id LIKE '%:2026-05-01'
					AND cursor_id='full-v1' AND last_success_at IS NOT NULL`).Scan(&ready)
				if err != nil || ready != 3 {
					t.Fatalf("ready=%d want 3, err=%v", ready, err)
				}
			}
			if scenario == "dirty" {
				check("2026-04-01=2,2026-04-25=2,2026-05-01=2")
			} else {
				check("")
			}
			changeToday(3)
			refresh(now.Add(time.Minute))
			check("2026-04-01=3,2026-04-25=3,2026-05-01=3")
		})
	}
}
