package billing

// catalogdata_tool_vocab_test.go 钉住目录 JSON 工具 token 并集 ⊆ 平台固定
// 工具词表（2026-12-12 校准批补门：GPT-6.3 Astra 收录时 JSON 先带 video_read
// 而平台词表两端漏扩，独立复审发现后人工补键；本测试让「JSON 先行加键、词表
// 漏同步」直接红灯）。词表权威副本在 gateway providers 的
// providerModelToolTokens（custom 模型声明写侧白名单）与前端
// providerModelFormatters.ts 的 modelToolLabels（管理面展示）；目录 JSON 新增
// 工具键时必须三处同步（billing 本守护 + gateway 词表 + 前端词表），契约清单
// 见 docs/functions/AI问答工具体系与主子模型设计.md 固定工具词表。
import "testing"

func TestCatalogToolTokensWithinVocab(t *testing.T) {
	vocab := map[string]bool{
		"function_calling":        true,
		"web_search":              true,
		"google_search_grounding": true,
		"google_maps_grounding":   true,
		"file_search":             true,
		"image_generation":        true,
		"code_interpreter":        true,
		"code_execution":          true,
		"hosted_shell":            true,
		"apply_patch":             true,
		"skills":                  true,
		"computer_use":            true,
		"mcp":                     true,
		"video_read":              true,
		"tool_search":             true,
		"structured_outputs":      true,
		"url_context":             true,
	}
	// catalogSnapshotVars 现列九家（等价性测试同源）；moonshot 走独立快照
	// 变量，此处一并纳入守护。
	snapshots := catalogSnapshotVars()
	snapshots["moonshot"] = moonshotModelPricingData
	violations := map[string]string{}
	for provider, models := range snapshots {
		for _, model := range models {
			for protocol, tools := range model.SupportedToolsByProtocol {
				for _, tool := range tools {
					if !vocab[tool] {
						violations[tool] = provider + "/" + model.Model + " (" + protocol + ")"
					}
				}
			}
		}
	}
	if len(violations) > 0 {
		t.Fatalf("catalog tool tokens outside platform vocab (sync gateway providerModelToolTokens + frontend modelToolLabels when adding a key): %v", violations)
	}
}
