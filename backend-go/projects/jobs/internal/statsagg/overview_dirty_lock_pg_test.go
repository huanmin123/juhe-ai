//go:build scenario

package statsagg

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// 使用 pgtestkit 隔离库。窗口重建事务完成清脏和重算，但尚未结束时，
// 在第二个连接上调用真实聚合打脏路径。用 PostgreSQL 报告的阻塞关系
// 判定交错，不依赖写入耗时猜测持锁方。
func TestOverviewDirtyLockAndReplayPG(t *testing.T) {
	for _, tc := range []struct {
		name       string
		commit     bool
		generation float64
		count      float64
	}{
		{"commit", true, 1, 12},   // 旧行删除提交，新写入从 generation=1 开始。
		{"rollback", false, 3, 5}, // 清脏和窗口更新同时回滚，写入在原 generation=2 上递增。
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPGTestEnv(t)
			seedIncrementalComparisonData(t, env)
			w := env.refresher()
			refresh := func(want string) {
				t.Helper()
				result, err := w.RunStages(t.Context(), []WindowStageName{StageUsageOverviewWindows}, RefreshOptions{})
				if err != nil {
					t.Fatal(err)
				}
				assertStageMode(t, result, want)
			}
			refresh(WindowRefreshModeFull)
			applyIncrementalMutation(t, env)
			markOverviewDirty(t, env)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			begin := func() *sql.Tx {
				t.Helper()
				tx, err := env.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				// 异常退出先由 defer cancel 解除锁等待，再归还连接。
				t.Cleanup(func() { _ = tx.Rollback() })
				return tx
			}
			stamp := FormatRFC3339Millis(env.now)
			mark := func(tx *sql.Tx, id string) error {
				return env.aggregator().markDerivedWindowDirtyScopes(ctx, tx, []*aggregatedTimeEntry{{
					SystemAccountID: id, ScopeID: id, ScopeType: "system_account", TimeValue: "2026-04-18",
				}}, nil, stamp)
			}
			holder := begin()
			claimed, err := w.claimUsageOverviewDirtyRows(ctx, holder)
			if err != nil || len(claimed) != 1 || claimed[0].generation != 1 {
				t.Fatalf("initial claim=%v err=%v", claimed, err)
			}
			// 先覆盖写方抢在 DELETE 前提交的情况，旧代际不能删除新标记。
			advance := begin()
			if err := mark(advance, "sa-a"); err != nil {
				t.Fatal(err)
			}
			if err := advance.Commit(); err != nil {
				t.Fatal(err)
			}
			if removed, err := w.consumeUsageOverviewDirtyRows(ctx, holder, claimed); err != nil || len(removed) != 0 {
				t.Fatalf("stale claim removed=%v err=%v", removed, err)
			}
			if rows, err := w.claimUsageOverviewDirtyRows(ctx, holder); err != nil || len(rows) != 1 || rows[0].generation != 2 {
				t.Fatalf("updated claim=%v err=%v", rows, err)
			}
			mode, remaining, err := w.refreshUsageOverviewWindowSnapshots(ctx, holder, refreshStageContext{
				timezone: env.zone, updatedAt: stamp, snapshotAt: stamp, todayKey: "2026-04-18",
			})
			if err != nil || mode != WindowRefreshModeIncremental || remaining {
				t.Fatalf("rebuild mode=%s remaining=%t err=%v", mode, remaining, err)
			}
			writer := begin()
			var pid int
			if err := writer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			// 异键写入可直接返回。随后在同一连接写 sa-a 的新事实与标记。
			if err := mark(writer, "sa-b"); err != nil {
				t.Fatalf("different key: %v", err)
			}
			if _, err := writer.ExecContext(ctx, `UPDATE juhe_stats.usage_stats_daily SET request_count = request_count + 1
				WHERE system_account_id='sa-a' AND scope_type='system_account' AND stat_date='2026-04-18'`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- mark(writer, "sa-a") }()
			for {
				var blocked bool
				if err := holder.QueryRowContext(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("same key finished without waiting on refresh transaction: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			if tc.commit {
				err = holder.Commit()
			} else {
				err = holder.Rollback()
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(); err != nil {
				t.Fatal(err)
			}
			env.assertFloats("dirty generations", env.queryFloats(`SELECT generation FROM juhe_stats.usage_overview_dirty_scopes
				ORDER BY system_account_id`), tc.generation, 1)
			const summary = `SELECT request_count FROM juhe_stats.usage_overview_summary_windows
				WHERE system_account_id='sa-a' AND window_key='2026-03-19:2026-04-18'`
			env.assertFloats("before replay", env.queryRowFloats(summary), tc.count)
			refresh(WindowRefreshModeIncremental)
			env.assertFloats("dirty drained", env.queryRowFloats("SELECT count(*) FROM juhe_stats.usage_overview_dirty_scopes"), 0)
			env.assertFloats("rebuilt", env.queryRowFloats(summary), 13)
			refresh(WindowRefreshModeNoop)
			env.assertFloats("no double count", env.queryRowFloats(summary), 13)
		})
	}
}
