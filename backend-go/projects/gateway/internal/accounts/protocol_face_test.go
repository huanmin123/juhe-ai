package accounts

// 账户协议单选（2026-12-01，计划-20261201T020000000Z；前序计划-20261130T145141056129Z）
// 写/读链行为测试：
//   - 创建面解析：face→family→preset 唯一解析、accounts.protocol_face 落值、
//     chat 域 mode 集恒为所选协议的完整能力集（单面档案保留附属能力）；
//   - 面缺省 = preset 首个声明面（账户恒落单面，不存在「全部面」）；
//   - 无效面 / 非 chat 域提交非域名面 / 显式协议族与面冲突统一 400「协议无效」；
//   - 克隆缺省继承源 protocol_face，显式提交按新面重新解析；
//   - 详情/列表读面回显 protocolFace（恒非空）；
//   - PATCH 不接收 protocolFace（未知键 400，协议不可变）。

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// protocolFaceCreateBody 构造协议面创建载荷；空 family/face/baseURL/domain
// 表示不提交该键（服务端按 registry 默认派生）。
func protocolFaceCreateBody(t *testing.T, name, provider, family, face, baseURL, domain, model string) string {
	t.Helper()
	body := map[string]any{
		"providerCode":     provider,
		"name":             name,
		"credentials":      map[string]any{"api_key": "sk-face-" + strings.ToLower(name)},
		"supportedModels":  testSupportModelObjects(model),
		"healthCheckModel": model,
		"status":           "active",
	}
	if family != "" {
		body["protocolFamily"] = family
	}
	if face != "" {
		body["protocolFace"] = face
	}
	if baseURL != "" {
		body["baseUrl"] = baseURL
	}
	if domain != "" {
		body["capabilityDomain"] = domain
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// protocolFaceStoredModes 返回账户唯一连接的落库 endpoint mode 集（SQL 排序）。
func protocolFaceStoredModes(t *testing.T, env *testEnv, accountID string) []string {
	t.Helper()
	connectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, accountID)
	rows, err := env.db.Query(env.bindFixture(
		`SELECT endpoint_mode FROM account_endpoint_modes WHERE connection_id = ? ORDER BY endpoint_mode`), connectionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	modes := []string{}
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			t.Fatal(err)
		}
		modes = append(modes, mode)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return modes
}

func assertProtocolFaceModes(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("endpoint modes = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("endpoint modes = %v, want %v", got, want)
		}
	}
}

// protocolFaceListItem 从管理列表响应中按账户 ID 取行。
func protocolFaceListItem(t *testing.T, payload map[string]any, accountID string) map[string]any {
	t.Helper()
	items, ok := dataMap(t, payload)["items"].([]any)
	if !ok {
		t.Fatalf("列表载荷缺少 items: %v", payload)
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if item["id"] == accountID {
			return item
		}
	}
	t.Fatalf("列表载荷缺少账户 %s: %v", accountID, payload)
	return nil
}

