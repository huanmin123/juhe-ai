package accounts

// B1 断点批（供应商与上游协议面重构设计 §2.1/§8）行为级测试：
//   - 携 connections + entryMappings + 健康检查三件套的创建全流程落库
//     （#B1 完成判定用例：account_connections / account_endpoint_modes /
//     account_entry_mappings / health 三字段事务闭环）；
//   - 不带 connections / 三件套的创建载荷显式 400；
//   - 连接行违规（registry 组合、重复 preset、mode 词表、base URL validator）400；
//   - validator 表驱动（§2.1 base_url 规则全集）；
//   - 克隆复制源连接行（id 重新生成、health 三字段指向新连接行）；
//   - 导入旧格式（无 connections）报错清单显式失败。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// b1CreatePayload 构造携连接集合 + 入口映射 + 健康检查三件套的 gpt 创建载荷。
func b1CreatePayload(name string) string {
	return `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"` + name +
		`","type":"api_key","credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}],"status":"active",` +
		`"connections":[{"connectionPresetCode":"gpt_openai_v1","protocolSurfaceCode":"openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_sse"],"enabled":true}],` +
		`"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini",` +
		`"modelMappings":[{"sourceModel":"client-model","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"chat_completions","enabled":true}]}`
}

// b1CloneAccountPayload 构造克隆创建载荷：默认不携带健康检查三件套；
// connections 为 nil 时不携带连接集合（走源连接回落臂）。
func b1CloneAccountPayload(t *testing.T, name, domain, sourceID string, supportedModels []string, credentials map[string]any, connections []any) string {
	t.Helper()
	body := map[string]any{
		"providerCode":              "gpt",
		"providerProtocolProfileId": "prof-gpt",
		"name":                      name,
		"type":                      "api_key",
		"capabilityDomain":          domain,
		"credentials":               credentials,
		"supportedModels":           supportedModels,
		"status":                    "active",
		"cloneSourceId":             sourceID,
	}
	if connections != nil {
		body["connections"] = connections
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestB1CreateWritesConnectionRows 是 #B1 完成判定用例：携 connections +
// mappings + healthCheck 三件套的创建全流程 2xx，四张关系表行完整且相互解析
// （连接行 → mode 行 → 映射 target_connection_id → health_check_connection_id）。
func TestB1CreateWritesConnectionRows(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", b1CreatePayload("b1-full"))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	// 连接行：确定性 ID、preset 自然键、registry surface、base_url、enabled。
	connectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, id)
	if !strings.HasPrefix(connectionID, "conn-") {
		t.Fatalf("connection id 前缀：%q", connectionID)
	}
	if got := env.queryCell(t, `SELECT connection_preset_code FROM account_connections WHERE id = ?`, connectionID); got != "gpt_openai_v1" {
		t.Fatalf("connection preset：%q", got)
	}
	if got := env.queryCell(t, `SELECT protocol_surface_code FROM account_connections WHERE id = ?`, connectionID); got != "openai_v1" {
		t.Fatalf("connection surface：%q", got)
	}
	if got := env.queryCell(t, `SELECT base_url FROM account_connections WHERE id = ?`, connectionID); got != "https://api.openai.com/v1" {
		t.Fatalf("connection base_url：%q", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_connections WHERE account_id = ? AND enabled = 1`, id); got != 1 {
		t.Fatalf("enabled 连接行数：%d", got)
	}

	// endpoint mode 行：请求声明集原样落库。
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ?`, connectionID); got != 2 {
		t.Fatalf("endpoint mode 行数：%d", got)
	}

	// 入口映射：target_connection_id 解析到本事务写入的连接行（#B1 断点修复）。
	// 协议面用 7 pair 矩阵内的 chat 同族改名（responses→chat_completions 已退役）。
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ? AND target_connection_id = ?
		AND source_model = 'client-model' AND source_endpoint_family = 'chat_completions'
		AND target_endpoint_family = 'chat_completions' AND enabled = 1`, id, connectionID); got != 1 {
		t.Fatalf("入口映射未解析到新连接行：%d", got)
	}

	// health-check 三字段事务闭环：全部非 NULL 且指向 enabled 连接行；检查模型
	// 走支持项引用（v27：health_check_supported_model_id → account_supported_models）。
	var healthConnection, healthMode, healthModel string
	if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
		FROM accounts LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, id).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
		t.Fatal(err)
	}
	if healthConnection != connectionID || healthMode != "chat_json" || healthModel != "gpt-4o-mini" {
		t.Fatalf("health 三字段不完整：%q %q %q", healthConnection, healthMode, healthModel)
	}
}

// TestB1CreateRequiresConnectionsAndHealthTrio：不带 connections / 三件套的
// 创建载荷显式 400，错误文案列明缺失字段（设计 §8）。
func TestB1CreateRequiresConnectionsAndHealthTrio(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	cases := []struct {
		name    string
		body    string
		message string
	}{
		{"缺 connections", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-missing-conn","type":"api_key",
			"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},
			"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active",
			"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini"}`,
			"创建载荷缺少 connections"},
		{"缺 healthCheckConnectionPresetCode", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-missing-preset","type":"api_key",
			"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},
			"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active",
			"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_sse"],"enabled":true}],
			"healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini"}`,
			"创建载荷缺少 healthCheckConnectionPresetCode"},
		{"缺 healthCheckEndpointMode", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-missing-mode","type":"api_key",
			"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},
			"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active",
			"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_sse"],"enabled":true}],
			"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckModel":"gpt-4o-mini"}`,
			"创建载荷缺少 healthCheckEndpointMode"},
	}
	for _, testCase := range cases {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", testCase.body)
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), testCase.message) {
			t.Fatalf("%s：%d %v（want 400 %s）", testCase.name, code, payload, testCase.message)
		}
	}

	// v27 检查模型派生（自定义模型与模型映射设计 §5.4）：healthCheckModel
	// 未提交不再是 400，在最终 exact 支持项中派生首个并落支持项引用。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-derive-check-model","type":"api_key",
		"credentials":{"api_key":"sk-b1-derive-secret-123456","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}],"status":"active",
		"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_sse"],"enabled":true}],
		"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json"}`)
	if code != http.StatusCreated {
		t.Fatalf("缺省检查模型应按 exact 集合派生并 201：%d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT check_model.upstream_model FROM accounts
		LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = ?`, id); got != "gpt-4o-mini" {
		t.Fatalf("检查模型应派生为首个 exact 支持项：%q", got)
	}
}

