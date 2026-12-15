package gatewayusage

import (
	"bytes"
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type t382AuditClock struct{ ms atomic.Int64 }

func (c *t382AuditClock) Now() time.Time { return time.UnixMilli(c.ms.Load()) }

type t382BlockingPricing struct {
	entered chan struct{}
	proceed chan struct{}
	calls   atomic.Int32
}

func (p *t382BlockingPricing) ResolvePricing(PricingCostInput) PricingFacts {
	p.calls.Add(1)
	close(p.entered)
	<-p.proceed
	return PricingFacts{PricingModel: "priced", PricingStatus: "exact"}
}

func TestT382AuditPrepareNoStateUntilCommit(t *testing.T) {
	clock := &t382AuditClock{}
	clock.ms.Store(1_800_000)
	pricing := &t382BlockingPricing{entered: make(chan struct{}), proceed: make(chan struct{})}
	capture := captureInput(nil, func(input *AuditCaptureInput) {
		input.Clock = clock
		input.SyncPricingAllowed = true
		input.Pricing = pricing
		input.Settings = FixedAuditLogSettingsSource{Settings: auditSettings(true, 1)}
	})
	t.Cleanup(capture.Cancel)
	beforeContext := capture.gatewayContextSnapshot()
	capture.mu.Lock()
	beforePayloads := len(capture.payloads)
	capture.mu.Unlock()
	body := bytes.Repeat([]byte("payload"), 1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan func() string, 1)
	go func() {
		ready <- capture.PrepareStartAttempt(ctx, StartAttemptInput{Account: testAccount(), AttemptIndex: 3, Method: "POST", UpstreamURL: "https://example.test", Headers: map[string]any{"content-type": "application/json"}, HasBody: true, Body: body})
	}()
	<-pricing.entered
	capture.mu.Lock()
	if len(capture.attempts) != 0 || len(capture.activeAttempts) != 0 || len(capture.payloads) != beforePayloads {
		t.Error("prepare mutated audit state while pricing")
	}
	capture.mu.Unlock()
	if got := capture.gatewayContextSnapshot(); got != beforeContext {
		t.Errorf("prepare changed context: %+v", got)
	}
	close(pricing.proceed)
	commit := <-ready
	capture.mu.Lock()
	if len(capture.attempts) != 0 || len(capture.activeAttempts) != 0 || len(capture.payloads) != beforePayloads {
		t.Error("prepare mutated audit state before commit")
	}
	capture.mu.Unlock()
	cancel() // 提交闭包不能依赖准备 context 的生命周期。
	clock.ms.Store(1_801_234)
	id := commit()
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if pricing.calls.Load() != 1 || len(capture.attempts) != 1 {
		t.Fatalf("pricing calls=%d attempts=%d", pricing.calls.Load(), len(capture.attempts))
	}
	state := capture.activeAttempts[id]
	if state == nil || state.StartedAtMs != 1_801_234 || state.Attempt.PricingModel != "priced" {
		t.Fatalf("state = %+v", state)
	}
	if state.RequestPayload.BodySha256 != sha256Hex(body) || !bytes.Equal(state.RequestPayload.Body, body) {
		t.Fatal("unsummarized request payload changed")
	}
	var found bool
	for _, payload := range capture.payloads {
		if payload.PartType == AuditPartUpstreamRequest {
			found = true
			if payload.AttemptTempID != id || payload.CaptureStatus != AuditCaptureSummaryOnly || payload.BodySha256 != sha256Hex(body) {
				t.Fatalf("captured request = %+v", payload)
			}
		}
	}
	if !found {
		t.Fatal("missing request payload")
	}
}

func TestT382AuditPreparedDiscardAndDisabled(t *testing.T) {
	capture := captureInput(nil, nil)
	t.Cleanup(capture.Cancel)
	prepare := capture.PrepareStartAttempt(context.Background(), StartAttemptInput{Account: testAccount(), AttemptIndex: 1})
	if prepare == nil {
		t.Fatal("nil commit")
	}
	capture.mu.Lock()
	if len(capture.attempts) != 0 || len(capture.activeAttempts) != 0 {
		t.Error("discarded preparation created attempt")
	}
	capture.mu.Unlock()
	disabled := NewAuditCaptureContext(AuditCaptureInput{})
	if got := disabled.PrepareStartAttempt(context.Background(), StartAttemptInput{})(); got != "" {
		t.Fatalf("disabled commit = %q", got)
	}
}

type t382ContextPricing struct {
	entered    chan struct{}
	contextual atomic.Int32
	legacy     atomic.Int32
}

func (p *t382ContextPricing) ResolvePricing(PricingCostInput) PricingFacts {
	p.legacy.Add(1)
	return PricingFacts{PricingModel: "legacy", PricingStatus: "exact"}
}
func (p *t382ContextPricing) ResolvePricingContext(ctx context.Context, _ PricingCostInput) PricingFacts {
	p.contextual.Add(1)
	close(p.entered)
	<-ctx.Done()
	return PricingFacts{PricingStatus: "catalog_error"}
}
func TestT382AuditPricingPreparationContext(t *testing.T) {
	pricing := &t382ContextPricing{entered: make(chan struct{})}
	capture := captureInput(nil, func(input *AuditCaptureInput) { input.Pricing = pricing; input.SyncPricingAllowed = true })
	t.Cleanup(capture.Cancel)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan func() string, 1)
	go func() {
		ready <- capture.PrepareStartAttempt(ctx, StartAttemptInput{Account: testAccount(), AttemptIndex: 1})
	}()
	<-pricing.entered
	cancel()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("pricing did not honor cancellation")
	}
	capture.mu.Lock()
	if len(capture.attempts) != 0 || len(capture.activeAttempts) != 0 {
		t.Error("cancelled preparation wrote audit state")
	}
	capture.mu.Unlock()
	id := capture.StartAttempt(StartAttemptInput{Account: testAccount(), AttemptIndex: 2})
	capture.mu.Lock()
	state := capture.activeAttempts[id]
	capture.mu.Unlock()
	if state == nil || state.Attempt.PricingModel != "legacy" || pricing.contextual.Load() != 1 || pricing.legacy.Load() != 1 {
		t.Fatalf("non-dispatch pricing changed: state=%+v contextual=%d legacy=%d", state, pricing.contextual.Load(), pricing.legacy.Load())
	}
}

