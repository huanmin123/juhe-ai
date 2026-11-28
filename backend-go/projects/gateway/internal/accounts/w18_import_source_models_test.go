package accounts

// w18 导入来源模型映射 + 模型目录拦截：NewAPI/One-API channel 的 models 列表
// 映射为 supportedModels、Sub2API 账户级模型字段透传（import_source.go），以及
// 目录断言失败时导入链专属的引导后缀（import.go importCatalogGuidance）。
// 目录读取全部经 fakeAccountModelCatalog 注入（Mock 可回放、结果稳定），不依赖
// 真实 provider_model_catalog 数据；CLIProxyAPI 侧用 adaptImportSource 纯函数
// 断言（参照 import_source_yaml_test.go）。

import (
	"context"
	"strings"
	"testing"
)

// w18OpenAIFact 构造一个声明 chat_completions + responses 协议的目录事实，
// 满足 openai 兼容供应商（profile_gpt_openai_v1）的协议档案过滤。
func w18OpenAIFact(model string) AccountModelCatalogFact {
	return AccountModelCatalogFact{
		Model:                 model,
		SupportedAPIProtocols: []string{"chat_completions", "responses"},
	}
}

// TestW18ChannelModelsOutsideCatalogPassWithoutGate 场景 a（v27）：目录门已
// 退役，channel 携带 models（含空格、半角/全角逗号与重复项）且模型不在目录
// 时预览与执行照常通过；字符串 models 的解析去重保序由落库断言承载（数组
// models 分支的保序细节另见场景 b）。
func TestW18ChannelModelsOutsideCatalogPassWithoutGate(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := []any{
		map[string]any{"id": float64(1), "type": float64(1), "key": "sk-w18-blocked",
			"name": "模型频道", "base_url": "https://api.openai.com/v1", "status": float64(1),
			"models": "gpt-w18-a, gpt-w18-a ，gpt-w18-x"},
	}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	// models 形态合法（string）时豁免 ignoredFields 计数：来源记录仍被接受。
	if result.Source.Records != 1 || result.Source.Accepted != 1 || result.Source.IgnoredFields != 0 {
		t.Fatalf("来源摘要不一致：%+v", result.Source)
	}
	if len(result.Accounts) != 1 || result.Accounts[0].Action != importActionCreate || len(result.Accounts[0].Messages) != 0 {
		t.Fatalf("目录门退役后预览应通过：%+v", result.Accounts)
	}
	if !result.CanImport {
		t.Fatalf("预览应允许导入：%+v", result.Summary)
	}
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("执行错误：%v", err)
	}
	if !executed.Imported || executed.Summary.Accounts.Create != 1 || executed.Accounts[0].AccountID == nil {
		t.Fatalf("执行应创建账户：%+v 执行汇总：%+v", executed.Accounts, executed.Summary)
	}
	accountID := *executed.Accounts[0].AccountID
	// 字符串 models 分支：半角/全角逗号切分 + 去重保序落库。
	rows, err := env.db.Query(`SELECT upstream_model FROM account_supported_models WHERE account_id = $1 ORDER BY ctid`, accountID)
	if err != nil {
		t.Fatalf("读取 supported_models 失败：%v", err)
	}
	defer rows.Close()
	stored := []string{}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			t.Fatalf("扫描 supported_models 失败：%v", err)
		}
		stored = append(stored, model)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历 supported_models 失败：%v", err)
	}
	want := []string{"gpt-w18-a", "gpt-w18-x"}
	if len(stored) != len(want) || stored[0] != want[0] || stored[1] != want[1] {
		t.Fatalf("字符串 models 解析应去重保序 %v：%v", want, stored)
	}
}