// TestB1ResolveCreateHealthCheckTrioConnectionTest 覆盖连接测试账户三件套
// 收敛：显式非空字段优先，缺失/空串按最终目标连接派生（克隆源无三件套的
// 核心路径；纯函数断言不依赖外部 PG）。
func TestB1ResolveCreateHealthCheckTrioConnectionTest(t *testing.T) {
	connections := []resolvedConnection{{
		preset:  "gpt_openai_v1",
		modes:   []string{"video_create", "video_get"},
		enabled: true,
	}}
	preset, mode, model, err := resolveCreateHealthCheckTrio(true, "", "video", connections,
		[]accountscore.SupportedModelInput{{Model: "m-default", MatchMode: "exact"}}, nil, nil, nil, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "video_create" || model != "m-default" {
		t.Fatalf("缺失三件套应按最终连接派生：%q %q %q", preset, mode, model)
	}

	explicitPreset, explicitMode, explicitModel := "explicit_preset", "video_get", "explicit-model"
	preset, mode, model, err = resolveCreateHealthCheckTrio(true, "", "video", connections,
		[]accountscore.SupportedModelInput{{Model: "m-default", MatchMode: "exact"}}, &explicitPreset, &explicitMode, &explicitModel, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != explicitPreset || mode != explicitMode || model != explicitModel {
		t.Fatalf("显式非空三件套应优先：%q %q %q", preset, mode, model)
	}

	blank := "  "
	preset, mode, model, err = resolveCreateHealthCheckTrio(true, "", "image",
		[]resolvedConnection{{preset: "volcengine_ark", modes: []string{"images_json"}, enabled: true}},
		[]accountscore.SupportedModelInput{{Model: "m-default", MatchMode: "exact"}}, &blank, &blank, &blank, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "volcengine_ark" || mode != "images_json" || model != "m-default" {
		t.Fatalf("空串三件套应按最终连接派生：%q %q %q", preset, mode, model)
	}
}

// TestB1ResolveCreateHealthCheckTrioModelTest 覆盖模型测试账户三件套收敛：
// 克隆源 preset 为空且请求未提交时显式拒绝；源非空时回填；空串同视为缺失。
func TestB1ResolveCreateHealthCheckTrioModelTest(t *testing.T) {
	_, _, _, err := resolveCreateHealthCheckTrio(false, "", "chat", nil,
		[]accountscore.SupportedModelInput{{Model: "gpt-4o-mini", MatchMode: "exact"}}, nil, nil, nil, "acc-source", "", "", "")
	if err == nil || !strings.Contains(err.Error(), "克隆源账户健康检查连接缺失，无法克隆：acc-source") {
		t.Fatalf("模型测试克隆源三件套缺失应明确拒绝：%v", err)
	}

	preset, mode, model, err := resolveCreateHealthCheckTrio(false, "", "chat", nil,
		[]accountscore.SupportedModelInput{{Model: "gpt-4o-mini", MatchMode: "exact"}}, nil, nil, nil, "acc-source", "gpt_openai_v1", "chat_json", "gpt-4o-mini")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "chat_json" || model != "gpt-4o-mini" {
		t.Fatalf("克隆载荷缺省应回填源三件套：%q %q %q", preset, mode, model)
	}

	blank := ""
	preset, mode, model, err = resolveCreateHealthCheckTrio(false, "", "chat", nil,
		[]accountscore.SupportedModelInput{{Model: "gpt-4o-mini", MatchMode: "exact"}}, &blank, &blank, &blank, "acc-source", "gpt_openai_v1", "chat_json", "gpt-4o-mini")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "chat_json" || model != "gpt-4o-mini" {
		t.Fatalf("显式空串应回填源三件套：%q %q %q", preset, mode, model)
	}

	_, _, _, err = resolveCreateHealthCheckTrio(false, "", "chat", nil,
		[]accountscore.SupportedModelInput{{Model: "gpt-4o-mini", MatchMode: "exact"}}, &blank, &blank, &blank, "", "", "", "")
	// v27 检查模型派生：空串检查模型不再报缺失，由 exact 集合派生；三件套
	// 完整性错误先落在 preset/mode 维度（mode 校验先于 preset）。
	if err == nil || !strings.Contains(err.Error(), "创建载荷缺少 healthCheckEndpointMode") {
		t.Fatalf("非克隆模型测试账户空串三件套应报 mode 缺失：%v", err)
	}
}

// TestB1CreateRejectsInvalidConnections：连接行违规各 400。
func TestB1CreateRejectsInvalidConnections(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	base := `"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"NAME","type":"api_key",
		"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active",
		"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini"`
	cases := []struct {
		name        string
		connections string
		message     string
	}{
		{"registry 组合外 preset", `"connections":[{"connectionPresetCode":"anthropic_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true}]`,
			"connection_capability_unsupported"},
		{"同 preset 重复行（多连接）", `"connections":[
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true},
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v2","endpointModes":["chat_sse"],"enabled":true}]`,
			"只支持一个上游连接"},
		{"mode 越域", `"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["messages_json"],"enabled":true}]`,
			"connection_capability_unsupported"},
		{"mode 重复", `"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_json"],"enabled":true}]`,
			"connection_capability_unsupported"},
		{"operation 路径 base URL", `"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1/chat/completions","endpointModes":["chat_json"],"enabled":true}]`,
			"invalid_connection_base_url"},
		{"surface 回显不一致", `"connections":[{"connectionPresetCode":"gpt_openai_v1","protocolSurfaceCode":"anthropic_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true}]`,
			"connection_capability_unsupported"},
	}
	for _, testCase := range cases {
		body := "{" + strings.Replace(base, "NAME", testCase.name, 1) + "," + testCase.connections + "}"
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", body)
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), testCase.message) {
			t.Fatalf("%s：%d %v（want 400 %s）", testCase.name, code, payload, testCase.message)
		}
	}

	// 健康检查 preset 必须解析到最终连接集合（§8）：指向未提交的 xai preset
	// → health_check_connection_conflict（写链层断言；HTTP 面纯 ASCII 错误码
	// 会被 kernel 本地化为 400 默认文案，故此处直连 Store.Create）。
	preset := "xai_openai_v1"
	healthModel := "gpt-4o-mini"
	healthMode := "chat_json"
	_, err := env.store.Create(context.Background(), CreateInput{
		ProviderCode: "gpt", ProviderProtocolProfileID: "prof-gpt", Name: "b1-health-preset-out",
		AccountType:     "api_key",
		Credentials:     Credentials{"api_key": "sk-b1-secret-1234567890", "base_url": "https://api.openai.com/v1"},
		SupportedModelItems: testExactSupportItems("gpt-4o-mini"),
		Status:          CreationStatus{Status: "active", SkipInitialHealthCheck: true, Schedulable: true},
		Connections: []ConnectionInput{{
			ConnectionPresetCode: "gpt_openai_v1",
			BaseURL:              "https://api.openai.com/v1",
			EndpointModes:        []string{"chat_json", "chat_sse"},
			Enabled:              true,
		}},
		HealthCheckConnectionPresetCode: &preset,
		HealthCheckEndpointMode:         &healthMode,
		HealthCheckModel:                &healthModel,
	}, AccessScope{ViewerID: adminID, IsAdmin: true})
	if err == nil || !strings.Contains(err.Error(), "health_check_connection_conflict") {
		t.Fatalf("健康检查 preset 不在连接集合应拒绝：%v", err)
	}
}

// TestB1ValidateConnectionBaseURLTable 是 §2.1 + R8 base_url validator 的
// 表驱动用例（合法 http/https + 版本根/服务前缀、非法 scheme/userinfo/query/
// fragment/dot segment/坏 percent/编码斜杠/operation 后缀命中）。
func TestB1ValidateConnectionBaseURLTable(t *testing.T) {
	// gpt_openai_v1：openai operation template 全集（R2 去版本前缀）。
	templates, ok := connectionURLContract("gpt", "api_key", "", "gpt_openai_v1", "chat")
	if !ok {
		t.Fatal("registry URL 契约缺失")
	}
	valid := []string{
		"https://api.openai.com",
		"https://api.openai.com/",
		"https://api.openai.com/v1",
		"https://api.openai.com/v1/",
		"http://api.openai.com/v1",
		"https://proxy.example.com:8443/custom-prefix/v1",
		// R8 放行集合：版本根与云厂商服务前缀（版本根语义 R3）。
		"https://ark.cn-beijing.volces.com/api/v3",
		"https://open.bigmodel.cn/api/paas/v4",
		"https://open.bigmodel.cn/api/plan/v3",
		// R8 取消 allowed_base_path_suffixes 白名单后，尾部多余段不再因
		// 「suffix 未命中」被拒——拒绝只由操作模板后缀命中触发；`/v1/chat/comp`
		// 的尾部段 comp 与模板段 completions 不构成按段前缀（段对齐），放行。
		"https://api.openai.com/v1/chat/completions/extra",
		"https://api.openai.com/v1/chat/comp",
	}
	for _, raw := range valid {
		if err := validateConnectionBaseURL(templates, raw); err != nil {
			t.Fatalf("合法 base URL 被拒绝 %q：%v", raw, err)
		}
	}
	invalid := []string{
		"",                                           // 空
		"ftp://api.openai.com/v1",                    // 非 http/https
		"https://user:pass@api.openai.com/v1",        // userinfo
		"https://api.openai.com/v1?x=1",              // query
		"https://api.openai.com/v1#frag",             // fragment
		"https://api.openai.com/../v1",               // dot segment
		"https://api.openai.com/%zz/v1",              // 坏 percent escape
		"https://api.openai.com/%2F/v1",              // percent-decoded slash
		"https://api.openai.com/%5C/v1",              // percent-decoded backslash
		"https://api.openai.com/v1/chat/completions", // operation 完整路径（R8 后缀命中）
		"https://api.openai.com/v1/chat",             // operation 按段前缀（后缀 /chat）
		"https://api.openai.com/responses",           // operation 完整路径（R2 去前缀模板）
		"https://api.openai.com/audio",               // /audio/speech 等模板的按段前缀
	}
	for _, raw := range invalid {
		if err := validateConnectionBaseURL(templates, raw); err == nil {
			t.Fatalf("非法 base URL 被放行 %q", raw)
		} else if !strings.Contains(err.Error(), "invalid_connection_base_url") {
			t.Fatalf("错误码不符合 §8 %q：%v", raw, err)
		}
	}
	// R8 拒绝集合固定钉点：/chat/completions、/v1/chat、/responses。
	for _, raw := range []string{
		"https://api.openai.com/chat/completions",
		"https://api.openai.com/v1/chat",
		"https://api.openai.com/responses",
	} {
		err := validateConnectionBaseURL(templates, raw)
		if err == nil || !strings.Contains(err.Error(), "不能填写具体接口路径") {
			t.Fatalf("R8 拒绝集合 %q 应返回统一文案：%v", raw, err)
		}
	}
	// gemini native 模板的嵌入式占位符（{model}:generateContent）：R8 段对齐
	// 后缀命中——/models 是模板按段前缀应拒绝；完整 generateContent 操作路径
	// 应拒绝；/v1beta/models/foo 的尾段不构成占位符段前缀，随 R8 取消 suffix
	// 白名单后放行（旧行为靠 suffix 白名单拒绝）。
	geminiTemplates, ok := connectionURLContract("gemini", "api_key", "", "gemini_native_v1beta", "chat")
	if !ok {
		t.Fatal("gemini registry URL 契约缺失")
	}
	if err := validateConnectionBaseURL(geminiTemplates, "https://generativelanguage.googleapis.com/v1beta/models"); err == nil {
		t.Fatal("模板按段前缀 /v1beta/models 应拒绝")
	}
	if err := validateConnectionBaseURL(geminiTemplates, "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5:generateContent"); err == nil {
		t.Fatal("完整 generateContent 操作路径应拒绝")
	}
	if err := validateConnectionBaseURL(geminiTemplates, "https://generativelanguage.googleapis.com/v1beta/models/foo"); err != nil {
		t.Fatalf("R8 段对齐语义下 /v1beta/models/foo 应放行：%v", err)
	}
	if err := validateConnectionBaseURL(geminiTemplates, "https://generativelanguage.googleapis.com/v1beta"); err != nil {
		t.Fatalf("gemini 版本根 /v1beta 应放行：%v", err)
	}
	// R6：qwen preset 模板保持全路径（/compatible-mode/v1/chat/completions），
	// base 填 /compatible-mode/v1 因是其按段前缀被拒——qwen base_url 语义是
	// origin，应回填 origin。
	qwenTemplates, ok := connectionURLContract("qwen", "api_key", "", "qwen_dashscope", "chat")
	if !ok {
		t.Fatal("qwen registry URL 契约缺失")
	}
	if err := validateConnectionBaseURL(qwenTemplates, "https://dashscope.aliyuncs.com/compatible-mode/v1"); err == nil {
		t.Fatal("qwen /compatible-mode/v1 是全路径模板的按段前缀，应拒绝")
	}
	if err := validateConnectionBaseURL(qwenTemplates, "https://dashscope.aliyuncs.com"); err != nil {
		t.Fatalf("qwen origin 应放行：%v", err)
	}
	// R8/R9 回归钉点：registry 默认 base_url（版本根）必须能过连接域校验
	// （修复前 glm/deepseek_anthropic/glm_coding_anthropic 等默认值会被
	// suffix 白名单或旧模板前缀误拒）。
	defaults := []struct {
		driver, accountType, oauthType, preset, domain, raw string
	}{
		{"glm", "api_key", "", "glm_general_openai_v1", "chat", "https://open.bigmodel.cn/api/paas/v4"},
		{"deepseek", "api_key", "", "deepseek_anthropic_v1", "chat", "https://api.deepseek.com/anthropic/v1"},
		{"glm", "api_key", "", "glm_coding_anthropic_v1", "chat", "https://open.bigmodel.cn/api/anthropic/v1"},
		{"volcengine", "api_key", "", "volcengine_ark", "chat", "https://ark.cn-beijing.volces.com/api/v3"},
		{"minimax", "api_key", "", "minimax_media", "audio", "https://api.minimax.chat/v1"},
		{"gemini", "api_key", "", "gemini_native_v1beta", "chat", "https://generativelanguage.googleapis.com/v1beta"},
		{"deepseek", "api_key", "", "deepseek_openai_v1", "chat", "https://api.deepseek.com/v1"},
	}
	for _, tc := range defaults {
		presetTemplates, ok := connectionURLContract(tc.driver, tc.accountType, tc.oauthType, tc.preset, tc.domain)
		if !ok {
			t.Fatalf("%s registry URL 契约缺失", tc.preset)
		}
		if err := validateConnectionBaseURL(presetTemplates, tc.raw); err != nil {
			t.Fatalf("%s 默认 base_url %s 应过连接域校验：%v", tc.preset, tc.raw, err)
		}
	}
}

// TestB1CloneCopiesConnectionRows：克隆复制源账户连接行（preset/base_url/
// modes/enabled 保留、id 重新生成），health 三字段指向新账户自己的连接行。
func TestB1CloneCopiesConnectionRows(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", b1CreatePayload("b1-clone-source"))
	if code != http.StatusCreated {
		t.Fatalf("source create: %d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)
	sourceConnectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, sourceID)

	cloneBody := `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-clone-copy","type":"api_key",
		"capabilityDomain":"chat","credentials":{"api_key":"sk-b1-clone-secret-123456","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active","cloneSourceId":"` + sourceID + `"}`
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", cloneBody)
	if code != http.StatusCreated {
		t.Fatalf("clone create: %d %v", code, payload)
	}
	cloneID := dataMap(t, payload)["id"].(string)

	// 连接行按 preset 原样重建，行 ID 重新生成且与源不同。
	cloneConnectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, cloneID)
	if cloneConnectionID == "" || cloneConnectionID == sourceConnectionID {
		t.Fatalf("克隆连接行 ID 未重新生成：%q vs %q", cloneConnectionID, sourceConnectionID)
	}
	if got := env.queryCell(t, `SELECT connection_preset_code || '|' || base_url || '|' || enabled FROM account_connections WHERE id = ?`, cloneConnectionID); got != "gpt_openai_v1|https://api.openai.com/v1|1" {
		t.Fatalf("克隆连接行事实不一致：%q", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ?`, cloneConnectionID); got != 2 {
		t.Fatalf("克隆 endpoint mode 行数：%d", got)
	}

	// health 三字段指向克隆体自己的连接行（检查模型名经支持项引用解析）。
	var healthConnection, healthMode, healthModel string
	if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
		FROM accounts LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, cloneID).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
		t.Fatal(err)
	}
	if healthConnection != cloneConnectionID || healthMode != "chat_json" || healthModel != "gpt-4o-mini" {
		t.Fatalf("克隆 health 三字段未指向新连接行：%q %q %q", healthConnection, healthMode, healthModel)
	}
}

// TestB1CloneAdoptsExplicitConnections：T99（2026-11-02 用户裁决 B 案）克隆连
// 接语义——表单显式提交非空 connections 时按表单整集合重建（既有 resolve-
// ConnectionSet preset 唯一性等校验照走；凭据域 base_url 由前端同一表单字段
// 同源构造，随之同步）；未提交/空数组回落源账户连接原样重建（原克隆综合行
// 为）；显式非法连接 400 且不产生克隆体；generic_http 来源 CloneContext 无连
// 接 preset 字段（T102 遗留②）前端构造不出连接载荷，回落臂不回归。
func TestB1CloneAdoptsExplicitConnections(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", b1CreatePayload("b1-t99-clone-source"))
	if code != http.StatusCreated {
		t.Fatalf("source create: %d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)

	// 臂 1：显式 connections 改 baseUrl → 克隆连接域 = 表单值，凭据域同步。
	editBaseURL := "https://clone-edit.example.com/v1"
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-t99-adopt","type":"api_key",
		"capabilityDomain":"chat","credentials":{"api_key":"sk-t99-adopt-secret-123456","base_url":"`+editBaseURL+`"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active","cloneSourceId":"`+sourceID+`",
		"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"`+editBaseURL+`","endpointModes":["chat_json","chat_sse"],"enabled":true}]}`)
	if code != http.StatusCreated {
		t.Fatalf("显式连接克隆应 201：%d %v", code, payload)
	}
	adoptID := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT base_url FROM account_connections WHERE account_id = ?`, adoptID); got != editBaseURL {
		t.Fatalf("克隆连接域应采纳表单 baseUrl：%q", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes em INNER JOIN account_connections c ON c.id = em.connection_id
		WHERE c.account_id = ?`, adoptID); got != 2 {
		t.Fatalf("显式克隆 endpoint mode 行数：%d", got)
	}
	var sealed string
	if err := env.db.QueryRow(`SELECT credentials_encrypted FROM accounts WHERE id = $1`, adoptID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	var credentials map[string]any
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	if credentials["base_url"] != editBaseURL {
		t.Fatalf("克隆凭据域 base_url 应与表单同值：%v", credentials["base_url"])
	}
	// health 三字段未提交 → 回落源账户 health preset（preset 在显式集合内），
	// 解析到克隆体自己的连接行。
	var healthConnection, healthMode, healthModel string
	if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
		FROM accounts LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, adoptID).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
		t.Fatal(err)
	}
	adoptConnectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, adoptID)
	if healthConnection == "" || healthConnection != adoptConnectionID || healthMode != "chat_json" || healthModel != "gpt-4o-mini" {
		t.Fatalf("显式克隆 health 三字段异常：%q %q %q", healthConnection, healthMode, healthModel)
	}

	// 臂 2：空数组 connections → 回落源连接原样重建（与未提交同一路径；
	// 未提交臂由 TestB1CloneCopiesConnectionRows 覆盖）。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-t99-fallback","type":"api_key",
		"capabilityDomain":"chat","credentials":{"api_key":"sk-t99-fallback-secret-123","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active","cloneSourceId":"`+sourceID+`","connections":[]}`)
	if code != http.StatusCreated {
		t.Fatalf("空数组回落克隆应 201：%d %v", code, payload)
	}
	fallbackID := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT connection_preset_code || '|' || base_url || '|' || enabled FROM account_connections WHERE account_id = ?`, fallbackID); got != "gpt_openai_v1|https://api.openai.com/v1|1" {
		t.Fatalf("回落克隆连接行应原样重建源连接：%q", got)
	}

	// 臂 3：显式多连接（重复 preset）→ 400 且不产生克隆体；单账户单连接
	// 契约先于 preset 唯一性生效。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","providerProtocolProfileId":"prof-gpt","name":"b1-t99-invalid","type":"api_key",
		"capabilityDomain":"chat","credentials":{"api_key":"sk-t99-invalid-secret-12","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active","cloneSourceId":"`+sourceID+`",
		"connections":[
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json","chat_sse"],"enabled":true},
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true}]}`)
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "只支持一个上游连接") {
		t.Fatalf("多连接显式克隆应 400：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = ?`, "b1-t99-invalid"); got != 0 {
		t.Fatalf("非法克隆不应产生克隆体：%d", got)
	}

	// 臂 4：generic_http 来源（T102 遗留②）未提交 connections → 回落臂不回归。
	// 源连接用自定义 baseUrl（区别于 preset 缺省），断言克隆忠实重建源值。
	genericBaseURL := "https://compat-t99.example.com/v1"
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		`{"providerCode":"gpt","name":"b1-t99-generic-source","type":"api_key","credentials":{"api_key":"sk-t99-generic-secret-123","base_url":"`+genericBaseURL+`"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active",
		"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"`+genericBaseURL+`","endpointModes":["chat_json","chat_sse"],"enabled":true}],
		"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini"}`)
	if code != http.StatusCreated {
		t.Fatalf("generic 源创建应 201：%d %v", code, payload)
	}
	genericSourceID := dataMap(t, payload)["id"].(string)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","name":"b1-t99-generic-clone","type":"api_key",
		"credentials":{"api_key":"sk-t99-genericclone-secret","base_url":"`+genericBaseURL+`"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active","cloneSourceId":"`+genericSourceID+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("generic 回落克隆应 201：%d %v", code, payload)
	}
	genericCloneID := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT connection_preset_code || '|' || base_url || '|' || enabled FROM account_connections WHERE account_id = ?`, genericCloneID); got != "gpt_openai_v1|"+genericBaseURL+"|1" {
		t.Fatalf("generic 回落克隆连接行应原样重建源连接：%q", got)
	}
}

