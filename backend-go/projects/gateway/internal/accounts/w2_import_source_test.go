package accounts

// W2 导入来源适配器测试：Sub2API 导出与 NewAPI/One-API Channel 转储到 native
// 导入文档的改写契约（import_source.go）。CLIProxyAPI/YAML 适配器由
// import_source_yaml_test.go 覆盖，此处不重复。

import (
	"context"
	"strings"
	"testing"
)

// w2PreviewSource 以指定来源模式做预览并返回结果（admin 无过滤范围）。
func w2PreviewSource(t *testing.T, env *testEnv, data any, mode string, ownerID string) *ImportResult {
	t.Helper()
	result, err := env.store.PreviewImport(context.Background(), data, mode, ImportOptions{},
		AccessScope{ViewerID: ownerID, IsAdmin: true})
	if err != nil {
		t.Fatalf("PreviewImport(%s) 错误：%v", mode, err)
	}
	return result
}

// w2SourceText 把来源摘要的消息拼接为一个字符串。
func w2SourceText(result *ImportResult) string {
	return strings.Join(result.Source.Messages, "|")
}

func TestW2Sub2APIAdapterAPIKeyAccounts(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	document := map[string]any{
		"type": "sub2api-export", "version": float64(2), "exported_at": "2026-01-01T00:00:00Z",
		"unknown_top": 1,
		"proxies": []any{
			map[string]any{"proxy_key": "p1", "name": "来源代理", "protocol": "SOCKS5",
				"host": "proxy.example.com", "port": float64(1080), "status": "active",
				"username": "u1", "password": "pw", "extra": true},
			map[string]any{"proxy_key": "p2", "name": "停用代理", "protocol": "http",
				"host": "proxy.example.com", "port": float64(8080), "status": "disabled"},
		},
		"accounts": []any{
			map[string]any{"name": "密钥账户", "platform": "OpenAI", "type": "api_key",
				"credentials":     map[string]any{"api_key": "sk-live-1", "base_url": "https://api.openai.com/v1"},
				"supportedModels": testSupportModelObjects("gpt-4o-mini"),
				"proxy_key":       "p1", "concurrency": float64(3), "priority": float64(2),
				"notes": "备注", "expires_at": float64(1767225600), "legacy_field": true},
			map[string]any{"name": "多密钥账户", "platform": "gpt", "type": "api_key",
				"credentials": map[string]any{"api_keys": []any{"sk-a-1", "sk-a-1", "sk-***", "sk-a-2", "  ", 42},
					"base_url": "https://api.openai.com/v1"},
				"supportedModels": testSupportModelObjects("gpt-4o-mini")},
			map[string]any{"name": "引用缺失", "platform": "openai", "type": "api_key",
				"credentials": map[string]any{"api_key": "sk-live-2"}, "proxy_key": "ghost"},
			map[string]any{"name": "引用停用", "platform": "openai", "type": "api_key",
				"credentials": map[string]any{"api_key": "sk-live-3"}, "proxy_key": "p2"},
			map[string]any{"name": "平台不支持", "platform": "anthropic", "type": "api_key",
				"credentials": map[string]any{"api_key": "sk-live-4"}},
			map[string]any{"name": "类型不支持", "platform": "openai", "type": "vertex",
				"credentials": map[string]any{"api_key": "sk-live-5"}},
			map[string]any{"name": "缺凭据", "platform": "openai", "type": "api_key"},
		},
	}
	result := w2PreviewSource(t, env, document, importSourceSub2Api, adminID)

	// 多 key 退役（设计 §5.8）：含 api_keys 的来源记录整条跳过，提示拆分为
	// 单 Key 账户行。
	source := result.Source
	if source.Mode != importSourceSub2Api || source.Records != 7 || source.Accepted != 1 || source.Skipped != 6 {
		t.Fatalf("来源摘要不一致：%+v", source)
	}
	// 未识别字段计数：顶层 1（unknown_top）+ 代理 extra 1 + 账户 legacy_field 1。
	if source.IgnoredFields != 3 {
		t.Fatalf("忽略字段计数不一致：%d", source.IgnoredFields)
	}

	if len(result.Accounts) != 1 {
		t.Fatalf("应产出 1 个账户计划项：%+v", result.Accounts)
	}
	first := result.Accounts[0]
	// 来源适配器仍把 proxy_key 映射为账户 proxyRef；账户计划层按退役直连键
	// 逐项 failed（不静默丢绑）。
	if first.Name == nil || *first.Name != "密钥账户" || first.Action != importActionFailed {
		t.Fatalf("第一个账户项应 failed：%+v", first)
	}
	if !strings.Contains(strings.Join(first.Messages, "|"), "账户仅支持绑定代理池（proxyPoolRef/proxyPoolId）") {
		t.Fatalf("退役 proxyRef 消息缺失：%+v", first.Messages)
	}
	// Sub2API 的 OpenAI 平台账户落到 gpt 真实厂商的 OpenAI 协议面（协议族由
	// 档案派生回显；OAuth 退场后账户类型维度不再回显）。
	if first.ProviderCode == nil || *first.ProviderCode != openAICompatibleProvider ||
		first.ProtocolFamily == nil || *first.ProtocolFamily != "openai" {
		t.Fatalf("供应商/协议族映射不一致：%+v", first)
	}

	// 代理改写：ref 序号化、type 归一化为小写；停用代理不进入文档。
	if len(result.Proxies) != 1 || result.Proxies[0].Ref == nil || *result.Proxies[0].Ref != "sub2api-proxy-1" {
		t.Fatalf("代理项不一致：%+v", result.Proxies)
	}

	// 跳过原因逐项落进来源消息（上限 8 条内全量展开）；多密钥记录带退役
	// 引导文案。
	text := w2SourceText(result)
	for _, expected := range []string{
		"引用的来源代理不存在",
		"引用的来源代理不可用或超过本次导入上限",
		"只支持 OpenAI 平台账户",
		"账户类型不是可导入的 API Key",
		"缺少 credentials",
		"多 API Key 账户已退役",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("来源消息缺少 %q：%s", expected, text)
		}
	}

	// 计划含失败账户 → 不可执行，不落库。
	executed, err := env.store.ExecuteImport(context.Background(), document, importSourceSub2Api, ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatalf("ExecuteImport 错误：%v", err)
	}
	if executed.Imported || executed.Summary.Accounts.Create != 0 || executed.Summary.Accounts.Failed != 1 {
		t.Fatalf("含退役 proxyRef 的导入不应执行：%+v", executed.Summary)
	}
	if count := env.count(t, `SELECT COUNT(*) FROM accounts WHERE name = '密钥账户'`); count != 0 {
		t.Fatalf("失败账户不应落库：%d", count)
	}

	// 去除直连代理引用后，同样的来源账户可正常导入并验证凭据落库。
	cleanDocument := map[string]any{
		"type": "sub2api-export", "version": float64(2), "exported_at": "2026-01-01T00:00:00Z",
		"accounts": []any{
			map[string]any{"name": "密钥账户", "platform": "OpenAI", "type": "api_key",
				"credentials":     map[string]any{"api_key": "sk-live-1", "base_url": "https://api.openai.com/v1"},
				"supportedModels": testSupportModelObjects("gpt-4o-mini")},
		},
	}
	executed, err = env.store.ExecuteImport(context.Background(), cleanDocument, importSourceSub2Api, ImportOptions{},
		AccessScope{ViewerID: adminID, IsAdmin: true})
	if err != nil {
		t.Fatalf("ExecuteImport 错误：%v", err)
	}
	if !executed.Imported || executed.Summary.Accounts.Create != 1 {
		t.Fatalf("执行汇总不一致：%+v", executed.Summary)
	}
	var sealed string
	if err := env.db.QueryRow(`SELECT credentials_encrypted FROM accounts WHERE name = '密钥账户'`).Scan(&sealed); err != nil {
		t.Fatalf("密钥账户未落库：%v", err)
	}
	var credentials Credentials
	if err := DecryptJSON(testSecret, sealed, &credentials); err != nil {
		t.Fatalf("凭据解密失败：%v", err)
	}
	if credentials["api_key"] != "sk-live-1" {
		t.Fatalf("主密钥不一致：%v", credentials["api_key"])
	}
	for _, stale := range []string{"api_keys", "api_key_strategy", "api_key_weights"} {
		if _, exists := credentials[stale]; exists {
			t.Fatalf("退役池键 %s 不应落库：%v", stale, credentials)
		}
	}
}

