package accounts

// 父子账户 P4 父编辑定向 PG 回归：详情上下文、canonical shared 回显、
// CAS、父层字段 + shared fan-out、同值保存不推进修订号、父名跨表冲突。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFamilyP4DetailAndPatchPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P4族", []string{"sk-p4-a", "sk-p4-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p4-a", "sk-p4-b"}, scope)
	if err != nil {
		t.Fatalf("CreateBatchFamily 失败：%v", err)
	}
	familyID := created.Family.ID

	detail, err := env.store.GetFamilyDetail(ctx, scope, familyID)
	if err != nil {
		t.Fatalf("GetFamilyDetail 失败：%v", err)
	}
	if detail.MemberCount != 2 || detail.GroupName == nil || *detail.GroupName != "默认分组" ||
		detail.Shared.ProviderCode != "gpt" || detail.Shared.ProtocolFamily != "openai" ||
		detail.Shared.CapabilityDomain != "chat" || len(detail.Shared.Protocols) == 0 {
		t.Fatalf("父详情字段不完整：%+v shared=%+v", detail, detail.Shared)
	}
	revisionBefore := detail.ConfigRevision
	memberRevisions := map[string]string{}
	rows, err := env.db.Query(`SELECT id, config_revision FROM juhe_business.accounts WHERE family_id = $1`, familyID)
	if err != nil {
		t.Fatalf("读取成员修订号失败：%v", err)
	}
	for rows.Next() {
		var id string
		var revision int64
		if err := rows.Scan(&id, &revision); err != nil {
			rows.Close()
			t.Fatalf("扫描成员修订号失败：%v", err)
		}
		memberRevisions[id] = floatText(float64(revision))
	}
	rows.Close()

	shared := map[string]any{
		"protocols":            []string{"chat_completions", "responses"},
		"testProtocol":         "chat_completions",
		"supportedModels":      []map[string]any{{"model": "gpt-4o-mini", "matchMode": "exact"}},
		"healthCheckModel":     "gpt-4o-mini",
		"proxyProfileId":       nil,
		"proxyPoolId":          nil,
		"tags":                 []string{"P4标签"},
		"availabilitySchedule": nil,
		"temporaryUnavailableContinuousProbeEnabled": true,
		"backgroundProbeEnabled":                     true,
		"modelMappings":                              []any{},
		"serviceTierOverride":                        "priority",
		"reasoningEffortOverride":                    "high",
		"errorPolicyRules":                           []any{},
		"errorHandlingRuleOverrides":                 []any{},
		"responseInspectionRules":                    []any{},
	}
	raw, _ := json.Marshal(shared)
	name := "P4族新名"
	tier := 3
	fallback := true
	result, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: revisionBefore,
		Name:                   &name,
		FamilyTier:             &tier,
		FallbackEnabled:        &fallback,
		SharedRaw:              ptrString(string(raw)),
	})
	if err != nil {
		t.Fatalf("PatchFamily 失败：%v", err)
	}
	if result.Detail.Name != name || result.Detail.FamilyTier != tier || !result.Detail.FallbackEnabled ||
		result.Detail.ConfigRevision != revisionBefore+1 {
		t.Fatalf("父行未按预期更新：%+v", result.Detail)
	}
	if !containsString(result.ChangedFields, "shared") || !containsString(result.ChangedFields, "familyTier") {
		t.Fatalf("changedFields 缺共享/族档位：%v", result.ChangedFields)
	}
	if len(result.ChangedMemberIDs) != 2 {
		t.Fatalf("应按 shared fan-out 更新 2 个子账户：%v", result.ChangedMemberIDs)
	}
	for id := range memberRevisions {
		var revision int64
		if err := env.db.QueryRow(`SELECT config_revision FROM juhe_business.accounts WHERE id = $1`, id).Scan(&revision); err != nil {
			t.Fatalf("读取子账户修订号失败：%v", err)
		}
		if floatText(float64(revision)) == memberRevisions[id] {
			t.Fatalf("子账户 %s 修订号未推进", id)
		}
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.account_tag_bindings b
		JOIN juhe_business.account_tags t ON t.id = b.tag_id
		WHERE t.name = 'P4标签' AND b.account_id IN
			(SELECT id FROM juhe_business.accounts WHERE family_id = ?)`, familyID); got != 2 {
		t.Fatalf("父 shared 标签未 fan-out 到 2 个子账户：%d", got)
	}

	// 同值保存：父与子修订号都不推进。
	same, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: revisionBefore + 1,
		Name:                   &name,
		FamilyTier:             &tier,
		FallbackEnabled:        &fallback,
		SharedRaw:              ptrString(string(raw)),
	})
	if err != nil {
		t.Fatalf("同值 PatchFamily 失败：%v", err)
	}
	if len(same.ChangedFields) != 0 || len(same.ChangedMemberIDs) != 0 || same.Detail.ConfigRevision != revisionBefore+1 {
		t.Fatalf("同值保存不应推进修订号：%+v", same)
	}

	// CAS 冲突零写入。
	if _, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: revisionBefore, Name: &name,
	}); err == nil || !strings.Contains(err.Error(), RevisionConflictMessage) {
		t.Fatalf("父编辑 CAS 冲突应 409：%v", err)
	}

	// 父名与已有独立账户名冲突。
	conflict := base.Members[0]
	conflict.Name = "P4冲突账户"
	conflict.BaseURL = base.BaseURL
	conflict.GroupID = &base.GroupID
	conflict.FamilyID = nil
	if _, err := env.store.Create(ctx, conflict, scope); err != nil {
		t.Fatalf("预置冲突账户失败：%v", err)
	}
	conflictName := "P4冲突账户"
	if _, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: revisionBefore + 1, Name: &conflictName,
	}); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatalf("父名与账户名冲突应拒绝：%v", err)
	}

	// shared 内连接身份直接 400。
	badRaw := `{"protocols":["chat_completions"],"testProtocol":"chat_completions",
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],
		"healthCheckModel":"gpt-4o-mini","providerCode":"gpt"}`
	if _, err := env.store.PatchFamily(ctx, scope, familyID, FamilyPatchInput{
		ExpectedConfigRevision: revisionBefore + 1, SharedRaw: &badRaw,
	}); err == nil || !strings.Contains(err.Error(), "未知字段") {
		t.Fatalf("shared 连接身份应拒绝：%v", err)
	}
}

func ptrString(value string) *string { return &value }
