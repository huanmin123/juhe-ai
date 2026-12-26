package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/auditlog"
)

func fixedAuditSnapshot(rate float64, hotHours int) func() *auditlog.CaptureSettings {
	return func() *auditlog.CaptureSettings {
		return &auditlog.CaptureSettings{SuccessSampleRate: rate, SuccessHotRetentionHours: hotHours}
	}
}

type scriptedCaptureReader struct {
	read   func(context.Context) (auditlog.CaptureSettings, error)
	closed int
}

func (r *scriptedCaptureReader) ReadCaptureSettings(ctx context.Context, _ auditlog.Config) (auditlog.CaptureSettings, error) {
	return r.read(ctx)
}
func (r *scriptedCaptureReader) Close() error {
	r.closed++
	return nil
}

func TestAuditCaptureDisabledDoesNotRead(t *testing.T) {
	// 空目标只要触发查询就会报错。
	for _, cfg := range []runtimeConfig{{ChainEnabled: true}, {AuditLogEnabled: true}, {}} {
		if load, stop, err := composeAuditCaptureSettings(cfg, auditlog.Config{}); err != nil || load != nil || stop != nil {
			t.Fatalf("disabled audit capture started a reader: %v", err)
		}
	}
	if _, _, err := composeAuditCaptureSettings(runtimeConfig{ChainEnabled: true, AuditLogEnabled: true}, auditlog.Config{}); err == nil {
		t.Fatal("enabled audit capture did not perform the first read")
	}
}

func TestAuditCaptureRefreshFirstFailure(t *testing.T) {
	want := errors.New("read failed")
	reader := &scriptedCaptureReader{read: func(context.Context) (auditlog.CaptureSettings, error) {
		return auditlog.CaptureSettings{}, want
	}}
	load, stop, err := startAuditCaptureRefresh(reader, auditlog.Config{})
	if !errors.Is(err, want) || load != nil || stop != nil || reader.closed != 1 {
		t.Fatalf("failed startup: err=%v close=%d", err, reader.closed)
	}
}

func TestAuditCaptureRefreshLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		reader := &scriptedCaptureReader{read: func(ctx context.Context) (auditlog.CaptureSettings, error) {
			reads++
			switch reads {
			case 1:
				return auditlog.CaptureSettings{SuccessSampleRate: .05, SuccessRetentionDays: 3, ProblemRetentionDays: 7,
					SuccessHotRetentionHours: 1, SuccessPayloadMaxBytes: 10, ProblemPayloadMaxBytes: 20}, nil
			case 2:
				return auditlog.CaptureSettings{}, errors.New("refresh failed")
			case 3:
				return auditlog.CaptureSettings{ProblemRetentionDays: 9, SuccessPayloadMaxBytes: 30, ProblemPayloadMaxBytes: 40}, nil
			default:
				<-ctx.Done()
				return auditlog.CaptureSettings{}, ctx.Err()
			}
		}}
		load, stop, err := startAuditCaptureRefresh(reader, auditlog.Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		adapter := auditSettingsSourceAdapter{enabled: func() bool { return true }, snapshot: load}
		first := adapter.ReadAuditLogSettings()
		if !first.Enabled || !first.FullBodyCaptureEnabled || first.SuccessSampleRate != .05 || first.SuccessRetentionDays != 3 ||
			first.ProblemRetentionDays != 7 || first.SuccessHotRetentionHours != 1 || first.SkipSuccessfulAudit ||
			first.SuccessFullBodyLimitBytes != 10 || first.ProblemFullBodyLimitBytes != 20 {
			t.Fatal(first)
		}
		for range 10 {
			_ = adapter.ReadAuditLogSettings()
		}
		time.Sleep(59 * time.Second)
		synctest.Wait()
		if reads != 1 {
			t.Fatalf("unexpected request or early refresh reads: %d", reads)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if reads != 2 || adapter.ReadAuditLogSettings() != first {
			t.Fatal("failed refresh replaced previous snapshot")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		next := adapter.ReadAuditLogSettings()
		if reads != 3 || !next.SkipSuccessfulAudit || next.ProblemRetentionDays != 9 || next.SuccessFullBodyLimitBytes != 30 ||
			next.ProblemFullBodyLimitBytes != 40 || first.SuccessFullBodyLimitBytes != 10 {
			t.Fatalf("refresh did not recover: %+v", next)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		stop()
		time.Sleep(time.Minute)
		if reads != 4 || reader.closed != 1 {
			t.Fatalf("shutdown: reads=%d closed=%d", reads, reader.closed)
		}
	})
}

func TestAuditCaptureZeroRateWithHotWindow(t *testing.T) {
	source := auditSettingsSourceAdapter{enabled: func() bool { return true }, snapshot: fixedAuditSnapshot(0, 1)}
	if source.ReadAuditLogSettings().SkipSuccessfulAudit {
		t.Fatal("a positive hot window retains successful request metadata")
	}
}
