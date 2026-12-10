package accountquality

// w12h 补充 arms：precheck 丢弃与确认失败分支、零重试队列的调度与生命周期、
// 统计存储的校验与错误传播。
// 账户多 key 退役（2026-12-10）：quota.go / cooldown.go（key 级冷却复测）
// 已退役，对应额度恢复与冷却复测 arms 测试同批删除。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// w12h 补充 arms：precheck 丢弃与确认失败分支、零重试队列的调度与生命周期、
// 统计存储的校验与错误传播。
// 账户多 key 退役（2026-12-10）：quota.go / cooldown.go（key 级冷却复测）
// 已退役，对应额度恢复与冷却复测 arms 测试同批删除。

// ---------------------------------------------------------------------------
// precheck 追加分支

func TestW12HPrecheckErrorAndDiscardArms(t *testing.T) {
	logger := &fakeLogger{}
	prober := &mockProber{}

	t.Run("读取账户失败", func(t *testing.T) {
		reader := &w12hErrReader{findErr: errors.New("w12h precheck find failure")}
		runner := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: reader, Prober: prober, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool { return logger.findByEvent("background_account_quality_failure_precheck_exhausted") != nil })
	})

	t.Run("分组候选失败", func(t *testing.T) {
		reader := &w12hErrReader{
			findErr: nil, groupErr: errors.New("w12h precheck group failure"),
			account: baseAccount("acc-1"),
		}
		runner := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: reader, Prober: prober, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool { return logger.findByEvent("background_account_quality_failure_precheck_exhausted") != nil })
	})

	t.Run("缺少调度代次", func(t *testing.T) {
		reader := &mockReader{
			accounts: map[string]*AccountForTest{"acc-1": baseAccount("acc-1")},
			group:    map[string]*OpenAIAccountCandidate{"acc-1": {ID: "acc-1", Status: AccountStatusActive}},
		}
		runner := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: reader, Prober: prober, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool {
			return logger.findByEvent("background_account_quality_failure_precheck_discarded") != nil
		})
	})

	t.Run("探针异常", func(t *testing.T) {
		reader := &mockReader{
			accounts: map[string]*AccountForTest{"acc-1": baseAccount("acc-1")},
			group:    map[string]*OpenAIAccountCandidate{"acc-1": dispatchCandidate("acc-1")},
		}
		runner := NewPrecheckRunner(PrecheckDeps{
			Logger: logger, Reader: reader, Prober: &mockProber{err: errors.New("w12h probe failure")},
			Mutation: &mockPrecheckMutation{}, Concurrency: 1,
		})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool {
			return logger.findByEvent("background_account_quality_failure_precheck_probe_attempt_failed") != nil
		})
	})

	t.Run("标记写回失败", func(t *testing.T) {
		reader := &mockReader{
			accounts: map[string]*AccountForTest{"acc-1": baseAccount("acc-1")},
			group:    map[string]*OpenAIAccountCandidate{"acc-1": dispatchCandidate("acc-1")},
		}
		// framing_complete_neutral 形成可用性失败结论 → 触发标记写回。
		status := 402
		markingProber := &mockProber{observation: &ProbeObservation{
			Result:   ProbeResult{Success: false, StatusCode: &status},
			Evidence: ProbeEvidence{HasRealUpstreamAttempt: true, UpstreamCompleted: true, UpstreamStatus: 402},
		}}
		runner := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: reader, Prober: markingProber, Mutation: &w12hFailingPrecheckMutation{}, Concurrency: 1})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool { return logger.findByEvent("background_account_quality_failure_precheck_exhausted") != nil })
	})

	t.Run("无效失败结论跳过写回", func(t *testing.T) {
		reader := &mockReader{
			accounts: map[string]*AccountForTest{"acc-1": baseAccount("acc-1")},
			group:    map[string]*OpenAIAccountCandidate{"acc-1": dispatchCandidate("acc-1")},
		}
		// 无上游尝试 → task_failure（非可用性失败结论）→ 跳过写回。
		runner := NewPrecheckRunner(PrecheckDeps{
			Logger: logger, Reader: reader, Prober: &mockProber{observation: &ProbeObservation{}},
			Mutation: &mockPrecheckMutation{}, Concurrency: 1,
		})
		runner.Enqueue(precheckCandidate("acc-1"))
		waitFor(t, func() bool {
			return logger.findByEvent("background_account_quality_failure_precheck_ineligible_failure_discarded") != nil
		})
	})
}

