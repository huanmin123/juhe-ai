package circuitstore

// T183 / BUG-0359 P2 第三类清理臂（2026-11-28）：非 CLOSED 活动行
// dispatch_revision 落后账户当前世代超过阈值时，孤儿结清扫描把行 rebase 到
// 账户当前 dispatch_revision 按 CLOSED 结清（生产样本：RECOVERING DR29 vs 账户
// DR33；修复前该行每轮 staleSkipped 无清理出口）。本用例钉住真实 PG 下的完整
// 组合：真实 CAS 先播种非 CLOSED 行 → 账户行 bump 出滞后 → 孤儿扫描（内存
// 运行态恒缺键）stale 分支转滞后结清臂 → 行落 CLOSED/新 DR/stale 前缀
// transition/pending outbox；lag=1 对照行维持 staleSkipped 不落任何写。
//
// 依赖真实 PG 行锁与 dedupe 事务（pgtestkit 隔离测试库，
// JUHE_AI_TEST_EXTERNAL 授权门控，日常回归默认跳过）。fixture 按 kit 约定
// 不复刻 CHECK/FK。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
)

func t183ScopeKey(t *testing.T, accountID string) string {
	t.Helper()
	scopeKey, err := opsjobs.AccountCircuitScopeKey(opsjobs.CircuitScope{Kind: opsjobs.CircuitScopeAccount, AccountRuntimeKey: accountID})
	if err != nil {
		t.Fatal(err)
	}
	return scopeKey
}

// TestT183OrphanCloseSettlesStaleDispatchRow 钉住滞后结清臂的真实 PG 组合。
func TestT183OrphanCloseSettlesStaleDispatchRow(t *testing.T) {
	repo, db := dd3b5OpenRepo(t, "acc-t183-a")
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts (id, dispatch_revision) VALUES ('acc-t183-b', 10)`); err != nil {
		t.Fatalf("种子对照账户行失败: %v", err)
	}

	// 滞后行：RECOVERING DR=9（账户随后推进到 13，lag=4 > 阈值 2）。
	scopeA := t183ScopeKey(t, "acc-t183-a")
	firstA, err := repo.CompareAndSetIncident(ctx, casTestInput(scopeA, "acc-t183-a", "RECOVERING", 3, 9, 1000))
	if err != nil || firstA.Status != opsjobs.IncidentCASApplied {
		t.Fatalf("播种滞后行失败: %+v %v", firstA.Status, err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.accounts SET dispatch_revision=13 WHERE id='acc-t183-a'`); err != nil {
		t.Fatal(err)
	}

	// 对照行：RECOVERING DR=10（账户推进到 11，lag=1 在阈值内）。
	scopeB := t183ScopeKey(t, "acc-t183-b")
	firstB, err := repo.CompareAndSetIncident(ctx, casTestInput(scopeB, "acc-t183-b", "RECOVERING", 1, 10, 1000))
	if err != nil || firstB.Status != opsjobs.IncidentCASApplied {
		t.Fatalf("播种对照行失败: %+v %v", firstB.Status, err)
	}
	if _, err := db.Exec(`UPDATE juhe_business.accounts SET dispatch_revision=11 WHERE id='acc-t183-b'`); err != nil {
		t.Fatal(err)
	}

	memoryStore, err := opsjobs.NewMemoryCircuitStore(16, func() int64 { return 1000 })
	if err != nil {
		t.Fatal(err)
	}
	now := 1000 + opsjobs.DefaultOrphanGracePeriodMS + 1000 // 宽限期已满
	closer, err := opsjobs.NewOrphanIncidentCloser(memoryStore, repo, opsjobs.OrphanCloseOptions{
		Lister: repo,
		NowMS:  func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := closer.Sweep(ctx, opsjobs.DefaultOrphanScanPageSize)
	if err != nil {
		t.Fatal(err)
	}
	if result.Scanned != 2 || result.StaleSettled != 1 || result.StaleSkipped != 1 {
		t.Fatalf("应结清滞后行、跳过阈值内行: %+v", result)
	}

	// 滞后行落 CLOSED + 账户当前 DR + stale 前缀 transition + 保留窗。
	var state, transitionID string
	var dispatchRevision, ledgerRevision, retainedUntil *int64
	if err := db.QueryRow(`SELECT state, transition_id, dispatch_revision, ledger_revision, retained_until_ms
		FROM juhe_business.account_circuit_incidents WHERE circuit_scope_key=$1`, scopeA).
		Scan(&state, &transitionID, &dispatchRevision, &ledgerRevision, &retainedUntil); err != nil {
		t.Fatal(err)
	}
	if state != "CLOSED" {
		t.Fatalf("滞后行应结清 CLOSED: %s", state)
	}
	if dispatchRevision == nil || *dispatchRevision != 13 {
		t.Fatalf("结清应对齐账户当前 DR=13: %v", dispatchRevision)
	}
	if transitionID != "orphan-close-stale:tr-"+scopeA {
		t.Fatalf("transition 应加 orphan-close-stale 前缀: %s", transitionID)
	}
	if ledgerRevision == nil || *ledgerRevision != firstA.Incident.LedgerRevision+1 {
		t.Fatalf("ledger 应 +1: %v", ledgerRevision)
	}
	if retainedUntil == nil || *retainedUntil != now+opsjobs.DefaultIncidentClosedRetentionMS {
		t.Fatalf("retainedUntil 应为 now+retention: %v", retainedUntil)
	}

	// 结清写出的 outbox 行：pending、dedupe 走 stale 前缀幂等键（播种 CAS 的
	// 原 transition outbox 行并存，互不冲突）。
	var dedupe, outboxStatus string
	if err := db.QueryRow(`SELECT dedupe_key, status FROM juhe_business.account_circuit_outbox
		WHERE circuit_scope_key=$1 AND event_type='incident_changed' AND dedupe_key=$2`,
		scopeA, "incident:orphan-close-stale:tr-"+scopeA).Scan(&dedupe, &outboxStatus); err != nil {
		t.Fatalf("结清必须写出 outbox 行: %v", err)
	}
	if dedupe != "incident:orphan-close-stale:tr-"+scopeA || outboxStatus != "pending" {
		t.Fatalf("outbox dedupe/status 形状不符: %s %s", dedupe, outboxStatus)
	}

	// 对照行保持原状（RECOVERING DR=10，无 outbox 写）。
	var stateB string
	var drB int64
	if err := db.QueryRow(`SELECT state, dispatch_revision FROM juhe_business.account_circuit_incidents
		WHERE circuit_scope_key=$1`, scopeB).Scan(&stateB, &drB); err != nil {
		t.Fatal(err)
	}
	if stateB != "RECOVERING" || drB != 10 {
		t.Fatalf("阈值内对照行不得结清: %s DR=%d", stateB, drB)
	}
	var outboxB int
	if err := db.QueryRow(`SELECT count(*) FROM juhe_business.account_circuit_outbox
		WHERE circuit_scope_key=$1 AND dedupe_key LIKE 'incident:orphan-close-stale:%'`, scopeB).Scan(&outboxB); err != nil {
		t.Fatal(err)
	}
	if outboxB != 0 {
		t.Fatalf("对照行不应产生滞后结清 outbox 写: %d", outboxB)
	}
}
