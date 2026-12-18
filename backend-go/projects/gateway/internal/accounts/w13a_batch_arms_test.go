package accounts

// w13a batch.go 未覆盖臂补齐：批量更新的字段矩阵（凭据覆盖、健康检查模型/
// 形态、模型映射、代理解析、优先级互斥、过期时间、时间计划、备注、调度列）
// 与 batchUpdateBody/validateBatchUpdateValue 解析臂、错误类型与批次副作用。

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"
)

// w13aBatchAccounts 建一对可批量编辑的 openai 账户，返回目标列表。
func w13aBatchAccounts(t *testing.T, env *testEnv, suffix string) (adminID string, targets []BatchUpdateTarget) {
	t.Helper()
	adminID = env.login(t, "root", "root-pass", "super_admin")
	env.seedAccount(t, "acc-w13a-b1"+suffix, adminID, "w13a-b1"+suffix, "active")
	env.seedAccount(t, "acc-w13a-b2"+suffix, adminID, "w13a-b2"+suffix, "active")
	env.seedSupportItem(t, "acc-w13a-b1"+suffix, "gpt-4o-mini")
	env.seedSupportItem(t, "acc-w13a-b2"+suffix, "gpt-4o-mini")
	// 凭据覆盖批次的归一化要求 base_url 与账户唯一连接事实，种子里补全。
	for _, id := range []string{"acc-w13a-b1" + suffix, "acc-w13a-b2" + suffix} {
		sealed, err := EncryptJSON(testSecret, Credentials{"api_key": "sk-w13a-" + id, "base_url": "https://api.openai.com/v1"})
		if err != nil {
			t.Fatal(err)
		}
		env.exec(t, `UPDATE accounts SET credentials_encrypted = ? WHERE id = ?`, sealed, id)
		env.seedAccountConnection(t, id, "gpt_openai_v1")
		env.exec(t, `UPDATE accounts SET health_check_connection_id = ? WHERE id = ?`,
			"conn-"+id+"-gpt_openai_v1", id)
	}
	revision := func(id string) int64 {
		var revision int64
		if err := env.db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, id).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	targets = []BatchUpdateTarget{
		{AccountID: "acc-w13a-b1" + suffix, ConfigRevision: revision("acc-w13a-b1" + suffix)},
		{AccountID: "acc-w13a-b2" + suffix, ConfigRevision: revision("acc-w13a-b2" + suffix)},
	}
	return adminID, targets
}