type w12hFailingPrecheckMutation struct{}

func (m *w12hFailingPrecheckMutation) MarkPrecheckTemporaryUnavailable(ctx context.Context, input PrecheckMutationInput) (PrecheckMutationResult, error) {
	return PrecheckMutationResult{}, errors.New("w12h precheck mutation failure")
}

func TestW12HIsPrecheckEligibleArms(t *testing.T) {
	now := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)
	if isPrecheckEligible(nil, now) {
		t.Fatal("nil 账户必须不合格")
	}
	disabled := baseAccount("acc-1")
	disabled.Status = AccountStatusError
	if isPrecheckEligible(disabled, now) {
		t.Fatal("非 active 必须不合格")
	}
	unschedulable := baseAccount("acc-1")
	unschedulable.Schedulable = false
	if isPrecheckEligible(unschedulable, now) {
		t.Fatal("不可调度必须不合格")
	}
	noGroup := baseAccount("acc-1")
	noGroup.BoundGroupID = ""
	if isPrecheckEligible(noGroup, now) {
		t.Fatal("无分组必须不合格")
	}
	expired := baseAccount("acc-1")
	expired.AccountExpiresAt = "2026-09-01T00:00:00.000Z"
	if isPrecheckEligible(expired, now) {
		t.Fatal("已过期必须不合格")
	}
	valid := baseAccount("acc-1")
	valid.AccountExpiresAt = "2026-10-01T00:00:00.000Z"
	if !isPrecheckEligible(valid, now) {
		t.Fatal("未过期必须合格")
	}
	unavailable := baseAccount("acc-1")
	unavailable.HasEffectiveAvail = true
	unavailable.EffectiveAvailable = false
	if isPrecheckEligible(unavailable, now) {
		t.Fatal("有效可用性为否必须不合格")
	}
}

func TestW12HPrecheckReasonArms(t *testing.T) {
	rate := 0.256
	item := precheckCandidate("acc-1")
	item.SuccessRate = &rate
	status := 502
	result := ProbeResult{StatusCode: &status, ErrorCode: "upstream_500"}
	reason := precheckReason(item, result)
	for _, want := range []string{"近期质量频繁失败", "近窗口 10 次请求失败 8 次", "成功率 26%", "最后业务失败", "确认 HTTP 502", "upstream_500", "上游 502"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("原因缺失 %q: %s", want, reason)
		}
	}
	// 结果无消息时回落 LastErrorMessage；超长按 rune 截断。
	long := strings.Repeat("长", 700)
	reason = precheckReason(FailurePrecheckCandidate{RecentRequestCount: 1, RecentErrorCount: 1, LastErrorMessage: long}, ProbeResult{})
	if len([]rune(reason)) > 1000 {
		t.Fatalf("原因必须截断到 1000 码元: %d", len([]rune(reason)))
	}
}

// ---------------------------------------------------------------------------
// queue 追加分支

