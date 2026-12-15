package gatewaydispatch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
)

type t384EvidenceDispatcher struct{ *fakeFailureDispatcher }

func (d *t384EvidenceDispatcher) HandleFailedUpstreamResponse(_ context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	input.RecordBodyTransportFailure(io.ErrUnexpectedEOF)
	return FailedUpstreamResponseResult{Action: FailedResponseActionSkipAccount, LastAttempt: &UpstreamAttempt{Status: input.Response.Status(), HasStatus: true}}, nil
}

func TestT384BodyEvidenceSettlementGates(t *testing.T) {
	cases := []struct {
		name, lane, traffic string
		canceled            bool
		pending, bucket     int
	}{
		{"text", "text", "gateway", false, 1, 1},
		{"media", "image", "gateway", false, 0, 1},
		{"diagnostic", "text", "manual_account_test", false, 0, 0},
		{"cancel", "text", "gateway", true, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newAttemptErrorHarness(t)
			h.engine.FailureDispatcher = &t384EvidenceDispatcher{h.engine.FailureDispatcher.(*fakeFailureDispatcher)}
			health := fakeProxyHealthOf(t, h)
			h.input.settings.SameAccountRetryFastFailMaxMs = 0
			h.input.requestLane = tc.lane
			h.input.usageContext.TrafficSource = tc.traffic
			var failures []gatewayclientip.AccountFailure
			h.input.args.RememberUpstreamAttemptFailure = func(_ string, f gatewayclientip.AccountFailure) { failures = append(failures, f) }
			signal := context.Background()
			if tc.canceled {
				c, cancel := context.WithCancel(signal)
				cancel()
				signal = c
			}
			response := gatewayupstream.NewGatewayUpstreamResponseForTransform(http.StatusBadGateway, http.Header{}, io.NopCloser(strings.NewReader("x")))
			keep := false
			var result *UpstreamDispatchResult
			attempt := 1
			account := testAccounts("a-1")[0]
			loop := upstreamAttemptLoopContext{in: h.input, account: account, upstreamUrls: []string{"https://upstream.example"}, usageContext: h.input.usageContext, auditCapture: h.input.auditCapture, signal: signal, concurrencySlot: &ConcurrencySlot{Acquired: true}, keepConcurrencySlotRef: &keep, resultRef: &result}
			rc := upstreamAttemptResponseContext{loop: &loop, account: account, response: response, upstreamURL: "https://upstream.example", attemptIndex: &attempt, attemptStartedAt: gatewayupstream.NowMs(), auditAttemptID: "t384", hotQualityAttempt: &hotQualityAttemptHandle{}}
			kind, stop, err := h.engine.handleUpstreamAttemptResponse(context.Background(), rc)
			if err != nil || kind != responseKindContinue || stop != responseStopSkipAccount {
				t.Fatalf("response: kind=%v result=%+v err=%v", kind, result, err)
			}
			if len(failures) != tc.pending || len(health.recordedUpstreamFailures) != tc.bucket {
				t.Fatalf("pending=%v bucket=%v", failures, health.recordedUpstreamFailures)
			}
			if len(failures) > 0 && (failures[0].StatusCode == nil || *failures[0].StatusCode != 502 || failures[0].ErrorPhase != "upstream_response") {
				t.Fatalf("failure facts=%+v", failures[0])
			}
		})
	}
}

type t385ErrorHealth struct{ *fakeProxyHealth }

func (h *t385ErrorHealth) RecordUpstreamFailureAsync(context.Context, AccountCandidate, string) error {
	return errors.New("secret-token=do-not-log")
}

func TestT385BucketWriteFailureWarnsWithoutChangingOutcome(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	h := newAttemptErrorHarness(t)
	h.engine.ProxyHealth = &t385ErrorHealth{&fakeProxyHealth{}}
	failure := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("connection reset")}}
	_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], failure, nil)
	if err != nil || kind != errorKindHandled || stop.kind != errorStopSkipAccount {
		t.Fatalf("kind=%v stop=%+v err=%v", kind, stop, err)
	}
	if !strings.Contains(log.String(), "gateway_upstream_bucket_failure_record_failed") || strings.Contains(log.String(), "secret-token") {
		t.Fatalf("warning missing or leaked secret: %s", log.String())
	}
}

type t384ReadAndSkipDispatcher struct{ *fakeFailureDispatcher }

func (d *t384ReadAndSkipDispatcher) HandleFailedUpstreamResponse(_ context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	_, err := io.ReadAll(input.Response.Body)
	_ = input.Response.Body.Close()
	if errors.Is(err, io.ErrUnexpectedEOF) {
		input.RecordBodyTransportFailure(err)
	}
	return FailedUpstreamResponseResult{Action: FailedResponseActionSkipAccount, LastAttempt: &UpstreamAttempt{AccountID: input.Account.ID, Status: input.Response.Status(), HasStatus: true}}, nil
}

func TestT384Short502ThenSwitchAccount(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(502)
		_, _ = w.Write([]byte("abc"))
	}))
	defer broken.Close()
	success := sequentialServer(t, 0, 502)
	engine, driver, dispatcher := newTestEngine(t)
	engine.FailureDispatcher = &t384ReadAndSkipDispatcher{dispatcher}
	health := engine.ProxyHealth.(*fakeProxyHealth)
	driver.urlByAccount = map[string][]string{"a-1": {broken.URL}, "a-2": {success.URL}}
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), testAccounts("a-1", "a-2"))
	args.Settings.TemporaryUnschedulableRetryAttempts = 0
	var failures []gatewayclientip.AccountFailure
	args.RememberUpstreamAttemptFailure = func(_ string, f gatewayclientip.AccountFailure) { failures = append(failures, f) }
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil || result.Account.ID != "a-2" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(failures) != 1 || failures[0].StatusCode == nil || *failures[0].StatusCode != 502 || len(health.recordedUpstreamFailures) != 1 {
		t.Fatalf("pending=%+v bucket=%+v", failures, health.recordedUpstreamFailures)
	}
	_ = result.Response.Body.Close()
}

func TestT384IntermediateShort502ThenSameAccountSuccessDoesNotSettle(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(502)
			_, _ = w.Write([]byte("abc"))
			return
		}
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer server.Close()
	engine, driver, dispatcher := newTestEngine(t)
	engine.FailureDispatcher = &t384ReadAndSkipDispatcher{dispatcher}
	health := engine.ProxyHealth.(*fakeProxyHealth)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}}
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), testAccounts("a-1"))
	args.Settings.TemporaryUnschedulableRetryAttempts = 1
	var failures []gatewayclientip.AccountFailure
	args.RememberUpstreamAttemptFailure = func(_ string, f gatewayclientip.AccountFailure) { failures = append(failures, f) }
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil || result.Account.ID != "a-1" || calls.Load() != 2 {
		t.Fatalf("calls=%d result=%+v err=%v", calls.Load(), result, err)
	}
	if len(failures) != 0 || len(health.recordedUpstreamFailures) != 0 {
		t.Fatalf("intermediate retry must not settle: pending=%+v bucket=%+v", failures, health.recordedUpstreamFailures)
	}
	_ = result.Response.Body.Close()
}
