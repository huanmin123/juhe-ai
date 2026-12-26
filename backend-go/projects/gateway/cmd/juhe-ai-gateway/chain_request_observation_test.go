package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

func observedGatewaySummary(t *testing.T, path string, serve func(*gatewaypreauth.GatewayRequest, *gatewaypreauth.TrackingWriter)) map[string]any {
	t.Helper()
	return observedGatewayRequestSummary(t, httptest.NewRequest(http.MethodPost, path, nil), serve)
}

func observedGatewayRequestSummary(t *testing.T, request *http.Request, serve func(*gatewaypreauth.GatewayRequest, *gatewaypreauth.TrackingWriter)) map[string]any {
	t.Helper()
	sink := &stageEventSink{}
	kernel.SetRequestEventSink(sink)
	t.Cleanup(func() { kernel.SetRequestEventSink(nil) })
	handler := kernel.RequestContextMiddleware(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := gatewaypreauth.NewGatewayRequest(r)
		req.Observer = &chainRequestObserver{request: kernel.Context(r)}
		serve(req, gatewaypreauth.NewTrackingWriter(w))
	}))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	events := sink.byEvent("gateway.request.timing_summary")
	if len(events) != 1 {
		t.Fatalf("summaries = %d, want 1", len(events))
	}
	return events[0]
}

func TestChainObservationRetryRetainsOnlyFinalStream(t *testing.T) {
	summary := observedGatewaySummary(t, "/v1/chat/completions", func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
		o := req.Observer.(*chainRequestObserver)
		for _, attempt := range []gatewayresponse.UpstreamResponseHandlingResult{
			{RetryUpstream: true},
			{FirstByteDeadlineCutover: true},
		} {
			o.OutboundStarted()
			recordFinalGatewayResponse(req, 200, attempt, &gatewayresponse.StreamObservation{
				ProtocolTerminalOutcome: "failure", FirstOutputMs: new(int64(7)), DownstreamWriteMs: 88,
			})
			o.OutboundFinished()
			o.finishedAt = o.finishedAt.Add(-10 * time.Millisecond)
		}
		o.OutboundStarted()
		w.WriteHeader(http.StatusOK)
		recordFinalGatewayResponse(req, 200, gatewayresponse.UpstreamResponseHandlingResult{}, &gatewayresponse.StreamObservation{
			ProtocolTerminalOutcome: "success", FirstOutputMs: new(int64(50)), DownstreamFirstWriteMs: new(int64(55)),
			DownstreamWriteMs: 5, DownstreamMaxWriteMs: 4,
		})
		o.OutboundFinished()
	})
	wait, ok := summary["retryWaitMs"].(int64)
	if !ok || wait < 20 || summary["attemptCount"] != int64(3) || summary["outcome"] != "success" ||
		summary["protocolTerminalOutcome"] != "success" || summary["failurePhase"] != nil ||
		summary["firstOutputMs"] != int64(50) || summary["downstreamFirstWriteMs"] != int64(55) ||
		summary["downstreamWriteMs"] != int64(5) || summary["downstreamMaxWriteMs"] != int64(4) {
		t.Fatalf("unexpected retry summary: %#v", summary)
	}
}

func TestChainObservationPermitLostAfterCommit(t *testing.T) {
	summary := observedGatewaySummary(t, "/v1/chat/completions", func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
		req.Observer.OutboundStarted()
		w.WriteHeader(http.StatusOK)
		recordFinalGatewayResponse(req, 200, gatewayresponse.UpstreamResponseHandlingResult{
			GatewayLocalFailure: true, ErrorCode: gatewaydispatch.KeyModelPermitLostCode,
		}, &gatewayresponse.StreamObservation{
			FirstOutputMs: new(int64(40)), DownstreamFirstWriteMs: new(int64(43)),
			DownstreamWriteMs: 8, DownstreamMaxWriteMs: 5,
		})
		req.Observer.OutboundFinished()
		(&gatewayresponse.Sink{}).RecordGatewayFailureWithoutResponse(gatewaypreauth.FailureResponseInput{
			Req: req, Res: w, StatusCode: http.StatusServiceUnavailable, AuditCapture: &chainLockHoldAudit{},
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf("unavailable", "service_unavailable"),
			Audit:           gatewaypreauth.FailureAudit{ErrorPhase: "dispatch", ErrorCode: gatewaydispatch.KeyModelPermitLostCode},
		})
	})
	if summary["outcome"] != "unexpected_failure" || summary["failurePhase"] != "dispatch" ||
		summary["protocolTerminalOutcome"] != "unknown" || summary["closeReason"] != "known_failure" ||
		summary["attemptCount"] != int64(1) || summary["retryWaitMs"] != nil || summary["statusCode"] != 200 ||
		summary["firstOutputMs"] != int64(40) || summary["downstreamFirstWriteMs"] != int64(43) ||
		summary["downstreamWriteMs"] != int64(8) || summary["downstreamMaxWriteMs"] != int64(5) {
		t.Fatalf("unexpected permit loss summary: %#v", summary)
	}
}

func TestChainObservationStreamTerminalAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name, terminal, outcome string
		status                  int
		cancel, interrupted     bool
		result                  gatewayresponse.UpstreamResponseHandlingResult
	}{
		{"before_commit_failure", "success", "unexpected_failure", 503, false, false,
			gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, GatewayLocalFailure: true}},
		{"cancel_after_terminal", "success", "success", 200, true, false,
			gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, GatewayLocalFailure: true, ErrorCode: "downstream_connection_closed"}},
		{"cancel_without_terminal", "", "aborted", 200, true, false,
			gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true}},
		{"error_without_terminal", "", "unexpected_failure", 200, false, true,
			gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			summary := observedGatewayRequestSummary(t, request, func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
				w.WriteHeader(tc.status)
				if tc.cancel {
					cancel()
				}
				recordFinalGatewayResponse(req, tc.status, tc.result, &gatewayresponse.StreamObservation{
					ProtocolTerminalOutcome: tc.terminal, Interrupted: tc.interrupted,
				})
			})
			wantTerminal := tc.terminal
			if wantTerminal == "" {
				wantTerminal = "unknown"
			}
			if summary["outcome"] != tc.outcome || summary["protocolTerminalOutcome"] != wantTerminal ||
				summary["statusCode"] != tc.status || (summary["failurePhase"] == "stream") != (tc.outcome == "unexpected_failure") {
				t.Fatalf("unexpected stream summary: %#v", summary)
			}
		})
	}
}

func TestChainObservationDispatchFailureAfterHeartbeat(t *testing.T) {
	for _, handoff := range []bool{false, true} {
		t.Run(map[bool]string{false: "render", true: "handoff"}[handoff], func(t *testing.T) {
			summary := observedGatewaySummary(t, "/v1/responses", func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				input := gatewaypreauth.FailureResponseInput{
					Req: req, Res: w, StatusCode: http.StatusServiceUnavailable, AuditCapture: &chainLockHoldAudit{},
					ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf("unavailable", "service_unavailable"),
					Audit:           gatewaypreauth.FailureAudit{ErrorPhase: "dispatch"},
				}
				sink := &gatewayresponse.Sink{}
				if handoff {
					sink.RecordGatewayFailureWithoutResponse(input)
				} else {
					sink.SendGatewayFailureResponse(input)
				}
			})
			if summary["statusCode"] != 200 || summary["outcome"] != "unexpected_failure" ||
				summary["protocolTerminalOutcome"] != "unknown" || summary["closeReason"] != "known_failure" ||
				summary["failurePhase"] != "dispatch" || summary["downstreamFirstWriteMs"] != nil || summary["retryWaitMs"] != nil {
				t.Fatalf("unexpected failure summary: %#v", summary)
			}
		})
	}
}

func TestChainObservationBufferedResponsesFailure(t *testing.T) {
	summary := observedGatewaySummary(t, "/v1/responses", func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
		w.WriteHeader(http.StatusBadGateway)
		recordFinalGatewayResponse(req, w.StatusCode(), gatewayresponse.UpstreamResponseHandlingResult{
			AlreadyFinalized: true, ErrorCode: "upstream_protocol_failure",
		}, nil)
	})
	if summary["statusCode"] != 502 || summary["protocolTerminalOutcome"] != "failure" ||
		summary["outcome"] != "unexpected_failure" || summary["failurePhase"] != "protocol" {
		t.Fatalf("unexpected buffered failure summary: %#v", summary)
	}
}

func TestChainObservationNonReplayableResponse(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, terminal string
		result                  gatewayresponse.UpstreamResponseHandlingResult
	}{
		{"validated", "success", "success", gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true}},
		{"finalized", "success", "success", gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, ProtocolValidatedSuccess: true}},
		{"opaque", "success", "unknown", gatewayresponse.UpstreamResponseHandlingResult{}},
		{"error_payload", "unexpected_failure", "failure", gatewayresponse.UpstreamResponseHandlingResult{PassthroughUpstreamFailure: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := observedGatewaySummary(t, "/v1/images/generations", func(req *gatewaypreauth.GatewayRequest, w *gatewaypreauth.TrackingWriter) {
				req.Observer.OutboundStarted()
				w.WriteHeader(200)
				recordFinalGatewayResponse(req, 200, tc.result, nil)
				req.Observer.OutboundFinished()
			})
			if summary["outcome"] != tc.outcome || summary["protocolTerminalOutcome"] != tc.terminal ||
				summary["attemptCount"] != int64(1) || summary["retryWaitMs"] != nil || summary["firstOutputMs"] != nil {
				t.Fatalf("unexpected media summary: %#v", summary)
			}
		})
	}
}
