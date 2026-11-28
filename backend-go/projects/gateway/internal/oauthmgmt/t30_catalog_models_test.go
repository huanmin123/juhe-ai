// t30_catalog_models_test.go 钉 OAuth 托管建户缺省支持模型的 registry 收编
// （自定义模型与模型映射设计 §11.5，P2b2 registry 默认名收编）：
//   - supportedModels 省略按 contracts registry 的 connector × domain 默认
//     exact 具体名回填一次并落库（回填即终值，运行时不派生）；
//   - 模型目录行（models 表）不再参与缺省（latestCatalogModels 目录臂与
//     vendor 级 default_supported_models_json 回落随 P2b2 删除）；
//   - 检查模型缺省按 registry 默认 exact ∩ 集合、再退首个 exact 派生；
//   - no_default 组合（volcengine/qwen chat 等）该账户创建事务失败——OAuth
//     四家（gpt/xai/anthropic/gemini）chat 域均有默认，失败臂由导入链用例
//     覆盖，此处不重复HTTP 臂。
package oauthmgmt

import (
	"net/http"
	"reflect"
	"testing"
)

// supportedModelSet 读账户落库的支持模型名集合（account_supported_models，
// v27 自声明集合，目录不是门禁不再 JOIN models）。
func supportedModelSet(t *testing.T, env *testEnv, accountID string) map[string]bool {
	t.Helper()
	rows, err := env.db.Query(fixtureBind(`SELECT upstream_model FROM account_supported_models
		WHERE account_id = ?`), accountID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			t.Fatal(err)
		}
		set[model] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return set
}

// t30GPTRegistryChatDefaults 与 contracts registry VendorGPT × DomainChat 的
// 默认 exact 具体名序列一致（golden 对齐，registry 改序时同步本文件）。
var t30GPTRegistryChatDefaults = []string{
	"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol",
	"gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-terra", "gpt-5.6-sol",
}

func TestT30OAuthCreateDefaultsToRegistryExactModels(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	env.exchanger.respond = staticToken(openAITokenPayload("t30-registry"))
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/openai-oauth/create-from-refresh-token",
		`{"refreshToken":"rt","name":"T30 registry 默认账户"}`)
	if code != http.StatusCreated {
		t.Fatalf("registry 默认建户: %d %v", code, payload)
	}
	accountID := dataMap(t, payload)["id"].(string)
	got := supportedModelSet(t, env, accountID)
	want := map[string]bool{}
	for _, name := range t30GPTRegistryChatDefaults {
		want[name] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registry 默认支持模型: got %v want %v", got, want)
	}
}

func TestT30OAuthCreateHonorsExplicitSupportedModels(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	env.exchanger.respond = staticToken(openAITokenPayload("t30-explicit"))
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/openai-oauth/create-from-refresh-token",
		`{"refreshToken":"rt","name":"T30 显式账户","supportedModels":["m-explicit-a","m-explicit-b"]}`)
	if code != http.StatusCreated {
		t.Fatalf("显式建户: %d %v", code, payload)
	}
	accountID := dataMap(t, payload)["id"].(string)
	got := supportedModelSet(t, env, accountID)
	want := map[string]bool{"m-explicit-a": true, "m-explicit-b": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("显式支持模型: got %v want %v", got, want)
	}
}

func TestT30OAuthDefaultHealthCheckModelPrefersRegistry(t *testing.T) {
	if got := deriveOAuthDefaultHealthCheckModel("gpt", "chat", []string{"m-custom"}); got != "m-custom" {
		t.Fatalf("无 registry 交集应退首个: %q", got)
	}
	if got := deriveOAuthDefaultHealthCheckModel("gpt", "chat", []string{"m-custom", "gpt-6-sol", "gpt-6.2-sol"}); got != "gpt-6.2-sol" {
		t.Fatalf("registry 顺序首个命中应为 gpt-6.2-sol: %q", got)
	}
	if got := deriveOAuthDefaultHealthCheckModel("gpt", "chat", nil); got != "" {
		t.Fatalf("空集合应返回空串: %q", got)
	}
	if got := deriveOAuthDefaultHealthCheckModel("volcengine", "chat", []string{"m-any"}); got != "m-any" {
		t.Fatalf("no_default 组合应退首个: %q", got)
	}
}
