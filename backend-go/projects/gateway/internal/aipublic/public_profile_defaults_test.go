package aipublic

import (
	"net/http"
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// TestDefaultPublicConnectionsFollowsRequestedProfile 钉住 T254/T257 公开面
// 口径：公开推送必须显式提交 providerProtocolProfileId，缺省 connections 的
// preset 由该档案解析，而不是回落 vendor 首档。GLM coding 推送因此派生出
// coding 连接，不会出现「档案 coding、连接 general」的错配。
func TestDefaultPublicConnectionsFollowsRequestedProfile(t *testing.T) {
	defaults, ok := DefaultPublicConnections("glm", "profile_glm_coding_openai_v1", "https://open.bigmodel.cn/api/coding/paas/v4", "")
	if !ok {
		t.Fatal("GLM coding 档案应可派生公开连接")
	}
	if len(defaults.Connections) != 1 {
		t.Fatalf("连接数：%+v", defaults.Connections)
	}
	connection := defaults.Connections[0]
	if connection.ConnectionPresetCode != contracts.PresetGLMCodingOpenAIV1 {
		t.Fatalf("连接 preset 必须跟随提交档案：%+v", connection)
	}
	if connection.BaseURL != "https://open.bigmodel.cn/api/coding/paas/v4" {
		t.Fatalf("显式 baseUrl 必须保留：%+v", connection)
	}
	if defaults.HealthCheckConnectionPresetCode != contracts.PresetGLMCodingOpenAIV1 {
		t.Fatalf("健康检查连接 preset 必须跟随提交档案：%+v", defaults)
	}
	if defaults.HealthCheckEndpointMode != "chat_sse" {
		t.Fatalf("健康检查形态应流式优先：%+v", defaults)
	}

	general, ok := DefaultPublicConnections("glm", "profile_glm_general_openai_v1", "", "")
	if !ok || general.Connections[0].ConnectionPresetCode != contracts.PresetGLMGeneralOpenAIV1 {
		t.Fatalf("GLM general 档案应派生 general 连接：%+v", general)
	}
	if general.Connections[0].BaseURL != contracts.PresetDefaultBaseURL(contracts.PresetGLMGeneralOpenAIV1) {
		t.Fatalf("缺省 baseUrl 必须读 registry preset 默认：%+v", general.Connections[0])
	}

	if _, ok := DefaultPublicConnections("gpt", "profile_glm_coding_openai_v1", "", ""); ok {
		t.Fatal("跨 vendor 档案必须拒绝派生")
	}
	if _, ok := publicChatPresetForProfile("glm", "profile_unregistered_v1"); ok {
		t.Fatal("未登记档案必须拒绝")
	}
	// provider 列表的默认展示档案与 T257 新建默认对齐：GLM 取 coding，
	// 而不是字典序/行序更早的 general；没有 OpenAI 面的 vendor 回落首个允许的
	// chat preset（anthropic），gemini 仍优先 OpenAI 兼容 wire。
	if got := publicProfileIDForVendor("glm"); got != "profile_glm_coding_openai_v1" {
		t.Fatalf("公开面默认展示档案：%s", got)
	}
	if got := publicProfileIDForVendor("anthropic"); got != "profile_anthropic_anthropic_v1" {
		t.Fatalf("无 OpenAI 面 vendor 必须回落首个允许 preset：%s", got)
	}
	if got := publicProfileIDForVendor("gemini"); got != "profile_gemini_openai_chat_v1beta" {
		t.Fatalf("gemini 公开面必须取 OpenAI 兼容 wire：%s", got)
	}
}

// TestPublicAccountAddAcceptsVendorNonDefaultProfile 钉住公开建号面按账户真实
// 档案校验，而非 vendor 首档：GLM coding 推送（省略 connections）应落 coding
// 连接，后续 update 携带同一档案也应命中。
func TestPublicAccountAddAcceptsVendorNonDefaultProfile(t *testing.T) {
	env, token := w13g6Env(t)
	env.seedTargetUser("user_pubglm", "pubglm", "active")
	env.seedProvider("glm", true)

	body := `{"targetUsername":"pubglm","targetGroupName":"GLM 组","name":"GLM Coding 站点",
		"providerCode":"glm","providerProtocolProfileId":"profile_glm_coding_openai_v1",
		"type":"api_key","baseUrl":"https://open.bigmodel.cn/api/coding/paas/v4",
		"apiKey":"sk-glm-coding","supportedModels":["glm-4.6"]}`
	status, payload, _ := env.doAuth(http.MethodPost, "/__aipublic__/account/add", body, token)
	if status != http.StatusCreated {
		t.Fatalf("GLM coding 公开建号应成功：%d %v", status, payload)
	}
	data, _ := payload["data"].(map[string]any)
	account, _ := data["account"].(map[string]any)
	accountID, _ := account["id"].(string)
	if accountID == "" {
		t.Fatalf("建号响应缺少账户 id：%v", payload)
	}
	if account["providerProtocolProfileId"] != "profile_glm_coding_openai_v1" {
		t.Fatalf("列表摘要必须回显派生档案：%v", account)
	}

	var preset string
	if err := env.db.QueryRow(fixtureBind(`SELECT connection_preset_code FROM account_connections
		WHERE account_id = ? ORDER BY id ASC LIMIT 1`), accountID).Scan(&preset); err != nil {
		t.Fatalf("读取连接行失败：%v", err)
	}
	if preset != contracts.PresetGLMCodingOpenAIV1 {
		t.Fatalf("缺省 connections 必须按提交档案派生 coding preset：%s", preset)
	}

	status, payload, _ = env.doAuth(http.MethodPost, "/__aipublic__/account/update",
		`{"accountId":"`+accountID+`","targetUsername":"pubglm","providerProtocolProfileId":"profile_glm_coding_openai_v1","name":"GLM Coding 站点 2"}`, token)
	if status != http.StatusOK {
		t.Fatalf("同档案更新应成功：%d %v", status, payload)
	}
}

// TestPublicAccountAddRejectsConnectionProfileMismatch 钉住公开建号面的
// 「档案唯一入口」校验：显式 connections / 健康检查连接的 preset 必须等于
// 提交档案在 registry 的唯一 preset（与导入链同口径），不再静默按连接推导。
func TestPublicAccountAddRejectsConnectionProfileMismatch(t *testing.T) {
	env, token := w13g6Env(t)
	env.seedTargetUser("user_pubmix", "pubmix", "active")
	env.seedProvider("glm", true)

	mismatch := `{"targetUsername":"pubmix","targetGroupName":"GLM 组","name":"档案错配",
		"providerCode":"glm","providerProtocolProfileId":"profile_glm_general_openai_v1",
		"type":"api_key","baseUrl":"https://open.bigmodel.cn/api/paas/v4",
		"apiKey":"sk-glm-mix","supportedModels":["glm-4.6"],
		"connections":[{"connectionPresetCode":"glm_coding_openai_v1","baseUrl":"https://open.bigmodel.cn/api/coding/paas/v4","endpointModes":["chat_json","chat_sse"],"enabled":true}]}`
	status, payload, _ := env.doAuth(http.MethodPost, "/__aipublic__/account/add", mismatch, token)
	if status != http.StatusBadRequest {
		t.Fatalf("连接 preset 与档案不一致必须 400：%d %v", status, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "connections[0].connectionPresetCode=glm_coding_openai_v1") ||
		!strings.Contains(message, "不一致") {
		t.Fatalf("错误必须点名错配连接：%v", payload)
	}

	healthMismatch := `{"targetUsername":"pubmix","targetGroupName":"GLM 组","name":"健康错配",
		"providerCode":"glm","providerProtocolProfileId":"profile_glm_general_openai_v1",
		"type":"api_key","baseUrl":"https://open.bigmodel.cn/api/paas/v4",
		"apiKey":"sk-glm-mix","supportedModels":["glm-4.6"],
		"connections":[{"connectionPresetCode":"glm_general_openai_v1","baseUrl":"https://open.bigmodel.cn/api/paas/v4","endpointModes":["chat_json","chat_sse"],"enabled":true}],
		"healthCheckConnectionPresetCode":"glm_coding_openai_v1","healthCheckEndpointMode":"chat_json"}`
	status, payload, _ = env.doAuth(http.MethodPost, "/__aipublic__/account/add", healthMismatch, token)
	if status != http.StatusBadRequest {
		t.Fatalf("健康检查 preset 与档案不一致必须 400：%d %v", status, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "healthCheckConnectionPresetCode=glm_coding_openai_v1") {
		t.Fatalf("错误必须点名健康检查错配：%v", payload)
	}
}
