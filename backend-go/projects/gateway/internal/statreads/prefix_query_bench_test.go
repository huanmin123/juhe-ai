package statreads

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// BenchmarkAccountUsagePrefixVsDaily 对拍账户用量列表首页的旧日桶聚合与新
// 前缀查询（默认 10k 账户 × 35 天，可用 PREFIX_BENCH_ACCOUNTS 调整规模）。
// 仅通过 `go test -bench` 手动运行，避免常规测试套件承担百万行造数成本；
// 结果用于生产发布前确认查询计划与量级。
//
// 运行：
//
//	JUHE_AI_TEST_EXTERNAL=1 PREFIX_BENCH_ACCOUNTS=1200 go test ./internal/statreads \
//	  -run '^$' -bench BenchmarkAccountUsagePrefixVsDaily -benchtime=3x -v
func BenchmarkAccountUsagePrefixVsDaily(b *testing.B) {
	accountCount := 10000
	if raw := os.Getenv("PREFIX_BENCH_ACCOUNTS"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			b.Fatalf("PREFIX_BENCH_ACCOUNTS 必须是正整数: %q", raw)
		}
		accountCount = parsed
	}
	b.Logf("benchmark accounts = %d", accountCount)
	db := pgtestkit.New(b, func(ctx context.Context, db *sql.DB) error {
		return seedPrefixBenchmarkData(ctx, db, accountCount)
	})
	const (
		systemAccountID = "global"
		scopeType       = "account"
		rangeStart      = "2026-11-02"
		rangeEnd        = "2026-12-01"
		anchorDate      = "2026-11-01"
	)
	dailyQuery := `SELECT scope_id,
		SUM(request_count), SUM(input_tokens), SUM(output_tokens),
		SUM(cache_read_tokens), SUM(total_cost_usd), MAX(last_used_at)
		FROM juhe_stats.usage_stats_daily
		WHERE system_account_id=$1 AND scope_type=$2 AND stat_date BETWEEN $3 AND $4
		GROUP BY scope_id
		ORDER BY SUM(request_count) DESC, SUM(total_cost_usd) DESC,
			(SUM(input_tokens)+SUM(output_tokens)) DESC, MAX(last_used_at) DESC, scope_id ASC
		LIMIT 51`
	prefixQuery := `WITH ranged AS (
		SELECT usage_window.scope_id,
			usage_window.request_count - anchor.request_count AS request_count,
			usage_window.input_tokens - anchor.input_tokens AS input_tokens,
			usage_window.output_tokens - anchor.output_tokens AS output_tokens,
			usage_window.cache_read_tokens - anchor.cache_read_tokens AS cache_read_tokens,
			usage_window.total_cost_usd - anchor.total_cost_usd AS total_cost,
			CASE WHEN usage_window.last_used_at IS NOT NULL
			  AND (anchor.last_used_at IS NULL OR usage_window.last_used_at > anchor.last_used_at)
			  THEN usage_window.last_used_at ELSE NULL END AS last_used_at
		FROM juhe_stats.usage_scope_daily_prefix usage_window
		INNER JOIN juhe_stats.usage_scope_daily_prefix anchor
		  ON anchor.system_account_id = usage_window.system_account_id
		 AND anchor.scope_type = usage_window.scope_type
		 AND anchor.scope_id = usage_window.scope_id
		 AND anchor.stat_date = $1
		WHERE usage_window.system_account_id = $2
		  AND usage_window.scope_type = $3
		  AND usage_window.stat_date = $4
	)
	SELECT * FROM ranged
	WHERE request_count > 0 OR input_tokens > 0 OR output_tokens > 0
	   OR cache_read_tokens > 0 OR total_cost > 0 OR last_used_at IS NOT NULL
	ORDER BY request_count DESC, total_cost DESC, (input_tokens + output_tokens) DESC, last_used_at DESC, scope_id ASC
	LIMIT 51`

	run := func(b *testing.B, query string, args ...any) {
		b.Helper()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			rows, err := db.Query(query, args...)
			if err != nil {
				b.Fatal(err)
			}
			count := 0
			for rows.Next() {
				count++
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				b.Fatal(err)
			}
			rows.Close()
			if count != 51 {
				b.Fatalf("rows = %d, want 51", count)
			}
		}
	}

	logPlan(b, db, "old-daily", dailyQuery, systemAccountID, scopeType, rangeStart, rangeEnd)
	b.Run("old_daily_aggregate", func(b *testing.B) {
		run(b, dailyQuery, systemAccountID, scopeType, rangeStart, rangeEnd)
	})
	logPlan(b, db, "new-prefix", prefixQuery, anchorDate, systemAccountID, scopeType, rangeEnd)
	b.Run("new_daily_prefix", func(b *testing.B) {
		run(b, prefixQuery, anchorDate, systemAccountID, scopeType, rangeEnd)
	})
}

func seedPrefixBenchmarkData(ctx context.Context, db *sql.DB, accountCount int) error {
	ddl := fmt.Sprintf(`
CREATE SCHEMA IF NOT EXISTS juhe_stats;
CREATE TABLE juhe_stats.usage_stats_daily (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  stat_date text NOT NULL,
  request_count bigint NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens bigint NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date)
);
CREATE TABLE juhe_stats.usage_scope_daily_prefix (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  stat_date text NOT NULL,
  request_count bigint NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens bigint NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date)
);
CREATE INDEX idx_usage_scope_daily_prefix_end
  ON juhe_stats.usage_scope_daily_prefix(system_account_id, scope_type, stat_date, scope_id);
INSERT INTO juhe_stats.usage_stats_daily
  (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens,
   cache_read_tokens, total_cost_usd, last_used_at)
SELECT 'global', 'account', 'acct-' || lpad(i::text, 5, '0'),
  to_char(DATE '2026-11-01' + d, 'YYYY-MM-DD'),
  7, 70, 35, 3, 0.07, to_char(DATE '2026-11-01' + d, 'YYYY-MM-DD') || 'T10:00:00Z'
FROM generate_series(1, %d) AS i, generate_series(0, 34) AS d;
INSERT INTO juhe_stats.usage_scope_daily_prefix
  (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens,
   cache_read_tokens, total_cost_usd, last_used_at)
SELECT 'global', 'account', 'acct-' || lpad(i::text, 5, '0'),
  to_char(DATE '2026-11-01' + d, 'YYYY-MM-DD'),
  7 * (d + 1), 70 * (d + 1), 35 * (d + 1), 3 * (d + 1), 0.07 * (d + 1),
  to_char(DATE '2026-11-01' + d, 'YYYY-MM-DD') || 'T10:00:00Z'
FROM generate_series(1, %d) AS i, generate_series(0, 34) AS d;
ANALYZE juhe_stats.usage_stats_daily;
ANALYZE juhe_stats.usage_scope_daily_prefix;`, accountCount, accountCount)
	_, err := db.ExecContext(ctx, ddl)
	return err
}

func logPlan(b *testing.B, db *sql.DB, label, query string, args ...any) {
	b.Helper()
	rows, err := db.Query("EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	b.Logf("EXPLAIN %s:", label)
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			b.Fatal(err)
		}
		b.Logf("%s", line)
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
}
