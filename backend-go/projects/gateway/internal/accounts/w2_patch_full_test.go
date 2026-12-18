package accounts

// W2 PATCH 全字段链路测试：credentials 覆盖与 patch（null 删键）、余额查询
// 配置、代理与分组重绑、可用性时间表、状态与失败态清理、探测开关传播的
// owner 路径（patch.go + routes.go patchBody）。

import (
	"net/http"
	"strings"
	"testing"
)

// w2PatchAccount 创建一个可修补的账户并返回 id。
func w2PatchAccount(t *testing.T, env *testEnv, name string) string {
	t.Helper()
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", createPayload(name))
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %v", name, code, payload)
	}
	return dataMap(t, payload)["id"].(string)
}

func TestW2PatchCredentialsOverrideAndNullDelete(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "凭据补丁")

	// credentials 全量覆盖。
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"credentials":{"api_key":"sk-new-key-987654","base_url":"https://api.openai.com/v1"}}`)
	if code != http.StatusOK {
		t.Fatalf("credentials 覆盖: %d %v", code, payload)
	}
	var sealed string
	if err := env.db.QueryRow(`SELECT credentials_encrypted FROM accounts WHERE id = $1`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	var credentials Credentials
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	if credentials["api_key"] != "sk-new-key-987654" {
		t.Fatalf("覆盖后 api_key 不一致：%v", credentials["api_key"])
	}

	// credentialsPatch：写 notes 字段并删除一个键（null 删键语义）。
	code, payload = w2PatchBody(t, env, id, `"credentialsPatch":{"base_url":"https://api.openai.com/v2","notes":null}`)
	if code != http.StatusOK {
		t.Fatalf("credentialsPatch: %d %v", code, payload)
	}
	if err := env.db.QueryRow(`SELECT credentials_encrypted FROM accounts WHERE id = $1`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	credentials = Credentials{}
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	if credentials["base_url"] != "https://api.openai.com/v2" {
		t.Fatalf("patch 后 base_url 不一致：%v", credentials["base_url"])
	}
	if _, exists := credentials["notes"]; exists {
		t.Fatalf("null 键应被删除：%v", credentials)
	}

	// credentials 与 credentialsPatch 互斥。
	code, payload = w2PatchBody(t, env, id, `"credentials":{"api_key":"a"},"credentialsPatch":{"api_key":"b"}`)
	if code != http.StatusBadRequest || payload["message"] != "credentials 与 credentialsPatch 不能同时提交" {
		t.Fatalf("互斥校验：%d %v", code, payload)
	}
}

func TestW2PatchBalanceAndProxyAndGroup(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	seedProxyPoolFixture(t, env, adminID, "pp-patch", "补丁代理", true, "", "pool-patch", "补丁池", "round_robin", true, true, 0, 1)
	seedProxyPoolFixture(t, env, adminID, "pp-patch-disabled", "停用代理", true, "", "pool-patch-disabled", "停用池", "round_robin", false, true, 0, 1)
	// 第二个 openai 分组用于换绑。
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-patch-b', ?, '补丁分组B', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, adminID)
	id := w2PatchAccount(t, env, "综合补丁")

	// 余额查询开启 + 自定义配置。
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"balanceQueryEnabled":true,"balanceQueryConfig":{"adapter":"builtin","intervalMinutes":7}}`)
	if code != http.StatusOK {
		t.Fatalf("余额开启: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if !containsChange(data["changedFields"], "balanceQueryEnabled") || !containsChange(data["changedFields"], "balanceQueryConfig") {
		t.Fatalf("余额字段未列入变更：%v", data["changedFields"])
	}
	if got := env.queryCell(t, `SELECT balance_query_enabled FROM accounts WHERE id = ?`, id); got != "1" {
		t.Fatalf("余额开关未落库：%s", got)
	}

	// 代理池设置与置空。
	code, _ = w2PatchBody(t, env, id, `"proxyPoolId":"pool-patch"`)
	if code != http.StatusOK {
		t.Fatalf("代理池设置: %d", code)
	}
	if got := env.queryCell(t, `SELECT proxy_pool_id FROM accounts WHERE id = ?`, id); got != "pool-patch" {
		t.Fatalf("代理池未绑定：%s", got)
	}
	// PATCH 置空代理池（proxyPoolId: null）必须真实移除行内绑定。
	code, payload = w2PatchBody(t, env, id, `"proxyPoolId":null`)
	if code != http.StatusOK {
		t.Fatalf("代理池置空: %d %v", code, payload)
	}
	if !containsChange(dataMap(t, payload)["changedFields"], "proxyPoolId") {
		t.Fatalf("置空应列入变更：%v", dataMap(t, payload)["changedFields"])
	}
	if got := env.queryCell(t, `SELECT COALESCE(proxy_pool_id,'') FROM accounts WHERE id = ?`, id); got != "" {
		t.Fatalf("置空后代理池应移除：%s", got)
	}
	// 停用代理池拒绝绑定（读取实时修订号）。
	code, payload = w2PatchBody(t, env, id, `"proxyPoolId":"pool-patch-disabled"`)
	if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "代理池已停用") {
		t.Fatalf("停用代理池应拒绝：%d %v", code, payload)
	}
	// 已退役直接代理键定制拒绝。
	code, payload = w2PatchBody(t, env, id, `"proxyProfileId":"pp-patch"`)
	if code != http.StatusBadRequest || payload["message"] != accountProxyProfileRetiredMessage {
		t.Fatalf("proxyProfileId 应定制拒绝：%d %v", code, payload)
	}

	// 分组换绑：绑定到补丁分组 B 并校验 group_accounts。
	code, payload = w2PatchBody(t, env, id, `"groupId":"grp-patch-b"`)
	if code != http.StatusOK {
		t.Fatalf("分组换绑: %d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM group_accounts WHERE account_id = ? AND group_id = 'grp-patch-b'`, id) != 1 {
		t.Fatal("新分组绑定缺失")
	}
	// 组无 provider 维度（设计 §8）：旧 provider_code 值不同的同 owner 分组
	// 可绑定（跨供应商拒绝臂随维度拆除退役）。
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-patch-gpt2', ?, '其他供应商分组2', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, adminID)
	code, payload = w2PatchBody(t, env, id, `"groupId":"grp-patch-gpt2"`)
	if code != http.StatusOK {
		t.Fatalf("同 owner 分组应可绑定：%d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM group_accounts WHERE account_id = ? AND group_id = 'grp-patch-gpt2'`, id) != 1 {
		t.Fatal("新分组绑定缺失")
	}
}

// w2PatchBody 注入账户的实时修订号后提交 PATCH（消除测试内手算修订号）。
func w2PatchBody(t *testing.T, env *testEnv, id, fields string) (int, map[string]any) {
	t.Helper()
	revision := env.queryCell(t, `SELECT config_revision FROM accounts WHERE id = ?`, id)
	body := `{"expectedConfigRevision":` + revision + `,` + fields + `}`
	return env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id, body)
}

