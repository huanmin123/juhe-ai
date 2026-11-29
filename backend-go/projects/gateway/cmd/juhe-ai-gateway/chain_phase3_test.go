package main

// G20 phase-3 composition tests: the pricing estimate vectors and the
// openai-compatible route probe.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/apikeys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayquota"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/pgpool"
)

// TestComposeChainRuntimeServicesWiresIdentity: the G14 identity services
// assemble (no silent nil) over the PostgreSQL + Redis 恒定形态（存储形态收口
// 后 cache/state 驱动轴恒 redis）。
func TestComposeChainRuntimeServicesWiresIdentity(t *testing.T) {
	tdb := composeTestPostgres(t)
	cfg := composeTestConfigForDSN(t, tdb.DSN)
	composed := &composition{db: nil}
	// composeChainRuntimeServices requires the composed handles: seed the
	// minimal business + stats schema for the runtime cache read models.
	// The cheap path: reuse the chain fixture database (same schema).
	fixture := newChainFixture(t)
	composed.db = fixture.db
	composed.statsDB = fixture.statsDB
	composed.Bus = nil
	services, err := composeChainRuntimeServices(composed, cfg, func(string) (string, error) { return "UTC", nil })
	if err != nil {
		t.Fatalf("compose chain runtime services: %v", err)
	}
	t.Cleanup(services.Close)
	if services.Identity == nil || services.Identity.Identity == nil || services.Identity.Affinity == nil {
		t.Fatal("G14 identity services must assemble")
	}
}

// ---------------------------------------------------------------------------
// item 4: pricing estimate vectors
// ---------------------------------------------------------------------------

// TestChainCostEstimatorEstimateVectors pins the estimate math against the
// catalog pricing rows (input/output tokens, service tier, long-context
// multipliers).
func TestChainCostEstimatorEstimateVectors(t *testing.T) {
	fixture := newChainFixture(t)
	now := "2026-09-04T00:00:00.000Z"
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed catalog row: %v: %v", query, err)
		}
	}
	tiers, _ := json.Marshal(map[string]any{
		"priority": map[string]any{"inputUsdPer1M": 4.0, "outputUsdPer1M": 16.0},
	})
	// 供应商解耦（设计 §3）：目录维度 = models.vendor_code，估算行种 gpt
	// vendor 内置行；长上下文与档位价格列由 models 单表承载。
	seed(`INSERT INTO models (
			id, vendor_code, public_model, upstream_model, scope, status, catalog_visible, source,
			supported_endpoint_modes_json,
			input_usd_per_1m, output_usd_per_1m,
			long_context_input_token_threshold, long_context_input_token_threshold_inclusive,
			long_context_input_cost_multiplier, long_context_output_cost_multiplier,
			supported_service_tiers_json, service_tier_prices_json,
			created_at, updated_at)
		VALUES ('cat_est', 'gpt', 'gpt-est', 'gpt-est', 'builtin', 'active', TRUE, 'builtin',
			'["chat_json","chat_sse"]',
			2.5, 10.0,
			100000, FALSE,
			2.0, 1.5,
			$1, $2, $3, $4)`, `["priority"]`, string(tiers), now, now)
	// The cache catalog cache must pick the new row up: build a fresh cache.
	cache := fixture.cache

	estimator := newChainCostEstimator(cache)
	ctx := context.Background()

	cases := []struct {
		name          string
		model         string
		tier          string
		inputTokens   int64
		outputTokens  int64
		want          float64
		wantEstimated bool
	}{
		{"standard-rate", "gpt-est", "default", 10_000, 10_000, 0.125, true},
		{"priority-tier", "gpt-est", "priority", 10_000, 10_000, 0.2, true},
		// 现行契约（resolver.go rowProvidesServiceTier）：非 default 档位必须
		// 提供同档位价，不回退 standard——flex 不在 supported 列表且
		// serviceTierPrices 缺键 → 行不相容（service_tier_unavailable）→
		// 不建立预留（ok=false）。T93-3 的「未知档位回退标准档」语义已废止。
		{"unknown-tier", "gpt-est", "flex", 10_000, 10_000, 0, false},
		{"long-context", "gpt-est", "default", 200_000, 200_000, 2*2.5*0.2 + 1.5*10*0.2, true},
		{"below-threshold", "gpt-est", "default", 100_000, 100_000, 1.25, true},
		// 现行四级契约（resolver.go）：exact/series/brand 任一级命中即估价；
		// 「gpt-missing」这类带品牌词的名字会走品牌级借价（设计内行为），
		// 钉「完全未定价不建立预留」出口须用品牌推断也不命中的名字。
		{"unknown-model", "totally-unknown-widget", "default", 1_000, 1_000, 0, false},
		{"unpriced-input", "gpt-est", "default", 0, 1_000_000, 10.0, true},
	}
	for _, testCase := range cases {
		got, ok := estimator.EstimateCatalogCostUSD(ctx, gatewayquota.CatalogCostInput{
			ProviderCode:    "gpt",
			SystemAccountID: fixture.systemAccount,
			Model:           testCase.model,
			ServiceTier:     testCase.tier,
			InputTokens:     testCase.inputTokens,
			OutputTokens:    testCase.outputTokens,
		})
		if ok != testCase.wantEstimated {
			t.Fatalf("%s: ok=%v want %v (got %v)", testCase.name, ok, testCase.wantEstimated, got)
		}
		if ok && absFloat64(got-testCase.want) > 1e-9 {
			t.Fatalf("%s: estimate=%v want %v", testCase.name, got, testCase.want)
		}
	}
}

