package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

func TestV1FamilyLockSurvivesResponseRetry(t *testing.T) {
	loop := newV1TestLoop(t, &recordingFailureSink{})
	first := loop.newRequestCoordination()
	first.FamilyLockFamilyID, first.FamilyLockAccountID = "family", "first"
	first.SemanticRetryID = "round1"
	loop.rememberFamilyLock(first)
	loop.current.Accounts = []gatewaydispatch.AccountCandidate{
		{ID: "first", FamilyID: "family"}, {ID: "other", FamilyID: "other"}, {ID: "sibling", FamilyID: "family"},
	}
	if loop.settleResponseStreamServerRetry(context.Background(), gatewaydispatch.UpstreamDispatchResult{Account: loop.current.Accounts[0]}, inspectionRetryHandling(true)) {
		t.Fatal("同族兄弟仍可重试")
	}
	second := loop.newRequestCoordination()
	if second == first || second.SemanticRetryID != "" || second.FamilyLockFamilyID != "family" || second.FamilyLockAccountID != "first" {
		t.Fatalf("重派轮次未正确保留族锁：%q/%q semantic=%q", second.FamilyLockFamilyID, second.FamilyLockAccountID, second.SemanticRetryID)
	}
}

func TestV1FamilyLockBeforeFallback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		locked    bool
		wantCalls int
	}{
		{"locked", true, 0},
		{"unlocked", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			loop := newV1TestLoop(t, sink)
			audit := &chainLockHoldAudit{}
			loop.auditCapture = audit
			resolver := &w1vChainCandidatePipeline{resolve: []w1vResolveStep{{found: false}}}
			loop.c.preauth.Candidates = resolver
			loop.current.RoutePlanSnapshot.OrderedAllowedTargets = []string{"group_main", "group_backup"}
			account := gatewaydispatch.AccountCandidate{ID: "first", FamilyID: "family", FamilyLockEnabled: tc.locked}
			loop.current.Accounts = []gatewaydispatch.AccountCandidate{account}
			round := loop.newRequestCoordination()
			if tc.locked {
				round.FamilyLockFamilyID, round.FamilyLockAccountID = account.FamilyID, account.ID
			}
			loop.rememberFamilyLock(round)
			handling := gatewayresponse.UpstreamResponseHandlingResult{
				RetryUpstream: true, RetryReason: gatewayresponse.StreamServerRetryEmptyCompletion,
				ExcludeCurrentAccount: true, ErrorCode: gatewayresponse.UpstreamStreamEmptyCompletionCode,
			}
			if !loop.settleResponseStreamServerRetry(context.Background(), gatewaydispatch.UpstreamDispatchResult{Account: account}, handling) {
				t.Fatal("无候选时应结算")
			}
			if resolver.resolveCalls != tc.wantCalls || len(sink.inputs) != 1 || sink.inputs[0].StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("后备预检次数=%d 响应数=%d", resolver.resolveCalls, len(sink.inputs))
			}
			if tc.locked {
				hold := audit.payloadOf("family_lock_hold_dispatch_denied")
				if hold["familyId"] != account.FamilyID || hold["accountId"] != account.ID ||
					audit.payloadOf("gateway_client_handoff_transport")["retryReason"] != "family_lock_hold" {
					t.Fatalf("族锁未按首账户交接：%v", audit.labels)
				}
			}
		})
	}
}

func TestV1FamilyLockSpeedFirstReservation(t *testing.T) {
	for _, kind := range []string{"first_byte", "total_time"} {
		for _, tc := range []struct {
			name               string
			engaged, inherited bool
			want               string
		}{
			{"new_lock", true, false, "sibling"},
			{"prior_round", false, true, "sibling"},
			{"unlocked", false, false, "other"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				loop := totalDeadlineLoop(t, &speedFirstTotalTimeFake{degraded: map[string]bool{"slow": true}})
				store := &w1FakeConcurrencyStore{}
				loop.c.engine.Concurrency = store
				loop.current.Accounts = []gatewaydispatch.AccountCandidate{
					{ID: "slow", FamilyID: "family", FamilyLockEnabled: tc.engaged},
					{ID: "other", FamilyID: "other"},
					{ID: "sibling", FamilyID: "family"},
				}
				if tc.inherited {
					loop.familyLockFamilyID, loop.familyLockAccountID = "family", "first"
				}
				loop.beginSpeedFirstCycle()
				defer loop.releasePendingSpeedFirstReservation()
				ctx := context.Background()
				if kind == "first_byte" {
					coordinator := gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator()
					defer coordinator.ReleaseReservation()
					loop.onNormalRouteFirstByteDeadline(ctx, loop.current)(gatewaydispatch.FirstByteDeadlineDecisionInput{},
						loop.current.Accounts[0], gatewayrouting.NormalRouteAttemptFirstByteDeadline{EffectiveDeadlineMs: 8000}, coordinator)
				} else {
					loop.onNormalRouteTotalTimeDeadline(ctx, loop.current)(gatewaydispatch.TotalTimeDeadlineDecisionInput{ElapsedMs: 120500},
						loop.current.Accounts[0], 120000)
				}
				if len(store.acquired) != 1 || store.acquired[0] != tc.want {
					t.Fatalf("预占目标=%v，期望仅 %s", store.acquired, tc.want)
				}
			})
		}
	}
}