// containsChange 断言 changedFields 数组包含指定字段。
func containsChange(raw any, field string) bool {
	list, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		if item.(string) == field {
			return true
		}
	}
	return false
}

func TestW2PatchScheduleStatusAndFailureClear(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "状态补丁")

	// 可用性时间表：always-allow（复用 m09 契约窗口）保持 active 并写入计划。
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"availabilitySchedule":`+alwaysAllowSchedule+`}`)
	if code != http.StatusOK {
		t.Fatalf("时间表补丁: %d %v", code, payload)
	}
	if !containsChange(dataMap(t, payload)["changedFields"], "availabilitySchedule") {
		t.Fatalf("时间表未列入变更：%v", dataMap(t, payload)["changedFields"])
	}
	if got := env.queryCell(t, `SELECT COALESCE(availability_schedule_json,'') FROM accounts WHERE id = ?`, id); got == "" {
		t.Fatal("时间表未落库")
	}

	// 可用性时间表置空（availabilitySchedule:null → NormalizeSchedule(nil) 落
	// NULL；BUG-0291 同类审计补的清空臂覆盖）。
	code, payload = w2PatchBody(t, env, id, `"availabilitySchedule":null`)
	if code != http.StatusOK {
		t.Fatalf("时间表置空: %d %v", code, payload)
	}
	if !containsChange(dataMap(t, payload)["changedFields"], "availabilitySchedule") {
		t.Fatalf("置空未列入变更：%v", dataMap(t, payload)["changedFields"])
	}
	if got := env.queryCell(t, `SELECT COALESCE(availability_schedule_json,'') FROM accounts WHERE id = ?`, id); got != "" {
		t.Fatalf("置空后时间表应清除：%s", got)
	}

	// 状态置为 cooldown 并预置失败痕迹，然后 clearFailureState 清理。
	env.exec(t, `UPDATE accounts SET status = 'cooldown', cooldown_until = '2030-01-01T00:00:00Z',
		last_error_code = 'upstream_5xx', last_error_message = 'boom', health_check_failure_count = 3,
		health_check_failure_started_at = '2026-01-01T00:00:00Z' WHERE id = ?`, id)
	code, payload = w2PatchBody(t, env, id, `"clearFailureState":true`)
	if code != http.StatusOK {
		t.Fatalf("失败态清理: %d %v", code, payload)
	}
	if !containsChange(dataMap(t, payload)["changedFields"], "clearFailureState") {
		t.Fatalf("清理未列入变更：%v", dataMap(t, payload)["changedFields"])
	}
	row := env.queryCell(t, `SELECT COALESCE(cooldown_until,'')||'|'||COALESCE(last_error_code,'')||'|'||health_check_failure_count FROM accounts WHERE id = ?`, id)
	if row != "||0" {
		t.Fatalf("失败痕迹未清理：%s", row)
	}

	// status 更新：schedulable 自 T91-3 起由状态派生（disabled ⇒ 0），不再随
	// 请求体提交。
	code, payload = w2PatchBody(t, env, id, `"status":"disabled"`)
	if code != http.StatusOK {
		t.Fatalf("状态补丁: %d %v", code, payload)
	}
	row = env.queryCell(t, `SELECT status||'|'||schedulable FROM accounts WHERE id = ?`, id)
	if row != "disabled|0" {
		t.Fatalf("状态未落库：%s", row)
	}

	// 临时不可用探测开关。
	code, payload = w2PatchBody(t, env, id, `"temporaryUnavailableContinuousProbeEnabled":false`)
	if code != http.StatusOK {
		t.Fatalf("探测开关: %d %v", code, payload)
	}
}

func TestW2PatchExpiryChangeDisablesExpired(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "过期补丁")

	// 过去时间到期：自动停用链（与批量链一致的语义）。
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"accountExpiresAt":"2020-01-01T00:00:00Z"}`)
	if code != http.StatusOK {
		t.Fatalf("到期补丁: %d %v", code, payload)
	}
	row := env.queryCell(t, `SELECT status||'|'||schedulable||'|'||COALESCE(last_error_code,'') FROM accounts WHERE id = ?`, id)
	if row != "disabled|0|account_expired" {
		t.Fatalf("过期自动停用链不一致：%s", row)
	}
	// 置 null 清除到期时间。
	code, payload = w2PatchBody(t, env, id, `"accountExpiresAt":null`)
	if code != http.StatusOK {
		t.Fatalf("到期清空: %d %v", code, payload)
	}
	if got := env.queryCell(t, `SELECT COALESCE(account_expires_at,'') FROM accounts WHERE id = ?`, id); got != "" {
		t.Fatalf("到期时间未清空：%s", got)
	}
}

