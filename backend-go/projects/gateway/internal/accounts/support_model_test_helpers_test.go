package accounts

import "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"

// testExactSupportItems 把测试里的具体名字清单转为 v2 支持项对象数组；P5 前端
// 切换后管理写面不再接受字符串支持项数组，测试载荷统一走对象形态。
func testExactSupportItems(models ...string) []accountscore.SupportedModelInput {
	items := make([]accountscore.SupportedModelInput, 0, len(models))
	for _, model := range models {
		items = append(items, accountscore.SupportedModelInput{
			Model:     model,
			MatchMode: accountscore.SupportMatchModeExact,
		})
	}
	return items
}

// testSupportModelObjects 生成 HTTP/导入 JSON 载荷里的 v2 支持项对象数组。
func testSupportModelObjects(models ...string) []any {
	items := make([]any, 0, len(models))
	for _, model := range models {
		items = append(items, map[string]any{"model": model, "matchMode": "exact"})
	}
	return items
}
