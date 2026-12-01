package accounts

// P2b2（自定义模型与模型映射设计 §11.5 + AI账户导入协议）端到端定向回归：
// 导出 v4 形状 → 导入回读（往返一致）、旧包拒绝与 registry 默认回填、纯通配
// 预览失败整份不可确认、公开更新面检查模型重派生（registry 默认 exact 优先）、
// 批量 v27 映射与检查模型臂。PG 门（JUHE_AI_TEST_EXTERNAL=1）；纯函数臂见
// accountstransfer/p2b2_v27_wire_test.go。

import (
	"context"
	"net/http"
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// p2b2SupportItems 读账户支持项（名字 + match_mode，按名字排序）。
func p2b2SupportItems(t *testing.T, env *testEnv, accountID string) []accountscore.SupportedModelInput {
	t.Helper()
	rows, err := env.db.Query(`SELECT upstream_model, match_mode FROM account_supported_models
		WHERE account_id = $1 ORDER BY upstream_model ASC`, accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	items := []accountscore.SupportedModelInput{}
	for rows.Next() {
		var item accountscore.SupportedModelInput
		if err := rows.Scan(&item.Model, &item.MatchMode); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return items
}

// p2b2CheckModelName 读检查模型引用的支持项名字（无引用返回空串）。
func p2b2CheckModelName(t *testing.T, env *testEnv, accountID string) string {
	t.Helper()
	var name string
	if err := env.db.QueryRow(`SELECT COALESCE(sm.upstream_model, '') FROM accounts a
		LEFT JOIN account_supported_models sm ON sm.account_id = a.id
			AND sm.id = a.health_check_supported_model_id
		WHERE a.id = $1`, accountID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// p2b2FindByName 按账户名取唯一 id（重名失败）。
func p2b2FindByName(t *testing.T, env *testEnv, name string) string {
	t.Helper()
	rows, err := env.db.Query(`SELECT id FROM accounts WHERE name = $1 AND deleted_at IS NULL`, name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 {
		t.Fatalf("账户名 %q 应唯一：%v", name, ids)
	}
	return ids[0]
}

// TestP2B2ExportImportV2RoundTrip 钉住 v3 往返：导出账户以 protocolFamily +
// baseUrl 表达唯一连接，supportedModels 为 {model, matchMode} 对象数组、映射
// 目标为 targetSupportedModel 支持项名字、检查模型为支持项名字；同一文档改名
// 后导入回读，支持项/映射/检查模型一致。
func TestP2B2ExportImportV2RoundTrip(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "p2b2 往返源账户")
	code, payload := w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody("p2b2-rt-alias", "gpt-4.1")+`]`)
	if code != http.StatusOK {
		t.Fatalf("映射 PATCH 应成功：%d %v", code, payload)
	}

	code, exported := env.do(t, http.MethodPost, "/__aisys__/api/accounts/export", `{"accountIds":["`+id+`"]}`)
	if code != http.StatusOK {
		t.Fatalf("export: %d %v", code, exported)
	}
	document := dataMap(t, exported)["document"].(map[string]any)
	if document["version"] != float64(accountImportProtocolVersion) {
		t.Fatalf("导出应为当前协议 v%d：%v", accountImportProtocolVersion, document["version"])
	}
	accounts := document["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("导出账户数：%v", accounts)
	}
	entry := accounts[0].(map[string]any)
	// v3：协议族 + baseUrl 表达唯一连接；type / providerProtocolProfileId /
	// connections 不再出现在账户行（读取侧仅兼容旧包）。
	if entry["protocolFamily"] != "openai" || entry["baseUrl"] != "https://api.openai.com/v1" {
		t.Fatalf("导出协议族/baseUrl 不符：%v %v", entry["protocolFamily"], entry["baseUrl"])
	}
	for _, retired := range []string{"type", "providerProtocolProfileId", "connections"} {
		if _, exists := entry[retired]; exists {
			t.Fatalf("v3 导出不应携带退役字段 %s：%v", retired, entry[retired])
		}
	}
	models, ok := entry["supportedModels"].([]any)
	if !ok || len(models) != 2 {
		t.Fatalf("v2 supportedModels 应为对象数组：%v", entry["supportedModels"])
	}
	first := models[0].(map[string]any)
	if first["model"] != "gpt-4.1" || first["matchMode"] != "exact" {
		t.Fatalf("v2 支持项形状：%v", first)
	}
	if entry["healthCheckModel"] != "gpt-4o-mini" {
		t.Fatalf("检查模型应导出支持项名字：%v", entry["healthCheckModel"])
	}
	mappings, _ := entry["modelMappings"].([]any)
	if len(mappings) != 1 {
		t.Fatalf("映射应导出：%v", entry["modelMappings"])
	}
	mapping := mappings[0].(map[string]any)
	if mapping["sourceModel"] != "p2b2-rt-alias" || mapping["targetSupportedModel"] != "gpt-4.1" ||
		mapping["targetEndpointFamily"] != "chat_completions" {
		t.Fatalf("v2 映射形状：%v", mapping)
	}

	// 改名后整文档回读导入（同分组复用，创建 1 条新账户）。v3 协议族 +
	// baseUrl 由导入侧重新解析为同一 preset，直接回读。
	entry["name"] = "p2b2 往返导入账户"
	entry["ref"] = "acc-p2b2-roundtrip"
	result, err := env.store.ExecuteImport(context.Background(), document, "", ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	// ExecuteImport 成功后 Imported=true、CanImport=false（CanImport 只表达
	// 「存在可确认的计划」，执行完成即翻 false）。
	if !result.Imported || result.Summary.Accounts.Create != 1 {
		t.Fatalf("导入应执行且创建 1 条：summary=%+v messages=%v accounts=%+v proxies=%+v",
			result.Summary, result.Messages, result.Accounts, result.Proxies)
	}
	importedID := p2b2FindByName(t, env, "p2b2 往返导入账户")
	items := p2b2SupportItems(t, env, importedID)
	if len(items) != 2 || items[0].Model != "gpt-4.1" || items[1].Model != "gpt-4o-mini" ||
		items[0].MatchMode != "exact" || items[1].MatchMode != "exact" {
		t.Fatalf("往返支持项应一致：%+v", items)
	}
	if got := p2b2CheckModelName(t, env, importedID); got != "gpt-4o-mini" {
		t.Fatalf("往返检查模型应一致：%q", got)
	}
	var mappingCount, targetHits int
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = $1`, importedID).Scan(&mappingCount); err != nil {
		t.Fatal(err)
	}
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = $1 AND em.source_model = 'p2b2-rt-alias' AND sm.upstream_model = 'gpt-4.1'`, importedID).Scan(&targetHits); err != nil {
		t.Fatal(err)
	}
	if mappingCount != 1 || targetHits != 1 {
		t.Fatalf("往返映射应一致：count=%d hits=%d", mappingCount, targetHits)
	}
}

// TestP2B2ImportV4MappingAndRegistryBackfill 钉住导入协议 v4（协议单选，
// 2026-12-01）：v1–v3 旧包在根校验整体拒绝（不再读取 v1 字符串支持项与遗留
// 映射键）；v4 账户行携带 protocolFace + 目标侧映射键并按支持项名字解析；
// 省略 supportedModels/healthCheckModel 时按 registry vendor × domain 默认
// exact 具体名回填一次并落库（检查模型取 registry 顺序首个命中）。
func TestP2B2ImportV4MappingAndRegistryBackfill(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	// v1 旧包（字符串支持项 + 遗留映射键 + connections）整体拒绝，不落库。
	v1Doc := map[string]any{
		"type": "juhe-ai-account-import", "version": float64(1),
		"accounts": []any{map[string]any{
			"ref": "acc-p2b2-v1", "name": "p2b2 v1 旧包账户",
			"providerCode": "gpt", "providerProtocolProfileId": openAICompatibleProfileID,
			"type": "api_key", "status": "active",
			"groupName":                       "p2b2-v1-group",
			"supportedModels":                 []any{"gpt-4o-mini", "gpt-4.1"},
			"healthCheckModel":                "gpt-4o-mini",
			"healthCheckEndpointMode":         "chat_json",
			"healthCheckConnectionPresetCode": "gpt_openai_v1",
			"connections": []any{map[string]any{
				"connectionPresetCode": "gpt_openai_v1", "baseUrl": "https://api.openai.com/v1",
				"endpointModes": []any{"chat_json", "chat_sse"}, "enabled": true,
			}},
			"modelMappings": []any{map[string]any{
				"sourceModel": "v1-alias", "sourceEndpointFamily": "chat_completions",
				"upstreamModel": "gpt-4.1", "upstreamEndpointFamily": "chat_completions",
			}},
			"credentials": map[string]any{"api_key": "sk-p2b2-v1", "base_url": "https://api.openai.com/v1"},
		}},
	}
	result, err := env.store.ExecuteImport(context.Background(), v1Doc, "", ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Imported || result.Summary.Accounts.Create != 0 || len(result.Accounts) != 0 ||
		!strings.Contains(strings.Join(result.Messages, "|"), "version 必须是 4") {
		t.Fatalf("v1 旧包应在根校验整体拒绝：imported=%v summary=%+v messages=%v accounts=%+v", result.Imported, result.Summary, result.Messages, result.Accounts)
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = 'p2b2 v1 旧包账户'`) != 0 {
		t.Fatal("被拒绝的 v1 旧包不得落库")
	}

	// v4：对象支持项 + 目标侧映射键按支持项名字解析；账户行携带唯一协议。
	v4Doc := map[string]any{
		"type": "juhe-ai-account-import", "version": float64(accountImportProtocolVersion),
		"accounts": []any{map[string]any{
			"ref": "acc-p2b2-v4", "name": "p2b2 v4 映射账户",
			"providerCode": "gpt", "protocolFace": "chat_completions", "protocolFamily": "openai",
			"baseUrl": "https://api.openai.com/v1",
			"type":    "api_key", "status": "active",
			"groupName": "p2b2-v4-group",
			"supportedModels": []any{
				map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
				map[string]any{"model": "gpt-4.1", "matchMode": "exact"},
			},
			"healthCheckModel": "gpt-4o-mini",
			"modelMappings": []any{map[string]any{
				"sourceModel": "v4-alias", "sourceEndpointFamily": "chat_completions",
				"targetSupportedModel": "gpt-4.1", "targetEndpointFamily": "chat_completions",
			}},
			"credentials": map[string]any{"api_key": "sk-p2b2-v4", "base_url": "https://api.openai.com/v1"},
		}},
	}
	result, err = env.store.ExecuteImport(context.Background(), v4Doc, "", ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Imported || result.Summary.Accounts.Create != 1 {
		t.Fatalf("v4 文档应执行且创建：imported=%v summary=%+v messages=%v accounts=%+v", result.Imported, result.Summary, result.Messages, result.Accounts)
	}
	v4ID := p2b2FindByName(t, env, "p2b2 v4 映射账户")
	items := p2b2SupportItems(t, env, v4ID)
	if len(items) != 2 || items[0].MatchMode != "exact" || items[1].MatchMode != "exact" {
		t.Fatalf("v4 支持项应逐项 exact 落库：%+v", items)
	}
	var targetName string
	if err := env.db.QueryRow(`SELECT sm.upstream_model FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = $1 AND em.source_model = 'v4-alias'`, v4ID).Scan(&targetName); err != nil {
		t.Fatal(err)
	}
	if targetName != "gpt-4.1" {
		t.Fatalf("v4 targetSupportedModel 应解析为支持项名字 gpt-4.1：%q", targetName)
	}

	// 省略回填：supportedModels/healthCheckModel 缺省 → registry gpt chat
	// 默认 exact 具体名整组回填 + 检查模型取 registry 顺序首个命中。
	registryDefaults, ok := contracts.ConnectorDefaultExactModelNames("gpt", contracts.DomainChat)
	if !ok || len(registryDefaults) == 0 {
		t.Fatal("registry gpt chat 应有默认 exact 具体名")
	}
	v2Doc := map[string]any{
		"type": "juhe-ai-account-import", "version": float64(accountImportProtocolVersion),
		"accounts": []any{map[string]any{
			"ref": "acc-p2b2-v2", "name": "p2b2 v2 回填账户",
			"providerCode": "gpt", "protocolFace": "chat_completions", "protocolFamily": "openai",
			"baseUrl": "https://api.openai.com/v1",
			"type":    "api_key", "status": "active",
			"groupName":   "p2b2-v2-group",
			"credentials": map[string]any{"api_key": "sk-p2b2-v2", "base_url": "https://api.openai.com/v1"},
		}},
	}
	result, err = env.store.ExecuteImport(context.Background(), v2Doc, "", ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Imported || result.Summary.Accounts.Create != 1 {
		t.Fatalf("v2 缺省回填应执行且创建：imported=%v summary=%+v messages=%v accounts=%+v", result.Imported, result.Summary, result.Messages, result.Accounts)
	}
	v2ID := p2b2FindByName(t, env, "p2b2 v2 回填账户")
	items = p2b2SupportItems(t, env, v2ID)
	if len(items) != len(registryDefaults) {
		t.Fatalf("回填应为 registry 默认全集 %d 项：%d", len(registryDefaults), len(items))
	}
	byName := map[string]string{}
	for _, item := range items {
		byName[item.Model] = item.MatchMode
		if item.MatchMode != "exact" {
			t.Fatalf("回填项应全为 exact：%+v", items)
		}
	}
	for _, name := range registryDefaults {
		if byName[name] != "exact" {
			t.Fatalf("registry 默认名 %s 应在回填集合内：%v", name, byName)
		}
	}
	if got := p2b2CheckModelName(t, env, v2ID); got != registryDefaults[0] {
		t.Fatalf("回填检查模型应为 registry 顺序首个 %q：%q", registryDefaults[0], got)
	}
}

// TestP2B2ImportPureWildcardUnconfirmable 钉住 §11.5 all-or-nothing：纯通配
// 支持项集合在预览中该账户条目失败并点名，整份导入不可确认（CanImport=false）。
func TestP2B2ImportPureWildcardUnconfirmable(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	doc := map[string]any{
		"type": "juhe-ai-account-import", "version": float64(accountImportProtocolVersion),
		"accounts": []any{map[string]any{
			"ref": "acc-p2b2-wild", "name": "p2b2 纯通配账户",
			"providerCode": "gpt", "protocolFace": "chat_completions", "protocolFamily": "openai",
			"baseUrl": "https://api.openai.com/v1",
			"type":    "api_key", "status": "active",
			"groupName":        "p2b2-wild-group",
			"supportedModels":  []any{map[string]any{"model": "gpt-4*", "matchMode": "prefix"}},
			"healthCheckModel": "gpt-4o-mini",
			"credentials":      map[string]any{"api_key": "sk-p2b2-wild", "base_url": "https://api.openai.com/v1"},
		}},
	}
	result, err := env.store.PreviewImport(context.Background(), doc, "", ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.CanImport {
		t.Fatalf("纯通配集合整份不可确认：%+v", result.Summary)
	}
	joined := ""
	for _, item := range result.Accounts {
		for _, message := range item.Messages {
			joined += message + "|"
		}
	}
	if !strings.Contains(joined, "纯通配集合不允许保存") {
		t.Fatalf("预览应点名纯通配拒绝：%s", joined)
	}
	if env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = 'p2b2 纯通配账户'`) != 0 {
		t.Fatal("预览失败不得落库")
	}
}

// TestP2B2PublicPatchHealthCheckRederive 钉住公开更新面检查模型重派生
// （§11.5）：HealthCheckRederiveOnShrink 时当前检查模型被移除 → 同一事务内
// 按 HealthCheckRegistryDefaultModels（registry 默认 exact 名单）与最终集合的
// 交集优先、再退首个 exact；管理面不带该旗标保持 §11.6 语义（首个 exact）。
func TestP2B2PublicPatchHealthCheckRederive(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "p2b2 公开重派生")
	// 现集合 {gpt-4.1, gpt-4o-mini}（按名字序），检查模型 gpt-4o-mini。
	// 收缩到 {zz-model, aa-model}（输入序 zz 在前 = 首个 exact 是 zz），registry
	// 默认名单给 aa-model → 重派生应选 aa-model（registry 优先）而非 zz。
	patch := PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems: []accountscore.SupportedModelInput{
			{Model: "zz-model", MatchMode: "exact"},
			{Model: "aa-model", MatchMode: "exact"},
		},
		SupportedModelsPresent:           true,
		HealthCheckRederiveOnShrink:      true,
		HealthCheckRegistryDefaultModels: []string{"aa-model"},
	}
	if _, err := env.store.Patch(context.Background(), id, patch, AccessScope{ViewerID: adminID, IsAdmin: true}); err != nil {
		t.Fatal(err)
	}
	if got := p2b2CheckModelName(t, env, id); got != "aa-model" {
		t.Fatalf("公开重派生应优先 registry 默认名 aa-model：%q", got)
	}
	if items := p2b2SupportItems(t, env, id); len(items) != 2 {
		t.Fatalf("收缩后集合应有 2 项：%+v", items)
	}

	// 对照臂：不带公开旗标（管理面 §11.6）。chat 域 chat_json/chat_sse 形态
	// 属模型测试账户——检查模型 aa-model 被移除且未显式提交新值 → 整单拒绝
	//（不静默重派生），集合与检查模型保持原样。
	patch2 := PatchInput{
		ExpectedConfigRevision: 2,
		SupportedModelItems: []accountscore.SupportedModelInput{
			{Model: "mm-model", MatchMode: "exact"},
			{Model: "nn-model", MatchMode: "exact"},
		},
		SupportedModelsPresent: true,
	}
	_, err := env.store.Patch(context.Background(), id, patch2, AccessScope{ViewerID: adminID, IsAdmin: true})
	if err == nil || !strings.Contains(err.Error(), "已从支持模型集合移除") {
		t.Fatalf("管理面模型测试账户收缩应拒绝：%v", err)
	}
	if got := p2b2CheckModelName(t, env, id); got != "aa-model" {
		t.Fatalf("拒绝单不得改动检查模型：%q", got)
	}
}

// TestP2B2BatchMappingsWithoutPresetAndCheckModelRewrite 钉住批量 v27：
// 映射条目不带 targetConnectionPresetCode 可保存（目标连接写侧按账户唯一启用
// 连接解析）；显式 healthCheckModel 不在最终集合 → 整批 400；检查模型改名经
// ReplaceAccountHealthCheckModel 回填 ID。
func TestP2B2BatchMappingsWithoutPresetAndCheckModelRewrite(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	first := w2PatchAccount(t, env, "p2b2 批量甲")
	second := w2PatchAccount(t, env, "p2b2 批量乙")

	// 仅映射批量（无 preset）+ 显式检查模型改名（gpt-4.1 在两账户最终集合内）。
	updates := `{"modelMappings":{"enabled":true,"value":[` + v27ChatMappingBody("p2b2-batch-alias", "gpt-4.1") +
		`]},"healthCheckModel":{"enabled":true,"value":"gpt-4.1"}}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		batchEffectsBody(first, 1, second, 1, updates))
	if code != http.StatusOK {
		t.Fatalf("批量映射/检查模型应保存：%d %v", code, payload)
	}
	for _, accountID := range []string{first, second} {
		var targetName, checkName string
		if err := env.db.QueryRow(`SELECT sm.upstream_model FROM account_entry_mappings em
			INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
				AND sm.id = em.target_supported_model_id
			WHERE em.account_id = $1 AND em.source_model = 'p2b2-batch-alias'`, accountID).Scan(&targetName); err != nil {
			t.Fatal(err)
		}
		if targetName != "gpt-4.1" {
			t.Fatalf("批量映射目标应为 gpt-4.1：%q", targetName)
		}
		if err := env.db.QueryRow(`SELECT COALESCE(sm.upstream_model, '') FROM accounts a
			LEFT JOIN account_supported_models sm ON sm.account_id = a.id
				AND sm.id = a.health_check_supported_model_id
			WHERE a.id = $1`, accountID).Scan(&checkName); err != nil {
			t.Fatal(err)
		}
		if checkName != "gpt-4.1" {
			t.Fatalf("批量检查模型应改指 gpt-4.1：%q", checkName)
		}
	}

	// 显式 healthCheckModel 出集 → 整批 400（首批已推进 configRevision=2）。
	updates = `{"healthCheckModel":{"enabled":true,"value":"not-in-set"}}`
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update",
		batchEffectsBody(first, 2, second, 2, updates))
	if code != http.StatusBadRequest {
		t.Fatalf("出集检查模型应 400：%d %v", code, payload)
	}
	if got := p2b2CheckModelName(t, env, first); got != "gpt-4.1" {
		t.Fatalf("失败批次不得改动检查模型：%q", got)
	}
}
