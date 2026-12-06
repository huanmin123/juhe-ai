package main

// 向量协议补齐批（《对外协议面对齐 new-api 设计》§4.5）：链级路径判定、
// base_url 版本根 + 规范小写 /embeddings 直拼与请求报文透传的钉值测试。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

func newEmbeddingsTestRequest(t *testing.T, path, body string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req := gatewaypreauth.NewGatewayRequest(request)
	if body != "" {
		req.Body = &gatewaybody.Request{RawBody: []byte(body), Body: mustJSONMap(t, body)}
	}
	return req
}

func TestChainIsEmbeddingsRequestPath(t *testing.T) {
	cases := []struct {
		pathAndQuery string
		want         bool
	}{
		{"/v1/embeddings", true},
		{"/embeddings", true},
		{"/v1/embeddings?foo=bar", true},
		{"/V1/Embeddings", true},
		{"/v1/embeddings/multimodal", false},
		{"/v1/rerank", false},
		{"/v1/chat/completions", false},
	}
	for _, tc := range cases {
		if got := chainIsEmbeddingsRequestPath(tc.pathAndQuery); got != tc.want {
			t.Fatalf("embeddings path %q = %v, want %v", tc.pathAndQuery, got, tc.want)
		}
	}
}

func TestChainQwenEmbeddingsUpstreamURL(t *testing.T) {
	// 动机（qwen 服务根反转）：qwen 向量与其他厂商同走向量分支——对话/向量
	// 服务根 /compatible-mode/v1 由账户 base_url 版本根承载，driver 只补规范
	// 小写 /embeddings（原 origin 恒拼 + 存量剥根钉值随特判退役）。
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{
		ID:              "acc_qwen_embeddings",
		VendorCode:      "qwen",
		ProtocolCode:    "openai",
		ProtocolVersion: "v1",
		BaseURL:         "https://dashscope.aliyuncs.com/compatible-mode/v1",
		APIKey:          "qk-1",
	}
	req := newEmbeddingsTestRequest(t, "/v1/embeddings?foo=bar", `{"model":"text-embedding-v3","input":"hi"}`)
	urls, err := driver.BuildGatewayUpstreamURLsForAccount(context.Background(), account, req)
	if err != nil {
		t.Fatalf("qwen embeddings build urls: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings?foo=bar" {
		t.Fatalf("urls = %#v", urls)
	}
}

func TestChainEmbeddingsUpstreamURLGeneric(t *testing.T) {
	// 动机（qwen 服务根反转）：向量面走 driver 向量分支（base 版本根 + 规范
	// 小写 /embeddings），无厂商特判；原 chainEmbeddingsUpstreamURL 入口随
	// qwen 剥根特判退役，分支逻辑内联进 chain_driver。
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{
		ID:              "acc_emb_generic",
		VendorCode:      "volcengine",
		ProtocolCode:    "openai",
		ProtocolVersion: "v1",
		BaseURL:         "https://ark.cn-beijing.volces.com/api/v3",
		APIKey:          "vk",
	}
	req := newEmbeddingsTestRequest(t, "/v1/embeddings", `{"model":"doubao-embedding","input":"hi"}`)
	urls, err := driver.BuildGatewayUpstreamURLsForAccount(context.Background(), account, req)
	if err != nil {
		t.Fatalf("embeddings build urls: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://ark.cn-beijing.volces.com/api/v3/embeddings" {
		t.Fatalf("urls = %#v", urls)
	}
}

func TestChainEmbeddingsUpstreamURLCanonicalizesPathCase(t *testing.T) {
	// 动机（§4.5 规范路径）：协议门对路径大小写不敏感，上游路径可能大小写
	// 敏感——向量分支把 /V1/Embeddings 归一为小写 /embeddings（与 rerank
	// 对称），query 透传、可选 /v1 前缀剥离。
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{
		ID:              "acc_emb_case",
		VendorCode:      "openai",
		ProtocolCode:    "openai",
		ProtocolVersion: "v1",
		BaseURL:         "https://api.openai.com/v1",
		APIKey:          "sk-test",
	}
	req := newEmbeddingsTestRequest(t, "/V1/Embeddings?trace=1", `{"model":"text-embedding-3-small","input":"hi"}`)
	urls, err := driver.BuildGatewayUpstreamURLsForAccount(context.Background(), account, req)
	if err != nil {
		t.Fatalf("embeddings build urls: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://api.openai.com/v1/embeddings?trace=1" {
		t.Fatalf("urls = %#v", urls)
	}
}

func TestChainEmbeddingsRequestPartsPassThrough(t *testing.T) {
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{
		VendorCode:   "openai",
		ProtocolCode: "openai",
		BaseURL:      "https://api.openai.com/v1",
		APIKey:       "sk-test",
	}
	body := `{"model":"text-embedding-3-small","input":["a","b"],"encoding_format":"float"}`
	req := newEmbeddingsTestRequest(t, "/v1/embeddings", body)
	parts, ok, err := driver.chainEmbeddingsRequestParts(req, account)
	if err != nil || !ok {
		t.Fatalf("request parts ok=%v err=%v", ok, err)
	}
	if string(parts.Body) != body {
		t.Fatalf("embeddings body must pass through unchanged: %s", string(parts.Body))
	}
	if got := parts.Headers.Get("Authorization"); got != "Bearer sk-test" {
		t.Fatalf("authorization = %q", got)
	}
}

func TestChainEmbeddingsRequestPartsEmptyBody(t *testing.T) {
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{VendorCode: "openai", ProtocolCode: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "sk-test"}
	req := newEmbeddingsTestRequest(t, "/v1/embeddings", "")
	_, ok, err := driver.chainEmbeddingsRequestParts(req, account)
	if !ok || err == nil {
		t.Fatalf("empty embeddings body must fail: ok=%v err=%v", ok, err)
	}
}

func TestChainEmbeddingsMultimodalNotIntercepted(t *testing.T) {
	driver := newChainProviderDriver()
	account := gatewaydispatch.AccountCandidate{VendorCode: "volcengine", ProtocolCode: "openai", BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKey: "vk"}
	req := newEmbeddingsTestRequest(t, "/v1/embeddings/multimodal", `{"model":"doubao-embedding-vision-251215","input":[]}`)
	_, ok, err := driver.chainEmbeddingsRequestParts(req, account)
	if err != nil || ok {
		t.Fatalf("multimodal subpath must stay on passthrough: ok=%v err=%v", ok, err)
	}
}

func TestChainProtocolRequestMethodPathAllowed(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/v1/embeddings", true},
		{http.MethodPost, "/embeddings", true},
		{http.MethodPost, "/v1/embeddings/multimodal", true},
		{http.MethodPost, "/v1/rerank", true},
		{http.MethodPost, "/rerank", true},
		{http.MethodGet, "/v1/embeddings", false},
		{http.MethodGet, "/v1/rerank", false},
		{http.MethodPost, "/v1/embeddings/other", false},
		{http.MethodPost, "/v1/rerank/other", true}, // 非协议门路径，交给链内 404/兼容面
		{http.MethodPost, "/v1/chat/completions", true},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		req := gatewaypreauth.NewGatewayRequest(request)
		if got := chainProtocolRequestMethodPathAllowed(req); got != tc.want {
			t.Fatalf("%s %s allowed = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
