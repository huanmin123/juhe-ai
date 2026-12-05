package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const prefixBackfillTestDDL = `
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
  cache_read_cost_usd double precision NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cache_write_1h_tokens bigint NOT NULL DEFAULT 0,
  cache_write_cost_usd double precision NOT NULL DEFAULT 0,
  thinking_tokens bigint NOT NULL DEFAULT 0,
  input_image_tokens bigint NOT NULL DEFAULT 0,
  output_image_tokens bigint NOT NULL DEFAULT 0,
  input_audio_tokens bigint NOT NULL DEFAULT 0,
  output_audio_tokens bigint NOT NULL DEFAULT 0,
  tts_input_chars bigint NOT NULL DEFAULT 0,
  audio_input_seconds double precision NOT NULL DEFAULT 0,
  output_video_seconds double precision NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  updated_at text NOT NULL,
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
  cache_read_cost_usd double precision NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cache_write_1h_tokens bigint NOT NULL DEFAULT 0,
  cache_write_cost_usd double precision NOT NULL DEFAULT 0,
  thinking_tokens bigint NOT NULL DEFAULT 0,
  input_image_tokens bigint NOT NULL DEFAULT 0,
  output_image_tokens bigint NOT NULL DEFAULT 0,
  input_audio_tokens bigint NOT NULL DEFAULT 0,
  output_audio_tokens bigint NOT NULL DEFAULT 0,
  tts_input_chars bigint NOT NULL DEFAULT 0,
  audio_input_seconds double precision NOT NULL DEFAULT 0,
  output_video_seconds double precision NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  updated_at text NOT NULL,
  PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date)
);
CREATE TABLE juhe_stats.usage_scope_daily_prefix_dirty (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  min_changed_date text NOT NULL,
  generation bigint NOT NULL DEFAULT 1,
  first_dirty_at text NOT NULL,
  updated_at text NOT NULL,
  PRIMARY KEY (system_account_id, scope_type, scope_id)
);`

// TestBackfillUsageScopePrefixUsageGates 钉死门禁：缺 dsn、空 dsn、未确认
// 停写时 exit 2，且不进入开库分支（不可达 DSN 也不会产生连接错误）。
func TestBackfillUsageScopePrefixUsageGates(t *testing.T) {
	cases := []struct {
		name string
		argv []string
	}{
		{"missing dsn", nil},
		{"blank dsn", []string{"--dsn", "   ", "--stop-write-confirmed"}},
		{"missing stop write", []string{"--dsn", "postgres://user@127.0.0.1:1/none"}},
		{"non postgres dsn", []string{"--dsn", "mysql://user@127.0.0.1:1/none", "--stop-write-confirmed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var code int
			stdout, stderr := bdCaptureOutput(t, func() {
				code = runBackfillUsageScopePrefixCommand(tc.argv)
			})
			if code != 2 {
				t.Fatalf("exit = %d, want 2（stdout=%q stderr=%q）", code, stdout, stderr)
			}
			if stdout != "" {
				t.Fatalf("门禁拒绝不得写 stdout: %q", stdout)
			}
			if strings.TrimSpace(stderr) == "" {
				t.Fatal("门禁拒绝必须在 stderr 说明原因")
			}
		})
	}
}

