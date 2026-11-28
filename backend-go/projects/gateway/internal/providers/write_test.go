// write_test.go pins the providers model-catalog write family contracts
// after P5c1: custom model writes are admin-only and global-only, built-in
// rows accept price configuration patches only. It covers validation
// messages, optimistic concurrency (409), the retired AI-account binding
// guard, the retired personal scope and the configuration-template
// inheritance.
package providers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
)

// seedWriteFixtures adds rows shared by the write tests: a global custom
// row used by the PATCH/DELETE cases, an image-mode global custom model
// (usable-for-test negative), an expired custom model (shutdown filter) and
// two accounts used by the admin/ordinary-user auth assertions.
func (env *testEnv) seedWriteFixtures(t *testing.T) (user1, user2 string) {
	t.Helper()
	user1 = env.requireAccount(t, "user1", "user-pass", "user")
	user2 = env.requireAccount(t, "user2", "user-pass", "user")
	env.seedCustomModel(t, customModelSeed{ID: "cu-1", ProviderCode: "gpt", Model: "gpt-4o-user",
		Scope: "global", Protocols: `["chat_completions"]`, InputUsd: ptrFloat64(1)})
	env.seedCustomModel(t, customModelSeed{ID: "cu-img", ProviderCode: "gpt", Model: "gpt-image-studio",
		Scope: "global", Protocols: `["images"]`})
	env.exec(t, `UPDATE models SET image_input_usd_per_1m = 8 WHERE id = 'cu-img'`)
	env.seedCustomModel(t, customModelSeed{ID: "cu-expired", ProviderCode: "gpt", Model: "gpt-custom-expired",
		Scope: "global", ReleaseDate: "2024-01-01", Protocols: `["chat_completions"]`, InputUsd: ptrFloat64(1)})
	env.exec(t, `UPDATE models SET shutdown_date = '2020-01-01' WHERE id = 'cu-expired'`)
	return user1, user2
}

// updatedAtOf reads a custom model row's updated_at for the concurrency tests.
func (env *testEnv) updatedAtOf(t *testing.T, id string) string {
	t.Helper()
	var updatedAt string
	if err := env.db.QueryRow(`SELECT updated_at FROM models WHERE id = ?`, id).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	return updatedAt
}

func (env *testEnv) builtinUpdatedAtOf(t *testing.T, id string) string {
	t.Helper()
	var updatedAt string
	if err := env.db.QueryRow(`SELECT updated_at FROM models WHERE id = ?`, id).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	return updatedAt
}

