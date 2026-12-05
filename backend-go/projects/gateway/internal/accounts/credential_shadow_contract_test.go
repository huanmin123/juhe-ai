package accounts

// 凭据影子 supported_endpoint_modes 写法契约（BUG-0378）：maintenance revision 41
// 步骤的 Verify 在每次升级 postflight 对全库复核影子，判据必须是运行时写链的
// 上界而不是某一种写法。本测试钉住各写路径实际落库的影子形态，并在每一步之后
// 复核 maintenance 判据「测试协议面能力集 ⊆ 影子 ⊆ 账户已声明 mode」：
//   - 连接整替换（创建 / 克隆 / 导入、protocols 或 testProtocol 编辑 PATCH、通用
//     中转账户仅改 Base URL）后影子 = 测试协议所属连接的 endpoint mode 集，同族
//     多协议即并集；
//   - 其余不带连接整替换、但带凭据或 Base URL 变更的 PATCH（厂商账户仅改
//     Base URL 同此分支）与批量编辑凭据配置后影子 = 测试协议面能力集
//     （accountscore.CredentialShadowModes）；
//   - 不触碰凭据的 PATCH 不改影子。
// 运行时写链若新增影子写法，须同步 maintenance 侧 Verify 判据与矩阵测试
// （maintenance cmd/juhe-ai-maintenance/upgrade_rev41_multi_protocol_pg_test.go）。

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// credentialShadowStored 读取账户凭据影子 supported_endpoint_modes（保持落库顺序）。
func credentialShadowStored(t *testing.T, env *testEnv, accountID string) []string {
	t.Helper()
	var sealed string
	if err := env.db.QueryRow(env.bindFixture(
		`SELECT credentials_encrypted FROM accounts WHERE id = ?`), accountID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := DecryptJSON(testSecret, sealed, &payload); err != nil {
		t.Fatal(err)
	}
	return testStringsFromAny(t, payload["supported_endpoint_modes"])
}

// accountConnectionStoredModes 返回指定连接的落库 endpoint mode 集（SQL 排序）。
func accountConnectionStoredModes(t *testing.T, env *testEnv, connectionID string) []string {
	t.Helper()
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

// accountDeclaredEndpointModes 返回账户全部连接的 endpoint mode 并集（SQL 排序）。
func accountDeclaredEndpointModes(t *testing.T, env *testEnv, accountID string) []string {
	t.Helper()
	rows, err := env.db.Query(env.bindFixture(`SELECT account_endpoint_modes.endpoint_mode
		FROM account_connections
		INNER JOIN account_endpoint_modes ON account_endpoint_modes.connection_id = account_connections.id
		WHERE account_connections.account_id = ?`), accountID)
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
		if !slices.Contains(modes, mode) {
			modes = append(modes, mode)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(modes)
	return modes
}

func endpointModeSubset(subset, superset []string) bool {
	for _, mode := range subset {
		if !slices.Contains(superset, mode) {
			return false
		}
	}
	return true
}

// assertShadowEnvelope 复核 maintenance revision 41 Verify 判据（区间语义）：测试
// 协议面能力集 ⊆ 影子 ⊆ 账户已声明 mode，且检查形态属于测试协议面能力集。
func assertShadowEnvelope(t *testing.T, env *testEnv, step, accountID string) {
	t.Helper()
	face := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, accountID)
	healthPreset := env.queryCell(t, `SELECT account_connections.connection_preset_code
		FROM accounts
		INNER JOIN account_connections ON account_connections.id = accounts.health_check_connection_id
		WHERE accounts.id = ?`, accountID)
	required := contracts.ProtocolFaceModes(healthPreset, face)
	shadow := credentialShadowStored(t, env, accountID)
	declared := accountDeclaredEndpointModes(t, env, accountID)
	healthMode := env.queryCell(t, `SELECT health_check_endpoint_mode FROM accounts WHERE id = ?`, accountID)
	if len(required) == 0 || !endpointModeSubset(required, shadow) || !endpointModeSubset(shadow, declared) ||
		!slices.Contains(required, healthMode) {
		t.Fatalf("%s：账户 %s 不满足 maintenance 判据（面 %s 能力集 %v ⊆ 影子 %v ⊆ 已声明 %v，检查形态 %q）",
			step, accountID, face, required, shadow, declared, healthMode)
	}
}

func TestCredentialShadowWriteContract(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	chatPair := []string{"chat_json", "chat_sse"}
	responsesPair := []string{"responses_json", "responses_sse"}
	openaiFaces := []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	messagesFace := []string{"message_token_counting", "messages_json", "messages_sse"}

	create := func(body string) string {
		t.Helper()
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", body)
		if code != http.StatusCreated {
			t.Fatalf("create: %d %v", code, payload)
		}
		return dataMap(t, payload)["id"].(string)
	}
	patch := func(id, body string) {
		t.Helper()
		code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id, body)
		if code != http.StatusOK {
			t.Fatalf("patch %s: %d %v", id, code, payload)
		}
	}
	revision := func(id string) string {
		t.Helper()
		return env.queryCell(t, `SELECT CAST(config_revision AS TEXT) FROM accounts WHERE id = ?`, id)
	}
	protocolsPatch := func(id, protocols, testProtocol string) string {
		t.Helper()
		return `{"expectedConfigRevision":` + revision(id) + `,"protocols":` + protocols +
			`,"testProtocol":"` + testProtocol + `"}`
	}
	// assertShadowState 断言账户当前终态（测试协议面、凭据影子、测试协议所属
	// 连接的 mode 集）并复核 maintenance 判据。
	assertShadowState := func(step, id, face string, shadow, healthModes []string) {
		t.Helper()
		if got := env.queryCell(t, `SELECT COALESCE(protocol_face, '') FROM accounts WHERE id = ?`, id); got != face {
			t.Fatalf("%s：protocol_face = %q, want %q", step, got, face)
		}
		if got := credentialShadowStored(t, env, id); !slices.Equal(got, shadow) {
			t.Fatalf("%s：凭据影子 = %v, want %v", step, got, shadow)
		}
		healthConnectionID := env.queryCell(t, `SELECT health_check_connection_id FROM accounts WHERE id = ?`, id)
		if got := accountConnectionStoredModes(t, env, healthConnectionID); !slices.Equal(got, healthModes) {
			t.Fatalf("%s：测试协议连接 mode = %v, want %v", step, got, healthModes)
		}
		assertShadowEnvelope(t, env, step, id)
	}

	// A：十家厂商账户。
	idGPT := create(protocolFaceCreateBody(t, "shadow-gpt", "gpt", "openai", "", "https://api.openai.com/v1", "", "gpt-4o-mini"))
	assertShadowState("厂商账户创建（缺省面）", idGPT, "chat_completions", chatPair, chatPair)

	// 协议编辑：影子 = 测试协议连接的 mode 集，同族多协议即并集。
	patch(idGPT, protocolsPatch(idGPT, `["chat_completions","responses"]`, "responses"))
	assertShadowState("厂商账户协议编辑", idGPT, "responses", openaiFaces, openaiFaces)

	// 不触碰凭据的 PATCH：影子与连接都不动。
	patch(idGPT, `{"expectedConfigRevision":`+revision(idGPT)+`,"priority":5}`)
	assertShadowState("厂商账户仅改优先级", idGPT, "responses", openaiFaces, openaiFaces)

	// 换 Key（无协议编辑）：影子重封为测试协议面能力集，四 mode 连接声明不动。
	patch(idGPT, `{"expectedConfigRevision":`+revision(idGPT)+`,"credentials":{"api_key":"sk-shadow-rotated"}}`)
	assertShadowState("厂商账户换 Key", idGPT, "responses", responsesPair, openaiFaces)

	// 批量编辑凭据配置（批量至少两个目标）：与换 Key 同一重封。
	batchTargets := []string{}
	for _, name := range []string{"shadow-gpt-batch", "shadow-gpt-batch-2"} {
		id := create(protocolFaceCreateBody(t, name, "gpt", "openai", "", "https://api.openai.com/v1", "", "gpt-4o-mini"))
		patch(id, protocolsPatch(id, `["chat_completions","responses"]`, "responses"))
		assertShadowState("批量编辑前 "+name, id, "responses", openaiFaces, openaiFaces)
		batchTargets = append(batchTargets, id)
	}
	code, updated := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		`{"targets":[{"accountId":"`+batchTargets[0]+`","configRevision":`+revision(batchTargets[0])+
			`},{"accountId":"`+batchTargets[1]+`","configRevision":`+revision(batchTargets[1])+
			`}],"updates":{"serviceTierOverride":{"enabled":true,"value":"default"}}}`)
	if code != http.StatusOK {
		t.Fatalf("batch-update: %d %v", code, updated)
	}
	for _, id := range batchTargets {
		assertShadowState("厂商账户批量编辑凭据配置 "+id, id, "responses", responsesPair, openaiFaces)
	}

	// 克隆：携带克隆上下文回显的协议集合与测试协议时，副本影子 = 测试协议连接
	// 的 mode 集；缺省继承源连接事实的副本同样必须落在 maintenance 判据内。
	cloneBody := func(name string, extra map[string]any) string {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal([]byte(b1CloneAccountPayload(t, name, "chat", idGPT,
			[]string{"gpt-4o-mini"}, map[string]any{"api_key": "sk-shadow-" + name})), &body); err != nil {
			t.Fatal(err)
		}
		for key, value := range extra {
			body[key] = value
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	idClone := create(cloneBody("shadow-clone", map[string]any{
		"protocols": []string{"chat_completions", "responses"}, "testProtocol": "responses"}))
	assertShadowState("克隆多协议源账户", idClone, "responses", openaiFaces, openaiFaces)
	assertShadowEnvelope(t, env, "缺省继承的克隆", create(cloneBody("shadow-clone-inherit", nil)))

	// B：通用中转同族多协议。
	idRelay := create(genericCreateBody(t, "shadow-relay", []string{"gpt-4o-mini"},
		[]string{"chat_completions", "responses"}, "chat_completions"))
	assertShadowState("通用中转创建（同族多协议）", idRelay, "chat_completions", openaiFaces, openaiFaces)

	// 仅改测试协议也是协议编辑：影子仍为测试协议所属连接的 mode 集。
	patch(idRelay, `{"expectedConfigRevision":`+revision(idRelay)+`,"testProtocol":"responses"}`)
	assertShadowState("通用中转改测试协议", idRelay, "responses", openaiFaces, openaiFaces)

	// 仅改 Base URL：通用中转账户把站点根重新派生到全部连接行，同属连接整
	// 替换链，影子仍为测试协议连接的 mode 集。
	patch(idRelay, `{"expectedConfigRevision":`+revision(idRelay)+`,"baseUrl":"https://relay-two.example"}`)
	assertShadowState("通用中转改 Base URL", idRelay, "responses", openaiFaces, openaiFaces)

	// C：通用中转跨协议族：影子只承载测试协议所属连接，另一协议族由其连接的
	// account_endpoint_modes 承载。
	idCross := create(genericCreateBody(t, "shadow-cross", []string{"gpt-4o-mini"},
		[]string{"chat_completions", "messages"}, "chat_completions"))
	assertShadowState("通用中转创建（跨协议族）", idCross, "chat_completions", chatPair, chatPair)
	messagesConnectionID := env.queryCell(t, `SELECT id FROM account_connections
		WHERE account_id = ? AND connection_preset_code = 'generic_anthropic_v1'`, idCross)
	if got := accountConnectionStoredModes(t, env, messagesConnectionID); !slices.Equal(got, messagesFace) {
		t.Fatalf("messages 连接 mode = %v, want %v", got, messagesFace)
	}
}
