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
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

type t387PriorityDriver struct{ *fakeDriver }

func (d *t387PriorityDriver) BuildGatewayUpstreamRequestParts(ctx context.Context, req *gatewaypreauth.GatewayRequest, account AccountCandidate, identity UsageIdentity, compat string) (PreparedRequestParts, error) {
	p, err := d.fakeDriver.BuildGatewayUpstreamRequestParts(ctx, req, account, identity, compat)
	p.EffectiveServiceTier = "priority"
	return p, err
}

// 相对于基础 chat/default/首轮组，本组同时变化模型、协议、档位与会话阶段；不归因于单一维度。
func TestT387LayeredCostPair(t *testing.T) {
	pricing := billing.FindProviderModelPricing("openai", "gpt-5.5")
	if pricing == nil {
		t.Fatal("gpt-5.5 静态目录无价")
	}
	contains := func(items []string, want string) bool {
		for _, item := range items {
			if item == want {
				return true
			}
		}
		return false
	}
	rates, hasTier := pricing.ServiceTierPrices["priority"]
	if !contains(pricing.SupportedAPIProtocols, "responses") || !contains(pricing.SupportedServiceTiers, "priority") || !hasTier || rates.InputUsdPer1M == nil || rates.OutputUsdPer1M == nil || rates.CachedInputUsdPer1M == nil || *rates.InputUsdPer1M != 12.5 || *rates.OutputUsdPer1M != 75 || *rates.CachedInputUsdPer1M != 1.25 {
		t.Fatalf("模型/协议/档位或价格不符: %+v", pricing)
	}
	for _, failHigh := range []bool{false, true} {
		for _, withRates := range []bool{false, true} {
			candidates := []gatewayhotquality.HotQualityCandidate{{AccountID: "low", AccountRuntimeKey: "rt-low", RouteScopeKey: "scope"}, {AccountID: "high", AccountRuntimeKey: "rt-high", RouteScopeKey: "scope", StableBindingOrder: 1}}
			var cacheRates map[string]gatewayhotquality.CacheRateWindow
			if withRates {
				cacheRates = map[string]gatewayhotquality.CacheRateWindow{"low": {InputTokens: 100000}, "high": {InputTokens: 100000, CacheReadTokens: 80000}}
			}
			decision, err := gatewayhotquality.DecideHotQualityCandidate(gatewayhotquality.DecideHotQualityCandidateInput[gatewayhotquality.HotQualityCandidate]{RouteScopeKey: "scope", Mode: gatewayhotquality.HotQualityModeCostFirst, Candidates: candidates, Base: func(c gatewayhotquality.HotQualityCandidate) gatewayhotquality.HotQualityCandidate { return c }, CacheRates: cacheRates})
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, c := range decision.OrderedCandidates {
				ids = append(ids, c.AccountID)
			}
			wantFirst := "low"
			if withRates {
				wantFirst = "high"
			}
			if len(ids) != 2 || ids[0] != wantFirst {
				t.Fatalf("排序=%v", ids)
			}
			var mu sync.Mutex
			var priorCalls, followCalls []string
			priorCost, followCost := 0.0, 0.0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model       string `json:"model"`
					Input       string `json:"input"`
					ServiceTier string `json:"service_tier"`
					Previous    string `json:"previous_response_id"`
					Stream      bool   `json:"stream"`
				}
				if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/v1/responses") || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("responses 方法/路径/类型不符: %s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("出站 JSON: %v", err)
					return
				}
				if body.Model != "gpt-5.5" || body.ServiceTier != "priority" || body.Stream || (body.Previous == "" && body.Input != "first") || (body.Previous != "" && (body.Previous != "resp-prior" || body.Input != "follow")) {
					t.Errorf("模型/档位/会话输入不符: %+v", body)
				}
				high := strings.HasPrefix(r.URL.Path, "/high/")
				if !high && !strings.HasPrefix(r.URL.Path, "/low/") {
					t.Errorf("未知账户路径 %s", r.URL.Path)
				}
				prior := body.Previous == ""
				input, output, cache := float64(100), float64(20), float64(0)
				if !prior && high {
					cache = 80
				}
				if !prior && high && failHigh {
					input, output, cache = 10, 0, 0
				}
				ci := billing.CostInput{ProviderCode: "openai", Model: body.Model, ServiceTier: body.ServiceTier, InputTokens: &input, OutputTokens: &output, CacheReadTokens: &cache}
				breakdown := billing.BuildCostBreakdown(pricing, ci)
				mu.Lock()
				if breakdown == nil || breakdown.AccountChargeUsd == nil || breakdown.ServiceTierPricingSource != billing.TierSourceTierSpecific {
					t.Errorf("缺少 priority 精确计价: %+v", breakdown)
				} else if prior {
					priorCost += *breakdown.AccountChargeUsd
				} else {
					followCost += *breakdown.AccountChargeUsd
				}
				if prior {
					priorCalls = append(priorCalls, r.URL.Path)
				} else {
					followCalls = append(followCalls, r.URL.Path)
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if !prior && high && failHigh {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"error":{"message":"mock failure"}}`)
					return
				}
				id := "resp-follow"
				if prior {
					id = "resp-prior"
				}
				_, _ = fmt.Fprintf(w, `{"id":%q,"object":"response","status":"completed","output":[]}`, id)
			}))
			engine, driver, _ := newTestEngine(t)
			driver.partsHeaders = map[string]string{"Content-Type": "application/json"}
			engine.Driver = &t387PriorityDriver{driver}
			engine.Config.RequestRealAttemptLimit = 2
			driver.urlByAccount = map[string][]string{"low": {server.URL + "/low/v1/responses"}, "high": {server.URL + "/high/v1/responses"}}
			run := func(input, previous string, accountIDs []string) (UpstreamDispatchResult, string) {
				body := map[string]any{"model": "gpt-5.5", "input": input, "service_tier": "priority", "stream": false}
				if previous != "" {
					body["previous_response_id"] = previous
				}
				raw, _ := json.Marshal(body)
				driver.partsBody = string(raw)
				req := newTestRequest(t, string(raw))
				req.HTTP = httptest.NewRequest("POST", "/v1/responses", nil)
				accounts := testAccounts(accountIDs...)
				for i := range accounts {
					accounts[i].SupportedModels = []string{"gpt-5.5"}
				}
				args := fastDispatchArgs(t, req, accounts)
				args.UsageContext.TraceID = "t387-layer-" + input
				args.WaitForRecoverableFailures = false
				args.Settings.SameAccountRetryFastFailMaxMs = 0
				result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
				if err != nil {
					t.Fatalf("%s 派发: %v", input, err)
				}
				if result.EffectiveServiceTier != "priority" || result.Response == nil || !result.Response.OK() {
					t.Fatalf("%s 实际档位/状态错误: %+v", input, result)
				}
				var bodyResult struct {
					ID string `json:"id"`
				}
				err = json.NewDecoder(result.Response.Body).Decode(&bodyResult)
				_ = result.Response.Body.Close()
				if result.ReleaseConcurrency != nil {
					result.ReleaseConcurrency()
				}
				if err != nil {
					t.Fatal(err)
				}
				return result, bodyResult.ID
			}
			_, priorID := run("first", "", []string{"low"})
			if priorID != "resp-prior" {
				t.Fatalf("前轮 ID=%s", priorID)
			}
			result, followID := run("follow", priorID, ids)
			server.Close()
			if followID != "resp-follow" {
				t.Fatalf("后轮 ID=%s", followID)
			}
			mu.Lock()
			priorSeen := append([]string(nil), priorCalls...)
			followSeen := append([]string(nil), followCalls...)
			pCost, fCost := priorCost, followCost
			mu.Unlock()
			wantWinner, wantFollow, wantCost := wantFirst, 1, 0.00275
			if withRates {
				wantCost = 0.00185
			}
			if withRates && failHigh {
				wantWinner, wantFollow, wantCost = "low", 2, 0.002875
			}
			if len(priorSeen) != 1 || priorSeen[0] != "/low/v1/responses" || len(followSeen) != wantFollow || followSeen[0] != "/"+wantFirst+"/v1/responses" || result.Account.ID != wantWinner || math.Abs(pCost-0.00275) > 1e-12 || math.Abs(fCost-wantCost) > 1e-12 {
				t.Fatalf("prior=%v follow=%v winner=%s costs=%.8f/%.8f want=%s/%.8f", priorSeen, followSeen, result.Account.ID, pCost, fCost, wantWinner, wantCost)
			}
			t.Logf("LAYER model=gpt-5.5 protocol=responses tier=priority stage=follow fail_high=%t rates=%t first=%s winner=%s prior_calls=1 follow_calls=%d prior_cost_usd=%.8f follow_cost_usd=%.8f session_known_cost_usd=%.8f", failHigh, withRates, wantFirst, result.Account.ID, len(followSeen), pCost, fCost, pCost+fCost)
		}
	}
}
