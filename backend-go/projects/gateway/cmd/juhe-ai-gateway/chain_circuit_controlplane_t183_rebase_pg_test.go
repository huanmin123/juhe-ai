package main

// T183 / BUG-0359 P2 补强（2026-11-28）：rebase 与真实 PG CAS 的组合链路、
// persistWithRetry applied 后 Restore 前崩溃的自愈显式用例（BUG-0359 档案
// §验证记录"未覆盖"与回归矩阵第 5 条）。既有 TestBug0359* 均为 mock 控制面，
// 冲突载荷与 ledger/世代栅栏的真实 PG 行为未被组合覆盖；本文件用生产装配
// 链（chainCircuitControlPlaneDB 适配器 + circuitcontrolplane.Store +
// pgtestkit 隔离库 + 与生产同构的最小控制面契约 DDL）钉住：
//
//  1. 真实 PG 墓碑（gen 20 / DR 13 / ledger 1）→ Bridge persistWithRetry 以
//     gen 1 观察真实冲突（generation 栅栏）→ 按墓碑 +1 rebase（gen 21、
//     expected ledger 取冲突回填）→ 真实 CAS applied → 新世代 Restore 回运行态。
//  2. CAS applied 后、Restore 前崩溃（Restore 注入一次性失败，模拟进程崩溃
//     丢失写回）：控制面已落 gen 21、运行态仍空 → 下一轮（新 Bridge，模拟
//     进程重启缓存清零）以更新观察 gen 1 再冲突 → rebase gen 22 → applied →
//     Restore 成功——自愈且不丢新观察（行 transition 为第二轮观察）。
//
// JUHE_AI_TEST_EXTERNAL=1 授权门控（pgtestkit），日常回归默认跳过。

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/circuit_control_plane"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func strPtrT183(value string) *string { return &value }

func int64PtrT183(value int64) *int64 { return &value }

// t183 契约 DDL：与 circuit_control_plane 测试基建（wkPGStoreAccountsDDL /
// w9eCPPIncidentsDDL / w9eCPPOutboxDDL）同构的最小控制面契约面——生产
// accounts 行的 NOT NULL 面远宽于本用例所需，按 pgkit 约定不复刻无关列与
// CHECK/FK；三表列集与生产 maintenance DDL 一致（outbox 复合 UNIQUE 已含）。
const t183AccountsDDL = `CREATE TABLE IF NOT EXISTS juhe_business.accounts (
 id TEXT PRIMARY KEY, dispatch_revision BIGINT NOT NULL DEFAULT 1,
 circuit_projection_revision BIGINT NOT NULL DEFAULT 0, deleted_at TEXT)`

const t183IncidentsDDL = `CREATE TABLE IF NOT EXISTS juhe_business.account_circuit_incidents (
 circuit_scope_key TEXT PRIMARY KEY, account_id TEXT NOT NULL, account_runtime_key TEXT NOT NULL, scope_kind TEXT NOT NULL,
 key_fingerprint TEXT, protocol_code TEXT, request_lane TEXT, model_family TEXT, client_model TEXT, capability_hash TEXT,
 credential_source_account_id TEXT, client_endpoint_family TEXT, final_upstream_model TEXT, upstream_endpoint_mode TEXT, incident_id TEXT NOT NULL,
 parent_incident_id TEXT, child_incident_ids_json TEXT NOT NULL, caused_by_terminal_outcome_id TEXT, state TEXT NOT NULL,
 failure_scope TEXT, generation BIGINT NOT NULL, dispatch_revision BIGINT NOT NULL, ledger_revision BIGINT NOT NULL,
 projected_ledger_revision BIGINT NOT NULL, transition_id TEXT NOT NULL, cooldown_observation_generation BIGINT NOT NULL,
 open_until_ms BIGINT, next_transition_at_ms BIGINT, lease_id TEXT, lease_purpose TEXT, lease_owner_run_id TEXT,
 lease_until_ms BIGINT, attempt_started_at_ms BIGINT, attempt_hard_deadline_ms BIGINT, upstream_attempt_observed INTEGER NOT NULL,
 backoff_level BIGINT NOT NULL, consecutive_failures BIGINT NOT NULL, confirmation_failures_required BIGINT NOT NULL,
 confirmation_failure_evidence_keys_json TEXT NOT NULL, recovering_successes BIGINT NOT NULL, last_failure_class TEXT,
 retained_until_ms BIGINT, created_at_ms BIGINT NOT NULL, updated_at_ms BIGINT NOT NULL)`

