package main

// T420/T421 端到端回归守卫：按生产装配形态（kernel.Handler 包裹 + /v1、/v1/
// method-less 挂链 + 压缩默认启用，对齐 compose.go:1067-1069/:1203）复刻请求
// 全链。responses 与 chat_completions 的 405 是显式方法契约，必须携带
// Allow: POST 原样到达客户端（kernel 全局 405→404 改写被
// MarkExplicitMethodContract 豁免——T420 缺陷回归）；chat 子路径 404 与
// messages 协议门认证前 404 维持现状。禁用压缩对照装配验证豁免不依赖
// compressionWriter 转发层（TrackingWriter 直连 methodContractWriter 时同样
// 生效）。观测 stage、失败用量脱敏与 gatewaypreauth 单测同构。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// newMethodRejectionKernelChain 构造轻量链 + 生产形态 kernel 装配。
func newMethodRejectionKernelChain(t *testing.T, compressionDisabled bool) (http.Handler, *gatewayFailureUsageCapture, *traceCapturingObservability) {
	t.Helper()
	chain, obs := newTraceTestChain(t)
	service := chain.preauth
	service.RuntimeCache = responsesMethodRuntime{t: t}
	service.UserLimits = responsesMethodLimits{allowed: true}
	service.Codex = codexCompactionExpectedPort{}
	service.ClientStrategy = clientStrategyAdapter{}
	service.SessionIdentity = sessionIdentityAdapter{}
	usage := &gatewayFailureUsageCapture{}
	service.Responses = gatewayresponse.NewSink(gatewayresponse.SinkDeps{UsageRecords: usage, HTTPCompletion: chainHTTPCompletionObserver{}})
	kern := kernel.New(kernel.Options{CompressionDisabled: compressionDisabled})
	kern.Register("/v1", chain)
	kern.Register("/v1/", chain)
	// 生产 compose.go:1069 同款：根形态精确路径注册（无版本入口进同一判定）。
	mountGatewayRootForms(kern, chain)
	return kern.Handler(), usage, obs
}

func TestMethodRejectionKernelContract(t *testing.T) {
	for _, assembly := range []struct {
		name                string
		compressionDisabled bool
	}{
		{name: "compression_enabled"},
		{name: "compression_disabled", compressionDisabled: true},
	} {
		t.Run(assembly.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, target      string
				upgrade           bool
				status            int
				code, stage, path string
			}{
				{name: "responses_root_405", target: "/v1/responses", status: 405, code: "responses_method_not_allowed", stage: "responses.rejected", path: "/v1/responses"},
				{name: "chat_root_405_no_426", target: "/v1/chat/completions", upgrade: true, status: 405, code: "chat_completions_method_not_allowed", stage: "chat_completions.rejected", path: "/v1/chat/completions"},
				{name: "chat_root_no_version_405", target: "/chat/completions", status: 405, code: "chat_completions_method_not_allowed", stage: "chat_completions.rejected", path: "/v1/chat/completions"},
				{name: "chat_subpath_404", target: "/v1/chat/completions/resp_private?token=private", status: 404, code: "chat_completions_resource_unsupported", stage: "chat_completions.rejected", path: "/v1/chat/completions/{resource}"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					handler, usage, obs := newMethodRejectionKernelChain(t, assembly.compressionDisabled)
					req := httptest.NewRequest(http.MethodGet, tc.target, nil)
					req.Header.Set("Authorization", "Bearer sk-private")
					req.Header.Set("User-Agent", "private-agent")
					if tc.upgrade {
						req.Header.Set("Connection", "keep-alive, Upgrade")
						req.Header.Set("Upgrade", "websocket")
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					var payload gatewaypreauth.GatewayErrorPayload
					if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || rec.Code != tc.status || payload.Error.Code != tc.code || payload.Error.Type != "invalid_request_error" || payload.Error.Message == "" {
						t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
					}
					if rec.Header().Get("Upgrade") != "" || (tc.status == http.StatusMethodNotAllowed) != (rec.Header().Get("Allow") == "POST") {
						t.Fatalf("headers=%v", rec.Header())
					}
					// 观测 stage：族专属 stage 名 + 脱敏规范路径 endpoint。
					rejected := obs.captured(tc.stage)
					if len(rejected) != 1 || rejected[0].fields["endpoint"] != "GET "+tc.path || rejected[0].fields["errorCode"] != tc.code || strings.Contains(fmt.Sprint(rejected), "private") {
						t.Fatalf("rejected=%v", rejected)
					}
					deadline := time.Now().Add(2 * time.Second)
					for len(usage.snapshot()) == 0 && time.Now().Before(deadline) {
						time.Sleep(10 * time.Millisecond)
					}
					records := usage.snapshot()
					if len(records) != 1 || records[0].StatusCode != tc.status || records[0].UsageContext.Endpoint != "GET "+tc.path ||
						records[0].UsageContext.RequestSnapshot.Path != tc.path || records[0].UsageContext.RequestSnapshot.OriginalURL != tc.path ||
						records[0].UsageContext.AccountID != "" || strings.Contains(fmt.Sprint(records), "private") {
						t.Fatalf("usage=%+v", records)
					}
				})
			}
		})
	}
	t.Run("messages_protocol_gate_404", func(t *testing.T) {
		// messages 族现状对照：非 POST 由协议门在认证前返回 404 JSON，不进
		// chat 拒绝面、不落失败用量（建议采纳 3 边界）。
		handler, usage, obs := newMethodRejectionKernelChain(t, false)
		req := httptest.NewRequest(http.MethodGet, "/v1/messages", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "资源不存在") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Allow") != "" {
			t.Fatalf("headers=%v", rec.Header())
		}
		rejected := append(obs.captured("responses.rejected"), obs.captured("chat_completions.rejected")...)
		if len(rejected) != 0 {
			t.Fatalf("messages must be rejected by protocol gate before preauth: %v", rejected)
		}
		if records := usage.snapshot(); len(records) != 0 {
			t.Fatalf("messages gate must not record failure usage: %+v", records)
		}
	})
}