func TestW12HRetryQueueLifecycleArms(t *testing.T) {
	// 默认值收敛：concurrency<1 → 1，nil clock/logger 允许。
	queue := NewRetryQueue[FailurePrecheckCandidate]("w12h-queue", 0, nil, nil,
		func(ctx context.Context, run QueueRunContext, item FailurePrecheckCandidate) (bool, error) {
			return true, nil
		}, nil)
	if queue.concurrency != 1 {
		t.Fatalf("默认并发应为 1: %d", queue.concurrency)
	}
	if _, ok := queue.clock.(SystemClock); !ok {
		t.Fatal("nil clock 应回落 SystemClock")
	}

	// Delete/Clear。
	q := NewRetryQueue[string]("w12h-del", 1, nil, nil,
		func(ctx context.Context, run QueueRunContext, item string) (bool, error) { return true, nil }, nil)
	q.mu.Lock()
	q.items["k1"] = &retryQueueItem[string]{key: "k1", nextRunAtMs: 1}
	q.items["k2"] = &retryQueueItem[string]{key: "k2", nextRunAtMs: 1}
	q.mu.Unlock()
	q.Delete("k1")
	if q.HasKey("k1") || !q.HasKey("k2") {
		t.Fatal("Delete 语义不符")
	}
	q.Clear()
	if q.HasKey("k2") {
		t.Fatal("Clear 应清空队列")
	}

	// 未来到期项不出队，到期后 pump 出队。
	future := time.Now().Add(time.Hour).UnixMilli()
	ran := make(chan string, 1)
	scheduled := NewRetryQueue[string]("w12h-future", 1, nil, nil,
		func(ctx context.Context, run QueueRunContext, item string) (bool, error) {
			ran <- item
			return true, nil
		}, nil)
	scheduled.mu.Lock()
	scheduled.items["future-item"] = &retryQueueItem[string]{key: "future-item", item: "x", nextRunAtMs: future}
	scheduled.mu.Unlock()
	scheduled.pump()
	if len(ran) != 0 {
		t.Fatal("未来到期项不应出队")
	}
	if snap := scheduled.Snapshot(); snap.PendingCount != 1 || snap.NextRunAt == "" {
		t.Fatalf("快照应含未来项: %+v", snap)
	}
	scheduled.mu.Lock()
	scheduled.items["future-item"].nextRunAtMs = time.Now().Add(-time.Hour).UnixMilli()
	scheduled.mu.Unlock()
	scheduled.pump()
	select {
	case item := <-ran:
		if item != "x" {
			t.Fatalf("出队项不符: %s", item)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("到期项未出队")
	}
}

// ---------------------------------------------------------------------------
// refresh / score / types / minutekey

func TestW12HRefreshRunnerOffsetAndDefaults(t *testing.T) {
	store, _, lookup := newQualityStorePostgres(t)
	ctx := context.Background()
	lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	store.seedMinute(t, "acc-1", MinuteKey(time.Now().Add(-time.Minute), time.UTC), 10, 2, 8, 0, 0, "upstream 500")
	if err := store.MarkQualityDirty(ctx, "acc-1"); err != nil {
		t.Fatal(err)
	}

	logger := &fakeLogger{}
	precheck := NewPrecheckRunner(PrecheckDeps{Logger: logger, Reader: &mockReader{}, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1})
	runner := NewRefreshRunner(RefreshDeps{
		Store: store, Logger: logger, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: allowIngestGate{},
		Settings:   func(string, int, int) int { return 10 }, Concurrency: func() int { return 2 },
		PrecheckBatchSize: 1,
	})
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
	// 候选数 1 >= 批大小 1 → offset 前移而非归零。
	if runner.offset != 1 {
		t.Fatalf("候选满批时 offset 应前移: %d", runner.offset)
	}

	// nil logger 允许（NopLogger 兜底）。
	bare := NewRefreshRunner(RefreshDeps{
		Store: store, Caches: &mockCacheInvalidator{}, Precheck: precheck,
		IngestGate: allowIngestGate{}, Settings: func(string, int, int) int { return 10 },
	})
	if err := bare.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestW12HComputeQualityScoreArms(t *testing.T) {
	now := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)
	if got := ComputeQualityScore(nil, nil, QualityFresh, now, now); got != UnknownQualityScore {
		t.Fatalf("缺 EWMA 应回落 %d: %d", UnknownQualityScore, got)
	}
	// 负分钳制为 0。
	negative := int64(-999_999)
	if got := ComputeQualityScore(&negative, nil, QualityFailed, now, now); got != 0 {
		t.Fatalf("负分必须钳制 0: %d", got)
	}
	// 陈旧龄期罚分封顶。
	old := now.Add(-365 * 24 * time.Hour)
	if got := AgePenaltyMs(old, now); got != AgePenaltyCapMs {
		t.Fatalf("龄期罚分应封顶: %d", got)
	}
	if got := AgePenaltyMs(now, now); got != 0 {
		t.Fatalf("零龄期罚分应为 0: %d", got)
	}
	// 成功率钳制。
	rate := SuccessRateAfterWindow(4, 8, nil)
	if rate == nil || *rate != 1 {
		t.Fatalf("超额成功率必须钳制 1: %v", rate)
	}
	rate = SuccessRateAfterWindow(4, -8, nil)
	if rate == nil || *rate != 0 {
		t.Fatalf("负成功率必须钳制 0: %v", rate)
	}
	previous := 0.9
	if got := SuccessRateAfterWindow(0, 0, &previous); got == nil || *got != previous {
		t.Fatalf("无请求沿用旧值: %v", got)
	}
	// EWMA 单侧缺失。
	recent := int64(200)
	if got := NextEwma(nil, &recent); *got != 200 {
		t.Fatalf("缺前值沿用新值: %v", got)
	}
	previousEwma := int64(100)
	if got := NextEwma(&previousEwma, nil); *got != 100 {
		t.Fatalf("缺新值沿用前值: %v", got)
	}
}

func TestW12HTransportProbeLocalFailureKinds(t *testing.T) {
	cases := []struct {
		evidence ProbeEvidence
		want     string
	}{
		{ProbeEvidence{TransportFailureKind: TransportFailureTimeout}, "timeout"},
		{ProbeEvidence{TransportFailureKind: TransportFailureRead}, "read"},
		{ProbeEvidence{TransportFailureKind: TransportFailureConnection}, "connection"},
		{ProbeEvidence{}, ""},
		{ProbeEvidence{TimedOut: true, DiagnosticTimeoutExhausted: true, HasRealUpstreamAttempt: true}, "timeout"},
		{ProbeEvidence{HasRealUpstreamAttempt: true}, "connection"},
	}
	for i, test := range cases {
		if got := transportProbeLocalFailureKind(test.evidence, false); got != test.want {
			t.Fatalf("case %d: got %q want %q", i, got, test.want)
		}
	}
}

func TestW12HResolveTimezoneArms(t *testing.T) {
	loc, err := ResolveTimezone("")
	if err != nil || loc != time.UTC {
		t.Fatalf("空时区必须回落 UTC: %v %v", loc, err)
	}
	if _, err := ResolveTimezone("Mars/Olympus"); err == nil || !strings.Contains(err.Error(), "usageStatsTimezone") {
		t.Fatalf("未知时区必须报错: %v", err)
	}
	loc, err = ResolveTimezone("Asia/Shanghai")
	if err != nil || loc == nil {
		t.Fatalf("合法时区必须解析: %v", err)
	}
	// MinuteKey 的本地时区形态。
	value := MinuteKey(time.Date(2026, 9, 17, 2, 30, 0, 0, time.UTC), loc)
	if !strings.HasPrefix(value, "2026-09-17T10:") {
		t.Fatalf("MinuteKey 本地化不符: %s", value)
	}
}

// ---------------------------------------------------------------------------
// store 校验与错误传播

func TestW12HOpenStatsStoreValidation(t *testing.T) {
	// 2026-10-25 sqlite 臂退役：原 StatsSQLite 缺路径臂与 sqlite 假句柄臂
	// 随生产臂删除；PG 模式注入句柄校验保留（惰性 pgx 句柄不建真连接）。
	if _, err := OpenStatsStore(StatsStoreConfig{Mode: StatsPostgres}); err == nil || !strings.Contains(err.Error(), "缺少注入") {
		t.Fatalf("postgres 缺句柄必须报错: %v", err)
	}
	if _, err := OpenStatsStore(StatsStoreConfig{Mode: "w12h-bogus"}); err == nil || !strings.Contains(err.Error(), "mode") {
		t.Fatalf("未知模式必须报错: %v", err)
	}
	// PG 模式用注入句柄：Close 不关闭注入句柄。
	db, err := sql.Open("pgx", "postgres://w12h-invalid-host/invalid")
	if err != nil {
		t.Fatal(err)
	}
	injected, err := OpenStatsStore(StatsStoreConfig{Mode: StatsPostgres, PostgresDB: db})
	if err != nil {
		t.Fatal(err)
	}
	if err := injected.Close(); err != nil {
		t.Fatalf("PG 模式 Close 必须无操作: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var nilStore *StatsStore
	if err := nilStore.Close(); err != nil {
		t.Fatal("nil store Close 必须无操作")
	}
}

func TestW12HRefreshValidationArms(t *testing.T) {
	store, _, _ := newQualityStorePostgres(t)
	ctx := context.Background()
	// business 缺失。
	business := store.business
	store.business = nil
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10}); err == nil {
		t.Fatal("缺业务元数据来源必须报错")
	}
	store.business = business
	// 非法时区。
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10, Timezone: "Mars/Olympus"}); err == nil {
		t.Fatal("非法时区必须报错")
	}
	// 窗口钳制不报错。
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: -5, Timezone: "UTC"}); err != nil {
		t.Fatalf("窗口下钳应通过: %v", err)
	}
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 99999, Timezone: "UTC"}); err != nil {
		t.Fatalf("窗口上钳应通过: %v", err)
	}

	// 分钟表缺失 → 聚合失败传播。
	if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_minute_stats`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10, Timezone: "UTC"}); err == nil {
		t.Fatal("分钟表缺失必须失败")
	}
}

func TestW12HStoreErrorPropagationArms(t *testing.T) {
	ctx := context.Background()

	// 脏账户表缺失。
	store, _, lookup := newQualityStorePostgres(t)
	lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_dirty_accounts`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10, Timezone: "UTC"}); err == nil {
		t.Fatal("脏账户表缺失必须失败")
	}
	_ = store.Close()

	// 候选行 updated_at 非毫秒 → 解析失败传播。
	store2, _, lookup2 := newQualityStorePostgres(t)
	lookup2.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	if _, err := store2.db.Exec(`INSERT INTO juhe_stats.account_quality_scores (
		account_id, system_account_id, provider_code, quality_score, quality_state,
		recent_request_count, recent_success_count, recent_error_count,
		window_started_at, window_ended_at, updated_at
	) VALUES ('acc-1', 'sys-1', 'openai', 100, 'fresh', 10, 2, 8, 'w', 'w', 'not-a-millis')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store2.ListFailurePrecheckCandidates(ctx, 10, 0); err == nil {
		t.Fatal("updated_at 非毫秒必须失败")
	}
	_ = store2.Close()

	// 质量表缺失 → LoadQualityRow / ListFailurePrecheckCandidates 失败。
	store3, _, _ := newQualityStorePostgres(t)
	if _, err := store3.db.Exec(`DROP TABLE juhe_stats.account_quality_scores`); err != nil {
		t.Fatal(err)
	}
	if _, err := store3.LoadQualityRow(ctx, "acc-1"); err == nil {
		t.Fatal("质量表缺失必须失败")
	}
	if _, err := store3.ListFailurePrecheckCandidates(ctx, 10, 0); err == nil {
		t.Fatal("质量表缺失必须失败")
	}
	_ = store3.Close()
}

func TestW12HStoreBehaviorArms(t *testing.T) {
	store, clock, lookup := newQualityStorePostgres(t)
	ctx := context.Background()
	// 批量脏账户 + 大于 lookup 块大小的质量行（分块读回）。
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("w12h-bulk-%d", i)
		lookup.accounts[id] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
		store.seedMinute(t, id, MinuteKey(clock.Now().Add(-time.Minute), time.UTC), 8, 6, 2, 500, 5, "")
		if err := store.MarkQualityDirty(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	result, err := store.RefreshFromUsage(ctx, RefreshInput{WindowMinutes: 10, Timezone: "UTC", DirtyLimit: DirtyAccountBatchLimit})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 5 {
		t.Fatalf("应刷新 5 行: %d", result.Refreshed)
	}
	row, err := store.LoadQualityRow(ctx, "w12h-bulk-0")
	if err != nil || row == nil || row.QualityState != QualityFresh {
		t.Fatalf("读取质量行不符: %+v %v", row, err)
	}
	// 读取不存在的行 → nil, nil。
	if missing, err := store.LoadQualityRow(ctx, "w12h-missing"); err != nil || missing != nil {
		t.Fatalf("缺失行应为 nil: %+v %v", missing, err)
	}
	// 刷新后脏表清空。
	if ids, err := store.loadDirtyAccountIds(ctx, 100); err != nil || len(ids) != 0 {
		t.Fatalf("刷新后脏表应清空: %v %v", ids, err)
	}
}

// ---------------------------------------------------------------------------
// 测试辅助（原 cooldown 段遗留的 precheck 错误臂 reader；HasAPIKeyEntry 已随
// AccountReader 收口删除，keyErr/keyPresent 字段随之移除）

type w12hErrReader struct {
	findErr   error
	groupErr  error
	account   *AccountForTest
	candidate *OpenAIAccountCandidate
}

func (r *w12hErrReader) FindAccountForTest(ctx context.Context, accountID string) (*AccountForTest, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	return r.account, nil
}

func (r *w12hErrReader) FindAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*OpenAIAccountCandidate, error) {
	if r.groupErr != nil {
		return nil, r.groupErr
	}
	return r.candidate, nil
}