const t183OutboxDDL = `CREATE TABLE IF NOT EXISTS juhe_business.account_circuit_outbox (
 event_id TEXT PRIMARY KEY, projection_key TEXT NOT NULL, dedupe_key TEXT NOT NULL, event_type TEXT NOT NULL,
 account_id TEXT NOT NULL, account_runtime_key TEXT NOT NULL, circuit_scope_key TEXT, incident_id TEXT, transition_id TEXT NOT NULL,
 dispatch_revision BIGINT NOT NULL, generation BIGINT, ledger_revision BIGINT, status TEXT NOT NULL, available_at_ms BIGINT NOT NULL,
 claim_token TEXT, claimed_by TEXT, claim_until_ms BIGINT, attempt_count BIGINT NOT NULL, last_error_class TEXT,
 acknowledged_at_ms BIGINT, created_at_ms BIGINT NOT NULL, updated_at_ms BIGINT NOT NULL,
 UNIQUE (projection_key, dedupe_key))`

// t183OpenCircuitControlPlane 打开 pgtestkit 隔离库（最小控制面契约 DDL）并
// 构建生产控制面 Store 与组合根适配器。
func t183OpenCircuitControlPlane(t *testing.T) (*sql.DB, *circuitcontrolplane.Store, chainCircuitControlPlaneDB) {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		for _, ddl := range []string{
			`CREATE SCHEMA IF NOT EXISTS juhe_business`,
			t183AccountsDDL,
			t183IncidentsDDL,
			t183OutboxDDL,
		} {
			if _, err := db.ExecContext(ctx, ddl); err != nil {
				return err
			}
		}
		return nil
	})
	store, err := circuitcontrolplane.New(db, "juhe_business", circuitcontrolplane.OwnerGate{
		Confirmed: true, SchemaReady: true, NodeWriterStopped: true,
	})
	if err != nil {
		t.Fatalf("打开控制面 store: %v", err)
	}
	return db, store, chainCircuitControlPlaneDB{store: store}
}

// t183RebaseRuntimeStore 包装内存运行态：Restore 可注入一次性失败，模拟
// 「CAS applied 后、Restore 写回前进程崩溃」——控制面已落数、运行态未落。
type t183RebaseRuntimeStore struct {
	*gatewaycircuit.MemoryStore
	mu           sync.Mutex
	failRestores int
}

func (s *t183RebaseRuntimeStore) Restore(ctx context.Context, state gatewaycircuit.State, nowMs *int64) (gatewaycircuit.MutationResult, error) {
	s.mu.Lock()
	if s.failRestores > 0 {
		s.failRestores--
		s.mu.Unlock()
		return gatewaycircuit.MutationResult{}, errors.New("t183: applied 后 Restore 前进程崩溃（注入）")
	}
	s.mu.Unlock()
	return s.MemoryStore.Restore(ctx, state, nowMs)
}

func t183NewRebaseBridge(t *testing.T, runtime gatewaycircuit.Store, db chainCircuitControlPlaneDB) *gatewaycircuit.Bridge {
	t.Helper()
	options := gatewaycircuit.BridgeOptions{
		Store:        runtime,
		DB:           db,
		RetryDelayMs: 1,
		Now:          func() int64 { return 1000 },
		Sleep:        func(context.Context, time.Duration) error { return nil },
		NewTimer: func(time.Duration) (<-chan struct{}, func()) {
			done := make(chan struct{})
			return done, func() {}
		},
	}
	bridge, err := gatewaycircuit.NewBridge(options)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	t.Cleanup(bridge.Close)
	return bridge
}

func t183RebaseScope(runtimeKey string) gatewaycircuit.Scope {
	return gatewaycircuit.Scope{Kind: gatewaycircuit.ScopeKindAccount, AccountRuntimeKey: runtimeKey}
}

func t183SeedTombstoneRow(t *testing.T, db *sql.DB, runtimeKey string) {
	t.Helper()
	accountID := gatewaycircuit.RuntimeAccountIDFromKey(runtimeKey)
	if _, err := db.Exec(`INSERT INTO juhe_business.accounts (id, dispatch_revision) VALUES ($1, 13)`, accountID); err != nil {
		t.Fatalf("种子账户行: %v", err)
	}
}

