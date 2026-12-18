package modelcheckowner

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestStaleRunSweepSQLConstruction 钉死 PG 方言收尾语句的构造：schema 限定表
// 名、status='running' 条件、finished_at 终态完成时刻、两侧 ::timestamptz
// cast（updated_at 为 text 时间索引列）以及终态字段写入顺序。
func TestStaleRunSweepSQLConstruction(t *testing.T) {
	query := staleRunSweepSQL("juhe_j3b.model_check_runs")
	for _, want := range []string{
		"UPDATE juhe_j3b.model_check_runs SET",
		"status='failed'",
		"error_code=?",
		"error_message=?",
		"finished_at=?",
		"updated_at=?",
		"WHERE status='running'",
		"updated_at::timestamptz < ?::timestamptz",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("sweep SQL missing %q: %s", want, query)
		}
	}
	// PG 模式下 bind 把占位符转换为 $1..$5，参数序：code、message、finished_at、
	// updated_at、cutoff。
	bound := (&Store{schema: "juhe_j3b"}).bind(query)
	for _, want := range []string{"error_code=$1", "error_message=$2", "finished_at=$3", "updated_at=$4", "updated_at::timestamptz < $5::timestamptz"} {
		if !strings.Contains(bound, want) {
			t.Fatalf("bound sweep SQL missing %q: %s", want, bound)
		}
	}
}

// TestSweepStaleRunsPostgresMode 覆盖 PG 模式（生产唯一形态）的启动收尾：
// 超过阈值的遗留 running run 被收尾为 failed/owner_lost，阈值内的新鲜 run
// 不被波及。
func TestSweepStaleRunsPostgresMode(t *testing.T) {
	store := newRuntimeTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	stale := RunRecord{ID: "stale-pg-run", SystemAccountID: "sys", ActorSystemAccountID: "sys", ProviderCode: "openai", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "standard", TriggerKind: "manual", ProbeSetVersion: "p1", StartedAt: now.Add(-2 * time.Hour)}
	if err := store.CreateRun(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	fresh := RunRecord{ID: "fresh-pg-run", SystemAccountID: "sys", ActorSystemAccountID: "sys", ProviderCode: "openai", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "standard", TriggerKind: "manual", ProbeSetVersion: "p1", StartedAt: now}
	if err := store.CreateRun(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	changed, err := store.SweepStaleRuns(context.Background(), now)
	if err != nil || changed != 1 {
		t.Fatalf("pg sweep changed=%d err=%v, want 1/nil", changed, err)
	}
	var status, errorCode string
	if err := store.db.QueryRow(j3bQ(`SELECT status,error_code FROM model_check_runs WHERE id=?`), stale.ID).Scan(&status, &errorCode); err != nil || status != string(RunFailed) || errorCode != staleRunErrorCode {
		t.Fatalf("stale pg run status=%q errorCode=%q err=%v, want failed/%s", status, errorCode, err, staleRunErrorCode)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT status FROM model_check_runs WHERE id=?`), fresh.ID).Scan(&status); err != nil || status != string(RunRunning) {
		t.Fatalf("fresh pg run status=%q err=%v, want untouched running", status, err)
	}
	// 幂等：重复执行自然空转。
	changed, err = store.SweepStaleRuns(context.Background(), now)
	if err != nil || changed != 0 {
		t.Fatalf("idempotent pg sweep changed=%d err=%v, want 0/nil", changed, err)
	}
}

// TestSweepStaleRunsInputGuards 覆盖未初始化 store 与零时间入参的拒绝路径。
func TestSweepStaleRunsInputGuards(t *testing.T) {
	var nilStore *Store
	if changed, err := nilStore.SweepStaleRuns(context.Background(), time.Now()); err == nil || changed != 0 {
		t.Fatalf("nil store sweep changed=%d err=%v, want error", changed, err)
	}
	store := newRuntimeTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.SweepStaleRuns(context.Background(), time.Time{}); err == nil {
		t.Fatal("zero sweep time must be rejected")
	}
}

// TestStaleRunSweepThresholdDetectsLostHeartbeat 钉死阈值依据：run 已无总
// 预算，阈值只用于判定心跳失活；它必须远大于默认 claim 心跳周期（默认租约
// 1 分钟 → 20 秒续租），否则存活 run 会在正常运行中被误收。
func TestStaleRunSweepThresholdDetectsLostHeartbeat(t *testing.T) {
	if staleRunSweepThreshold <= 0 {
		t.Fatalf("stale threshold=%v must be positive", staleRunSweepThreshold)
	}
	heartbeatInterval := time.Minute / 3
	if staleRunSweepThreshold <= 2*heartbeatInterval {
		t.Fatalf("stale threshold=%v must keep ample headroom over heartbeat interval=%v", staleRunSweepThreshold, heartbeatInterval)
	}
	if staleRunSweepThreshold < 10*time.Minute {
		t.Fatalf("stale threshold=%v is too small for long-running probe families", staleRunSweepThreshold)
	}
}
