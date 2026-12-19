package gatewaypreauth

import (
	"context"
	"net/http"
	"testing"
)

func TestResponsesMethodPreflight(t *testing.T) {
	for _, tc := range []struct {
		method, target, connection, upgrade string
		status                              int
		code, path                          string
	}{
		{"GET", "/v1/responses/?token=private", "keep-alive, UpGrAdE", "WebSocket", 426, "responses_websocket_unsupported", "/v1/responses"},
		{"GET", "/responses", "", "websocket", 405, "responses_method_not_allowed", "/v1/responses"},
		{"GET", "/v1/responses", "notupgrade", "websocket", 405, "responses_method_not_allowed", "/v1/responses"},
		{"GET", "/v1/responses", "upgrade", "", 405, "responses_method_not_allowed", "/v1/responses"},
		{"GET", "/v1/responses", "upgrade", "websocket-v2", 405, "responses_method_not_allowed", "/v1/responses"},
		{"GET", "/v1/responses", "Upgrade", "WebSocket", 426, "responses_websocket_unsupported", "/v1/responses"},
		{"DELETE", "/responses", "upgrade", "websocket", 405, "responses_method_not_allowed", "/v1/responses"},
		{"HEAD", "/v1/responses", "upgrade", "websocket", 405, "responses_method_not_allowed", "/v1/responses"},
		{"GET", "/responses/compact/?token=private", "upgrade", "websocket", 405, "responses_method_not_allowed", "/v1/responses/compact"},
		{"GET", "/v1/responses/resp_private/input_items?token=private", "upgrade", "websocket", 404, "responses_resource_unsupported", "/v1/responses/{resource}"},
		{"DELETE", "/responses/resp_private", "", "", 404, "responses_resource_unsupported", "/v1/responses/{resource}"},
		{"GET", "/responses/compact/resp_private", "", "", 404, "responses_resource_unsupported", "/v1/responses/{resource}"},
		{"POST", "/v1/responses", "", "", 0, "", ""},
		{"POST", "/responses/compact", "", "", 0, "", ""},
		{"POST", "/responses/resp_private/cancel", "", "", 0, "", ""},
		{"GET", "/v1/responses-extra", "", "", 0, "", ""},
		{"GET", "/v1/foo/responses", "", "", 0, "", ""},
		{"GET", "/v1/messages?next=/responses", "", "", 0, "", ""},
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
			if err := service.PreResolveGatewayRuntimeWithOptions(ctx, writer, req, ResolveGatewayRuntimeOptions{DispatchStaticResolution: true}, func() {}); err != nil || req.Runtime == nil || len(service.UserLimits.(*fakeUserLimits).inputs) != 1 {
				t.Fatalf("preauth and user limit: err=%v status=%d", err, rec.Code)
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
			if result.DispatchContext != nil || result.RouteAction != nil || len(cache.recordedSelects()) != 0 || service.Candidates.(*fakeCandidates).lastPrepareInput != nil {
				t.Fatalf("unexpected dispatch: selects=%d", len(cache.recordedSelects()))
			}
			if derive, sticky := affinity.counts(); derive != 0 || sticky != 0 {
				t.Fatalf("group affinity touched: %d/%d", derive, sticky)
			}
			if len(sink.failureInputs) != 1 {
				t.Fatalf("failures=%d", len(sink.failureInputs))
			}
			input := sink.failureInputs[0]
			if len(input.Req.HTTP.Header) != 0 || input.Req.PathAndQuery() != tc.path || input.Req.Body != nil {
				t.Fatalf("failure request leaked raw fields: %s", input.Req.PathAndQuery())
			}
			for _, stage := range service.Observability.(*fakeObservability).stages {
				if _, ok := stage.fields["clientProfile"]; stage.stage == "responses.rejected" && ok {
					t.Fatal("unknown profile logged")
				}
			}
			if input.StatusCode != tc.status || input.ResponsePayload.Error.Code != tc.code || input.Audit.ErrorCode != tc.code || input.RecordUsage != nil && !*input.RecordUsage {
				t.Fatalf("failure=%+v", input)
			}
			wantAllow := ""
			if tc.status == http.StatusMethodNotAllowed {
				wantAllow = "POST"
			}
			if rec.Header().Get("Allow") != wantAllow || rec.Header().Get("Upgrade") != "" {
				t.Fatalf("headers=%v", rec.Header())
			}
			usage := input.UsageContext
			if usage.AccountID != "" || usage.Endpoint != tc.method+" "+tc.path || usage.RequestSnapshot.Path != tc.path || usage.RequestSnapshot.OriginalURL != tc.path {
				t.Fatalf("unexpected usage: %+v", usage)
			}
		})
	}
}

func TestResponsesMethodCircuitTakesPriority(t *testing.T) {
	service, _, sink := newTestService(t, nil)
	service.Circuits = &fakeCircuits{clientIPDecision: CircuitDecision{Blocked: true, Reason: "invalid_json", RetryAfterSeconds: int64Ptr(20)}}
	req, _, writer := newTestRequest("GET", "/v1/responses")
	req.HTTP.Header.Set("Connection", "Upgrade")
	req.HTTP.Header.Set("Upgrade", "websocket")
	_, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
		Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: plainPreflightOptions(), StartedAt: 1, TraceID: "trace", Endpoint: RequestEndpoint(req),
	})
	if err != nil || len(sink.failureInputs) != 1 || sink.failureInputs[0].StatusCode != 429 || sink.failureInputs[0].Audit.ErrorCode != "client_ip_error_circuit_open" {
		t.Fatalf("circuit failure=%+v err=%v", sink.failureInputs, err)
	}
	if len(sink.failureInputs[0].Req.HTTP.Header) != 0 {
		t.Fatal("circuit failure retained request headers")
	}
}

func TestResponsesMethodAuthAndLimitTakePriority(t *testing.T) {
	for _, status := range []int{401, 429} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			service, cache := groupStickyAffinityTestService(t, &fakeGroupAffinityPort{}, &fixedSessionIdentity{})
			req, rec, writer := newTestRequest("GET", "/v1/responses")
			req.HTTP.Header.Set("Connection", "Upgrade")
			req.HTTP.Header.Set("Upgrade", "websocket")
			if status == 429 {
				req.HTTP.Header.Set("Authorization", "Bearer sk-good")
				service.UserLimits = &fakeUserLimits{decision: UserRequestLimitDecision{Allowed: false}}
			}
			err := service.PreResolveGatewayRuntimeWithOptions(context.Background(), writer, req, ResolveGatewayRuntimeOptions{DispatchStaticResolution: true}, func() {
				t.Fatal("preauth passed despite rejection")
			})
			if err != nil || rec.Code != status || len(cache.recordedSelects()) != 0 {
				t.Fatalf("status=%d err=%v", rec.Code, err)
			}
		})
	}
}

func TestResponsesMethodModelsQuery(t *testing.T) {
	service, _, sink := newTestService(t, nil)
	req, _, writer := newTestRequest("GET", "/models?next=/responses")
	req.HTTP.Header.Set("Authorization", "Bearer sk-good")
	_, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
		Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: &PreflightOptions{}, StartedAt: 1, TraceID: "trace", Endpoint: RequestEndpoint(req),
	})
	if err != nil || len(sink.modelSends) != 1 || len(sink.failureInputs) != 0 {
		t.Fatalf("models sends=%d failures=%d err=%v", len(sink.modelSends), len(sink.failureInputs), err)
	}
}
