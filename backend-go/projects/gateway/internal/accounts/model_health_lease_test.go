package accounts

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

type verificationLeaseEffects struct {
	*fakeTestEffects
	check func(context.Context, string, int64, ModelActivityPath) (bool, error)
}

func (e *verificationLeaseEffects) ModelRecoveryActive(ctx context.Context, id string, revision int64, path ModelActivityPath) (bool, error) {
	return e.check(ctx, id, revision, path)
}

// A first-use probe has a Redis lease before it has any PG health fact.
// No concurrent verification should enqueue a second request in that gap.
func TestVerifyModelHealthFirstUseLease(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env, _ := newVerificationTaskEnv(t, effects)
	env.exec(t, "UPDATE accounts SET dispatch_revision=9 WHERE id='acc-test-1'")
	exact := ModelActivityPath{Model: "gpt-4o-mini", Family: "chat_completions", Upstream: "gpt-4o-mini", Mode: "chat_json"}
	var checks atomic.Int32
	var down atomic.Bool
	env.store.SetTestDispatchEffects(&verificationLeaseEffects{effects, func(ctx context.Context, id string, revision int64, path ModelActivityPath) (bool, error) {
		if _, ok := ctx.Deadline(); !ok || id != "acc-test-1" || revision != 9 {
			t.Errorf("unexpected lease check: deadline=%v account=%s dispatch=%d", ok, id, revision)
		}
		checks.Add(1)
		if down.Load() {
			return false, errors.New("unavailable")
		}
		return path == exact, nil
	}})
	const route = "/__aisys__/api/accounts/acc-test-1/model-health/verify"
	const body = `{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`
	const parallel = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if code, response := env.do(t, http.MethodPost, route, body); code != http.StatusConflict || response["code"] != "verification_in_progress" || response["taskId"] != "" {
				t.Errorf("competing verification status=%d code=%v", code, response["code"])
			}
		}()
	}
	close(start)
	wg.Wait()
	if checks.Load() != parallel || len(effects.dispatchedIDs()) != 0 || env.count(t, "SELECT COUNT(*) FROM account_model_health_states") != 0 {
		t.Fatalf("checks=%d, dispatched=%d, expected no health fact", checks.Load(), len(effects.dispatchedIDs()))
	}
	down.Store(true)
	if code, response := env.do(t, http.MethodPost, route, body); code != http.StatusServiceUnavailable || response["message"] != "暂时无法确认模型验证状态，请稍后重试" || len(effects.dispatchedIDs()) != 0 {
		t.Fatalf("lease read error status=%d", code)
	}
	if code, _ := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/test", `{"model":"gpt-4o-mini","testEndpointMode":"chat_json"}`); code != http.StatusAccepted || checks.Load() != parallel+1 {
		t.Fatalf("ordinary diagnostic status=%d checks=%d", code, checks.Load())
	}
	down.Store(false)
	if code, _ := env.do(t, http.MethodPost, route, `{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_sse"}`); code != http.StatusAccepted {
		t.Fatalf("different path blocked: %d", code)
	}
}
