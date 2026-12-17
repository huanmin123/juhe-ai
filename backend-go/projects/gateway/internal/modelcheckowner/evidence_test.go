package modelcheckowner

import "testing"

func TestAggregateEvidenceFailsClosedForMissingAndPartialFamilies(t *testing.T) {
	missing := AggregateEvidence([]map[string]any{{"kind": "stability", "status": "passed", "score": 10}})
	if missing.Formed || missing.TrustFormed || len(missing.Missing) != len(requiredEvidenceFamilies)-1 {
		t.Fatalf("missing=%#v", missing)
	}
	items := make([]map[string]any, 0, len(requiredEvidenceFamilies))
	for _, family := range requiredEvidenceFamilies {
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
	items := make([]map[string]any, 0, len(requiredEvidenceFamilies))
	for _, family := range requiredEvidenceFamilies {
		items = append(items, map[string]any{"kind": family, "status": "passed", "score": 10})
	}
	items[0]["status"] = ""
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Partial) != 1 || aggregate.Partial[0] != requiredEvidenceFamilies[0] {
		t.Fatalf("unknown evidence status must fail closed: %+v", aggregate)
	}
}

func TestAggregateEvidenceRejectsIncompleteReceiptsAndDuplicates(t *testing.T) {
	items := make([]map[string]any, 0, len(requiredEvidenceFamilies)+1)
	for _, family := range requiredEvidenceFamilies {
		items = append(items, map[string]any{
			"kind": family, "status": "passed", "score": 10, "maxScore": 10,
			"evidence": map[string]any{},
		})
	}
	items[0]["evidence"] = map[string]any{"partial": true}
	items = append(items, map[string]any{"kind": "stability", "status": "passed", "score": 10, "maxScore": 10, "evidence": map[string]any{}})
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Invalid) != 1 || aggregate.Invalid[0] != requiredEvidenceFamilies[0] {
		t.Fatalf("incomplete or duplicate receipts must fail closed: %+v", aggregate)
	}
}

func TestAggregateEvidenceTrustScoreUsesReceiptCoverage(t *testing.T) {
	items := make([]map[string]any, 0, len(requiredEvidenceFamilies))
	for _, family := range requiredEvidenceFamilies {
		items = append(items, map[string]any{"kind": family, "status": "failed", "score": 0, "maxScore": 100, "evidence": map[string]any{}})
	}
	aggregate := AggregateEvidence(items)
	if !aggregate.Formed || !aggregate.TrustFormed || aggregate.TrustScore != 1 {
		t.Fatalf("complete failed receipts remain trustworthy evidence: %+v", aggregate)
	}
}

func TestAggregateEvidenceAllowsScopedNeutralExclusions(t *testing.T) {
	required := RequiredEvidenceFamilies("full", false, true)
	items := make([]map[string]any, 0, len(required))
	for _, family := range required {
		item := map[string]any{"kind": family, "status": "passed", "score": 10, "maxScore": 10, "evidence": map[string]any{}}
		if family == "distribution" {
			item["status"] = "skipped"
			item["evidence"] = map[string]any{"excludedFromScoring": true, "reason": "trusted_comparison_not_attached"}
		}
		items = append(items, item)
	}
	aggregate := AggregateEvidenceWithRequirements(items, "full", false, true)
	if !aggregate.Formed || !aggregate.TrustFormed || aggregate.TrustScore != 1 || len(aggregate.Neutral) != 1 || len(aggregate.Invalid) != 0 {
		t.Fatalf("scoped neutral exclusions should be formed: %+v", aggregate)
	}
}

func TestAggregateEvidenceIgnoresNestedComparisonDistributionSkip(t *testing.T) {
	// 可信 full 运行：目标侧 distribution 家族由 distribution_similarity 聚合项
	// 填充；嵌套对照套件自身的 distribution 是结构性 not-attached 跳过，属于
	// 对照账户 scope，不得折叠为同一族而覆盖目标回执或制造重复。
	required := RequiredEvidenceFamilies("full", false, true)
	items := make([]map[string]any, 0, len(required)+1)
	for _, family := range required {
		kind := family
		if family == "distribution" {
			kind = "distribution_similarity"
		}
		items = append(items, map[string]any{"kind": kind, "status": "passed", "evidence": map[string]any{}})
	}
	items = append(items, map[string]any{
		"kind": "trusted_comparison.distribution", "status": "skipped",
		"evidence": map[string]any{"excludedFromScoring": true, "reason": "trusted_comparison_not_attached"},
	})
	aggregate := AggregateEvidenceWithRequirements(items, "full", false, true)
	if !aggregate.Formed || !aggregate.TrustFormed || aggregate.TrustScore != 1 || len(aggregate.Invalid) != 0 || len(aggregate.Neutral) != 0 {
		t.Fatalf("nested comparison structural skip must not duplicate target distribution: %+v", aggregate)
	}
}

func TestAggregateEvidenceDoesNotTreatArbitraryExcludedFamilyAsNeutral(t *testing.T) {
	items := make([]map[string]any, 0, len(requiredEvidenceFamilies))
	for _, family := range requiredEvidenceFamilies {
		item := map[string]any{"kind": family, "status": "passed", "score": 10, "maxScore": 10, "evidence": map[string]any{}}
		if family == "sampling_statistics" {
			item["status"] = "skipped"
			item["evidence"] = map[string]any{"excludedFromScoring": true, "reason": "probe_unavailable"}
		}
		items = append(items, item)
	}
	aggregate := AggregateEvidence(items)
	if aggregate.Formed || aggregate.TrustFormed || len(aggregate.Invalid) != 1 || aggregate.Invalid[0] != "sampling_statistics" {
		t.Fatalf("arbitrary exclusions must remain fail-closed: %+v", aggregate)
	}
}
