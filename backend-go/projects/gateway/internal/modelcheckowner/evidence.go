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

// RequiredEvidenceFamilies returns the auxiliary evidence families required
// for every run under the 2026-12-18 single-profile contract (设计 §4.1)：
// protocol_basic、protocol_stream（固定流式下每轮必执行；Responses 协议别名
// responses_stream 由 canonicalEvidenceFamily 归一）、自报/提取/锚点三族与
// 行为 4 题。stability、usage_shape、sampling_statistics 与可信对比族
// （cross_model/distribution）随轻裁退役，不再作为必需证据族。
//
// 分工：本列表只服务信任报告/诊断投影（EvidenceAggregate.Formed、Missing,
// TrustScore 等），不决定运行等级。等级的辅助封顶由 modelcheckprobe 的
// SummarizeChecksWithQuizConfigured 唯一判定；两处必须保持同一事件口径，
// 不得用本聚合反推或覆盖 level。
func RequiredEvidenceFamilies() []string {
	return []string{"protocol_basic", "protocol_stream", "identity_selfreport", "identity_extraction", "identity_anchor", "behavior_probe"}
}

// AggregateEvidence aggregates evidence receipts against the single-profile
// required family list.
func AggregateEvidence(items []map[string]any) EvidenceAggregate {
	required := RequiredEvidenceFamilies()
	byKind := make(map[string]map[string]any, len(items))
	duplicates := make(map[string]bool)
	for _, item := range items {
		rawKind, _ := item["kind"].(string)
		if strings.TrimSpace(rawKind) == "" {
			continue
		}
		kind := canonicalEvidenceFamily(rawKind)
		if strings.TrimSpace(kind) == "" {
			continue
		}
		// 题库项不是必需证据族且每题一个 item（同 Kind 天然多条）：不进入聚合，
		// 也不得作为重复 Kind 破坏 Formed 判定。
		if kind == "custom_quiz" {
			continue
		}
		if _, exists := byKind[kind]; exists {
			duplicates[kind] = true
		}
		byKind[kind] = item
	}
	result := EvidenceAggregate{}
	formedCount := 0
	for _, family := range required {
		item, ok := byKind[family]
		if !ok {
			result.Missing = append(result.Missing, family)
			continue
		}
		result.Families = append(result.Families, family)
		status, _ := item["status"].(string)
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
	if len(required) > 0 {
		result.TrustScore = float64(formedCount) / float64(len(required))
	}
	if result.Formed {
		// Trust is formed only from complete receipts.
		result.TrustFormed = true
	}
	return result
}

// canonicalEvidenceFamily maps probe item kinds to the stable auxiliary
// evidence family contract. 可信对比（trusted_comparison.* 前缀、comparison、
// distribution_similarity）随 2026-12-18 单档契约退役，不再进入映射表；
// 历史运行照常按其落库的 resultSummary 展示，运行时不再聚合这些族。
func canonicalEvidenceFamily(kind string) string {
	kind = strings.TrimSpace(kind)
	switch kind {
	case "responses_basic":
		return "protocol_basic"
	case "responses_stream":
		return "protocol_stream"
	default:
		return kind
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
