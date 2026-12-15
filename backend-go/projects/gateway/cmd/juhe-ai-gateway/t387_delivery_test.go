package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

// TestT387ClientDeliveryBudgetComparison 只比较真实本地网关请求的客户交付与
// 上游出站与静态目录估价。每个预算和场景装配独立网关运行态，数据库只初始化
// 一次；同号重试和慢失败原地重试均设为零。四类固定输入：首发健康、跨组
// 挽救、两组传输失败、上游已返回 200 但正文未完整交付。
type t387Attempt struct {
	model, tier, kind string
	input, output     float64
}

func t387Estimate(t *testing.T, attempt t387Attempt) float64 {
	t.Helper()
	cost := billing.EstimateProviderCostUsd(billing.CostInput{
		ProviderCode: "openai", Model: attempt.model, ServiceTier: attempt.tier,
		InputTokens: &attempt.input, OutputTokens: &attempt.output,
	})
	if cost == nil {
		t.Fatalf("无目录价: model=%s tier=%s", attempt.model, attempt.tier)
	}
	return *cost
}

func TestT387ClientDeliveryBudgetComparison(t *testing.T) {
	fixture := newChainFixture(t)
	shortenChainWaitBudgets(t, fixture)
	// 精简组合夹具尚未写入该兼容默认项；显式补齐 sys_admin 行，之后
	// 与已有行一样更新并检查受影响行数。
	if _, err := fixture.db.Exec(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'sameAccountRetryFastFailMaxMs', '0', '2026-09-04T00:00:00.000Z')
		ON CONFLICT (system_account_id, key) DO NOTHING`); err != nil {
		t.Fatalf("补齐同号重试设置: %v", err)
	}
	for _, key := range []string{"temporaryUnschedulableRetryAttempts", "sameAccountRetryFastFailMaxMs"} {
		result, err := fixture.db.Exec(fixtureBind(`UPDATE system_settings SET value_json = '0' WHERE key = ?`), key)
		if err != nil {
			t.Fatalf("关闭同号重试 %s: %v", key, err)
		}
		if count, err := result.RowsAffected(); err != nil || count == 0 {
			t.Fatalf("设置 %s 未更新: count=%d err=%v", key, count, err)
		}
	}
	settings, err := fixture.cache.ReadCachedGatewaySettingsAsync(context.Background())
	if err != nil || settings.TemporaryUnschedulableRetryAttempts != 0 || settings.SameAccountRetryFastFailMaxMs != 0 {
		t.Fatalf("同号重试设置读取不符: attempts=%d threshold=%d err=%v", settings.TemporaryUnschedulableRetryAttempts, settings.SameAccountRetryFastFailMaxMs, err)
	}
	const model = "gpt-5.6-sol"
	pricing := billing.FindProviderModelPricing("openai", model)
	if pricing == nil {
		t.Fatal("静态目录缺少模型")
	}
	if _, ok := pricing.ServiceTierPrices["priority"]; !ok {
		t.Fatal("静态目录缺少 priority 价格")
	}
	var mode atomic.Int64
	var firstHits, secondHits atomic.Int64
	var attemptsMu sync.Mutex
	var attempts []t387Attempt
	record := func(r *http.Request, kind string) {
		var request struct {
			Model       string `json:"model"`
			ServiceTier string `json:"service_tier"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("上游请求 JSON: %v", err)
			return
		}
		a := t387Attempt{model: request.Model, tier: request.ServiceTier, kind: kind}
		switch kind {
		case "response_usage":
			a.input, a.output = 1200, 300
		case "assumed_failure_usage":
			a.input, a.output = 600, 100
		}
		attemptsMu.Lock()
		attempts = append(attempts, a)
		attemptsMu.Unlock()
	}
	sendSuccess := func(w http.ResponseWriter, content string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-t387","object":"chat.completion","model":"gpt-5.6-sol","choices":[{"index":0,"message":{"role":"assistant","content":"%s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":300,"total_tokens":1500}}`, content)
	}
	closeBeforeHeaders := func(w http.ResponseWriter) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("上游不支持 hijack")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("上游 hijack: %v", err)
			return
		}
		_ = conn.Close()
	}
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHits.Add(1)
		kind := "missing_usage"
		if mode.Load() == 0 {
			kind = "response_usage"
		}
		if mode.Load() == 1 {
			kind = "assumed_failure_usage"
		}
		record(r, kind)
		switch mode.Load() {
		case 0:
			sendSuccess(w, "t387-healthy")
		case 3:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"partial":`))
		default:
			closeBeforeHeaders(w)
		}
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		kind := "missing_usage"
		if mode.Load() == 1 {
			kind = "response_usage"
		}
		record(r, kind)
		if mode.Load() == 1 {
			sendSuccess(w, "t387-rescued")
			return
		}
		closeBeforeHeaders(w)
	}))
	defer second.Close()
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, first.URL)
	w1vSeedPlainGroup(t, fixture, "group_t387_fb", second.URL)
	// 请求模型即实际上游模型；避免使用只在测试夹具存在的 gpt-test 假价。
	if _, err := fixture.db.Exec(`UPDATE models SET public_model='gpt-5.6-sol', upstream_model='gpt-5.6-sol' WHERE id='mdl_gpt-test'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec(`UPDATE account_supported_models SET upstream_model='gpt-5.6-sol' WHERE account_id IN ('acc_1', 'acc_group_t387_fb')`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at) VALUES ('rsg_t387', 'rs_1', ?, 'group_t387_fb', 1, 1, 'active', ?)`), fixture.systemAccount, "2026-09-04T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	scenarios := []struct {
		name    string
		mode    int64
		content string
	}{
		{name: "healthy_first", mode: 0, content: "t387-healthy"},
		{name: "fallback_rescue", mode: 1, content: "t387-rescued"},
		{name: "both_transport_fail", mode: 2},
		{name: "upstream_200_incomplete", mode: 3},
	}
	for _, tier := range []string{"default", "priority"} {
		for _, budget := range []int{1, 2, 3, 4, 8, 16, 32, 64} {
			t.Run(fmt.Sprintf("%s/budget_%d", tier, budget), func(t *testing.T) {
				delivered, totalOut, knownFailures, missingUsage := 0, int64(0), 0, 0
				knownTotal := 0.0
				for _, scenario := range scenarios {
					t.Run(scenario.name, func(t *testing.T) {
						mode.Store(scenario.mode)
						firstHits.Store(0)
						secondHits.Store(0)
						attemptsMu.Lock()
						attempts = nil
						attemptsMu.Unlock()
						deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool"))
						deps.RequestRealAttemptLimit = budget
						chain, shutdown, err := composeGatewayChain(deps)
						if err != nil {
							t.Fatalf("compose: %v", err)
						}
						defer shutdown()
						server := httptest.NewServer(chain)
						defer server.Close()
						started := time.Now()
						request := fmt.Sprintf(`{"model":"%s","service_tier":"%s","messages":[{"role":"user","content":"t387-fixed"}]}`, model, tier)
						status, body := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret, request)
						elapsed := time.Since(started)
						a, b := firstHits.Load(), secondHits.Load()
						wantDelivery := scenario.mode == 0 || (scenario.mode == 1 && budget >= 2)
						gotDelivery := status == http.StatusOK && scenario.content != "" && strings.Contains(body, scenario.content)
						if gotDelivery != wantDelivery {
							t.Fatalf("tier=%s 预算=%d 场景=%s status=%d body=%s 交付=%v want=%v", tier, budget, scenario.name, status, body, gotDelivery, wantDelivery)
						}
						if !wantDelivery && status == http.StatusOK {
							t.Fatalf("意外 200: %s", body)
						}
						wantB := int64(0)
						if (scenario.mode == 1 || scenario.mode == 2) && budget >= 2 {
							wantB = 1
						}
						if a != 1 || b != wantB {
							t.Fatalf("A 出站=%d B 出站=%d want=1,%d", a, b, wantB)
						}
						attemptsMu.Lock()
						actual := append([]t387Attempt(nil), attempts...)
						attemptsMu.Unlock()
						if len(actual) != int(a+b) {
							t.Fatalf("出站记录=%d want=%d", len(actual), a+b)
						}
						caseCost := 0.0
						for _, attempt := range actual {
							if attempt.model != model || attempt.tier != tier {
								t.Fatalf("实际出站 model=%q tier=%q，要求 %q/%q", attempt.model, attempt.tier, model, tier)
							}
							switch attempt.kind {
							case "response_usage":
								caseCost += t387Estimate(t, attempt)
							case "assumed_failure_usage":
								knownFailures++
								caseCost += t387Estimate(t, attempt)
							case "missing_usage":
								missingUsage++
							default:
								t.Fatalf("未知用量证据 %q", attempt.kind)
							}
						}
						totalOut += a + b
						knownTotal += caseCost
						if gotDelivery {
							delivered++
						}
						t.Logf("tier=%s budget=%d case=%s status=%d A=%d B=%d delivered=%t elapsed_ms=%.3f model=%s known_cost_usd=%.9f usage_evidence=%+v", tier, budget, scenario.name, status, a, b, gotDelivery, float64(elapsed.Microseconds())/1000, model, caseCost, actual)
					})
				}
				wantDelivered, wantOut, wantMissing := 1, int64(4), 2
				if budget >= 2 {
					wantDelivered, wantOut, wantMissing = 2, 6, 3
				}
				if delivered != wantDelivered || totalOut != wantOut || knownFailures != 1 || missingUsage != wantMissing {
					t.Fatalf("tier=%s budget=%d success=%d outbound=%d known_failed=%d missing=%d", tier, budget, delivered, totalOut, knownFailures, missingUsage)
				}
				successCost := t387Estimate(t, t387Attempt{model: model, tier: tier, input: 1200, output: 300})
				failureCost := t387Estimate(t, t387Attempt{model: model, tier: tier, input: 600, output: 100})
				wantTotal := float64(wantDelivered)*successCost + failureCost
				if math.Abs(knownTotal-wantTotal) > 1e-12 {
					t.Fatalf("费用不可复算: got=%.12f want=%.12f", knownTotal, wantTotal)
				}
				t.Logf("tier=%s budget=%d unique_deliveries=%d outbound=%d known_failed=%d missing_usage=%d known_total_usd=%.9f known_cost_per_delivery_usd=%.9f pricing=static_openai model=%s failed_usage=mock_side_channel_assumption", tier, budget, delivered, totalOut, knownFailures, missingUsage, knownTotal, knownTotal/float64(delivered), model)
			})
		}
	}
}

func TestT387DeliveryPricingFixture(t *testing.T) {
	const model = "gpt-5.6-sol"
	pricing := billing.FindProviderModelPricing("openai", model)
	if pricing == nil {
		t.Fatal("静态目录缺少模型")
	}
	if _, ok := pricing.ServiceTierPrices["priority"]; !ok {
		t.Fatal("静态目录缺少 priority 价格")
	}
	for _, tier := range []string{"default", "priority"} {
		success := t387Estimate(t, t387Attempt{model: model, tier: tier, input: 1200, output: 300})
		failure := t387Estimate(t, t387Attempt{model: model, tier: tier, input: 600, output: 100})
		if success <= 0 || failure <= 0 {
			t.Fatalf("tier=%s invalid cost success=%v failure=%v", tier, success, failure)
		}
		t.Logf("tier=%s model=%s success_cost_usd=%.9f assumed_failure_cost_usd=%.9f", tier, model, success, failure)
	}
}
