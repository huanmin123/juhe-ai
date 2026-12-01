package accounts

// 2026-12-02 账户去供应商化与多协议支持（计划-20261201T173717314Z）写链
// DB 级用例：
//   - 通用中转账户创建：protocols 多协议跨协议族派生多条连接、测试协议决定
//     健康三字段、详情/列表/克隆上下文回显 protocols 与 testProtocol；
//   - 通用中转 PATCH：protocols 整替换按族增删连接；
//   - 十家厂商 PATCH：允许当前 preset 声明面内增减，跨协议族更换 preset 拒绝
//     「协议不可更改」，且失败时不落连接/账户变更。

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func genericCreateBody(t *testing.T, name string, models []string, protocols []string, testProtocol string) string {
	t.Helper()
	body := map[string]any{
		"providerCode":     "generic",
		"capabilityDomain": "chat",
		"name":             name,
		"baseUrl":          "https://relay.example",
		"credentials":      map[string]any{"api_key": "sk-generic-" + name},
		"supportedModels":  testSupportModelObjects(models...),
		"healthCheckModel": models[0],
		"protocols":        protocols,
		"status":           "active",
	}
	if testProtocol != "" {
		body["testProtocol"] = testProtocol
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func genericConnectionPresets(t *testing.T, env *testEnv, accountID string) []string {
	t.Helper()
	rows, err := env.db.Query(env.bindFixture(
		`SELECT connection_preset_code FROM account_connections WHERE account_id = ? ORDER BY connection_preset_code`), accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	presets := []string{}
	for rows.Next() {
		var preset string
		if err := rows.Scan(&preset); err != nil {
			t.Fatal(err)
		}
		presets = append(presets, preset)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return presets
}

func testStringsFromAny(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("不是字符串数组：%v", value)
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("数组元素不是字符串：%v", item)
		}
		result = append(result, text)
	}
	return result
}

func TestGenericMultiProtocolCreateAndReadBack(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBody(t, "gp-multi", []string{"gpt-4o-mini"},
			[]string{"chat_completions", "messages"}, "messages"))
	if code != http.StatusCreated {
		t.Fatalf("generic multi create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "messages" {
		t.Fatalf("protocol_face = %q, want messages", face)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets,
		[]string{"generic_anthropic_v1", "generic_openai_v1"}) {
		t.Fatalf("connections = %v, want anthropic+openai", presets)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "messages_sse" {
		t.Fatalf("health_check_endpoint_mode = %q, want messages_sse", mode)
	}
	if preset := env.queryCell(t, `SELECT account_connections.connection_preset_code
		FROM accounts
		INNER JOIN account_connections ON account_connections.id = accounts.health_check_connection_id
		WHERE accounts.id = ?`, id); preset != "generic_anthropic_v1" {
		t.Fatalf("health connection preset = %q, want generic_anthropic_v1", preset)
	}
	for _, preset := range []string{"generic_anthropic_v1", "generic_openai_v1"} {
		baseURL := env.queryCell(t, `SELECT base_url FROM account_connections
			WHERE account_id = ? AND connection_preset_code = ?`, id, preset)
		if baseURL != "https://relay.example/v1" {
			t.Fatalf("%s base_url = %q, want site root + /v1", preset, baseURL)
		}
	}

	code, detail := env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+id, "")
	if code != http.StatusOK {
		t.Fatalf("detail: %d %v", code, detail)
	}
	detailData := dataMap(t, detail)
	if got := detailData["protocols"]; !slices.Equal(testStringsFromAny(t, got), []string{"chat_completions", "messages"}) {
		t.Fatalf("详情 protocols = %v", got)
	}
	if got := detailData["testProtocol"]; got != "messages" {
		t.Fatalf("详情 testProtocol = %v, want messages", got)
	}

	// 克隆上下文必须回传同一支持协议集合与测试协议（前端多协议克隆预填）。
	code, cloneContext := env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+id+"/clone-context", "")
	if code != http.StatusOK {
		t.Fatalf("clone-context: %d %v", code, cloneContext)
	}
	cloneData := dataMap(t, cloneContext)
	if got := cloneData["protocols"]; !slices.Equal(testStringsFromAny(t, got), []string{"chat_completions", "messages"}) {
		t.Fatalf("clone-context protocols = %v", got)
	}
	if got := cloneData["testProtocol"]; got != "messages" {
		t.Fatalf("clone-context testProtocol = %v, want messages", got)
	}
}

func TestGenericPatchAddsProtocolFamily(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBody(t, "gp-patch-add", []string{"gpt-4o-mini"},
			[]string{"chat_completions"}, "chat_completions"))
	if code != http.StatusCreated {
		t.Fatalf("generic create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"protocols":["chat_completions","messages"],"testProtocol":"messages"}`)
	if code != http.StatusOK {
		t.Fatalf("generic patch add family: %d %v", code, payload)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets,
		[]string{"generic_anthropic_v1", "generic_openai_v1"}) {
		t.Fatalf("connections = %v, want anthropic+openai", presets)
	}
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "messages" {
		t.Fatalf("protocol_face = %q, want messages", face)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "messages_sse" {
		t.Fatalf("health_check_endpoint_mode = %q, want messages_sse", mode)
	}
	if preset := env.queryCell(t, `SELECT account_connections.connection_preset_code
		FROM accounts
		INNER JOIN account_connections ON account_connections.id = accounts.health_check_connection_id
		WHERE accounts.id = ?`, id); preset != "generic_anthropic_v1" {
		t.Fatalf("health connection preset = %q, want generic_anthropic_v1", preset)
	}

	// 再移除 anthropic 族并显式回落 chat 测试协议：连接收敛为单条。
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":2,"protocols":["chat_completions"],"testProtocol":"chat_completions"}`)
	if code != http.StatusOK {
		t.Fatalf("generic patch remove family: %d %v", code, payload)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets, []string{"generic_openai_v1"}) {
		t.Fatalf("connections after removal = %v", presets)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "chat_sse" {
		t.Fatalf("health_check_endpoint_mode = %q, want chat_sse", mode)
	}
}

func TestVendorPatchProtocolsWithinPreset(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "vf-patch-same", "gpt", "openai", "",
			"https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("gpt create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	connectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, id)

	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"protocols":["chat_completions","responses"],"testProtocol":"responses"}`)
	if code != http.StatusOK {
		t.Fatalf("vendor patch faces: %d %v", code, payload)
	}
	if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, id); preset != "gpt_openai_v1" {
		t.Fatalf("preset = %q, want gpt_openai_v1", preset)
	}
	if got := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, id); got != connectionID {
		t.Fatalf("单连接行必须复用（id %q -> %q）", connectionID, got)
	}
	assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, id),
		[]string{"chat_json", "chat_sse", "responses_json", "responses_sse"})
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "responses" {
		t.Fatalf("protocol_face = %q, want responses", face)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "responses_sse" {
		t.Fatalf("health_check_endpoint_mode = %q, want responses_sse", mode)
	}
}

func TestVendorPatchProtocolFamilyChangeRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "deepseek")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "vf-patch-cross", "deepseek", "", "",
			"https://api.deepseek.com/v1", "", "deepseek-chat"))
	if code != http.StatusCreated {
		t.Fatalf("deepseek create: %d %v", code, payload)
	}
	accountID := dataMap(t, payload)["id"].(string)
	if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, accountID); preset != "deepseek_openai_v1" {
		t.Fatalf("create preset = %q, want deepseek_openai_v1", preset)
	}

	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+accountID,
		`{"expectedConfigRevision":1,"protocols":["messages"],"testProtocol":"messages"}`)
	if code != http.StatusBadRequest || payload["message"] != "协议不可更改" {
		t.Fatalf("cross-family patch: %d %v (want 400 协议不可更改)", code, payload)
	}
	if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, accountID); preset != "deepseek_openai_v1" {
		t.Fatalf("失败 PATCH 不得改连接 preset：%q", preset)
	}
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, accountID); face != "chat_completions" {
		t.Fatalf("失败 PATCH 不得改 protocol_face：%q", face)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, accountID); mode != "chat_sse" {
		t.Fatalf("失败 PATCH 不得改健康形态：%q", mode)
	}
}

// genericCreateBodyWithMappings 在通用账户创建载荷上追加 modelMappings，
// 用于钉「仅改协议（不提交 modelMappings）时的映射保留/冲突」两臂。
func genericCreateBodyWithMappings(t *testing.T, name string, models []string, protocols []string, testProtocol string, mappings []map[string]any) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(genericCreateBody(t, name, models, protocols, testProtocol)), &body); err != nil {
		t.Fatal(err)
	}
	body["modelMappings"] = mappings
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestGenericProtocolsOnlyPatchPreservesMappings 钉协议-only PATCH（不提交
// modelMappings）不得误删或误判既有入口映射：删除未被映射引用的协议族后
// 映射行仍在，且目标连接不变。
func TestGenericProtocolsOnlyPatchPreservesMappings(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBodyWithMappings(t, "gp-maps-keep", []string{"gpt-4o-mini"},
			[]string{"chat_completions", "messages"}, "chat_completions", []map[string]any{{
				"sourceModel":          "gp-alias",
				"sourceEndpointFamily": "chat_completions",
				"targetSupportedModel": "gpt-4o-mini",
				"targetEndpointFamily": "chat_completions",
				"enabled":              true,
			}}))
	if code != http.StatusCreated {
		t.Fatalf("generic create with mapping: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 1 {
		t.Fatalf("create mappings = %d, want 1", got)
	}

	// 仅改协议：移除未被映射的 messages 族，保留 chat 族连接。
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"protocols":["chat_completions"],"testProtocol":"chat_completions"}`)
	if code != http.StatusOK {
		t.Fatalf("protocols-only patch: %d %v", code, payload)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets, []string{"generic_openai_v1"}) {
		t.Fatalf("connections after protocols-only patch = %v", presets)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 1 {
		t.Fatalf("protocols-only patch 不得删除映射，got %d", got)
	}
	if target := env.queryCell(t, `SELECT account_connections.connection_preset_code
		FROM account_entry_mappings
		INNER JOIN account_connections ON account_connections.id = account_entry_mappings.target_connection_id
		WHERE account_entry_mappings.account_id = ?`, id); target != "generic_openai_v1" {
		t.Fatalf("映射目标连接 = %q, want generic_openai_v1", target)
	}
}

// TestGenericProtocolsOnlyPatchRejectsMappedRemoval 钉映射冲突 409：移除仍被
// 入口映射引用的协议族必须返回 connection_mapping_conflict，且连接、协议面
// 与映射全部保持原状。
func TestGenericProtocolsOnlyPatchRejectsMappedRemoval(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBodyWithMappings(t, "gp-maps-conflict", []string{"gpt-4o-mini"},
			[]string{"chat_completions", "messages"}, "messages", []map[string]any{{
				"sourceModel":          "gp-msg-alias",
				"sourceEndpointFamily": "messages",
				"targetSupportedModel": "gpt-4o-mini",
				"targetEndpointFamily": "messages",
				"enabled":              true,
			}}))
	if code != http.StatusCreated {
		t.Fatalf("generic create with messages mapping: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets,
		[]string{"generic_anthropic_v1", "generic_openai_v1"}) {
		t.Fatalf("create connections = %v", presets)
	}

	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"protocols":["chat_completions"],"testProtocol":"chat_completions"}`)
	if code != http.StatusConflict {
		t.Fatalf("mapped family removal: %d %v (want 409)", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "connection_mapping_conflict") {
		t.Fatalf("409 message = %q, want connection_mapping_conflict", message)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets,
		[]string{"generic_anthropic_v1", "generic_openai_v1"}) {
		t.Fatalf("失败 PATCH 不得删连接：%v", presets)
	}
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "messages" {
		t.Fatalf("失败 PATCH 不得改 protocol_face：%q", face)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 1 {
		t.Fatalf("失败 PATCH 不得删映射，got %d", got)
	}
}

// TestVendorGeminiHealthCheckModeFollowsTestProtocol 钉 2026-12-02 规则：chat
// 域健康检查形态由测试协议确定性派生，Gemini GenerateContent 落
// generate_content_json（而非历史默认 generate_content_sse），且测试协议
// 必须是支持协议集合的子集。
func TestVendorGeminiHealthCheckModeFollowsTestProtocol(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "gemini")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "gemini-health-face", "gemini", "", "generate_content",
			"https://generativelanguage.googleapis.com/v1beta", "", "gemini-2.5-flash"))
	if code != http.StatusCreated {
		t.Fatalf("gemini create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if face := env.queryCell(t, `SELECT protocol_face FROM accounts WHERE id = ?`, id); face != "generate_content" {
		t.Fatalf("protocol_face = %q, want generate_content", face)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "generate_content_json" {
		t.Fatalf("health_check_endpoint_mode = %q, want generate_content_json", mode)
	}
	if presets := genericConnectionPresets(t, env, id); !slices.Equal(presets, []string{"gemini_native_v1beta"}) {
		t.Fatalf("connections = %v, want gemini_native_v1beta", presets)
	}
}
