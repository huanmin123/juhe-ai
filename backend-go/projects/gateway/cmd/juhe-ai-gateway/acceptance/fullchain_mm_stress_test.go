package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

// Reuse one physical source through three bursts. The second burst competes
// with a real jobs probe. The third must be able to use every slot again.
func TestMMStressMixedRecovery(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	const capacity = 24
	r := f.newRoute("MM-stress", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{extra: map[string]any{
			"healthCheckModel": fullchainProbeModel, "backgroundProbeEnabled": true, "concurrencyLimit": capacity,
		}}},
	}}, nil, nil)
	key, id := r.upstreamKeys[0], r.accountIDs[0]
	options, err := redis.ParseURL(f.gw.redisURL)
	if err != nil {
		t.Fatal("invalid acceptance redis URL")
	}
	client := redis.NewClient(options)
	defer client.Close()
	prefix := accountcapacity.NewKeys("", rediscfg.DomainNamespace(f.gw.redisNamespace, rediscfg.DomainConcurrency), "").Account(id)
	sample := func(stage string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		counts := make(map[string]int64)
		for _, suffix := range []string{":slots", ":slots:text", ":waiters", ":ahead"} {
			n, err := client.ZCard(ctx, prefix+suffix).Result()
			if err != nil {
				t.Fatal(err)
			}
			counts[suffix] = n
		}
		ttl, err := client.PTTL(ctx, prefix+":probe").Result()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("stage=%s redis=%v probeTTL=%v", stage, counts, ttl)
	}
	for _, model := range []string{acceptanceModel, fullchainProbeModel} {
		if resp := f.chatT(t, r.apiKey, chatBody(model, "warm")); resp.Status != http.StatusOK {
			t.Fatalf("warm %s status=%d", model, resp.Status)
		}
	}
	check := func(stream string) {
		t.Helper()
		waitMMAC42Health(t, f, id, func(h map[string]any) bool {
			return mmAC42PathStatus(h, acceptanceModel, "chat_json") == "normal" &&
				mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal" &&
				mmAC42PathStatus(h, acceptanceModel, "chat_sse") == stream &&
				mmAC42PathStatus(h, fullchainProbeModel, "chat_sse") == "unverified"
		})
	}
	check("unverified")
	f.mock.clearKey(key)
	mmStressWave(t, f, r, capacity, 160, 32, 0)
	check("unverified")
	sample("after_cancel")

	f.mock.clearKey(key)
	// B's independent JSON cross-check must finish before the source can
	// acquire a new automatic slot for A's SSE recovery.
	f.mock.setChallenge(key, fullchainHoldSSEChallenge)
	defer f.mock.releaseHold(key)
	mmAutoIsolate(t, f, r, 0, acceptanceModel)
	mmWaitForDemandProbe(t, f, key, fullchainProbeModel)
	sample("cross_check")
	mmAutoWaitProbe(t, f, key, acceptanceModel)
	sample("recovery")
	check("isolated")
	mmStressWave(t, f, r, capacity, 256, 48, 1)
	mmAutoResumeAfterProbe(t, f, r, 0, acceptanceModel)
	check("normal")
	sample("after_recovery")

	f.mock.clearKey(key)
	mmStressWave(t, f, r, capacity, 320, 0, 0)
	check("normal")
	sample("after_peak")
	if status := str(f.accountSnapshot(id)["status"]); status != "active" {
		t.Fatalf("account after stress status=%q", status)
	}
}

