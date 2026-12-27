package acceptance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// MM-AC-05: business and automatic verification must share all 40 slots.
// Warm the physical account on an eleventh model so the ten unknown paths
// each get four first-use permits rather than four for the account in total.
func TestMMCapacity40MixedFirstUse(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	const capacity, requests = 40, 100
	models := []string{fullchainProbeModel}
	for i := 1; i < 10; i++ {
		model := fmt.Sprintf("mm-ac05-%02d", i)
		f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
			"model": model, "scope": "global", "status": "active", "inputUsdPer1M": 0, "outputUsdPer1M": 0,
		}, wantStatus(http.StatusCreated))
		models = append(models, model)
	}
	r := f.newRoute("MM-AC05", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{extra: map[string]any{
			"supportedModels":  acceptanceExactModels(append([]string{acceptanceModel}, models...)...),
			"healthCheckModel": acceptanceModel, "backgroundProbeEnabled": true, "concurrencyLimit": capacity,
		}}},
	}}, nil, nil)
	key := r.upstreamKeys[0]
	if resp := f.chatT(t, r.apiKey, chatBody(acceptanceModel, "warm source")); resp.Status != http.StatusOK {
		t.Fatalf("warm source status=%d", resp.Status)
	}
	checkPaths := func(want string) {
		t.Helper()
		waitMMAC42Health(t, f, r.accountIDs[0], func(h map[string]any) bool {
			for _, model := range models {
				if mmAC42PathStatus(h, model, "chat_json") != want {
					return false
				}
			}
			return mmAC42PathStatus(h, acceptanceModel, "chat_json") == "normal"
		})
	}
	checkPaths("unverified")
	if len(f.mock.callsByKey(key)) != 1 || f.mock.challengeCount(key, "") != 0 {
		t.Fatal("unexpected extra traffic before first use")
	}
	f.mock.clearKey(key)
	f.mock.setDefault(key, fullchainHoldScenario)

	// Wait for each HTTP request to be written to the gateway before sampling
	// saturation. Starting 60 goroutines alone would not prove any contention.
	ctx, cancel := context.WithCancel(t.Context())
	var finished sync.WaitGroup
	defer func() {
		f.mock.releaseHold(key)
		cancel()
		finished.Wait()
	}()
	client := &http.Client{Timeout: 90 * time.Second}
	var statuses [requests]int
	var errs [requests]error
	prompt := func(i int) string { return fmt.Sprintf("MM-AC05-%03d", i) }
	send := func(from, to int) {
		t.Helper()
		written := make(chan error, to-from)
		for i := from; i < to; i++ {
			var sent sync.Once
			trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
				sent.Do(func() { written <- info.Err })
			}}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, f.gw.baseURL+"/v1/chat/completions",
				strings.NewReader(chatBody(models[i%len(models)], prompt(i))))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+r.apiKey)
			finished.Add(1)
			go func() {
				defer finished.Done()
				resp, err := client.Do(req)
				if err != nil {
					errs[i] = err
					return
				}
				defer resp.Body.Close()
				statuses[i] = resp.StatusCode
				_, errs[i] = io.Copy(io.Discard, resp.Body)
			}()
		}
		timeout := time.After(8 * time.Second)
		for i := from; i < to; i++ {
			select {
			case err := <-written:
				if err != nil {
					t.Fatalf("send request: %v", err)
				}
			case <-timeout:
				t.Fatalf("only %d of %d requests written to gateway", i-from, to-from)
			}
		}
	}
	send(0, capacity)
	mmWaitForHits(f, key, 1)
	mmWaitForHits(f, key, capacity)
	for _, model := range models {
		if got := len(f.mock.protocolCallsByKeyModel(key, model)); got != 4 {
			t.Fatalf("initial held calls for %s=%d, want 4", model, got)
		}
	}
	send(capacity, requests)
	time.Sleep(1500 * time.Millisecond)
	f.mock.setDefault(key, platformmock.ScenarioChatOK)
	releasedAt := time.Now()
	f.mock.releaseHold(key)
	finished.Wait()

	// Use recorded arrival times so an extra request immediately before
	// release cannot fit between the last observation and release.
	held, probes := 0, 0
	for _, call := range f.mock.callsByKey(key) {
		if call.At.Before(releasedAt) {
			held++
		}
	}
	f.mock.mu.Lock()
	for _, call := range f.mock.challenges {
		if call.Key == key && call.At.Before(releasedAt) {
			probes++
		}
	}
	f.mock.mu.Unlock()
	if held != capacity || probes != 0 {
		t.Fatalf("saturated source received %d business calls and %d probes before release", held, probes)
	}
	checkPaths("normal")

	// Waiting is budget-bound. A rejected follower must not have been sent,
	// and each success must have exactly one call on its own model.
	seen := make(map[string]string)
	for _, call := range f.mock.callsByKey(key) {
		var body struct{ Messages []struct{ Content string } }
		if err := json.Unmarshal([]byte(call.Body), &body); err != nil || len(body.Messages) != 1 {
			t.Fatalf("invalid business payload on %s", call.Model)
		}
		id := body.Messages[0].Content
		if _, ok := seen[id]; ok {
			t.Fatal("duplicate dispatch of a business request")
		}
		seen[id] = call.Model
	}
	successes := 0
	for i, status := range statuses {
		if errs[i] != nil {
			t.Fatalf("request %d: %v", i, errs[i])
		}
		if status == http.StatusOK {
			successes++
			if seen[prompt(i)] != models[i%len(models)] {
				t.Fatalf("missing or misrouted request %d", i)
			}
		} else if i < capacity || (status != http.StatusServiceUnavailable && status != http.StatusTooManyRequests) || seen[prompt(i)] != "" {
			t.Fatalf("unexpected rejection of request %d: status=%d", i, status)
		}
	}
	if len(seen) != successes {
		t.Fatalf("business calls=%d successful responses=%d", len(seen), successes)
	}
	// Once slots reopen, a still-unknown path may have qualified for one
	// coalesced assist. No path may generate one probe per follower.
	if resp := f.chatT(t, r.apiKey, chatBody(models[0], "after release")); resp.Status != http.StatusOK ||
		len(f.mock.callsByKey(key)) != successes+1 {
		t.Fatalf("fresh request after release: status=%d", resp.Status)
	}
	allowed := 0
	for _, model := range models {
		n := f.mock.challengeCount(key, model)
		if n > 1 {
			t.Fatalf("%d probes for %s after slot release", n, model)
		}
		allowed += n
	}
	if got := f.mock.challengeCount(key, ""); got != allowed {
		t.Fatalf("unexpected probes on other models: %d", got-allowed)
	}
	t.Logf("held=%d followers successful=%d/%d probes before release=0 after release=%d", capacity, successes-capacity, requests-capacity, allowed)
}
