package modelcheckowner

import "testing"

func TestAggregateEvidenceFailsClosedForMissingAndPartialFamilies(t *testing.T) {
	required := RequiredEvidenceFamilies()
	// 退役族（stability 等）不进聚合：只携带退役族回执时全部必需族缺失。
	missing := AggregateEvidence([]map[string]any{{"kind": "stability", "status": "passed", "score": 10}})
	if missing.Formed || missing.TrustFormed || len(missing.Missing) != len(required) {
		t.Fatalf("missing=%#v", missing)
	}
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		items = append(items, map[string]any{"kind": family, "status": "passed", "score": 10})
	}
	items[0]["status"] = "partial"
	partial := AggregateEvidence(items)
	if partial.Formed || partial.TrustFormed || len(partial.Partial) != 1 {
		t.Fatalf("partial=%#v", partial)
	}
	items[0]["status"] = "passed"
	formed := AggregateEvidence(items)
	if !formed.Formed || !formed.TrustFormed || formed.TrustScore != 1 {
		t.Fatalf("formed=%#v", formed)
	}
}

func TestAggregateEvidenceUnknownStatusFailsClosed(t *testing.T) {
	required := RequiredEvidenceFamilies()
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		items = append(items, map[string]any{"kind": family, "status": "passed", "score": 10})
	}
	items[0]["status"] = ""
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Partial) != 1 || aggregate.Partial[0] != required[0] {
		t.Fatalf("unknown evidence status must fail closed: %+v", aggregate)
	}
}

func TestAggregateEvidenceRejectsIncompleteReceiptsAndDuplicates(t *testing.T) {
	required := RequiredEvidenceFamilies()
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		items = append(items, map[string]any{
			"kind": family, "status": "passed", "score": 10, "maxScore": 10,
			"evidence": map[string]any{},
		})
	}
	// 不完整回执（partial 证据）必须进入 Invalid 且破坏 Formed。
	items[0]["evidence"] = map[string]any{"partial": true}
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Invalid) != 1 || aggregate.Invalid[0] != required[0] {
		t.Fatalf("incomplete receipts must fail closed: %+v", aggregate)
	}
	// 必需族的重复回执破坏 Formed 判定（回执去重由 byKind 以最后一条为准，
	// 重复本身不进 Invalid，由 duplicates 单独承担）。
	items[0]["evidence"] = map[string]any{}
	duplicated := append(append([]map[string]any{}, items...), map[string]any{"kind": required[0], "status": "passed", "score": 10, "maxScore": 10, "evidence": map[string]any{}})
	aggregate = AggregateEvidence(duplicated)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Invalid) != 0 || len(aggregate.Missing) != 0 {
		t.Fatalf("duplicate receipts must fail closed: %+v", aggregate)
	}
}

func TestAggregateEvidenceTrustScoreUsesReceiptCoverage(t *testing.T) {
	required := RequiredEvidenceFamilies()
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		items = append(items, map[string]any{"kind": family, "status": "failed", "score": 0, "maxScore": 100, "evidence": map[string]any{}})
	}
	aggregate := AggregateEvidence(items)
	if !aggregate.Formed || !aggregate.TrustFormed || aggregate.TrustScore != 1 {
		t.Fatalf("complete failed receipts remain trustworthy evidence: %+v", aggregate)
	}
}

func TestAggregateEvidenceDoesNotTreatExcludedFamilyAsNeutral(t *testing.T) {
	// 中性排除机制已随可信对比退役：excludedFromScoring 回执一律按不完整
	// 处理，不产生 Neutral 豁免。
	required := RequiredEvidenceFamilies()
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		item := map[string]any{"kind": family, "status": "passed", "score": 10, "maxScore": 10, "evidence": map[string]any{}}
		if family == "protocol_stream" {
			item["status"] = "skipped"
			item["evidence"] = map[string]any{"excludedFromScoring": true, "reason": "probe_unavailable"}
		}
		items = append(items, item)
	}
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Invalid) != 1 || aggregate.Invalid[0] != "protocol_stream" || len(aggregate.Neutral) != 0 {
		t.Fatalf("excluded family receipts must remain fail-closed: %+v", aggregate)
	}
}

func TestCanonicalEvidenceFamilyMapsResponsesAliases(t *testing.T) {
	// Responses 协议别名归一保持；退役的可信对比前缀不再映射（按原样返回，
	// 不进必需族也不制造豁免）。
	if got := canonicalEvidenceFamily("responses_basic"); got != "protocol_basic" {
		t.Fatalf("responses_basic = %q", got)
	}
	if got := canonicalEvidenceFamily("responses_stream"); got != "protocol_stream" {
		t.Fatalf("responses_stream = %q", got)
	}
	if got := canonicalEvidenceFamily(" trusted_comparison.protocol_basic "); got != "trusted_comparison.protocol_basic" {
		t.Fatalf("retired comparison family must not be remapped: %q", got)
	}
}