// TestProtocolFaceCreateLocksEndpointModes 是协议单选完成判定用例：显式面落
// accounts.protocol_face 并把 mode 集收窄为该面的能力集；缺省落 preset 首个
// 声明面（gpt = chat_completions）；详情与列表读面回显同值。
func TestProtocolFaceCreateLocksEndpointModes(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	cases := []struct {
		name           string
		face           string
		wantFace       string
		wantModes      []string
		wantHealthMode string
	}{
		{"pf-default", "", "chat_completions", []string{"chat_json", "chat_sse"}, "chat_sse"},
		{"pf-responses", "responses", "responses", []string{"responses_json", "responses_sse"}, "responses_sse"},
		// 大小写与空白归一化后落词表原值。
		{"pf-chat", "  Chat_Completions ", "chat_completions", []string{"chat_json", "chat_sse"}, "chat_sse"},
	}
	for _, testCase := range cases {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			protocolFaceCreateBody(t, testCase.name, "gpt", "openai", testCase.face,
				"https://api.openai.com/v1", "", "gpt-4o-mini"))
		if code != http.StatusCreated {
			t.Fatalf("%s create: %d %v", testCase.name, code, payload)
		}
		id := dataMap(t, payload)["id"].(string)
		if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, id); preset != "gpt_openai_v1" {
			t.Fatalf("%s connection preset = %q, want gpt_openai_v1", testCase.name, preset)
		}
		if got := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); got != testCase.wantFace {
			t.Fatalf("%s accounts.protocol_face = %q, want %q", testCase.name, got, testCase.wantFace)
		}
		assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, id), testCase.wantModes)
		if got := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); got != testCase.wantHealthMode {
			t.Fatalf("%s health_check_endpoint_mode = %q, want %q", testCase.name, got, testCase.wantHealthMode)
		}

		// 详情读面：协议恒回显字符串。
		code, detail := env.do(t, http.MethodGet, "/__aisys__/api/accounts/"+id, "")
		if code != http.StatusOK {
			t.Fatalf("%s detail: %d %v", testCase.name, code, detail)
		}
		detailData := dataMap(t, detail)
		if gotFace := detailData["protocolFace"]; gotFace != testCase.wantFace {
			t.Fatalf("%s 详情 protocolFace = %v, want %q", testCase.name, gotFace, testCase.wantFace)
		}

		// 列表读面同源（管理列表直接读 accounts.protocol_face）。
		code, list := env.do(t, http.MethodGet, "/__aisys__/api/accounts?page=1&pageSize=50", "")
		if code != http.StatusOK {
			t.Fatalf("%s list: %d %v", testCase.name, code, list)
		}
		listItem := protocolFaceListItem(t, list, id)
		if gotFace := listItem["protocolFace"]; gotFace != testCase.wantFace {
			t.Fatalf("%s 列表 protocolFace = %v, want %q", testCase.name, gotFace, testCase.wantFace)
		}
	}
}

// TestProtocolFaceDeepSeekMessagesResolution 验证 messages 面经 anthropic
// 协议族解析到 deepseek_anthropic_v1（face 优先于默认 openai 档）。
func TestProtocolFaceDeepSeekMessagesResolution(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "deepseek")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-deepseek-messages", "deepseek", "", "messages", "", "", "deepseek-chat"))
	if code != http.StatusCreated {
		t.Fatalf("deepseek messages create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, id); preset != "deepseek_anthropic_v1" {
		t.Fatalf("deepseek messages preset = %q, want deepseek_anthropic_v1", preset)
	}
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "messages" {
		t.Fatalf("deepseek messages protocol_face = %q, want messages", face)
	}
	assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, id), []string{"messages_json", "messages_sse"})
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "messages_sse" {
		t.Fatalf("deepseek messages health_check_endpoint_mode = %q, want messages_sse", mode)
	}
}

// TestProtocolFaceXAIResponsesHealthCheckMode 锁定 xAI Responses 新建账户的
// 检查形态按面取流式：领域默认 chat_sse 不在面集合内时不得落 responses_json。
func TestProtocolFaceXAIResponsesHealthCheckMode(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "xai")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-xai-responses", "xai", "openai", "responses", "https://api.x.ai/v1", "", "grok-2"))
	if code != http.StatusCreated {
		t.Fatalf("xai responses create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "responses" {
		t.Fatalf("xai responses protocol_face = %q, want responses", face)
	}
	if mode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, id); mode != "responses_sse" {
		t.Fatalf("xai responses health_check_endpoint_mode = %q, want responses_sse", mode)
	}
}

