package gatewaydispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	circuitruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/circuit_runtime"
	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
)

type fakeGate struct {
	admitted          bool
	decision          keymodelruntime.ForegroundDecision
	released, unknown int
}

func (f *fakeGate) AdmitForeground(context.Context, keymodelruntime.Capability, string) (keymodelruntime.ForegroundDecision, keymodelruntime.ForegroundPermit, uint64, error) {
	if f.decision != "" {
		return f.decision, keymodelruntime.ForegroundPermit{}, 0, nil
	}
	if !f.admitted {
		return keymodelruntime.ForegroundBlocked, keymodelruntime.ForegroundPermit{}, 0, nil
	}
	return keymodelruntime.ForegroundAdmitted, keymodelruntime.ForegroundPermit{CapabilityHash: "hash", AttemptID: "attempt"}, 0, nil
}
func (f *fakeGate) ReleaseForeground(context.Context, keymodelruntime.ForegroundPermit) (bool, error) {
	f.released++
	return true, nil
}
func (f *fakeGate) RenewForeground(context.Context, keymodelruntime.ForegroundPermit) (keymodelruntime.ForegroundPermit, bool, error) {
	return keymodelruntime.ForegroundPermit{CapabilityHash: "hash", AttemptID: "attempt"}, true, nil
}
func (f *fakeGate) RecordFailureIntent(context.Context, keymodelruntime.FailureIntent) (keymodelruntime.MutationStatus, keymodelruntime.State, error) {
	f.unknown++
	return keymodelruntime.StatusApplied, keymodelruntime.State{}, nil
}

type fakeClient struct {
	response *http.Response
	err      error
}

func (f fakeClient) Do(*http.Request) (*http.Response, error) { return f.response, f.err }

type fakeCircuitAttempt struct {
	framing, transport, unknown int
}

func (f *fakeCircuitAttempt) ReportFramingComplete(context.Context) error { f.framing++; return nil }
func (f *fakeCircuitAttempt) ReportTransportFailure(context.Context, error) error {
	f.transport++
	return nil
}
func (f *fakeCircuitAttempt) ReportUnknown(context.Context) error { f.unknown++; return nil }

type fakeCircuitGate struct {
	decision AccountCircuitDecision
	attempt  *fakeCircuitAttempt
}

func (f *fakeCircuitGate) Prepare(context.Context, AccountCircuitInput) (AccountCircuitDecision, AccountCircuitAttempt, error) {
	if f.decision == "" {
		f.decision = AccountCircuitDispatchable
	}
	if f.attempt == nil {
		f.attempt = &fakeCircuitAttempt{}
	}
	return f.decision, f.attempt, nil
}

func dispatchCapability() keymodelruntime.Capability {
	return keymodelruntime.Capability{CredentialSourceAccountID: "a", KeyFingerprint: "k", ClientModel: "m", ClientEndpointFamily: "chat_completions", FinalUpstreamModel: "m", UpstreamEndpointMode: "chat_json", DispatchRevision: 1}
}

func TestDispatchAdmitsAndReleasesBody(t *testing.T) {
	gate := &fakeGate{admitted: true}
	d := Dispatcher{Client: fakeClient{response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}}, KeyModel: gate}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt"})
	if err != nil {
		t.Fatal(err)
	}
	// Ownership transfers to the caller on success: Dispatch must not release
	// the permit before the caller consumes the body and settles the attempt.
	if gate.released != 0 {
		t.Fatalf("success path released permit before caller settlement: released=%d", gate.released)
	}
	if _, err := ReadBody(result.Response, 1024); err != nil {
		t.Fatal(err)
	}
	if err := result.CompleteSuccess(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gate.released != 1 {
		t.Fatalf("released=%d", gate.released)
	}
}

func TestDispatchUsesPerRequestClientOverride(t *testing.T) {
	gate := &fakeGate{admitted: true}
	defaultClient := &countingClient{response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("default"))}}
	targetClient := &countingClient{response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("target"))}}
	d := Dispatcher{Client: defaultClient, KeyModel: gate}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{HTTP: req, Client: targetClient, Capability: dispatchCapability(), AttemptID: "attempt"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Response == nil || defaultClient.calls != 0 || targetClient.calls != 1 {
		t.Fatalf("per-request client was not selected: default=%d target=%d", defaultClient.calls, targetClient.calls)
	}
	if err := result.CloseResponse(); err != nil {
		t.Fatal(err)
	}
}

