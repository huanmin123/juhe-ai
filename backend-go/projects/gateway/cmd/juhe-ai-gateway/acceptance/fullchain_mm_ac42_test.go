package acceptance

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC42RealBusinessDispatch verifies the first real-business slice of
// MM-AC-42. A and B share one physical account. A succeeds once, then its SSE
// body is interrupted after upstream transport has started. The exact A path
// is written isolated while B still completes through the same account. The
// fixture disables background probing so the assertion stays focused on the
// synchronous business writeback and dispatch decision. Auto recovery is
// deliberately not part of this acceptance.
func TestMMAC42RealBusinessDispatch(t *testing.T) {
	f := startFullchainFixture(t)
	const modelA = acceptanceModel
	const modelB = fullchainProbeModel
	upstreamKey := fullchainUpstreamKey(t, "MMAC42")
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))

	route := f.newRoute("MMAC42", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			// A is first so it is the legacy health-check target. A real
			// business failure must still stay scoped to A and cannot arm an
			// account-level main-probe fence.
			script: []platformmock.Scenario{
				platformmock.ScenarioChatOK,
				platformmock.ScenarioMidStreamClose,
			},
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(modelA, modelB),
				"healthCheckModel":       modelA,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)

	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)); got != 0 {
		t.Fatalf("account creation dispatched A %d times", got)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelB)); got != 0 {
		t.Fatalf("account creation dispatched B %d times", got)
	}

	firstA := f.chat(route.apiKey, mmAC42StreamBody(modelA, "MM-AC-42 A first"))
	if firstA.Status != http.StatusOK {
		t.Fatalf("first A request status=%d body=%s", firstA.Status, firstA.Body)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_sse") == "normal"
	})

	firstB := f.chat(route.apiKey, chatBody(modelB, "MM-AC-42 B first"))
	if firstB.Status != http.StatusOK {
		t.Fatalf("first B request status=%d body=%s", firstB.Status, firstB.Body)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_sse") == "normal" &&
			mmAC42PathStatus(health, modelB, "chat_json") == "normal"
	})

	aBeforeFailure := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA))
	failedA := f.chat(route.apiKey, mmAC42StreamBody(modelA, "MM-AC-42 A interrupted"))
	if failedA.Status == http.StatusOK && strings.Contains(failedA.Body, "[DONE]") {
		t.Fatalf("interrupted A returned a complete successful stream: status=%d body=%s", failedA.Status, failedA.Body)
	}
	afterFailureA := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA))
	if afterFailureA != aBeforeFailure+1 {
		t.Fatalf("A calls after interrupted request=%d, want %d", afterFailureA, aBeforeFailure+1)
	}
	waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_sse") == "isolated" &&
			mmAC42PathStatus(health, modelB, "chat_json") == "normal"
	})

	nextB := f.chat(route.apiKey, chatBody(modelB, "MM-AC-42 B remains available"))
	if nextB.Status != http.StatusOK {
		t.Fatalf("B request after A isolation status=%d body=%s", nextB.Status, nextB.Body)
	}
	if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelB)); got < 2 {
		t.Fatalf("B calls=%d, want at least 2", got)
	}

	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("A path failure changed account status to %q", status)
	}
}

func mmAC42StreamBody(model, prompt string) string {
	return fmt.Sprintf(`{"model":"%s","messages":[{"role":"user","content":"%s"}],"stream":true}`, model, prompt)
}

func waitMMAC42Health(t *testing.T, f *fullchainFixture, accountID string, predicate func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts/"+accountID+"/model-health?page=1&pageSize=100", nil, wantStatus(http.StatusOK))
		last = data(payload)
		if predicate(last) {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("model health did not reach expected state: %#v", last)
	return last
}

func mmAC42PathStatus(health map[string]any, model, mode string) string {
	items, _ := health["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if str(item["model"]) != model {
			continue
		}
		paths, _ := item["paths"].([]any)
		for _, rawPath := range paths {
			path, _ := rawPath.(map[string]any)
			if str(path["mode"]) == mode {
				return str(path["status"])
			}
		}
	}
	return ""
}