// TestProtocolFaceAbsentDefaultsToFirstDeclaredFace 锁定缺省协议 = preset 首个
// 声明面（账户恒落单面，不存在「全部面」）：多面档案 gpt 落 chat_completions
// 且只剩 chat 对；单面档案 anthropic 落 messages 并保留 message_token_counting
// （面的完整能力集，不因选面丢附属能力）；gemini 原生落 generate_content 并
// 保留 interactions / count_tokens / embed_content。
func TestProtocolFaceAbsentDefaultsToFirstDeclaredFace(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "xai")
	env.seedVendor(t, "anthropic")
	env.seedVendor(t, "gemini")

	cases := []struct {
		name      string
		provider  string
		baseURL   string
		model     string
		wantFace  string
		wantModes []string
	}{
		{"pf-default-gpt", "gpt", "https://api.openai.com/v1", "gpt-4o-mini", "chat_completions",
			[]string{"chat_json", "chat_sse"}},
		{"pf-default-xai", "xai", "https://api.x.ai/v1", "grok-2", "chat_completions",
			[]string{"chat_json", "chat_sse"}},
		{"pf-default-anthropic", "anthropic", "https://api.anthropic.com/v1", "claude-sonnet-4-5", "messages",
			[]string{"message_token_counting", "messages_json", "messages_sse"}},
		{"pf-default-gemini", "gemini", "https://generativelanguage.googleapis.com/v1beta", "gemini-2.5-flash", "generate_content",
			[]string{"count_tokens", "embed_content", "generate_content_json", "generate_content_sse", "interactions_json", "interactions_sse"}},
	}
	for _, testCase := range cases {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			protocolFaceCreateBody(t, testCase.name, testCase.provider, "", "", testCase.baseURL, "", testCase.model))
		if code != http.StatusCreated {
			t.Fatalf("%s create: %d %v", testCase.name, code, payload)
		}
		id := dataMap(t, payload)["id"].(string)
		assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, id), testCase.wantModes)
		if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != testCase.wantFace {
			t.Fatalf("%s 缺省协议应落首个声明面 %q, got %q", testCase.name, testCase.wantFace, face)
		}
	}
}

// TestProtocolFaceNonChatDomainFace 五域协议由能力域唯一决定：入参面等于域名
// 被接受并落域名，不提交同样落域名；五域账户 mode 集恒空（声明面退役）。
func TestProtocolFaceNonChatDomainFace(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "volcengine")

	for _, face := range []string{"video", ""} {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			protocolFaceCreateBody(t, "pf-video-"+face, "volcengine", "", face, "", "video", "doubao-seedance-1-0-pro"))
		if code != http.StatusCreated {
			t.Fatalf("video face=%q create: %d %v", face, code, payload)
		}
		id := dataMap(t, payload)["id"].(string)
		if got := env.queryCell(t, `SELECT protocol_face FROM accounts WHERE id = ?`, id); got != "video" {
			t.Fatalf("五域 protocol_face = %q, want video", got)
		}
		if modes := protocolFaceStoredModes(t, env, id); len(modes) != 0 {
			t.Fatalf("五域账户不得声明 endpoint mode，got %v", modes)
		}
	}
}

