package providers

import (
	"net/http"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 删除语义（revision 37）：支持项/映射引用不阻断删除（设计 §11.3）
// ---------------------------------------------------------------------------

func TestWeProvidersDeleteModelBoundToAccount(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// cu-2（global gpt-4o）绑定到一个 AI 账户的支持列表：删除照常成功，
	// 支持项行不被级联清理（生产 schema 中 catalog_model_id 随删除 SET NULL）。
	accountID := "acc-bound"
	env.exec(t, `INSERT INTO accounts (id, system_account_id, name, deleted_at) VALUES (?, 'sys-1', '绑定账户', NULL)`, accountID)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id)
		SELECT ?, 'asm_' || ?, upstream_model, 'exact', id FROM models WHERE id = 'cu-2'`, accountID, accountID)

	code, deleted := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-2", "")
	if code != http.StatusOK || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("删除带绑定的模型: %d %v", code, deleted)
	}
	var boundRows int
	env.db.QueryRow(`SELECT count(*) FROM account_supported_models WHERE account_id = ?`, accountID).Scan(&boundRows)
	if boundRows != 1 {
		t.Fatalf("支持项行必须保留, got %d", boundRows)
	}

	// 再次删除命中 404（行已删）。
	code, gone := env.do(t, http.MethodDelete, "/__aisys__/api/providers/gpt/models/cu-2", "")
	if code != http.StatusNotFound || gone["message"] != "自定义模型不存在" {
		t.Fatalf("重复删除: %d %v", code, gone)
	}
}

func TestWeProvidersPatchModelWrongProvider(t *testing.T) {
	env := newTestEnv(t)
	env.seedCatalog(t)
	env.seedWriteFixtures(t)
	env.login(t, "root", "root-pass", "super_admin")

	// cu-1 属于 gpt：换到 gemini 维度补丁 → 404（provider 不匹配分支）。
	updatedAt := env.updatedAtOf(t, "cu-1")
	code, payload := env.do(t, http.MethodPatch, "/__aisys__/api/providers/gemini/models/cu-1",
		`{"expectedUpdatedAt":"`+updatedAt+`","inputUsdPer1M":9}`)
	if code != http.StatusNotFound || payload["message"] != "自定义模型不存在" {
		t.Fatalf("跨供应商补丁: %d %v", code, payload)
	}
}

func TestWeEndpointModesPredicateDialects(t *testing.T) {
	pgPredicate := (&Store{}).endpointModesAnyPredicate("supported_endpoint_modes_json", []string{"chat_json"})
	if !strings.Contains(pgPredicate, "jsonb_array_elements_text") {
		t.Fatal("pg 方言应使用 jsonb")
	}
}
