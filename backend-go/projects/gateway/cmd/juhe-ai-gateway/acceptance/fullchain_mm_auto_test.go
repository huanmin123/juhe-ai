package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

const fullchainPartialAnswer platformmock.Scenario = "fullchain_partial_answer"
const fullchainHoldSSEChallenge platformmock.Scenario = "fullchain_hold_sse_challenge"

// TestMMAutoRecovery exercises the real jobs scanner and gateway. Each route
// has one possible source. No test mutates the health table, leases or due set.
func TestMMAutoRecovery(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	newRoute := func(tag string, limit int, enabled bool) fullchainRoute {
		return f.newRoute("MM-auto-"+tag, "normal", []fullchainGroupSpec{{
			accounts: []fullchainAccountSpec{{extra: map[string]any{
				"supportedModels":  acceptanceExactModels(acceptanceModel, fullchainProbeModel),
				"healthCheckModel": fullchainProbeModel, "backgroundProbeEnabled": enabled,
				"concurrencyLimit": limit,
			}}},
		}}, nil, nil)
	}

	t.Run("one_complete_success", func(t *testing.T) {
		r := newRoute("control", 2, true)
		key, id := r.upstreamKeys[0], r.accountIDs[0]
		f.mock.setChallenge(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		mmAutoIsolate(t, f, r, 0, acceptanceModel)
		mmAutoWaitProbe(t, f, key, acceptanceModel)
		// A held recovery consumes a slot. Normal traffic may use the other
		// one, including the unaffected JSON path of the same model.
		for _, model := range []string{fullchainProbeModel, acceptanceModel} {
			if resp := f.chatT(t, r.apiKey, chatBody(model, "other path")); resp.Status != http.StatusOK {
				t.Fatalf("JSON during recovery for %s: status=%d", model, resp.Status)
			}
		}
		waitMMAC42Health(t, f, id, func(h map[string]any) bool {
			return mmAC42PathStatus(h, acceptanceModel, "chat_sse") == "isolated" &&
				mmAC42PathStatus(h, acceptanceModel, "chat_json") == "normal" &&
				mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal"
		})
		mmAutoBlocked(t, f, r)
		code, _ := f.admin.do(http.MethodPost, "/__aisys__/api/accounts/"+id+"/model-health/verify", map[string]any{
			"model": acceptanceModel, "protocol": "chat_completions", "mode": "chat_sse",
		})
		if code != http.StatusConflict && code != http.StatusTooManyRequests {
			t.Fatalf("manual verification while auto recovery is held: status=%d", code)
		}
		f.mock.releaseHold(key)
		mmAutoRecovered(t, f, r, 0, acceptanceModel)
		if resp := f.chatT(t, r.apiKey, chatBody(fullchainProbeModel, "B after A recovery")); resp.Status != http.StatusOK ||
			len(f.mock.protocolCallsByKeyModel(key, fullchainProbeModel)) != 2 {
			t.Fatalf("B did not continue on its original source, status=%d", resp.Status)
		}
		if status := str(f.accountSnapshot(id)["status"]); status != "active" {
			t.Fatalf("account status=%q after path recovery", status)
		}
	})

	t.Run("occupied_and_disabled", func(t *testing.T) {
		off := newRoute("off", 1, false)
		busy := newRoute("busy", 1, true)
		// An independently eligible source is the positive control for
		// scanner progress. Both negative cases become due before it does.
		control := newRoute("free", 1, true)
		mmAutoIsolate(t, f, off, 0, acceptanceModel)
		mmAutoIsolate(t, f, busy, 0, acceptanceModel)
		key := busy.upstreamKeys[0]
		f.mock.setDefault(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		done := make(chan bool, 1)
		go func() {
			resp, err := f.chatE(busy.apiKey, chatBody(fullchainProbeModel, "holding B"))
			done <- err == nil && resp.Status == http.StatusOK
		}()
		mmWaitForHits(f, key, 2) // interrupted A followed by held B
		if len(f.mock.protocolCallsByKeyModel(key, fullchainProbeModel)) != 1 {
			t.Fatal("B did not acquire the single account slot before the first retry")
		}
		mmAutoIsolate(t, f, control, 0, acceptanceModel)
		mmAutoWaitProbe(t, f, control.upstreamKeys[0], acceptanceModel)
		mmAutoRecovered(t, f, control, 0, acceptanceModel)
		for _, r := range []fullchainRoute{off, busy} {
			if calls := f.mock.challengeCount(r.upstreamKeys[0], ""); calls != 0 {
				t.Fatalf("disabled or occupied account received %d probes", calls)
			}
			mmAutoWaitStatus(t, f, r.accountIDs[0], acceptanceModel, "isolated")
		}
		f.mock.setDefault(key, platformmock.ScenarioChatOK)
		f.mock.releaseHold(key)
		if !<-done {
			t.Fatal("held B failed")
		}
		mmAutoWaitProbe(t, f, key, acceptanceModel)
		mmAutoRecovered(t, f, busy, 0, acceptanceModel)
		mmAutoBlocked(t, f, off)
		if f.mock.challengeCount(off.upstreamKeys[0], "") != 0 {
			t.Fatal("disabled account received a recovery challenge")
		}
	})

	t.Run("rotation_and_incomplete_probe", func(t *testing.T) {
		stale := newRoute("rotate", 2, true)
		broken := newRoute("partial", 2, true)
		key, id := stale.upstreamKeys[0], stale.accountIDs[0]
		f.mock.setChallenge(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		mmAutoIsolate(t, f, stale, 0, acceptanceModel)
		mmAutoWaitProbe(t, f, key, acceptanceModel)
		rotated := fullchainUpstreamKey(t, "MM-auto-new")
		f.admin.do(http.MethodPatch, "/__aisys__/api/accounts/"+id, map[string]any{
			"expectedConfigRevision": f.accountSnapshot(id)["configRevision"],
			"credentials":            map[string]any{"api_key": rotated, "base_url": f.mock.server.URL + "/v1"},
		}, wantStatus(http.StatusOK))
		f.mock.releaseHold(key)

		// Let jobs process another path after the late answer. Its probe
		// returns the right arithmetic answer but never completes the SSE.
		brokenKey := broken.upstreamKeys[0]
		f.mock.setChallenge(brokenKey, fullchainPartialAnswer)
		mmAutoIsolate(t, f, broken, 0, acceptanceModel)
		mmAutoWaitProbe(t, f, brokenKey, acceptanceModel)
		mmAutoWaitStatus(t, f, id, acceptanceModel, "unverified")
		if resp := f.chatT(t, stale.apiKey, mmAC42StreamBody(acceptanceModel, "new key")); resp.Status != http.StatusOK ||
			!strings.Contains(resp.Body, "[DONE]") || len(f.mock.protocolCallsByKeyModel(rotated, acceptanceModel)) != 1 ||
			len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)) != 1 {
			t.Fatalf("post-rotation business dispatch failed: status=%d", resp.Status)
		}
		if f.mock.challengeCount(rotated, "") != 0 {
			t.Fatal("old isolation dispatched a recovery against the new key")
		}
		if resp := f.chatT(t, broken.apiKey, chatBody(fullchainProbeModel, "B alongside partial probe")); resp.Status != http.StatusOK {
			t.Fatalf("B unavailable after incomplete probe, status=%d", resp.Status)
		}
		mmAutoWaitStatus(t, f, broken.accountIDs[0], acceptanceModel, "isolated")
		mmAutoBlocked(t, f, broken)
	})
}

func mmAutoWaitStatus(t *testing.T, f *fullchainFixture, id, model, want string) {
	t.Helper()
	waitMMAC42Health(t, f, id, func(h map[string]any) bool {
		return mmAC42PathStatus(h, model, "chat_sse") == want
	})
}

func mmAutoIsolate(t *testing.T, f *fullchainFixture, r fullchainRoute, account int, model string) {
	t.Helper()
	key := r.upstreamKeys[account]
	before := len(f.mock.protocolCallsByKeyModel(key, model))
	f.mock.setDefault(key, platformmock.ScenarioMidStreamClose)
	resp := f.chatT(t, r.apiKey, mmAC42StreamBody(model, "interrupted stream"))
	f.mock.setDefault(key, platformmock.ScenarioChatOK)
	if strings.Contains(resp.Body, "[DONE]") || len(f.mock.protocolCallsByKeyModel(key, model)) != before+1 {
		t.Fatalf("expected one interrupted upstream request, model=%s status=%d", model, resp.Status)
	}
	mmAutoWaitStatus(t, f, r.accountIDs[account], model, "isolated")
}

func mmAutoBlocked(t *testing.T, f *fullchainFixture, r fullchainRoute) {
	t.Helper()
	key := r.upstreamKeys[0]
	before := len(f.mock.protocolCallsByKeyModel(key, acceptanceModel))
	resp := f.chatT(t, r.apiKey, mmAC42StreamBody(acceptanceModel, "must not dispatch"))
	if resp.Status == http.StatusOK || len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)) != before {
		t.Fatalf("isolated path dispatched: status=%d", resp.Status)
	}
}

