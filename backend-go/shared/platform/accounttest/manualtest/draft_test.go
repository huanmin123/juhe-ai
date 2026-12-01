package manualtest

// D3 修复（常驻审查第五轮）的回归测试：worker 侧草稿解密归一化必须对
// clientCompatibility / healthCheckEndpointMode 做 Node 枚举校验
// （account-test-tasks.repository.ts:1672-1673 / 1750-1751、1774-1779）；
// 非法值让整份草稿作废（nil → 任务回退保存账户测试路径）。

import "testing"

// validDraftRecord 返回一份通过必填校验的最小草稿。
func validDraftRecord() map[string]any {
	return map[string]any{
		"id":                      "acc_1",
		"ownerSystemAccountId":    "sys_owner",
		"groupId":                 "group_1",
		"providerCode":            "gpt",
		"name":                    "测试账户",
		"type":                    "api_key",
		"credentials":             map[string]any{"api_key": "sk-test"},
		"clientCompatibility":     "openai_standard",
		"healthCheckModel":        "gpt-test",
		"healthCheckEndpointMode": "chat_json",
	}
}

func TestNormalizeDraftSnapshotAcceptsEnumValues(t *testing.T) {
	for _, compatibility := range []string{"openai_standard", "codex_responses"} {
		record := validDraftRecord()
		record["clientCompatibility"] = compatibility
		for _, mode := range []string{"images_json", "chat_json", "chat_sse", "responses_json", "responses_sse",
			"messages_json", "messages_sse", "generate_content_json", "generate_content_sse",
			"interactions_json", "interactions_sse"} {
			record["healthCheckEndpointMode"] = mode
			if draft := normalizeDraftSnapshot(record); draft == nil {
				t.Fatalf("compatibility=%s mode=%s must normalize", compatibility, mode)
			}
		}
	}
}

func TestNormalizeDraftSnapshotRejectsInvalidEnums(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"clientCompatibility 外来值", func(record map[string]any) {
			record["clientCompatibility"] = "claude_native"
		}},
		{"clientCompatibility 空值", func(record map[string]any) {
			record["clientCompatibility"] = ""
		}},
		{"healthCheckEndpointMode 外来值", func(record map[string]any) {
			record["healthCheckEndpointMode"] = "chat_xml"
		}},
		{"healthCheckEndpointMode 词表外形态", func(record map[string]any) {
			record["healthCheckEndpointMode"] = "bogus_mode"
		}},
	}
	for _, testCase := range cases {
		record := validDraftRecord()
		testCase.mutate(record)
		if draft := normalizeDraftSnapshot(record); draft != nil {
			t.Fatalf("%s: draft must be discarded (nil), got %+v", testCase.name, draft)
		}
	}
}

func TestNormalizeDraftSnapshotCarriesOnlyEnabledModelMappings(t *testing.T) {
	record := validDraftRecord()
	record["modelMappings"] = []any{
		map[string]any{
			"sourceModel": "client-model", "sourceEndpointFamily": "chat_completions",
			"upstreamModel": "claude-target", "upstreamEndpointFamily": "messages", "enabled": true,
		},
		map[string]any{
			"sourceModel": "disabled-model", "sourceEndpointFamily": "chat_completions",
			"upstreamModel": "ignored-target", "upstreamEndpointFamily": "messages", "enabled": false,
		},
		map[string]any{"sourceModel": "incomplete"},
	}
	draft := normalizeDraftSnapshot(record)
	if draft == nil || len(draft.ModelMappings) != 1 {
		t.Fatalf("model mappings=%+v", draft)
	}
	mapping := draft.ModelMappings[0]
	if mapping.SourceModel != "client-model" || mapping.UpstreamModel != "claude-target" || mapping.UpstreamEndpointFamily != "messages" {
		t.Fatalf("enabled mapping=%+v", mapping)
	}
}

// TestNormalizeDraftSnapshotCarriesV27ModelMappings 锁定 v27 草稿信封
// （targetSupportedModel/targetEndpointFamily/sourceMatchMode）的解析：网关
// 只写目标键，worker 必须回退读取并按目标名末尾星归一目标模式。
func TestNormalizeDraftSnapshotCarriesV27ModelMappings(t *testing.T) {
	record := validDraftRecord()
	record["modelMappings"] = []any{
		map[string]any{
			"sourceModel": "alias-*", "sourceMatchMode": "prefix",
			"sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "target-*", "targetEndpointFamily": "chat_completions",
			"enabled": true,
		},
		map[string]any{
			"sourceModel": "exact-alias", "sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "exact-target", "targetEndpointFamily": "chat_completions",
		},
		map[string]any{
			"sourceModel": "disabled-*", "sourceMatchMode": "prefix",
			"sourceEndpointFamily": "chat_completions",
			"targetSupportedModel": "ignored-*", "targetEndpointFamily": "chat_completions",
			"enabled": false,
		},
	}
	draft := normalizeDraftSnapshot(record)
	if draft == nil || len(draft.ModelMappings) != 2 {
		t.Fatalf("model mappings=%+v", draft)
	}
	prefixMapping := draft.ModelMappings[0]
	if prefixMapping.SourceModel != "alias-*" ||
		prefixMapping.SourceMatchMode != "prefix" ||
		prefixMapping.UpstreamModel != "target-*" ||
		prefixMapping.UpstreamEndpointFamily != "chat_completions" ||
		prefixMapping.TargetMatchMode != "prefix" {
		t.Fatalf("v27 prefix mapping=%+v", prefixMapping)
	}
	exactMapping := draft.ModelMappings[1]
	if exactMapping.SourceModel != "exact-alias" ||
		exactMapping.SourceMatchMode != "exact" ||
		exactMapping.UpstreamModel != "exact-target" ||
		exactMapping.TargetMatchMode != "exact" {
		t.Fatalf("v27 exact mapping=%+v", exactMapping)
	}
}

// TestDraftViewHealthModelSkipsPrefix 锁定旧快照回退：检查模型缺失时首个
// prefix 通配项不能作为探测模型，必须取首个 exact 具体名。
func TestDraftViewHealthModelSkipsPrefix(t *testing.T) {
	view := draftView("secret", &DraftSnapshot{
		SupportedModels: []string{"image-*", "image-exact"},
		Credentials:     map[string]any{"api_key": "sk-test"},
	}, "", "")
	if view.HealthCheckModel != "image-exact" {
		t.Fatalf("旧快照回退应跳过 prefix 取 exact：%q", view.HealthCheckModel)
	}
}