func t183QueryIncidentRow(t *testing.T, db *sql.DB, scopeKey string) (state string, generation, dispatchRevision, ledgerRevision int64, transitionID string) {
	t.Helper()
	if err := db.QueryRow(`SELECT state, generation, dispatch_revision, ledger_revision, transition_id
		FROM juhe_business.account_circuit_incidents WHERE circuit_scope_key=$1`, scopeKey).
		Scan(&state, &generation, &dispatchRevision, &ledgerRevision, &transitionID); err != nil {
		t.Fatalf("读取 incident 行: %v", err)
	}
	return
}

// TestT183RebaseWithRealPostgresCAS 钉住组合链路：真实 PG 墓碑冲突 → rebase
// gen+1 → 真实 CAS applied → 新世代写回运行态。
func TestT183RebaseWithRealPostgresCAS(t *testing.T) {
	ctx := context.Background()
	db, _, adapter := t183OpenCircuitControlPlane(t)
	scope := t183RebaseScope("acc-t183-rebase")
	scopeKey := gatewaycircuit.MustScopeKey(scope)
	t183SeedTombstoneRow(t, db, scope.AccountRuntimeKey)

	// 真实 PG 墓碑：CLOSED gen 20 / DR 13（与账户行同代，触发世代栅栏而非
	// stale 臂）/ ledger 由插入臂落 1。
	tombstone := gatewaycircuit.ClosedState(scope, "13", 20, "t-t183-tombstone", 1000)
	result, err := adapter.CompareAndSetIncident(ctx, gatewaycircuit.CompareAndSetIncidentInput{
		AccountID:                       gatewaycircuit.RuntimeAccountIDFromKey(scope.AccountRuntimeKey),
		AccountRuntimeKey:               scope.AccountRuntimeKey,
		CircuitScopeKey:                 scopeKey,
		ScopeKind:                       scope.Kind,
		IncidentID:                      "incident-t183",
		ChildIncidentIDs:                []string{},
		ConfirmationFailuresRequired:    int64PtrT183(1),
		ConfirmationFailureEvidenceKeys: []string{},
		RetainedUntilMs:                 int64PtrT183(900_000),
		State:                           tombstone.Phase,
		Generation:                      tombstone.Generation,
		DispatchRevision:                13,
		TransitionID:                    tombstone.TransitionID,
		StateUpdatedAtMs:                int64PtrT183(1000),
	})
	if err != nil || result.Status != gatewaycircuit.CASApplied {
		t.Fatalf("播种墓碑: %s %v", result.Status, err)
	}

	runtime, err := gatewaycircuit.NewMemoryStore(gatewaycircuit.MemoryStoreOptions{
		Capacity: 100, Now: func() int64 { return 0 }, Random: func() float64 { return 0.5 },
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := t183NewRebaseBridge(t, runtime, adapter)

	// 运行态条目丢失后的新观察：gen 1、时间晚于墓碑（BUG-0359 形态）。
	observed := gatewaycircuit.ClosedState(scope, "13", 1, "t-t183-round1", 2000)
	observed.Phase = gatewaycircuit.PhaseSuspect
	observed.FailureReason = strPtrT183("transport_failure")
	if err := bridge.PersistWithRetryForTest(ctx, scope, observed); err != nil {
		t.Fatalf("persistWithRetry: %v", err)
	}
	state, generation, dispatchRevision, ledgerRevision, transitionID := t183QueryIncidentRow(t, db, scopeKey)
	if state != "SUSPECT" || generation != 21 || dispatchRevision != 13 || ledgerRevision != 2 {
		t.Fatalf("rebase 后行 = %s gen %d dr %d ledger %d, want SUSPECT/21/13/2", state, generation, dispatchRevision, ledgerRevision)
	}
	if transitionID != "t-t183-round1" {
		t.Fatalf("transition = %s, want 本次观察的 t-t183-round1", transitionID)
	}
	runtimeState, err := runtime.Get(ctx, scope, int64PtrT183(3000))
	if err != nil {
		t.Fatal(err)
	}
	if runtimeState.Generation != 21 || runtimeState.Phase != gatewaycircuit.PhaseSuspect {
		t.Fatalf("运行态应落在 rebase 世代 21: gen %d phase %s", runtimeState.Generation, runtimeState.Phase)
	}
}

// TestT183PersistCrashBeforeRestoreSelfHeals 钉住「applied 后 Restore 前崩溃」：
// 第一轮 CAS applied 但 Restore 注入失败（崩溃丢失写回）→ 第二轮（新 Bridge
// 模拟进程重启）真实冲突再 rebase → applied → Restore 成功，控制面与运行态
// 收敛到新世代且保留第二轮观察。
func TestT183PersistCrashBeforeRestoreSelfHeals(t *testing.T) {
	ctx := context.Background()
	db, _, adapter := t183OpenCircuitControlPlane(t)
	scope := t183RebaseScope("acc-t183-crash")
	scopeKey := gatewaycircuit.MustScopeKey(scope)
	t183SeedTombstoneRow(t, db, scope.AccountRuntimeKey)

	tombstone := gatewaycircuit.ClosedState(scope, "13", 20, "t-t183-crash-tombstone", 1000)
	if result, err := adapter.CompareAndSetIncident(ctx, gatewaycircuit.CompareAndSetIncidentInput{
		AccountID:                       gatewaycircuit.RuntimeAccountIDFromKey(scope.AccountRuntimeKey),
		AccountRuntimeKey:               scope.AccountRuntimeKey,
		CircuitScopeKey:                 scopeKey,
		ScopeKind:                       scope.Kind,
		IncidentID:                      "incident-t183-crash",
		ChildIncidentIDs:                []string{},
		ConfirmationFailuresRequired:    int64PtrT183(1),
		ConfirmationFailureEvidenceKeys: []string{},
		RetainedUntilMs:                 int64PtrT183(900_000),
		State:                           tombstone.Phase,
		Generation:                      tombstone.Generation,
		DispatchRevision:                13,
		TransitionID:                    tombstone.TransitionID,
		StateUpdatedAtMs:                int64PtrT183(1000),
	}); err != nil || result.Status != gatewaycircuit.CASApplied {
		t.Fatalf("播种墓碑: %s %v", result.Status, err)
	}

	runtime := &t183RebaseRuntimeStore{}
	inner, err := gatewaycircuit.NewMemoryStore(gatewaycircuit.MemoryStoreOptions{
		Capacity: 100, Now: func() int64 { return 0 }, Random: func() float64 { return 0.5 },
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.MemoryStore = inner
	runtime.failRestores = 1

	bridge := t183NewRebaseBridge(t, runtime, adapter)
	observed := gatewaycircuit.ClosedState(scope, "13", 1, "t-t183-crash-r1", 2000)
	observed.Phase = gatewaycircuit.PhaseSuspect
	restoreErr := bridge.PersistWithRetryForTest(ctx, scope, observed)
	if restoreErr == nil {
		t.Fatal("崩溃注入下第一轮必须失败（CAS applied 但运行态写回丢失）")
	}
	crashState, generation, _, ledgerRevision, transitionID := t183QueryIncidentRow(t, db, scopeKey)
	if crashState != "SUSPECT" {
		t.Fatalf("崩溃前控制面行 = %s, want SUSPECT", crashState)
	}
	if generation != 21 || ledgerRevision != 2 || transitionID != "t-t183-crash-r1" {
		t.Fatalf("崩溃后控制面应已落 rebase 行: gen %d ledger %d tid %s", generation, ledgerRevision, transitionID)
	}
	if runtimeState, err := runtime.Get(ctx, scope, int64PtrT183(2500)); err != nil || runtimeState.Generation != 0 {
		t.Fatalf("崩溃后运行态应仍为空: gen %d err %v", runtimeState.Generation, err)
	}

	// 下一轮（进程重启：新 Bridge 缓存清零），更新观察 gen 1 必须自愈。
	restartBridge := t183NewRebaseBridge(t, runtime, adapter)
	newObservation := gatewaycircuit.ClosedState(scope, "13", 1, "t-t183-crash-r2", 3000)
	newObservation.Phase = gatewaycircuit.PhaseSuspect
	if err := restartBridge.PersistWithRetryForTest(ctx, scope, newObservation); err != nil {
		t.Fatalf("下一轮 persistWithRetry 应自愈: %v", err)
	}
	state, generation, _, ledgerRevision, transitionID := t183QueryIncidentRow(t, db, scopeKey)
	if state != "SUSPECT" || generation != 22 || ledgerRevision != 3 || transitionID != "t-t183-crash-r2" {
		t.Fatalf("自愈后行 = %s gen %d ledger %d tid %s, want SUSPECT/22/3/t-t183-crash-r2", state, generation, ledgerRevision, transitionID)
	}
	runtimeState, err := runtime.Get(ctx, scope, int64PtrT183(3500))
	if err != nil {
		t.Fatal(err)
	}
	if runtimeState.Generation != 22 {
		t.Fatalf("自愈后运行态 gen = %d, want 22", runtimeState.Generation)
	}
}