// TestProtocolFaceInvalidRejected 覆盖无效面、面与显式协议族冲突、非 chat 域
// 提交非域名面三臂：统一 400「协议无效」，且不落账户行（非 chat 域入参面
// 只接受空或等于域名，设计 §8；2026-12-02 去供应商化批曾在创建链上静默忽略，
// 2026-12-03 回正）。
func TestProtocolFaceInvalidRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "xai")
	env.seedVendor(t, "volcengine")

	cases := []struct {
		name     string
		provider string
		family   string
		face     string
		baseURL  string
		domain   string
		model    string
	}{
		{"pf-bogus", "gpt", "openai", "bogus", "https://api.openai.com/v1", "", "gpt-4o-mini"},
		{"pf-gpt-messages", "gpt", "", "messages", "https://api.openai.com/v1", "", "gpt-4o-mini"},
		{"pf-family-conflict", "gpt", "anthropic", "responses", "https://api.openai.com/v1", "", "gpt-4o-mini"},
		{"pf-nonchat", "volcengine", "", "chat_completions", "", "image", "volc-img"},
	}
	for _, testCase := range cases {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
			protocolFaceCreateBody(t, testCase.name, testCase.provider, testCase.family, testCase.face,
				testCase.baseURL, testCase.domain, testCase.model))
		// 2026-12-02 去供应商化批起文案带具体协议值（「协议无效：<face>」）。
		message, _ := payload["message"].(string)
		if code != http.StatusBadRequest || !strings.HasPrefix(message, "协议无效") {
			t.Fatalf("%s: %d %v (want 400 协议无效)", testCase.name, code, payload)
		}
		if count := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = ?`, testCase.name); count != 0 {
			t.Fatalf("%s 无效面不得落账户行：%d", testCase.name, count)
		}
	}
}

// TestProtocolFaceCloneInheritanceAndOverride 验证克隆缺省继承源账户
// protocol_face（含 mode 收窄），显式提交新面时按面重新解析、不继承源面。
func TestProtocolFaceCloneInheritanceAndOverride(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-clone-source", "gpt", "openai", "responses",
			"https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("clone source create: %d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)

	// 缺省面/协议族/baseUrl：继承源连接事实与 protocol_face。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		b1CloneAccountPayload(t, "pf-clone-inherit", "chat", sourceID,
			[]string{"gpt-4o-mini"}, map[string]any{"api_key": "sk-face-clone-inherit"}))
	if code != http.StatusCreated {
		t.Fatalf("clone inherit: %d %v", code, payload)
	}
	inheritedID := dataMap(t, payload)["id"].(string)
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, inheritedID); face != "responses" {
		t.Fatalf("克隆继承面 = %q, want responses", face)
	}
	if preset := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE account_id = ?`, inheritedID); preset != "gpt_openai_v1" {
		t.Fatalf("克隆连接 preset = %q, want gpt_openai_v1", preset)
	}
	assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, inheritedID), []string{"responses_json", "responses_sse"})

	// 显式提交 chat 面：按新面重新解析（覆盖源 responses 面）。
	overrideBody := map[string]any{
		"providerCode":     "gpt",
		"name":             "pf-clone-override",
		"capabilityDomain": "chat",
		"credentials":      map[string]any{"api_key": "sk-face-clone-override"},
		"supportedModels":  testSupportModelObjects("gpt-4o-mini"),
		"status":           "active",
		"cloneSourceId":    sourceID,
		"protocolFace":     "chat_completions",
	}
	raw, err := json.Marshal(overrideBody)
	if err != nil {
		t.Fatal(err)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusCreated {
		t.Fatalf("clone override: %d %v", code, payload)
	}
	overrideID := dataMap(t, payload)["id"].(string)
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, overrideID); face != "chat_completions" {
		t.Fatalf("克隆显式面 = %q, want chat_completions", face)
	}
	assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, overrideID), []string{"chat_json", "chat_sse"})
}

// TestProtocolFacePatchRejected PATCH 不接收 protocolFace（未知键 400），
// 与协议族同级不可变。
func TestProtocolFacePatchRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-patch", "gpt", "openai", "", "https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"protocolFace":"responses"}`)
	if code != http.StatusBadRequest || payload["message"] != "账户更新参数无效" {
		t.Fatalf("PATCH protocolFace: %d %v (want 400 账户更新参数无效)", code, payload)
	}
	if face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); face != "chat_completions" {
		t.Fatalf("PATCH 被拒后 protocol_face 不得变化：%q", face)
	}
}

// TestProtocolFaceCredentialPatchKeepsShadow 凭据 PATCH 不得把单协议账户的凭据
// 影子 supported_endpoint_modes 扩回 preset 全量（T268 根治；revision 41 终态：
// 影子 == 所选协议完整能力集，与连接面同源）。
func TestProtocolFaceCredentialPatchKeepsShadow(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-shadow", "gpt", "openai", "responses", "https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	want := []string{"responses_json", "responses_sse"}
	shadow := func() []string {
		sealed := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, id)
		var credentials Credentials
		if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
			t.Fatal(err)
		}
		modes := credentialEndpointModes(credentials)
		slices.Sort(modes)
		return modes
	}
	assertProtocolFaceModes(t, shadow(), want)

	// 仅改凭据（换 Key）：影子保持所选协议能力集，连接面不变。
	code, payload = env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"credentials":{"api_key":"sk-face-rotated"}}`)
	if code != http.StatusOK {
		t.Fatalf("credentials patch: %d %v", code, payload)
	}
	assertProtocolFaceModes(t, shadow(), want)
	assertProtocolFaceModes(t, protocolFaceStoredModes(t, env, id), want)
}

