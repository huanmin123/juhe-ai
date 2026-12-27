package acceptance

import (
	"net/http"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMCompetingVerification exercises real business and explicit verification
// through the same account. No health rows or Redis keys are edited by the test.
func TestMMCompetingVerification(t *testing.T) {
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{"sameAccountRetryFastFailMaxMs": 0}, wantStatus(http.StatusOK))
	newRoute := func(tag string, limit int) fullchainRoute {
		return f.newRoute(tag, "normal", []fullchainGroupSpec{{accounts: []fullchainAccountSpec{{key: fullchainUpstreamKey(t, tag), extra: map[string]any{
			"supportedModels": acceptanceExactModels(acceptanceModel, fullchainProbeModel), "concurrencyLimit": limit, "backgroundProbeEnabled": false,
		}}}}}, nil, nil)
	}
	submit := func(id, mode string, want int) map[string]any {
		_, res := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+id+"/model-health/verify", map[string]any{"model": acceptanceModel, "protocol": "chat_completions", "mode": mode}, wantStatus(want))
		return res
	}
	heldVerification := func(r fullchainRoute, mode string) string {
		t.Helper()
		key := r.upstreamKeys[0]
		f.mock.setChallenge(key, fullchainHoldScenario)
		task := str(submit(r.accountIDs[0], mode, http.StatusAccepted)["taskId"])
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) && f.mock.challengeCount(key, acceptanceModel) == 0 {
			time.Sleep(25 * time.Millisecond)
		}
		if task == "" || f.mock.challengeCount(key, acceptanceModel) != 1 {
			t.Fatal("verification did not reach upstream exactly once")
		}
		return task
	}
	t.Run("occupied", func(t *testing.T) {
		route := newRoute("MM-busy", 1)
		key, id := route.upstreamKeys[0], route.accountIDs[0]
		f.mock.setDefault(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		done := make(chan bool, 1)
		go func() {
			res, err := f.chatE(route.apiKey, chatBody(fullchainProbeModel, "busy B"))
			done <- err == nil && res.Status == http.StatusOK
		}()
		mmWaitForHits(f, key, 1)
		if len(f.mock.callsByKey(key)) != 1 {
			t.Fatal("business did not occupy the only slot")
		}
		res := submit(id, "chat_json", http.StatusTooManyRequests)
		if str(res["code"]) != "account_concurrency_limit" || f.mock.challengeCount(key, "") != 0 {
			t.Fatalf("capacity response code=%v calls=%d", res["code"], f.mock.challengeCount(key, ""))
		}
		f.mock.releaseHold(key)
		if !<-done {
			t.Fatal("business did not complete")
		}
		waitMMAC42Health(t, f, id, func(h map[string]any) bool {
			return mmAC42PathStatus(h, acceptanceModel, "chat_json") == "unverified" && mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal"
		})
	})
	t.Run("cancel", func(t *testing.T) {
		r := newRoute("MM-cancel", 1)
		key, id := r.upstreamKeys[0], r.accountIDs[0]
		defer f.mock.releaseHold(key)
		task := heldVerification(r, "chat_json")
		f.admin.do(http.MethodPost, "/__aisys__/api/accounts/test-tasks/"+task+"/cancel", nil, wantStatus(http.StatusOK))
		f.mock.releaseHold(key)
		result := waitFullchainAccountTestTask(t, f, task)
		if str(result["status"]) != "canceled" || str(result["healthWriteback"]) != "skipped_canceled" {
			t.Fatalf("cancel status=%v writeback=%v", result["status"], result["healthWriteback"])
		}
		waitMMAC42Health(t, f, id, func(h map[string]any) bool { return mmAC42PathStatus(h, acceptanceModel, "chat_json") == "unverified" })
	})
	t.Run("newer_failure_wins", func(t *testing.T) {
		r := newRoute("MM-late", 2)
		key, id := r.upstreamKeys[0], r.accountIDs[0]
		defer f.mock.releaseHold(key)
		task := heldVerification(r, "chat_sse")
		f.mock.setDefault(key, platformmock.ScenarioMidStreamClose)
		f.chatT(t, r.apiKey, mmAC42StreamBody(acceptanceModel, "newer failure"))
		isolated := func(h map[string]any) bool { return mmAC42PathStatus(h, acceptanceModel, "chat_sse") == "isolated" }
		waitMMAC42Health(t, f, id, isolated)
		f.mock.releaseHold(key)
		result := waitFullchainAccountTestTask(t, f, task)
		if str(result["status"]) != "success" || str(result["healthWriteback"]) != "skipped_stale" {
			t.Fatalf("late result status=%v writeback=%v", result["status"], result["healthWriteback"])
		}
		waitMMAC42Health(t, f, id, isolated)
	})
}
