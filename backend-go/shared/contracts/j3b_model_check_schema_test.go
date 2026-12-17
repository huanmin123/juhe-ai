package contracts

import "testing"

// retiredJ3BModelCheckObservationColumns 是 2026-12-17 Token 探针/基线退役后
// 从 model_check_observations 期望清单移除的列（设计 §8「退役 schema 清理边界」）：
// HMAC 桶列只服务 Token 窗口，Tokenizer/padding/feature/轮次是 Token 专属。
var retiredJ3BModelCheckObservationColumns = []string{
	"upstream_bucket_hmac", "cohort_key_hmac", "population_key_hmac", "probe_key_hmac", "system_fingerprint_hmac",
	"tokenizer_version", "feature_version", "round_index", "padding_tokens", "local_input_tokens",
	"reported_input_tokens", "cached_input_tokens", "constraint_passed",
	"feature_1", "feature_2", "feature_3", "feature_4", "feature_5", "feature_6", "feature_7", "feature_8",
}

// retiredJ3BModelCheckTrustColumns 是 model_account_trust_results 同期移除的
// usage_integrity 与 Token 回归/基线/配对距离专属列（保留身份/映射/协议/证据
// 状态/覆盖/计数/reason_codes/观测时间等通用列）。
var retiredJ3BModelCheckTrustColumns = []string{
	"usage_integrity_status",
	"slope", "intercept", "intercept_baseline_median", "intercept_baseline_mad",
	"intercept_baseline_version", "intercept_baseline_status", "intercept_strong_gate_enabled",
	"paired_distance", "paired_baseline_median", "paired_baseline_mad",
	"baseline_version", "baseline_version_status", "feature_version", "tokenizer_version",
}

func TestJ3BModelCheckRunsStartedAtIsRequired(t *testing.T) {
	spec, ok := J3BModelCheckColumns["model_check_runs"]["started_at"]
	if !ok {
		t.Fatal("model_check_runs.started_at must be part of the shared contract")
	}
	if spec.Nullable {
		t.Fatal("model_check_runs.started_at must be NOT NULL to match the PostgreSQL bootstrap schema")
	}
}

// TestJ3BModelCheckRetiredObjectsRemoved 断言 Token 拦截基线表/索引与
// observations / trust_results 的 Token 专属列已退出期望 schema 清单
// （bootstrap inspect 忽略存量库多余对象、不物理 DROP；生产存量对象
// 已于 2026-12-17 经单独授权的定向备份校验后清理）。
func TestJ3BModelCheckRetiredObjectsRemoved(t *testing.T) {
	for _, table := range J3BModelCheckTables {
		if table == "model_token_intercept_baseline_versions" {
			t.Fatal("retired table model_token_intercept_baseline_versions must not be required anymore")
		}
	}
	if _, ok := J3BModelCheckColumns["model_token_intercept_baseline_versions"]; ok {
		t.Fatal("retired table must not have column specs anymore")
	}
	if _, ok := J3BModelCheckConstraints["model_token_intercept_baseline_versions"]; ok {
		t.Fatal("retired table must not have constraint expectations anymore")
	}
	if _, ok := J3BModelCheckIndexes["idx_model_token_intercept_baseline_active"]; ok {
		t.Fatal("retired index idx_model_token_intercept_baseline_active must not be required anymore")
	}
	for column := range J3BModelCheckColumns["model_check_observations"] {
		for _, retired := range retiredJ3BModelCheckObservationColumns {
			if column == retired {
				t.Fatalf("retired observation column %s must not be part of the shared contract", column)
			}
		}
	}
	for column := range J3BModelCheckColumns["model_account_trust_results"] {
		for _, retired := range retiredJ3BModelCheckTrustColumns {
			if column == retired {
				t.Fatalf("retired trust column %s must not be part of the shared contract", column)
			}
		}
	}
	// 通用观察列必须保留：映射/协议/覆盖观察事实仍是 owner 投影输入。
	for _, required := range []string{
		"requested_model", "mapped_upstream_model", "observed_model", "mapping_applied",
		"provider_protocol_profile_id", "endpoint_family", "probe_family", "probe_set_version",
		"observation_status", "identity_status", "mapping_status", "protocol_status", "evidence_coverage",
	} {
		if _, ok := J3BModelCheckColumns["model_check_observations"][required]; !ok {
			t.Fatalf("generic observation column %s must stay in the shared contract", required)
		}
	}
	for _, required := range []string{
		"identity_status", "mapping_status", "protocol_status", "evidence_status", "evidence_coverage",
		"observation_count", "round_count", "independent_source_count", "reason_codes_json",
		"last_observed_id", "last_observed_at",
	} {
		if _, ok := J3BModelCheckColumns["model_account_trust_results"][required]; !ok {
			t.Fatalf("generic trust column %s must stay in the shared contract", required)
		}
	}
}