func TestW13ABatchUpdateFieldMatrix(t *testing.T) {
	env := newTestEnv(t)
	adminID, targets := w13aBatchAccounts(t, env, "")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	field := func(name string, value any) BatchUpdateField {
		return BatchUpdateField{Enabled: true, Value: value}
	}

	// 基础字段矩阵：并发、优先级、备注、降级备用、过期清除。
	result, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"concurrencyLimit": field("concurrencyLimit", float64(9)),
			"priority":         field("priority", float64(3)),
			"notes":            field("notes", "w13a 批量备注"),
			"fallbackEnabled":  field("fallbackEnabled", true),
			"accountExpiresAt": field("accountExpiresAt", nil),
			"tags":             field("tags", []any{"w13a-batch-tag"}),
		},
	}, scope)
	if err != nil {
		t.Fatalf("基础批量应成功：%v", err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("批量结果项不一致：%+v", result.Items)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE concurrency_limit = 9`); got != 2 {
		t.Fatalf("并发限制应批量落库：%d", got)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE notes = 'w13a 批量备注'`); got != 2 {
		t.Fatalf("备注应批量落库：%d", got)
	}

	// 后续批次都需要最新版本号。
	refresh := func() {
		t.Helper()
		for index := range targets {
			var revision int64
			if err := env.db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, targets[index].AccountID).Scan(&revision); err != nil {
				t.Fatal(err)
			}
			targets[index].ConfigRevision = revision
		}
	}

	// 超级优先 + 降级备用同开 → 拒绝（batch.go 1235-1237 else 臂）。
	refresh()
	_, err = env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"superPriorityEnabled": field("superPriorityEnabled", true),
			"fallbackEnabled":      field("fallbackEnabled", true),
		},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "超级优先和降级备用不能同时开启") {
		t.Fatalf("超级优先+降级应拒绝：%v", err)
	}
	// 单开超级优先：已在开启降级的行上自动关闭降级（互斥的自动让位臂）。
	refresh()
	_, err = env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"superPriorityEnabled": field("superPriorityEnabled", true),
		},
	}, scope)
	if err != nil {
		t.Fatalf("单开超级优先应成功：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE super_priority_enabled = 1 AND fallback_enabled = 0`); got != 2 {
		t.Fatalf("超级优先应自动关闭降级：%d", got)
	}

	// 时间计划：非法值（错误文案换牌）与合法值（含下一检查点）。
	refresh()
	_, err = env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"availabilitySchedule": field("availabilitySchedule", "bogus"),
		},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "账户时间计划") {
		t.Fatalf("非法时间计划应换牌报错：%v", err)
	}
	refresh()
	validSchedule := map[string]any{
		"enabled": true, "timezone": "UTC", "mode": "allow_windows",
		"windows": []any{map[string]any{"daysOfWeek": []any{float64(1), float64(2), float64(3), float64(4), float64(5), float64(6), float64(7)}, "start": "09:00", "end": "18:00"}},
	}
	refresh()
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"availabilitySchedule": field("availabilitySchedule", validSchedule),
		},
	}, scope); err != nil {
		t.Fatalf("合法时间计划应成功：%v", err)
	}

	// 代理池：不存在/停用拒绝，启用池生效，null 清除。
	refresh()
	_, err = env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"proxyPoolId": field("proxyPoolId", "pool-w13a-none"),
		},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "代理池不存在") {
		t.Fatalf("缺失代理池应拒绝：%v", err)
	}
	seedProxyPoolFixture(t, env, adminID, "prof-w13a-batch", "w13a-batch-proxy", true, "", "pool-w13a-batch", "w13a-batch-pool", "round_robin", true, true, 0, 1)
	refresh()
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"proxyPoolId": field("proxyPoolId", "pool-w13a-batch"),
		},
	}, scope); err != nil {
		t.Fatalf("启用代理池应生效：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE proxy_pool_id = 'pool-w13a-batch'`); got != 2 {
		t.Fatalf("代理池应批量绑定：%d", got)
	}

	// 模型配置：检查模型越界拒绝（不在最终支持模型集合）。
	refresh()
	_, err = env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"healthCheckModel": field("healthCheckModel", "gpt-x"),
		},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "检查模型必须属于最终支持模型") {
		t.Fatalf("检查模型越界应拒绝：%v", err)
	}

	// 凭据覆盖：支持模型 + 服务分层 + 推理力度。supportedModels 为 v2 对象
	// 数组（73b1cb8b1 §11.5；字符串数组批量 wire 已退役）；端点形态自动派生，
	// 不再是批量可编辑字段。
	refresh()
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{
			"supportedModels": field("supportedModels", []any{
				map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
				map[string]any{"model": "gpt-4.1", "matchMode": "exact"},
			}),
			"healthCheckModel":        field("healthCheckModel", "gpt-4.1"),
			"serviceTierOverride":     field("serviceTierOverride", "flex"),
			"reasoningEffortOverride": field("reasoningEffortOverride", "high"),
		},
	}, scope); err != nil {
		t.Fatalf("模型配置批量应成功：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE upstream_model = 'gpt-4.1'`); got != 2 {
		t.Fatalf("支持模型应批量替换：%d", got)
	}
	sealed := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, "acc-w13a-b1")
	credentials := Credentials{}
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatal(err)
	}
	if credentials["service_tier_override"] != "flex" || credentials["reasoning_effort_override"] != "high" {
		t.Fatalf("凭据覆盖应落库：%v", credentials)
	}
}

