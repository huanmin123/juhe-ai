// w14e_public_add_face_only_test.go：公开新建只提交 protocolFace（2026-12-01 协议
// 单选）时按协议反推协议族，与创建载荷同口径——非默认族的协议（DeepSeek 的
// Messages）不再被 vendor 默认族拦成 400「协议无效」。
package aipublic

import (
	"net/http"
	"testing"
)

func TestW14eAccountAddFaceOnlyDerivesFamily(t *testing.T) {
	env := newAIPublicEnv(t)
	env.seedProvider("deepseek", true)
	scopes := []string{"juhe_ai_public:account_add:write"}
	token := env.seedSource("w14e_ext", "w14e_tok", "juis_token_face0nly000000", "active", "active", scopes, "[]", "", "")

	status, payload, _ := env.doAuth(http.MethodPost, "/__aipublic__/account/add",
		`{"targetUsername":"w14e_faceonly","targetGroupName":"面选组","name":"DeepSeek Messages","providerCode":"deepseek",
		"protocolFace":"messages","baseUrl":"https://api.deepseek.com/anthropic/v1","apiKey":"sk-f",
		"supportedModels":["deepseek-chat"]}`, token)
	if status != http.StatusCreated {
		t.Fatalf("account add face-only: %d %v", status, payload)
	}
	accountID := payload["data"].(map[string]any)["account"].(map[string]any)["id"].(string)
	var face, preset string
	if err := env.db.QueryRow(
		`SELECT a.protocol_face, ac.connection_preset_code
		 FROM juhe_business.accounts a
		 JOIN juhe_business.account_connections ac ON ac.account_id = a.id
		 WHERE a.id = $1`, accountID).Scan(&face, &preset); err != nil {
		t.Fatalf("read account protocol: %v", err)
	}
	if face != "messages" || preset != "deepseek_anthropic_v1" {
		t.Fatalf("face-only add landed face=%q preset=%q, want messages / deepseek_anthropic_v1", face, preset)
	}

	// 显式 protocolFamily 仍是主选择器：与协议映射不一致按「协议无效」拒绝。
	status, payload, _ = env.doAuth(http.MethodPost, "/__aipublic__/account/add",
		`{"targetUsername":"w14e_faceonly","targetGroupName":"面选组","name":"DeepSeek 冲突","providerCode":"deepseek",
		"protocolFamily":"openai","protocolFace":"messages","baseUrl":"https://api.deepseek.com/v1","apiKey":"sk-f",
		"supportedModels":["deepseek-chat"]}`, token)
	if status != http.StatusBadRequest {
		t.Fatalf("family/face conflict should 400: %d %v", status, payload)
	}
}
