package accountquality

// w12h 补充 arms（三）：runner 失败日志与取消、队列出队顺序与停机、
// precheck/logger 小臂。
// 账户多 key 退役（2026-12-10）：quota.go / cooldown.go（key 级冷却复测）
// 已退役，额度恢复/冷却复测 arms 断言随实现同批删除，store 助手小臂保留。
// refresh runner 族与 stale 过滤矩阵走 pgkit_test.go 的 newQualityStorePostgres
// （StatsPostgres 生产臂）。原 TestW12HLoadQualityRowCorruptionMatrix（损坏行
// 读取归一化矩阵，依赖 SQLite 弱类型 text 直入 integer 列）与
// TestW12HTriggerAbortMatrix（SQLite 触发器故障注入矩阵）为组B（生产 PG DDL
// 无同构注入点、无等价断言），2026-10-25 随 StatsSQLite 生产臂物理删除退役。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestW12HRefreshRunnerFailureLogsAndCancel(t *testing.T) {
	store, _, _ := newQualityStorePostgres(t)
	logger := &fakeLogger{}
	precheck := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	// 分钟表缺失 → 刷新失败 → runner 打失败日志并返回错误。
	if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_minute_stats`); err != nil {
		t.Fatal(err)
	}
	runner := NewRefreshRunner(RefreshDeps{
		Store: store, Logger: logger, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: allowIngestGate{}, Settings: func(string, int, int) int { return 10 },
	})
	if err := runner.Run(context.Background()); err == nil {
		t.Fatal("刷新失败必须上抛")
	}
	if logger.findByEvent("background_account_quality_refresh_failed") == nil {
		t.Fatal("应有刷新失败日志")
	}

	// 分数表缺失 → 刷新通过但候选读取失败 → 失败日志（第二分支）。
	// 重建表按 PG 方言（bigint/double precision 与生产 DDL 同形）。
	if _, err := store.db.Exec(`CREATE TABLE juhe_stats.account_quality_minute_stats (
		account_id text, system_account_id text, provider_code text, stat_minute text,
		request_count bigint, success_count bigint, error_count bigint,
		first_token_ms_sum bigint, first_token_ms_count bigint,
		last_sample_at text, last_success_at text, last_error_at text,
		last_error_message text, updated_at text
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_scores`); err != nil {
		t.Fatal(err)
	}
	logger2 := &fakeLogger{}
	runner2 := NewRefreshRunner(RefreshDeps{
		Store: store, Logger: logger2, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: allowIngestGate{}, Settings: func(string, int, int) int { return 10 },
	})
	if err := runner2.Run(context.Background()); err == nil {
		t.Fatal("候选读取失败必须上抛")
	}
	if logger2.findByEvent("background_account_quality_refresh_failed") == nil {
		t.Fatal("候选读取失败也应有失败日志")
	}
}

func TestW12HRefreshRunnerCancelDuringEnqueue(t *testing.T) {
	store, _, _ := newQualityStorePostgres(t)
	precheck := NewPrecheckRunner(PrecheckDeps{Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	// 门控取消 ctx 但返回成功：刷新与候选读取在取消后的存储查询不受取消
	// 结果影响（database/sql 在连接前已拒绝），入队循环的 ctx 检查必须收口
	// 返回取消错误。
	ctx, cancel := context.WithCancel(context.Background())
	runner := NewRefreshRunner(RefreshDeps{
		Store: store, Logger: NopLogger{}, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: cancelingGate{cancel: cancel}, Settings: func(string, int, int) int { return 10 },
	})
	err := runner.Run(ctx)
	if err == nil {
		t.Fatal("入队循环必须响应取消")
	}
}

type cancelingGate struct{ cancel context.CancelFunc }

func (g cancelingGate) EnsureUsageRecordsIngested(ctx context.Context) error {
	g.cancel()
	return nil
}

func TestW12HRefreshRunnerPendingSnapshotFields(t *testing.T) {
	store, _, lookup := newQualityStorePostgres(t)
	ctx := context.Background()
	lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	store.seedMinute(t, "acc-1", MinuteKey(time.Now().Add(-time.Minute), time.UTC), 10, 2, 8, 0, 0, "upstream 500")
	if err := store.MarkQualityDirty(ctx, "acc-1"); err != nil {
		t.Fatal(err)
	}
	logger := &fakeLogger{}
	precheck := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	// 占满并发：候选入队后保持 pending → 快照带 NextRunAt。
	precheck.queue.mu.Lock()
	precheck.queue.concurrency = 1
	precheck.queue.running = 1
	precheck.queue.items["occupied"] = &retryQueueItem[FailurePrecheckCandidate]{key: "occupied", nextRunAtMs: time.Now().UnixMilli(), running: true}
	precheck.queue.mu.Unlock()
	runner := NewRefreshRunner(RefreshDeps{
		Store: store, Logger: logger, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: allowIngestGate{}, Settings: func(string, int, int) int { return 10 },
	})
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	event := logger.findByEvent("background_account_quality_refresh_completed")
	if event == nil || event.fields["failurePrecheckQueuePendingCount"] != 1 || event.fields["failurePrecheckQueueNextRunAt"] == nil {
		t.Fatalf("pending 快照字段不符: %v", event.fields)
	}
}

func TestW12HPrecheckRunnerArms(t *testing.T) {
	// nil logger → NopLogger。
	runner := NewPrecheckRunner(PrecheckDeps{Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	if _, ok := runner.logger.(NopLogger); !ok {
		t.Fatal("nil logger 应回落 NopLogger")
	}
	// cleanupRecent 清理过期记忆。
	clock := &fakeClock{current: time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC)}
	runner2 := NewPrecheckRunner(PrecheckDeps{Clock: clock, Logger: &fakeLogger{}, Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	runner2.rememberPrechecked("acc-old")
	clock.Advance(time.Hour)
	runner2.cleanupRecent()
	if runner2.wasRecentlyPrechecked("acc-old") {
		t.Fatal("过期记忆应被清理")
	}
	// 有效记忆在保留期内拒绝重复入队。
	runner2.rememberPrechecked("acc-new")
	if !runner2.wasRecentlyPrechecked("acc-new") {
		t.Fatal("保留期内应命中")
	}

	// 有调度代次但状态非 active → 丢弃告警（带 dispatchRevision 字段）。
	logger := &fakeLogger{}
	reader := &mockReader{
		accounts: map[string]*AccountForTest{"acc-1": baseAccount("acc-1")},
		group:    map[string]*OpenAIAccountCandidate{"acc-1": {ID: "acc-1", Status: AccountStatusError, DispatchRevision: 7, HasDispatchRevision: true}},
	}
	runner3 := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: reader, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	runner3.Enqueue(precheckCandidate("acc-1"))
	waitFor(t, func() bool {
		event := logger.findByEvent("background_account_quality_failure_precheck_discarded")
		return event != nil && event.fields["dispatchRevision"] != nil
	})

	// 超长原因按 rune 截断（>1000 码元触发截断分支）。
	item := precheckCandidate("acc-1")
	item.LastErrorMessage = strings.Repeat("长", 1200)
	reason := precheckReason(item, ProbeResult{})
	if len([]rune(reason)) != 1000 {
		t.Fatalf("原因应截断为 1000 码元: %d", len([]rune(reason)))
	}
}

func TestW12HQueuePumpStoppedAndOrdering(t *testing.T) {
	queue := NewRetryQueue[string]("w12h-order", 1, nil, nil,
		func(ctx context.Context, run QueueRunContext, item string) (bool, error) { return true, nil }, nil)
	// 停止后 pump 直接返回。
	queue.mu.Lock()
	queue.stopped = true
	queue.items["late"] = &retryQueueItem[string]{key: "late", nextRunAtMs: time.Now().Add(-time.Hour).UnixMilli()}
	queue.mu.Unlock()
	queue.pumpWithCtx(context.Background())
	if queue.Snapshot().PendingCount != 1 {
		t.Fatal("停止后 pump 不得出队")
	}

	// 到期时间升序出队（直接注入到期项，避免 Enqueue 立即调度干扰）。
	queue2 := NewRetryQueue[string]("w12h-order2", 1, nil, nil,
		func(ctx context.Context, run QueueRunContext, item string) (bool, error) { return true, nil }, nil)
	now := time.Now().UnixMilli()
	queue2.mu.Lock()
	queue2.items["later"] = &retryQueueItem[string]{key: "later", item: "2", nextRunAtMs: now - 5}
	queue2.items["earlier"] = &retryQueueItem[string]{key: "earlier", item: "1", nextRunAtMs: now - 10}
	queue2.mu.Unlock()
	queue2.pump()
	// 并发 1：先跑 earlier；被动调度语义下 later 等待下一次 pump（Scan/Enqueue
	// 等外部节拍），先确认 earlier 已消费、later 仍保留。
	waitFor(t, func() bool { return !queue2.HasKey("earlier") })
	if !queue2.HasKey("later") {
		t.Fatal("later 应仍在队等待下一节拍")
	}
	queue2.pump()
	waitFor(t, func() bool { return !queue2.HasKey("later") })
}

func TestW12HStaleFilterMatrixAndOrphanMinuteCleanup(t *testing.T) {
	store, clock, lookup := newQualityStorePostgres(t)
	ctx := context.Background()
	// acc-1：本轮唯一被认领的脏账户（DirtyLimit=1）。
	lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	store.seedMinute(t, "acc-1", MinuteKey(clock.Now().Add(-time.Minute), time.UTC), 8, 6, 2, 500, 5, "")
	if err := store.MarkQualityDirty(ctx, "acc-1"); err != nil {
		t.Fatal(err)
	}
	// acc-2：脏但本轮不认领 → 不参与 stale 降级。
	lookup.accounts["acc-2"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	if err := store.MarkQualityDirty(ctx, "acc-2"); err != nil {
		t.Fatal(err)
	}
	lookup.accounts["acc-b"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	lookup.accounts["acc-c"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	seedScore := func(id, state string, updatedAt string) {
		if _, err := store.db.Exec(`INSERT INTO juhe_stats.account_quality_scores (
			account_id, system_account_id, provider_code, quality_score, quality_state,
			window_started_at, window_ended_at, updated_at
		) VALUES ($1, 'sys-1', 'openai', 100, $2, 'w', 'w', $3)`, id, state, updatedAt); err != nil {
			t.Fatal(err)
		}
	}
	seedScore("acc-b", "fresh", "2026-09-04T07:00:00.000Z")  // 非 dirty → stale 降级
	seedScore("acc-c", "failed", "2026-09-04T06:00:00.000Z") // 非 dirty → failed→unknown 降级
	seedScore("acc-d", "stale", "2026-09-04T05:00:00.000Z")  // 非 fresh/failed → 不参与
	// acc-orphan：只有分钟行、无质量行、无元数据 → 孤儿分钟行被清理。
	store.seedMinute(t, "acc-orphan", MinuteKey(clock.Now().Add(-48*time.Hour), time.UTC), 4, 0, 4, 0, 0, "gone")

	result, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10, Timezone: "UTC", DirtyLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 1 {
		t.Fatalf("仅认领 1 个脏账户: %d", result.Refreshed)
	}
	// acc-b 非 dirty → fresh 降级 stale。
	if row, _ := store.LoadQualityRow(ctx, "acc-b"); row == nil || row.QualityState != QualityStale {
		t.Fatalf("acc-b 应降级 stale: %+v", row)
	}
	// acc-c 非 dirty → failed 转 unknown。
	if row, _ := store.LoadQualityRow(ctx, "acc-c"); row == nil || row.QualityState != QualityUnknown {
		t.Fatalf("acc-c 应转 unknown: %+v", row)
	}
	// acc-2 脏但未认领 → 保持 fresh 原样（未参与降级）。
	if row, _ := store.LoadQualityRow(ctx, "acc-2"); row != nil {
		t.Fatalf("acc-2 未认领不应有质量行: %+v", row)
	}
	// acc-orphan 的孤儿分钟行被清理。
	var remaining int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM juhe_stats.account_quality_minute_stats WHERE account_id = 'acc-orphan'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("孤儿分钟行应被清理: %d", remaining)
	}
}

func TestW12HSmallHelperArms(t *testing.T) {
	if bounded(5, 10, 20) != 10 || bounded(30, 10, 20) != 20 || bounded(15, 10, 20) != 15 {
		t.Fatal("bounded 钳制不符")
	}
	// clamp/normalize 小助手。
	if clampNonNegative(-1) != 0 || clampNonNegative(3) != 3 {
		t.Fatal("clampNonNegative 不符")
	}
	if clampRate(-0.5) != 0 || clampRate(1.5) != 1 || clampRate(0.5) != 0.5 {
		t.Fatal("clampRate 不符")
	}
	if got := integerOrNull(nil); got != nil {
		t.Fatalf("integerOrNull(nil) 必须为 nil: %v", got)
	}
	value := 12.0
	if got := integerOrNull(&value); got == nil || *got != 12 {
		t.Fatalf("integerOrNull 不符: %v", got)
	}
	if nullableRate(nil) != nil {
		t.Fatal("nullableRate(nil) 必须为 nil")
	}
	if got := nullableInteger(nil); got != nil {
		t.Fatalf("nullableInteger(nil) 必须为 nil: %v", got)
	}
	// integerOrDefault 家族。
	if integerOrDefault(sql.NullString{Valid: false}, 7) != 7 {
		t.Fatal("NULL 分数回落默认")
	}
	if integerOrDefault(sql.NullString{String: "abc", Valid: true}, 7) != 7 {
		t.Fatal("不可解析分数回落默认")
	}
	if integerOrDefault(sql.NullString{String: "  ", Valid: true}, 7) != 7 {
		t.Fatal("空白分数回落默认")
	}
	if integerOrDefault(sql.NullString{String: "2.7", Valid: true}, 7) != 3 {
		t.Fatal("小数分数四舍五入")
	}
	if integerOrDefault(sql.NullString{String: "-3", Valid: true}, 7) != 0 {
		t.Fatal("负分数钳制 0")
	}
	if integerOrDefault(sql.NullString{String: "NaN", Valid: true}, 7) != 7 {
		t.Fatal("NaN 回落默认")
	}
	if integerOrDefaultInt(sql.NullInt64{Int64: -9, Valid: true}, 7) != 0 {
		t.Fatal("负整数钳制 0")
	}
	if integerOrDefaultText("", 4) != 4 {
		t.Fatal("空白回落默认")
	}
	// normalizeQualityState 未知值归一化。
	if normalizeQualityState("weird") != QualityUnknown {
		t.Fatal("未知状态必须归一化 unknown")
	}
	// clampLimit / uniqueIds / toSet。
	if clampLimit(-3) != 1 || clampLimit(5000) != 5000 {
		t.Fatal("clampLimit 不符")
	}
	if got := uniqueIds([]string{"a", "b", "a", ""}); len(got) != 2 {
		t.Fatalf("uniqueIds 去重不符: %v", got)
	}
	if toSet([]string{"x"})["x"] != struct{}{} {
		t.Fatal("toSet 不符")
	}
	// NopLogger 直接调用（零副作用契约）。
	NopLogger{}.Debug("e", nil, "m")
	NopLogger{}.Info("e", nil, "m")
	NopLogger{}.Warn("e", nil, "m")
	NopLogger{}.Error("e", nil, "m")
}

func TestW12HPGModeStoreHelpersAndSchemaError(t *testing.T) {
	// 2026-10-25 sqlite 臂退役：原「PG 冻结 DDL 在 sqlite 假句柄上执行失败」
	// 的 schema 初始化错误注入臂随 StatsSQLite 生产臂删除（PG 上无同构注入
	// 点，无等价断言）；PG 表名限定断言保留（无库面依赖）。
	store := &StatsStore{}
	// PG 表名限定分支。
	if store.scoresTable() != "juhe_stats.account_quality_scores" || store.minuteTable() != "juhe_stats.account_quality_minute_stats" || store.dirtyTable() != "juhe_stats.account_quality_dirty_accounts" {
		t.Fatal("PG 表名限定不符")
	}
}