// TestW18ChannelModelsPersistDedupOrder 场景 b：模型加入目录后预览通过，
// 导入落库的 supported_models 为映射后的去重保序列表。
func TestW18ChannelModelsPersistDedupOrder(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := []any{
		map[string]any{"type": float64(1), "key": "sk-w18-dedup", "name": "去重频道",
			"models": []any{" gpt-w18-b ", "gpt-4o-mini", "gpt-w18-b", ""}},
	}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	if len(result.Accounts) != 1 || result.Accounts[0].Action != importActionCreate || len(result.Accounts[0].Messages) != 0 {
		t.Fatalf("目录内模型应通过预览：%+v", result.Accounts)
	}
	if !result.CanImport {
		t.Fatalf("预览应允许导入：%+v", result.Summary)
	}
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("执行错误：%v", err)
	}
	if !executed.Imported || executed.Summary.Accounts.Create != 1 {
		t.Fatalf("执行汇总不一致：%+v", executed.Summary)
	}
	if executed.Accounts[0].AccountID == nil {
		t.Fatalf("缺少创建的账户 id：%+v", executed.Accounts[0])
	}
	accountID := *executed.Accounts[0].AccountID
	// 落库顺序即写入顺序（replaceAccountSupportedModels 按映射列表逐条 upsert），
	// 按 ctid 读取验证首次出现顺序与去重（v27：支持项自带 upstream_model 名字）。
	rows, err := env.db.Query(`SELECT upstream_model FROM account_supported_models WHERE account_id = $1 ORDER BY ctid`, accountID) // PG 无 rowid，ctid 同为物理写入序
	if err != nil {
		t.Fatalf("读取 supported_models 失败：%v", err)
	}
	defer rows.Close()
	stored := []string{}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			t.Fatalf("扫描 supported_models 失败：%v", err)
		}
		stored = append(stored, model)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历 supported_models 失败：%v", err)
	}
	want := []string{"gpt-w18-b", "gpt-4o-mini"}
	if len(stored) != len(want) || stored[0] != want[0] || stored[1] != want[1] {
		t.Fatalf("supported_models 落库应去重保序 %v：%v", want, stored)
	}
}

// TestW18Sub2APIModelFieldsPersist 场景 c（目录内臂）：sub2api 账户的
// supportedModels/healthCheckModel/healthCheckEndpointMode/modelMappings 原样
// 透传，导入成功后字段落库，且模型键不再计入 ignoredFields。
func TestW18Sub2APIModelFieldsPersist(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	// B4 W2（设计 §8）：映射条目必须引用 targetConnectionPresetCode，且写入侧
	// 按 (账户, preset) 解析连接行——导入面连接解析尚未迁移，映射条目会按
	// mapping_target_unsupported 显式拒绝；本用例的「模型字段透传」意图由
	// supportedModels / 健康检查承载，不携带映射。
	document := map[string]any{"accounts": []any{
		map[string]any{"name": "w18 透传账户", "platform": "openai", "type": "api_key",
			"credentials":             map[string]any{"api_key": "sk-w18-pass", "base_url": "https://api.openai.com/v1"},
			"supportedModels":         []any{"gpt-w18-pass", "gpt-4o-mini"},
			"healthCheckModel":        "gpt-w18-pass",
			"healthCheckEndpointMode": "chat_json",
		},
	}}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceSub2Api, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	if result.Source.IgnoredFields != 0 || result.Source.Accepted != 1 {
		t.Fatalf("模型键不应计入忽略字段：%+v", result.Source)
	}
	if len(result.Accounts) != 1 || result.Accounts[0].Action != importActionCreate || len(result.Accounts[0].Messages) != 0 {
		t.Fatalf("目录内模型应通过预览：%+v", result.Accounts)
	}
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceSub2Api, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("执行错误：%v", err)
	}
	if !executed.Imported || executed.Summary.Accounts.Create != 1 || executed.Accounts[0].AccountID == nil {
		t.Fatalf("执行汇总不一致：%+v", executed)
	}
	accountID := *executed.Accounts[0].AccountID
	if count := env.count(t, `SELECT COUNT(*) FROM account_supported_models
		WHERE account_id = ? AND upstream_model IN ('gpt-w18-pass','gpt-4o-mini')`, accountID); count != 2 {
		t.Fatalf("supportedModels 应逐条落库：%d", count)
	}
	// v27：检查模型是支持项引用。
	var healthModel, healthMode string
	if err := env.db.QueryRow(`SELECT check_model.upstream_model, accounts.health_check_endpoint_mode FROM accounts
		LEFT JOIN account_supported_models check_model
			ON check_model.account_id = accounts.id AND check_model.id = accounts.health_check_supported_model_id
		WHERE accounts.id = $1`, accountID).
		Scan(&healthModel, &healthMode); err != nil {
		t.Fatalf("账户未落库：%v", err)
	}
	if healthModel != "gpt-w18-pass" || healthMode != "chat_json" {
		t.Fatalf("健康检查字段不一致：%q %q", healthModel, healthMode)
	}
	// B4 W2：映射条目随连接面迁移暂不随导入落库（见上方 document 注释）。
	if count := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, accountID); count != 0 {
		t.Fatalf("无连接事实时不得落映射行：%d", count)
	}
}

