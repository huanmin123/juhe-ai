package accounts

// 自定义模型与模型映射设计（v27）管理面写路径定向回归：仅连接 PATCH 与仅
// 映射 PATCH 的消费方前置加载（patchFinalItems 修复）、支持项集合语法门
//（纯通配/空集合拒绝）、映射遮蔽门 409 account_public_model_conflict、自然
// 键冲突、PATCH 收缩三路（409 account_support_item_in_use / 级联披露 / 检查
// 模型重派生与拒绝）、10 pair 媒体族写臂（images→images）与克隆携带支持项
// +映射。契约权威：docs/functions/自定义模型与模型映射设计.md §5/§6/§11。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// v27ChatMappingBody 构造一条 chat 族别名映射载荷片段（目标必须是支持集合内
// 的 exact 项名）。
func v27ChatMappingBody(source, target string) string {
	return `{"sourceModel":"` + source + `","sourceEndpointFamily":"chat_completions",` +
		`"targetSupportedModel":"` + target + `","targetEndpointFamily":"chat_completions"}`
}

// v27SetupMappedAccount 创建 createPayload 形态账户（支持项 gpt-4o-mini /
// gpt-4.1，单启用连接 gpt_openai_v1，检查模型 gpt-4o-mini）并经仅映射 PATCH
// 落一条 alias→gpt-4.1 映射，返回账户 id。
func v27SetupMappedAccount(t *testing.T, env *testEnv, name, alias string) string {
	t.Helper()
	id := w2PatchAccount(t, env, name)
	code, payload := w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody(alias, "gpt-4.1")+`]`)
	if code != http.StatusOK {
		t.Fatalf("映射落库 PATCH 应成功：%d %v", code, payload)
	}
	return id
}