func (env *testEnv) preferenceCount(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := env.db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestProvidersCreateCustomModel covers POST /{code}/models: the admin
// gate, global-only persistence, the 201 save response shape (no
// catalogDisplay), the merged-catalog pickup and duplicate upsert semantics.
func TestProvidersCreateCustomModel(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	user1, _ := env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")
	// P5c1：写面只维护 global 目录；历史 systemAccountId 参数不再参与归属。
	modelsPath := "/__aisys__/api/providers/gpt/models?systemAccountId=" + user1

	body := `{"model":"my-model","supportedApiProtocols":["chat_completions"],"contextWindowTokens":32000,
		"inputUsdPer1M":1.5,"outputUsdPer1M":2,"supportedServiceTiers":["priority"],
		"serviceTierPrices":{"priority":{"inputUsdPer1M":2.5,"outputUsdPer1M":3.5}}}`
	code, created := env.do(t, http.MethodPost, modelsPath, body)
	if code != http.StatusCreated {
		t.Fatalf("create custom model: %d %v", code, created)
	}
	data := dataMap(t, created)
	if !strings.HasPrefix(data["id"].(string), "custom_model_") {
		t.Fatalf("custom id prefix: %v", data)
	}
	if data["providerCode"] != "gpt" || data["model"] != "my-model" || data["scope"] != "global" ||
		data["status"] != "active" || data["source"] != "custom-global" {
		t.Fatalf("created row identity: %v", data)
	}
	if _, exists := data["systemAccountId"]; exists {
		t.Fatalf("global rows carry no systemAccountId: %v", data)
	}
	if data["inputUsdPer1M"] != float64(1.5) || data["defaultReasoningEffort"] != nil {
		t.Fatalf("created row prices: %v", data)
	}
	if _, exists := data["catalogDisplay"]; exists {
		t.Fatalf("save response carries no catalogDisplay (toCustomCatalogItem): %v", data)
	}
	if _, exists := data["catalogVisible"]; exists {
		t.Fatalf("custom rows carry no catalogVisible: %v", data)
	}
	caps := data["generationParameterCapabilities"].(map[string]any)
	chat := caps["chat_completions"].([]any)
	responses := caps["responses"].([]any)
	if len(chat) != 6 || len(responses) != 3 {
		t.Fatalf("gpt generation capabilities: %v", caps)
	}
	tiers := data["serviceTierPrices"].(map[string]any)
	if len(tiers) != 1 || tiers["priority"].(map[string]any)["inputUsdPer1M"] != float64(2.5) {
		t.Fatalf("tier prices: %v", tiers)
	}

	// The merged catalog picks the row up with catalogDisplay present.
	code, models := env.do(t, http.MethodGet, modelsPath, "")
	if code != http.StatusOK {
		t.Fatalf("models after create: %d %v", code, models)
	}
	var createdRow map[string]any
	for _, row := range dataArray(t, models) {
		entry := row.(map[string]any)
		if entry["model"] == "my-model" {
			createdRow = entry
		}
	}
	if createdRow == nil {
		t.Fatalf("created model missing from catalog: %v", models)
	}
	if _, exists := createdRow["catalogDisplay"]; !exists {
		t.Fatalf("catalog rows must carry catalogDisplay: %v", createdRow)
	}

	// Duplicate POST: same global scope+model upserts onto the same row.
	code, again := env.do(t, http.MethodPost, modelsPath, `{"model":"my-model","inputUsdPer1M":3,"outputUsdPer1M":6}`)
	if code != http.StatusCreated {
		t.Fatalf("duplicate create: %d %v", code, again)
	}
	if dataMap(t, again)["id"] != data["id"] || dataMap(t, again)["inputUsdPer1M"] != float64(3) {
		t.Fatalf("duplicate create must upsert the global row: %v", again)
	}

	// Anonymous callers stay 401; ordinary users hit the admin gate.
	clearSession(t, env)
	code, anonymous := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models", `{"model":"x"}`)
	if code != http.StatusUnauthorized || anonymous["message"] != "请先登录" {
		t.Fatalf("anonymous create: %d %v", code, anonymous)
	}
	env.login(t, "user1", "user-pass", "user")
	code, forbidden := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models", `{"model":"x"}`)
	if code != http.StatusForbidden || forbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("user create: %d %v", code, forbidden)
	}
}

