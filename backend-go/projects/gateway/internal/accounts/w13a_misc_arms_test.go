package accounts

// w13a write.go / credentials_normalize.go / export.go / import_source.go
// 纯函数与存储臂补齐：模型映射体解析、凭据来源、标签/支持模型归一、API Key
// 池解析与权重、OAuth/Google OAuth 归一、导出凭据白名单与状态投影、来源
// 适配器公共臂。

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestW13ANormalizeModelMappingBodyArms(t *testing.T) {
	// v27 wire keys（自定义模型与模型映射设计 §6/§11.4）：sourceMatchMode 缺省
	// exact；target 是支持项名字（targetSupportedModel）；旧键
	// upstreamModel/upstreamEndpointFamily/targetConnectionPresetCode 一律拒绝。
	valid := map[string]any{
		"sourceModel": " m ", "sourceMatchMode": " prefix ", "sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "u", "targetEndpointFamily": "responses", "enabled": true,
	}
	if mapping, ok := normalizeModelMappingBody(valid); !ok || mapping.SourceModel != "m" ||
		mapping.SourceMatchMode != "prefix" || *mapping.Enabled != true {
		t.Fatalf("合法映射应通过：%+v", mapping)
	}
	defaultMode := map[string]any{
		"sourceModel": "m", "sourceEndpointFamily": "chat_completions",
		"targetSupportedModel": "u", "targetEndpointFamily": "responses",
	}
	if mapping, ok := normalizeModelMappingBody(defaultMode); !ok || mapping.SourceMatchMode != "exact" {
		t.Fatalf("sourceMatchMode 缺省应回落 exact：%+v ok=%v", mapping, ok)
	}
	for name, mutate := range map[string]func(map[string]any){
		"空 sourceModel":     func(m map[string]any) { m["sourceModel"] = " " },
		"空 target 支持项":      func(m map[string]any) { m["targetSupportedModel"] = "" },
		"空 source 族":        func(m map[string]any) { m["sourceEndpointFamily"] = "" },
		"空 target 族":        func(m map[string]any) { m["targetEndpointFamily"] = "" },
		"非法 source 族":       func(m map[string]any) { m["sourceEndpointFamily"] = "bogus" },
		"非法 target 族":       func(m map[string]any) { m["targetEndpointFamily"] = "stream_generate_content" },
		"enabled 非布尔":       func(m map[string]any) { m["enabled"] = 3 },
		"未知键":               func(m map[string]any) { m["bogus"] = 1 },
		"退役键 upstreamModel": func(m map[string]any) { m["upstreamModel"] = "u" },
		"退役键 targetPreset":  func(m map[string]any) { m["targetConnectionPresetCode"] = "gpt_openai_v1" },
	} {
		caseBody := map[string]any{}
		for key, value := range valid {
			caseBody[key] = value
		}
		mutate(caseBody)
		if _, ok := normalizeModelMappingBody(caseBody); ok {
			t.Fatalf("%s 应拒绝", name)
		}
	}
}

