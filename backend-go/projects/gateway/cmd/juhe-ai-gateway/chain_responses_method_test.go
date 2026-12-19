package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type responsesMethodRuntime struct {
	chainPreauthStubRuntimeCache
	t *testing.T
}

func (r responsesMethodRuntime) ReadCachedGatewayRuntimeStaticAsync(context.Context, string) (gatewayruntimecache.GatewayRuntime, error) {
	return gatewayruntimecache.GatewayRuntime{APIKey: &gatewayruntimecache.GatewayAPIKeyRow{ID: "key_test", SystemAccountID: "account_test", Status: "active"}, StaticResolutionOnly: true}, nil
}

func (r responsesMethodRuntime) SelectGatewayRuntimeForDispatchAsync(context.Context, gatewayruntimecache.GatewayRuntime, gatewayruntimecache.SelectGatewayRuntimeInput) (gatewayruntimecache.GatewayRuntime, error) {
	r.t.Fatal("Responses rejection entered group selection")
	return gatewayruntimecache.GatewayRuntime{}, nil
}

type responsesMethodLimits struct{ allowed bool }

func (l responsesMethodLimits) Consume(gatewaypreauth.UserRequestLimitConsumeInput) gatewaypreauth.UserRequestLimitDecision {
	return gatewaypreauth.UserRequestLimitDecision{Allowed: l.allowed}
}
func (responsesMethodLimits) StartCoordinator() {}

func TestResponsesMethodChain(t *testing.T) {
	for _, tc := range []struct {
		target     string
		upgrade    bool
		status     int
		code, path string
	}{
		{"/responses?token=private", true, 426, "responses_websocket_unsupported", "/v1/responses"},
		{"/v1/responses/", false, 405, "responses_method_not_allowed", "/v1/responses"},
		{"/v1/responses/compact", true, 405, "responses_method_not_allowed", "/v1/responses/compact"},
		{"/responses/resp_private/input_items?token=private", false, 404, "responses_resource_unsupported", "/v1/responses/{resource}"},
		{"/v1/responses/models/private:generateContent", false, 404, "responses_resource_unsupported", "/v1/responses/{resource}"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			chain, obs := newTraceTestChain(t)
			service := chain.preauth
			service.RuntimeCache = responsesMethodRuntime{t: t}
			service.UserLimits = responsesMethodLimits{allowed: true}
			service.Codex = codexCompactionExpectedPort{}
			service.ClientStrategy = clientStrategyAdapter{}
			service.SessionIdentity = sessionIdentityAdapter{}
			usage := &gatewayFailureUsageCapture{}
			service.Responses = gatewayresponse.NewSink(gatewayresponse.SinkDeps{UsageRecords: usage, HTTPCompletion: chainHTTPCompletionObserver{}})
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Header.Set("Authorization", "Bearer sk-private")
			req.Header.Set("User-Agent", "private-agent")
			if tc.upgrade {
				req.Header.Set("Connection", "keep-alive, Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			rec := httptest.NewRecorder()
			var handler http.Handler = chain
			if strings.HasPrefix(tc.target, "/responses") {
				handler = gatewayRootFormV1Adapter(chain)
			}
			handler.ServeHTTP(rec, req)
			var payload gatewaypreauth.GatewayErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || rec.Code != tc.status || payload.Error.Code != tc.code || payload.Error.Type != "invalid_request_error" || payload.Error.Message == "" {
				t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
			}
			if rec.Header().Get("Upgrade") != "" || (tc.status == 405) != (rec.Header().Get("Allow") == "POST") {
				t.Fatalf("headers=%v", rec.Header())
			}
			if tc.status == 426 && (!strings.Contains(payload.Error.Message, "HTTP POST") || !strings.Contains(payload.Error.Message, "SSE")) {
				t.Fatalf("fallback message=%s", payload.Error.Message)
			}
			accepted := obs.captured("request.accepted")
			if len(accepted) != 1 || accepted[0].fields["endpoint"] != "GET "+tc.path || strings.Contains(fmt.Sprint(accepted), "private") {
				t.Fatalf("accepted=%v", accepted)
			}
			rejected := obs.captured("responses.rejected")
			if len(rejected) != 1 || rejected[0].fields["clientProfile"] != "generic_openai" || rejected[0].fields["errorCode"] != tc.code || strings.Contains(fmt.Sprint(rejected), "private") {
				t.Fatalf("rejected=%v", rejected)
			}
			deadline := time.Now().Add(2 * time.Second)
			for len(usage.snapshot()) == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			records := usage.snapshot()
			if len(records) != 1 || records[0].StatusCode != tc.status || records[0].ResponsePayload.Error["code"] != tc.code || records[0].UsageContext.Endpoint != "GET "+tc.path || records[0].UsageContext.AccountID != "" || strings.Contains(fmt.Sprint(records), "private") {
				t.Fatalf("usage=%+v", records)
			}
		})
	}
}