// TestProvidersCreateCustomModelValidation covers the schema and pricing
// validation forks of POST /{code}/models.
func TestProvidersCreateCustomModelValidation(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")
	env.login(t, "user1", "user-pass", "user")

	cases := []struct {
		name    string
		login   string
		body    string
		status  int
		message string
	}{
		{"non-admin create", "user1", `{"model":"a","inputUsdPer1M":1}`, 403, "只有管理员可以维护模型配置"},
		{"unknown key", "root", `{"model":"a","bogus":1}`, 400, "自定义模型参数无效"},
		{"missing model", "root", `{"inputUsdPer1M":1}`, 400, "自定义模型参数无效"},
		{"empty model", "root", `{"model":"  "}`, 400, "自定义模型参数无效"},
		{"bad protocol", "root", `{"model":"a","supportedApiProtocols":["nope"]}`, 400, "自定义模型参数无效"},
		{"bad tier token", "root", `{"model":"a","supportedServiceTiers":["!"]}`, 400, "自定义模型参数无效"},
		{"active without price", "root", `{"model":"a","status":"active"}`, 400, "启用的自定义模型必须配置完整当前价格"},
		{"gpt foreign tier", "root", `{"model":"a","inputUsdPer1M":1,"supportedServiceTiers":["fast"]}`, 400, "自定义模型参数无效"},
		{"image with tiers", "root", `{"model":"a","mode":"image","mediaPricing":` + testImageMediaPricing + `,"supportedServiceTiers":["priority"]}`, 400, "只有文本自定义模型支持服务等级和思考能力配置"},
		{"tier price not supported", "root", `{"model":"a","inputUsdPer1M":1,"serviceTierPrices":{"flex":{"inputUsdPer1M":1}}}`, 400, "服务档位价格必须属于模型支持的服务等级"},
		{"strict tier prices", "root", `{"model":"a","inputUsdPer1M":1,"serviceTierPrices":{"p":{"nope":1}}}`, 400, "自定义模型参数无效"},
		{"explicit personal scope", "root", `{"model":"a","scope":"personal"}`, 400, "自定义模型参数无效"},
		{"unknown scope", "root", `{"model":"a","scope":"other"}`, 400, "自定义模型参数无效"},
		// scope 缺省即 global；active 行仍须通过价格完整性校验。
		{"global create without price", "root", `{"model":"a"}`, 400, "启用的自定义模型必须配置完整当前价格"},
	}
	for _, testCase := range cases {
		password := map[string]string{"root": "root-pass", "user1": "user-pass"}[testCase.login]
		env.login(t, testCase.login, password, map[string]string{"root": "super_admin", "user1": "user"}[testCase.login])
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models", testCase.body)
		if code != testCase.status || payload["message"] != testCase.message {
			t.Fatalf("%s: %d %v (want %d %s)", testCase.name, code, payload, testCase.status, testCase.message)
		}
	}

	// Unknown provider.
	env.login(t, "root", "root-pass", "super_admin")
	code, unknownProvider := env.do(t, http.MethodPost, "/__aisys__/api/providers/nope/models", `{"model":"a","inputUsdPer1M":1}`)
	if code != http.StatusNotFound || unknownProvider["message"] != "供应商不存在" {
		t.Fatalf("unknown provider: %d %v", code, unknownProvider)
	}

	// Draft status skips the price completeness rule.
	env.login(t, "root", "root-pass", "super_admin")
	code, draft := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models", `{"model":"draft-model","status":"draft"}`)
	if code != http.StatusCreated || dataMap(t, draft)["status"] != "draft" {
		t.Fatalf("draft create: %d %v", code, draft)
	}

	// Admin global create works and carries no systemAccountId.
	env.login(t, "root", "root-pass", "super_admin")
	code, global := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models", `{"model":"global-model","scope":"global","inputUsdPer1M":1,"outputUsdPer1M":2}`)
	if code != http.StatusCreated {
		t.Fatalf("global create: %d %v", code, global)
	}
	globalData := dataMap(t, global)
	if globalData["scope"] != "global" || globalData["source"] != "custom-global" {
		t.Fatalf("global create row: %v", globalData)
	}
	if _, exists := globalData["systemAccountId"]; exists {
		t.Fatalf("global rows carry no systemAccountId: %v", globalData)
	}
}

