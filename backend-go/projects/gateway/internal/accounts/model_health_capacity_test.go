package accounts

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestHealthVerificationCapacityPreflight(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env, _ := newVerificationTaskEnv(t, effects)
	const id = "acc-test-1"
	env.exec(t, "UPDATE accounts SET concurrency_limit = 1, rpm_limit = 2 WHERE id = ?", id)
	const path = "/__aisys__/api/accounts/acc-test-1/model-health/verify"
	const body = `{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`
	reader := &fakeAccountConcurrencyReader{currents: map[string]int{id: 1}}
	env.store.SetConcurrencyReader(reader)
	check := func(code string) {
		t.Helper()
		status, payload := env.do(t, http.MethodPost, path, body)
		if status != http.StatusTooManyRequests || payload["code"] != code || len(effects.dispatchedIDs()) > 0 {
			t.Fatalf("expected 429 %s without dispatch, got %d %v", code, status, payload)
		}
	}
	check("account_concurrency_limit")
	reader.currents[id] = 0
	reader.rpmStates = map[string]AccountRPMState{id: {Used: 2, ResetAtMs: env.store.now().Add(time.Minute).UnixMilli()}}
	check("account_rpm_limit")
	reader.rpmStates = nil
	limit, rpm, err := env.store.HealthVerificationLimits(context.Background(), id, 1)
	if err != nil || limit != 1 || rpm != 2 {
		t.Fatalf("limits=%d/%d err=%v", limit, rpm, err)
	}
	if _, _, err := env.store.HealthVerificationLimits(context.Background(), id, 2); err == nil {
		t.Fatal("stale configuration accepted")
	}
	env.exec(t, "UPDATE accounts SET cooldown_until = ? WHERE id = ?", isoMillis(env.store.now().Add(time.Minute)), id)
	check("account_cooldown")
	if _, _, err := env.store.HealthVerificationLimits(context.Background(), id, 1); err == nil {
		t.Fatal("cooldown must be rechecked after queueing")
	}
}