// TestW18Sub2APISupportFieldsValidationScope 场景 c（v27）：目录门退役后，
// 目录外 supportedModels 照常创建；healthCheckModel 不属于 supportedModels
// 的成员校验仍拦截，且不附带目录引导后缀（后缀文案已随门禁一并退役）。
func TestW18Sub2APISupportFieldsValidationScope(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := map[string]any{"accounts": []any{
		map[string]any{"name": "w18 拦截账户", "platform": "openai", "type": "api_key",
			"credentials":     map[string]any{"api_key": "sk-w18-miss", "base_url": "https://api.openai.com/v1"},
			"supportedModels": []any{"gpt-w18-missing"}},
		map[string]any{"name": "w18 健康模型账户", "platform": "openai", "type": "api_key",
			"credentials":      map[string]any{"api_key": "sk-w18-health", "base_url": "https://api.openai.com/v1"},
			"supportedModels":  []any{"gpt-4o-mini"},
			"healthCheckModel": "gpt-4o-mini-x"},
	}}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceSub2Api, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	if len(result.Accounts) != 2 {
		t.Fatalf("应产出两个账户项：%+v", result.Accounts)
	}
	passed := result.Accounts[0]
	if passed.Action != importActionCreate || len(passed.Messages) != 0 {
		t.Fatalf("目录门退役后目录外支持模型应照常创建：%+v", passed)
	}
	health := strings.Join(result.Accounts[1].Messages, "|")
	if !strings.Contains(health, "healthCheckModel 必须是 supportedModels 中 match_mode=exact 的支持项") {
		t.Fatalf("缺少健康模型成员校验文案：%s", health)
	}
	if strings.Contains(health, "请先在模型目录创建这些模型并配置价格后再导入") {
		t.Fatalf("非目录断言校验不应带引导后缀：%s", health)
	}
	if result.CanImport {
		t.Fatalf("存在失败项时不能允许导入：%+v", result.Summary)
	}
}

// TestW18ChannelWithoutModelsSkipsUnsupported 场景 d：channel 无 models 字段时
// 没有可信 vendor，也不再回退通用连接器/供应商默认值——来源记录按「缺少模型
// 列表，无法推断厂商」跳过并写报告。
func TestW18ChannelWithoutModelsSkipsUnsupported(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := []any{
		map[string]any{"type": float64(1), "key": "sk-w18-default", "name": "默认频道"},
	}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	if result.Source.Records != 1 || result.Source.Accepted != 0 || result.Source.Skipped != 1 {
		t.Fatalf("无 models 字段应跳过：%+v", result.Source)
	}
	if !strings.Contains(strings.Join(result.Source.Messages, "|"), "来源账户缺少模型列表，无法按模型名推断厂商") {
		t.Fatalf("缺少推断失败报告：%+v", result.Source.Messages)
	}
	if len(result.Accounts) != 0 || result.CanImport {
		t.Fatalf("无厂商可推断时不得产出可导入账户：%+v", result)
	}
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("执行错误：%v", err)
	}
	if executed.Imported || executed.Summary.Accounts.Total != 0 {
		t.Fatalf("无厂商可推断时不得创建账户：%+v", executed.Summary)
	}
	if count := env.count(t, `SELECT COUNT(*) FROM accounts`); count != 0 {
		t.Fatalf("不得创建任何账户：%d", count)
	}
}

// TestW18CPASourceKeepsNoSupportedModels 场景 e：CPA 输入的 models 类键用于
// 厂商推断（合法形态不再计入 ignoredFields），适配产出的账户记录仍无
// supportedModels（模型列表只作推断输入，不透传）。
func TestW18CPASourceKeepsNoSupportedModels(t *testing.T) {
	yamlInput := `openai-compatibility:
  - name: cpa-models-provider
    base-url: https://cpa-models.example.com/v1
    models: [gpt-4o-mini, gpt-4.1]
    supportedModels: [gpt-4o-mini]
    api-key-entries:
      - api-key: sk-cpa-models-1
        models: [gpt-4o-mini]
`
	document, source := cpaAdapt(t, yamlInput)
	// provider/entry 的 models/supportedModels 均为合法形态，作为厂商推断输入
	// 读取，不再计入 ignoredFields。
	assertSourceSummary(t, source, 1, 1, 0, 0)
	accounts := cpaAccounts(t, document)
	if len(accounts) != 1 {
		t.Fatalf("cpa accounts: %d", len(accounts))
	}
	if accounts[0]["providerCode"] != "gpt" {
		t.Fatalf("CPA 模型列表应推断出 gpt：%v", accounts[0])
	}
	if _, exists := accounts[0]["supportedModels"]; exists {
		t.Fatalf("CPA 适配不得产出 supportedModels：%v", accounts[0])
	}
}

