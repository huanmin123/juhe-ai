package main

// w1: chain_driver.go 的纯函数与投影直测。2026-11-07 桥退役批删除了原
// chain_bridge_response 桥纯函数（chainBridgePreviousResponseIDOf /
// bridgeChatUpstreamInvalidJSONErrorBody）用例；Code Assist 解包面由
// chain_bridge_response_native_codeassist_test.go 覆盖。

import (
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

func TestW1ChainStripGatewayVersionPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/v1/chat/completions", "/chat/completions"},
		{"/v1beta/models", "/models"},
		{"/v1", "/"},
		{"/v1beta", "/"},
		{"/other", "/other"},
	}
	for _, testCase := range cases {
		if got := chainStripGatewayVersionPrefix(testCase.in); got != testCase.want {
			t.Fatalf("strip(%q) = %q，want %q", testCase.in, got, testCase.want)
		}
	}
}

func TestW1NormalizeCodexResponsesInputItems(t *testing.T) {
	items := []any{
		map[string]any{"role": "system", "content": "指令"},
		map[string]any{"role": "user", "content": "问题"},
		"非对象元素",
	}
	out := normalizeCodexResponsesInputItems(items)
	if len(out) != 3 {
		t.Fatalf("items = %d", len(out))
	}
	first, ok := out[0].(map[string]any)
	if !ok || first["role"] != "developer" || first["content"] != "指令" {
		t.Fatalf("system 转换 = %#v", out[0])
	}
	second := out[1].(map[string]any)
	if second["role"] != "user" {
		t.Fatalf("user 保留 = %#v", second)
	}
	if out[2] != "非对象元素" {
		t.Fatalf("非对象保留 = %#v", out[2])
	}
}

func TestW1ClientErrorProtocol(t *testing.T) {
	// 未识别请求回落 openai。
	if got := clientErrorProtocol(gatewaypreauth.NewGatewayRequest(httptest.NewRequest("POST", "/v1/chat/completions", nil))); got != gatewaypreauth.GatewayErrorProtocolOpenAI {
		t.Fatalf("openai 协议 = %q", got)
	}
}