func TestW13ABatchUpdateValidationArms(t *testing.T) {
	env := newTestEnv(t)
	adminID, targets := w13aBatchAccounts(t, env, "v")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	enabled := BatchUpdateField{Enabled: true, Value: true}

	// 目标断言：数量不足 / 重复 / 版本非法。
	if err := assertBatchTargets(nil); err == nil {
		t.Fatal("空目标应拒绝")
	}
	if err := assertBatchTargets([]BatchUpdateTarget{
		{AccountID: "a", ConfigRevision: 1}, {AccountID: "a", ConfigRevision: 1},
	}); err == nil {
		t.Fatal("重复目标应拒绝")
	}
	if err := assertBatchTargets([]BatchUpdateTarget{
		{AccountID: "a", ConfigRevision: 0}, {AccountID: "b", ConfigRevision: 1},
	}); err == nil {
		t.Fatal("非法版本应拒绝")
	}
	// 更新为空。
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{Targets: targets, Updates: map[string]BatchUpdateField{}}, scope); err == nil {
		t.Fatal("空更新应拒绝")
	}
	// 模型配置跨签名：两个不同供应商档案的账户不能批量覆盖模型字段。
	env.seedAccount(t, "acc-w13a-b1x", adminID, "w13a-b1x", "active")
	env.seedAccount(t, "acc-w13a-b2x", adminID, "w13a-b2x", "active")
	revision := func(id string) int64 {
		var value int64
		if err := env.db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	mixed := []BatchUpdateTarget{
		{AccountID: "acc-w13a-b1x", ConfigRevision: revision("acc-w13a-b1x")},
		{AccountID: "acc-w13a-b2x", ConfigRevision: revision("acc-w13a-b2x")},
	}
	// seedAccount 全部落在 gpt，第二账户改成另一家真实厂商（anthropic）：
	// 连接驱动身份唯一载体 connection_driver_code（vendor_code 列已随 revision 45
	// 退役），协议签名与 gpt 不同。
	env.exec(t, `UPDATE accounts SET connection_driver_code = 'anthropic'
		WHERE id = 'acc-w13a-b2x'`)
	_, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: mixed,
		Updates: map[string]BatchUpdateField{
			"supportedModels": {Enabled: true, Value: []any{"gpt-4o-mini"}},
		},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "模型与协议配置只能批量覆盖") {
		t.Fatalf("跨签名模型批量应拒绝：%v", err)
	}

	// 过期套餐触发自动停用运行态。
	future := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	_, targets2 := w13aBatchAccounts(t, env, "e")
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets2,
		Updates: map[string]BatchUpdateField{
			"accountExpiresAt": {Enabled: true, Value: future},
		},
	}, scope); err != nil {
		t.Fatalf("过期套餐批量应成功：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE status = 'disabled' AND last_error_code = 'account_expired'`); got != 2 {
		t.Fatalf("过期应自动停用：%d", got)
	}
	_ = enabled
}

// TestW13ABatchModelConfigRequiresSameProtocolFace 单协议（2026-12-01）：同一连接
// preset 可同时服务 Chat Completions 与 Responses 账户，模型与协议配置只对同协议
// 账户开放批量覆盖——协议不同拒绝整批（供应商/能力域/preset 均相同也一样），
// 协议相同照常成功。
func TestW13ABatchModelConfigRequiresSameProtocolFace(t *testing.T) {
	env := newTestEnv(t)
	adminID, _ := w13aBatchAccounts(t, env, "p")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	revision := func(id string) int64 {
		var value int64
		if err := env.db.QueryRow(`SELECT config_revision FROM accounts WHERE id = $1`, id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	models := BatchUpdateField{Enabled: true, Value: []any{
		map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
	}}
	mixed := []BatchUpdateTarget{
		{AccountID: "acc-w13a-b1p", ConfigRevision: revision("acc-w13a-b1p")},
		{AccountID: "acc-w13a-b2p", ConfigRevision: revision("acc-w13a-b2p")},
	}

	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions' WHERE id = 'acc-w13a-b1p'`)
	env.exec(t, `UPDATE accounts SET protocol_face = 'responses' WHERE id = 'acc-w13a-b2p'`)
	_, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: mixed,
		Updates: map[string]BatchUpdateField{"supportedModels": models},
	}, scope)
	if err == nil || !strings.Contains(err.Error(), "模型与协议配置只能批量覆盖") {
		t.Fatalf("同 preset 不同协议的模型批量应拒绝：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM accounts WHERE id = 'acc-w13a-b1p'
		AND NOT EXISTS (SELECT 1 FROM account_supported_models WHERE account_id = 'acc-w13a-b1p')`); got != 0 {
		t.Fatal("被拒绝的批次不得改动任何账户")
	}

	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions' WHERE id = 'acc-w13a-b2p'`)
	mixed[1].ConfigRevision = revision("acc-w13a-b2p")
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: mixed,
		Updates: map[string]BatchUpdateField{"supportedModels": models},
	}, scope); err != nil {
		t.Fatalf("同协议模型批量应成功：%v", err)
	}
}

