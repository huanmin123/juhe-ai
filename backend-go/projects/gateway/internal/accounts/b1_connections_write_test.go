package accounts

// B1 断点批（供应商与上游协议面重构设计 §2.1/§8）行为级测试，按「账户唯一
// 形态」契约（OAuth 退场与协议单选改造）重写：
//   - providerCode + capabilityDomain + protocolFamily + 单连接 baseUrl +
//     API Key 的创建全流程落库（account_connections / account_endpoint_modes
//     / account_entry_mappings / health 三字段事务闭环，端点形态由 preset
//     自动派生）；
//   - 已退役入参（type / connections / healthCheckConnectionPresetCode /
//     healthCheckEndpointMode）严格拒绝；检查模型缺省派生；
//   - 协议族/base URL 违规（registry 组合、URL 契约）400；
//   - validator 表驱动（§2.1 base_url 规则全集）；
//   - 克隆复制源连接事实（id 重新生成、health 三字段指向新连接行、源检查
//     模型名字回填）；
//   - 导入侧健康检查模型必填与多连接拒绝。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// b1CreatePayload 构造 gpt chat 账户的创建载荷（openai 协议族 + 单连接
// baseUrl；端点形态/健康检查形态由服务端派生）。
func b1CreatePayload(name string) string {
	return `{"providerCode":"gpt","name":"` + name +
		`","capabilityDomain":"chat","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",` +
		`"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}],"status":"active",` +
		`"modelMappings":[{"sourceModel":"client-model","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"chat_completions","enabled":true}]}`
}

// b1CloneAccountPayload 构造克隆创建载荷：协议族/baseUrl 缺省时由创建链继承
// 源账户连接事实；supportedModels 按 v27 契约用 {model, matchMode} 对象数组。
func b1CloneAccountPayload(t *testing.T, name, domain, sourceID string, supportedModels []string, credentials map[string]any) string {
	t.Helper()
	body := map[string]any{
		"providerCode":     "gpt",
		"name":             name,
		"capabilityDomain": domain,
		"credentials":      credentials,
		"supportedModels":  testSupportModelObjects(supportedModels...),
		"status":           "active",
		"cloneSourceId":    sourceID,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// b1GPTChatModes 是 gpt/openai 档默认协议（Chat Completions，2026-12-01 协议单选：
// 未提交 protocolFace 时取 preset 首个声明协议）的能力集，连接面按此派生落库。
var b1GPTChatModes = []string{"chat_json", "chat_sse"}

// TestB1CreateWritesConnectionRows 是 #B1 完成判定用例（唯一形态重写）：
// 携 protocolFamily/baseUrl 的创建全流程 2xx，四张关系表行完整且相互解析
// （连接行 → 派生 mode 行 → 映射 target_connection_id →
// health_check_connection_id），健康检查形态按域默认（chat_sse）落值。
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

	// endpoint mode 行：chat 域按所选协议（缺省 Chat Completions）能力集自动派生。
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ?`, connectionID); got != len(b1GPTChatModes) {
		t.Fatalf("endpoint mode 行数：%d", got)
	}
	for _, mode := range b1GPTChatModes {
		if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ? AND endpoint_mode = ?`, connectionID, mode); got != 1 {
			t.Fatalf("endpoint mode %q 应落库", mode)
		}
	}

	// 入口映射：target_connection_id 解析到本事务写入的连接行（#B1 断点修复）。
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ? AND target_connection_id = ?
		AND source_model = 'client-model' AND source_endpoint_family = 'chat_completions'
		AND target_endpoint_family = 'chat_completions' AND enabled = 1`, id, connectionID); got != 1 {
		t.Fatalf("入口映射未解析到新连接行：%d", got)
	}

	// health-check 三字段事务闭环：preset/mode 派生（chat 域默认 chat_sse），
	// 检查模型走支持项引用（v27：health_check_supported_model_id）。
	var healthConnection, healthMode, healthModel string
	if err := env.db.QueryRow(`SELECT accounts.health_check_connection_id, accounts.health_check_endpoint_mode, check_model.upstream_model
		FROM accounts LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, id).Scan(&healthConnection, &healthMode, &healthModel); err != nil {
		t.Fatal(err)
	}
	if healthConnection != connectionID || healthMode != "chat_sse" || healthModel != "gpt-4o-mini" {
		t.Fatalf("health 三字段不完整：%q %q %q", healthConnection, healthMode, healthModel)
	}
}

