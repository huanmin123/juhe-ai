package accounts

// BUG-0337 回归：常规账户面入口映射的目标连接回退（v27 单连接契约）。
//
// v27（自定义模型与模型映射设计 §6/§8）：映射载荷不再携带
// targetConnectionPresetCode，目标连接恒按账户唯一启用连接解析
//（resolveEntryConnectionID 空 preset 分支）：恰一条启用连接 → 隐式命中；
// 多条启用连接无法无歧义默认 → 中文 400 列出候选 preset（localize 不改写，
// 用户可归因）；零启用连接 → 中文 400。载荷源名不得与支持项重叠（§6.2），
// 用别名构造映射。

import (
	"net/http"
	"strings"
	"testing"
)

// TestBug0337EmptyPresetMappingDefaultsToSingleEnabledConnection 是生产请求的
// 准确形态：新增映射行（v27 载荷不带连接维度）、账户恰有一条启用连接
// （createPayload 自带 gpt_openai_v1 连接，不再另种）→ 回退到该连接，映射落库
// target_connection_id 命中。
func TestBug0337EmptyPresetMappingDefaultsToSingleEnabledConnection(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "BUG-0337 单连接回退")

	code, payload := w2PatchBody(t, env, id, `"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"},{"model":"gpt-4o","matchMode":"exact"}],
		"modelMappings":[{"sourceModel":"bug0337-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusOK {
		t.Fatalf("单连接映射应回退放行：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ? AND source_model = 'bug0337-alias'
		AND target_connection_id = (SELECT id FROM account_connections WHERE account_id = ? AND connection_preset_code = 'gpt_openai_v1')`, id, id); got != 1 {
		t.Fatalf("映射应落库且 target_connection_id 命中唯一启用连接：%d", got)
	}
}

// TestBug0337EmptyPresetMappingWithMultipleConnectionsRejectedInChinese：多个
// 启用连接时映射目标无法无歧义默认，必须中文 400 并列出全部候选 preset——
// 中文文案过 kernel localize 不被改写为「请求参数无效」，用户可归因。
func TestBug0337EmptyPresetMappingWithMultipleConnectionsRejectedInChinese(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "BUG-0337 多连接歧义")
	env.seedAccountConnection(t, id, "xai_openai_v1", "gpt-4o-mini", "gpt-4.1")

	code, payload := w2PatchBody(t, env, id, `"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"},{"model":"gpt-4o","matchMode":"exact"}],
		"modelMappings":[{"sourceModel":"bug0337-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("多启用连接映射应 400：%d %v", code, payload)
	}
	message, _ := payload["message"].(string)
	if !strings.Contains(message, "多个启用的上游连接") ||
		!strings.Contains(message, "gpt_openai_v1") ||
		!strings.Contains(message, "xai_openai_v1") {
		t.Fatalf("应中文列出候选 preset（localize 不改写）：%v", payload["message"])
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 0 {
		t.Fatalf("被拒 PATCH 不应落映射行：%d", got)
	}
}

// TestBug0337ZeroEnabledConnectionsRejectedInChinese：零启用连接时映射目标
// 无可回退，中文 400 可归因。
func TestBug0337ZeroEnabledConnectionsRejectedInChinese(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "BUG-0337 零连接")
	// createPayload 自带一条启用连接；停用后构成零启用连接形态。
	env.exec(t, `UPDATE account_connections SET enabled = 0 WHERE account_id = ?`, id)

	// target 取支持集合内的 gpt-4.1，避免 T52 门（支持集合校验）先于连接解析拒绝。
	code, payload := w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"bug0337-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4.1","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("零启用连接映射应 400：%d %v", code, payload)
	}
	message, _ := payload["message"].(string)
	if !strings.Contains(message, "没有启用的上游连接") {
		t.Fatalf("应中文提示无启用连接（localize 不改写）：%v", payload["message"])
	}
}
