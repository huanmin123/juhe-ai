package auditlog

import (
	"context"
	"testing"
)

func TestAuditCaptureEffectiveSettings(t *testing.T) {
	cfg := Config{SuccessRetentionDays: 1, ProblemRetentionDays: 9, SuccessHotRetentionHours: 3, SuccessSampleRate: 1}
	got, err := cfg.captureSettings(nil)
	if err != nil || got != (CaptureSettings{SuccessRetentionDays: 1, ProblemRetentionDays: 9, SuccessHotRetentionHours: 3,
		SuccessSampleRate: 1, SuccessPayloadMaxBytes: 524288, ProblemPayloadMaxBytes: 2097152}) {
		t.Fatalf("missing rows: %+v %v", got, err)
	}
	got, err = cfg.captureSettings(map[string]float64{
		settingsKeySuccessSampleRate: .05, settingsKeySuccessHotRetentionHours: 0,
		settingsKeySuccessPayloadMaxBytes: 1, settingsKeyProblemPayloadMaxBytes: 12,
	})
	if err != nil || got.SuccessSampleRate != .05 || got.SuccessHotRetentionHours != 0 || got.SuccessRetentionDays != 1 ||
		got.SuccessPayloadMaxBytes != 1 || got.ProblemPayloadMaxBytes != 12 {
		t.Fatalf("partial rows: %+v %v", got, err)
	}
	for _, invalid := range []map[string]float64{
		{settingsKeySuccessSampleRate: 0},
		{settingsKeySuccessSampleRate: .00001},
		{settingsKeySuccessHotRetentionHours: 48},
		{settingsKeyProblemRetentionDays: 0},
		{settingsKeySuccessPayloadMaxBytes: 0},
		{settingsKeySuccessPayloadMaxBytes: 524289},
		{settingsKeyProblemPayloadMaxBytes: 1.5},
		{settingsKeyProblemPayloadMaxBytes: 2097153},
	} {
		if _, err := cfg.captureSettings(invalid); err == nil {
			t.Errorf("invalid values accepted: %+v", invalid)
		}
	}
	if _, err := NewBusinessSettingsReader(cfg).ReadCaptureSettings(context.Background(), cfg); err == nil {
		t.Fatal("unconfigured capture reader treated as missing rows")
	}
}