// TestW18ChannelModelsInvalidShapeCountsIgnoredField 场景 f：channel models
// 为非法形态（数字、null、布尔、对象）时按「无模型列表可推断」跳过，来源摘要
// 恰好计入 1 个 ignoredFields（异常形态可观测）。各形态独立 env，互不污染。
func TestW18ChannelModelsInvalidShapeCountsIgnoredField(t *testing.T) {
	invalidShapes := []struct {
		name   string
		models any
	}{
		{name: "float64", models: float64(42)},
		{name: "json_null", models: nil},
		{name: "bool", models: true},
		{name: "map", models: map[string]any{"shape": "invalid"}},
	}
	for _, shape := range invalidShapes {
		t.Run(shape.name, func(t *testing.T) {
			env := newTestEnv(t)
			seedOpenAICompatibleProvider(t, env)
			adminID := env.login(t, "root", "root-pass", "super_admin")

			document := []any{
				map[string]any{"id": float64(1), "type": float64(1), "key": "sk-w18-shape",
					"name": "异常模型频道", "base_url": "https://api.openai.com/v1", "status": float64(1),
					"models": shape.models},
			}
			scope := AccessScope{ViewerID: adminID, IsAdmin: true}
			result, err := env.store.PreviewImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
			if err != nil {
				t.Fatalf("预览不应报错：%v", err)
			}
			if result.Source.Records != 1 || result.Source.Accepted != 0 || result.Source.Skipped != 1 || result.Source.IgnoredFields != 1 {
				t.Fatalf("非法形态 models 应跳过并恰好计入 1 个 ignoredFields：%+v", result.Source)
			}
			if len(result.Accounts) != 0 || result.CanImport {
				t.Fatalf("非法形态 models 无厂商可推断，不得产出账户：%+v", result)
			}
			executed, err := env.store.ExecuteImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
			if err != nil {
				t.Fatalf("执行错误：%v", err)
			}
			if executed.Imported || executed.Summary.Accounts.Total != 0 {
				t.Fatalf("无厂商可推断时不得创建账户：%+v", executed.Summary)
			}
		})
	}
}

// TestW18ChannelModelsLegalEmptyShapeNotCounted 场景 g：channel models 为
// []any{float64(1)}（形态合法但归一为空）时不计 ignoredFields；归一为空等价于
// 无模型列表，按「无法推断厂商」跳过。
func TestW18ChannelModelsLegalEmptyShapeNotCounted(t *testing.T) {
	env := newTestEnv(t)
	seedOpenAICompatibleProvider(t, env)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := []any{
		map[string]any{"id": float64(1), "type": float64(1), "key": "sk-w18-empty",
			"name": "空模型频道", "base_url": "https://api.openai.com/v1", "status": float64(1),
			"models": []any{float64(1)}},
	}
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	result, err := env.store.PreviewImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("预览不应报错：%v", err)
	}
	if result.Source.Records != 1 || result.Source.Accepted != 0 || result.Source.Skipped != 1 || result.Source.IgnoredFields != 0 {
		t.Fatalf("形态合法的空 models 应跳过且不计入 ignoredFields：%+v", result.Source)
	}
	if len(result.Accounts) != 0 || result.CanImport {
		t.Fatalf("归一为空的 models 无厂商可推断，不得产出账户：%+v", result)
	}
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceNewAPI, ImportOptions{}, scope)
	if err != nil {
		t.Fatalf("执行错误：%v", err)
	}
	if executed.Imported || executed.Summary.Accounts.Total != 0 {
		t.Fatalf("无厂商可推断时不得创建账户：%+v", executed.Summary)
	}
}
