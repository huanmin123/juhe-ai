package acceptance

import (
	"net/http"
	"testing"
	"time"
)

// TestMMAC34HealthVerificationLateResultIsFenced verifies the configuration
// revision fence and in-flight dedupe for explicit health verification. The
// upstream call is held by the mock so the account edit happens before the
// verification result is produced. Automatic recovery is deliberately outside
// this test.
func TestMMAC34HealthVerificationLateResultIsFenced(t *testing.T) {
	f := startFullchainFixture(t)
	model := acceptanceModel
	upstreamKey := fullchainUpstreamKey(t, "MMAC34")
	route := f.newRoute("MMAC34", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(model),
				"healthCheckModel":       model,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)
	f.mock.setChallenge(upstreamKey, fullchainHoldScenario)
	defer f.mock.releaseHold(upstreamKey)
	accountID := route.accountIDs[0]
	_, detail := f.admin.do(http.MethodGet, "/__aisys__/api/accounts/"+accountID, nil, wantStatus(http.StatusOK))
	account := data(detail)
	revision, ok := account["configRevision"].(float64)
	if !ok || revision < 1 {
		t.Fatalf("missing account config revision: %#v", account)
	}
	verifyBody := map[string]any{
		"model":                  model,
		"protocol":               "chat_completions",
		"mode":                   "chat_json",
		"expectedConfigRevision": revision,
	}
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", verifyBody, wantStatus(http.StatusAccepted))
	taskID := str(created["taskId"])
	if taskID == "" {
		t.Fatalf("missing health verification task id: %#v", created)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && f.mock.challengeCount(upstreamKey, model) == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if got := f.mock.challengeCount(upstreamKey, model); got != 1 {
		_, taskPayload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts/test-tasks/"+taskID, nil, wantStatus(http.StatusOK))
		t.Fatalf("health verification did not reach mock upstream, calls=%d task=%#v", got, taskPayload)
	}

	status, duplicate := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+accountID+"/model-health/verify", verifyBody, wantStatus(http.StatusConflict))
	if status != http.StatusConflict || str(duplicate["code"]) != "verification_in_progress" {
		t.Fatalf("duplicate verification status=%d payload=%#v", status, duplicate)
	}
	f.patchAccount(accountID, map[string]any{"name": "MMAC34 edited after verify"})
	f.mock.releaseHold(upstreamKey)
	terminal := waitFullchainAccountTestTask(t, f, taskID)
	if str(terminal["status"]) != "success" || str(terminal["healthWriteback"]) != "skipped_stale" {
		t.Fatalf("late result status=%v writeback=%v", terminal["status"], terminal["healthWriteback"])
	}
	waitMMAC42Health(t, f, accountID, func(health map[string]any) bool { return mmAC42PathStatus(health, model, "chat_json") == "unverified" })
}
