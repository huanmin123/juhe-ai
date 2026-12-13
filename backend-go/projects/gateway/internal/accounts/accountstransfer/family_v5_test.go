package accountstransfer

import (
	"strings"
	"testing"
)

func TestParseExportBodyFamilyIDs(t *testing.T) {
	valid := []map[string]any{
		{"accountIds": []any{"acc-1"}, "familyIds": []any{"fam-1"}},
		{"familyIds": []any{"fam-1"}},
		{"accountIds": []any{"acc-1"}},
	}
	for index, body := range valid {
		parsed, ok := ParseExportBody(body)
		if !ok || !parsed.ByIDs {
			t.Fatalf("case %d 应被接受：ok=%v parsed=%+v", index, ok, parsed)
		}
	}
	parsed, ok := ParseExportBody(map[string]any{
		"accountIds": []any{"acc-1"}, "familyIds": []any{"fam-1"},
	})
	if !ok || len(parsed.AccountIDs) != 1 || len(parsed.FamilyIDs) != 1 {
		t.Fatalf("混选导出解析不一致：ok=%v parsed=%+v", ok, parsed)
	}
	invalid := []map[string]any{
		{"familyIds": []any{}},
		{"familyIds": []any{""}},
		{"familyIds": []any{"fam-1"}, "filters": map[string]any{}},
		{"familyIds": "fam-1"},
	}
	for index, body := range invalid {
		if _, ok := ParseExportBody(body); ok {
			t.Fatalf("case %d 应被拒绝：%+v", index, body)
		}
	}
}

func TestFamilySharedToAccountRecord(t *testing.T) {
	record, credentials, err := familySharedToAccountRecord(map[string]any{
		"providerCode":   "gpt",
		"protocolFamily": "openai",
		"protocols":      []any{"chat_completions", "responses"},
		"testProtocol":   "chat_completions",
		"supportedModels": []any{
			map[string]any{"model": "gpt-4o-mini", "matchMode": "exact"},
		},
		"serviceTierOverride":     "priority",
		"reasoningEffortOverride": "high",
		"errorPolicyRules":        []any{},
		"responseInspectionRules": []any{},
	})
	if err != nil {
		t.Fatalf("shared 转换失败：%v", err)
	}
	if record["protocolFace"] != "chat_completions" {
		t.Fatalf("protocolFace 应由 testProtocol 派生：%+v", record)
	}
	if _, exists := record["serviceTierOverride"]; exists {
		t.Fatalf("类型化覆盖字段不应留在账户记录：%+v", record)
	}
	if credentials["service_tier_override"] != "priority" ||
		credentials["reasoning_effort_override"] != "high" {
		t.Fatalf("覆盖字段未映射到凭据：%+v", credentials)
	}
	if _, ok := credentials["error_handling_rules"]; !ok {
		t.Fatalf("错误规则未映射到凭据：%+v", credentials)
	}
	if _, ok := credentials["response_inspection_rules"]; !ok {
		t.Fatalf("响应检查规则未映射到凭据：%+v", credentials)
	}

	if _, _, err := familySharedToAccountRecord(map[string]any{
		"serviceTierOverride": float64(1),
	}); err == nil || !strings.Contains(err.Error(), "serviceTierOverride") {
		t.Fatalf("非法覆盖字段应拒绝：%v", err)
	}
}

func TestRenderImportFamilyItemsNestsMembers(t *testing.T) {
	families := []importFamilyPlan{{
		item: ImportFamilyItem{Index: 1, Action: ImportActionCreate, Messages: []string{}},
		members: []importAccountPlan{{
			item: ImportItem{Index: 1, Action: ImportActionCreate, Messages: []string{}},
		}},
	}}
	items := renderImportFamilyItems(families)
	if len(items) != 1 || len(items[0].Members) != 1 {
		t.Fatalf("族成员未嵌套渲染：%+v", items)
	}
}

func TestRecountImportPlanSummary(t *testing.T) {
	plan := &ImportPlan{result: &ImportResult{
		Accounts: []ImportItem{{Action: ImportActionCreate}},
		Families: []ImportFamilyItem{{
			Action: ImportActionFailed,
			Members: []ImportItem{
				{Action: ImportActionFailed},
				{Action: ImportActionFailed},
			},
		}},
	}}
	recountImportPlanSummary(plan)
	if plan.result.Summary.Accounts.Total != 3 || plan.result.Summary.Accounts.Failed != 2 ||
		plan.result.Summary.Accounts.Create != 1 {
		t.Fatalf("账户汇总重算不一致：%+v", plan.result.Summary.Accounts)
	}
	if plan.result.Summary.Families == nil || plan.result.Summary.Families.Failed != 1 {
		t.Fatalf("族汇总重算不一致：%+v", plan.result.Summary.Families)
	}
}

func TestValidateImportRootV5(t *testing.T) {
	family := func(members int) map[string]any {
		items := make([]any, 0, members)
		for index := 0; index < members; index++ {
			items = append(items, map[string]any{
				"credentials": map[string]any{"api_key": "sk-" + string(rune('a'+index%26))},
			})
		}
		return map[string]any{"name": "族", "members": items}
	}
	base := func(version int, accounts, families []any) map[string]any {
		document := map[string]any{
			"type":    AccountImportProtocolType,
			"version": float64(version),
		}
		if accounts != nil {
			document["accounts"] = accounts
		}
		if families != nil {
			document["families"] = families
		}
		return document
	}

	// v5 允许只含 families，成员计入总账户数。
	messages := []string{}
	accounts, families, _, version, ok := validateImportRoot(base(5, nil, []any{family(2)}), &messages)
	if !ok || version != 5 || len(accounts) != 0 || len(families) != 1 {
		t.Fatalf("v5 families-only 应被接受：ok=%v version=%d accounts=%d families=%d messages=%v",
			ok, version, len(accounts), len(families), messages)
	}

	// v4 携带 families 必须拒绝。
	messages = []string{}
	if _, _, _, _, ok := validateImportRoot(base(4, []any{map[string]any{"name": "a"}}, []any{family(1)}), &messages); ok ||
		!strings.Contains(strings.Join(messages, "；"), "families 仅支持 version 5") {
		t.Fatalf("v4 + families 应拒绝：ok=%v messages=%v", ok, messages)
	}

	// 独立账户与成员合计 51 超出单次上限；合计 50 仍接受。
	standalone := make([]any, 50)
	for index := range standalone {
		standalone[index] = map[string]any{"name": "a"}
	}
	messages = []string{}
	if _, _, _, _, ok := validateImportRoot(base(5, standalone, []any{family(1)}), &messages); ok ||
		!strings.Contains(strings.Join(messages, "；"), "单次最多导入 50 条账户") {
		t.Fatalf("51 个账户应拒绝：ok=%v messages=%v", ok, messages)
	}
	messages = []string{}
	if _, _, _, _, ok := validateImportRoot(base(5, standalone[:49], []any{family(1)}), &messages); !ok {
		t.Fatalf("50 个账户应接受：messages=%v", messages)
	}
}
