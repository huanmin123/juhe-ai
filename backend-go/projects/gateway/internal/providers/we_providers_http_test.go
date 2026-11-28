package providers

import (
	"net/http"
	"testing"
)

// ---------------------------------------------------------------------------
// 内置模型 PATCH：价格白名单与只读字段
// ---------------------------------------------------------------------------

// TestWeProvidersPatchBuiltInModelFullConfiguration pins the built-in PATCH
// contract after P5c1: every price column is writable (normalization and
// manual-override source migration retained), while identity, official
// capability declarations and status/visibility stay read-only.
func TestWeProvidersPatchBuiltInModelFullConfiguration(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	updatedAt := env.builtinUpdatedAtOf(t, "cat-2")
	body := `{"expectedUpdatedAt":"` + updatedAt + `",` +
		`"inputUsdPer1M":2.5,"outputUsdPer1M":10,"cachedInputUsdPer1M":1.25,` +
		`"cacheWriteUsdPer1M":3.25,"cacheWrite1hUsdPer1M":5,"cacheStorageUsdPer1MPerHour":0.5,` +
		`"serviceTierPrices":{"priority":{"inputUsdPer1M":12,"outputUsdPer1M":24,"audioInputUsdPer1M":30}},` +
		`"imageInputUsdPer1M":5,"imageOutputUsdPer1M":20,"audioInputUsdPer1M":7,` +
		`"audioOutputUsdPer1M":28,"outputUsdPerImage":0.05}`
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-2", body)
	if code != http.StatusOK {
		t.Fatalf("价格补丁: %d %v", code, patched)
	}
	result := dataMap(t, patched)
	if result["id"] != "cat-2" || result["updatedAt"] == updatedAt {
		t.Fatalf("patch result: %v", result)
	}

	// 价格列已按归一化语义落库；只读配置列维持种子形态。
	var mode, tiersJSON, effortsJSON, defaultEffort string
	var maxOutput any
	var imageInput float64
	var tierPricesJSON string
	var source, status string
	var catalogVisible bool
	if err := env.db.QueryRow(`SELECT supported_endpoint_modes_json, supported_service_tiers_json, supported_reasoning_efforts_json,
		default_reasoning_effort, max_output_tokens, image_input_usd_per_1m, service_tier_prices_json, source, status, catalog_visible
		FROM models WHERE id = 'cat-2'`).Scan(&mode, &tiersJSON, &effortsJSON, &defaultEffort, &maxOutput, &imageInput,
		&tierPricesJSON, &source, &status, &catalogVisible); err != nil {
		t.Fatal(err)
	}
	if mode != `["chat_json","chat_sse","responses_json","responses_sse"]` || tiersJSON != `["priority","flex"]` ||
		effortsJSON != `["low","medium"]` || defaultEffort != "medium" {
		t.Fatalf("只读配置列被价格补丁改写: mode=%s tiers=%s efforts=%s default=%s", mode, tiersJSON, effortsJSON, defaultEffort)
	}
	if maxOutput != nil {
		t.Fatalf("maxOutputTokens 属只读能力列，不得被写入: %v (%T)", maxOutput, maxOutput)
	}
	if status != "active" || !catalogVisible {
		t.Fatalf("status/catalogVisible 只读: status=%s visible=%v", status, catalogVisible)
	}
	if imageInput != 5 {
		t.Fatalf("imageInput 价格未落库: %v", imageInput)
	}
	if tierPricesJSON != `{"priority":{"inputUsdPer1M":12,"outputUsdPer1M":24,"audioInputUsdPer1M":30}}` {
		t.Fatalf("提交的档位价格应完整落库, got %s", tierPricesJSON)
	}
	if source != "manual-override" {
		t.Fatalf("source = %s", source)
	}

	// 非价格键（含 status）按固定文案拒绝。
	stamped := env.builtinUpdatedAtOf(t, "cat-2")
	code, nonPrice := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-2",
		`{"expectedUpdatedAt":"`+stamped+`","status":" active "}`)
	if code != http.StatusBadRequest || nonPrice["message"] != "内置模型只允许修改价格配置" {
		t.Fatalf("非价格键: %d %v", code, nonPrice)
	}

	// 再次提交相同价格：无变化（no-op 返回原 updated_at）。
	code, noop := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-2",
		`{"expectedUpdatedAt":"`+stamped+`","inputUsdPer1M":2.5}`)
	if code != http.StatusOK || dataMap(t, noop)["updatedAt"] != stamped {
		t.Fatalf("no-op: %d %v", code, noop)
	}
}

func TestWeProvidersCustomModelPatchOptionalFields(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// 创建带完整可选字段的自定义模型。
	code, created := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"gpt-we-full","scope":"global","supportedApiProtocols":["chat_completions"],`+
			`"mode":"text","supportedServiceTiers":["priority"],"supportedReasoningEfforts":["low"],`+
			`"defaultReasoningEffort":"low","releaseDate":"2026-01-01",`+
			`"contextWindowTokens":32000,"inputUsdPer1M":1,"outputUsdPer1M":2,`+
			`"serviceTierPrices":{"priority":{"inputUsdPer1M":4,"outputUsdPer1M":8}}}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	modelID := dataMap(t, created)["id"].(string)

	if code, listPayload := env.do(t, http.MethodGet, "/__aisys__/api/providers/gpt/models", ""); code != http.StatusOK {
		t.Fatalf("list: %d %v", code, listPayload)
	}

	// PATCH 任意可选字段组合；服务档位价格仅文本模型支持，因此 mode 与
	// tier 价格分两次提交。
	updatedAt := env.updatedAtOf(t, modelID)
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/"+modelID,
		`{"expectedUpdatedAt":"`+updatedAt+`","serviceTierPrices":{"priority":{"inputUsdPer1M":4,"outputUsdPer1M":9}}}`)
	if code != http.StatusOK {
		t.Fatalf("patch tiers: %d %v", code, patched)
	}
	// 契约：携带档位价格的模型不能切出文本模式，这里只清空输入价并补每图价格。
	updatedAt = env.updatedAtOf(t, modelID)
	code, patched = env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/"+modelID,
		`{"expectedUpdatedAt":"`+updatedAt+`","cachedInputUsdPer1M":null,"outputUsdPerImage":0.02}`)
	if code != http.StatusOK {
		t.Fatalf("patch: %d %v", code, patched)
	}
	var mode any
	var inputPrice any
	if err := env.db.QueryRow(`SELECT supported_endpoint_modes_json, input_usd_per_1m FROM models WHERE id = ?`, modelID).Scan(&mode, &inputPrice); err != nil {
		t.Fatal(err)
	}
	if mode != `["chat_json","chat_sse"]` || inputPrice != float64(1) {
		t.Fatalf("patch 投影: mode=%v input=%v", mode, inputPrice)
	}
}