func mmAutoWaitProbe(t *testing.T, f *fullchainFixture, key, model string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for f.mock.challengeCount(key, model) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	f.mock.mu.Lock()
	defer f.mock.mu.Unlock()
	for _, c := range f.mock.challenges {
		if c.Key == key && c.Model == model {
			if c.Path != "/v1/chat/completions" || !c.ProbeStream {
				t.Fatalf("wrong recovery path for %s: %s stream=%v", model, c.Path, c.ProbeStream)
			}
			return
		}
	}
	t.Fatalf("jobs did not probe %s within 30s", model)
}

func mmAutoRecovered(t *testing.T, f *fullchainFixture, r fullchainRoute, account int, model string) {
	t.Helper()
	mmAutoResumeAfterProbe(t, f, r, account, model)
	if n := f.mock.challengeCount(r.upstreamKeys[account], ""); n != 1 {
		t.Fatalf("expected one challenge on the original source, got %d", n)
	}
}

func mmAutoResumeAfterProbe(t *testing.T, f *fullchainFixture, r fullchainRoute, account int, model string) {
	t.Helper()
	key := r.upstreamKeys[account]
	mmAutoWaitStatus(t, f, r.accountIDs[account], model, "normal")
	before := len(f.mock.protocolCallsByKeyModel(key, model))
	resp := f.chatT(t, r.apiKey, mmAC42StreamBody(model, "after automatic recovery"))
	if resp.Status != http.StatusOK || !strings.Contains(resp.Body, "[DONE]") ||
		len(f.mock.protocolCallsByKeyModel(key, model)) != before+1 {
		t.Fatalf("business did not resume on %s after automatic recovery, status=%d", model, resp.Status)
	}
	if n := f.mock.challengeCount(key, model); n != 1 {
		t.Fatalf("expected one challenge for %s, got %d", model, n)
	}
}