type familyRetryFailure struct {
	gatewaydispatch.FailureDispatcher
	committed bool
	cancel    context.CancelFunc
}

func (f familyRetryFailure) HandleFailedUpstreamResponse(_ context.Context, input gatewaydispatch.FailedUpstreamResponseInput) (gatewaydispatch.FailedUpstreamResponseResult, error) {
	_ = input.Response.Body.Close()
	if f.cancel != nil {
		f.cancel()
	}
	return gatewaydispatch.FailedUpstreamResponseResult{
		Action:      gatewaydispatch.FailedResponseActionSkipAccount,
		LastAttempt: &gatewaydispatch.UpstreamAttempt{AccountID: input.Account.ID, Status: input.Response.Status(), HasStatus: true, SemanticCommitted: f.committed},
	}, nil
}

// 串联首字切换、单目标预占、引擎重派和响应层换号。最后一个兄弟返回 500，
// 便于同时确认整族耗尽时的交接和后备组零命中。
func TestV1FamilyLockReservedTargetRetry(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		committed   bool
		wantSibling int32
	}{
		{"dispatch_failure", 500, false, 1},
		{"empty_200", 200, false, 1},
		{"non_replayable", 500, true, 0},
		{"account_lock", 500, false, 0},
		{"attempt_budget", 500, false, 0},
		{"cancelled", 500, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetHits, siblingHits, otherHits, released, refunded atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := http.StatusInternalServerError
				switch r.Header.Get("Authorization") {
				case "Bearer acc_target":
					targetHits.Add(1)
					status = tc.status
				case "Bearer sibling":
					siblingHits.Add(1)
				default:
					otherHits.Add(1)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sink := &recordingFailureSink{}
			loop := newV1TestLoop(t, sink)
			audit := &chainLockHoldAudit{}
			loop.auditCapture = audit
			loop.startedAt = time.Now().UnixMilli()
			budgets, err := newRequestBudgets(loop.traceID, loop.startedAt, gatewaypreauth.SystemClock{})
			if err != nil {
				t.Fatal(err)
			}
			loop.budgets = budgets
			loop.req = newEndpointGateRequest(t, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-test","stream":true}`)
			failure := familyRetryFailure{committed: tc.committed}
			wantResponses := 1
			if tc.name == "cancelled" {
				failure.cancel = cancel
				wantResponses = 0
			}
			engine := gatewaydispatch.NewEngine(newChainProviderDriver(), failure)
			engine.Degradation, engine.Suppression, engine.Locks = &disabledDegradation{}, &disabledSuppression{}, &w1FakeLocks{}
			switch tc.name {
			case "account_lock":
				engine.Locks = &chainLockHoldLocks{states: map[string]gatewaydispatch.AccountLockStateView{
					"acc_target": {BlocksCrossAccount: true},
				}}
			case "attempt_budget":
				engine.Config.RequestRealAttemptLimit = 1
			}
			engine.Concurrency, engine.Affinity = &w1FakeConcurrencyStore{}, newLocalSessionAffinity()
			engine.KeyModelStore = gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(nil)
			loop.c.engine = engine
			resolver := &w1vChainCandidatePipeline{resolve: []w1vResolveStep{{found: false}}}
			loop.c.preauth.Candidates = resolver
			loop.current.RoutePlanSnapshot.OrderedAllowedTargets = []string{"group_main", "group_backup"}
			loop.current.RequestLane = "text"
			loop.current.ActiveGatewaySettings.TextFirstResponseTimeoutSeconds = 30
			loop.current.ActiveGatewaySettings.TextUncommittedAttemptMaxLifetimeSeconds = 60
			for _, id := range []string{"slow", "other", "acc_target", "sibling"} {
				family := "family"
				if id == "other" {
					family = "other"
				}
				loop.current.Accounts = append(loop.current.Accounts, gatewaydispatch.AccountCandidate{
					ID: id, Name: id, FamilyID: family, FamilyLockEnabled: true, ConcurrencyLimit: 20,
					VendorCode: "gpt", ProtocolCode: "openai", Status: "active", SupportedModels: []string{"gpt-test"}, APIKey: id, BaseURL: server.URL + "/v1",
				})
			}
			loop.familyLockFamilyID, loop.familyLockAccountID = "family", "slow"
			reservation := newCutoverReservationForReleaseTest(t, &released, &refunded)
			view := speedFirstReservationViewOf(reservation)
			loop.recordAttachedSpeedFirstReservation(view, reservation)
			if loop.settleDispatchError(ctx, &gatewaydispatch.NormalRouteFirstByteCutoverError{AccountID: "slow", CutoverReservation: view}) {
				t.Fatal("应先重派预占目标")
			}
			if tc.status == http.StatusOK {
				// 只替代响应解码器的空完成裁决，派发仍走真实引擎与回环 HTTP。
				round := loop.newRequestCoordination()
				result, err := engine.FetchFirstAvailableUpstream(ctx, gatewaydispatch.FetchFirstAvailableUpstreamArgs{
					Req: loop.req, Accounts: loop.dispatchAccountsForRound(), Settings: loop.current.ActiveGatewaySettings, UsageContext: loop.current.UsageContext,
					RequestCoordination: round, PreAcquiredConcurrency: speedFirstReservationHandleOf(loop.speedFirstCutoverReservation),
				})
				loop.speedFirstCutoverReservation = nil
				releaseUnconsumedCutoverReservation(reservation)
				if err != nil {
					t.Fatal(err)
				}
				_ = result.Response.Body.Close()
				result.ReleaseConcurrency()
				loop.rememberFamilyLock(round)
				if loop.settleResponseStreamServerRetry(ctx, result, gatewayresponse.UpstreamResponseHandlingResult{
					RetryUpstream: true, RetryReason: gatewayresponse.StreamServerRetryEmptyCompletion, ExcludeCurrentAccount: true,
					ErrorCode: gatewayresponse.UpstreamStreamEmptyCompletionCode,
				}) {
					t.Fatal("空完成后仍有同族候选")
				}
			}
			loop.run(ctx)
			if targetHits.Load() != 1 || siblingHits.Load() != tc.wantSibling || otherHits.Load() != 0 || resolver.resolveCalls != 0 ||
				released.Load() != 1 || refunded.Load() != 0 || len(sink.inputs) != wantResponses {
				t.Fatalf("target=%d sibling=%d other=%d fallback=%d released=%d refunded=%d responses=%d", targetHits.Load(), siblingHits.Load(), otherHits.Load(), resolver.resolveCalls, released.Load(), refunded.Load(), len(sink.inputs))
			}
			switch tc.name {
			case "account_lock":
				if !audit.has("account_lock_hold_dispatch_denied") {
					t.Fatal("账户锁应优先于预占目标重试")
				}
			case "attempt_budget":
				if sink.inputs[0].Audit.ErrorCode != "gateway_request_attempt_limit_exhausted" {
					t.Fatalf("预算终态被覆盖：%s", sink.inputs[0].Audit.ErrorCode)
				}
			case "cancelled":
				if loop.res.HeadersSent() {
					t.Fatal("客户端取消后仍发送响应")
				}
			default:
				if audit.payloadOf("family_lock_hold_dispatch_denied")["accountId"] != "slow" {
					t.Fatal("族锁首账户应为 slow")
				}
			}
		})
	}
}