func TestW2Sub2APIAdapterMalformedInputs(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	t.Run("字符串非 JSON", func(t *testing.T) {
		result := w2PreviewSource(t, env, "{broken", importSourceSub2Api, adminID)
		if !strings.Contains(w2SourceText(result), "Sub2API 导入内容必须是 JSON") {
			t.Fatalf("消息不一致：%s", w2SourceText(result))
		}
	})
	t.Run("根不是对象", func(t *testing.T) {
		result := w2PreviewSource(t, env, []any{1}, importSourceSub2Api, adminID)
		if !strings.Contains(w2SourceText(result), "来源导入内容必须是对象") {
			t.Fatalf("消息不一致：%s", w2SourceText(result))
		}
	})
	t.Run("缺 accounts 数组", func(t *testing.T) {
		result := w2PreviewSource(t, env, map[string]any{"proxies": []any{}}, importSourceSub2Api, adminID)
		if !strings.Contains(w2SourceText(result), "Sub2API 数据未包含 accounts 数组") {
			t.Fatalf("消息不一致：%s", w2SourceText(result))
		}
	})
	t.Run("账户条目非对象", func(t *testing.T) {
		result := w2PreviewSource(t, env, map[string]any{"accounts": []any{"x"}}, importSourceSub2Api, adminID)
		if !strings.Contains(w2SourceText(result), "账户不是对象") {
			t.Fatalf("消息不一致：%s", w2SourceText(result))
		}
	})
	t.Run("代理条目非对象计入忽略字段", func(t *testing.T) {
		result := w2PreviewSource(t, env, map[string]any{
			"accounts": []any{map[string]any{"name": "a", "platform": "openai", "type": "api_key",
				"credentials": map[string]any{"api_key": "sk-x"}}},
			"proxies": []any{"not-an-object"},
		}, importSourceSub2Api, adminID)
		if result.Source.IgnoredFields != 1 {
			t.Fatalf("忽略字段计数不一致：%d", result.Source.IgnoredFields)
		}
	})
	t.Run("内嵌 data 包装", func(t *testing.T) {
		inner := map[string]any{"accounts": []any{map[string]any{"name": "内嵌", "platform": "openai",
			"type": "api_key", "credentials": map[string]any{"api_key": "sk-x"},
			"supportedModels": testSupportModelObjects("gpt-4o-mini")}}}
		result := w2PreviewSource(t, env, map[string]any{"data": inner}, importSourceSub2Api, adminID)
		if result.Source.Accepted != 1 || len(result.Accounts) != 1 || *result.Accounts[0].Name != "内嵌" {
			t.Fatalf("内嵌 data 未展开：%+v", result.Source)
		}
	})
}

