package circuitstore

import "testing"

// T285③ 扩展：API Key 池隔离白名单与 gateway accounts/dispatch/cmd 同源，
// xAI / Kimi 的池账户必须参与运行态指纹与失败隔离，白名单外厂商保持关闭。
func TestAPIKeyPoolIsolationWhitelist(t *testing.T) {
	codec := stubPoolCredentials{}
	pool := map[string]any{"keys": []any{"key-a", "key-b"}}
	for _, provider := range []string{"gpt", "xai", "deepseek", "glm", "gemini", "anthropic", "moonshot"} {
		if !apiKeyPoolIsolationEnabled(codec, provider, "", "", pool) {
			t.Fatalf("%s pool account should enable key isolation", provider)
		}
	}
	if apiKeyPoolIsolationEnabled(codec, "qwen", "", "", pool) {
		t.Fatal("provider outside the whitelist must not enable key isolation")
	}
	if apiKeyPoolIsolationEnabled(codec, "xai", "", "", map[string]any{"keys": []any{"only"}}) {
		t.Fatal("single-key account must not enable key isolation")
	}
}