type countingClient struct {
	response *http.Response
	calls    int
}

func (c *countingClient) Do(*http.Request) (*http.Response, error) {
	c.calls++
	return c.response, nil
}

func TestDispatchTransportReportsUnknown(t *testing.T) {
	gate := &fakeGate{admitted: true}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	_, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt"})
	if err == nil || gate.unknown != 1 {
		t.Fatalf("err=%v unknown=%d", err, gate.unknown)
	}
	_ = time.Now()
}

func TestDispatchCircuitLifecycle(t *testing.T) {
	gate := &fakeGate{admitted: true}
	circuit := &fakeCircuitGate{}
	d := Dispatcher{Client: fakeClient{response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}}, KeyModel: gate, Circuit: circuit}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{
		HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt",
		AccountCircuit: &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := result.ReportFramingComplete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if circuit.attempt.framing != 1 || circuit.attempt.transport != 0 || circuit.attempt.unknown != 0 {
		t.Fatalf("circuit=%+v", circuit.attempt)
	}
}

func TestDispatchTransportFailureSettlesCircuit(t *testing.T) {
	gate := &fakeGate{admitted: true}
	circuit := &fakeCircuitGate{}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate, Circuit: circuit}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	_, err := d.Dispatch(context.Background(), Request{
		HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt",
		AccountCircuit: &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence"},
	})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if circuit.attempt.transport != 1 || circuit.attempt.unknown != 0 {
		t.Fatalf("circuit=%+v", circuit.attempt)
	}
}

// BUG-0262：诊断（模型检测）请求的传输失败按中性结算，不得 Suspect 被测
// 账户——否则探针第一次超时触发熔断，挡死自己的 10/20/30s 重试预算。
// 同时不得记录 key-model FailureIntent（Attempt.Unknown 的实际行为），否则
// key-model 运行态被推离 CLOSED，后续 attempt 的准入同样被 blocked。
func TestDispatchDiagnosticTransportFailureSettlesUnknown(t *testing.T) {
	gate := &fakeGate{admitted: true}
	circuit := &fakeCircuitGate{}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate, Circuit: circuit}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	_, err := d.Dispatch(context.Background(), Request{
		HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt",
		AccountCircuit: &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence", Diagnostic: true},
	})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if circuit.attempt.transport != 0 || circuit.attempt.unknown != 1 {
		t.Fatalf("diagnostic request must settle circuit unknown, circuit=%+v", circuit.attempt)
	}
	if gate.unknown != 0 {
		t.Fatalf("diagnostic request must not record key-model failure intent, unknown=%d", gate.unknown)
	}
	// 中性结算必须释放 permit：否则超时的诊断请求持续占用前台许可位，后续
	// 重试会被自己的许可挤成 busy（BUG-0380 发生时上限为 2，两次超时即占满）。
	if gate.released != 1 {
		t.Fatalf("diagnostic transport error must release the foreground permit, released=%d", gate.released)
	}
}

func TestDispatchDiagnosticNilBodyReleasesWithoutFailureIntent(t *testing.T) {
	gate := &fakeGate{admitted: true}
	circuit := &fakeCircuitGate{}
	d := Dispatcher{Client: fakeClient{response: &http.Response{StatusCode: http.StatusOK}}, KeyModel: gate, Circuit: circuit}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{
		HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt",
		AccountCircuit: &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence", Diagnostic: true},
	})
	if err == nil || !strings.Contains(err.Error(), "response/body is missing") {
		t.Fatalf("nil body error=%v", err)
	}
	if circuit.attempt.unknown != 1 || circuit.attempt.transport != 0 {
		t.Fatalf("diagnostic nil body must settle circuit unknown: %+v", circuit.attempt)
	}
	if gate.unknown != 0 || gate.released != 1 {
		t.Fatalf("diagnostic nil body must release without failure intent: %+v", gate)
	}
	// The returned attempt is settled; callers cannot double-consume the permit.
	if result.Attempt == nil || result.Attempt.Unknown(context.Background(), time.Now(), "attempt") != ErrAttemptSettled {
		t.Fatalf("error result must carry a settled attempt: %+v", result.Attempt)
	}
}

