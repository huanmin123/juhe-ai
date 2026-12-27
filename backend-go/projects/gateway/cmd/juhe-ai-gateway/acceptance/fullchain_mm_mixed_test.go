package acceptance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMMixedDispatch uses one real gateway, jobs, PG and Redis fixture. Each
// case has a different physical account and only one possible upstream.
func TestMMMixedDispatch(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	models := []string{fullchainProbeModel}
	for i := 1; i < 10; i++ {
		model := fmt.Sprintf("mm-mixed-%d", i)
		f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
			"model": model, "scope": "global", "status": "active", "inputUsdPer1M": 0, "outputUsdPer1M": 0,
		}, wantStatus(http.StatusCreated))
		models = append(models, model)
	}
	newRoute := func(tag string, limit int) fullchainRoute {
		return f.newRoute(tag, "normal", []fullchainGroupSpec{{
			accounts: []fullchainAccountSpec{{extra: map[string]any{
				"supportedModels":  acceptanceExactModels(append([]string{acceptanceModel}, models...)...),
				"healthCheckModel": acceptanceModel, "backgroundProbeEnabled": false,
				"concurrencyLimit": limit,
			}}},
		}}, nil, nil)
	}
	for _, tc := range []struct {
		tag                           string
		limit, requests, heldPerModel int
		targets                       []string
	}{
		{"known", 8, 8, 8, []string{acceptanceModel}},
		{"unknown", 16, 100, 4, models[:1]},
		{"mixed", 48, 100, 4, models},
		{"single", 1, 5, 1, models[:1]},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			route := newRoute("MM-"+tc.tag, tc.limit)
			if response := f.chatT(t, route.apiKey, chatBody(acceptanceModel, "warm source")); response.Status != http.StatusOK {
				t.Fatalf("warm source status=%d", response.Status)
			}
			waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
				return mmAC42PathStatus(health, acceptanceModel, "chat_json") == "normal" &&
					mmAC42PathStatus(health, fullchainProbeModel, "chat_json") == "unverified"
			})
			f.mock.clearKey(route.upstreamKeys[0])
			mmHeldWave(t, f, route, tc.targets, tc.requests, tc.heldPerModel)
			waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
				for _, target := range tc.targets {
					if mmAC42PathStatus(health, target, "chat_json") != "normal" {
						return false
					}
				}
				return mmAC42PathStatus(health, acceptanceModel, "chat_json") == "normal" &&
					mmAC42PathStatus(health, fullchainProbeModel, "chat_sse") == "unverified"
			})
			if status := str(f.accountSnapshot(route.accountIDs[0])["status"]); status != "active" {
				t.Fatalf("after wave status=%q", status)
			}
		})
	}
	t.Run("failure_during_slow_request", func(t *testing.T) {
		route := newRoute("MM-failure", 2)
		key := route.upstreamKeys[0]
		f.mock.setDefault(key, fullchainHoldScenario)
		defer f.mock.releaseHold(key)
		done := make(chan error, 1)
		go func() {
			response, err := f.chatE(route.apiKey, chatBody(fullchainProbeModel, "slow B"))
			if err == nil && response.Status != http.StatusOK {
				err = fmt.Errorf("held B status=%d", response.Status)
			}
			done <- err
		}()
		mmWaitForHits(f, key, 1)
		if n := len(f.mock.protocolCallsByKeyModel(key, fullchainProbeModel)); n != 1 {
			t.Fatalf("held B calls=%d", n)
		}
		f.mock.setDefault(key, platformmock.ScenarioMidStreamClose)
		failed := f.chatT(t, route.apiKey, mmAC42StreamBody(acceptanceModel, "A interrupted"))
		if failed.Status == http.StatusOK && strings.Contains(failed.Body, "[DONE]") {
			t.Fatal("interrupted stream unexpectedly succeeded")
		}
		waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
			return mmAC42PathStatus(health, acceptanceModel, "chat_sse") == "isolated" &&
				mmAC42PathStatus(health, fullchainProbeModel, "chat_json") == "unverified"
		})
		f.mock.releaseHold(key)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		f.mock.setDefault(key, platformmock.ScenarioChatOK)
		if response := f.chatT(t, route.apiKey, chatBody(fullchainProbeModel, "B again")); response.Status != http.StatusOK {
			t.Fatalf("second B status=%d", response.Status)
		}
		waitMMAC42Health(t, f, route.accountIDs[0], func(health map[string]any) bool {
			return mmAC42PathStatus(health, acceptanceModel, "chat_sse") == "isolated" &&
				mmAC42PathStatus(health, fullchainProbeModel, "chat_json") == "normal"
		})
		if a, b := len(f.mock.protocolCallsByKeyModel(key, acceptanceModel)), len(f.mock.protocolCallsByKeyModel(key, fullchainProbeModel)); a != 1 || b != 2 {
			t.Fatalf("calls A=%d B=%d, want 1 and 2", a, b)
		}
	})
}