func TestW2ChannelAdapterNewAPIAndOneAPI(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	// 来源没有可信 vendor，models 是唯一推断依据：可接受记录都必须携带可识别
	// 模型（gpt-4o-mini → gpt），无 models 的记录按「无法推断厂商」跳过。
	document := []any{
		map[string]any{"id": float64(1), "type": float64(1), "key": "sk-chan-1", "name": "频道一",
			"base_url": "https://api.openai.com/v1", "group": "频道分组", "status": float64(1), "weight": float64(0),
			"models": "gpt-4o-mini"},
		map[string]any{"type": "OpenAI-Compatible", "key": "sk-chan-2\nsk-chan-3", "status": "enabled",
			"models": "gpt-4o-mini"},
		map[string]any{"type": float64(8), "key": "sk-x"},                                                                  // 非 OpenAI 类型
		map[string]any{"type": float64(1), "key": ""},                                                                      // 缺 key
		map[string]any{"type": float64(1), "key": "sk-a", "models": "gpt-4o-mini"},                                         // base_url 缺省走官方
		map[string]any{"type": float64(1), "key": "sk-b", "base_url": "http://127.0.0.1:8080/v1", "models": "gpt-4o-mini"}, // 私网拒绝
		map[string]any{"type": float64(1), "key": "sk-c", "group": "a,b", "models": "gpt-4o-mini"},                         // 非法分组名回退
		map[string]any{"type": float64(1), "key": "sk-d", "status": float64(0), "models": "gpt-4o-mini"},                   // 停用状态透传
		"not-an-object",
	}
	result := w2PreviewSource(t, env, document, importSourceNewAPI, adminID)
	if result.Source.Records != 9 {
		t.Fatalf("记录数不一致：%+v", result.Source)
	}
	// 2026-09-19 决策：私网 base_url 默认放行，原被拒绝的条目转为接受
	// （接受 5→6、跳过 4→3）。
	if result.Source.Accepted != 6 || result.Source.Skipped != 3 {
		t.Fatalf("接受/跳过数不一致：%+v", result.Source)
	}
	// 忽略字段计数：weight（未知记录字段）；私网 base_url 不再被策略拒绝。
	if result.Source.IgnoredFields != 1 {
		t.Fatalf("忽略字段计数不一致：%d", result.Source.IgnoredFields)
	}

	names := map[string]bool{}
	for _, item := range result.Accounts {
		names[*item.Name] = true
		if item.ProviderCode == nil || *item.ProviderCode != openAICompatibleProvider {
			t.Fatalf("Channel 账户供应商映射不一致：%+v", item)
		}
	}
	if !names["频道一"] || !names["NewAPI Channel 2"] || !names["NewAPI Channel 5"] || !names["NewAPI Channel 7"] || !names["NewAPI Channel 8"] {
		t.Fatalf("账户名称集合不一致：%v", names)
	}
	text := w2SourceText(result)
	// 2026-09-19 决策：私网 base_url 默认放行后，原「Channel Base URL 不符合
	// 上游地址策略」跳过臂不再触发（与上方 6/3 计数一致）。
	for _, expected := range []string{"Channel 不是该来源定义的 OpenAI 类型", "Channel 缺少 API Key", "Channel 不是对象"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("来源消息缺少 %q：%s", expected, text)
		}
	}
	// One-API 模式：标签与默认分组名切换，支持 {data:[...]} 包装。
	wrapped := map[string]any{"data": []any{map[string]any{"type": float64(1), "key": "sk-one-1", "models": "gpt-4o-mini"}}}
	result = w2PreviewSource(t, env, wrapped, importSourceOneAPI, adminID)
	if result.Source.Accepted != 1 || *result.Accounts[0].Name != "One-API Channel 1" {
		t.Fatalf("One-API 默认命名不一致：%+v", result.Accounts)
	}

	// items 包装同样被识别。
	result = w2PreviewSource(t, env, map[string]any{"items": []any{map[string]any{"type": "openai", "key": "sk-one-2", "models": "gpt-4o-mini"}}},
		importSourceOneAPI, adminID)
	if result.Source.Accepted != 1 {
		t.Fatalf("items 包装未识别：%+v", result.Source)
	}

	// items 非数组时整体回退为单条记录，按未知 OpenAI 类型跳过。
	result = w2PreviewSource(t, env, map[string]any{"items": "x"}, importSourceNewAPI, adminID)
	if result.Source.Accepted != 0 || !strings.Contains(w2SourceText(result), "Channel 不是该来源定义的 OpenAI 类型") {
		t.Fatalf("消息不一致：%s", w2SourceText(result))
	}
	result = w2PreviewSource(t, env, "not-json", importSourceOneAPI, adminID)
	if !strings.Contains(w2SourceText(result), "One-API 导入内容必须是 JSON") {
		t.Fatalf("消息不一致：%s", w2SourceText(result))
	}
}
