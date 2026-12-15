package gatewaydispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

// 真实 cost-first 决策接真实派发引擎；计价用量是明确设定的模拟数据，不声称由响应或生产账单采得。
func TestT387CostFirstPairedDispatch(t *testing.T) {
	for _, load := range []struct {
		name, text   string
		input, cache float64
	}{
		{"short", "hi", 100, 80},
		{"long", strings.Repeat("long-load-", 100), 1000, 800},
	} {
		payload, err := json.Marshal(map[string]any{"model": "gpt-5.6-sol", "messages": []map[string]string{{"role": "user", "content": load.text}}, "stream": false})
		if err != nil {
			t.Fatal(err)
		}
		for _, failHigh := range []bool{false, true} {
			for _, withRates := range []bool{false, true} {
				candidates := []gatewayhotquality.HotQualityCandidate{
					{AccountID: "low", AccountRuntimeKey: "rt-low", RouteScopeKey: "scope", StableBindingOrder: 0},
					{AccountID: "high", AccountRuntimeKey: "rt-high", RouteScopeKey: "scope", StableBindingOrder: 1},
				}
				var rates map[string]gatewayhotquality.CacheRateWindow
				if withRates {
					rates = map[string]gatewayhotquality.CacheRateWindow{"low": {InputTokens: 100000, CacheReadTokens: 0}, "high": {InputTokens: 100000, CacheReadTokens: 80000}}
				}
				decision, err := gatewayhotquality.DecideHotQualityCandidate(gatewayhotquality.DecideHotQualityCandidateInput[gatewayhotquality.HotQualityCandidate]{RouteScopeKey: "scope", Mode: gatewayhotquality.HotQualityModeCostFirst, Candidates: candidates, Base: func(c gatewayhotquality.HotQualityCandidate) gatewayhotquality.HotQualityCandidate { return c }, CacheRates: rates})
				if err != nil {
					t.Fatal(err)
				}
				ids := []string{}
				for _, c := range decision.OrderedCandidates {
					ids = append(ids, c.AccountID)
				}
				if len(ids) != 2 || (withRates && ids[0] != "high") || (!withRates && ids[0] != "low") {
					t.Fatalf("排序=%v withRates=%v", ids, withRates)
				}
				var mu sync.Mutex
				var observed []string
				cost := float64(0)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					t387AssertChatRequest(t, r, load.text)
					high := r.URL.Path == "/high/v1/chat/completions"
					if !high && r.URL.Path != "/low/v1/chat/completions" {
						t.Errorf("未知账户路径: %s", r.URL.Path)
					}
					in, out, cache := load.input, float64(20), float64(0)
					if high {
						cache = load.cache
					}
					if high && failHigh {
						in, out, cache = 10, 0, 0
					}
					c := billing.EstimateProviderCostUsd(billing.CostInput{ProviderCode: "openai", Model: "gpt-5.6-sol", ServiceTier: "default", InputTokens: &in, OutputTokens: &out, CacheReadTokens: &cache})
					mu.Lock()
					observed = append(observed, r.URL.Path)
					if c == nil {
						t.Error("模拟目录价不可用")
					} else {
						cost += *c
					}
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if high && failHigh {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, `{"error":{"message":"mock failure"}}`)
						return
					}
					_, _ = io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
				}))
				engine, driver, _ := newTestEngine(t)
				driver.partsHeaders = map[string]string{"Content-Type": "application/json"}
				engine.Config.RequestRealAttemptLimit = 2
				driver.partsBody = string(payload)
				driver.urlByAccount = map[string][]string{"low": {server.URL + "/low/v1/chat/completions"}, "high": {server.URL + "/high/v1/chat/completions"}}
				accounts := testAccounts(ids...)
				for i := range accounts {
					accounts[i].SupportedModels = []string{"gpt-5.6-sol"}
				}
				args := fastDispatchArgs(t, newTestRequest(t, string(payload)), accounts)
				args.UsageContext.TraceID = fmt.Sprintf("t387-pair-%s-%t-%t", load.name, failHigh, withRates)
				args.WaitForRecoverableFailures = false
				args.Settings.SameAccountRetryFastFailMaxMs = 0
				result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
				if err != nil {
					server.Close()
					t.Fatal(err)
				}
				if result.Response == nil || !result.Response.OK() {
					server.Close()
					t.Fatal("未收到成功响应")
				}
				_, err = io.Copy(io.Discard, result.Response.Body)
				_ = result.Response.Body.Close()
				if result.ReleaseConcurrency != nil {
					result.ReleaseConcurrency()
				}
				server.Close()
				if err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				calls := len(observed)
				first := ""
				if calls > 0 {
					first = observed[0]
				}
				gotCost := cost
				mu.Unlock()
				wantCalls, wantWinner := 1, ids[0]
				wantCost := (load.input*4 + 20*20) / 1_000_000
				if withRates {
					wantCost = ((load.input-load.cache)*4 + load.cache*0.4 + 20*20) / 1_000_000
				}
				if withRates && failHigh {
					wantCalls = 2
					wantWinner = "low"
					wantCost = (load.input*4 + 20*20 + 10*4) / 1_000_000
				}
				if calls != wantCalls || first != "/"+ids[0]+"/v1/chat/completions" || result.Account.ID != wantWinner || int(args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()) != calls || math.Abs(gotCost-wantCost) > 1e-12 {
					t.Fatalf("load=%s rates=%t fail=%t observed=%v winner=%s calls=%d cost=%.12f wantWinner=%s calls=%d cost=%.12f", load.name, withRates, failHigh, observed, result.Account.ID, calls, gotCost, wantWinner, wantCalls, wantCost)
				}
				t.Logf("PAIRED load=%s fail_high=%t rates=%t first=%s winner=%s calls=%d success=true known_cost_usd=%.10f", load.name, failHigh, withRates, ids[0], result.Account.ID, calls, gotCost)
			}
		}
	}
}
