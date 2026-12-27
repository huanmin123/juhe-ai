package acceptance

import (
	"net/http"
	"testing"
	"time"
)

// TestMMAC02FirstUseForegroundLimit verifies the shared four-slot foreground
// limit for concurrent first-use requests. The fifth request waits for a slot
// and is never dispatched while the first four upstream calls are held.
// Automatic recovery is deliberately outside this test.
func TestMMAC02FirstUseForegroundLimit(t *testing.T) {
	f := startFullchainFixture(t)
	models := []string{
		acceptanceModel,
		fullchainProbeModel,
		"mm-ac-02-model-c",
		"mm-ac-02-model-d",
		"mm-ac-02-model-e",
	}
	upstreamKey := fullchainUpstreamKey(t, "MMAC02")
	for _, model := range models[2:] {
		f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
			"model":          model,
			"scope":          "global",
			"status":         "active",
			"inputUsdPer1M":  0,
			"outputUsdPer1M": 0,
		}, wantStatus(http.StatusCreated))
	}
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))

	route := f.newRoute("MMAC02", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(models...),
				"healthCheckModel":       models[0],
				"backgroundProbeEnabled": false,
				"concurrencyLimit":       8,
			},
		}},
	}}, nil, nil)
	f.mock.setDefault(upstreamKey, fullchainHoldScenario)
	defer f.mock.releaseHold(upstreamKey)

	responses := make(chan fullchainChatResponse, len(models))
	for index, model := range models {
		go func(index int, model string) {
			responses <- f.chat(route.apiKey, chatBody(model, "MM-AC-02 first-use concurrent request"))
		}(index, model)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.mock.callsByKey(upstreamKey)) >= 4 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := len(f.mock.callsByKey(upstreamKey)); got != 4 {
		t.Fatalf("held first-use upstream calls=%d, want 4", got)
	}
	time.Sleep(250 * time.Millisecond)
	if got := len(f.mock.callsByKey(upstreamKey)); got != 4 {
		t.Fatalf("fifth first-use request breached foreground limit, calls=%d", got)
	}

	f.mock.releaseHold(upstreamKey)
	for range models {
		select {
		case response := <-responses:
			if response.Status != http.StatusOK {
				t.Fatalf("first-use response status=%d body=%s", response.Status, response.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("first-use request did not finish after releasing held upstream calls")
		}
	}
	if got := len(f.mock.callsByKey(upstreamKey)); got != 5 {
		t.Fatalf("completed first-use upstream calls=%d, want 5", got)
	}

	if calls := f.mock.challengeCount(upstreamKey, ""); calls != 0 {
		t.Fatalf("unexpected probe calls=%d", calls)
	}
	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("foreground limit scenario changed account status to %q", status)
	}
}
