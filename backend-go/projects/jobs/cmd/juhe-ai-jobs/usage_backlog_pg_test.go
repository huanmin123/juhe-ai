package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 用实际注册的任务验证余量不足时首批提交、下轮续跑及空轮幂等。
func TestUsageBacklogPG(t *testing.T) {
	a, db := w16jWireStatsAssembly(t)
	a.config.DataDir = t.TempDir()
	if err := a.wireUsageWriterFamily(context.Background()); err != nil {
		t.Fatal(err)
	}
	const schema = "../../../../projects/maintenance/internal/schema/"
	const stats = schema + "pg_schema_stats.go"
	const usage = schema + "pg_schema_usage.go"
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// 仅在隔离库中替换组合根夹具的两列空表。
	ddl := wgCmdExtractTableDDL(t, usage, []string{"usage_records"})["usage_records"]
	exec("ALTER TABLE juhe_usage.usage_records RENAME TO usage_records_stub; SET search_path=juhe_usage; " + ddl + "; CREATE TABLE usage_records_default PARTITION OF usage_records DEFAULT")
	tables := []string{"usage_stats_minute"}
	for _, family := range []string{"model", "error", "latency"} {
		for _, bucket := range []string{"minute", "hourly", "daily", "weekly", "monthly"} {
			tables = append(tables, "usage_"+family+"_"+bucket)
		}
	}
	for _, q := range wgCmdExtractTableDDL(t, stats, tables) {
		exec("SET search_path=juhe_stats; " + q)
	}
	for _, src := range []struct{ file, ns, pattern string }{
		{usage, "juhe_usage", "usage_records"},
		{stats, "juhe_stats", "usage_(stats|model)_[a-z]+"},
	} {
		raw, err := os.ReadFile(src.file)
		if err != nil {
			t.Fatal(err)
		}
		re := regexp.MustCompile("ALTER TABLE " + src.pattern + " ADD COLUMN IF NOT EXISTS [^`]+")
		exec("SET search_path=" + src.ns + "; " + strings.Join(re.FindAllString(string(raw), -1), "; "))
	}
	exec(`INSERT INTO juhe_usage.usage_records(id,system_account_id,trace_id,traffic_source,success,input_tokens,created_at)
SELECT 'r'||i,'alice','tr'||i,'gateway',1,3,'2026-04-18T10:15:00.000Z' FROM generate_series(1,7670) AS i`)
	for round, budget := range []time.Duration{14 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		err := w16jRunTask(t, a, "usage-stats-aggregation", ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		var consumed, requests, tokens int
		err = db.QueryRow(`SELECT (SELECT count(usage_stats_aggregated_at) FROM juhe_usage.usage_records),request_count,input_tokens FROM juhe_stats.usage_stats_totals WHERE system_account_id='global' AND scope_type='system_account' AND scope_id='global'`).Scan(&consumed, &requests, &tokens)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("round=%d consumed=%d requests=%d tokens=%d", round+1, consumed, requests, tokens)
		if consumed != requests || tokens != 3*requests || consumed < min((round+1)*2000, 7670) || (round == 0 && consumed != 2000) {
			t.Fatal("unexpected aggregation progress")
		}
	}
}
