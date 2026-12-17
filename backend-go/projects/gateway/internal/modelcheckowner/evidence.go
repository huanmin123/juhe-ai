package modelcheckowner

import "strings"

// EvidenceAggregate is the diagnostic input shape consumed by the trust
// projector and the level ladder. It measures auxiliary evidence receipt
// coverage only; it no longer carries a numeric score because the custom
// question bank is the sole source of the quality score.
type EvidenceAggregate struct {
	Formed      bool
	Families    []string
	Missing     []string
	Partial     []string
	TrustScore  float64
	TrustFormed bool
	// Invalid contains families whose receipt is present but explicitly marks
	// the evidence as partial/insufficient or is duplicated. Kept separate
	// from Missing so callers can distinguish absent probes from attempted
	// probes that did not yield a complete observation.
	Invalid []string
	Neutral []string
}

// RequiredEvidenceFamilies returns the auxiliary evidence families required for
// the current profile, endpoint streaming mode and trusted-comparison switch:
//
//   - base: protocol_basic, SSE protocol_stream, usage_shape,
//     identity_selfreport, identity_extraction, identity_anchor
//   - full adds behavior_probe, stability, sampling_statistics
//   - trusted comparison adds cross_model (quick and full); full additionally
//     requires distribution. Without trusted comparison neither is required.
//
// 分工：本列表只服务信任报告/诊断投影（EvidenceAggregate.Formed、Missing,
// TrustScore 等），不决定运行等级。等级的辅助封顶由 modelcheckprobe 的
// SummarizeChecksWithTimeoutPenalty 内 requiredAuxiliaryFailed 唯一判定；
// 两处必须保持同一事件口径，不得用本聚合反推或覆盖 level。
func RequiredEvidenceFamilies(profile string, streaming bool, trustedComparison bool) []string {
	families := []string{"protocol_basic"}
	if streaming {
		families = append(families, "protocol_stream")
	}
	families = append(families, "usage_shape", "identity_selfreport", "identity_extraction", "identity_anchor")
	if profile == "full" {
		families = append(families, "behavior_probe", "stability", "sampling_statistics")
	}
	if trustedComparison {
		families = append(families, "cross_model")
		if profile == "full" {
			families = append(families, "distribution")
		}
	}
	return families
}

// requiredEvidenceFamilies is the historical full-profile default family list
// (non-streaming, without trusted comparison). It is kept for package tests and
// diagnostics; production callers use AggregateEvidenceWithRequirements with
// the run's actual profile/mode/trusted-comparison contract.
var requiredEvidenceFamilies = RequiredEvidenceFamilies("full", false, false)

// AggregateEvidence aggregates with the full-profile default requirements.
// Runtime must use AggregateEvidenceWithRequirements so quick/streaming and
// trusted-comparison requirements are evaluated from the actual run.
func AggregateEvidence(items []map[string]any) EvidenceAggregate {
	return AggregateEvidenceWithRequirements(items, "full", false, false)
}