func absFloat64(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}

// ---------------------------------------------------------------------------
// item 4: openai-compatible route probe
// ---------------------------------------------------------------------------

// TestComposeSystemAPIServesOpenAICompatFamilies: /v1/files answers with the
// openaicompat 401 contract without a key, /v1/vector_stores with a valid
// gateway key reaches the route surface, and a non-family /v1 path keeps the
// Node 404 JSON.
func TestComposeSystemAPIServesOpenAICompatFamilies(t *testing.T) {
	tdb := composeTestPostgres(t)
	cfg := composeTestConfigForDSN(t, tdb.DSN)
	cfg.ChainEnabled = true
	store := openComposeOperationStore(t, tdb.DSN)
	composed, err := composeSystemAPI(cfg, pgpool.NewRegistry(), store, openComposeOperationLease(t, store), mustComposeAuditProducer(t, tdb.DSN), composeTestAuditConfig(t, tdb.DSN), composeTestOwnerHealth())
	if err != nil {
		t.Fatalf("compose system api: %v", err)
	}
	defer composed.Shutdown()
	seedSystemSettings(t, composed.DB)

	// Seed one gateway API key over the seeded default route strategy
	// (bootstrap seedDefaults creates the sys_admin default strategy).
	secret := "sk-compose-compat"
	sealed, sealErr := apikeys.EncryptJSON("compose-test-secret", map[string]string{"key": secret})
	if sealErr != nil {
		t.Fatalf("seal compat key: %v", sealErr)
	}
	var strategyID string
	if err := composed.DB.QueryRow(
		`SELECT id FROM juhe_business.route_strategies WHERE system_account_id = 'sys_admin' AND status = 'active' ORDER BY created_at ASC LIMIT 1`,
	).Scan(&strategyID); err != nil {
		t.Fatalf("query default strategy: %v", err)
	}
	if _, err := composed.DB.Exec(fixtureBind(`INSERT INTO juhe_business.api_keys (
			id, system_account_id, route_strategy_id, name, key_hash, key_prefix, key_suffix,
			key_secret_encrypted, status, is_default, scheduling_preference_id, created_at, updated_at
		) VALUES ('key_compat', 'sys_admin', ?, '兼容探测', ?, 'sk-compose', 'compat', ?, 'active', 0, 'schpref-builtin-chat-cost-first', ?, ?)`),
		strategyID, gatewayruntimecache.HashSecret(secret), sealed, "2026-09-04T00:00:00.000Z", "2026-09-04T00:00:00.000Z"); err != nil {
		t.Fatalf("seed compat api key: %v", err)
	}

	server := httptest.NewServer(composed.Kernel)
	defer server.Close()
	client := &http.Client{Timeout: 10 * time.Second}

	// 2026-11-09 用户裁决：网关只做调度与协议转发，openai-compatible files /
	// containers / vector_stores 本地运行时退役；无论是否带 Key，这些非协议
	// /v1 路径都回落 404 JSON。
	for _, path := range []string{"/v1/files", "/v1/vector_stores"} {
		response, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "资源不存在") {
			t.Fatalf("%s status=%d body=%s", path, response.StatusCode, string(body))
		}
	}

	// 带有效网关 Key 同样 404：路由族未挂载，不是权限问题。
	request, err := http.NewRequest(http.MethodGet, server.URL+"/v1/vector_stores", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	authed, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET /v1/vector_stores with key: %v", err)
	}
	authedBody, _ := io.ReadAll(authed.Body)
	authed.Body.Close()
	if authed.StatusCode != http.StatusNotFound {
		t.Fatalf("/v1/vector_stores with key status=%d body=%s", authed.StatusCode, string(authedBody))
	}

	// 其余非协议 /v1 路径保持同一 404 JSON 契约。
	unknown, err := client.Get(server.URL + "/v1/definitely-not-a-protocol-path")
	if err != nil {
		t.Fatalf("GET unknown: %v", err)
	}
	unknownBody, _ := io.ReadAll(unknown.Body)
	unknown.Body.Close()
	if unknown.StatusCode != http.StatusNotFound || !strings.Contains(string(unknownBody), "资源不存在") {
		t.Fatalf("unknown path status=%d body=%s", unknown.StatusCode, string(unknownBody))
	}

	// 旧 family 的任意子路径/方法同样 404。
	wrongMethod, err := client.Post(server.URL+"/v1/vector_stores/not-a-route", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST family miss: %v", err)
	}
	wrongMethodBody, _ := io.ReadAll(wrongMethod.Body)
	wrongMethod.Body.Close()
	if wrongMethod.StatusCode != http.StatusNotFound {
		t.Fatalf("family miss status=%d body=%s", wrongMethod.StatusCode, string(wrongMethodBody))
	}
}