// TestV27PatchConnectionsOnlyKeepsExistingMappings 钉住「仅提交 connections」
// 的 PATCH：patchFinalItems 必须前置加载库中现支持项集合（§11.6 既有映射对
// 最终连接 modes 重校验），不得因载荷缺支持项块而误拒；重校验通过后既有映射
// 原样保留。
func TestV27PatchConnectionsOnlyKeepsExistingMappings(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := v27SetupMappedAccount(t, env, "v27 仅连接补丁", "v27-conn-only-alias")

	code, payload := w2PatchBody(t, env, id,
		`"connections":[{"connectionPresetCode":"gpt_openai_v1","baseUrl":"https://api.openai.com/v1",`+
			`"endpointModes":["chat_json","chat_sse"],"enabled":true}]`)
	if code != http.StatusOK {
		t.Fatalf("仅连接 PATCH 应放行（既有映射重校验通过）：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = ? AND em.source_model = 'v27-conn-only-alias'
			AND sm.upstream_model = 'gpt-4.1'`, id); got != 1 {
		t.Fatalf("仅连接 PATCH 后既有映射应原样保留：%d", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?`, id); got != 2 {
		t.Fatalf("仅连接 PATCH 不得改动支持项集合：%d", got)
	}
}

// TestV27PatchMappingsOnlyWithDiffSaves 钉住「仅提交 modelMappings（与现值有
// 差异）」的 PATCH：映射单独保存对照库中现集合 diff（相等则幂等跳过），校验
// 面是库中现支持项集合 + 最终连接 modes——载荷不带支持项块也必须放行。
func TestV27PatchMappingsOnlyWithDiffSaves(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "v27 仅映射补丁")

	// 首次仅映射 PATCH：空集合 → 一条映射（diff 成立）。
	code, payload := w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody("v27-maps-only-a", "gpt-4.1")+`]`)
	if code != http.StatusOK {
		t.Fatalf("仅映射首次保存应放行：%d %v", code, payload)
	}
	if !containsChange(dataMap(t, payload)["changedFields"], "modelMappings") {
		t.Fatalf("首次映射保存应披露 modelMappings：%v", dataMap(t, payload)["changedFields"])
	}

	// 第二次仅映射 PATCH：整集合替换为另一条映射（diff 成立）。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody("v27-maps-only-b", "gpt-4o-mini")+`]`)
	if code != http.StatusOK {
		t.Fatalf("仅映射替换保存应放行：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = ?
			AND (em.source_model != 'v27-maps-only-b' OR sm.upstream_model != 'gpt-4o-mini')`, id); got != 0 {
		t.Fatalf("映射整集合替换应只保留新映射：%d", got)
	}

	// 幂等臂：同一集合再次提交 → 不变更、不回版本。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody("v27-maps-only-b", "gpt-4o-mini")+`]`)
	if code != http.StatusOK {
		t.Fatalf("幂等映射 PATCH 应放行：%d %v", code, payload)
	}
	if containsChange(dataMap(t, payload)["changedFields"], "modelMappings") {
		t.Fatalf("幂等映射 PATCH 不应披露变更：%v", dataMap(t, payload)["changedFields"])
	}
}

// TestV27PatchSupportSetSyntaxGates 钉住支持项集合语法门（§5.3）：纯通配集合
// 与空集合拒绝，且拒绝后库中集合原样保留。
func TestV27PatchSupportSetSyntaxGates(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "v27 语法门")

	// 纯通配集合：只有 prefix 项 → 无 exact 锚点拒绝。
	code, payload := w2PatchBody(t, env, id, `"supportedModels":[{"model":"gpt-4*","matchMode":"prefix"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("纯通配集合应拒绝：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "纯通配集合不允许保存") {
		t.Fatalf("纯通配拒绝文案应可归因：%v", payload["message"])
	}

	// 空集合在载荷解析层即拒（显式 [] 不得到达存储层；存储层空集合拒绝另见
	// TestBug0335ReplaceSupportedModelsEmptySetRejected）。
	code, payload = w2PatchBody(t, env, id, `"supportedModels":[]`)
	if code != http.StatusBadRequest {
		t.Fatalf("空集合应拒绝：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "参数无效") {
		t.Fatalf("空集合拒绝文案应可归因：%v", payload["message"])
	}

	// 两条拒绝臂都不落库。
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?`, id); got != 2 {
		t.Fatalf("被拒 PATCH 不应改动支持项集合：%d", got)
	}
}

// TestV27MappingShadowAndNaturalKeyGates 钉住映射源门（§6.2）：映射源与支持
// 项同名/通配重叠 → 409 account_public_model_conflict（不静默遮蔽直连）；同
// 一源名同族重复 → 自然键冲突 400。
func TestV27MappingShadowAndNaturalKeyGates(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "v27 遮蔽与自然键")

	// 遮蔽门：源名等于既有支持项名。
	code, payload := w2PatchBody(t, env, id, `"modelMappings":[`+v27ChatMappingBody("gpt-4o-mini", "gpt-4.1")+`]`)
	if code != http.StatusConflict {
		t.Fatalf("映射源与支持项重叠应 409：%d %v", code, payload)
	}
	if code, _ := payload["code"].(string); code != "account_public_model_conflict" {
		t.Fatalf("遮蔽门应携带 account_public_model_conflict 码：%v", payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "禁止映射遮蔽直连") {
		t.Fatalf("遮蔽门文案应可归因：%v", payload["message"])
	}

	// 自然键：同一源名同族两条不同目标。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[`+
		v27ChatMappingBody("v27-nk-alias", "gpt-4.1")+`,`+
		v27ChatMappingBody("v27-nk-alias", "gpt-4o-mini")+`]`)
	if code != http.StatusBadRequest {
		t.Fatalf("自然键冲突应 400：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "自然键冲突") {
		t.Fatalf("自然键冲突文案应可归因：%v", payload["message"])
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 0 {
		t.Fatalf("被拒 PATCH 不应落映射行：%d", got)
	}
}

// TestV27PatchShrinkThreeWays 钉住 PATCH 收缩三路（§11.6）：
//  1. 本次显式提交的映射引用被移除项 → 409 account_support_item_in_use 整单拒绝；
//  2. 未随单提交的遗留映射引用被移除项 → 级联删除并在 changedFields 披露；
//  3. 检查模型引用被删 → 模型测试账户未提交新检查模型则拒绝；连接测试账户
//     （媒体域恒连接测试）由后端按最终 exact 支持项重派生。
func TestV27PatchShrinkThreeWays(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	// 路一：显式映射引用被移除项 → 409，支持项与映射都原样保留。
	inUseID := v27SetupMappedAccount(t, env, "v27 收缩路一", "v27-shrink-inuse-alias")
	code, payload := w2PatchBody(t, env, inUseID,
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"modelMappings":[`+v27ChatMappingBody("v27-shrink-inuse-alias", "gpt-4.1")+`]`)
	if code != http.StatusConflict {
		t.Fatalf("收缩路一应 409：%d %v", code, payload)
	}
	if code, _ := payload["code"].(string); code != "account_support_item_in_use" {
		t.Fatalf("收缩路一应携带 account_support_item_in_use 码：%v", payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?`, inUseID); got != 2 {
		t.Fatalf("收缩路一整单拒绝，支持项应保持两项：%d", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, inUseID); got != 1 {
		t.Fatalf("收缩路一整单拒绝，映射应保留：%d", got)
	}

	// 路二：遗留映射引用被移除项 → 级联删除 + changedFields 披露。
	cascadeID := v27SetupMappedAccount(t, env, "v27 收缩路二", "v27-shrink-cascade-alias")
	code, payload = w2PatchBody(t, env, cascadeID, `"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}]`)
	if code != http.StatusOK {
		t.Fatalf("收缩路二应放行：%d %v", code, payload)
	}
	changed := dataMap(t, payload)["changedFields"]
	if !containsChange(changed, "supportedModels") || !containsChange(changed, "modelMappings") {
		t.Fatalf("收缩路二应披露 supportedModels 与级联的 modelMappings：%v", changed)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, cascadeID); got != 0 {
		t.Fatalf("收缩路二应级联删除遗留映射：%d", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?`, cascadeID); got != 1 {
		t.Fatalf("收缩路二支持项应收缩为一项：%d", got)
	}

	// 路三（模型测试拒绝）：chat 域对话形态账户收缩掉检查模型锚点且未提交新
	// 检查模型 → 400，检查模型不允许悬空。
	modelTestID := w2PatchAccount(t, env, "v27 收缩路三模型测试")
	code, payload = w2PatchBody(t, env, modelTestID, `"supportedModels":[{"model":"gpt-4.1","matchMode":"exact"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("收缩路三模型测试账户应拒绝：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "已从支持模型集合移除") {
		t.Fatalf("收缩路三拒绝文案应可归因：%v", payload["message"])
	}

	// 路三（连接测试重派生）：媒体域账户恒连接测试，收缩掉检查模型锚点时由
	// 后端按最终 exact 支持项重派生并披露。
	credentials := map[string]any{
		"api_key":  "sk-v27-shrink-ct",
		"base_url": "https://api.openai.com/v1",
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("v27 收缩路三连接测试", "gpt", "prof-gpt", "api_key", "image", credentials, []string{"images_json"}))
	if code != http.StatusCreated {
		t.Fatalf("媒体域账户创建：%d %v", code, payload)
	}
	connectionTestID := dataMap(t, payload)["id"].(string)
	// 先扩为两项（检查模型锚点 m-default 派生自首个 exact），再收缩掉锚点。
	code, payload = w2PatchBody(t, env, connectionTestID,
		`"supportedModels":[{"model":"m-default","matchMode":"exact"},{"model":"m-extra","matchMode":"exact"}]`)
	if code != http.StatusOK {
		t.Fatalf("媒体域账户扩集合应放行：%d %v", code, payload)
	}
	code, payload = w2PatchBody(t, env, connectionTestID, `"supportedModels":[{"model":"m-extra","matchMode":"exact"}]`)
	if code != http.StatusOK {
		t.Fatalf("连接测试账户收缩应重派生检查模型放行：%d %v", code, payload)
	}
	changed = dataMap(t, payload)["changedFields"]
	if !containsChange(changed, "healthCheckModel") {
		t.Fatalf("重派生应披露 healthCheckModel：%v", changed)
	}
	if got := env.queryCell(t, `SELECT sm.upstream_model FROM accounts a
		INNER JOIN account_supported_models sm ON sm.account_id = a.id AND sm.id = a.health_check_supported_model_id
		WHERE a.id = ?`, connectionTestID); got != "m-extra" {
		t.Fatalf("检查模型应重派生到最终首个 exact 项 m-extra：%v", got)
	}
}

// TestV27MediaImagesPairMappingWrite 钉住 10 pair 矩阵的媒体族写臂（§6.2）：
// image 域账户 images→images 同族改名映射放行；矩阵外组合（chat_completions
// → images）按协议矩阵门拒绝。
func TestV27MediaImagesPairMappingWrite(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	credentials := map[string]any{
		"api_key":  "sk-v27-images-pair",
		"base_url": "https://api.openai.com/v1",
	}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("v27 媒体映射账户", "gpt", "prof-gpt", "api_key", "image", credentials, []string{"images_json"}))
	if code != http.StatusCreated {
		t.Fatalf("媒体域账户创建：%d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	// images→images（pair #8）：image 域一致 + 媒体族无 mode 门 → 放行。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"img-alias",`+
		`"sourceEndpointFamily":"images","targetSupportedModel":"m-default","targetEndpointFamily":"images"}]`)
	if code != http.StatusOK {
		t.Fatalf("images→images 同族改名映射应放行：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = ? AND em.source_model = 'img-alias'
			AND em.source_endpoint_family = 'images' AND em.target_endpoint_family = 'images'
			AND sm.upstream_model = 'm-default'`, id); got != 1 {
		t.Fatalf("媒体族映射应落库且目标解析到支持项：%d", got)
	}

	// 矩阵外组合：chat_completions → images 不在 10 pair 表内 → 400。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"img-bad",`+
		`"sourceEndpointFamily":"chat_completions","targetSupportedModel":"m-default","targetEndpointFamily":"images"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("矩阵外组合应拒绝：%d %v", code, payload)
	}
	if message, _ := payload["message"].(string); !strings.Contains(message, "协议矩阵外组合") {
		t.Fatalf("矩阵外拒绝文案应可归因：%v", payload["message"])
	}
}

// TestV27CloneCarriesItemsAndMappings 钉住克隆语义（§11.2）：克隆体按载荷
// （clone-context 回显的支持项与映射）写入，支持项带 {model, matchMode}，映
// 射目标按克隆体自身最终支持项集合重新解析，检查模型沿用源账户名字。
func TestV27CloneCarriesItemsAndMappings(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	sourceID := v27SetupMappedAccount(t, env, "v27 克隆源", "v27-clone-alias")

	cloneCredentials := map[string]any{
		"api_key":  "sk-v27-clone-dst",
		"base_url": "https://api.openai.com/v1",
	}
	// 克隆载荷复刻 clone-context 回显形态：支持项对象数组 + 映射对象数组
	//（目标连接无载荷维度，§6 单连接契约）。
	cloneBody := map[string]any{
		"providerCode":              "gpt",
		"providerProtocolProfileId": "prof-gpt",
		"name":                      "v27 克隆体",
		"type":                      "api_key",
		"capabilityDomain":          "chat",
		"credentials":               cloneCredentials,
		"supportedModels":           testSupportModelObjects("gpt-4o-mini", "gpt-4.1"),
		"status":                    "active",
		"cloneSourceId":             sourceID,
		"modelMappings": []any{map[string]any{
			"sourceModel":          "v27-clone-alias",
			"sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "gpt-4.1",
			"targetEndpointFamily": "chat_completions",
		}},
	}
	cloneRaw, marshalErr := json.Marshal(cloneBody)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(cloneRaw))
	if code != http.StatusCreated {
		t.Fatalf("克隆创建应成功：%d %v", code, payload)
	}
	cloneID := dataMap(t, payload)["id"].(string)

	// 支持项：两项均 exact（克隆载荷字符串形态默认 exact）。
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models
		WHERE account_id = ? AND match_mode = 'exact'
			AND upstream_model IN ('gpt-4o-mini','gpt-4.1')`, cloneID); got != 2 {
		t.Fatalf("克隆体应携带两项 exact 支持项：%d", got)
	}
	// 映射：目标按克隆体自身支持项集合重新解析（克隆体行 id ≠ 源账户行 id）。
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings em
		INNER JOIN account_supported_models sm ON sm.account_id = em.account_id
			AND sm.id = em.target_supported_model_id
		WHERE em.account_id = ? AND em.source_model = 'v27-clone-alias'
			AND em.source_endpoint_family = 'chat_completions'
			AND sm.upstream_model = 'gpt-4.1'`, cloneID); got != 1 {
		t.Fatalf("克隆体映射应按自身支持项重新解析落库：%d", got)
	}
	// 检查模型：未提交时沿用源账户名字，引用指向克隆体自己的支持项行。
	if got := env.queryCell(t, `SELECT sm.upstream_model FROM accounts a
		INNER JOIN account_supported_models sm ON sm.account_id = a.id AND sm.id = a.health_check_supported_model_id
		WHERE a.id = ?`, cloneID); got != "gpt-4o-mini" {
		t.Fatalf("克隆体检查模型应沿用源名字并解析到自身支持项：%v", got)
	}
	// 源账户行不被克隆动作改动。
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?`, sourceID); got != 2 {
		t.Fatalf("源账户支持项应保持不变：%d", got)
	}
}

// TestV27PatchSupportModeEditIsRenameCascade 钉住「支持项改 match_mode」的真实
// 语义（§5.2/§11.6）：prefix 名字必须带末尾星号、exact 禁止星号，因此同一
// 名字不可能原地改模式——用户改模式必然是改名（移除旧项 + 新增新项），未随单
// 提交的遗留映射按「引用被移除项 → 级联删除并披露」处理，不留下悬空映射。
func TestV27PatchSupportModeEditIsRenameCascade(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	credentials := map[string]any{
		"api_key":  "sk-v27-mode-edit",
		"base_url": "https://api.openai.com/v1",
	}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		m2CreateBody("v27 改模式即改名", "gpt", "prof-gpt", "api_key", "image", credentials, []string{"images_json"}))
	if code != http.StatusCreated {
		t.Fatalf("媒体域账户创建：%d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)

	// 先扩两项再落一条指向 m-default 的精确映射。
	code, payload = w2PatchBody(t, env, id, `"supportedModels":[{"model":"m-default","matchMode":"exact"},`+
		`{"model":"m-anchor","matchMode":"exact"}]`)
	if code != http.StatusOK {
		t.Fatalf("扩集合应放行：%d %v", code, payload)
	}
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"img-alias",`+
		`"sourceEndpointFamily":"images","targetSupportedModel":"m-default","targetEndpointFamily":"images"}]`)
	if code != http.StatusOK {
		t.Fatalf("精确源→精确目标映射应放行：%d %v", code, payload)
	}

	// 把目标改成 prefix（必然改名 m-default → m-default*）：遗留映射引用被移除
	// 项 → 级联删除并在 changedFields 披露，不悬空、不静默保留。
	code, payload = w2PatchBody(t, env, id, `"supportedModels":[{"model":"m-anchor","matchMode":"exact"},`+
		`{"model":"m-default*","matchMode":"prefix"}]`)
	if code != http.StatusOK {
		t.Fatalf("改模式（改名）应放行并级联：%d %v", code, payload)
	}
	changed := dataMap(t, payload)["changedFields"]
	if !containsChange(changed, "modelMappings") {
		t.Fatalf("级联删除应披露 modelMappings：%v", changed)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 0 {
		t.Fatalf("引用被移除支持项的遗留映射应级联删除：%d", got)
	}
	if got := env.queryCell(t, `SELECT sm.match_mode FROM accounts a
		INNER JOIN account_supported_models sm ON sm.account_id = a.id AND sm.id = a.health_check_supported_model_id
		WHERE a.id = ?`, id); got != "exact" {
		t.Fatalf("检查模型必须仍是 exact 支持项：%v", got)
	}
}
