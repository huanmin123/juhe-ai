package statsagg

import (
	"context"
	"fmt"
	"testing"
)

// TestUsageScopePrefixDirtyAndRefresh 串起生产写路径：聚合事务打脏白名单
// scope → 前缀刷新 job 全量补 35 行 → 迟到记录走锚点增量 → 跨日 roll-forward
// 与窗口 prune。测试使用生产方言隔离 PG 库，不依赖读面测试的视图夹具。
func TestUsageScopePrefixDirtyAndRefresh(t *testing.T) {
	env := newPGTestEnv(t)
	env.seedGoldenPair()
	if _, err := env.aggregator().AggregateUsageStatsBatch(context.Background(), AggregateOptions{BatchSize: 100}); err != nil {
		t.Fatal(err)
	}

	// 白名单固定为 system_account/account/caller_account/...：provider、api_key、
	// group、endpoint 等 scope 不得进入前缀脏表。
	wantDirty := []string{
		"alice|account|acc-1|2026-04-18",
		"alice|caller_account|acc-1|2026-04-18",
		"alice|system_account|alice|2026-04-18",
		"bob|system_account|bob|2026-04-18",
		"global|account|acc-1|2026-04-18",
		"global|system_account|global|2026-04-18",
	}
	gotDirty := env.queryString(`SELECT system_account_id || '|' || scope_type || '|' || scope_id || '|' || min_changed_date
		FROM juhe_stats.usage_scope_daily_prefix_dirty ORDER BY 1`)
	if len(gotDirty) != len(wantDirty) {
		t.Fatalf("prefix dirty rows = %v", gotDirty)
	}
	for index := range wantDirty {
		if gotDirty[index] != wantDirty[index] {
			t.Fatalf("prefix dirty rows = %v", gotDirty)
		}
	}
	env.assertFloats("prefix dirty no other scopes",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix_dirty WHERE scope_type NOT IN
			('system_account','account','caller_account','account_authorization','account_authorization_team','group_authorization','group_authorization_team')`), 0)
	env.assertFloats("prefix dirty min dates",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix_dirty WHERE min_changed_date='2026-04-18'`), 6)

	refresher := env.refresher()
	result, err := refresher.RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	// 聚合事务已为 6 个新 scope 打脏；启动完整性检查不重复处理有脏标记的
	// scope，由随后的脏范围刷新各全量补 35 行。这样在线流量下不会把
	// “等待下一轮刷新”的新 scope 误报成缺行。
	if result.Scopes != 6 || result.Rows != 6*35 || result.DirtyRemaining != 0 ||
		result.FullRebuilds != 6 || result.IncompleteScopes != 0 {
		t.Fatalf("首轮刷新结果 = %+v", result)
	}
	env.assertFloats("prefix rows per scope",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix
			WHERE system_account_id='alice' AND scope_type='caller_account' AND scope_id='acc-1'`), 35)
	if got := env.queryString(`SELECT MIN(stat_date) || '|' || MAX(stat_date)
		FROM juhe_stats.usage_scope_daily_prefix
		WHERE system_account_id='alice' AND scope_type='caller_account' AND scope_id='acc-1'`); len(got) != 1 || got[0] != "2026-03-15|2026-04-18" {
		t.Fatalf("prefix window = %v", got)
	}
	env.assertFloats("prefix range alice caller",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-17'
			WHERE p.system_account_id='alice' AND p.scope_type='caller_account'
			  AND p.scope_id='acc-1' AND p.stat_date='2026-04-18'`), 1)
	env.assertFloats("prefix range global",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-17'
			WHERE p.system_account_id='global' AND p.scope_type='system_account'
			  AND p.scope_id='global' AND p.stat_date='2026-04-18'`), 2)

	// 迟到记录写回 04-17：脏表 min_changed_date 必须收敛到 04-17，刷新从
	// 04-16 锚点重算，04-17..04-18 范围同步变化。
	env.seedUsageRecord(UsageStatsRecordRow{
		ID: "rec-late", SystemAccountID: "alice", TraceID: "tr-late", TrafficSource: "gateway",
		ProviderCode: strPtr("openai"), Model: strPtr("gpt-5"), Success: 1,
		InputTokens: f64Ptr(7), CostUsd: f64Ptr(0.01), CreatedAt: "2026-04-17T09:00:00.000Z",
		AccountID: strPtr("acc-1"), AccountOwnerSystemAccountID: strPtr("alice"), AccountAccessType: strPtr("owner"),
	})
	if _, err := env.aggregator().AggregateUsageStatsBatch(context.Background(), AggregateOptions{BatchSize: 100}); err != nil {
		t.Fatal(err)
	}
	env.assertFloats("late dirty min date",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix_dirty
			WHERE scope_type='caller_account' AND scope_id='acc-1' AND min_changed_date='2026-04-17'`), 1)
	if _, err := refresher.RefreshUsageScopePrefix(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	env.assertFloats("late range alice caller",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-16'
			WHERE p.system_account_id='alice' AND p.scope_type='caller_account'
			  AND p.scope_id='acc-1' AND p.stat_date='2026-04-18'`), 2)

	// 跨日：次日无新记录，roll-forward 把 04-18 累计值带到 04-19，范围
	// 04-19..04-19 应为 0；窗口前移后仍保持 35 行。
	env.now = env.now.AddDate(0, 0, 1)
	result, err = refresher.RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.DirtyRemaining != 0 {
		t.Fatalf("跨日刷新结果 = %+v", result)
	}
	// carry-forward 先于完整性检查：正常跨日只复制今日行，不应把所有 scope
	// 误判为缺今日行而触发 35 行全量重建。
	if result.Scopes != 0 || result.Rows != 0 || result.FullRebuilds != 0 || result.IncompleteScopes != 0 {
		t.Fatalf("跨日刷新不应全量重建 = %+v", result)
	}
	env.assertFloats("roll forward range",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-18'
			WHERE p.system_account_id='alice' AND p.scope_type='caller_account'
			  AND p.scope_id='acc-1' AND p.stat_date='2026-04-19'`), 0)
	env.assertFloats("roll forward keeps window",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix
			WHERE system_account_id='alice' AND scope_type='caller_account' AND scope_id='acc-1'`), 35)
	env.assertFloats("old window pruned",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix WHERE stat_date='2026-03-15'`), 0)
}

