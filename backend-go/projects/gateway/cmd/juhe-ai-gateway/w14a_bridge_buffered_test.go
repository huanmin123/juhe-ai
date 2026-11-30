package main

// w14a（单元层）：跨协议桥与 Gemini Code Assist 响应解包均已退役（2026-11-05
// 协议面收窄、2026-11 OAuth 账户退场）；本文件只保留仍然可达的非桥守卫与
// 同族 mapping 透传。已退役的 chat↔anthropic/gemini 缓冲转换与 Code Assist
// 解包/读错误用例删除，不再以测试固化旧行为。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// w14aSameFamilyAccount 构造合法同族改名 mapping（chat -> chat）；同族映射
// 不触发 bridge，只验证响应透传与 mapping 解析守卫。
func w14aSameFamilyAccount(sourceModel, upstreamModel string) gatewaydispatch.AccountCandidate {
	return gatewaydispatch.AccountCandidate{
		ID:           "w14a-same-family-acc",
		VendorCode:   "gpt",
		ProtocolCode: "openai",
		ModelMappings: []gatewayruntimecache.AccountModelMapping{{
			SourceModel:            sourceModel,
			SourceEndpointFamily:   "chat_completions",
			UpstreamModel:          upstreamModel,
			UpstreamEndpointFamily: "chat_completions",
			Enabled:                true,
		}},
	}
}

func w14aBridgeInput(t *testing.T, target, body string, account gatewaydispatch.AccountCandidate, response *gatewaydispatch.GatewayUpstreamResponse) gatewaydispatch.UpstreamResponseTransformInput {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req := gatewaypreauth.NewGatewayRequest(request)
	if body != "" {
		req.Body = &gatewaybody.Request{RawBody: []byte(body), Body: mustJSONMap(t, body)}
	}
	return gatewaydispatch.UpstreamResponseTransformInput{Req: req, Account: account, Response: response}
}

func w14aReadAll(t *testing.T, body io.Reader) string {
	t.Helper()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read transformed body: %v", err)
	}
	return string(data)
}

// newBridgeUpstreamResponse 构造带 Content-Type 的成功上游响应，供响应透传
// 用例复用。
func newBridgeUpstreamResponse(contentType string, body io.ReadCloser) *gatewaydispatch.GatewayUpstreamResponse {
	header := http.Header{}
	header.Set("Content-Type", contentType)
	return gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK, header, body)
}

// TestW14aBridgeGuardsAndPassthrough 钉住入口守卫：非 OK 响应、无 mapping、
// 请求无 model、mapping 不命中、同族 mapping 时都保持逐字节透传。
func TestW14aBridgeGuardsAndPassthrough(t *testing.T) {
	transformer := newChainBridgeResponseTransformer()
	payload := `{"note":"verbatim"}`

	// 非 OK 上游响应原样透传（Node !response.ok 守卫）。
	notOK := gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusBadGateway,
		newBridgeUpstreamResponse("application/json", nil).Header, io.NopCloser(strings.NewReader(payload)))
	notOKInput := w14aBridgeInput(t, "/v1/chat/completions", `{"model":"client-model","messages":[]}`,
		w14aSameFamilyAccount("client-model", "upstream-model"), notOK)
	got, err := transformer.TransformUpstreamResponseForAccount(notOKInput)
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if text := w14aReadAll(t, got.Body); text != payload {
		t.Fatalf("非 OK 响应必须逐字节透传, got %s", text)
	}

	// 无 mapping（请求缺 model 字段）→ chainBridgeResponseMappingOf 返回 nil。
	noModel := w14aBridgeInput(t, "/v1/chat/completions", `{"messages":[]}`,
		gatewaydispatch.AccountCandidate{ID: "w14a-plain", VendorCode: "gpt", ProtocolCode: "openai"},
		newBridgeUpstreamResponse("application/json", io.NopCloser(strings.NewReader(payload))))
	got, err = transformer.TransformUpstreamResponseForAccount(noModel)
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if text := w14aReadAll(t, got.Body); text != payload {
		t.Fatalf("缺 model 的请求必须透传, got %s", text)
	}

	// model 存在但 mapping 行不命中 → resolver 返回 nil → 透传。
	unmatched := w14aBridgeInput(t, "/v1/chat/completions", `{"model":"other-model","messages":[]}`,
		w14aSameFamilyAccount("client-model", "upstream-model"),
		newBridgeUpstreamResponse("application/json", io.NopCloser(strings.NewReader(payload))))
	got, err = transformer.TransformUpstreamResponseForAccount(unmatched)
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if text := w14aReadAll(t, got.Body); text != payload {
		t.Fatalf("mapping 不命中必须透传, got %s", text)
	}

	// 同族 mapping（chat -> chat）不做桥转换。
	sameFamily := w14aBridgeInput(t, "/v1/chat/completions", `{"model":"client-model","messages":[]}`,
		w14aSameFamilyAccount("client-model", "upstream-model"),
		newBridgeUpstreamResponse("application/json", io.NopCloser(strings.NewReader(payload))))
	got, err = transformer.TransformUpstreamResponseForAccount(sameFamily)
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if text := w14aReadAll(t, got.Body); text != payload {
		t.Fatalf("同族 mapping 必须透传, got %s", text)
	}
}

// TestW14aRetiredCrossProtocolMappingDoesNotBridge 钉住矩阵外映射的运行时
// 拒绝：messages -> chat_completions 已随 2026-11-05 协议面收窄退役，即使
// 运行时候选里残留该映射行，响应侧也不得执行旧跨协议转换。
func TestW14aRetiredCrossProtocolMappingDoesNotBridge(t *testing.T) {
	transformer := newChainBridgeResponseTransformer()
	payload := `{"id":"chatcmpl-old","choices":[{"index":0,"message":{"role":"assistant","content":"raw"}}]}`
	account := gatewaydispatch.AccountCandidate{
		ID:         "w14a-retired-mapping",
		VendorCode: "gpt",
		ModelMappings: []gatewayruntimecache.AccountModelMapping{{
			SourceModel:            "client-model",
			SourceEndpointFamily:   "messages",
			UpstreamModel:          "upstream-model",
			UpstreamEndpointFamily: "chat_completions",
			Enabled:                true,
		}},
	}
	input := w14aBridgeInput(t, "/v1/messages", `{"model":"client-model","max_tokens":16,"messages":[]}`,
		account, newBridgeUpstreamResponse("application/json", io.NopCloser(strings.NewReader(payload))))

	got, err := transformer.TransformUpstreamResponseForAccount(input)
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if text := w14aReadAll(t, got.Body); text != payload {
		t.Fatalf("矩阵外 mapping 不得执行旧跨协议 bridge，应逐字节透传, got %s", text)
	}
}