// TestB1CloneConnectionTestDerivesHealthTrioWithoutSourcePreset：视频/音频/
// 图像连接测试源账户的健康检查连接与形态缺失（NULL connection_id + 空串
// mode；v27 守卫触发器下检查模型引用必须保留）时，克隆不带三件套仍可成功，
// 三字段按克隆体自己的最终连接派生。
func TestB1CloneConnectionTestDerivesHealthTrioWithoutSourcePreset(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	cases := []struct {
		domain   string
		modes    []string
		wantMode string
	}{
		{"video", []string{"video_create", "video_get", "video_content", "video_cancel"}, "video_create"},
		{"audio", []string{"audio_speech"}, "audio_speech"},
		{"image", []string{"images_json"}, "images_json"},
	}
	for _, testCase := range cases {
		t.Run(testCase.domain, func(t *testing.T) {
			sourceCredentials := map[string]any{
				"api_key":  "sk-b1-clone-ct-src-" + testCase.domain,
				"base_url": "https://api.openai.com/v1",
			}
			code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				m2CreateBody("b1-clone-ct-src-"+testCase.domain, "gpt", "prof-gpt", "api_key",
					testCase.domain, sourceCredentials, testCase.modes))
			if code != http.StatusCreated {
				t.Fatalf("源账户创建：%d %v", code, payload)
			}
			sourceID := dataMap(t, payload)["id"].(string)
			// v27 守卫触发器要求资源账户检查模型引用非 NULL，源账户只清
			// preset 连接引用与检查形态（检查模型 ID 保留）。
			env.exec(t, `UPDATE accounts SET health_check_connection_id = NULL,
				health_check_endpoint_mode = '' WHERE id = ?`, sourceID)
			if got := env.queryCell(t, `SELECT health_check_endpoint_mode || '|' ||
				COALESCE(health_check_connection_id, '') FROM accounts WHERE id = ?`, sourceID); got != "|" {
				t.Fatalf("源账户三件套应已清空：%q", got)
			}

			cloneCredentials := map[string]any{
				"api_key":                  "sk-b1-clone-ct-dst-" + testCase.domain,
				"base_url":                 "https://api.openai.com/v1",
				"supported_endpoint_modes": anyStrings(testCase.modes),
			}
			code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				b1CloneAccountPayload(t, "b1-clone-ct-dst-"+testCase.domain, testCase.domain,
					sourceID, []string{"m-default"}, cloneCredentials, nil))
			if code != http.StatusCreated {
				t.Fatalf("克隆创建：%d %v", code, payload)
			}
			cloneID := dataMap(t, payload)["id"].(string)
			cloneConnectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, cloneID)
			if cloneConnectionID == "" {
				t.Fatal("克隆体缺少连接行")
			}
			var healthConnection, healthMode, healthModel string
			if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
				FROM accounts LEFT JOIN account_supported_models check_model
					ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
				WHERE accounts.id = $1`, cloneID).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
				t.Fatal(err)
			}
			if healthConnection != cloneConnectionID || healthMode != testCase.wantMode || healthModel != "m-default" {
				t.Fatalf("克隆体三件套未按最终连接派生：%q %q %q（连接 %q）",
					healthConnection, healthMode, healthModel, cloneConnectionID)
			}
			// 五域声明面退役（AI账户上游接口能力设计 §3）：克隆体连接行不写
			// account_endpoint_modes，三件套按域默认检查形态派生（成员校验
			// 随声明面一并退役）。
			if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes
				WHERE connection_id = ?`, cloneConnectionID); got != 0 {
				t.Fatalf("五域克隆体连接行不应写 modes：%d", got)
			}
		})
	}
}

