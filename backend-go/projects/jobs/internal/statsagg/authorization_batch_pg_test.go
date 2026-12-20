package statsagg

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type authorizationBatchTx struct {
	*sql.Tx
	chunks map[string][]int64
}

func (tx *authorizationBatchTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := tx.Tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	table, _, _ := strings.Cut(strings.TrimPrefix(query, "INSERT INTO "), " ")
	tx.chunks[table] = append(tx.chunks[table], n)
	return result, nil
}

func TestAuthorizationBatchPGDailyUpserts(t *testing.T) {
	db := openKitStatsOnlyPostgresDB(t)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	agg := &Aggregator{DB: db}
	const early = "2026-10-01T01:00:00.000Z"
	const late = "2026-10-01T02:00:00.000Z"
	for round := 1; round <= 2; round++ {
		team := make(map[authorizationSummaryEntryKey]*UsageStatsAccumulator)
		user := make(map[authorizationSummaryEntryKey]*UsageStatsAccumulator)
		for i := 0; i < 101; i++ {
			key := authorizationSummaryEntryKey{"owner", "2026-10-01", authorizationSummaryKey{
				teamFilterID: "team", resourceFilterType: "account", resourceFilterID: fmt.Sprintf("acc%03d", i),
			}}
			stats := &UsageStatsAccumulator{
				RequestCount: float64(i + 1), TotalCostUsd: 0.25, DurationMsMax: 80,
				FirstTokenMsMax: 10, LastUsedAt: late,
			}
			if round == 2 {
				stats.DurationMsMax, stats.FirstTokenMsMax = 70, 20
				stats.LastUsedAt = early
				if i%2 == 0 {
					stats.LastUsedAt, stats.LastErrorAt = "", late
				}
			}
			team[key] = stats
			key.summary.granteeFilterSystemAccountID = "grantee"
			user[key] = stats
		}
		counter := &authorizationBatchTx{tx, make(map[string][]int64)}
		if err := agg.flushAuthorizationUsageSummaryEntries(ctx, counter, team, user, late); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"team", "user"} {
			table := "juhe_stats.authorization_" + kind + "_usage_summary_daily"
			if !slices.Equal(counter.chunks[table], []int64{100, 1}) {
				t.Fatalf("round %d %s: chunks=%v, want [100 1]", round, table, counter.chunks)
			}
			query := `SELECT resource_filter_id, row_count, request_count, total_cost_usd,
				duration_ms_max, first_token_ms_max, last_used_at, last_error_at FROM ` + table + `
				WHERE system_account_id='owner' AND stat_date='2026-10-01'
				AND team_filter_id='team' AND resource_filter_type='account'`
			if kind == "user" {
				query += " AND grantee_filter_system_account_id='grantee'"
			}
			rows, err := tx.QueryContext(ctx, query+" ORDER BY resource_filter_id")
			if err != nil {
				t.Fatal(err)
			}
			checkAuthorizationBatchRows(t, rows, table, round, late)
		}
	}
}

func checkAuthorizationBatchRows(t *testing.T, rows *sql.Rows, table string, round int, late string) {
	t.Helper()
	defer rows.Close()
	i := 0
	for rows.Next() {
		var id, used string
		var count, requests, duration, token int
		var cost float64
		var lastError sql.NullString
		if err := rows.Scan(&id, &count, &requests, &cost, &duration, &token, &used, &lastError); err != nil {
			t.Fatal(err)
		}
		wantError := sql.NullString{}
		if round == 2 && i%2 == 0 {
			wantError = sql.NullString{String: late, Valid: true}
		}
		if id != fmt.Sprintf("acc%03d", i) || count != 1 || requests != round*(i+1) ||
			cost != float64(round)*0.25 || duration != 80 || token != 10*round || used != late || lastError != wantError {
			t.Fatalf("round %d %s row %d: id=%s count=%d requests=%d cost=%g max=(%d,%d) used=%s error=%v",
				round, table, i, id, count, requests, cost, duration, token, used, lastError)
		}
		i++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if i != 101 {
		t.Fatalf("round %d %s: got %d rows, want 101", round, table, i)
	}
}