// TestResolveCreateConnectionRelaxedPresets 钉住 2026-12-01 协议面放宽批的
// 纯函数解析面：5 家既有 preset 的 Responses 面（deepseek/qwen/volcengine/
// glm/xai）与 5 个新 preset 的 face→family→preset 唯一解析 + mode 集收窄
// （数据全部来自 contracts 面声明表，init 已校验 face modes ⊆ AllowedModes；
// 本测试只钉解析结果不复制第二份收窄表）。
func TestResolveCreateConnectionRelaxedPresets(t *testing.T) {
	chatPair := []string{"chat_json", "chat_sse"}
	cases := []struct {
		name         string
		driver       string
		family       string
		face         string
		wantPreset   string
		wantModes    []string
		wantBaseURL  string
		wantFaceKeep string
	}{
		{name: "deepseek responses", driver: "deepseek", family: "openai", face: "responses",
			wantPreset: "deepseek_openai_v1", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://api.deepseek.com/v1", wantFaceKeep: "responses"},
		{name: "qwen responses（兼容模式版本根链）", driver: "qwen", family: "openai", face: "responses",
			wantPreset: "qwen_dashscope", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", wantFaceKeep: "responses"},
		{name: "volcengine responses", driver: "volcengine", family: "openai", face: "responses",
			wantPreset: "volcengine_ark", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://ark.cn-beijing.volces.com/api/v3", wantFaceKeep: "responses"},
		{name: "glm responses（origin 特判链）", driver: "glm", family: "openai", face: "responses",
			wantPreset: "glm_general_openai_v1", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://open.bigmodel.cn/api/paas/v4", wantFaceKeep: "responses"},
		{name: "xai responses（官方 xai-sdk-ts 覆盖）", driver: "xai", family: "openai", face: "responses",
			wantPreset: "xai_openai_v1", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://api.x.ai/v1", wantFaceKeep: "responses"},
		{name: "anthropic OpenAI 兼容层 chat（Bearer）", driver: "anthropic", family: "openai", face: "chat_completions",
			wantPreset: "anthropic_openai_v1", wantModes: []string{"chat_json", "chat_sse"},
			wantBaseURL: "https://api.anthropic.com/v1", wantFaceKeep: "chat_completions"},
		{name: "qwen anthropic messages（无 count_tokens）", driver: "qwen", family: "anthropic", face: "messages",
			wantPreset: "qwen_anthropic_v1", wantModes: []string{"messages_json", "messages_sse"},
			wantBaseURL: "https://dashscope.aliyuncs.com/apps/anthropic/v1", wantFaceKeep: "messages"},
		{name: "volcengine anthropic messages（面的完整能力集含 message_token_counting）", driver: "volcengine", family: "anthropic", face: "messages",
			wantPreset: "volcengine_anthropic_v1", wantModes: []string{"message_token_counting", "messages_json", "messages_sse"},
			wantBaseURL: "https://ark.cn-beijing.volces.com/api/compatible/v1", wantFaceKeep: "messages"},
		{name: "minimax openai chat（面锁定对）", driver: "minimax", family: "openai", face: "chat_completions",
			wantPreset: "minimax_openai_v1", wantModes: []string{"chat_json", "chat_sse"},
			wantBaseURL: "https://api.minimax.cn/v1", wantFaceKeep: "chat_completions"},
		{name: "minimax openai responses", driver: "minimax", family: "openai", face: "responses",
			wantPreset: "minimax_openai_v1", wantModes: []string{"responses_json", "responses_sse"},
			wantBaseURL: "https://api.minimax.cn/v1", wantFaceKeep: "responses"},
		{name: "minimax anthropic messages（面的完整能力集含 message_token_counting）", driver: "minimax", family: "anthropic", face: "messages",
			wantPreset: "minimax_anthropic_v1", wantModes: []string{"message_token_counting", "messages_json", "messages_sse"},
			wantBaseURL: "https://api.minimax.cn/anthropic/v1", wantFaceKeep: "messages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := resolveCreateConnection(accountscore.CapabilityDomainChat, tc.driver, tc.family, tc.face, "")
			if err != nil {
				t.Fatalf("resolveCreateConnection: %v", err)
			}
			if resolved.preset != tc.wantPreset || resolved.baseURL != tc.wantBaseURL {
				t.Fatalf("preset/baseURL = %q/%q, want %q/%q", resolved.preset, resolved.baseURL, tc.wantPreset, tc.wantBaseURL)
			}
			assertProtocolFaceModes(t, sortedCopyForAssert(resolved.modes), tc.wantModes)
		})
	}

	// face 缺省 = preset 首个声明面（账户恒落单面）：多面档案落 chat_completions
	// 只剩 chat 对；单面 anthropic 档保留 message_token_counting（面的完整能力
	// 集，不因选面丢附属能力）；解析结果 protocolFace 恒非空。
	defaults := []struct {
		name       string
		driver     string
		family     string
		wantPreset string
		wantFace   string
		wantModes  []string
	}{
		{name: "minimax openai 缺省首面", driver: "minimax", family: "openai",
			wantPreset: "minimax_openai_v1", wantFace: "chat_completions", wantModes: chatPair},
		{name: "minimax anthropic 缺省三值", driver: "minimax", family: "anthropic",
			wantPreset: "minimax_anthropic_v1", wantFace: "messages", wantModes: []string{"message_token_counting", "messages_json", "messages_sse"}},
		{name: "volcengine anthropic 缺省三值", driver: "volcengine", family: "anthropic",
			wantPreset: "volcengine_anthropic_v1", wantFace: "messages", wantModes: []string{"message_token_counting", "messages_json", "messages_sse"}},
		{name: "qwen anthropic 缺省两值", driver: "qwen", family: "anthropic",
			wantPreset: "qwen_anthropic_v1", wantFace: "messages", wantModes: []string{"messages_json", "messages_sse"}},
		{name: "anthropic openai 缺省 chat 对", driver: "anthropic", family: "openai",
			wantPreset: "anthropic_openai_v1", wantFace: "chat_completions", wantModes: chatPair},
		{name: "glm openai 缺省首面", driver: "glm", family: "openai",
			wantPreset: "glm_general_openai_v1", wantFace: "chat_completions", wantModes: chatPair},
		{name: "deepseek openai 缺省首面", driver: "deepseek", family: "openai",
			wantPreset: "deepseek_openai_v1", wantFace: "chat_completions", wantModes: chatPair},
	}
	for _, tc := range defaults {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := resolveCreateConnection(accountscore.CapabilityDomainChat, tc.driver, tc.family, "", "")
			if err != nil {
				t.Fatalf("resolveCreateConnection: %v", err)
			}
			if resolved.preset != tc.wantPreset || resolved.protocolFace != tc.wantFace {
				t.Fatalf("preset/protocolFace = %q/%q, want %q/%q", resolved.preset, resolved.protocolFace, tc.wantPreset, tc.wantFace)
			}
			assertProtocolFaceModes(t, sortedCopyForAssert(resolved.modes), tc.wantModes)
		})
	}

	// 五域：协议 = 域名，入参面只接受空或等于域名；modes 恒空。
	for _, face := range []string{"", "video"} {
		resolved, err := resolveCreateConnection("video", "volcengine", "", face, "")
		if err != nil || resolved.protocolFace != "video" || len(resolved.modes) != 0 {
			t.Fatalf("video face=%q: %+v, %v (want protocolFace=video, modes 空)", face, resolved, err)
		}
	}
	if _, err := resolveCreateConnection("video", "volcengine", "", "chat_completions", ""); err == nil {
		t.Fatal("五域提交非域名面应拒绝")
	}

	// fail-closed：gemini OpenAI Chat 未声明 Responses 面（官方兼容层无
	// Responses，正面证据），未声明面必须拒绝。
	if _, err := resolveCreateConnection(accountscore.CapabilityDomainChat, "gemini", "openai", "responses", ""); err == nil {
		t.Fatal("gemini OpenAI Chat responses 面应拒绝（未声明）")
	}
}

// TestProtocolFaceDraftTestFollowsFace 锁定草稿测试按目标协议解析（T269 及
// 2026-12-02 多协议编辑草稿完成判定）：
//   - 未保存草稿：protocolFace 决定连接 mode 集与凭据影子，检查形态必须属于该面；
//     面缺省与创建链同规则取 preset 首个声明面；
//   - 已保存账户草稿：十家厂商允许在当前 preset 声明面内切换（GPT responses 切
//     chat_completions 放行并按 chat_completions 派生），跨协议族（messages）
//     返回 400「账户测试草稿与当前账户协议不一致」；未提交面回落账户行 protocol_face；
//   - 解析层接收 protocolFace 键并归一小写，非字符串拒绝。
func TestProtocolFaceDraftTestFollowsFace(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	access := AccessScope{ViewerID: adminID, IsAdmin: true}
	draftInput := func(face, healthMode string) *TestDraftAccountInput {
		return &TestDraftAccountInput{
			ProviderCode:            "gpt",
			ProtocolFace:            face,
			Name:                    "协议面草稿",
			GroupID:                 "grp-default-" + adminID,
			Credentials:             Credentials{"api_key": "sk-face-draft", "base_url": "https://api.openai.com/v1"},
			SupportedModels:         []string{"gpt-4o-mini"},
			HealthCheckModel:        "gpt-4o-mini",
			HealthCheckEndpointMode: healthMode,
		}
	}
	draftModes := func(draft *TestDraftSnapshot) []string {
		modes := supportedEndpointModesFromCredentials(Credentials(draft.Credentials))
		slices.Sort(modes)
		return modes
	}

	// 未保存草稿：显式 Responses 面 → 连接与凭据影子只剩 Responses 对，且
	// clientCompatibility 固定为 openai_standard（不再派生 codex_responses）。
	draft, err := env.store.prepareAccountDraftTestSnapshot(context.Background(), draftInput("responses", "responses_sse"), access, "")
	if err != nil {
		t.Fatalf("Responses 面草稿应通过快照准备：%v", err)
	}
	assertProtocolFaceModes(t, draftModes(draft), []string{"responses_json", "responses_sse"})
	if draft.HealthCheckEndpointMode != "responses_sse" {
		t.Fatalf("检查形态应保持 Responses 面：%q", draft.HealthCheckEndpointMode)
	}
	if draft.ClientCompatibility != "openai_standard" {
		t.Fatalf("未保存 GPT Responses 草稿 clientCompatibility 应为 openai_standard，got %q", draft.ClientCompatibility)
	}

	// 面缺省 = preset 首个声明面（gpt → Chat Completions）。
	draft, err = env.store.prepareAccountDraftTestSnapshot(context.Background(), draftInput("", "chat_sse"), access, "")
	if err != nil {
		t.Fatalf("缺省面草稿应通过快照准备：%v", err)
	}
	assertProtocolFaceModes(t, draftModes(draft), []string{"chat_json", "chat_sse"})

	// 锁定 Responses 面后提交 chat_sse 检查形态：不属于该面，拒绝。
	if _, err = env.store.prepareAccountDraftTestSnapshot(context.Background(), draftInput("responses", "chat_sse"), access, ""); err == nil {
		t.Fatal("Responses 面草稿不得按 chat_sse 形态测试")
	}
	// 词表外面与创建链同一消息拒绝。
	if _, err = env.store.prepareAccountDraftTestSnapshot(context.Background(), draftInput("bogus", "chat_sse"), access, ""); err == nil {
		t.Fatal("词表外协议面应拒绝")
	}

	// 已保存账户：GPT responses 账户允许同 preset 声明面内切换到 chat_completions，
	// 跨协议族（messages）仍返回 400「账户测试草稿与当前账户协议不一致」。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		protocolFaceCreateBody(t, "pf-draft-saved", "gpt", "openai", "responses", "https://api.openai.com/v1", "", "gpt-4o-mini"))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	savedID := dataMap(t, payload)["id"].(string)
	view, err := env.store.FindAccountForTestView(context.Background(), access, savedID)
	if err != nil || view == nil {
		t.Fatalf("已保存账户测试视图应返回：%v %v", view, err)
	}
	draft, err = env.store.savedAccountDraftTestSnapshot(context.Background(), view, draftInput("chat_completions", "chat_sse"), access)
	if err != nil {
		t.Fatalf("saved 草稿同 preset 内切 chat_completions 应放行：%v", err)
	}
	assertProtocolFaceModes(t, draftModes(draft), []string{"chat_json", "chat_sse"})
	if draft.HealthCheckEndpointMode != "chat_sse" {
		t.Fatalf("切面后检查形态应为 chat_sse：%q", draft.HealthCheckEndpointMode)
	}
	if draft.ClientCompatibility != "openai_standard" {
		t.Fatalf("saved 草稿 clientCompatibility 应为 openai_standard，got %q", draft.ClientCompatibility)
	}
	if _, err = env.store.savedAccountDraftTestSnapshot(context.Background(), view, draftInput("messages", "messages_sse"), access); err == nil {
		t.Fatal("saved 草稿跨协议族提交 messages 应拒绝")
	} else if validationErr, ok := err.(*ValidationError); !ok || validationErr.Message != "账户测试草稿与当前账户协议不一致" {
		t.Fatalf("saved 草稿跨协议族应 400「账户测试草稿与当前账户协议不一致」，got %v", err)
	}
	draft, err = env.store.savedAccountDraftTestSnapshot(context.Background(), view, draftInput("", "responses_sse"), access)
	if err != nil {
		t.Fatalf("saved 草稿未提交面应回落账户行协议放行：%v", err)
	}
	assertProtocolFaceModes(t, draftModes(draft), []string{"responses_json", "responses_sse"})

	// 解析层：protocolFace 键接收并归一小写；非字符串拒绝。
	base := func(face any) map[string]any {
		record := map[string]any{
			"providerCode": "gpt",
			"name":         "草稿",
			"type":         "api_key",
			"groupId":      "grp-1",
		}
		if face != nil {
			record["protocolFace"] = face
		}
		return record
	}
	input, message := parseTestDraftAccountInput(base(" Responses "))
	if message != "" || input == nil || input.ProtocolFace != "responses" {
		protocolFace := ""
		if input != nil {
			protocolFace = input.ProtocolFace
		}
		t.Fatalf("protocolFace 应接受并归一小写：%q %q", message, protocolFace)
	}
	input, message = parseTestDraftAccountInput(base(nil))
	if message != "" || input == nil || input.ProtocolFace != "" {
		t.Fatalf("protocolFace 缺省应为空串：%q", message)
	}
	if _, message = parseTestDraftAccountInput(base([]any{"responses"})); message == "" {
		t.Fatal("protocolFace 非字符串应在解析层拒绝")
	}
}

// sortedCopyForAssert 返回排序副本（面声明 modes 顺序为声明序，断言统一排序
// 比较，与 protocolFaceStoredModes 同口径）。
func sortedCopyForAssert(modes []string) []string {
	out := append([]string{}, modes...)
	slices.Sort(out)
	return out
}
