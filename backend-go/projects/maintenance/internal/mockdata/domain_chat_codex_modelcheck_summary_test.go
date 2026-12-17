package mockdata

// standard_completed 样本 resultSummary.auxiliaryScore 的纯单元断言（不依赖
// PG，`env -u JUHE_AI_TEST_EXTERNAL go test ./internal/mockdata/...` 常跑）：
// 投影形状与 gateway modelcheckowner 运行时 auxiliaryScoreProjection 逐字一致
// ——deduction 为逐项扣分合计、maxDeduction 固定 20、items 为全部计分辅助项
// 明细（含 deducted=0 的通过项，kind 稳定排序；前端解析保留全量明细，展示层
// 自行过滤扣分项）；历史 quick / full 样本不写该键，维持历史口径。

import (
	"encoding/json"
	"testing"
)

func chatCodexSummaryForTest(t *testing.T, seed chatCodexRunSeed) map[string]any {
	t.Helper()
	resources := chatCodexResources{questions: []chatCodexQuestion{{ID: "mock-q-1", Title: "题一"}}}
	var summary map[string]any
	if err := json.Unmarshal([]byte(chatCodexResultSummary(seed, resources)), &summary); err != nil {
		t.Fatal(err)
	}
	return summary
}

// TestChatCodexStandardSummaryCarriesAuxiliaryScore：standard 有分样本必须
// 携带与运行时逐字一致的 auxiliaryScore 投影——selfreport failed 扣 4 +
// behavior warning 扣 2 = deduction 6，items 含全部 5 个计分辅助项（含
// deducted=0 的通过项）且按 kind 稳定排序，逐项数值与种子检查项的
// deductionWeight/deducted 证据自洽。
func TestChatCodexStandardSummaryCarriesAuxiliaryScore(t *testing.T) {
	seed := chatCodexRunSeedByKey("standard_completed")
	summary := chatCodexSummaryForTest(t, seed)
	raw, ok := summary["auxiliaryScore"].(map[string]any)
	if !ok {
		t.Fatalf("standard 样本 resultSummary 缺 auxiliaryScore: %v", summary)
	}
	if deduction, ok := raw["deduction"].(float64); !ok || deduction != 6 {
		t.Fatalf("auxiliaryScore.deduction=%v, want 6", raw["deduction"])
	}
	if maxDeduction, ok := raw["maxDeduction"].(float64); !ok || maxDeduction != 20 {
		t.Fatalf("auxiliaryScore.maxDeduction=%v, want 20", raw["maxDeduction"])
	}
	items, ok := raw["items"].([]any)
	if !ok || len(items) != 5 {
		t.Fatalf("auxiliaryScore.items=%v, want 5 scored auxiliary details", raw["items"])
	}
	wantKinds := []string{"behavior_probe", "identity_anchor", "identity_extraction", "identity_selfreport", "protocol_stream"}
	wantStatuses := []string{"warning", "passed", "passed", "failed", "passed"}
	wantDeducted := []float64{2, 0, 0, 4, 0}
	totalDeduction := 0.0
	for index, entry := range items {
		item, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("auxiliaryScore.items[%d]=%v", index, entry)
		}
		if item["kind"] != wantKinds[index] || item["status"] != wantStatuses[index] || item["weight"] != float64(4) || item["deducted"] != wantDeducted[index] {
			t.Fatalf("auxiliaryScore.items[%d]=%v, want kind=%s status=%s weight=4 deducted=%v", index, item, wantKinds[index], wantStatuses[index], wantDeducted[index])
		}
		totalDeduction += item["deducted"].(float64)
	}
	if totalDeduction != 6 {
		t.Fatalf("items 扣分合计=%v 与 deduction 不自洽", totalDeduction)
	}
}

// TestChatCodexHistoricalSummaryOmitsAuxiliaryScore：历史 quick / full 有分
// 样本不写 auxiliaryScore（该键只由 standard 运行产出，历史值只读展示、
// 不回填）。
func TestChatCodexHistoricalSummaryOmitsAuxiliaryScore(t *testing.T) {
	for _, key := range []string{"quick_completed", "full_completed"} {
		summary := chatCodexSummaryForTest(t, chatCodexRunSeedByKey(key))
		if _, exists := summary["auxiliaryScore"]; exists {
			t.Fatalf("%s 样本不得携带 auxiliaryScore: %v", key, summary["auxiliaryScore"])
		}
	}
}
