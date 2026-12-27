package acceptance

import (
	"net/http"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC38DiagnosticAndExplicitVerificationBoundaries verifies that a
// diagnostic test is observational, while an explicit health verification
// writes only the requested path. Automatic recovery is deliberately outside
// this test.
func TestMMAC38DiagnosticAndExplicitVerificationBoundaries(t *testing.T) {
	f := startFullchainFixture(t)
	const (
		modelA = acceptanceModel
		modelB = fullchainProbeModel
	)
	upstreamKey := fullchainUpstreamKey(t, "MMAC38")
	route := f.newRoute("MMAC38", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(modelA, modelB),
				"healthCheckModel":       modelA,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)
	f.mock.setDefault(upstreamKey, platformmock.ScenarioChatOK)
	accountID := route.accountIDs[0]

	// A temporary list test reaches the upstream but must not create a health
	// fact for A.
	_, diagnostic := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/test", map[string]any{
		"model":            modelA,
		"testEndpointMode": "chat_json",
	}, wantStatus(http.StatusAccepted))
	diagnosticTask := str(data(diagnostic)["id"])
	if diagnosticTask == "" {
		t.Fatalf("diagnostic task id missing: %#v", diagnostic)
	}
	diagnosticTerminal := waitFullchainAccountTestTask(t, f, diagnosticTask)
	if str(diagnosticTerminal["status"]) != "success" || f.mock.challengeCount(upstreamKey, modelA) != 1 {
		t.Fatalf("diagnostic status=%v calls=%d", diagnosticTerminal["status"], f.mock.challengeCount(upstreamKey, modelA))
	}
	health := waitMMAC42Health(t, f, accountID, func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_json") == "unverified" &&
			mmAC42PathStatus(health, modelB, "chat_json") == "unverified"
	})
	if status := mmAC42PathStatus(health, modelA, "chat_json"); status != "unverified" {
		t.Fatalf("diagnostic test changed A health to %q", status)
	}

	// A stale revision is rejected before a task is created.
	f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", map[string]any{
		"model":                  modelA,
		"protocol":               "chat_completions",
		"mode":                   "chat_json",
		"expectedConfigRevision": 999999,
	}, wantStatus(http.StatusConflict))

	_, verify := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", map[string]any{
		"model":    modelA,
		"protocol": "chat_completions",
		"mode":     "chat_json",
	}, wantStatus(http.StatusAccepted))
	verifyTask := str(data(verify)["id"])
	if verifyTask == "" {
		t.Fatalf("verification task id missing: %#v", verify)
	}
	terminal := waitFullchainAccountTestTask(t, f, verifyTask)
	if str(terminal["healthWriteback"]) != "applied" {
		t.Fatalf("verify status=%v writeback=%v", terminal["status"], terminal["healthWriteback"])
	}
	if str(terminal["purpose"]) != "health_verification" {
		t.Fatalf("verification purpose=%q, want health_verification", str(terminal["purpose"]))
	}
	health = waitMMAC42Health(t, f, accountID, func(health map[string]any) bool {
		return mmAC42PathStatus(health, modelA, "chat_json") == "normal" &&
			mmAC42PathStatus(health, modelB, "chat_json") == "unverified"
	})
	if got := f.mock.challengeCount(upstreamKey, modelA); got != 2 {
		t.Fatalf("A upstream calls=%d, want diagnostic + explicit verification", got)
	}
}

// TestMMAC24IncompleteVerificationDoesNotBecomeSuccess verifies that an
// upstream stream that starts and then closes cannot write normal health.
// Recovery is intentionally not exercised.
func TestMMAC24IncompleteVerificationDoesNotBecomeSuccess(t *testing.T) {
	f := startFullchainFixture(t)
	const model = acceptanceModel
	upstreamKey := fullchainUpstreamKey(t, "MMAC24")
	route := f.newRoute("MMAC24", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(model),
				"healthCheckModel":       model,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)
	f.mock.setChallenge(upstreamKey, platformmock.ScenarioMidStreamClose)
	accountID := route.accountIDs[0]

	_, verify := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", map[string]any{
		"model":    model,
		"protocol": "chat_completions",
		"mode":     "chat_sse",
	}, wantStatus(http.StatusAccepted))
	taskID := str(data(verify)["id"])
	if taskID == "" {
		t.Fatalf("verification task id missing: %#v", verify)
	}
	terminal := waitFullchainAccountTestTask(t, f, taskID)
	if status := str(terminal["status"]); status != "failed" || str(terminal["healthWriteback"]) != "applied" || f.mock.challengeCount(upstreamKey, model) == 0 {
		t.Fatalf("incomplete stream status=%v writeback=%v calls=%d", status, terminal["healthWriteback"], f.mock.challengeCount(upstreamKey, model))
	}
	health := waitMMAC42Health(t, f, accountID, func(health map[string]any) bool {
		return mmAC42PathStatus(health, model, "chat_sse") == "isolated"
	})
	if status := mmAC42PathStatus(health, model, "chat_sse"); status == "normal" {
		t.Fatalf("incomplete stream changed health to normal: %#v", health)
	}
}

func waitFullchainAccountTestTask(t *testing.T, f *fullchainFixture, taskID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts/test-tasks/"+taskID, nil, wantStatus(http.StatusOK))
		last = data(payload)
		status := str(last["status"])
		if status != "queued" && status != "running" && (str(last["purpose"]) != "health_verification" || str(last["healthWriteback"]) != "") {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("account test task did not reach terminal state: %#v", last)
	return last
}