// TestProvidersCreateCustomModelTemplate covers the configuration-template
// inheritance and its 400 fork.
func TestProvidersCreateCustomModelTemplate(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	// 价格键只允许管理员提交（设计 §7.3）；模板继承本身与角色无关。
	env.login(t, "root", "root-pass", "super_admin")

	code, created := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"from-template","configurationTemplateId":"cat-2","outputUsdPer1M":0}`)
	if code != http.StatusCreated {
		t.Fatalf("template create: %d %v", code, created)
	}
	data := dataMap(t, created)
	if data["inputUsdPer1M"] != float64(0) || data["contextWindowTokens"] != float64(128000) ||
		data["releaseDate"] != "2024-07-18" || data["defaultReasoningEffort"] != nil {
		t.Fatalf("inherited prices: %v", data)
	}
	if protocols := data["supportedApiProtocols"].([]any); len(protocols) != 2 || protocols[1] != "responses" {
		t.Fatalf("inherited protocols: %v", data)
	}

	// A disabled template is unusable.
	code, disabled := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"from-disabled","configurationTemplateId":"cat-3"}`)
	if code != http.StatusBadRequest || disabled["message"] != "配置模板不可用" {
		t.Fatalf("disabled template: %d %v", code, disabled)
	}
	// Unknown template id.
	code, unknown := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"from-nowhere","configurationTemplateId":"cat-nope"}`)
	if code != http.StatusBadRequest || unknown["message"] != "配置模板不可用" {
		t.Fatalf("unknown template: %d %v", code, unknown)
	}
}

// TestProvidersPatchCustomModel covers the global custom PATCH forks: the
// admin gate, optimistic concurrency, the empty-patch refine and pricing
// validation.
func TestProvidersPatchCustomModel(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.requireAccount(t, "user2", "user-pass", "user")
	// P5c1：自定义模型补丁管理员限定、global-only。
	env.login(t, "root", "root-pass", "super_admin")

	updatedAt := env.updatedAtOf(t, "cu-1")
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+updatedAt+`","outputUsdPer1M":4,"capabilityNotes":"changed"}`)
	if code != http.StatusOK {
		t.Fatalf("patch own model: %d %v", code, patched)
	}
	result := dataMap(t, patched)
	if result["id"] != "cu-1" || result["status"] != "active" || result["updatedAt"] == updatedAt {
		t.Fatalf("patch result: %v (previous %s)", result, updatedAt)
	}
	if _, exists := result["defaultHealthCheckModelCleared"]; exists {
		t.Fatalf("no cleanup expected: %v", result)
	}
	if env.updatedAtOf(t, "cu-1") == updatedAt {
		t.Fatalf("updated_at did not advance")
	}

	// Stale expectedUpdatedAt -> 409.
	code, conflict := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+updatedAt+`","outputUsdPer1M":5}`)
	if code != http.StatusConflict || conflict["message"] != "模型已被其他操作更新，请刷新后重试" {
		t.Fatalf("stale patch: %d %v", code, conflict)
	}

	// Missing fields -> the fixed parse message (the route never surfaces the
	// zod refine text).
	current := env.updatedAtOf(t, "cu-1")
	code, empty := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+current+`"}`)
	if code != http.StatusBadRequest || empty["message"] != "自定义模型参数无效" {
		t.Fatalf("empty patch: %d %v", code, empty)
	}

	// Ordinary users are rejected by the admin gate before row lookup.
	env.login(t, "user2", "user-pass", "user")
	code, forbidden := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+current+`","outputUsdPer1M":9}`)
	if code != http.StatusForbidden || forbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("user patch: %d %v", code, forbidden)
	}
	code, forbiddenGlobal := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-2",
		`{"expectedUpdatedAt":"`+env.updatedAtOf(t, "cu-2")+`","outputUsdPer1M":9}`)
	if code != http.StatusForbidden || forbiddenGlobal["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("user global patch: %d %v", code, forbiddenGlobal)
	}

	// Wrong provider code -> 404.
	env.login(t, "root", "root-pass", "super_admin")
	code, wrongProvider := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gemini/models/cu-1",
		`{"expectedUpdatedAt":"`+current+`","outputUsdPer1M":9}`)
	if code != http.StatusNotFound || wrongProvider["message"] != "自定义模型不存在" {
		t.Fatalf("wrong provider patch: %d %v", code, wrongProvider)
	}

	// Clearing every price while staying active fails the completeness rule
	// (管理员价格键路径).
	env.login(t, "root", "root-pass", "super_admin")
	code, unpriced := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+env.updatedAtOf(t, "cu-1")+`","inputUsdPer1M":null,"outputUsdPer1M":null}`)
	if code != http.StatusBadRequest || unpriced["message"] != "启用的自定义模型必须配置完整当前价格" {
		t.Fatalf("unpriced patch: %d %v", code, unpriced)
	}

	// Admin patches the global row (no ownership predicate).
	env.login(t, "root", "root-pass", "super_admin")
	code, adminPatched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+env.updatedAtOf(t, "cu-1")+`","notes":"admin note"}`)
	if code != http.StatusOK || dataMap(t, adminPatched)["id"] != "cu-1" {
		t.Fatalf("admin patch: %d %v", code, adminPatched)
	}

	// custom_model_-prefixed unknown ids stay on the custom path.
	code, unknown := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/custom_model_missing",
		`{"expectedUpdatedAt":"2026-01-01T00:00:00.000Z","notes":"x"}`)
	if code != http.StatusNotFound || unknown["message"] != "自定义模型不存在" {
		t.Fatalf("unknown custom id: %d %v", code, unknown)
	}
}