func TestW13ARequiredCredentialSourceAndTags(t *testing.T) {
	// requiredAccountCredentialSource 全分支（多 key 退役后凭据只携带唯一
	// api_key，池读取分支已删）。
	if _, err := requiredAccountCredentialSource(Credentials{}); err == nil {
		t.Fatal("空 API Key 应拒绝")
	}
	if _, err := requiredAccountCredentialSource(Credentials{"api_key": "   "}); err == nil {
		t.Fatal("空白 API Key 应拒绝")
	}
	if got, err := requiredAccountCredentialSource(Credentials{"api_key": " sk "}); err != nil || got != "sk" {
		t.Fatalf("单 Key 应去空白：%q %v", got, err)
	}

	// normalizeAccountTagNamesInput：nil / 非数组 / 非字符串项 / 空白跳过 / 去重 / 超量。
	if got, err := normalizeAccountTagNamesInput(nil); err != nil || got != nil {
		t.Fatalf("nil 应透传：%v %v", got, err)
	}
	if _, err := normalizeAccountTagNamesInput("x"); err == nil {
		t.Fatal("非数组应拒绝")
	}
	if _, err := normalizeAccountTagNamesInput([]any{3}); err == nil {
		t.Fatal("非字符串项应拒绝")
	}
	if got, err := normalizeAccountTagNamesInput([]any{" ", " a b ", "a b"}); err != nil || len(got) != 1 || got[0] != "a b" {
		t.Fatalf("空白应跳过且合并空白去重：%v %v", got, err)
	}
	many := []any{}
	for i := 0; i < maxTagsPerAccount+1; i++ {
		many = append(many, "标签"+string(rune('A'+i)))
	}
	if _, err := normalizeAccountTagNamesInput(many); err == nil {
		t.Fatal("超量标签应拒绝")
	}

	// normalizeSupportedModelsInput：非数组 / 非字符串 / 空白与去重。
	if _, err := normalizeSupportedModelsInput("x"); err == nil {
		t.Fatal("非数组应拒绝")
	}
	if _, err := normalizeSupportedModelsInput([]any{3}); err == nil {
		t.Fatal("非字符串应拒绝")
	}
	if got, err := normalizeSupportedModelsInput([]any{"", " m ", "m"}); err != nil || !reflect.DeepEqual(got, []string{"m"}) {
		t.Fatalf("空白应丢弃且去重：%v %v", got, err)
	}
	if err := assertSupportedModelsRequired([]string{" "}); err == nil {
		t.Fatal("全空白应拒绝")
	}
}

func TestW13ACredentialsNormalizeArms(t *testing.T) {
	defaults := EndpointModeDefaultContext{ProviderCode: "gpt"}

	// stripDeprecatedAccountCredentialKeys。
	input := map[string]any{"api_key": "sk", "deprecated_field": 1}
	if stripped := stripDeprecatedAccountCredentialKeys(input); len(stripped) != len(input) {
		t.Fatalf("无废弃键应原样返回：%v", stripped)
	}
	// 单 Key 契约（多 key 退役设计 §4）：api_key 缺失 / 空白 / 空串拒绝；
	// 多 Key 池键提交（api_keys 非空数组 / api_key_strategy / api_key_weights）
	// 一律 400 并给出退役引导文案（rejectRetiredAPIKeyPoolKeys）。
	if _, err := NormalizeAccountCredentialsForWrite(Credentials{"api_key": ""}, &defaults); err == nil {
		t.Fatal("空 Key 应拒绝")
	}
	multiKeyCases := []Credentials{
		{"api_keys": []any{"sk-a", "sk-b"}, "base_url": "https://api.example.com/v1"},
		{"api_keys": []any{"sk-a"}, "base_url": "https://api.example.com/v1"},
		{"api_key": "sk", "api_key_strategy": "failover", "base_url": "https://api.example.com/v1"},
		{"api_key": "sk", "api_key_weights": []any{float64(2)}, "base_url": "https://api.example.com/v1"},
	}
	for _, credentials := range multiKeyCases {
		if _, err := NormalizeAccountCredentialsForWrite(credentials, &defaults); err == nil ||
			!strings.Contains(err.Error(), "退役") {
			t.Fatalf("多 Key 提交应拒绝并给出退役文案：%v %v", credentials, err)
		}
	}
	// 空数组 / null 形态不触发退役文案，落入 allowlist 未知键的通用拒绝。
	if _, err := NormalizeAccountCredentialsForWrite(Credentials{
		"api_keys": []any{}, "base_url": "https://api.example.com/v1",
	}, &defaults); err == nil || !strings.Contains(err.Error(), "不支持的字段") {
		t.Fatalf("空 api_keys 应按未知键拒绝：%v", err)
	}

	// api_key 缺 base URL。
	if _, err := NormalizeAccountCredentialsForWrite(Credentials{"api_key": "sk"}, &defaults); err == nil {
		t.Fatal("缺 Base URL 应拒绝")
	}
}

