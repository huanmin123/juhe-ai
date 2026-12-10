package accountquality

// w12h 补充 arms（二）：停机排空超时、统计存储坏表矩阵的错误传播。
// 账户多 key 退役（2026-12-10）：额度判定/冷却决策助手 arms 随 quota.go /
// cooldown.go 退役删除；停机排空超时测试改由 PrecheckRunner 承载。
// 坏表矩阵与错误臂走 pgkit_test.go 的 newQualityStorePostgres（StatsPostgres
// 生产臂）。原 TestW12HStoreSQLiteArmValidation（SQLite Close 关闭语义）与
// TestW12HStoreSQLitePathValidationArm（DatabasePath 目录 PRAGMA 校验）为
// 组B（StatsSQLite 生产臂专属语义，无 PG 等价断言），2026-10-25 随生产臂
// 物理删除退役。

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestW12HStopAndDrainTimeoutReportsActive(t *testing.T) {
	logger := &fakeLogger{}
	blocker := make(chan struct{})
	release := make(chan struct{})
	reader := &w12hBlockingReader{blocker: blocker, release: release}
	runner := NewPrecheckRunner(PrecheckDeps{
		Logger: logger, Reader: reader, Prober: &mockProber{}, Mutation: &mockPrecheckMutation{}, Concurrency: 1,
	})
	runner.Enqueue(precheckCandidate("acc-1"))
	waitFor(t, func() bool { return runner.Snapshot().RunningCount == 1 })
	// 超时极短：在跑任务未收口 → drained=false 且 active=1。
	drained, active := runner.StopAndDrain(50 * time.Millisecond)
	close(release)
	if drained || active != 1 {
		t.Fatalf("超时停机应报告未排空: %v %d", drained, active)
	}
	// 再次排空直至收口。
	drained, active = runner.StopAndDrain(3 * time.Second)
	if !drained || active != 0 {
		t.Fatalf("二次排空应收口: %v %d", drained, active)
	}
}

type w12hBlockingReader struct {
	blocker chan struct{}
	release chan struct{}
}

func (r *w12hBlockingReader) FindAccountForTest(ctx context.Context, accountID string) (*AccountForTest, error) {
	<-r.release
	return nil, nil
}
func (r *w12hBlockingReader) FindAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*OpenAIAccountCandidate, error) {
	return nil, nil
}

// ---------------------------------------------------------------------------
// 统计存储坏表矩阵：逐表破坏后入口必须失败而非静默。

func TestW12HStoreBrokenTableMatrix(t *testing.T) {
	t.Run("分钟表缺失", func(t *testing.T) {
		store, _, lookup := newQualityStorePostgres(t)
		lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
		if err := store.MarkQualityDirty(context.Background(), "acc-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_minute_stats`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.RefreshFromUsage(context.Background(), RefreshInput{WindowMinutes: 10, Timezone: "UTC", DirtyLimit: DirtyAccountBatchLimit}); err == nil {
			t.Fatal("分钟表缺失必须失败")
		}
	})

	t.Run("分数表缺失中断刷新事务", func(t *testing.T) {
		store, clock, lookup := newQualityStorePostgres(t)
		lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
		store.seedMinute(t, "acc-1", MinuteKey(clock.Now().Add(-time.Minute), time.UTC), 8, 6, 2, 500, 5, "")
		if err := store.MarkQualityDirty(context.Background(), "acc-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_scores`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.RefreshFromUsage(context.Background(), RefreshInput{WindowMinutes: 10, Timezone: "UTC", DirtyLimit: DirtyAccountBatchLimit}); err == nil {
			t.Fatal("分数表缺失必须失败")
		}
		// 事务回滚：脏行仍在。
		if ids, err := store.loadDirtyAccountIds(context.Background(), 10); err != nil || len(ids) != 1 {
			t.Fatalf("事务回滚后脏行应保留: %v %v", ids, err)
		}
	})

	t.Run("脏表缺失使 MarkQualityDirty 失败", func(t *testing.T) {
		store, _, _ := newQualityStorePostgres(t)
		if _, err := store.db.Exec(`DROP TABLE juhe_stats.account_quality_dirty_accounts`); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkQualityDirty(context.Background(), "acc-1"); err == nil {
			t.Fatal("脏表缺失必须失败")
		}
	})

	t.Run("候选读取 limit/offset 钳制", func(t *testing.T) {
		store, _, lookup := newQualityStorePostgres(t)
		lookup.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
		if _, err := store.db.Exec(`INSERT INTO juhe_stats.account_quality_scores (
			account_id, system_account_id, provider_code, quality_score, quality_state,
			recent_request_count, recent_success_count, recent_error_count, success_rate,
			window_started_at, window_ended_at, updated_at
		) VALUES ('acc-1', 'sys-1', 'openai', 100, 'fresh', 10, 2, 8, 0.5, 'w', 'w', '2026-09-04T08:00:00.000Z')`); err != nil {
			t.Fatal(err)
		}
		// limit<1 → 1；offset<0 → 0。
		candidates, err := store.ListFailurePrecheckCandidates(context.Background(), 0, -5)
		if err != nil || len(candidates) != 1 {
			t.Fatalf("钳制后应命中: %+v %v", candidates, err)
		}
		// 空 account_id 行跳过。
		if _, err := store.db.Exec(`INSERT INTO juhe_stats.account_quality_scores (
			account_id, system_account_id, provider_code, quality_score, quality_state,
			recent_request_count, recent_success_count, recent_error_count,
			window_started_at, window_ended_at, updated_at
		) VALUES ('', 'sys-1', 'openai', 100, 'fresh', 10, 2, 8, 'w', 'w', '2026-09-04T08:00:00.000Z')`); err != nil {
			t.Fatal(err)
		}
		again, err := store.ListFailurePrecheckCandidates(context.Background(), 10, 0)
		if err != nil || len(again) != 1 {
			t.Fatalf("空 account_id 行必须跳过: %+v %v", again, err)
		}
	})
}

type w12hFailingLookup struct{}

func (w12hFailingLookup) LoadAccountMetadataByIds(ctx context.Context, ids []string) (map[string]AccountMetadata, error) {
	return nil, errors.New("w12h lookup failure")
}

func TestW12HStoreMoreErrorArms(t *testing.T) {
	// 业务元数据读取失败 → 刷新失败。
	store, _, _ := newQualityStorePostgres(t)
	store.SetBusiness(w12hFailingLookup{})
	if _, err := store.RefreshFromUsage(context.Background(), RefreshInput{WindowMinutes: 10, Timezone: "UTC"}); err == nil {
		t.Fatal("业务元数据失败必须上抛")
	}

	// DirtyLimit 越上界被钳制（不报错）。
	store2, _, lookup2 := newQualityStorePostgres(t)
	lookup2.accounts["acc-1"] = AccountMetadata{SystemAccountID: "sys-1", ProviderCode: "openai"}
	store2.seedMinute(t, "acc-1", MinuteKey(time.Now().Add(-time.Minute), time.UTC), 8, 6, 2, 500, 5, "")
	if err := store2.MarkQualityDirty(context.Background(), "acc-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store2.RefreshFromUsage(context.Background(), RefreshInput{WindowMinutes: 10, Timezone: "UTC", DirtyLimit: 1 << 20}); err != nil {
		t.Fatalf("DirtyLimit 越界应被钳制: %v", err)
	}
}