// TestProvidersPatchCustomModelDefaultCleanup 收敛为补丁事务形状断言：默认检
// 查模型偏好表随供应商解耦退役（设计 §8.11），清理执行器为 no-op，响应不再
// 携带 defaultHealthCheckModelCleared（键仅在有清理时出现）。
func TestProvidersPatchCustomModelDefaultCleanup(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cu-1",
		`{"expectedUpdatedAt":"`+env.updatedAtOf(t, "cu-1")+`","status":"disabled"}`)
	if code != http.StatusOK {
		t.Fatalf("disable global model: %d %v", code, patched)
	}
	if _, exists := dataMap(t, patched)["defaultHealthCheckModelCleared"]; exists {
		t.Fatalf("retired cleanup must stay silent: %v", patched)
	}
}

// TestProvidersPatchBuiltInModel covers the built-in fork: the admin gate,
// the price-only whitelist, optimistic concurrency and the operation log.
func TestProvidersPatchBuiltInModel(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")
	logs := &captureSink{}
	env.providersDeps.Sink = logs

	updatedAt := env.builtinUpdatedAtOf(t, "cat-1")
	code, repriced := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-1",
		`{"expectedUpdatedAt":"`+updatedAt+`","inputUsdPer1M":7.5}`)
	if code != http.StatusOK {
		t.Fatalf("reprice built-in: %d %v", code, repriced)
	}
	result := dataMap(t, repriced)
	if result["id"] != "cat-1" || result["status"] != "active" || result["updatedAt"] == updatedAt {
		t.Fatalf("built-in patch result: %v", result)
	}
	var source string
	var inputUsd float64
	if err := env.db.QueryRow(`SELECT source, input_usd_per_1m FROM models WHERE id = 'cat-1'`).Scan(&source, &inputUsd); err != nil {
		t.Fatal(err)
	}
	if source != "manual-override" || inputUsd != 7.5 {
		t.Fatalf("price patch persisted source=%s input=%v", source, inputUsd)
	}
	if len(logs.entries) != 1 || logs.entries[0].Action != "update_model_configuration" ||
		logs.entries[0].Module != "providers" || logs.entries[0].VisibilityScope != "admin_only" {
		t.Fatalf("operation log: %v", logs.entries)
	}

	// Non-price keys are rejected with the fixed message, even for admins.
	current := env.builtinUpdatedAtOf(t, "cat-1")
	for _, body := range []string{
		`{"expectedUpdatedAt":"` + current + `","catalogVisible":false}`,
		`{"expectedUpdatedAt":"` + current + `","notes":"x"}`,
		`{"expectedUpdatedAt":"` + current + `","status":"active"}`,
	} {
		code, nonPrice := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-1", body)
		if code != http.StatusBadRequest || nonPrice["message"] != "内置模型只允许修改价格配置" {
			t.Fatalf("non-price built-in patch %s: %d %v", body, code, nonPrice)
		}
	}

	// No-op price patches answer with the unchanged record.
	code, noop := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-1",
		`{"expectedUpdatedAt":"`+current+`","inputUsdPer1M":7.5}`)
	if code != http.StatusOK || dataMap(t, noop)["updatedAt"] != current {
		t.Fatalf("no-op patch: %d %v", code, noop)
	}

	// Stale guard.
	code, conflict := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-1",
		`{"expectedUpdatedAt":"2020-01-01T00:00:00.000Z","inputUsdPer1M":1}`)
	if code != http.StatusConflict || conflict["message"] != "模型已被其他操作更新，请刷新后重试" {
		t.Fatalf("stale built-in patch: %d %v", code, conflict)
	}

	// Non-admin gate.
	env.login(t, "user1", "user-pass", "user")
	code, forbidden := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-1",
		`{"expectedUpdatedAt":"`+current+`","catalogVisible":false}`)
	if code != http.StatusForbidden || forbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("user built-in patch: %d %v", code, forbidden)
	}

	// Wrong provider code and unknown non-custom ids.
	env.login(t, "root", "root-pass", "super_admin")
	code, wrongProvider := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gemini/models/cat-1",
		`{"expectedUpdatedAt":"`+current+`","inputUsdPer1M":1}`)
	if code != http.StatusNotFound || wrongProvider["message"] != "模型不存在" {
		t.Fatalf("wrong provider built-in: %d %v", code, wrongProvider)
	}
	code, unknown := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-missing",
		`{"expectedUpdatedAt":"`+current+`","inputUsdPer1M":1}`)
	if code != http.StatusNotFound || unknown["message"] != "自定义模型不存在" {
		t.Fatalf("unknown built-in id: %d %v", code, unknown)
	}
	if len(logs.entries) != 1 {
		t.Fatalf("operation log count: %d", len(logs.entries))
	}
}

