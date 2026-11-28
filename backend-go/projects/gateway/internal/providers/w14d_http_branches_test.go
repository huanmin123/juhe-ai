// w14d_http_branches_test.go pins the previously uncovered HTTP branches of
// the write family: admin-only 403s, 400 body edges, the optimistic
// concurrency 409s, the built-in price whitelist, the delete guard and the
// dropped-table 500 arms.
//
// P5c1: custom model writes are admin-only and global-only; personal ownership
// and canMutateCustomModel no longer exist, so the old cross-user visibility
// cases are replaced by the 403 admin gate.
package providers

import (
	"net/http"
	"testing"
)

// w14dSeedGlobalModel seeds a global custom model for the write-family HTTP
// cases.
func (env *testEnv) w14dSeedGlobalModel(t *testing.T, id, model string) {
	t.Helper()
	env.seedCustomModel(t, customModelSeed{ID: id, ProviderCode: "gpt", Model: model, Scope: "global"})
}

func TestW14dPatchModelAdminGateAndBody(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.w14dSeedGlobalModel(t, "custom_model_w14d-f1", "forbidden-model")
	env.requireAccount(t, "user2", "user-pass", "user")
	env.login(t, "user2", "user-pass", "user")

	// Ordinary users are rejected before body parsing / target lookup.
	code, forbidden := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/custom_model_w14d-f1",
		`{"status":"disabled","expectedUpdatedAt":"2026-01-01T00:00:00.000Z"}`)
	if code != http.StatusForbidden || forbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("ordinary patch: %d %v", code, forbidden)
	}
	code, deleteForbidden := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/custom_model_w14d-f1", "")
	if code != http.StatusForbidden || deleteForbidden["message"] != "只有管理员可以维护模型配置" {
		t.Fatalf("ordinary delete: %d %v", code, deleteForbidden)
	}

	// Admin malformed JSON body on PATCH.
	env.login(t, "root", "root-pass", "super_admin")
	code, bad := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/custom_model_w14d-f1", "{nope")
	if code != http.StatusBadRequest {
		t.Fatalf("bad patch body: %d %v", code, bad)
	}
}

func TestW14dPatchModelConflictAfterExternalWrite(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.w14dSeedGlobalModel(t, "custom_model_w14d-c1", "conflict-model")
	env.login(t, "root", "root-pass", "super_admin")

	updatedAt := env.updatedAtOf(t, "custom_model_w14d-c1")
	env.exec(t, `UPDATE models SET updated_at = '2020-06-06T00:00:00.000Z' WHERE id = 'custom_model_w14d-c1'`)
	code, conflict := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/custom_model_w14d-c1",
		`{"status":"disabled","expectedUpdatedAt":"`+updatedAt+`"}`)
	if code != http.StatusConflict {
		t.Fatalf("stale custom patch: %d %v", code, conflict)
	}

	// A custom row seeded with an empty status still patches (the fallback
	// keeps the current status when the patch omits one).
	env.exec(t, `UPDATE models SET status = '' WHERE id = 'custom_model_w14d-c1'`)
	env.exec(t, `UPDATE models SET updated_at = ? WHERE id = 'custom_model_w14d-c1'`, updatedAt)
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/custom_model_w14d-c1",
		`{"contextWindowTokens":777,"expectedUpdatedAt":"`+updatedAt+`"}`)
	if code != http.StatusOK {
		t.Fatalf("empty-status patch: %d %v", code, patched)
	}
}

func TestW14dPatchBuiltInPriceWhitelistAndConflict(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// Identity/official capability/status keys are outside the built-in PATCH
	// contract.
	updatedAt := env.builtinUpdatedAtOf(t, "cat-2")
	code, invalid := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-2",
		`{"mode":"image","supportedServiceTiers":["priority"],"expectedUpdatedAt":"`+updatedAt+`"}`)
	if code != http.StatusBadRequest || invalid["message"] != "内置模型只允许修改价格配置" {
		t.Fatalf("built-in non-price patch: %d %v", code, invalid)
	}

	// A row moved behind the caller renders the 409 conflict on a price patch.
	env.exec(t, `UPDATE models SET updated_at = '2020-06-06T00:00:00.000Z' WHERE id = 'cat-2'`)
	code, conflict := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gpt/models/cat-2",
		`{"inputUsdPer1M":1,"expectedUpdatedAt":"`+updatedAt+`"}`)
	if code != http.StatusConflict {
		t.Fatalf("built-in conflict: %d %v", code, conflict)
	}
}

func TestW14dDeleteModelBindingGuardAndSuccess(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.w14dSeedGlobalModel(t, "custom_model_w14d-d1", "delete-guard-model")
	env.login(t, "root", "root-pass", "super_admin")

	// revision 37（自定义模型与模型映射设计 §11.3）：支持项引用不再阻断删除
	// ——绑定账户存在时删除照常成功，引用行保留（生产 schema 中
	// catalog_model_id 随删除 SET NULL；旧「模型已绑定 AI 账户」409 已删）。
	env.exec(t, `INSERT INTO accounts (id, name, system_account_id) VALUES ('w14d-acc-del', 'acc', NULL)`)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id)
		SELECT 'w14d-acc-del', 'asm_w14d_del', upstream_model, 'exact', id FROM models WHERE id = 'custom_model_w14d-d1'`)
	code, deleted := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/custom_model_w14d-d1", "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("bound delete must succeed now: %d %v", code, deleted)
	}
	var supportRows int
	env.db.QueryRow(`SELECT count(*) FROM account_supported_models WHERE account_id = 'w14d-acc-del'`).Scan(&supportRows)
	if supportRows != 1 {
		t.Fatalf("支持项行必须保留, got %d", supportRows)
	}

	// Repeat delete misses (404).
	code, again := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/custom_model_w14d-d1", "")
	if code != http.StatusNotFound || again["message"] != "自定义模型不存在" {
		t.Fatalf("repeat delete: %d %v", code, again)
	}
}

func TestW14dCreateModelTemplateCatalogError(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// The template lookup fails when the built-in catalog table is gone.
	env.exec(t, `DROP TABLE models`)
	code, failed := env.do(t, http.MethodPost, "/__aisys__/api/providers/gpt/models",
		`{"model":"from-template","configurationTemplateId":"cat-2","inputUsdPer1M":1}`)
	if code != http.StatusInternalServerError || failed["message"] != "服务器内部错误" {
		t.Fatalf("template catalog error: %d %v", code, failed)
	}
}

func TestW14dReadFamilyServerErrorArms(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "user1", "user-pass", "user")

	// Models list: dropping the built-in catalog surfaces the 500 arm.
	env.exec(t, `DROP TABLE models`)
	code, listed := env.do(t, http.MethodGet, "/__aisys__/api/providers/gpt/models", "")
	if code != http.StatusInternalServerError {
		t.Fatalf("models 500: %d %v", code, listed)
	}

	// Capabilities: the same drop surfaces the 500 arm after the definition
	// read.
	code, caps := env.do(t, http.MethodGet, "/__aisys__/api/providers/gpt/models/gpt-4o/capabilities", "")
	if code != http.StatusInternalServerError {
		t.Fatalf("capabilities 500: %d %v", code, caps)
	}
}