// TestB1CloneConnectionIgnoresExplicitModesForRetiredDomains：五域声明面退役
// （AI账户上游接口能力设计 §3）后，克隆显式提交的 endpointModes 一律忽略
// （凭据剥键、连接行不写 modes），三件套按域默认检查形态派生而非沿用源
// 三件套（源 mode video_create 的成员语义随声明面退役）。
func TestB1CloneConnectionIgnoresExplicitModesForRetiredDomains(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	allModes := []string{"video_create", "video_get", "video_content", "video_cancel"}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("b1-clone-explicit-src", "gpt", "prof-gpt", "api_key", "video",
			map[string]any{"api_key": "sk-b1-clone-explicit-src", "base_url": "https://api.openai.com/v1"}, allModes))
	if code != http.StatusCreated {
		t.Fatalf("源账户创建：%d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)

	explicitBaseURL := "https://b1-clone-final.example.com/v1"
	explicitModes := []string{"video_get"}
	cloneCredentials := map[string]any{
		"api_key":                  "sk-b1-clone-explicit-dst",
		"base_url":                 explicitBaseURL,
		"supported_endpoint_modes": anyStrings(explicitModes),
	}
	connections := []any{map[string]any{
		"connectionPresetCode": "gpt_openai_v1",
		"baseUrl":              explicitBaseURL,
		"endpointModes":        anyStrings(explicitModes),
		"enabled":              true,
	}}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		b1CloneAccountPayload(t, "b1-clone-explicit-dst", "video", sourceID,
			[]string{"m-default"}, cloneCredentials, connections))
	if code != http.StatusCreated {
		t.Fatalf("显式连接克隆：%d %v", code, payload)
	}
	cloneID := dataMap(t, payload)["id"].(string)
	cloneConnectionID := env.queryCell(t, `SELECT id FROM account_connections WHERE account_id = ?`, cloneID)
	if cloneConnectionID == "" {
		t.Fatal("克隆体缺少连接行")
	}
	if got := env.queryCell(t, `SELECT base_url FROM account_connections WHERE id = ?`, cloneConnectionID); got != explicitBaseURL {
		t.Fatalf("克隆连接应采纳显式 baseUrl：%q", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ?`, cloneConnectionID); got != 0 {
		t.Fatalf("五域克隆显式 endpointModes 应被忽略（连接行不写 modes）：%d", got)
	}
	var healthConnection, healthMode, healthModel string
	if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
		FROM accounts LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, cloneID).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
		t.Fatal(err)
	}
	// 三件套按域默认检查形态派生：显式 video_get 被忽略后回落 video_create。
	if healthConnection != cloneConnectionID || healthMode != "video_create" || healthModel != "m-default" {
		t.Fatalf("克隆三件套未按域默认检查形态派生：%q %q %q", healthConnection, healthMode, healthModel)
	}
}

// TestB1CloneModelTestRequiresSourceHealthTrio：模型测试账户源三件套为空时
// 克隆不带三件套必须 400，且不产生克隆体（不允许静默降级为连接测试派生）；
// 源三件套完整但显式连接 modes 不含源检查形态时同样 400，不静默沿用源 preset。
func TestB1CloneModelTestRequiresSourceHealthTrio(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", b1CreatePayload("b1-clone-model-src"))
	if code != http.StatusCreated {
		t.Fatalf("源账户创建：%d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)
	env.exec(t, `UPDATE accounts SET health_check_connection_id = NULL,
		health_check_endpoint_mode = '' WHERE id = ?`, sourceID)

	missingName := "b1-clone-model-missing"
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		b1CloneAccountPayload(t, missingName, "chat", sourceID, []string{"gpt-4o-mini"},
			map[string]any{"api_key": "sk-b1-clone-model-missing", "base_url": "https://api.openai.com/v1"}, nil))
	if code != http.StatusBadRequest || !strings.Contains(m2Message(payload), "克隆源账户健康检查连接缺失") {
		t.Fatalf("模型测试源三件套缺失应 400：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = ?`, missingName); got != 0 {
		t.Fatalf("失败克隆不应产生克隆体：%d", got)
	}

	// 源三件套完整、显式 connections 只保留 chat_sse（源检查形态 chat_json 不在
	// 最终连接 modes 内）：回填源三件套后由 finalize 以
	// health_check_connection_conflict 拒绝，不允许静默成功。
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", b1CreatePayload("b1-clone-model-conflict-src"))
	if code != http.StatusCreated {
		t.Fatalf("冲突臂源账户创建：%d %v", code, payload)
	}
	conflictSourceID := dataMap(t, payload)["id"].(string)
	conflictName := "b1-clone-model-conflict-dst"
	conflictCredentials := map[string]any{
		"api_key":                  "sk-b1-clone-model-conflict",
		"base_url":                 "https://api.openai.com/v1",
		"supported_endpoint_modes": anyStrings([]string{"chat_sse"}),
	}
	conflictConnections := []any{map[string]any{
		"connectionPresetCode": "gpt_openai_v1",
		"baseUrl":              "https://api.openai.com/v1",
		"endpointModes":        anyStrings([]string{"chat_sse"}),
		"enabled":              true,
	}}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		b1CloneAccountPayload(t, conflictName, "chat", conflictSourceID, []string{"gpt-4o-mini"},
			conflictCredentials, conflictConnections))
	if code != http.StatusBadRequest {
		t.Fatalf("模型测试显式连接与源检查形态冲突应 400：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = ?`, conflictName); got != 0 {
		t.Fatalf("冲突克隆不应产生克隆体：%d", got)
	}
}

// TestB1ImportLegacyFormatFailsExplicitly：旧格式导入包（无 connections）在
// 计划层按 per-account message 显式失败（CanImport=false），不造兼容层。
func TestB1ImportLegacyFormatFailsExplicitly(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	env.login(t, "root", "root-pass", "super_admin")

	legacy := `{"data":{"type":"juhe-ai-account-import","version":1,"proxies":[],
		"accounts":[{"ref":"legacy-1","name":"旧格式账户","providerCode":"gpt",
		"providerProtocolProfileId":"` + openAICompatibleProfileID + `","type":"api_key","status":"active",
		"groupName":"旧格式分组","supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],
		"credentials":{"api_key":"sk-legacy-1234567890","base_url":"https://api.openai.com/v1"}}]}}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/import/preview", legacy)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, payload)
	}
	plan := dataMap(t, payload)
	if plan["canImport"] != false {
		t.Fatalf("旧格式导入应不可导入：%v", plan["summary"])
	}
	item := plan["accounts"].([]any)[0].(map[string]any)
	if item["action"] != "failed" {
		t.Fatalf("旧格式条目应 failed：%v", item)
	}
	messages := ""
	for _, message := range item["messages"].([]any) {
		messages += message.(string) + "|"
	}
	if !strings.Contains(messages, "connections 不能为空") || !strings.Contains(messages, "healthCheckConnectionPresetCode 不能为空") {
		t.Fatalf("旧格式报错清单不完整：%s", messages)
	}
	// 显式失败：不落任何账户行。
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = '旧格式账户'`); got != 0 {
		t.Fatalf("旧格式导入不应落库：%d", got)
	}
}

