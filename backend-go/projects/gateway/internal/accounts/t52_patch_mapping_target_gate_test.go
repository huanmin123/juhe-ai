package accounts

// T52（BUG-0335 独立复审非阻塞发现）回归：patch 链映射整替换前的映射 target
// 预校验。v27（自定义模型与模型映射设计 §6.1）account_entry_mappings 复合外
// 键 (account_id, target_supported_model_id) →
// account_supported_models(account_id, id) 把映射 target 锁进账户支持项集合；
// 修复前 patch 链缺 batch/import 链同位预校验，越界 target 在生产 PG 由复合
// 外键 23503 兜底成 500。修复后写入前按 400 族语义化拒绝，文案与 batch/import
// 链同源。夹具沿用同包 PATCH 测试基建
//（createPayload / w2PatchAccount / seedAccountConnection / w2PatchBody）。

import (
	"context"
	"net/http"
	"testing"
)

// TestT52PatchMappingTargetOutsideSupportedModelsRejected 是生产 500 的准确形
// 态：target gpt-4o 不在账户支持项集合 {gpt-4o-mini, gpt-4.1} 内 → 400 语义化
// 拒绝（§11.2 点名目标名），且被拒 PATCH 不落任何映射行。
func TestT52PatchMappingTargetOutsideSupportedModelsRejected(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "T52 映射门禁")
	env.seedAccountConnection(t, id, "gpt_openai_v1", "gpt-4o-mini", "gpt-4.1")

	code, payload := w2PatchBody(t, env, id, `"modelMappings":[{"sourceModel":"t52-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusBadRequest {
		t.Fatalf("越界 target 应 400：%d %v", code, payload)
	}
	if payload["message"] != "模型映射目标 gpt-4o 不在本账户支持模型集合中，请先在支持模型中声明该名字" {
		t.Fatalf("文案应与 batch/import 链目标解析拒绝一致：%v", payload["message"])
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = ?`, id); got != 0 {
		t.Fatalf("被拒 PATCH 不应落映射行：%d", got)
	}

	// store 层同判定：错误类型必须是 *ValidationError（accountscore 别名，
	// routes 据此映射 400 族），文案一致；旧字段形状（UpstreamModel）经
	// normalizeModelMappingForWrite 镜像后同一拒绝。
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	_, err := env.store.Patch(context.Background(), id, PatchInput{
		ExpectedConfigRevision: 1,
		ModelMappingsPresent:   true,
		ModelMappings: []ModelMapping{{
			SourceModel: "t52-alias", SourceEndpointFamily: "chat_completions",
			UpstreamModel: "gpt-4o", UpstreamEndpointFamily: "chat_completions",
		}},
	}, scope)
	assertValidationError(t, err, "模型映射目标 gpt-4o 不在本账户支持模型集合中，请先在支持模型中声明该名字")
}

// TestT52PatchMappingTargetValidatedAgainstPostPatchSupportedModels 证明校验
// 基准是本次 PATCH 生效后的支持模型集合，而非库中当前集合：target
// gpt-4o（不在创建集合内）随本次支持模型扩集一并提交时放行并落库。锁定的是
// 预校验不得用旧集合误拒合法组合。
func TestT52PatchMappingTargetValidatedAgainstPostPatchSupportedModels(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	id := w2PatchAccount(t, env, "T52 生效集合")
	env.seedAccountConnection(t, id, "gpt_openai_v1", "gpt-4o-mini", "gpt-4.1")

	code, payload := w2PatchBody(t, env, id, `"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"},{"model":"gpt-4.1","matchMode":"exact"},{"model":"gpt-4o","matchMode":"exact"}],
		"modelMappings":[{"sourceModel":"t52-alias","sourceEndpointFamily":"chat_completions","targetSupportedModel":"gpt-4o","targetEndpointFamily":"chat_completions"}]`)
	if code != http.StatusOK {
		t.Fatalf("生效后集合内的 target 应放行：%d %v", code, payload)
	}
	if got := env.count(t, `SELECT COUNT(*) FROM account_entry_mappings m
		INNER JOIN account_supported_models i ON i.account_id = m.account_id AND i.id = m.target_supported_model_id
		WHERE m.account_id = ? AND m.source_model = 't52-alias' AND i.upstream_model = 'gpt-4o'`, id); got != 1 {
		t.Fatalf("映射未落库：%d", got)
	}
}