func TestDispatchBusyAndBlockedAreDistinct(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	for _, test := range []struct {
		name     string
		decision keymodelruntime.ForegroundDecision
		want     error
	}{
		{name: "busy", decision: keymodelruntime.ForegroundBusy, want: ErrAttemptBusy},
		{name: "blocked", decision: keymodelruntime.ForegroundBlocked, want: ErrAttemptBlocked},
	} {
		t.Run(test.name, func(t *testing.T) {
			gate := &fakeGate{decision: test.decision}
			d := Dispatcher{Client: fakeClient{}, KeyModel: gate}
			if _, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt"}); !errors.Is(err, test.want) {
				t.Fatalf("decision %s err=%v, want %v", test.decision, err, test.want)
			}
			if gate.released != 0 || gate.unknown != 0 {
				t.Fatalf("rejected admission must not mutate key-model state: %+v", gate)
			}
		})
	}
}

// capacityGate models the Redis admit/release/idempotent-failure semantics:
// a foreground permit occupies one slot until ReleaseForeground or a
// RecordFailureIntent succeeds. It makes the leak observable without Redis.
type capacityGate struct {
	active   int
	limit    int
	released int
	unknown  int
}

func (g *capacityGate) AdmitForeground(context.Context, keymodelruntime.Capability, string) (keymodelruntime.ForegroundDecision, keymodelruntime.ForegroundPermit, uint64, error) {
	if g.active >= g.limit {
		return keymodelruntime.ForegroundBusy, keymodelruntime.ForegroundPermit{}, 0, nil
	}
	g.active++
	return keymodelruntime.ForegroundAdmitted, keymodelruntime.ForegroundPermit{CapabilityHash: "hash"}, 0, nil
}
func (g *capacityGate) ReleaseForeground(context.Context, keymodelruntime.ForegroundPermit) (bool, error) {
	if g.active > 0 {
		g.active--
	}
	g.released++
	return true, nil
}
func (g *capacityGate) RenewForeground(context.Context, keymodelruntime.ForegroundPermit) (keymodelruntime.ForegroundPermit, bool, error) {
	return keymodelruntime.ForegroundPermit{CapabilityHash: "hash"}, true, nil
}
func (g *capacityGate) RecordFailureIntent(context.Context, keymodelruntime.FailureIntent) (keymodelruntime.MutationStatus, keymodelruntime.State, error) {
	if g.active > 0 {
		g.active--
	}
	g.unknown++
	return keymodelruntime.StatusApplied, keymodelruntime.State{}, nil
}

// Two timed-out diagnostic attempts must not leak foreground permits and
// block the third (successful) retry. The fake gate keeps the limit production
// had when BUG-0380 was filed (2; raised to 4 by T347 on 2026-12-14): before
// the fix the first two errors left active=2 and this dispatch returned
// ErrAttemptBusy.
func TestDispatchDiagnosticTimeoutsDoNotExhaustForegroundCapacity(t *testing.T) {
	gate := &capacityGate{limit: 2}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate}
	diagnostic := &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence", Diagnostic: true}
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
		if _, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: fmt.Sprintf("attempt-%d", i), AccountCircuit: diagnostic}); err == nil {
			t.Fatalf("attempt %d must fail on transport", i)
		}
	}
	if gate.active != 0 {
		t.Fatalf("timed-out diagnostic attempts leaked permits: active=%d", gate.active)
	}
	d.Client = fakeClient{response: &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt-success", AccountCircuit: diagnostic})
	if err != nil {
		t.Fatalf("third attempt must be admitted after two failures: %v", err)
	}
	if gate.active != 1 {
		t.Fatalf("successful attempt must hold exactly one permit: active=%d", gate.active)
	}
	if err := result.CloseResponse(); err != nil {
		t.Fatal(err)
	}
	if gate.active != 0 || gate.released != 3 {
		t.Fatalf("settlement mismatch: active=%d released=%d", gate.active, gate.released)
	}
}

type intentFailGate struct {
	fakeGate
}