func TestW13ABatchUpdateBodyAndValueValidation(t *testing.T) {
	// batchUpdateBody：未知键、目标缺失、非法目标、非法更新。
	if _, message := batchUpdateBody(map[string]any{"bogus": 1}); message == "" {
		t.Fatal("未知键应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{}); message == "" {
		t.Fatal("缺 targets 应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{"targets": []any{}}); message == "" {
		t.Fatal("目标过少应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{"targets": []any{"x"}}); message == "" {
		t.Fatal("目标非对象应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{"targets": []any{
		map[string]any{"accountId": "a", "bogus": 1}, map[string]any{"accountId": "b", "configRevision": float64(1)},
	}}); message == "" {
		t.Fatal("目标未知键应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{"targets": []any{
		map[string]any{"accountId": "a", "configRevision": float64(0)}, map[string]any{"accountId": "b", "configRevision": float64(1)},
	}}); message == "" {
		t.Fatal("非法版本应拒绝")
	}
	if _, message := batchUpdateBody(map[string]any{"targets": []any{
		map[string]any{"accountId": "a", "configRevision": float64(1)}, map[string]any{"accountId": "a", "configRevision": float64(1)},
	}}); message == "" {
		t.Fatal("重复目标应拒绝")
	}
	base := func(updates map[string]any) map[string]any {
		return map[string]any{"targets": []any{
			map[string]any{"accountId": "a", "configRevision": float64(1)},
			map[string]any{"accountId": "b", "configRevision": float64(1)},
		}, "updates": updates}
	}
	if _, message := batchUpdateBody(base(nil)); message == "" {
		t.Fatal("缺 updates 应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"bogus": map[string]any{"enabled": true, "value": 1}})); message == "" {
		t.Fatal("未知更新字段应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"notes": "x"})); message == "" {
		t.Fatal("更新非对象应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"notes": map[string]any{"enabled": true, "bogus": 1}})); message == "" {
		t.Fatal("更新未知键应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"notes": map[string]any{"enabled": "x", "value": 1}})); message == "" {
		t.Fatal("enabled 非布尔应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"notes": map[string]any{"enabled": true}})); message == "" {
		t.Fatal("enabled 缺 value 应拒绝")
	}
	if _, message := batchUpdateBody(base(map[string]any{"notes": map[string]any{"enabled": true, "value": 1}})); message == "" {
		t.Fatal("notes 非字符串应拒绝")
	}
	input, message := batchUpdateBody(base(map[string]any{
		"notes":            map[string]any{"enabled": false, "value": "x"},
		"concurrencyLimit": map[string]any{"enabled": true, "value": float64(5)},
	}))
	if message != "" || len(input.Targets) != 2 || len(input.Updates) != 2 {
		t.Fatalf("合法批量体应通过：%+v %q", input, message)
	}

	// validateBatchUpdateValue 全字段臂。
	cases := []struct {
		field string
		value any
		want  bool
	}{
		{"tags", "x", false}, {"tags", []any{}, true},
		{"proxyPoolId", "", false}, {"proxyPoolId", nil, true},
		{"concurrencyLimit", float64(0), false}, {"concurrencyLimit", float64(3), true},
		{"priority", float64(-1), false}, {"priority", float64(1), true},
		{"superPriorityEnabled", "x", false}, {"superPriorityEnabled", true, true},
		{"fallbackEnabled", "x", false}, {"fallbackEnabled", false, true},
		{"accountExpiresAt", " ", false}, {"accountExpiresAt", nil, true},
		{"availabilitySchedule", "x", false}, {"availabilitySchedule", map[string]any{}, true},
		{"notes", 3, false}, {"notes", "x", true},
		{"errorHandlingRules", []any{}, true},
		{"responseInspectionRules", "x", false}, {"responseInspectionRules", []any{}, true},
		{"supportedModels", []any{}, false}, {"supportedModels", []any{" m "}, false},
		{"supportedModels", []any{map[string]any{"model": "m", "matchMode": "exact"}}, true},
		{"healthCheckModel", " ", false}, {"healthCheckModel", "m", true},
		{"modelMappings", "x", false}, {"modelMappings", []any{}, true},
		// 覆盖字段自 2026-10-18 简化定案起无预检臂：非字符串、首部空白与
		// 形状合法的非枚举值全部在预检放行，形状与值域由写侧归一化
		// （NormalizeCredentialsForWrite）判定。
		{"serviceTierOverride", 3, true}, {"serviceTierOverride", " flex", true}, {"serviceTierOverride", "flex", true},
		{"reasoningEffortOverride", 3, true}, {"reasoningEffortOverride", "ultra ", true}, {"reasoningEffortOverride", "high", true},
	}
	for _, testCase := range cases {
		if got := validateBatchUpdateValue(testCase.field, testCase.value) == ""; got != testCase.want {
			t.Fatalf("validateBatchUpdateValue(%s, %v)：got %v want %v", testCase.field, testCase.value, got, testCase.want)
		}
	}
	// 已退役的直接代理字段（任意值含 nil）统一返回定制文案。
	for _, value := range []any{"", nil, 3} {
		if got := validateBatchUpdateValue("proxyProfileId", value); got != accountProxyProfileRetiredMessage {
			t.Fatalf("proxyProfileId=%v 应返回定制文案，实际 %q", value, got)
		}
	}
}

func TestW13ABatchHelpersAndSideEffects(t *testing.T) {
	// nullableTextEqual：nil 与非 nil、同为 nil。
	if nullableTextEqual(nil, nil) != true {
		t.Fatal("双 nil 应相等")
	}
	a, b := "x", "y"
	if nullableTextEqual(&a, &b) {
		t.Fatal("不同文本不应相等")
	}
	if !nullableTextEqual(&a, &a) {
		t.Fatal("相同文本应相等")
	}
	if nullableTextEqual(&a, nil) {
		t.Fatal("nil 与非 nil 不应相等")
	}
	// batchStatusForcesSchedulableOff。
	for _, status := range []string{"pending_test", "error", "rate_limited", "temporary_unavailable"} {
		if !batchStatusForcesSchedulableOff(status) {
			t.Fatalf("状态 %s 应强制关调度", status)
		}
	}
	if batchStatusForcesSchedulableOff("active") {
		t.Fatal("active 不应强制关调度")
	}
	// accountScheduleError：ValidationError 换牌与非校验错误透传。
	rebranded := accountScheduleError(&ValidationError{Message: "API Key 时间计划无效"})
	if !strings.Contains(rebranded.Error(), "账户时间计划无效") {
		t.Fatalf("错误文案应换牌：%v", rebranded)
	}
	if accountScheduleError(context.DeadlineExceeded) != context.DeadlineExceeded {
		t.Fatal("非校验错误应透传")
	}
	// storedEndpointModes：非数组、去重、非字符串。
	if got := storedEndpointModes("x"); len(got) != 0 {
		t.Fatalf("非数组应为空：%v", got)
	}
	if got := storedEndpointModes([]any{"a", "a", 3, "b"}); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("端点能力应去重过滤：%v", got)
	}
	// batchAccessError / batchVersionConflictError 语义（错误族直测）。
	if (&batchAccessError{Message: batchSameScopeMessage}).SameScope() != true {
		t.Fatal("同作用域错误应标记")
	}
	if (&batchVersionConflictError{AccountID: "acc-1"}).Error() == "" {
		t.Fatal("版本冲突错误应有消息")
	}
	// normalizeBatchModelMappings：非数组 / 项非对象 / 字段缺失 / 族非法 /
	// 恒等丢弃 / 重复 source。
	if _, err := normalizeBatchModelMappings("x"); err == nil {
		t.Fatal("非数组应拒绝")
	}
	if _, err := normalizeBatchModelMappings([]any{"x"}); err == nil {
		t.Fatal("项非对象应拒绝")
	}
	if _, err := normalizeBatchModelMappings([]any{map[string]any{}}); err == nil {
		t.Fatal("字段缺失应拒绝")
	}
	// 非法族在 P2b2 后不再由解析层白名单拒绝（枚举/矩阵校验收敛到写侧
	// validateAndResolveModelMappings 事务内路径），解析层只做形状归一。
	if _, err := normalizeBatchModelMappings([]any{map[string]any{
		"sourceModel": "m", "sourceEndpointFamily": "bogus", "targetSupportedModel": "u", "targetEndpointFamily": "responses",
	}}); err != nil {
		t.Fatalf("非法族解析层放行，写侧事务内拒绝：%v", err)
	}
	identity, err := normalizeBatchModelMappings([]any{map[string]any{
		"sourceModel": "m", "sourceEndpointFamily": "chat_completions", "targetSupportedModel": "m", "targetEndpointFamily": "chat_completions",
	}})
	if err != nil || len(identity) != 0 {
		t.Fatalf("恒等映射应丢弃：%+v %v", identity, err)
	}
	dedup, err := normalizeBatchModelMappings([]any{
		map[string]any{"sourceModel": "m", "sourceEndpointFamily": "chat_completions", "targetSupportedModel": "u1", "targetEndpointFamily": "responses"},
		map[string]any{"sourceModel": "m", "sourceEndpointFamily": "chat_completions", "targetSupportedModel": "u2", "targetEndpointFamily": "responses"},
	})
	if err == nil || !strings.Contains(err.Error(), "不能重复配置") {
		t.Fatalf("重复 source 应拒绝：%+v %v", dedup, err)
	}
	_ = sql.NullString{}
	_ = http.StatusOK
	_ = time.Now
}
