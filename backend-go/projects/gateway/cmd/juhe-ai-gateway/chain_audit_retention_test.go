package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/auditlog"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// 只替换持久层，捕获、投递预算、后台转换及两次写入走真实生产路径。
type auditRetentionSink struct {
	auditlog.Store
	persisted chan auditlog.AuditLogInput
	mirrored  chan auditlog.AuditLogInput
	release   chan struct{}
}

func (s *auditRetentionSink) Persist(_ context.Context, _ auditlog.OwnerLease, input auditlog.AuditLogInput) (auditlog.PersistResult, error) {
	s.persisted <- input
	<-s.release
	return auditlog.PersistResult{}, nil
}

func (s *auditRetentionSink) AppendHotSearch(_ context.Context, _ auditlog.OwnerLease, inputs []auditlog.AuditLogInput) (int, error) {
	s.mirrored <- inputs[0]
	return len(inputs), nil
}

func TestAuditDeferredRetentionBeforePersistAndMirror(t *testing.T) {
	for _, tc := range []struct {
		name  string
		retry bool
		limit int
	}{{"sampled", false, 11}, {"retry", true, 5}} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &auditRetentionSink{persisted: make(chan auditlog.AuditLogInput, 1), mirrored: make(chan auditlog.AuditLogInput, 1), release: make(chan struct{})}
			producer := auditlog.NewProducer(sink, auditlog.StaticLease(auditlog.OwnerLease{}), auditlog.Config{}, nil)
			settings := gatewayusage.AuditLogSettings{
				Enabled: true, FullBodyCaptureEnabled: true, SuccessSampleRate: 1,
				SuccessFullBodyLimitBytes: 11, ProblemFullBodyLimitBytes: 5,
			}
			if tc.retry {
				settings.SuccessSampleRate = 0
			}
			raw := bytes.Repeat([]byte("x"), gatewayusage.AuditInlineSha256MaxBytes+1)
			copy(raw[len(raw)/2:], "MIDDLE")
			atLimit := bytes.Repeat([]byte("a"), tc.limit)
			capture := gatewayusage.NewAuditCaptureContext(gatewayusage.AuditCaptureInput{
				TraceID: tc.name, TrafficSource: gatewayusage.TrafficSourceGateway,
				Settings:   gatewayusage.FixedAuditLogSettingsSource{Settings: settings},
				Dispatcher: auditUsageDispatcher{producer: producer}, OffloadPayloadRetention: true,
				RawBody: raw, RequestHeaders: map[string]any{"content-type": "text/plain"},
			})
			if !(chainResponseAuditCapture{capture: capture}).ShouldBufferResponseBody() {
				t.Fatal("response buffer depends on audit sample")
			}
			if tc.retry {
				capture.RecordFailedDispatchAttempt(gatewayusage.RecordFailedDispatchAttemptInput{ErrorCode: "retry"})
			}
			id := capture.StartAttempt(gatewayusage.StartAttemptInput{HasBody: true, Body: atLimit})
			capture.CompleteAttempt(id, gatewayusage.CompleteAttemptInput{Success: true})
			capture.Finalize(gatewayusage.FinalizeAuditInput{Outcome: gatewayusage.AuditOutcomeSuccess, Success: true})
			select {
			case persisted := <-sink.persisted:
				resident := producer.QueueBytes()
				close(sink.release)
				if resident < int64(len(raw)) {
					t.Fatalf("queue charged %d, raw body alone is %d", resident, len(raw))
				}
				checkAuditRetention(t, persisted, raw, atLimit)
			case <-time.After(5 * time.Second):
				close(sink.release)
				t.Fatal("persist timeout")
			}
			select {
			case mirrored := <-sink.mirrored:
				checkAuditRetention(t, mirrored, raw, atLimit)
			case <-time.After(5 * time.Second):
				t.Fatal("hot search append timeout")
			}
		})
	}
}

func checkAuditRetention(t *testing.T, got auditlog.AuditLogInput, raw, atLimit []byte) {
	t.Helper()
	if len(got.Payloads) != 2 || !bytes.Equal(got.Payloads[1].Body.Bytes, atLimit) {
		t.Fatalf("expected original upstream request at limit %d, got %d payloads", len(atLimit), len(got.Payloads))
	}
	p := got.Payloads[0]
	if p.CaptureStatus != auditlog.PayloadCaptureSummaryOnly || p.RawBodySizeBytes == nil || *p.RawBodySizeBytes != int64(len(raw)) ||
		p.BodySHA256 != gatewayusage.BodySha256Hex(raw) || bytes.Contains(p.Body.Bytes, []byte("MIDDLE")) {
		t.Fatalf("invalid client summary status=%q size=%d", p.CaptureStatus, len(p.Body.Bytes))
	}
	var summary struct {
		OriginalContentType    string
		HeadBase64, TailBase64 []byte
		FullBodyLimitBytes     int
	}
	if err := json.Unmarshal(p.Body.Bytes, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.OriginalContentType != "text/plain" || summary.FullBodyLimitBytes != len(atLimit) ||
		!bytes.Equal(summary.HeadBase64, raw[:(len(atLimit)+1)/2]) || !bytes.Equal(summary.TailBase64, raw[len(raw)-len(atLimit)/2:]) {
		t.Fatalf("summary = %+v", summary)
	}
}
