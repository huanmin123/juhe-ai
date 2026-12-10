package acceptance

// 账户/组会话亲和集成验收共享助手（原账户内 API Key 会话亲和验收文件随
// 多 key 机制退役删除后，被账户/组亲和用例复用的 helper 收敛到本文件）：
// 全链路夹具 + mock 上游，以 fixture Key ID 的协议命中序列为命中 oracle。
// 会话身份走显式 codex 画像兼容入口（x-juhe-client-profile: codex）+
// 官方 session-id Header，在 /v1/responses 路径下经 CodexSessionHeaderResolver
// 生成 conversationKey → 会话亲和键。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// responsesSessionBody 构造 /v1/responses 非流式请求体。
func responsesSessionBody(prompt string) string {
	return fmt.Sprintf(`{"model":%q,"input":%q,"stream":false}`, acceptanceModel, prompt)
}

// chatSessionAsCodex 以显式 codex 画像 + session-id Header 调 /v1/responses。
func (f *fullchainFixture) chatSessionAsCodex(t *testing.T, apiKey, sessionID, body string) fullchainChatResponse {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, f.gw.baseURL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build responses request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("x-juhe-client-profile", "codex")
	request.Header.Set("session-id", sessionID)
	return f.doRawT(t, request)
}

// requireAffinityResponseOK 断言协议成功（2xx 且包含 mock 协议成功内容）。
func requireAffinityResponseOK(t *testing.T, phase string, response fullchainChatResponse) {
	t.Helper()
	if response.Status != http.StatusOK {
		t.Fatalf("%s status=%d body=%s", phase, response.Status, response.Body)
	}
	if !strings.Contains(response.Body, "MOCK-OK reply") {
		t.Fatalf("%s 缺少协议成功内容: %s", phase, response.Body)
	}
}
