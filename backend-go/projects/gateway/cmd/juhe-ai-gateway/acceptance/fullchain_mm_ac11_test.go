package acceptance

import (
	"net/http"
	"strings"
	"testing"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC11DifferentModelsDoNotStopAccount verifies that independent
// transport-incomplete failures on two models do not become an account-level
// stop. A third, previously unverified model remains eligible for controlled
// first use. Automatic recovery is deliberately outside this test.
func TestMMAC11DifferentModelsDoNotStopAccount(t *testing.T) {
	f := startFullchainFixture(t)
	const (
		modelA = acceptanceModel
		modelB = fullchainProbeModel
		modelC = "mm-ac-11-unverified"
	)
	upstreamKey := fullchainUpstreamKey(t, "MMAC11")
	f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
		"model":          modelC,
		"scope":          "global",
		"status":         "active",
		"inputUsdPer1M":  0,
		"outputUsdPer1M": 0,
	}, wantStatus(http.StatusCreated))
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))

	route := f.newRoute("MMAC11", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(modelA, modelB, modelC),
				"healthCheckModel":       modelA,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)
	f.mock.setDefault(upstreamKey, platformmock.ScenarioMidStreamClose)

	failedA := f.chat(route.apiKey, mmAC42StreamBody(modelA, "MM-AC-11 A transport failure"))
	if failedA.Status == http.StatusOK && strings.Contains(failedA.Body, "[DONE]") {
		t.Fatalf("A returned a complete successful stream: status=%d body=%s", failedA.Status, failedA.Body)
	}
	failedB := f.chat(route.apiKey, mmAC42StreamBody(modelB, "MM-AC-11 B transport failure"))
	if failedB.Status == http.StatusOK && strings.Contains(failedB.Body, "[DONE]") {
		t.Fatalf("B returned a complete successful stream: status=%d body=%s", failedB.Status, failedB.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)); got != 1 {
		t.Fatalf("A calls=%d, want 1", got)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelB)); got != 1 {
		t.Fatalf("B calls=%d, want 1", got)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, modelB, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, modelC, "chat_json") == "unverified"
	})

	f.mock.setDefault(upstreamKey, platformmock.ScenarioChatOK)
	firstC := f.chat(route.apiKey, chatBody(modelC, "MM-AC-11 controlled first use"))
	if firstC.Status != http.StatusOK {
		t.Fatalf("controlled first-use C status=%d body=%s", firstC.Status, firstC.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelC)); got != 1 {
		t.Fatalf("C calls=%d, want 1", got)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, modelB, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, modelC, "chat_json") == "normal"
	})

	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("different model failures changed account status to %q", status)
	}
}