// TestMMStressNoHoldBaseline separates gateway and upstream time. The mixed
// test intentionally holds 24 upstream calls, so its end-to-end P95 is not a
// capacity SLO. This control keeps the same account limit and request burst
// with an immediately responding mock upstream.
func TestMMStressNoHoldBaseline(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"sameAccountRetryFastFailMaxMs": 0,
	}, wantStatus(http.StatusOK))
	const capacity, total = 24, 320
	r := f.newRoute("MM-stress-baseline", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{extra: map[string]any{
			"healthCheckModel": fullchainProbeModel, "backgroundProbeEnabled": false,
			"concurrencyLimit": capacity,
		}}},
	}}, nil, nil)
	key := r.upstreamKeys[0]
	for _, model := range []string{acceptanceModel, fullchainProbeModel} {
		if resp := f.chatT(t, r.apiKey, chatBody(model, "baseline-warm")); resp.Status != http.StatusOK {
			t.Fatalf("warm %s status=%d", model, resp.Status)
		}
	}
	waitMMAC42Health(t, f, r.accountIDs[0], func(h map[string]any) bool {
		return mmAC42PathStatus(h, acceptanceModel, "chat_json") == "normal" &&
			mmAC42PathStatus(h, fullchainProbeModel, "chat_json") == "normal"
	})
	f.mock.clearKey(key)
	f.mock.setDefault(key, platformmock.ScenarioChatOK)
	type sample struct{ total, write, firstByte time.Duration }
	results := make([]sample, total)
	starts := make([]time.Time, total)
	start := make(chan struct{})
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 90 * time.Second}
	for i := 0; i < total; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			begin := time.Now()
			starts[i] = begin
			var wrote, first time.Time
			trace := &httptrace.ClientTrace{
				WroteRequest:         func(httptrace.WroteRequestInfo) { wrote = time.Now() },
				GotFirstResponseByte: func() { first = time.Now() },
			}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodPost,
				f.gw.baseURL+"/v1/chat/completions", strings.NewReader(chatBody([]string{acceptanceModel, fullchainProbeModel}[i%2], fmt.Sprintf("baseline-%03d", i))))
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+r.apiKey)
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || readErr != nil || !json.Valid(body) {
				t.Errorf("request %d status=%d read=%v", i, resp.StatusCode, readErr)
			}
			results[i] = sample{time.Since(begin), wrote.Sub(begin), first.Sub(begin)}
		}()
	}
	close(start)
	wg.Wait()
	if got := len(f.mock.callsByKey(key)); got != total {
		t.Fatalf("baseline upstream calls=%d want=%d", got, total)
	}
	percentile := func(values []time.Duration, p int) time.Duration {
		slices.Sort(values)
		return values[(p*len(values)-1)/100]
	}
	totals, writes, firstBytes := make([]time.Duration, total), make([]time.Duration, total), make([]time.Duration, total)
	for i, result := range results {
		totals[i], writes[i], firstBytes[i] = result.total, result.write, result.firstByte
	}
	upstream := make([]time.Duration, 0, total)
	for _, call := range f.mock.callsByKey(key) {
		var body struct{ Messages []struct{ Content string } }
		if json.Unmarshal([]byte(call.Body), &body) == nil && len(body.Messages) == 1 {
			var index int
			if _, err := fmt.Sscanf(body.Messages[0].Content, "baseline-%03d", &index); err == nil && index >= 0 && index < total && !starts[index].IsZero() {
				upstream = append(upstream, call.At.Sub(starts[index]))
			}
		}
	}
	if len(upstream) != total {
		t.Fatalf("baseline upstream timing samples=%d want=%d", len(upstream), total)
	}
	metrics := scrapeGatewayMetrics(t, f)
	t.Logf("baseline total p50=%s p95=%s write p50=%s p95=%s upstream-received p50=%s p95=%s first-byte p50=%s p95=%s metrics_wait_lines=%d",
		percentile(totals, 50), percentile(totals, 95), percentile(writes, 50), percentile(writes, 95),
		percentile(upstream, 50), percentile(upstream, 95), percentile(firstBytes, 50), percentile(firstBytes, 95), strings.Count(metrics, "account_concurrency_wait_ms"))
	for _, line := range strings.Split(metrics, "\n") {
		if strings.Contains(line, "juhe_ai_gateway_stage_duration_ms_") || strings.Contains(line, "juhe_ai_gateway_account_concurrency_wait_ms_") || strings.Contains(line, "juhe_ai_gateway_redis_pool_") || strings.Contains(line, "juhe_ai_gateway_redis_server_") {
			t.Log(line)
		}
	}
}