func (g *intentFailGate) RecordFailureIntent(context.Context, keymodelruntime.FailureIntent) (keymodelruntime.MutationStatus, keymodelruntime.State, error) {
	g.unknown++
	return "", keymodelruntime.State{}, errors.New("intent boom")
}

func TestAttemptUnknownFallsBackToReleaseWhenIntentFails(t *testing.T) {
	gate := &intentFailGate{fakeGate: fakeGate{admitted: true}}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	result, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt"})
	if err == nil || !strings.Contains(err.Error(), "gateway upstream transport: timeout") {
		t.Fatalf("original transport error must survive: %v", err)
	}
	if !strings.Contains(err.Error(), "intent boom") {
		t.Fatalf("failure intent error must stay visible: %v", err)
	}
	if gate.released != 1 || gate.unknown != 1 {
		t.Fatalf("failed intent must fall back to release: %+v", gate)
	}
	if result.Attempt == nil || result.Attempt.Unknown(context.Background(), time.Now(), "attempt") != ErrAttemptSettled {
		t.Fatalf("attempt must be settled after fallback release: %+v", result.Attempt)
	}
}

func TestDispatchReleaseFailureDoesNotMaskTransportError(t *testing.T) {
	gate := &wkErrReleaseGate{}
	d := Dispatcher{Client: fakeClient{err: errors.New("timeout")}, KeyModel: gate}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	_, err := d.Dispatch(context.Background(), Request{
		HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt",
		AccountCircuit: &AccountCircuitInput{AccountID: "a", RequestLane: "text", Model: "m", DispatchRevision: 1, ConfirmationLeaseDuration: time.Minute, ConfirmationEligible: true, FailureEvidenceKey: "evidence", Diagnostic: true},
	})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !strings.Contains(err.Error(), "gateway upstream transport: timeout") {
		t.Fatalf("primary transport error was masked: %v", err)
	}
	if !strings.Contains(err.Error(), "release boom") {
		t.Fatalf("release error must be preserved in the joined error: %v", err)
	}
}

func TestDispatchCircuitBlockPreventsKeyModelAdmission(t *testing.T) {
	gate := &fakeGate{admitted: true}
	circuit := &fakeCircuitGate{decision: AccountCircuitBlocked}
	d := Dispatcher{Client: fakeClient{}, KeyModel: gate, Circuit: circuit}
	req, _ := http.NewRequest(http.MethodGet, "https://example.test", nil)
	_, err := d.Dispatch(context.Background(), Request{HTTP: req, Capability: dispatchCapability(), AttemptID: "attempt", AccountCircuit: &AccountCircuitInput{AccountID: "a"}})
	if !errors.Is(err, ErrAccountCircuitBlocked) {
		t.Fatalf("err=%v", err)
	}
	if gate.unknown != 0 || gate.released != 0 {
		t.Fatalf("key model gate unexpectedly mutated: %+v", gate)
	}
}

func TestRuntimeCircuitAttemptUnknownWithoutLeaseIsNeutral(t *testing.T) {
	attempt := &runtimeCircuitAttempt{}
	if err := attempt.ReportUnknown(context.Background()); err != nil {
		t.Fatalf("report unknown: %v", err)
	}
	if !attempt.settled {
		t.Fatal("unknown lifecycle must settle the local attempt")
	}
}

func TestSuspectCircuitRequiresConfirmationEligibleRequest(t *testing.T) {
	suspect := circuitruntime.GatewayAccountCircuitState{Phase: circuitruntime.GatewayAccountCircuitPhaseSuspect}
	if !circuitConfirmationIneligible(suspect, AccountCircuitInput{}) {
		t.Fatal("ineligible request must not acquire a suspect confirmation lease")
	}
	if circuitConfirmationIneligible(suspect, AccountCircuitInput{ConfirmationEligible: true}) {
		t.Fatal("qualified request must remain eligible for a suspect confirmation lease")
	}
	if circuitConfirmationIneligible(circuitruntime.GatewayAccountCircuitState{Phase: circuitruntime.GatewayAccountCircuitPhaseClosed}, AccountCircuitInput{}) {
		t.Fatal("closed circuit must not require a confirmation qualification")
	}
}