// TestB1CreateRejectsRetiredInputsAndDerivesHealthModel：已退役入参（type /
// connections / healthCheckConnectionPresetCode / healthCheckEndpointMode）
// 在 strict createBody 被显式拒绝；healthCheckModel 未提交按 exact 集合派生。
func TestB1CreateRejectsRetiredInputsAndDerivesHealthModel(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	base := `"providerCode":"gpt","name":"NAME","capabilityDomain":"chat","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",` +
		`"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active"`
	cases := []struct {
		name  string
		extra string
	}{
		{"type", `,"type":"api_key"`},
		{"connections", `,"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1","endpointModes":["chat_json"],"enabled":true}]`},
		{"healthCheckConnectionPresetCode", `,"healthCheckConnectionPresetCode":"gpt_openai_v1"`},
		{"healthCheckEndpointMode", `,"healthCheckEndpointMode":"chat_json"`},
	}
	for _, testCase := range cases {
		body := "{" + strings.Replace(base, "NAME", "b1-retired-"+testCase.name, 1) + testCase.extra + "}"
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", body)
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "账户参数无效") {
			t.Fatalf("%s：%d %v（want 400 账户参数无效）", testCase.name, code, payload)
		}
	}

	// v27 检查模型派生（自定义模型与模型映射设计 §5.4）：healthCheckModel
	// 未提交不再是 400，在最终 exact 支持项中派生首个并落支持项引用。
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", `{"providerCode":"gpt","name":"b1-derive-check-model",
		"capabilityDomain":"chat","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",
		"credentials":{"api_key":"sk-b1-derive-secret-123456","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}],"status":"active"}`)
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

// TestB1ResolveCreateHealthCheckTrioDerivation 覆盖三件套派生纯函数：preset/
// mode 由唯一连接与能力域派生（五域声明面退役后直接落域默认），检查模型
// 显式优先、空串按支持项派生；preset 缺失/无可检查形态/无 exact 锚点显式
// 报错。
func TestB1ResolveCreateHealthCheckTrioDerivation(t *testing.T) {
	videoConnection := resolvedConnection{
		preset:  "gpt_openai_v1",
		modes:   []string{"video_create", "video_get"},
		enabled: true,
	}
	support := []accountscore.SupportedModelInput{{Model: "m-default", MatchMode: "exact"}}

	preset, mode, model, err := resolveCreateHealthCheckTrio("gpt", "video", videoConnection, "", support, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "video_create" || model != "m-default" {
		t.Fatalf("缺失三件套应按连接与域默认派生：%q %q %q", preset, mode, model)
	}

	explicitModel := "explicit-model"
	preset, mode, model, err = resolveCreateHealthCheckTrio("gpt", "video", videoConnection, "", support, &explicitModel, "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "video_create" || model != explicitModel {
		t.Fatalf("显式检查模型应优先：%q %q %q", preset, mode, model)
	}

	blank := "  "
	preset, mode, model, err = resolveCreateHealthCheckTrio("gpt", "video", videoConnection, "", support, &blank, "")
	if err != nil {
		t.Fatal(err)
	}
	if preset != "gpt_openai_v1" || mode != "video_create" || model != "m-default" {
		t.Fatalf("空串检查模型应按支持项派生：%q %q %q", preset, mode, model)
	}

	// chat 域：首选 chat_sse 不在允许集时回落到连通性规格形态。
	chatConnection := resolvedConnection{preset: "gpt_openai_v1", modes: []string{"chat_json"}, enabled: true}
	_, mode, _, err = resolveCreateHealthCheckTrio("gpt", "chat", chatConnection, "", support, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if mode != "chat_json" {
		t.Fatalf("chat 域首选缺席应回落允许集形态：%q", mode)
	}

	// 源检查模型名字回填（克隆链）。
	_, _, model, err = resolveCreateHealthCheckTrio("gpt", "chat", chatConnection, "", support, nil, "source-model")
	if err != nil {
		t.Fatal(err)
	}
	if model != "source-model" {
		t.Fatalf("克隆源检查模型名字应回填：%q", model)
	}

	// 连接缺失（preset 空）。
	if _, _, _, err = resolveCreateHealthCheckTrio("gpt", "chat", resolvedConnection{}, "", support, nil, ""); err == nil ||
		!strings.Contains(err.Error(), "账户连接缺失") {
		t.Fatalf("preset 缺失应显式拒绝：%v", err)
	}

	// 无 exact 锚点。
	prefixOnly := []accountscore.SupportedModelInput{{Model: "gpt-*", MatchMode: "prefix"}}
	if _, _, _, err = resolveCreateHealthCheckTrio("gpt", "chat", chatConnection, "", prefixOnly, nil, ""); err == nil ||
		!strings.Contains(err.Error(), "检查模型锚点") {
		t.Fatalf("无 exact 锚点应显式拒绝：%v", err)
	}
}

// TestB1CreateRejectsInvalidProtocolInput：协议族与 base URL 违规各 400。
func TestB1CreateRejectsInvalidProtocolInput(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	base := `"providerCode":"gpt","name":"NAME","capabilityDomain":"chat",` +
		`"credentials":{"api_key":"sk-b1-secret-1234567890","base_url":"https://api.openai.com/v1"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"status":"active"`
	cases := []struct {
		name    string
		extra   string
		message string
	}{
		{"未注册协议族", `,"protocolFamily":"messages","baseUrl":"https://api.openai.com/v1"`, "协议无效：messages"},
		{"chat 域不接受 media 协议族", `,"protocolFamily":"media","baseUrl":"https://api.openai.com/v1"`, "协议无效：media"},
		{"operation 路径 base URL", `,"protocolFamily":"openai","baseUrl":"https://api.openai.com/v1/chat/completions"`, "invalid_connection_base_url"},
	}
	for _, testCase := range cases {
		body := "{" + strings.Replace(base, "NAME", "b1-bad-"+testCase.name, 1) + testCase.extra + "}"
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", body)
		if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), testCase.message) {
			t.Fatalf("%s：%d %v（want 400 %s）", testCase.name, code, payload, testCase.message)
		}
	}

	// 矩阵拒绝的供应商×域组合：anthropic 无 video 连接组合，组合门在派生阶段
	// 直接以「协议无效」拒绝（旧 CapabilityDomainUnsupportedError 臂已不可达）。
	env.seedVendor(t, "anthropic")
	anchBody := `{"providerCode":"anthropic","name":"b1-anthropic-video","capabilityDomain":"video","protocolFamily":"anthropic",
		"credentials":{"api_key":"sk-b1-anthropic-secret","base_url":"https://api.anthropic.com/v1"},
		"supportedModels":[{"model":"claude-sonnet-5","matchMode":"exact"}],"status":"active"}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", anchBody)
	if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "协议无效：anthropic") {
		t.Fatalf("矩阵外域应拒绝：%d %v", code, payload)
	}

	// 健康检查 preset 由唯一连接派生，无「指向未提交连接」路径；直接仓储
	// 入口同样拒绝非法协议族（绕过 HTTP 层词表）。
	_, err := env.store.Create(context.Background(), CreateInput{
		ProviderCode:        "gpt",
		Name:                "b1-store-bad-family",
		ProtocolFamily:      "messages",
		BaseURL:             "https://api.openai.com/v1",
		Credentials:         Credentials{"api_key": "sk-b1-secret-1234567890", "base_url": "https://api.openai.com/v1"},
		SupportedModelItems: testExactSupportItems("gpt-4o-mini"),
		Status:              CreationStatus{Status: "active", SkipInitialHealthCheck: true, Schedulable: true},
	}, AccessScope{ViewerID: adminID, IsAdmin: true})
	if err == nil || !strings.Contains(err.Error(), "协议无效") {
		t.Fatalf("仓储入口非法协议族应拒绝：%v", err)
	}
}

// TestB1ValidateConnectionBaseURLTable 是 §2.1 + R8 base_url validator 的
// 表驱动用例（合法 http/https + 版本根/服务前缀、非法 scheme/userinfo/query/
// fragment/dot segment/坏 percent/编码斜杠/operation 后缀命中）。
func TestB1ValidateConnectionBaseURLTable(t *testing.T) {
	// gpt_openai_v1：openai operation template 全集（R2 去版本前缀）。
	templates, ok := connectionURLContract("gpt", "gpt_openai_v1", "chat")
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
	geminiTemplates, ok := connectionURLContract("gemini", "gemini_native_v1beta", "chat")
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
	// 2026-12-06 用户裁决废除 R6 origin 特例：qwen 模板统一去服务根前缀，
	// base_url 收敛版本根语义——对话/向量档 compatible-mode 版本根放行，
	// 重排/视频/音频档 api/v1 版本根放行；origin 裸根（空路径）随空路径
	// 放行规则仍可通过；模板操作路径及其按段前缀（/compatible-mode/v1/chat、
	// /compatible-mode/v1/chat/completions）仍拒绝。
	qwenTemplates, ok := connectionURLContract("qwen", "qwen_dashscope", "chat")
	if !ok {
		t.Fatal("qwen registry URL 契约缺失")
	}
	if err := validateConnectionBaseURL(qwenTemplates, "https://dashscope.aliyuncs.com/compatible-mode/v1"); err != nil {
		t.Fatalf("qwen compatible-mode 版本根应放行：%v", err)
	}
	if err := validateConnectionBaseURL(qwenTemplates, "https://dashscope.aliyuncs.com"); err != nil {
		t.Fatalf("qwen origin 裸根（空路径）应放行：%v", err)
	}
	for _, raw := range []string{
		"https://dashscope.aliyuncs.com/compatible-mode/v1/chat",
		"https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
	} {
		if err := validateConnectionBaseURL(qwenTemplates, raw); err == nil {
			t.Fatalf("qwen 操作路径 %q 应拒绝", raw)
		}
	}
	if err := validateConnectionBaseURL(qwenTemplates, "https://dashscope.aliyuncs.com/api/v1"); err != nil {
		t.Fatalf("qwen api/v1 服务根版本根应放行：%v", err)
	}
	// R8/R9 回归钉点：registry 默认 base_url（版本根）必须能过连接域校验。
	defaults := []struct {
		driver, preset, domain, raw string
	}{
		{"glm", "glm_general_openai_v1", "chat", "https://open.bigmodel.cn/api/paas/v4"},
		{"deepseek", "deepseek_anthropic_v1", "chat", "https://api.deepseek.com/anthropic/v1"},
		{"glm", "glm_coding_anthropic_v1", "chat", "https://open.bigmodel.cn/api/anthropic/v1"},
		{"volcengine", "volcengine_ark", "chat", "https://ark.cn-beijing.volces.com/api/v3"},
		{"minimax", "minimax_media", "audio", "https://api.minimax.chat/v1"},
		{"gemini", "gemini_native_v1beta", "chat", "https://generativelanguage.googleapis.com/v1beta"},
		{"deepseek", "deepseek_openai_v1", "chat", "https://api.deepseek.com/v1"},
	}
	for _, tc := range defaults {
		presetTemplates, ok := connectionURLContract(tc.driver, tc.preset, tc.domain)
		if !ok {
			t.Fatalf("%s registry URL 契约缺失", tc.preset)
		}
		if err := validateConnectionBaseURL(presetTemplates, tc.raw); err != nil {
			t.Fatalf("%s 默认 base_url %s 应过连接域校验：%v", tc.preset, tc.raw, err)
		}
	}
}

// TestB1CloneCopiesConnectionRows：克隆复制源账户连接事实（preset/base_url/
// 派生 modes/enabled 保留、id 重新生成），health 三字段指向新账户自己的
// 连接行。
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

	cloneBody := b1CloneAccountPayload(t, "b1-clone-copy", "chat", sourceID, []string{"gpt-4o-mini"},
		map[string]any{"api_key": "sk-b1-clone-secret-123456", "base_url": "https://api.openai.com/v1"})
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
	if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes WHERE connection_id = ?`, cloneConnectionID); got != len(b1GPTChatModes) {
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
	if healthConnection != cloneConnectionID || healthMode != "chat_sse" || healthModel != "gpt-4o-mini" {
		t.Fatalf("克隆 health 三字段未指向新连接行：%q %q %q", healthConnection, healthMode, healthModel)
	}
}

// TestB1CloneBackfillsSourceHealthModel：克隆载荷未提交 healthCheckModel 时
// 按源账户检查模型名字回填，而不是重新按 registry 默认/首个 exact 派生。
func TestB1CloneBackfillsSourceHealthModel(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	sourceBody := `{"providerCode":"gpt","name":"b1-clone-model-source","capabilityDomain":"chat",
		"protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",
		"credentials":{"api_key":"sk-b1-clone-model-src","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"}],
		"status":"active","healthCheckModel":"gpt-4.1"}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", sourceBody)
	if code != http.StatusCreated {
		t.Fatalf("source create: %d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)

	// 克隆体支持集合同时包含两个 exact 项：源回填（gpt-4.1）与首个 exact
	// （gpt-4o-mini）可区分。
	cloneBody := b1CloneAccountPayload(t, "b1-clone-model-dst", "chat", sourceID,
		[]string{"gpt-4o-mini", "gpt-4.1"},
		map[string]any{"api_key": "sk-b1-clone-model-dst", "base_url": "https://api.openai.com/v1"})
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts", cloneBody)
	if code != http.StatusCreated {
		t.Fatalf("clone create: %d %v", code, payload)
	}
	cloneID := dataMap(t, payload)["id"].(string)
	if got := env.queryCell(t, `SELECT check_model.upstream_model FROM accounts
		LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = ?`, cloneID); got != "gpt-4.1" {
		t.Fatalf("克隆检查模型应回填源账户名字：%q", got)
	}
}

// TestB1CloneConnectionTestDerivesHealthTrioWithoutSourcePreset：视频/音频/
// 图像连接测试源账户的健康检查连接与形态缺失（NULL connection_id + 空串
// mode；v27 守卫触发器下检查模型引用必须保留）时，克隆不带三件套仍可成功，
// 三字段按克隆体自己的最终连接与域默认派生。
func TestB1CloneConnectionTestDerivesHealthTrioWithoutSourcePreset(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	cases := []struct {
		domain   string
		wantMode string
	}{
		{"video", "video_create"},
		{"audio", "audio_speech"},
		{"image", "images_json"},
	}
	for _, testCase := range cases {
		t.Run(testCase.domain, func(t *testing.T) {
			sourceCredentials := map[string]any{
				"api_key":  "sk-b1-clone-ct-src-" + testCase.domain,
				"base_url": "https://api.openai.com/v1",
			}
			code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				m2CreateBody("b1-clone-ct-src-"+testCase.domain, "gpt", "prof-gpt", "api_key",
					testCase.domain, sourceCredentials, nil))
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
				"api_key":  "sk-b1-clone-ct-dst-" + testCase.domain,
				"base_url": "https://api.openai.com/v1",
			}
			code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
				b1CloneAccountPayload(t, "b1-clone-ct-dst-"+testCase.domain, testCase.domain,
					sourceID, []string{"m-default"}, cloneCredentials))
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
			// account_endpoint_modes，三件套按域默认检查形态派生。
			if got := env.count(t, `SELECT COUNT(*) FROM account_endpoint_modes
				WHERE connection_id = ?`, cloneConnectionID); got != 0 {
				t.Fatalf("五域克隆体连接行不应写 modes：%d", got)
			}
		})
	}
}

// TestB1ImportRequiresHealthCheckModel：旧格式导入包（v1：无 healthCheckModel）
// 自 2026-12-01 协议单选批起在根校验整体拒绝（读取侧只接受 v4，不造兼容层），
// 不落任何账户行。
func TestB1ImportRequiresHealthCheckModel(t *testing.T) {
	env := newTestEnv(t)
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
		t.Fatalf("v1 导入包应不可导入：%v", plan["summary"])
	}
	if items, ok := plan["accounts"].([]any); ok && len(items) != 0 {
		t.Fatalf("v1 导入包应在根校验整体拒绝，不产生逐条结果：%v", items)
	}
	messages := ""
	if raw, ok := plan["messages"].([]any); ok {
		for _, message := range raw {
			messages += message.(string) + "|"
		}
	}
	if !strings.Contains(messages, "version 必须是 4") {
		t.Fatalf("根校验报错应指明只接受 v4：%s", messages)
	}
	// 显式失败：不落任何账户行。
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = '旧格式账户'`); got != 0 {
		t.Fatalf("v1 导入不应落库：%d", got)
	}
}

// TestB1ImportMultipleConnectionsFailsExplicitly：产品契约（2026-11-07 用户
// 裁决）下一个账户只支持一条连接；导入包提交多条 connections 时在预览计划
// 层显式失败，不进入执行链，也不落任何账户行。
func TestB1ImportMultipleConnectionsFailsExplicitly(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")

	// 导入协议 v4（协议单选）：条目必须声明唯一 protocolFace；v3 及更早整包在
	// 根校验拒绝、不产生逐条结果，故多连接的逐条失败只能在 v4 包上验证。
	multi := `{"data":{"type":"juhe-ai-account-import","version":4,"proxies":[],
		"accounts":[{"name":"多连接账户","providerCode":"gpt","protocolFace":"chat_completions",
		"type":"api_key","status":"active",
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
	if !strings.Contains(messages, "connections 必须恰好一条") {
		t.Fatalf("多连接报错清单不完整：%s", messages)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = '多连接账户'`); got != 0 {
		t.Fatalf("多连接导入不应落库：%d", got)
	}
}