// TestBackfillUsageScopePrefixDispatch 证明 main 子命令分发接住 argv[0]。
func TestBackfillUsageScopePrefixDispatch(t *testing.T) {
	var code int
	stdout, stderr := bdCaptureOutput(t, func() {
		code = runMaintenance([]string{"backfill-usage-scope-prefix"})
	})
	if code != 2 {
		t.Fatalf("缺 --dsn 应 exit 2, got %d", code)
	}
	if stdout != "" {
		t.Fatalf("分发路径不应写 stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "--dsn") {
		t.Fatalf("stderr 应说明缺 --dsn: %q", stderr)
	}
}

// TestBackfillUsageScopePrefixPostgres 覆盖真实 PG 全链路：每日日桶 → 全量
// 35 行前缀 → JSON 完整性报告；重跑幂等，且保留含未来日桶的脏行。
func TestBackfillUsageScopePrefixPostgres(t *testing.T) {
	tdb := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, prefixBackfillTestDDL)
		return err
	})
	db := tdb.DB
	now := time.Now().UTC()
	seedDay := now.AddDate(0, 0, -3).Format("2006-01-02")
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_stats_daily
		(system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd, last_used_at, updated_at)
		VALUES ('sys', 'caller_account', 'acct', $1, 4, 40, 20, 0.5, $1 || 'T10:00:00Z', $1 || 'T00:00:00Z')`, seedDay); err != nil {
		t.Fatal(err)
	}
	// 回填前残留的脏行：acct 同时有未来日桶，必须保留（最小日期虽在今日
	// 之前，未来增量尚未进前缀）；ghost 没有未来日桶，属于可清空的旧脏行。
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct',$1,9,$1||'T00:00:00Z',$1||'T00:00:00Z')`, seedDay); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','ghost',$1,1,$1||'T00:00:00Z',$1||'T00:00:00Z')`, seedDay); err != nil {
		t.Fatal(err)
	}
	futureDay := now.AddDate(0, 0, 2).Format("2006-01-02")
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_stats_daily
		(system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd, last_used_at, updated_at)
		VALUES ('sys', 'caller_account', 'acct', $1, 3, 30, 10, 0.25, $1 || 'T10:00:00Z', $1 || 'T00:00:00Z')`, futureDay); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T) map[string]any {
		t.Helper()
		var code int
		stdout, stderr := bdCaptureOutput(t, func() {
			code = runBackfillUsageScopePrefixCommand([]string{
				"--dsn", tdb.DSN, "--stop-write-confirmed", "--timezone", "UTC",
			})
		})
		if code != 0 {
			t.Fatalf("backfill exit = %d（stderr=%q）", code, stderr)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &payload); err != nil {
			t.Fatalf("stdout 必须是单行 JSON: %v（%q）", err, stdout)
		}
		return payload
	}

	payload := run(t)
	if payload["scopes"] != float64(1) || payload["rows"] != float64(35) ||
		payload["activeScopes"] != float64(1) || payload["prefixScopes"] != float64(1) ||
		payload["incompleteScopes"] != float64(0) || payload["driftScopes"] != float64(0) {
		t.Fatalf("回填报告 = %+v", payload)
	}
	payloadToday, _ := payload["today"].(string)
	if _, err := time.Parse("2006-01-02", payloadToday); err != nil {
		t.Fatalf("today = %v 不是合法日期", payload["today"])
	}
	var prefixRows int
	var prefixStart, prefixEnd string
	if err := db.QueryRow(`SELECT COUNT(*), MIN(stat_date), MAX(stat_date) FROM juhe_stats.usage_scope_daily_prefix
		WHERE system_account_id='sys' AND scope_type='caller_account' AND scope_id='acct'`).Scan(&prefixRows, &prefixStart, &prefixEnd); err != nil {
		t.Fatal(err)
	}
	if prefixRows != 35 || prefixStart >= seedDay || prefixEnd != payloadToday {
		t.Fatalf("prefix rows=%d start=%s end=%s today=%s", prefixRows, prefixStart, prefixEnd, payloadToday)
	}
	var dirtyScope, dirtyMin string
	if err := db.QueryRow(`SELECT scope_id, min_changed_date FROM juhe_stats.usage_scope_daily_prefix_dirty`).Scan(&dirtyScope, &dirtyMin); err != nil {
		t.Fatal(err)
	}
	if dirtyScope != "acct" || dirtyMin != seedDay {
		t.Fatalf("回填必须保留含未来日桶的脏行, got scope=%s min=%s", dirtyScope, dirtyMin)
	}
	var ghostRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix_dirty WHERE scope_id='ghost'`).Scan(&ghostRows); err != nil {
		t.Fatal(err)
	}
	if ghostRows != 0 {
		t.Fatalf("回填必须清除无未来日桶的旧脏行, got %d", ghostRows)
	}
	var futurePrefixRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix WHERE stat_date=$1`, futureDay).Scan(&futurePrefixRows); err != nil {
		t.Fatal(err)
	}
	if futurePrefixRows != 0 {
		t.Fatalf("回填不得写未来日前缀, got %d", futurePrefixRows)
	}

	// 重跑幂等：仍为 1 scope / 35 行，且不会因旧行冲突失败。
	payload = run(t)
	if payload["scopes"] != float64(1) || payload["rows"] != float64(35) {
		t.Fatalf("重跑报告 = %+v", payload)
	}
}
