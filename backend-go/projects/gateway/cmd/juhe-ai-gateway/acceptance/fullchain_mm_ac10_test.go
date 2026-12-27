package acceptance

import (
	"net/http"
	"strings"
	"testing"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC10ExactPathIsolation verifies that a transport-incomplete failure on
// one exact endpoint mode does not block another mode of the same model on the
// same physical account. Automatic recovery is deliberately outside this test.
func TestMMAC10ExactPathIsolation(t *testing.T) {
	f := startFullchainFixture(t)
	const model = acceptanceModel
	upstreamKey := fullchainUpstreamKey(t, "MMAC10")
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))

	route := f.newRoute("MMAC10", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			// Keep the legacy health-check target equal to the business model.
			// A path failure must remain scoped to chat_sse.
			script: []platformmock.Scenario{
				platformmock.ScenarioMidStreamClose,
				platformmock.ScenarioChatOK,
			},
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(model),
				"healthCheckModel":       model,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)

	failedSSE := f.chat(route.apiKey, mmAC42StreamBody(model, "MM-AC-10 stream failure"))
	if failedSSE.Status == http.StatusOK && strings.Contains(failedSSE.Body, "[DONE]") {
		t.Fatalf("interrupted SSE returned a complete successful stream: status=%d body=%s", failedSSE.Status, failedSSE.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, model)); got != 1 {
		t.Fatalf("model calls after interrupted SSE=%d, want 1", got)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, model, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, model, "chat_json") == "unverified"
	})

	jsonResponse := f.chat(route.apiKey, chatBody(model, "MM-AC-10 JSON remains available"))
	if jsonResponse.Status != http.StatusOK {
		t.Fatalf("chat_json request status=%d body=%s", jsonResponse.Status, jsonResponse.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, model)); got != 2 {
		t.Fatalf("model calls after chat_json=%d, want 2", got)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, model, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, model, "chat_json") == "normal"
	})

	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("exact path failure changed account status to %q", status)
	}
}