func mmWaitForHits(f *fullchainFixture, key string, want int) {
	deadline := time.Now().Add(6 * time.Second)
	if want == 1 {
		deadline = time.Now().Add(20 * time.Second)
	}
	for time.Now().Before(deadline) && len(f.mock.callsByKey(key)) < want {
		time.Sleep(25 * time.Millisecond)
	}
}

// Hold before response headers, so no request can return its precommit
// permit until the test has observed the full admitted wave.
func mmHeldWave(t *testing.T, f *fullchainFixture, route fullchainRoute, targets []string, requests, heldPerModel int) {
	t.Helper()
	key := route.upstreamKeys[0]
	f.mock.setDefault(key, fullchainHoldScenario)
	start := make(chan struct{})
	var ready, finished sync.WaitGroup
	ready.Add(requests)
	finished.Add(requests)
	responses := make([]fullchainChatResponse, requests)
	errs := make([]error, requests)
	for i := range responses {
		go func(i int) {
			defer finished.Done()
			body := chatBody(targets[i%len(targets)], fmt.Sprintf("wave-%03d", i))
			ready.Done()
			<-start
			responses[i], errs[i] = f.chatE(route.apiKey, body)
		}(i)
	}
	ready.Wait()
	started := time.Now()
	close(start)
	// A busy integration host can spend time authenticating the entire
	// burst before the first upstream arrival. Start the admission window
	// only when there is a held request.
	mmWaitForHits(f, key, 1)
	if want := heldPerModel * len(targets); want > 1 {
		mmWaitForHits(f, key, want)
	}
	time.Sleep(350 * time.Millisecond)
	held := f.mock.callsByKey(key)
	heldFor := time.Since(started)
	f.mock.releaseHold(key)
	finished.Wait()
	count := map[string]int{}
	for _, call := range held {
		count[call.Model]++
	}
	statuses := map[int]int{}
	failures := map[string]int{}
	for i, response := range responses {
		statuses[response.Status]++
		if response.Status != http.StatusOK {
			var body struct {
				Error struct{ Code, Type, Message string }
			}
			_ = json.Unmarshal([]byte(response.Body), &body)
			failures[body.Error.Code+" "+body.Error.Type+" "+body.Error.Message]++
		}
		if errs[i] != nil {
			t.Errorf("request %d: %v", i, errs[i])
		}
	}
	all := f.mock.callsByKey(key)
	t.Logf("requests=%d held=%v statuses=%v upstream=%d release=%s total=%s", requests, count, statuses, len(all), heldFor, time.Since(started))
	if len(failures) > 0 {
		// Audit persistence is asynchronous. Inspect only metadata, never the request body.
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(400 * time.Millisecond) {
			found := false
			for _, entry := range f.findAuditLogs(route.apiKeyID) {
				if entry["success"] == false {
					log := f.auditLogDetail(str(entry["id"]))
					t.Logf("failed dispatch attempts=%d labels=%v duration=%v", len(log.Attempts), log.GatewayLabels, log.Raw["durationMs"])
					found = true
					break
				}
			}
			if found {
				break
			}
		}
	}
	for _, model := range targets {
		if count[model] != heldPerModel {
			t.Errorf("held calls for %s=%d want %d", model, count[model], heldPerModel)
		}
		if got := len(f.mock.protocolCallsByKeyModel(key, model)); got != requests/len(targets) {
			t.Errorf("total calls for %s=%d want %d", model, got, requests/len(targets))
		}
	}
	if statuses[http.StatusOK] != requests || len(all) != requests {
		t.Fatalf("expected %d successes with one upstream call each, failures=%v", requests, failures)
	}
	// Match each unique prompt, so an omitted request and a duplicate
	// dispatch on the same model cannot cancel out in the counters.
	seen := make(map[string]string, requests)
	for _, call := range all {
		var body struct{ Messages []struct{ Content string } }
		if err := json.Unmarshal([]byte(call.Body), &body); err != nil || len(body.Messages) != 1 {
			t.Fatalf("invalid upstream messages for %s", call.Model)
		}
		seen[body.Messages[0].Content] = call.Model
	}
	for i := range requests {
		if seen[fmt.Sprintf("wave-%03d", i)] != targets[i%len(targets)] {
			t.Fatalf("request %d missing or dispatched to a different model", i)
		}
	}
}