func TestW2PatchSupportedModelsAndMappings(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "模型补丁")
	// v27（设计 §6/§8）：映射目标连接是账户唯一启用连接（payload 不携带
	// preset），target 是支持项名字；映射源不得与支持项同名/通配重叠（§6.2），
	// 源用别名 alias-41。T52 门禁：映射 target 必须落在本次 PATCH 生效后的
	// 支持模型集合内，因此 supportedModels 变更为只增不删（保留 gpt-4o-mini
	// 作为映射 target）。
	env.seedAccountConnection(t, id, "gpt_openai_v1", "gpt-4o-mini")

	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"supportedModels":[{"model":"gpt-4.1","matchMode":"exact"},{"model":"gpt-4o","matchMode":"exact"},{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4.1",
		"modelMappings":[{"sourceModel":"alias-41","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"chat_completions","enabled":false}]}`)
	if code != http.StatusOK {
		t.Fatalf("模型补丁: %d %v", code, payload)
	}
	changed := dataMap(t, payload)["changedFields"]
	for _, field := range []string{"supportedModels", "healthCheckModel", "modelMappings"} {
		if !containsChange(changed, field) {
			t.Fatalf("变更缺少 %s：%v", field, changed)
		}
	}
	if env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE account_id = ?
		AND upstream_model = 'gpt-4.1'`, id) != 1 {
		t.Fatal("支持模型未落库")
	}
	var enabled int
	if err := env.db.QueryRow(`SELECT account_entry_mappings.enabled FROM account_entry_mappings
		WHERE account_id = $1 AND source_model = 'alias-41'`, id).Scan(&enabled); err != nil {
		t.Fatalf("映射未落库：%v", err)
	}
	if enabled != 0 {
		t.Fatalf("映射 enabled 标志不一致：%d", enabled)
	}

	// PATCH 面不重复支持模型池断言（目录端口直通）：替换映射并以落库为准。
	// v27 §6.2 文本族可执行性依赖目标连接启用对应 mode：协议单选后账户只有
	// 所选协议（缺省 Chat Completions）的形态，同族改名映射只能在协议内替换；
	// 跨协议（responses 源族）映射在 Chat Completions 账户上必须被拒绝。
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"alias-41-r","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusOK {
		t.Fatalf("映射替换: %d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ? AND source_model = 'alias-41-r'`, id) != 1 {
		t.Fatal("替换映射未落库")
	}
	if env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ? AND source_model = 'alias-41'`, id) != 0 {
		t.Fatal("旧映射应被替换")
	}
	code, payload = w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"alias-41-x","sourceEndpointFamily":"responses","targetSupportedModel":"gpt-4o-mini","targetEndpointFamily":"responses"}]`)
	if code != http.StatusBadRequest || !strings.Contains(payload["message"].(string), "Responses") {
		t.Fatalf("Chat Completions 账户的 responses 映射应按目标连接缺 Responses 形态拒绝：%d %v", code, payload)
	}
}

func TestW2PatchTagReplaceAndLabels(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "标签补丁")

	// 全量 PATCH 面也能替换标签。
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":1,"tags":["新标签一","新标签二"]}`)
	if code != http.StatusOK {
		t.Fatalf("标签补丁: %d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_tag_bindings WHERE account_id = ?`, id) != 2 {
		t.Fatal("标签绑定数量不一致")
	}
	// 清空。
	code, payload = w2PatchBody(t, env, id, `"tags":[]`)
	if code != http.StatusOK {
		t.Fatalf("标签清空: %d %v", code, payload)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_tag_bindings WHERE account_id = ?`, id) != 0 {
		t.Fatal("标签未清空")
	}

	// accountPatchChangeLabel 覆盖主要字段文案。
	labels := map[string]string{
		"name": "名称", "notes": "备注", "credentials": "凭据", "status": "状态",
		"concurrencyLimit": "并发限制", "priority": "优先级", "tags": "标签",
		"proxyPoolId": "代理池", "schedulable": "参与调度", "groupId": "绑定分组",
		"balanceQueryEnabled": "余额查询", "clearFailureState": "异常恢复",
	}
	for field, want := range labels {
		if got := accountPatchChangeLabel(field); got != want {
			t.Fatalf("字段 %s 文案不一致：%q (期望 %q)", field, got, want)
		}
	}
	if got := accountPatchChangeLabel("mystery"); got == "" {
		t.Fatal("未知字段应有回退文案")
	}
}
