package kernel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestGatewayOutcomeMiddleware(t *testing.T) {
	success := GatewayOutcome{Stream: true, ProtocolTerminalOutcome: "success"}
	failure := GatewayOutcome{Stream: true, ProtocolTerminalOutcome: "failure", FailurePhase: "stream"}
	for _, tc := range []struct {
		name                             string
		status                           int
		cancel                           bool
		facts                            []GatewayOutcome
		outcome, protocol, phase, reason string
	}{
		{"success then close", 200, true, []GatewayOutcome{success}, "success", "success", "", ""},
		{"failure then close", 200, true, []GatewayOutcome{failure}, "unexpected_failure", "failure", "stream", ""},
		{"failure overrides success", 200, false, []GatewayOutcome{success, failure, success}, "unexpected_failure", "failure", "stream", ""},
		{"heartbeat then exhausted", 200, false, []GatewayOutcome{{Stream: true, FailurePhase: "dispatch"}}, "unexpected_failure", "unknown", "dispatch", "known_failure"},
		{"expected upstream rejection", 400, false, []GatewayOutcome{{FailurePhase: "upstream", FailureOutcome: "expected_failure"}}, "expected_failure", "unknown", "upstream", "known_failure"},
		{"missing terminal", 200, false, []GatewayOutcome{{Stream: true}}, "unknown", "unknown", "", "stream_terminal_unknown"},
		{"unsettled close", 200, true, []GatewayOutcome{{Stream: true}}, "aborted", "unknown", "", "request_canceled"},
		{"ordinary completion", 200, false, nil, "success", "unknown", "", "http_completed"},
		{"ordinary failure", 503, false, nil, "unexpected_failure", "unknown", "", "http_completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, metrics := &recordingSink{}, &fakeMetrics{}
			resetObservability(t, sink, metrics.hooks())
			r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			handler := RequestContextMiddleware(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				if tc.name == "heartbeat then exhausted" {
					_, _ = w.Write([]byte(": keepalive\n\n"))
					w.(http.Flusher).Flush()
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				for _, fact := range tc.facts {
					Context(r).RecordGatewayOutcome(fact)
				}
				if tc.cancel {
					cancel()
				}
			}))
			handler.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
			summaries := sink.byEvent("gateway.request.timing_summary")
			if len(summaries) != 1 {
				t.Fatalf("summary count = %d", len(summaries))
			}
			f := summaries[0].fields
			phase, _ := f["failurePhase"].(string)
			reason, _ := f["closeReason"].(string)
			if f["statusCode"] != tc.status || f["outcome"] != tc.outcome || f["protocolTerminalOutcome"] != tc.protocol || phase != tc.phase || reason != tc.reason {
				t.Fatalf("unexpected summary: %v", f)
			}
			for _, key := range []string{"firstOutputMs", "downstreamFirstWriteMs", "retryWaitMs"} {
				if _, ok := f[key]; ok {
					t.Fatalf("unobserved %s present: %v", key, f)
				}
			}
			closed, completed := len(sink.byEvent("http_request_closed")), len(sink.byEvent("http_request_completed"))
			if closed+completed != 1 || (closed == 1) != (tc.outcome == "aborted") {
				t.Fatalf("closed=%d, completed=%d", closed, completed)
			}
			if len(metrics.finishes) != 1 || (tc.cancel && metrics.finishes[0] != "/v1/responses|aborted|2|none") {
				t.Fatalf("HTTP metrics: %v", metrics.finishes)
			}
		})
	}
}

func TestGatewayOutcomeSameTraceConcurrentRequests(t *testing.T) {
	sink := &recordingSink{}
	resetObservability(t, sink, nil)
	var ready, done sync.WaitGroup
	ready.Add(2)
	for i := range 2 {
		done.Go(func() {
			r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			r.Header.Set("X-Trace-Id", "shared-trace")
			handler := RequestContextMiddleware(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := Context(r)
				ctx.RecordRetryWait(int64(i))
				if i == 0 {
					first, write := int64(0), int64(19)
					ctx.RecordGatewayOutcome(GatewayOutcome{Stream: true, ProtocolTerminalOutcome: "success", FirstOutputMs: &first, DownstreamFirstWriteMs: &write, DownstreamWriteMs: 8, DownstreamMaxWriteMs: 6})
					first, write = 99, 99
				} else {
					ctx.RecordRetryWait(3)
					ctx.RecordGatewayOutcome(GatewayOutcome{FailurePhase: "local"})
				}
				ready.Done()
				ready.Wait()
				w.WriteHeader(http.StatusOK)
			}))
			handler.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
	done.Wait()
	summaries := sink.byEvent("gateway.request.timing_summary")
	if len(summaries) != 2 || summaries[0].fields["requestId"] == summaries[1].fields["requestId"] {
		t.Fatalf("request isolation: %v", summaries)
	}
	for _, summary := range summaries {
		f := summary.fields
		if f["traceId"] != "shared-trace" {
			t.Fatalf("trace: %v", f)
		}
		switch f["retryWaitMs"] {
		case int64(0):
			if f["outcome"] != "success" || f["firstOutputMs"] != int64(0) || f["downstreamFirstWriteMs"] != int64(19) || f["downstreamWriteMs"] != int64(8) || f["downstreamMaxWriteMs"] != int64(6) {
				t.Fatalf("stream timings: %v", f)
			}
		case int64(4):
			if f["failurePhase"] != "local" || f["firstOutputMs"] != nil || f["downstreamFirstWriteMs"] != nil || f["downstreamWriteMs"] != nil {
				t.Fatalf("unexpected stream evidence: %v", f)
			}
		default:
			t.Fatalf("retry wait: %v", f)
		}
	}
}

func TestGatewayOutcomeConcurrentFinish(t *testing.T) {
	sink, metrics := &recordingSink{}, &fakeMetrics{}
	resetObservability(t, sink, metrics.hooks())
	start := time.Now()
	ctx := &RequestContext{Path: "/v1/responses", metricHandle: "/v1/responses"}
	tracking := &statusTrackingWriter{ResponseWriter: httptest.NewRecorder()}
	tracking.WriteHeader(http.StatusOK)
	r := httptest.NewRequest(http.MethodPost, ctx.Path, nil)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			ctx.RecordRetryWait(1)
			if i == 0 {
				ctx.RecordGatewayOutcome(GatewayOutcome{ProtocolTerminalOutcome: "failure", FailurePhase: "stream"})
			} else {
				ctx.RecordGatewayOutcome(GatewayOutcome{ProtocolTerminalOutcome: "success"})
			}
		})
	}
	wg.Wait()
	wg.Go(func() { finishRequestObservability(ctx, tracking, r, start) })
	wg.Go(func() { finishRequestObservability(ctx, tracking, r.WithContext(canceledContext()), start) })
	wg.Wait()
	summaries := sink.byEvent("gateway.request.timing_summary")
	if len(metrics.finishes) != 1 || len(summaries) != 1 || summaries[0].fields["outcome"] != "unexpected_failure" || summaries[0].fields["retryWaitMs"] != int64(8) {
		t.Fatalf("metrics=%v summary=%v", metrics.finishes, summaries)
	}
}
