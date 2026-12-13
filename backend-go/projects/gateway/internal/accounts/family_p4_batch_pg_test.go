package accounts

// 父行批量编辑定向 PG 回归（父子账户设计 §10.4/§13.5）：族级档位/特权/锁死
// 逐字段作用到每个父容器，子账户共享配置 fan-out；未知字段由解析层拒绝。

import (
	"context"
	"testing"
)

func TestFamilyP4BatchUpdatePG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	createFamily := func(name string, keys []string) *BatchCreateResult {
		base := familyCreateTestInput(adminID, name, keys)
		input := base.Members[0]
		input.Name = base.Name
		input.BaseURL = base.BaseURL
		input.GroupID = &base.GroupID
		created, err := env.store.CreateBatchFamily(ctx, input, keys, scope)
		if err != nil {
			t.Fatalf("创建族 %s 失败：%v", name, err)
		}
		return created
	}
	first := createFamily("批量族一", []string{"sk-batch-a", "sk-batch-b"})
	second := createFamily("批量族二", []string{"sk-batch-c", "sk-batch-d"})

	tier := 4
	lock := true
	shared := map[string]any{"tags": []any{"批量标签"}}
	result, err := env.store.BatchUpdateFamilies(ctx, scope, FamilyBatchUpdateInput{
		Targets: []FamilyBatchUpdateTarget{
			{FamilyID: first.Family.ID},
			{FamilyID: second.Family.ID},
			{FamilyID: "afam_missing"},
		},
		Shared: shared, SharedPresent: true,
		FamilyTier: &tier, LockEnabled: &lock,
	})
	if err != nil {
		t.Fatalf("BatchUpdateFamilies 失败：%v", err)
	}
	if len(result.Items) != 2 || len(result.Skipped) != 1 || result.Skipped[0].FamilyID != "afam_missing" {
		t.Fatalf("批量编辑结果汇总错误：%+v", result)
	}
	for _, family := range []*BatchCreateResult{first, second} {
		detail, err := env.store.GetFamilyDetail(ctx, scope, family.Family.ID)
		if err != nil {
			t.Fatalf("读取父详情失败：%v", err)
		}
		if detail.FamilyTier != tier || !detail.LockEnabled {
			t.Fatalf("族级字段未生效：%+v", detail)
		}
		if len(detail.Shared.Tags) != 1 || detail.Shared.Tags[0] != "批量标签" {
			t.Fatalf("共享配置未整包覆盖：%+v", detail.Shared)
		}
		for _, member := range family.Accounts {
			// 子账户标签随父 fan-out 重建。
			names := env.queryCell(t, `SELECT string_agg(t.name, ',' ORDER BY t.name)
				FROM juhe_business.account_tag_bindings at
				JOIN juhe_business.account_tags t ON t.id = at.tag_id
				WHERE at.account_id = ?`, member.ID)
			if names != "批量标签" {
				t.Fatalf("子账户 %s 标签未继承：%q", member.ID, names)
			}
		}
	}

	// 解析层：父不支持的字段与互斥特权组合直接 400。
	if _, message := parseFamilyBatchUpdateBody(map[string]any{
		"targets": []any{map[string]any{"familyId": first.Family.ID}},
		"updates": map[string]any{"priority": float64(1)},
	}); message == "" {
		t.Fatalf("父行批量编辑必须拒绝子账户专属字段")
	}
	if _, message := parseFamilyBatchUpdateBody(map[string]any{
		"targets": []any{map[string]any{"familyId": first.Family.ID}},
		"updates": map[string]any{
			"superPriorityEnabled": true,
			"fallbackEnabled":      true,
		},
	}); message == "" {
		t.Fatalf("整族超级优先与降级备用必须互斥")
	}
}
