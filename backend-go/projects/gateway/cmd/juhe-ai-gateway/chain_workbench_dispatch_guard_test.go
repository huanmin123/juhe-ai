package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/playground"
)

func workbenchChainRequest(t *testing.T) *gatewaypreauth.GatewayRequest {
	t.Helper()
	raw := httptest.NewRequest(http.MethodPost, "/v1/video/generations", nil)
	raw = raw.WithContext(playground.WithWorkbenchVideoCreate(raw.Context()))
	return gatewaypreauth.NewGatewayRequest(raw)
}

func TestWorkbenchVideoFailureResponseDoesNotFailOver(t *testing.T) {
	response := failureDispatchUpstreamResponse(t, http.StatusBadGateway, "application/json", `{"error":{"message":"accepted status unknown"}}`)
	sink := &failureDispatchAuditSink{}
	input := gatewayFailedResponseInput(response, sink, gatewayTrafficSource)
	input.AuditCapture = gatewaydispatch.AuditCapture{Context: sink, Sink: sink}
	input.Req = workbenchChainRequest(t)
	input.RequestLane = string(gatewayproto.LaneVideo)

	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
	if err != nil {
		t.Fatalf("handle workbench response: %v", err)
	}
	if result.Action != gatewaydispatch.FailedResponseActionReturnResponse {
		t.Fatalf("action=%q, want return_response", result.Action)
	}
	if result.Response == nil || result.Response.Status() != http.StatusBadGateway {
		t.Fatalf("response=%v, want preserved 502 response", result.Response)
	}
	if result.LastAttempt == nil || result.LastAttempt.Status != http.StatusBadGateway {
		t.Fatalf("last attempt=%+v, want 502", result.LastAttempt)
	}
	if sink.metadataByLabel("video_workbench_ambiguous_create_response") == nil {
		t.Fatalf("missing ambiguous-create audit metadata: %+v", sink.metadata)
	}
}

func TestWorkbenchVideoTransportErrorStopsBeforeAccountRotation(t *testing.T) {
	sink := &failureDispatchAuditSink{}
	errUpstream := errors.New("connection reset after request headers")
	input := gatewaydispatch.UpstreamRequestErrorInput{
		Req:               workbenchChainRequest(t),
		RequestLane:       string(gatewayproto.LaneVideo),
		UsageContext:      gatewaypreauth.GatewayFailureUsageContext{TrafficSource: gatewayTrafficSource},
		AuditCapture:      gatewaydispatch.AuditCapture{Sink: sink},
		Account:           gatewaydispatch.AccountCandidate{ID: "acc_workbench"},
		Error:             errUpstream,
		AttemptIndex:      1,
		AuditAttemptIndex: 1,
	}

	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleUpstreamRequestError(context.Background(), input)
	if err == nil {
		t.Fatal("workbench transport ambiguity must return an error")
	}
	if !errors.Is(err, errUpstream) {
		t.Fatalf("error=%v, want wrapped upstream error", err)
	}
	if result.Action != "" {
		t.Fatalf("action=%q, want no failover action", result.Action)
	}
}

func TestWorkbenchStoryboardStopsAfterFirstUpstreamAttempt(t *testing.T) {
	raw := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req := gatewaypreauth.NewGatewayRequest(raw.WithContext(playground.WithWorkbenchStoryboard(raw.Context())))
	sink := &failureDispatchAuditSink{}
	input := gatewayFailedResponseInput(failureDispatchUpstreamResponse(t, http.StatusBadGateway, "application/json", `{"error":{"message":"upstream unavailable"}}`), sink, gatewayTrafficSource)
	input.Req = req
	input.RequestLane = string(gatewayproto.LaneText)
	input.AuditCapture = gatewaydispatch.AuditCapture{Context: sink, Sink: sink}
	dispatcher := newFailureDispatcherForTest(&failureDispatchAffinity{})
	result, err := dispatcher.HandleFailedUpstreamResponse(context.Background(), input)
	if err != nil || result.Action != gatewaydispatch.FailedResponseActionReturnResponse || result.Response == nil || result.Response.Status() != http.StatusBadGateway {
		t.Fatalf("storyboard failure must preserve its response without failover: result=%+v err=%v", result, err)
	}
	errUpstream := errors.New("connection reset")
	transport, err := dispatcher.HandleUpstreamRequestError(context.Background(), gatewaydispatch.UpstreamRequestErrorInput{Req: req, RequestLane: string(gatewayproto.LaneText), Error: errUpstream})
	if !errors.Is(err, errUpstream) || transport.Action != "" {
		t.Fatalf("storyboard transport failure must stop without failover: result=%+v err=%v", transport, err)
	}
}

func TestOrdinaryVideoFailureStillFailsOver(t *testing.T) {
	response := failureDispatchUpstreamResponse(t, http.StatusBadGateway, "application/json", `{"error":{"message":"try next"}}`)
	input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, gatewayTrafficSource)
	input.Req = gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodPost, "/v1/video/generations", nil))
	input.RequestLane = string(gatewayproto.LaneVideo)

	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
	if err != nil {
		t.Fatalf("handle ordinary video response: %v", err)
	}
	if result.Action != gatewaydispatch.FailedResponseActionSkipAccount {
		t.Fatalf("action=%q, want skip_account", result.Action)
	}
}

func TestWorkbenchVideoCreatePlanRequiresVolcengineSeedance(t *testing.T) {
	req := workbenchChainRequest(t)
	body := map[string]any{"model": "doubao-seedance-2-0-260128", "prompt": "a harbor at dawn"}
	if _, err := chainVideoCreatePlanOf(body, req, gatewaydispatch.AccountCandidate{ID: "qwen", VendorCode: "qwen"}); err == nil {
		t.Fatal("workbench must reject non-volcengine accounts")
	} else {
		var validation *gatewaypreauth.GatewayRequestValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("error=%T %v, want gateway validation error", err, err)
		}
	}

	if _, err := chainVideoCreatePlanOf(map[string]any{"model": "wan2.6-t2v", "prompt": "a harbor at dawn"}, req, gatewaydispatch.AccountCandidate{ID: "volc", VendorCode: "volcengine"}); err == nil {
		t.Fatal("workbench must reject non-Seedance models")
	} else {
		var validation *gatewaypreauth.GatewayRequestValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("error=%T %v, want gateway validation error", err, err)
		}
	}

	if plan, err := chainVideoCreatePlanOf(body, req, gatewaydispatch.AccountCandidate{ID: "volc", VendorCode: "volcengine"}); err != nil || plan == nil {
		t.Fatalf("verified Seedance plan rejected: plan=%v err=%v", plan, err)
	}
}

func TestChatGatewayExecutorPropagatesAbortedResponseBody(t *testing.T) {
	chain := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"task_id":"partial`))
		panic(http.ErrAbortHandler)
	})
	response, err := newChatGatewayExecutor(chain).Dispatch(context.Background(), GenerationDispatchRequest{
		Path:   "/v1/video/generations",
		Method: http.MethodPost,
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if response.Status != http.StatusOK {
		t.Fatalf("status=%d, want committed 200", response.Status)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !errors.Is(readErr, http.ErrAbortHandler) {
		t.Fatalf("body read error=%v, want propagated ErrAbortHandler", readErr)
	}
	if string(body) != `{"task_id":"partial` {
		t.Fatalf("partial body=%q", body)
	}
}