func TestT382ClientProjectionAfterFailure(t *testing.T) {
	for _, entry := range []string{"complete", "dispatch"} {
		for _, commit := range []bool{false, true} {
			t.Run(entry+"/commit="+strconv.FormatBool(commit), func(t *testing.T) {
				body := bytes.Repeat([]byte("x"), 4096)
				dispatcher := &recordingAuditDispatcher{}
				capture := captureInput(dispatcher, func(input *AuditCaptureInput) { input.RawBody = body })
				t.Cleanup(capture.Cancel)
				first := capture.StartAttempt(StartAttemptInput{Account: testAccount(), AttemptIndex: 1})
				pending := capture.PrepareStartAttempt(context.Background(), StartAttemptInput{Account: testAccount(), AttemptIndex: 2, HasBody: true, Body: []byte("upstream")})
				if capture.preparedClientRequest != nil || len(capture.payloads) != 0 {
					t.Fatal("unsampled preparation retained client projection or payload")
				}
				if entry == "complete" {
					capture.CompleteAttempt(first, CompleteAttemptInput{Success: false})
				} else {
					capture.RecordFailedDispatchAttempt(RecordFailedDispatchAttemptInput{Account: testAccount()})
				}
				if capture.preparedClientRequest == nil || capture.clientRequestPayloadCaptured {
					t.Fatal("failure must prepare but not append client payload")
				}
				if commit {
					pending()
				}
				capture.Finalize(FinalizeAuditInput{Outcome: AuditOutcomeUpstreamFailed})
				logs := dispatcher.all()
				if len(logs) != 1 {
					t.Fatalf("logs = %d", len(logs))
				}
				clientIndex := 0
				if entry == "complete" {
					clientIndex = 1
				}
				if len(logs[0].Payloads) <= clientIndex || logs[0].Payloads[clientIndex].PartType != AuditPartClientRequest {
					t.Fatalf("payload order = %+v", logs[0].Payloads)
				}
				var clientCount int
				for _, payload := range logs[0].Payloads {
					if payload.PartType == AuditPartClientRequest {
						clientCount++
						if payload.BodySha256 != sha256Hex(body) || payload.CaptureStatus != AuditCaptureSummaryOnly {
							t.Fatalf("client payload = %+v", payload)
						}
					}
				}
				if clientCount != 1 {
					t.Fatalf("client payload count = %d", clientCount)
				}
			})
		}
	}
}

func TestT382ClientProjectionConcurrentFailureCommit(t *testing.T) {
	for i := 0; i < 20; i++ {
		body := bytes.Repeat([]byte("x"), 4096)
		dispatcher := &recordingAuditDispatcher{}
		capture := captureInput(dispatcher, func(input *AuditCaptureInput) { input.RawBody = body })
		first := capture.StartAttempt(StartAttemptInput{Account: testAccount(), AttemptIndex: 1})
		commit := capture.PrepareStartAttempt(context.Background(), StartAttemptInput{Account: testAccount(), AttemptIndex: 2})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); capture.CompleteAttempt(first, CompleteAttemptInput{Success: false}) }()
		go func() { defer wg.Done(); commit() }()
		wg.Wait()
		capture.Finalize(FinalizeAuditInput{Outcome: AuditOutcomeUpstreamFailed})
		logs := dispatcher.all()
		if len(logs) != 1 {
			t.Fatalf("logs = %d", len(logs))
		}
		count := 0
		for _, payload := range logs[0].Payloads {
			if payload.PartType == AuditPartClientRequest {
				count++
				if payload.BodySha256 != sha256Hex(body) {
					t.Fatal("client hash changed")
				}
			}
		}
		if count != 1 {
			t.Fatalf("client count = %d", count)
		}
	}
}

func TestT382ClientProjectionFailureOverflow(t *testing.T) {
	dispatcher := &recordingAuditDispatcher{}
	capture := captureInput(dispatcher, func(input *AuditCaptureInput) {
		input.RawBody = bytes.Repeat([]byte("x"), 4096)
		settings := auditSettings(true, 0)
		settings.ActiveCaptureMaxBytes = 1024
		input.Settings = FixedAuditLogSettingsSource{Settings: settings}
	})
	t.Cleanup(capture.Cancel)
	commit := capture.PrepareStartAttempt(context.Background(), StartAttemptInput{Account: testAccount()})
	capture.RecordFailedDispatchAttempt(RecordFailedDispatchAttemptInput{Account: testAccount()})
	if capture.preparedClientRequest != nil || capture.overflowed {
		t.Fatal("failure must not prepare or append an oversized client payload")
	}
	commit()
	capture.Finalize(FinalizeAuditInput{Outcome: AuditOutcomeUpstreamFailed})
	logs := dispatcher.all()
	if len(logs) != 1 || logs[0].CaptureStatus != string(AuditCaptureOverflow) || len(logs[0].Payloads) != 1 || logs[0].Payloads[0].CaptureStatus != AuditCaptureOverflow {
		t.Fatalf("overflow log = %+v", logs)
	}
}