func TestV1FamilyLockTerminalPrecedence(t *testing.T) {
	newLockedLoop := func(t *testing.T, sink *recordingFailureSink) *v1DispatchLoop {
		loop := newV1TestLoop(t, sink)
		loop.familyLockFamilyID, loop.familyLockAccountID = "family", "first"
		loop.current.RoutePlanSnapshot.OrderedAllowedTargets = []string{"group_main", "group_backup"}
		return loop
	}
	t.Run("account_lock", func(t *testing.T) {
		sink := &recordingFailureSink{}
		loop := newLockedLoop(t, sink)
		loop.exhaustedAccounts = map[string]struct{}{"first": {}}
		loop.c.engine = &gatewaydispatch.Engine{Locks: &chainLockHoldLocks{states: map[string]gatewaydispatch.AccountLockStateView{
			"first": {BlocksCrossAccount: true},
		}}}
		status, err := loop.switchToFallbackGroup(context.Background(), "upstream_accounts_exhausted")
		if err != nil || status != v1FallbackLockHold || len(sink.inputs) != 0 {
			t.Fatalf("账户锁应先于族锁：%s %v", status, err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		sink := &recordingFailureSink{}
		loop := newLockedLoop(t, sink)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		status, err := loop.switchToFallbackGroup(ctx, "upstream_accounts_exhausted")
		if err != nil || status != v1FallbackCompleted || len(sink.inputs) != 0 || loop.res.HeadersSent() {
			t.Fatalf("客户端取消不再交接：%s %v", status, err)
		}
	})
	t.Run("attempt_budget", func(t *testing.T) {
		sink := &recordingFailureSink{}
		loop := newLockedLoop(t, sink)
		if !loop.settleDispatchError(context.Background(), &gatewaydispatch.UpstreamAttemptError{AttemptBudgetExhausted: true}) ||
			len(sink.inputs) != 1 || sink.inputs[0].Audit.ErrorCode != "gateway_request_attempt_limit_exhausted" {
			t.Fatal("请求预算终态不得变为族锁交接")
		}
	})
}
