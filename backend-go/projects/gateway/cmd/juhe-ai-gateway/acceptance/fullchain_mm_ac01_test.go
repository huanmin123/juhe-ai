package acceptance

import (
	"net/http"
	"testing"
)

// TestMMAC01CreateAndFirstUseDoNotProbe verifies that account creation with
// multiple supported models makes no upstream call and that the first real
// request observes only its requested model. Automatic recovery is deliberately
// outside this test.
func TestMMAC01CreateAndFirstUseDoNotProbe(t *testing.T) {
	f := startFullchainFixture(t)
	const (
		modelA = acceptanceModel
		modelB = fullchainProbeModel
		modelC = "mm-ac-01-first-use"
	)
	upstreamKey := fullchainUpstreamKey(t, "MMAC01")
	f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
		"model":          modelC,
		"scope":          "global",
		"status":         "active",
		"inputUsdPer1M":  0,
		"outputUsdPer1M": 0,
	}, wantStatus(http.StatusCreated))

	route := f.newRoute("MMAC01", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(modelA, modelB, modelC),
				"healthCheckModel":       modelA,
				"backgroundProbeEnabled": true,
			},
		}},
	}}, nil, nil)

	f.patchAccount(route.accountIDs[0], map[string]any{"name": "MMAC01-save"})
	for _, model := range []string{modelA, modelB, modelC} {
		if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, model)); got != 0 {
			t.Fatalf("account creation dispatched %s %d times", model, got)
		}
	}

	firstUse := f.chat(route.apiKey, chatBody(modelC, "MM-AC-01 controlled first use"))
	if firstUse.Status != http.StatusOK {
		t.Fatalf("first-use request status=%d body=%s", firstUse.Status, firstUse.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)); got != 0 {
		t.Fatalf("unrequested A calls=%d, want 0", got)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelB)); got != 0 {
		t.Fatalf("unrequested B calls=%d, want 0", got)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelC)); got != 1 {
		t.Fatalf("first-use C calls=%d, want 1", got)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_json") == "unverified" &&
			mmAC42PathStatus(health, modelB, "chat_json") == "unverified" &&
			mmAC42PathStatus(health, modelC, "chat_json") == "normal"
	})

	if calls := f.mock.challengeCount(upstreamKey, ""); calls != 0 {
		t.Fatalf("unexpected probe calls=%d", calls)
	}
	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("first-use request changed account status to %q", status)
	}
}
