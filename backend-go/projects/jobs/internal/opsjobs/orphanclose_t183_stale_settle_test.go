package opsjobs

// t183_stale_settle 用例（BUG-0359 P2 第三类清理臂，2026-11-28）：非 CLOSED
// 活动行 dispatch_revision 落后账户当前世代超过阈值时，按账户当前 DR rebase
// 结清为 CLOSED；阈值内维持既有 staleSkipped 终态语义。全部内存 mock，不触
// PG；真实 PG 组合见 circuitstore 包 t183 外部用例。

import (
	"context"
	"testing"
)

// TestT183OrphanCloseSettlesStaleDispatchBeyondThreshold 钉住滞后结清主链：
// 正常结清 CAS stale（账户当前 DR=9，行 DR=5，lag=4>2）→ rebase DR=9 二次
// CAS applied → StaleSettled=1；结清行事实照抄、retainedUntil=now+retention、
// transition 加 orphan-close-stale 前缀、expected 取行 ledger revision。
func TestT183OrphanCloseSettlesStaleDispatchBeyondThreshold(t *testing.T) {
	scopeKey := accountScopeKeyForTest(t)
	row := orphanTestRow(scopeKey, 1000, 3) // DispatchRevision=5, LedgerRevision=3
	store := &stubRuntimeStore{states: map[string]CircuitState{}}
	cas := &scriptedCAS{script: []IncidentCASResult{
		{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 9},
		{Status: IncidentCASApplied},
	}}
	closer := mustOrphanCloser(t, store, cas, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err := closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSettled != 1 || result.StaleSkipped != 0 || len(cas.input) != 2 {
		t.Fatalf("超阈值 stale 应结清: %+v CAS=%d", result, len(cas.input))
	}
	settle := cas.input[1]
	if settle.Incident.State != "CLOSED" {
		t.Fatalf("结清必须 CLOSED: %s", settle.Incident.State)
	}
	if settle.Incident.DispatchRevision != 9 {
		t.Fatalf("结清必须 rebase 到账户当前 DR=9: %d", settle.Incident.DispatchRevision)
	}
	if settle.Incident.TransitionID != "orphan-close-stale:tr-"+scopeKey {
		t.Fatalf("transitionID 应加 orphan-close-stale 前缀: %s", settle.Incident.TransitionID)
	}
	if settle.ExpectedLedgerRevision == nil || *settle.ExpectedLedgerRevision != 3 {
		t.Fatalf("expected 应取行 revision=3: %+v", settle.ExpectedLedgerRevision)
	}
	if settle.Incident.RetainedUntilMS == nil || *settle.Incident.RetainedUntilMS != 1_000_000+DefaultIncidentClosedRetentionMS {
		t.Fatalf("retainedUntil 应为 now+retention: %+v", settle.Incident.RetainedUntilMS)
	}
	if settle.Incident.Generation != 1 || settle.Incident.LastFailureClass == nil ||
		*settle.Incident.LastFailureClass != FailureClassConnectFailed {
		t.Fatalf("行事实应照抄: %+v", settle.Incident)
	}
}

// TestT183OrphanCloseStaleWithinThresholdStaysSkipped 钉住阈值守卫：lag=2 与
// currentDispatch=0（账户行缺失形状）都不结清，回退 StaleSkipped。
func TestT183OrphanCloseStaleWithinThresholdStaysSkipped(t *testing.T) {
	scopeKey := accountScopeKeyForTest(t)
	row := orphanTestRow(scopeKey, 1000, 3)
	store := &stubRuntimeStore{states: map[string]CircuitState{}}

	lagTwo := &scriptedCAS{script: []IncidentCASResult{{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 7}}}
	closer := mustOrphanCloser(t, store, lagTwo, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err := closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSkipped != 1 || result.StaleSettled != 0 || len(lagTwo.input) != 1 {
		t.Fatalf("lag=2 不得结清: %+v CAS=%d", result, len(lagTwo.input))
	}

	noAccount := &scriptedCAS{script: []IncidentCASResult{{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 0}}}
	closer = mustOrphanCloser(t, store, noAccount, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err = closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSkipped != 1 || len(noAccount.input) != 1 {
		t.Fatalf("currentDispatch=0 不得结清: %+v CAS=%d", result, len(noAccount.input))
	}
}

// reopenAfterFirstGet 模拟「Get 缺键 → CAS stale → 结清前复查」窗口内运行态
// 被 gateway 复开：第一次 Get 返回缺键（放行到 CAS），此后返回在途运行态。
type reopenAfterFirstGet struct {
	CircuitStore
	calls int
}

func (s *reopenAfterFirstGet) Get(_ context.Context, scope CircuitScope, _ int64) (CircuitState, error) {
	s.calls++
	if s.calls == 1 {
		return closedAccountCircuitState(scope, "", 0, "", 0), nil
	}
	scopeKey, err := AccountCircuitScopeKey(scope)
	if err != nil {
		return CircuitState{}, err
	}
	return projectionTestState(scopeKey, "SUSPECT", 1000), nil
}

// TestT183OrphanCloseStaleSettleAbortsWhenRuntimeReopened 钉住结清前复查：
// 结清窗口内运行态被复开时放弃结清（SkippedReopened），不写第二次 CAS。
func TestT183OrphanCloseStaleSettleAbortsWhenRuntimeReopened(t *testing.T) {
	scopeKey := accountScopeKeyForTest(t)
	row := orphanTestRow(scopeKey, 1000, 3)
	store := &reopenAfterFirstGet{}
	cas := &scriptedCAS{script: []IncidentCASResult{{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 9}}}
	closer := mustOrphanCloser(t, store, cas, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err := closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedReopened != 1 || len(cas.input) != 1 {
		t.Fatalf("运行态复开应放弃结清: %+v CAS=%d", result, len(cas.input))
	}
}

// TestT183OrphanCloseStaleSettleConflictArms 钉住结清 CAS 冲突臂：冲突行已被
// 以当前世代写回（复活/推进）→ 放弃结清；冲突行仍是旧 DR → 回填 expected 重试
// 至 applied；重试又 stale（账户行再推进）→ 回退 StaleSkipped。
func TestT183OrphanCloseStaleSettleConflictArms(t *testing.T) {
	scopeKey := accountScopeKeyForTest(t)
	row := orphanTestRow(scopeKey, 1000, 3)
	store := &stubRuntimeStore{states: map[string]CircuitState{}}

	caughtUp := &scriptedCAS{script: []IncidentCASResult{
		{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 9},
		{Status: IncidentCASConflict, Incident: &IncidentCASRow{DispatchRevision: 9, LedgerRevision: 7}},
	}}
	closer := mustOrphanCloser(t, store, caughtUp, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err := closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSkipped != 1 || len(caughtUp.input) != 2 {
		t.Fatalf("行已被当前世代写回应放弃结清: %+v CAS=%d", result, len(caughtUp.input))
	}

	retry := &scriptedCAS{script: []IncidentCASResult{
		{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 9},
		{Status: IncidentCASConflict, Incident: &IncidentCASRow{DispatchRevision: 5, LedgerRevision: 7}},
		{Status: IncidentCASApplied},
	}}
	closer = mustOrphanCloser(t, store, retry, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err = closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSettled != 1 || len(retry.input) != 3 {
		t.Fatalf("冲突应回填重试至成功: %+v CAS=%d", result, len(retry.input))
	}
	if *retry.input[2].ExpectedLedgerRevision != 7 {
		t.Fatalf("重试应携带回填 expected=7: %v", *retry.input[2].ExpectedLedgerRevision)
	}

	staleAgain := &scriptedCAS{script: []IncidentCASResult{
		{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 9},
		{Status: IncidentCASStaleDispatchRevision, CurrentDispatchRevision: 10},
	}}
	closer = mustOrphanCloser(t, store, staleAgain, &fakeActiveLister{rows: []IncidentCASRow{row}})
	result, err = closer.Sweep(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.StaleSkipped != 1 || len(staleAgain.input) != 2 {
		t.Fatalf("rebase 后仍 stale 应回退终态丢弃: %+v CAS=%d", result, len(staleAgain.input))
	}
}