// AggregateEvidenceWithRequirements validates auxiliary family coverage for the
// given profile/mode/trusted-comparison contract. It intentionally never
// infers missing families from the quality score.
func AggregateEvidenceWithRequirements(items []map[string]any, profile string, streaming bool, trustedComparison bool) EvidenceAggregate {
	required := RequiredEvidenceFamilies(profile, streaming, trustedComparison)
	byKind := make(map[string]map[string]any, len(items))
	duplicates := make(map[string]bool)
	neutral := make([]string, 0)
	for _, item := range items {
		rawKind, _ := item["kind"].(string)
		if strings.TrimSpace(rawKind) == "" {
			continue
		}
		kind := canonicalEvidenceFamily(rawKind)
		// target 的未撤销 comparison/distribution 仍然映射；带 trusted_comparison.
		// 前缀的非对比项（对照账户自己的协议/身份/行为探针）不是目标证据族，
		// canonicalEvidenceFamily 返回空串，直接忽略。
		if strings.TrimSpace(kind) == "" {
			continue
		}
		// 题库项不是必需证据族且每题一个 item（同 Kind 天然多条）：不进入聚合，
		// 也不得作为重复 Kind 破坏 Formed 判定。
		if kind == "custom_quiz" {
			continue
		}
		if kind == "distribution" && neutralExcludedFamily(kind, item["evidence"]) && !containsString(neutral, kind) {
			neutral = append(neutral, kind)
		}
		if _, exists := byKind[kind]; exists {
			duplicates[kind] = true
		}
		byKind[kind] = item
	}
	result := EvidenceAggregate{Neutral: neutral}
	formedCount := 0
	for _, family := range required {
		item, ok := byKind[family]
		if !ok {
			result.Missing = append(result.Missing, family)
			continue
		}
		result.Families = append(result.Families, family)
		status, _ := item["status"].(string)
		if status == "skipped" && neutralExcludedFamily(family, item["evidence"]) {
			continue
		}
		if status != "passed" && status != "failed" && status != "warning" {
			result.Partial = append(result.Partial, family)
		}
		if evidenceIncomplete(item["evidence"]) {
			result.Invalid = append(result.Invalid, family)
		}
		if status == "passed" || status == "failed" || status == "warning" {
			formedCount++
		}
	}
	result.Formed = len(result.Missing) == 0 && len(result.Partial) == 0 && len(result.Invalid) == 0 && len(duplicates) == 0
	// TrustScore is a receipt-completeness measure, not a quality score. A
	// complete failed probe is still trustworthy evidence of failure; using
	// score here would conflate quality with whether the probe actually ran.
	neutralRequired := 0
	for _, family := range required {
		if containsString(result.Neutral, family) {
			neutralRequired++
		}
	}
	applicable := len(required) - neutralRequired
	if applicable > 0 {
		result.TrustScore = float64(formedCount) / float64(applicable)
	}
	if result.Formed {
		// Trust is formed only from complete receipts.
		result.TrustFormed = true
	}
	return result
}

// canonicalEvidenceFamily maps probe item kinds (including trusted-comparison
// scopes) to the stable auxiliary evidence family contract. Trusted-comparison
// account probes other than the quick aggregate comparison item do not satisfy
// target-side families and return an empty canonical name. In particular the
// nested comparison suite's structural distribution skip belongs to the
// comparison account scope; the target's own distribution_similarity already
// fills the distribution family, so folding both into one family would report a
// duplicate receipt and fail evidence formation.
func canonicalEvidenceFamily(kind string) string {
	kind = strings.TrimSpace(kind)
	if strings.HasPrefix(kind, "trusted_comparison.") {
		if strings.TrimPrefix(kind, "trusted_comparison.") == "comparison" {
			return "cross_model"
		}
		return ""
	}
	switch kind {
	case "comparison":
		return "cross_model"
	case "distribution_similarity":
		return "distribution"
	case "responses_basic":
		return "protocol_basic"
	case "responses_stream":
		return "protocol_stream"
	default:
		return kind
	}
}

// neutralExcludedFamily recognizes only the probe suite's trusted-comparison
// not-attached skip. Arbitrary excluded/insufficient evidence remains an
// invalid receipt so callers cannot widen the formed gate by setting flags.
func neutralExcludedFamily(family string, value any) bool {
	record, ok := value.(map[string]any)
	if !ok || record == nil || record["excludedFromScoring"] != true {
		return false
	}
	reason, _ := record["reason"].(string)
	switch family {
	case "distribution":
		return reason == "trusted_comparison_not_attached"
	default:
		return false
	}
}

func evidenceIncomplete(value any) bool {
	record, ok := value.(map[string]any)
	if !ok || record == nil {
		return false
	}
	for _, key := range []string{"partial", "evidenceInsufficient", "excludedFromScoring", "requestFailure"} {
		if flag, ok := record[key].(bool); ok && flag {
			return true
		}
	}
	if completed, ok := numberValue(record["completedProbeCount"]); ok {
		if required, requiredOK := numberValue(record["requiredProbeCount"]); requiredOK && completed < required {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}