func mmStressWave(t *testing.T, f *fullchainFixture, r fullchainRoute, capacity, total, cancellations, probes int) {
	t.Helper()
	key := r.upstreamKeys[0]
	base := len(f.mock.callsByKey(key))
	held := capacity - probes
	f.mock.setDefault(key, fullchainHoldScenario)
	ctx, cancel := context.WithCancel(t.Context())
	queued, cancelQueued := context.WithCancel(ctx)
	client := &http.Client{Timeout: 90 * time.Second}
	var pending sync.WaitGroup
	defer func() {
		f.mock.releaseHold(key)
		cancelQueued()
		cancel()
		pending.Wait()
	}()
	type result struct {
		status   int
		err      error
		elapsed  time.Duration
		complete bool
	}
	results := make([]result, total)
	models := []string{acceptanceModel, fullchainProbeModel}
	prompt := func(i int) string { return fmt.Sprintf("stress-%d-%03d", total, i) }
	drop := func(i int) bool { return i >= held && i < held+cancellations }
	// The queued cohort is canceled only after every request has been
	// written to the gateway, while the upstream is still saturated.
	send := func(from, to int) {
		t.Helper()
		written := make(chan error, to-from)
		start := make(chan struct{})
		for i := from; i < to; i++ {
			c := ctx
			if drop(i) {
				c = queued
			}
			var once sync.Once
			trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
				once.Do(func() { written <- info.Err })
			}}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(c, trace), http.MethodPost,
				f.gw.baseURL+"/v1/chat/completions", strings.NewReader(chatBody(models[i%len(models)], prompt(i))))
			if err != nil {
				close(start)
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+r.apiKey)
			pending.Add(1)
			go func() {
				defer pending.Done()
				<-start
				begin := time.Now()
				resp, err := client.Do(req)
				if err == nil {
					results[i].status = resp.StatusCode
					var raw []byte
					raw, err = io.ReadAll(resp.Body)
					resp.Body.Close()
					results[i].complete = json.Valid(raw) && strings.Contains(string(raw), "MOCK-OK reply")
				}
				results[i].err = err
				results[i].elapsed = time.Since(begin)
			}()
		}
		close(start)
		timeout := time.After(10 * time.Second)
		for i := from; i < to; i++ {
			select {
			case err := <-written:
				if err != nil {
					t.Fatalf("write request: %v", err)
				}
			case <-timeout:
				t.Fatalf("only %d/%d requests written", i-from, to-from)
			}
		}
	}
	send(0, held)
	mmWaitForHits(f, key, base+held)
	if got := len(f.mock.callsByKey(key)) - base; got != held {
		t.Fatalf("held business calls=%d want=%d", got, held)
	}
	send(held, total)
	time.Sleep(350 * time.Millisecond)
	cancelQueued()
	time.Sleep(500 * time.Millisecond)
	f.mock.setDefault(key, platformmock.ScenarioChatOK)
	released := time.Now()
	f.mock.releaseHold(key)
	pending.Wait()

	seen := make(map[string]string)
	before := 0
	for _, call := range f.mock.callsByKey(key)[base:] {
		if call.At.Before(released) {
			before++
		}
		var body struct{ Messages []struct{ Content string } }
		if err := json.Unmarshal([]byte(call.Body), &body); err != nil || len(body.Messages) != 1 {
			t.Fatal("unexpected upstream payload")
		}
		id := body.Messages[0].Content
		if _, ok := seen[id]; ok {
			t.Fatal("duplicate upstream business request")
		}
		seen[id] = call.Model
	}
	if n := f.mock.challengeCount(key, ""); before != held || n != 2*probes || f.mock.challengeCount(key, fullchainProbeModel) != probes {
		t.Fatalf("before release business=%d want=%d; total cross-checks and recovery probes=%d want=%d", before, held, n, 2*probes)
	}
	statuses := map[int]int{}
	var durations []time.Duration
	canceled := 0
	for i, result := range results {
		sent := seen[prompt(i)]
		if drop(i) {
			if !errors.Is(result.err, context.Canceled) || sent != "" {
				t.Fatalf("queued cancellation %d err=%v status=%d sent=%t", i, result.err, result.status, sent != "")
			}
			canceled++
			continue
		}
		if result.err != nil {
			t.Fatalf("request %d: %v", i, result.err)
		}
		statuses[result.status]++
		switch result.status {
		case http.StatusOK:
			if !result.complete {
				t.Fatalf("incomplete response to request %d", i)
			}
			if sent != models[i%len(models)] {
				t.Fatalf("request %d missing or dispatched on wrong model", i)
			}
			durations = append(durations, result.elapsed)
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			if i < held || sent != "" {
				t.Fatalf("rejected request %d was dispatched", i)
			}
		default:
			t.Fatalf("unexpected status %d on request %d", result.status, i)
		}
	}
	if len(seen) != len(durations) || len(durations) <= held {
		t.Fatalf("expected successful followers with exactly one dispatch per success: statuses=%v calls=%d", statuses, len(seen))
	}
	slices.Sort(durations)
	t.Logf("total=%d held=%d probes=%d canceled=%d statuses=%v upstream=%d success p95=%s max=%s",
		total, before, probes, canceled, statuses, len(seen), durations[(95*len(durations)-1)/100], durations[len(durations)-1])
	// Capacity denials are different from lost or duplicated calls, but
	// this short, bounded hold must still allow every live client to finish.
	if len(durations)+canceled != total {
		t.Fatalf("unexpected admission failures after releasing saturated source: %v", statuses)
	}
}