// TestProvidersDeleteCustomModel covers DELETE: the admin gate, global-only
// deletion, the retired binding guard and the default-reference cleanup.
func TestProvidersDeleteCustomModel(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// Admin deletes the unbound global model.
	code, deleted := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-1", "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("delete global model: %d %v", code, deleted)
	}
	code, again := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-1", "")
	if code != http.StatusNotFound || again["message"] != "自定义模型不存在" {
		t.Fatalf("double delete: %d %v", code, again)
	}

	// Ordinary users are rejected by the admin gate before row lookup.
	env.login(t, "user2", "user-pass", "user")
	code, forbidden := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-2", "")
	if code != http.StatusForbidden || forbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("user delete: %d %v", code, forbidden)
	}

	// Binding guard retired (自定义模型与模型映射设计 §11.3，revision 37)：
	// 支持项/映射引用不阻断删除——global 模型带支持项与映射引用照常删除，且
	// 引用行不被级联清理（生产 schema 中支持项经 catalog_model_id ON DELETE
	// SET NULL 解引用）。
	env.login(t, "root", "root-pass", "super_admin")
	env.exec(t, `INSERT INTO accounts (id, system_account_id, name) VALUES ('acc-1', 'sys-1', 'A1')`)
	// 绑定关系引用被删行 cu-2（global gpt-4o 自定义行）：v27 支持项经
	// catalog_model_id 解引用，映射目标经 target_supported_model_id 指向支持项。
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id)
		SELECT 'acc-1', 'asm_acc1_cu2', upstream_model, 'exact', id FROM models WHERE id = 'cu-2'`)
	env.exec(t, `INSERT INTO account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family)
		VALUES ('acc-map-src', 'acc-1', 'gpt-4o', 'exact', 'chat_completions', 'conn-acc-1', 'asm_acc1_cu2', 'chat_completions')`)
	env.exec(t, `INSERT INTO account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family)
		VALUES ('acc-map-up', 'acc-1', 'src', 'exact', 'chat_completions', 'conn-acc-1', 'asm_acc1_cu2', 'chat_completions')`)
	code, deleted = env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-2", "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("bound delete must succeed now: %d %v", code, deleted)
	}
	var boundRows int
	env.db.QueryRow(`SELECT (SELECT count(*) FROM account_supported_models WHERE catalog_model_id = 'cu-2')
		+ (SELECT count(*) FROM account_entry_mappings WHERE id IN ('acc-map-src', 'acc-map-up'))`).Scan(&boundRows)
	if boundRows != 3 {
		t.Fatalf("binding rows must survive the delete, got %d", boundRows)
	}

	// Global delete clears a shadowed system default; gpt-4o is shadowed by
	// the built-in row so a fresh model is used for the cleanup assertion.
	code, created := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"delete-me","scope":"global","inputUsdPer1M":2,"outputUsdPer1M":4}`)
	if code != http.StatusCreated {
		t.Fatalf("delete-me create: %d %v", code, created)
	}
	deleteID := dataMap(t, created)["id"].(string)
	code, deleted = env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/"+deleteID, "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("delete-me delete: %d %v", code, deleted)
	}
	// 偏好表随设计 §8.11 退役：delete-me 清理为 no-op，无行可断言。

	// Unknown id.
	code, unknown := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/custom_model_nope", "")
	if code != http.StatusNotFound || unknown["message"] != "自定义模型不存在" {
		t.Fatalf("unknown delete: %d %v", code, unknown)
	}
	// Anonymous.
	clearSession(t, env)
	code, anonymous := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-2", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("anonymous delete: %d %v", code, anonymous)
	}
}

