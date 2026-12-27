package acceptance

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC42RealBusinessDispatch verifies business dispatch and explicit recovery for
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

	accountID := route.accountIDs[0]
	expectBlocked := func() {
		t.Helper()
		before := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA))
		resp := f.chat(route.apiKey, mmAC42StreamBody(modelA, "A must stay isolated"))
		if resp.Status == http.StatusOK || len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)) != before {
			t.Fatalf("isolated path dispatched: status=%d, before=%d after=%d", resp.Status, before, len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)))
		}
	}
	expectBlocked()
	_, diag := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/test", map[string]any{"model": modelA, "testEndpointMode": "chat_sse"}, wantStatus(http.StatusAccepted))
	terminal := waitFullchainAccountTestTask(t, f, str(data(diag)["id"]))
	if str(terminal["status"]) != "success" || f.mock.challengeCount(upstreamKey, modelA) != 1 {
		t.Fatalf("ordinary test status=%v, calls=%d", terminal["status"], f.mock.challengeCount(upstreamKey, modelA))
	}
	expectBlocked()
	waitMMAC42Health(t, f, accountID, func(h map[string]any) bool { return mmAC42PathStatus(h, modelA, "chat_sse") == "isolated" })
	_, verification := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", map[string]any{"model": modelA, "mode": "chat_sse", "protocol": "chat_completions"}, wantStatus(http.StatusAccepted))
	terminal = waitFullchainAccountTestTask(t, f, str(data(verification)["id"]))
	if str(terminal["status"]) != "success" || str(terminal["healthWriteback"]) != "applied" || f.mock.challengeCount(upstreamKey, modelA) != 2 {
		t.Fatalf("recovery status=%v writeback=%v calls=%d", terminal["status"], terminal["healthWriteback"], f.mock.challengeCount(upstreamKey, modelA))
	}
	recovered := f.chat(route.apiKey, mmAC42StreamBody(modelA, "recovered A"))
	if recovered.Status != http.StatusOK || !strings.Contains(recovered.Body, "[DONE]") || len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA)) != afterFailureA+1 {
		t.Fatalf("A did not resume normal dispatch: status=%d", recovered.Status)
	}
	if b := f.chat(route.apiKey, chatBody(modelB, "B after recovery")); b.Status != http.StatusOK || len(f.mock.protocolCallsByKeyModel(upstreamKey, modelB)) != 3 {
		t.Fatalf("B after recovery status=%d", b.Status)
	}
	waitMMAC42Health(t, f, accountID, func(h map[string]any) bool {
		return mmAC42PathStatus(h, modelA, "chat_sse") == "normal" && mmAC42PathStatus(h, modelB, "chat_json") == "normal"
	})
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
