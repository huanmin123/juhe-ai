package modelcheckowner

import "testing"

func TestBuildTrustReportFailsClosedAndFlagsAnomaly(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{Formed: false, Missing: []string{"sampling_statistics"}}, []map[string]any{
		{"kind": "behavior_probe", "status": "failed"},
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "other-model", "modelMismatch": true}},
	}, true, nil)
	if report.EvidenceFormed || report.IdentityStatus != "suspected_downgrade" || !report.HardAnomaly {
		t.Fatalf("report=%#v", report)
	}
}

func TestBuildTrustReportReadsNestedEvaluatorEvidence(t *testing.T) {
	aggregate := EvidenceAggregate{Formed: true, TrustFormed: true, TrustScore: 1}
	report := BuildTrustReport(aggregate, []map[string]any{
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "other-model", "modelMismatch": true}},
		{"kind": "sampling_statistics", "status": "warning", "evidence": map[string]any{"reasonCodes": []any{"mixing_detected"}}},
	}, true, []string{"mixing_detected"})
	if !report.TrustFormed || !report.HardAnomaly {
		t.Fatalf("nested anomalies must preserve formed trust and hard anomaly: %+v", report)
	}
	// cross_model 门随可信对比退役：cross_model/comparison 族不再扫描、
	// 不再产出 cross_model_mismatch；identity 降级由 protocol_basic 项的
	// modelMismatch 证据给出，采样统计硬异常以原始 reasonCode 进入原因码。
	if report.IdentityStatus != "suspected_downgrade" {
		t.Fatalf("identity status = %q", report.IdentityStatus)
	}
	for _, reason := range []string{"mixing_detected"} {
		found := false
		for _, current := range report.ReasonCodes {
			if current == reason {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing reason %q in %+v", reason, report.ReasonCodes)
		}
	}
	for _, reason := range report.ReasonCodes {
		if reason == "cross_model_mismatch" {
			t.Fatalf("retired cross_model_mismatch must not appear in %+v", report.ReasonCodes)
		}
	}
}

func TestBuildTrustReportUsesProtocolAndProbeLevelCoverage(t *testing.T) {
	items := []map[string]any{
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "protocol_stream", "status": "failed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "behavior_probe", "status": "warning", "evidence": map[string]any{"requestFailureCount": 2, "scoringProbeCount": 6}},
	}
	report := BuildTrustReport(EvidenceAggregate{TrustScore: 1}, items, false, nil)
	if report.ProtocolStatus != "failed" || report.IdentityStatus != "consistent" || report.EvidenceCoverage != 80 {
		t.Fatalf("report=%+v, want failed protocol, consistent identity, 80%% coverage", report)
	}
}

func TestBuildTrustReportMarksUnavailableModelEvidence(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{}, []map[string]any{
		{"kind": "protocol_basic", "status": "failed", "evidence": map[string]any{"success": false, "responseModel": "gpt-5.6"}},
	}, false, nil)
	if report.EvidenceCoverage != 0 || report.ProtocolStatus != "insufficient_evidence" {
		t.Fatalf("report=%+v, failed response must not form model/protocol evidence", report)
	}
	for _, reason := range []string{"model_response_evidence_unavailable"} {
		found := false
		for _, current := range report.ReasonCodes {
			if current == reason {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing reason %q in %+v", reason, report.ReasonCodes)
		}
	}
}

func TestBuildTrustReportAddsProtocolFailureReason(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{}, []map[string]any{
		{"kind": "protocol_basic", "status": "failed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
	}, false, nil)
	if report.ProtocolStatus != "failed" {
		t.Fatalf("protocol status=%q", report.ProtocolStatus)
	}
	for _, current := range report.ReasonCodes {
		if current == "protocol_check_failed" {
			return
		}
	}
	t.Fatalf("missing protocol_check_failed in %+v", report.ReasonCodes)
}

func TestBuildTrustReportMarksWarningAndMismatchIdentity(t *testing.T) {
	items := []map[string]any{
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "responses_stream", "status": "warning", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "cross_model", "status": "failed", "evidence": map[string]any{"success": true, "responseModel": "other-model", "modelMismatch": true}},
	}
	report := BuildTrustReport(EvidenceAggregate{}, items, true, nil)
	if report.ProtocolStatus != "warning" || report.IdentityStatus != "suspected_downgrade" || !report.HardAnomaly {
		t.Fatalf("report=%+v, want warning protocol and downgrade identity", report)
	}
}

func TestBuildTrustReportDoesNotPromoteBehaviorFailureToHardDowngrade(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{}, []map[string]any{
		{"kind": "responses_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "behavior_probe", "status": "failed", "evidence": map[string]any{"success": true, "requestFailureCount": 0, "scoringProbeCount": 7}},
	}, false, nil)
	if report.IdentityStatus != "consistent" || report.HardAnomaly {
		t.Fatalf("report=%+v, behavior quality failure must remain score evidence", report)
	}
}

// TestBuildTrustReportDoesNotScanHardAnomaly 钉住 B1 单一事实源：信任报告的
// HardAnomaly 只由调用方传入（modelcheckprobe 运行级判定），本函数不得因
// modelMismatch/context_tampering 自行置 true；IdentityStatus 诊断仍保留。
func TestBuildTrustReportDoesNotScanHardAnomaly(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{}, []map[string]any{
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "other-model", "modelMismatch": true}},
		{"kind": "identity_extraction", "status": "failed", "evidence": map[string]any{"contextTampering": true}},
		{"kind": "sampling_statistics", "status": "warning", "evidence": map[string]any{"reasonCodes": []any{"mixing_detected"}}},
	}, false, nil)
	if report.HardAnomaly {
		t.Fatalf("HardAnomaly 必须来自唯一运行级判定，report=%+v", report)
	}
	if report.IdentityStatus != "suspected_downgrade" {
		t.Fatalf("identity 诊断不得随 HardAnomaly 收敛丢失: %+v", report)
	}
}

func TestBuildTrustReportCoverageIncludesTrustedComparisonRequestFailures(t *testing.T) {
	report := BuildTrustReport(EvidenceAggregate{}, []map[string]any{
		{"kind": "protocol_basic", "status": "passed", "evidence": map[string]any{"success": true, "responseModel": "gpt-5.6"}},
		{"kind": "trusted_comparison.protocol_basic", "status": "skipped", "evidence": map[string]any{"requestFailure": true}},
	}, false, nil)
	if report.EvidenceCoverage != 50 {
		t.Fatalf("coverage=%d, want target and trusted comparison probes counted like the Node completeness summary", report.EvidenceCoverage)
	}
}