// TestProvidersDeleteCustomModelWithDeadAccountReferencesSucceeds 钉住
// revision 37 后的删除语义（原 BUG-0336 清理回归随悬挂引用清理删除而退役，
// 自定义模型与模型映射设计 §11.3）：软删/存活账户的引用行不再参与删除判定、
// 也不再被级联清理——DELETE 照常成功，引用行原样保留（生产 schema 中支持项
// 经 catalog_model_id ON DELETE SET NULL 解引用，历史 usage/audit 存模型名
// 文本，无表以 models.id 外键引用目录行）。
func TestProvidersDeleteCustomModelWithDeadAccountReferencesSucceeds(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// 软删账户与存活账户各持有 cu-1 的引用行；删除不受任何引用影响。
	env.exec(t, `INSERT INTO accounts (id, system_account_id, name, deleted_at)
		VALUES ('acc-dead', 'sys-dead', 'Dead', '2026-10-22T07:00:42.803Z')`)
	env.exec(t, `INSERT INTO accounts (id, system_account_id, name)
		VALUES ('acc-live', 'sys-live', 'Live')`)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id)
		SELECT 'acc-dead', 'asm_dead_cu1', upstream_model, 'exact', id FROM models WHERE id = 'cu-1'`)
	env.exec(t, `INSERT INTO account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family)
		VALUES ('acc-dead-map-up', 'acc-dead', 'cu-1-model', 'exact', 'chat_completions', 'conn-dead-1', 'asm_dead_cu1', 'chat_completions')`)
	env.exec(t, `INSERT INTO account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family)
		VALUES ('acc-dead-map-src', 'acc-dead', 'gpt-4o-user', 'exact', 'chat_completions', 'conn-dead-1', 'asm_dead_cu1', 'chat_completions')`)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id)
		SELECT 'acc-live', 'asm_live_cu1', upstream_model, 'exact', id FROM models WHERE id = 'cu-1'`)

	code, deleted := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-1", "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("dead-reference delete must succeed now: %d %v", code, deleted)
	}
	var dangling int
	env.db.QueryRow(`SELECT (SELECT count(*) FROM account_supported_models WHERE catalog_model_id = 'cu-1')
		+ (SELECT count(*) FROM account_entry_mappings WHERE id IN ('acc-dead-map-up', 'acc-dead-map-src'))`).Scan(&dangling)
	if dangling != 4 {
		t.Fatalf("reference rows must survive the delete（软删账户 2 行 + 存活账户 1 行 + 映射 1 行）, dangling=%d", dangling)
	}
}

// TestProvidersCustomShutdownFilter closes the T5 review item on
// /{code}/models: the active / visible / shutdown filters hold for custom
// rows too (no catalog_visible clause; shutdown/expiry hides by default and
// includeInactive lifts it).
func TestProvidersCustomShutdownFilter(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	code, models := env.do(t, http.MethodGet, "/__aisys__/api/providers/gpt/models", "")
	if code != http.StatusOK {
		t.Fatalf("models: %d %v", code, models)
	}
	seen := map[string]bool{}
	for _, row := range dataArray(t, models) {
		seen[row.(map[string]any)["model"].(string)] = true
	}
	if seen["gpt-custom-expired"] {
		t.Fatalf("shutdown custom model leaked: %v", seen)
	}
	if !seen["gpt-image-studio"] {
		t.Fatalf("priced image custom model must stay in the catalog: %v", seen)
	}
	code, inactive := env.do(t, http.MethodGet, "/__aisys__/api/providers/gpt/models?includeInactive=true", "")
	if code != http.StatusOK {
		t.Fatalf("includeInactive: %d %v", code, inactive)
	}
	seen = map[string]bool{}
	for _, row := range dataArray(t, inactive) {
		seen[row.(map[string]any)["model"].(string)] = true
	}
	if !seen["gpt-custom-expired"] {
		t.Fatalf("includeInactive must lift the shutdown filter: %v", seen)
	}
}

// captureSink records operation log entries for assertions.
type captureSink struct {
	entries []authsys.OperationLogEntry
}

func (c *captureSink) Record(entry authsys.OperationLogEntry, r *http.Request) {
	c.entries = append(c.entries, entry)
}
