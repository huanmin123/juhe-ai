package settings

import (
	"errors"
	"slices"
	"testing"
)

func TestAuditPayloadLimitsAreSectionOnly(t *testing.T) {
	section, err := resolveSettingsSection(settingsSectionLogRetention)
	if err != nil {
		t.Fatal(err)
	}
	for key, max := range map[string]float64{
		"auditLogSuccessPayloadMaxBytes": 524288,
		"auditLogProblemPayloadMaxBytes": 2097152,
	} {
		if !slices.Contains(section.Keys, key) || slices.Contains(SystemSettingKeys, key) {
			t.Fatalf("wrong projection for %s", key)
		}
		if _, err := normalizeSystemSettingsInput(map[string]any{key: max}); err == nil {
			t.Fatalf("legacy PATCH accepted %s", key)
		}
		for _, value := range []float64{1, max} {
			if got, err := normalizeSectionSetting(section, key, value); err != nil || got != value {
				t.Fatalf("%s=%v got %v, %v", key, value, got, err)
			}
		}
		for _, value := range []any{nil, "1", true, float64(0), -1.0, 1.5, max + 1} {
			var validation *ValidationError
			if _, err := normalizeSectionSetting(section, key, value); !errors.As(err, &validation) {
				t.Fatalf("%s=%v should return validation error, got %v", key, value, err)
			}
		}
	}
}

func TestAuditSectionFallbackAndPartialPatch(t *testing.T) {
	store := &Store{}
	store.SetAuditRetentionDefaults(1, 9, 3)
	current := map[string]any{"auditLogProblemRetentionDays": 5.0}
	store.applyAuditRetentionDefaults(current)
	applyCompatibleSystemSettingDefaults(current, logRetentionAuditKeys)
	if current["auditLogSuccessRetentionDays"] != 1.0 || current["auditLogProblemRetentionDays"] != 5.0 ||
		current["auditLogSuccessHotRetentionHours"] != 3.0 || current["auditLogSuccessSampleRate"] != 1.0 ||
		current["auditLogSuccessPayloadMaxBytes"] != 524288.0 || current["auditLogProblemPayloadMaxBytes"] != 2097152.0 {
		t.Fatalf("wrong effective values: %+v", current)
	}
	for _, patch := range []map[string]any{
		{"auditLogSuccessHotRetentionHours": 48.0},
		{"auditLogSuccessRetentionDays": 0.0},
		{"auditLogSuccessSampleRate": 0.0},
	} {
		if err := validateLogRetentionPatch(current, patch); err == nil {
			t.Fatalf("invalid partial PATCH accepted: %+v", patch)
		}
	}
	for _, patch := range []map[string]any{
		{"auditLogSuccessHotRetentionHours": 24.0},
		{"auditLogSuccessSampleRate": 0.05},
		{"auditLogSuccessSampleRate": 0.0, "auditLogSuccessRetentionDays": 0.0},
		{"auditLogSuccessPayloadMaxBytes": 1.0},
	} {
		if err := validateLogRetentionPatch(current, patch); err != nil {
			t.Fatalf("valid partial PATCH rejected: %+v: %v", patch, err)
		}
	}
}
