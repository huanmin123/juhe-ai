package gatewaypreauth

import (
	"context"
	"net/http"
	"testing"
)

// TestChatCompletionsMethodPreflight（T421）与 TestResponsesMethodPreflight
// 同构：chat_completions 族非 POST 在预认证、用户限流、客户端 IP 熔断和 Key
// 可用性检查后、选组前本地拒绝，根 405 + Allow: POST（无 WS 426 特例）、
// 子路径 404；失败请求视图、失败用量 endpoint 与请求快照只保留脱敏规范路径，
// 观测 stage 为 chat_completions.rejected。responses 族行为由既有用例锁住。
func TestChatCompletionsMethodPreflight(t *testing.T) {
	for _, tc := range []struct {
		method, target, connection, upgrade string
		status                              int
		code, path                          string
	}{
		{"GET", "/v1/chat/completions", "notupgrade", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"GET", "/chat/completions", "", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"GET", "/v1/chat/completions/", "", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"GET", "/v1/chat/completions?token=private", "", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"GET", "/v1/chat/completions", "Upgrade", "websocket", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"HEAD", "/v1/chat/completions", "", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"OPTIONS", "/v1/chat/completions", "", "", 405, "chat_completions_method_not_allowed", "/v1/chat/completions"},
		{"DELETE", "/v1/chat/completions/resp_private?token=private", "", "", 404, "chat_completions_resource_unsupported", "/v1/chat/completions/{resource}"},
		{"GET", "/v1/chat/completions//", "", "", 404, "chat_completions_resource_unsupported", "/v1/chat/completions/{resource}"},
		{"GET", "/chat/completions/chatcmpl_private", "", "", 404, "chat_completions_resource_unsupported", "/v1/chat/completions/{resource}"},
		{"POST", "/v1/chat/completions", "", "", 0, "", ""},
		{"POST", "/v1/chat/completions/chatcmpl_private", "", "", 0, "", ""},
		{"GET", "/v1/chat/completions-extra", "", "", 0, "", ""},
		{"GET", "/v1/foo/chat/completions", "", "", 0, "", ""},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			affinity := &fakeGroupAffinityPort{}
			service, cache := groupStickyAffinityTestService(t, affinity, &fixedSessionIdentity{identity: SessionIdentity{ConversationKey: "conv_test"}})
			service.ClientStrategy = &fakeClientStrategy{strategy: ClientStrategyContext{ClientProfile: "private-profile"}}
			req, rec, writer := newTestRequest(tc.method, tc.target)
			req.HTTP.Header.Set("Authorization", "Bearer sk-good")
			req.HTTP.Header.Set("Connection", tc.connection)
			req.HTTP.Header.Set("Upgrade", tc.upgrade)
			req.HTTP.Header.Set("User-Agent", "private-agent")
			ctx := context.Background()
			if err := service.PreResolveGatewayRuntimeWithOptions(ctx, writer, req, ResolveGatewayRuntimeOptions{DispatchStaticResolution: true}, func() {}); err != nil || req.Runtime == nil {
				t.Fatalf("preauth: err=%v status=%d", err, rec.Code)
			}
			result, err := service.PrepareOpenAIGatewayDispatchContext(ctx, PreflightInput{
				Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: &PreflightOptions{DispatchStaticResolution: true},
				StartedAt: 1_700_000_000_000, TraceID: "trace", Endpoint: RequestEndpoint(req),
				RequestSnapshot: UsageRequestSnapshot{Method: tc.method, Path: req.Path(), OriginalURL: req.PathAndQuery()},
			})
			if err != nil {
				t.Fatal(err)
			}
			sink := service.Responses.(*fakeResponseSink)
			if tc.status == 0 {
				if len(cache.recordedSelects()) != 1 || len(sink.failureInputs) != 0 {
					t.Fatalf("existing dispatch path changed: selects=%d failures=%d", len(cache.recordedSelects()), len(sink.failureInputs))
				}
				return
			}
			if result.DispatchContext != nil || result.RouteAction != nil || len(cache.recordedSelects()) != 0 {
				t.Fatalf("unexpected dispatch: selects=%d", len(cache.recordedSelects()))
			}
			if derive, sticky := affinity.counts(); derive != 0 || sticky != 0 {
				t.Fatalf("group affinity touched: %d/%d", derive, sticky)
			}
			if len(sink.failureInputs) != 1 {
				t.Fatalf("failures=%d", len(sink.failureInputs))
			}
			input := sink.failureInputs[0]
			// 失败请求视图脱敏：无头（含 UA）、无正文、无 query、无原始资源 ID。
			if len(input.Req.HTTP.Header) != 0 || input.Req.PathAndQuery() != tc.path || input.Req.Body != nil {
				t.Fatalf("failure request leaked raw fields: %s", input.Req.PathAndQuery())
			}
			for _, stage := range service.Observability.(*fakeObservability).stages {
				if _, ok := stage.fields["clientProfile"]; stage.stage == "chat_completions.rejected" && ok {
					t.Fatal("unknown profile logged")
				}
			}
			if input.StatusCode != tc.status || input.ResponsePayload.Error.Code != tc.code || input.Audit.ErrorCode != tc.code || input.RecordUsage != nil && !*input.RecordUsage {
				t.Fatalf("failure=%+v", input)
			}
			if input.ResponsePayload.Error.Type != "invalid_request_error" {
				t.Fatalf("payload=%+v", input.ResponsePayload)
			}
			// 文案精确锁定（复审问题 4）：改动不静默。
			wantMessage := "此 Chat Completions 端点仅支持 HTTP POST 请求"
			if tc.status == http.StatusNotFound {
				wantMessage = "网关不支持 Chat Completions 资源取回、轮询或删除"
			}
			if input.ResponsePayload.Error.Message != wantMessage {
				t.Fatalf("message=%q want %q", input.ResponsePayload.Error.Message, wantMessage)
			}
			wantAllow := ""
			if tc.status == http.StatusMethodNotAllowed {
				wantAllow = "POST"
			}
			if rec.Header().Get("Allow") != wantAllow || rec.Header().Get("Upgrade") != "" {
				t.Fatalf("headers=%v", rec.Header())
			}
			// 失败用量与观测只保留规范路径（无 query / 原始资源 ID / UA）。
			usage := input.UsageContext
			if usage.AccountID != "" || usage.Endpoint != tc.method+" "+tc.path || usage.RequestSnapshot.Path != tc.path || usage.RequestSnapshot.OriginalURL != tc.path {
				t.Fatalf("unexpected usage: %+v", usage)
			}
			rejected := []loggedStage{}
			for _, stage := range service.Observability.(*fakeObservability).stages {
				if stage.stage == "chat_completions.rejected" {
					rejected = append(rejected, stage)
				}
			}
			if len(rejected) != 1 {
				t.Fatalf("chat_completions.rejected stages=%d", len(rejected))
			}
			if rejected[0].fields["errorCode"] != tc.code || rejected[0].fields["endpoint"] != tc.method+" "+tc.path || rejected[0].outcome != "expected_failure" {
				t.Fatalf("rejected stage fields=%v", rejected[0].fields)
			}
			for _, stage := range service.Observability.(*fakeObservability).stages {
				if stage.stage == "responses.rejected" {
					t.Fatal("chat rejection logged under responses.rejected")
				}
			}
		})
	}
}