// TestB1ImportMultipleConnectionsFailsExplicitly：产品契约（2026-11-07 用户
// 裁决）下一个账户只支持一条连接；导入包提交多条 connections 时在预览计划
// 层显式失败，不进入执行链，也不落任何账户行。
func TestB1ImportMultipleConnectionsFailsExplicitly(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	env.login(t, "root", "root-pass", "super_admin")

	multi := `{"data":{"type":"juhe-ai-account-import","version":1,"proxies":[],
		"accounts":[{"name":"多连接账户","providerCode":"gpt",
		"providerProtocolProfileId":"` + openAICompatibleProfileID + `","type":"api_key","status":"active",
		"groupName":"多连接分组","supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],
		"credentials":{"api_key":"sk-multi-connection-123","base_url":"https://api.openai.com/v1"},
		"connections":[
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true},
			{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v2","endpointModes":["chat_sse"],"enabled":true}],
		"healthCheckConnectionPresetCode":"gpt_openai_v1","healthCheckEndpointMode":"chat_json","healthCheckModel":"gpt-4o-mini"}]}}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/import/preview", multi)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, payload)
	}
	plan := dataMap(t, payload)
	if plan["canImport"] != false {
		t.Fatalf("多连接导入应不可导入：%v", plan["summary"])
	}
	item := plan["accounts"].([]any)[0].(map[string]any)
	if item["action"] != "failed" {
		t.Fatalf("多连接条目应 failed：%v", item)
	}
	messages := ""
	for _, message := range item["messages"].([]any) {
		messages += message.(string) + "|"
	}
	if !strings.Contains(messages, "connections 必须恰好一条") || !strings.Contains(messages, "多个 API Key") {
		t.Fatalf("多连接报错清单不完整：%s", messages)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = '多连接账户'`); got != 0 {
		t.Fatalf("多连接导入不应落库：%d", got)
	}
}