func TestW13AExportHelpers(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedExportableAccount(t, "acc-w13a-ex1", adminID, "w13a-ex1", "active")
	env.seedExportableAccount(t, "acc-w13a-ex2", adminID, "w13a-ex2", "pending_test")
	seedProxyPoolFixture(t, env, adminID, "proxy-w13a-ex", "w13a-ex-proxy", true, "", "pool-w13a-ex", "w13a-ex-pool", "round_robin", true, true, 0, 1)
	env.exec(t, `UPDATE accounts SET proxy_pool_id = 'pool-w13a-ex' WHERE id = 'acc-w13a-ex1'`)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}

	result, err := env.store.ExportAccounts(context.Background(), ExportOptions{
		AccountIDs: []string{" acc-w13a-ex1 ", "", "acc-w13a-ex1", "acc-w13a-ex2"},
	}, scope)
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	if len(result.Document.Accounts) != 2 {
		t.Fatalf("导出账户数不一致：%d", len(result.Document.Accounts))
	}
	// 导出恒不产出 proxies[]（直连代理退役）；绑池账户只输出 proxyPoolRef。
	if len(result.Document.Proxies) != 0 {
		t.Fatalf("直连代理段不应导出：%+v", result.Document.Proxies)
	}
	poolRef := ""
	for _, account := range result.Document.Accounts {
		if account.Name == "w13a-ex1" && account.ProxyPoolRef != nil {
			poolRef = *account.ProxyPoolRef
		}
	}
	if poolRef != "proxy-pool-pool-w13a-ex" {
		t.Fatalf("绑池账户应导出 proxyPoolRef：%q", poolRef)
	}
	// 状态投影。
	if got := env.queryCell(t, `SELECT status FROM accounts WHERE id = 'acc-w13a-ex1'`); got != "active" {
		t.Fatal("种子状态应 active")
	}
	if normalizeExportAccountIDs([]string{"", " a ", "a"}) == nil {
		t.Fatal("归一后不应为 nil")
	}
	if normalizeExportAccountIDs([]string{"", " "}) != nil {
		t.Fatal("全空白应为 nil")
	}
	// exportCredentials 白名单。
	credentials := exportCredentials(Credentials{"api_key": "sk", "bogus": 1, "base_url": nil})
	if credentials["api_key"] != "sk" {
		t.Fatalf("api_key 白名单应保留键：%v", credentials)
	}
	if _, exists := credentials["bogus"]; exists {
		t.Fatal("白名单外键不应导出")
	}
	// strPtrOrNil。
	if strPtrOrNil(" x ") == nil || *strPtrOrNil(" x ") != "x" {
		t.Fatal("非空应去空白返回指针")
	}
	if strPtrOrNil("  ") != nil {
		t.Fatal("空白应返回 nil")
	}
}

func TestW13AImportSourceHelpers(t *testing.T) {
	// sourceLabel。
	if sourceLabel(importSourceNewAPI) != "NewAPI" || sourceLabel(importSourceOneAPI) != "One-API" {
		t.Fatal("来源标签不一致")
	}
	// parseSourceJSON：字符串非法 JSON 拒绝、对象透传。
	if _, err := parseSourceJSON("{bad", "来源"); err == nil {
		t.Fatal("非法 JSON 应拒绝")
	}
	parsed, err := parseSourceJSON(map[string]any{"a": 1}, "来源")
	if err != nil || parsed == nil {
		t.Fatalf("对象应透传：%v %v", parsed, err)
	}
	// adaptImportSource：native 直通；未知模式走 CLIProxyAPI 适配并给出空提示。
	data := map[string]any{"accounts": []any{}}
	out, summary := adaptImportSource(data, importSourceNative)
	outMap, _ := out.(map[string]any)
	if outMap == nil || len(outMap) != len(data) || summary.Mode != importSourceNative {
		t.Fatalf("native 应直通：%v %v", out, summary)
	}
	_, summary = adaptImportSource(map[string]any{}, "bogus-mode")
	if len(summary.Messages) == 0 {
		t.Fatalf("空来源应有提示：%+v", summary)
	}
	if strings.TrimSpace(strings.Join(summary.Messages, "|")) == "" {
		t.Fatal("空来源应有提示")
	}
}
