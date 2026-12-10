package proberepo

// w7c mutation and helper arms: precheck skip-reason ordering, key mutation
// fences and insert paths, defer validation, and the passive scheduling math.

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

func TestW7CMarkPrecheckSkipReasonOrdering(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	ctx := context.Background()

	// Blank fence / unparseable fence / revision < 1 all fail validation
	// before any database access.
	for name, input := range map[string]accountquality.PrecheckMutationInput{
		"blank fence":     {AccountID: "acc-1", Reason: "r"},
		"bad fence":       {AccountID: "acc-1", Reason: "r", PrecheckStartedAt: "nope", ExpectedDispatchRevision: 1},
		"bad revision":    {AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText()},
		"missing account": {AccountID: "w7c-none", Reason: "r", PrecheckStartedAt: nowMillisText(), ExpectedDispatchRevision: 1, ExpectedStatus: "active"},
	} {
		result, err := h.store.MarkPrecheckTemporaryUnavailable(ctx, input)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.Updated || result.SkippedReason != "invalid_precheck_fence" && result.SkippedReason != "account_missing" {
			t.Fatalf("%s: %+v", name, result)
		}
	}

	// hard_unavailable dominates stale fences.
	h.exec(t, `UPDATE juhe_business.accounts SET status='disabled' WHERE id='acc-1'`)
	result, err := h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 99, ExpectedStatus: "disabled",
	})
	if err != nil || result.SkippedReason != "hard_unavailable" {
		t.Fatalf("disabled: %+v %v", result, err)
	}
	h.exec(t, `UPDATE juhe_business.accounts SET status='error' WHERE id='acc-1'`)
	result, _ = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 99, ExpectedStatus: "error",
	})
	if result.SkippedReason != "hard_unavailable" {
		t.Fatalf("error: %+v", result)
	}
	h.exec(t, `UPDATE juhe_business.accounts SET status='active' WHERE id='acc-1'`)

	// Garbage runtime timestamps surface invalid_runtime_state.
	h.exec(t, `UPDATE juhe_business.accounts SET last_health_success_at='garbage' WHERE id='acc-1'`)
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || result.SkippedReason != "invalid_runtime_state" {
		t.Fatalf("garbage health timestamp: %+v %v", result, err)
	}
	h.exec(t, `UPDATE juhe_business.accounts SET last_health_success_at=NULL, updated_at=$1 WHERE id='acc-1'`, plusMillis(60_000))
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || result.SkippedReason != "stale_account_updated" {
		t.Fatalf("newer update: %+v %v", result, err)
	}
	// updated_at newer but identical to last_used_at passes the guard.
	h.exec(t, `UPDATE juhe_business.accounts SET last_used_at = updated_at WHERE id='acc-1'`)
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil || !result.Updated {
		t.Fatalf("used-at exemption: %+v %v", result, err)
	}
}

// w7cPoolFence 与 TestW7CRecordKeySuccessArms / TestW7CRecordKeyFailureArms /
// TestW7CDeferAndHelperArms 已随账户多 key 退役删除（2026-12-10）：
// KeyMutationExpected 与 RecordKeySuccess/Failure/DeferKeyProbe 读写
// account_api_key_runtime_states（schema rev46 DROP），key 级冷却复测链整体
// 退役；precheck 账户级语义由上方 TestW7CMarkPrecheckSkipReasonOrdering 与
// TestMarkPrecheckTemporaryUnavailableFenceOrder 覆盖。
