package acceptance

import (
	"net/http"
	"testing"
)

// TestMMAutoModelCoverage100 keeps each account within its 64-model limit.
// Exercise all 100 real first uses and then recover a non-default SSE path.
func TestMMAutoModelCoverage100(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	const perAccount = 50
	var models [2][]string
	specs := make([]fullchainAccountSpec, len(models))
	for i := range models {
		for j := 0; j < perAccount; j++ {
			model := "mm-auto-model-" + threeDigit(i*perAccount+j+1)
			f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
				"model": model, "scope": "global", "status": "active",
				"inputUsdPer1M": 0, "outputUsdPer1M": 0,
			}, wantStatus(http.StatusCreated))
			models[i] = append(models[i], model)
		}
		specs[i].extra = map[string]any{
			"supportedModels":  acceptanceExactModels(models[i]...),
			"healthCheckModel": models[i][0], "backgroundProbeEnabled": true,
			"concurrencyLimit": 8,
		}
	}
	r := f.newRoute("MM-auto-100", "normal", []fullchainGroupSpec{{accounts: specs}}, nil, nil)
	checkJSON := func(want string) {
		t.Helper()
		for i, id := range r.accountIDs {
			waitMMAC42Health(t, f, id, func(h map[string]any) bool {
				items, _ := h["items"].([]any)
				if len(items) != perAccount {
					return false
				}
				for _, model := range models[i] {
					if mmAC42PathStatus(h, model, "chat_json") != want {
						return false
					}
				}
				return true
			})
		}
	}
	checkJSON("unverified")
	for i, key := range r.upstreamKeys {
		if len(f.mock.callsByKey(key)) != 0 || f.mock.challengeCount(key, "") != 0 {
			t.Fatalf("source %d received traffic merely from account creation or inspection", i)
		}
	}

	// Interleave sources in each wave and stay below both account limits.
	const batch = 5
	type result struct {
		model  string
		status int
		err    error
	}
	for start := 0; start < perAccount; start += batch {
		results := make(chan result, batch*len(models))
		for _, group := range models {
			for _, model := range group[start : start+batch] {
				go func(model string) {
					resp, err := f.chatE(r.apiKey, chatBody(model, "first use of "+model))
					results <- result{model, resp.Status, err}
				}(model)
			}
		}
		for n := 0; n < batch*len(models); n++ {
			got := <-results
			if got.err != nil || got.status != http.StatusOK {
				t.Errorf("first request for %s: status=%d err=%v", got.model, got.status, got.err)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	checkJSON("normal")
	for i, key := range r.upstreamKeys {
		for _, model := range models[i] {
			if n := len(f.mock.protocolCallsByKeyModel(key, model)); n != 1 {
				t.Fatalf("source %d got %d calls for %s, want one", i, n, model)
			}
		}
		if len(f.mock.callsByKey(key)) != perAccount || f.mock.challengeCount(key, "") != 0 {
			t.Fatalf("source %d received extra traffic during first use", i)
		}
	}

	target, other := models[0][perAccount-1], models[1][perAccount-1]
	key, otherKey := r.upstreamKeys[0], r.upstreamKeys[1]
	// A previously successful JSON path may supply one cross-check. Hold
	// only the interrupted SSE path, so that cross-check can finish first.
	f.mock.setChallenge(key, fullchainHoldSSEChallenge)
	defer f.mock.releaseHold(key)
	mmAutoIsolate(t, f, r, 0, target)
	mmAutoWaitProbe(t, f, key, target)
	if resp := f.chatT(t, r.apiKey, chatBody(other, "other source during recovery")); resp.Status != http.StatusOK ||
		len(f.mock.protocolCallsByKeyModel(otherKey, other)) != 2 {
		t.Fatalf("independent source did not serve %s, status=%d", other, resp.Status)
	}
	f.mock.releaseHold(key)
	mmAutoResumeAfterProbe(t, f, r, 0, target)
	if n := f.mock.challengeCount(key, ""); n > 2 {
		t.Fatalf("expected one recovery and at most one cross-check, got %d probes", n)
	}
	checkJSON("normal")
	if f.mock.challengeCount(otherKey, "") != 0 || len(f.mock.callsByKey(otherKey)) != perAccount+1 {
		t.Fatal("recovery generated unrelated traffic on the other source")
	}
}
