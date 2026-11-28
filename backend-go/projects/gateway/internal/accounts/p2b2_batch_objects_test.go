package accounts

// P2b2 批量编辑对象数组契约回归（自定义模型与模型映射设计 §11.5/§11.6）：
// 批量上下文的 supportedModels 回显 {model, matchMode}，批量更新对象数组整组
// 替换（含 prefix 项），纯通配集合按 exact 锚点门整批拒绝。

import (
	"context"
	"net/http"
	"testing"
)

// TestP2B2BatchSupportedModelsObjectArray 钉住批量支持项对象数组的读回与写回。
func TestP2B2BatchSupportedModelsObjectArray(t *testing.T) {
	env := newTestEnv(t)
	adminID, targets := w14bBatchSetup(t, env, "")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	for _, target := range targets {
		checkModelID := env.seedSupportItem(t, target.AccountID, "gpt-4o-mini")
		env.exec(t, `UPDATE accounts SET health_check_supported_model_id = ? WHERE id = ?`, checkModelID, target.AccountID)
	}

	// 写回：exact 锚点 + prefix 通配项（对象数组整组替换）。
	w14bRefreshTargets(t, env, targets)
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{"supportedModels": {Enabled: true, Value: []any{
			map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
			map[string]any{"model": "gpt-4.1-*", "matchMode": "prefix"},
		}}},
	}, scope); err != nil {
		t.Fatalf("对象数组（含 prefix 项）批量替换应成功：%v", err)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models
		WHERE upstream_model = 'gpt-4.1-*' AND match_mode = 'prefix'`); got != 2 {
		t.Fatalf("prefix 支持项应按带星原名与 prefix 模式落库：%d", got)
	}

	// 读回：上下文按对象数组回显名字与模式。
	items, err := env.store.LoadBatchEditContext(context.Background(),
		[]string{targets[0].AccountID, targets[1].AccountID}, []string{"supportedModels"}, scope)
	if err != nil {
		t.Fatalf("批量上下文读取失败：%v", err)
	}
	found := map[string]string{}
	for _, item := range items {
		if item.SupportedModels == nil {
			t.Fatalf("请求的 supportedModels 字段必须回显：%+v", item)
		}
		for _, support := range *item.SupportedModels {
			found[support.Model] = support.MatchMode
		}
	}
	if found["gpt-4.1-*"] != "prefix" || found["gpt-4o-mini"] != "exact" {
		t.Fatalf("上下文应回显 {model, matchMode}：%v", found)
	}
}

// TestP2B2BatchSupportedModelsPureWildcardRejected 钉住批量纯通配集合整批拒绝
// 且不落半成品（只提交 prefix 项 → 无 exact 锚点）。
func TestP2B2BatchSupportedModelsPureWildcardRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID, targets := w14bBatchSetup(t, env, "pw")
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	for _, target := range targets {
		checkModelID := env.seedSupportItem(t, target.AccountID, "gpt-4o-mini")
		env.exec(t, `UPDATE accounts SET health_check_supported_model_id = ? WHERE id = ?`, checkModelID, target.AccountID)
	}
	w14bRefreshTargets(t, env, targets)
	if _, err := env.store.BatchUpdate(context.Background(), BatchUpdateInput{
		Targets: targets,
		Updates: map[string]BatchUpdateField{"supportedModels": {Enabled: true, Value: []any{
			map[string]any{"model": "gpt-4.1-*", "matchMode": "prefix"},
		}}},
	}, scope); err == nil {
		t.Fatal("纯通配集合应整批拒绝")
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models WHERE upstream_model = 'gpt-4.1-*'`); got != 0 {
		t.Fatalf("拒绝后不得落半成品：%d", got)
	}
}

// TestP2B2BatchUpdateHTTPObjectArray 钉住 HTTP 层批量更新接受 v2 对象数组
// （§11.5 管理 API 字段形状），字符串数组仍按临时兼容逐项 exact 解释。
func TestP2B2BatchUpdateHTTPObjectArray(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	ids := []string{}
	for _, name := range []string{"p2b2-batch-a", "p2b2-batch-b"} {
		code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", createPayload(name))
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", name, code, payload)
		}
		id := dataMap(t, payload)["id"].(string)
		checkModelID := env.seedSupportItem(t, id, "gpt-4o-mini")
		env.exec(t, `UPDATE accounts SET health_check_supported_model_id = ? WHERE id = ?`, checkModelID, id)
		ids = append(ids, id)
	}
	body := batchEffectsBody(ids[0], 1, ids[1], 1,
		`{"supportedModels":{"enabled":true,"value":[`+
			`{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1-*","matchMode":"prefix"}]}}`)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch-update", body)
	if code != http.StatusOK {
		t.Fatalf("对象数组批量更新应放行：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_supported_models
		WHERE upstream_model = 'gpt-4.1-*' AND match_mode = 'prefix'`); got != 2 {
		t.Fatalf("prefix 项应按对象数组落库：%d", got)
	}
	if got := env.queryCell(t, `SELECT sm.upstream_model FROM accounts a
		INNER JOIN account_supported_models sm ON sm.account_id = a.id AND sm.id = a.health_check_supported_model_id
		WHERE a.id = ?`, ids[0]); got != "gpt-4o-mini" {
		t.Fatalf("检查模型锚点应保留：%v", got)
	}
}