// TestChatCompletionsKnownProfileLogged 锁定观测白名单正向分支：已知画像
// generic_openai 记入 chat_completions.rejected 的 clientProfile（与 responses
// 分流同构）。
func TestChatCompletionsKnownProfileLogged(t *testing.T) {
	affinity := &fakeGroupAffinityPort{}
	service, cache := groupStickyAffinityTestService(t, affinity, &fixedSessionIdentity{identity: SessionIdentity{ConversationKey: "conv_test"}})
	service.ClientStrategy = &fakeClientStrategy{strategy: ClientStrategyContext{ClientProfile: "generic_openai"}}
	req, _, writer := newTestRequest("GET", "/v1/chat/completions")
	req.HTTP.Header.Set("Authorization", "Bearer sk-good")
	if err := service.PreResolveGatewayRuntimeWithOptions(context.Background(), writer, req, ResolveGatewayRuntimeOptions{DispatchStaticResolution: true}, func() {}); err != nil || req.Runtime == nil {
		t.Fatal("preauth failed")
	}
	if _, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
		Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: &PreflightOptions{DispatchStaticResolution: true},
		StartedAt: 1, TraceID: "trace", Endpoint: RequestEndpoint(req),
	}); err != nil {
		t.Fatal(err)
	}
	if len(cache.recordedSelects()) != 0 {
		t.Fatal("chat rejection entered group selection")
	}
	rejected := []loggedStage{}
	for _, stage := range service.Observability.(*fakeObservability).stages {
		if stage.stage == "chat_completions.rejected" {
			rejected = append(rejected, stage)
		}
	}
	if len(rejected) != 1 || rejected[0].fields["clientProfile"] != "generic_openai" {
		t.Fatalf("rejected stages=%+v", rejected)
	}
}

// TestRequestEndpointForLogRejectionPaths（建议采纳 1）：preauth 阶段日志端点
// 对拒绝面路径族只保留脱敏规范路径——chat 族三处调用点同源，responses 族
// 形态不变，未拦截路径维持 sanitize 原值。
func TestRequestEndpointForLogRejectionPaths(t *testing.T) {
	service, _, _ := newTestService(t, nil)
	for _, tc := range []struct {
		method, target, want string
	}{
		{"GET", "/v1/chat/completions?token=private", "GET /v1/chat/completions"},
		{"GET", "/v1/chat/completions/", "GET /v1/chat/completions"},
		{"GET", "/chat/completions", "GET /v1/chat/completions"},
		{"DELETE", "/v1/chat/completions/resp_private/input_items", "DELETE /v1/chat/completions/{resource}"},
		{"GET", "/v1/responses/resp_private?token=private", "GET /v1/responses/{resource}"},
		{"GET", "/responses/compact/?token=private", "GET /v1/responses/compact"},
		// 不拦截路径走 sanitize 原值（fakeObservability 恒等回传）。
		{"GET", "/v1/messages?next=/responses", "GET /v1/messages?next=/responses"},
		{"GET", "/v1/chat/completions-extra", "GET /v1/chat/completions-extra"},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			req, _, _ := newTestRequest(tc.method, tc.target)
			if got := service.requestEndpointForLog(req); got != tc.want {
				t.Fatalf("requestEndpointForLog=%q want %q", got, tc.want)
			}
		})
	}
}
