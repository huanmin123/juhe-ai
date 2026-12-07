package modelcheckowner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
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
	stale := RunRecord{ID: "stale-pg-run", SystemAccountID: "sys", ActorSystemAccountID: "sys", ProviderCode: "openai", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", TriggerKind: "manual", ProbeSetVersion: "p1", StartedAt: now.Add(-2 * time.Hour)}
	if err := store.CreateRun(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	fresh := RunRecord{ID: "fresh-pg-run", SystemAccountID: "sys", ActorSystemAccountID: "sys", ProviderCode: "openai", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", TriggerKind: "manual", ProbeSetVersion: "p1", StartedAt: now}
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

// TestStaleRunSweepThresholdCoversBoundedBudgets 钉死阈值依据（BUG-0265，
// 2026-12-07 题库预算批次改写）：30 分钟阈值覆盖**非题库** run 的代码内
// 预算——run-now 基础预算 10 分钟、计划/恢复执行 ScheduleRunBudget(6 分钟
// lease)=5.5 分钟——并对无预算的手动 SSE run 留出余量。题库感知的 run-now
// 预算（基础 10 分钟 + 3 题两跳阶梯最坏 ≈ 67.4 分钟）超过本阈值是有意为之：
// 存活 run 靠运行期心跳（RenewClaim 成功后 TouchRun）推进 updated_at 保活，
// 心跳失活才由本 sweep 收口，误收兜底是终态 CAS 显式失败。
func TestStaleRunSweepThresholdCoversBoundedBudgets(t *testing.T) {
	schedulerBudget := ScheduleRunBudget(6 * time.Minute)
	if schedulerBudget <= 0 || schedulerBudget >= scheduleRunNowBaseBudget {
		t.Fatalf("budget fixtures changed: scheduler=%v run-now=%v", schedulerBudget, scheduleRunNowBaseBudget)
	}
	if staleRunSweepThreshold <= scheduleRunNowBaseBudget {
		t.Fatalf("sweep threshold=%v must exceed the largest non-quiz in-code run budget=%v", staleRunSweepThreshold, scheduleRunNowBaseBudget)
	}
	if staleRunSweepThreshold < 2*scheduleRunNowBaseBudget {
		t.Fatalf("sweep threshold=%v must keep >=2x headroom over the non-quiz run-now budget=%v", staleRunSweepThreshold, scheduleRunNowBaseBudget)
	}
	quizAwareBudget := scheduleRunNowBaseBudget + modelcheckprobe.QuizWorstCaseDuration(3)
	if quizAwareBudget <= staleRunSweepThreshold {
		t.Fatalf("quiz-aware run-now budget=%v must exceed the threshold and rely on the run heartbeat", quizAwareBudget)
	}
}