// TestUsageScopePrefixCompletenessLoopsUntilNoMissingScope 验证启动完整性
// 检查不是“只修一批就结束”：单批上限缩到 2 后，5 个缺行 scope 必须跨多批
// 全部补齐，且最终缺行/漂移指标为 0。
func TestUsageScopePrefixCompletenessLoopsUntilNoMissingScope(t *testing.T) {
	env := newPGTestEnv(t)
	previousBatch := prefixCompletenessBatchSize
	prefixCompletenessBatchSize = 2
	t.Cleanup(func() { prefixCompletenessBatchSize = previousBatch })
	for index := 0; index < 5; index++ {
		env.exec(`INSERT INTO juhe_stats.usage_stats_daily
			(system_account_id, scope_type, scope_id, stat_date, request_count, updated_at)
			VALUES ('global', 'account', $1, '2026-04-18', 1, '2026-04-18T00:00:00.000Z')`,
			fmt.Sprintf("acc-batch-%d", index))
	}
	result, err := env.refresher().RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.Scopes != 5 || result.FullRebuilds != 5 || result.IncompleteScopes != 5 || result.Rows != 5*35 {
		t.Fatalf("完整性循环结果 = %+v", result)
	}
	if result.MissingAnchors != 0 || result.VerifyDriftScopes != 0 {
		t.Fatalf("完整性校验仍有缺口 = %+v", result)
	}
	env.assertFloats("每 scope 补齐 35 行",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix`), 5*35)
}

// TestUsageScopePrefixMixedCurrentAndFutureDirtyDeferred 覆盖同一 scope 同时
// 有今日与未来日期日桶、脏标记最小日期落在今日的场景：刷新到今日后必须把
// 脏标记推迟到未来日，不能直接删除，否则未来日期到达时前缀会缺该日增量。
func TestUsageScopePrefixMixedCurrentAndFutureDirtyDeferred(t *testing.T) {
	env := newPGTestEnv(t)
	for _, day := range []string{"2026-04-18", "2026-04-19", "2026-04-20"} {
		env.exec(`INSERT INTO juhe_stats.usage_stats_daily
			(system_account_id, scope_type, scope_id, stat_date, request_count, updated_at)
			VALUES ('global', 'account', 'acc-future', $1, 1, $1 || 'T00:00:00.000Z')`, day)
	}
	env.exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('global', 'account', 'acc-future', '2026-04-18', 1,
			'2026-04-18T00:00:00.000Z', '2026-04-18T00:00:00.000Z')`)

	refresher := env.refresher()
	result, err := refresher.RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.DirtyRemaining != 0 || result.DirtyDeferred != 1 {
		t.Fatalf("未来日桶必须保留为推迟脏行 = %+v", result)
	}
	if got := env.queryString(`SELECT min_changed_date FROM juhe_stats.usage_scope_daily_prefix_dirty
		WHERE system_account_id='global' AND scope_type='account' AND scope_id='acc-future'`); len(got) != 1 || got[0] != "2026-04-19" {
		t.Fatalf("脏标记应推迟到未来日 = %v", got)
	}
	env.assertFloats("首日累计值",
		env.queryRowFloats(`SELECT request_count FROM juhe_stats.usage_scope_daily_prefix
			WHERE system_account_id='global' AND scope_type='account' AND scope_id='acc-future' AND stat_date='2026-04-18'`), 1)
	env.assertFloats("首日只刷新到今日",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix
			WHERE system_account_id='global' AND scope_type='account' AND scope_id='acc-future' AND stat_date='2026-04-19'`), 0)

	env.now = env.now.AddDate(0, 0, 1)
	result, err = refresher.RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	// 连续两个未来日桶：04-19 到达后并入，脏标记继续推迟到 04-20。
	if result.DirtyRemaining != 0 || result.DirtyDeferred != 1 {
		t.Fatalf("次日到达后应继续推迟到下一个未来日 = %+v", result)
	}
	if got := env.queryString(`SELECT min_changed_date FROM juhe_stats.usage_scope_daily_prefix_dirty
		WHERE system_account_id='global' AND scope_type='account' AND scope_id='acc-future'`); len(got) != 1 || got[0] != "2026-04-20" {
		t.Fatalf("脏标记应继续推迟 = %v", got)
	}
	env.assertFloats("次日并入日桶",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-18'
			WHERE p.system_account_id='global' AND p.scope_type='account'
			  AND p.scope_id='acc-future' AND p.stat_date='2026-04-19'`), 1)
	env.assertFloats("次日不提前写第三日前缀",
		env.queryRowFloats(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix
			WHERE system_account_id='global' AND scope_type='account' AND scope_id='acc-future' AND stat_date='2026-04-20'`), 0)

	env.now = env.now.AddDate(0, 0, 1)
	result, err = refresher.RefreshUsageScopePrefix(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.DirtyRemaining != 0 || result.DirtyDeferred != 0 {
		t.Fatalf("最后一个未来日到达后脏标记应消费完 = %+v", result)
	}
	env.assertFloats("第三日并入日桶",
		env.queryRowFloats(`SELECT p.request_count - a.request_count
			FROM juhe_stats.usage_scope_daily_prefix p
			JOIN juhe_stats.usage_scope_daily_prefix a
			  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
			 AND a.scope_id=p.scope_id AND a.stat_date='2026-04-19'
			WHERE p.system_account_id='global' AND p.scope_type='account'
			  AND p.scope_id='acc-future' AND p.stat_date='2026-04-20'`), 1)
}
