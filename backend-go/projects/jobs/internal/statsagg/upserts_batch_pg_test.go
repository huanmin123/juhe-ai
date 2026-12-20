package statsagg

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type usageBatchTx struct {
	*sql.Tx
	affected []int64
}

func (tx *usageBatchTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := tx.Tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	tx.affected = append(tx.affected, n)
	return result, nil
}

func TestUsageUpsertBatchTotalsPG(t *testing.T) {
	env := newPGTestEnv(t)
	agg := env.aggregator()
	ctx := context.Background()
	entries := make(map[statsTotalsKey]*UsageStatsAccumulator)
	for i := 1; i <= 501; i++ {
		key := statsTotalsKey{SystemAccountID: "owner", ScopeType: "account", ScopeID: fmt.Sprintf("acc%03d", i)}
		entries[key] = &UsageStatsAccumulator{RequestCount: 1, SuccessCount: 1, InputTokens: float64(i)}
	}
	for round := 0; round <= 2; round++ {
		tx, err := env.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		// 约束随失败事务一同回滚，重试使用完全相同的输入。
		if round == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE juhe_stats.usage_stats_totals
				ADD CONSTRAINT reject_last_scope CHECK (scope_id <> 'acc501')`); err != nil {
				t.Fatal(err)
			}
		}
		counted := &usageBatchTx{Tx: tx}
		err = agg.upsertUsageStatsTotals(ctx, counted, entries, "2026-10-01T01:00:00.000Z")
		if round == 0 {
			if err == nil || !strings.Contains(err.Error(), "reject_last_scope") || !slices.Equal(counted.affected, []int64{500}) {
				t.Fatalf("expected second chunk constraint violation, affected=%v err=%v", counted.affected, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if got := env.queryFloats(`SELECT count(*) FROM juhe_stats.usage_stats_totals`); got[0] != 0 {
				t.Fatalf("rows after rollback = %v", got)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(counted.affected, []int64{500, 1}) {
			t.Fatalf("round %d affected = %v", round, counted.affected)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		got := env.queryRowFloats(`SELECT count(*), count(*) FILTER (
			WHERE request_count = $1 AND success_count = $1 AND input_tokens = right(scope_id, 3)::bigint * $1)
			FROM juhe_stats.usage_stats_totals`, round)
		if !slices.Equal(got, []float64{501, 501}) {
			t.Fatalf("round %d total and correct rows = %v", round, got)
		}
	}
}

func TestUsageUpsertBatchQualityPG(t *testing.T) {
	env := newPGTestEnv(t)
	agg := env.aggregator()
	ctx := context.Background()
	tx, err := env.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const first = "2026-10-01T01:00:00.000Z"
	const next = "2026-10-01T01:01:00.000Z"
	entries := make(map[string]*aggregatedAccountQualityEntry)
	for _, minute := range []string{first, next} {
		entries[minute] = &aggregatedAccountQualityEntry{
			AccountID: "acc", SystemAccountID: "owner", ProviderCode: "gpt", StatMinute: minute,
			RequestCount: 1, SuccessCount: 1, LastSampleAt: minute, LastSuccessAt: minute,
		}
	}
	for i, updated := range []string{next, "2026-10-01T01:02:00.000Z"} {
		counted := &usageBatchTx{Tx: tx}
		if err := agg.upsertAccountQualityEntries(ctx, counted, entries, updated); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(counted.affected, []int64{2, 1}) {
			t.Fatalf("minute and dirty rows affected = %v", counted.affected)
		}
		var minutes, dirty int
		err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM juhe_stats.account_quality_minute_stats
			 WHERE account_id = 'acc' AND stat_minute IN ($1, $2) AND request_count = $3),
			(SELECT count(*) FROM juhe_stats.account_quality_dirty_accounts
			 WHERE account_id = 'acc' AND first_dirty_at = $2 AND updated_at = $4)`,
			first, next, i+1, updated).Scan(&minutes, &dirty)
		if err != nil {
			t.Fatal(err)
		}
		if minutes != 2 || dirty != 1 {
			t.Fatalf("round %d matching minutes=%d dirty=%d", i+1, minutes, dirty)
		}
	}
}
