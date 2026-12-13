package accounts

// 父子账户 P4 删除语义定向 PG 回归：普通子账户删除最后成员连带父容器、
// 整族删除、子账户父基线字段写入拒绝。

import (
	"context"
	"strings"
	"testing"
)

func TestFamilyP4DeleteAndChildWriteGuardsPG(t *testing.T) {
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

	// 两成员族：删第一个不删父，删最后一个连带删父。
	two := createFamily("删除两成员", []string{"sk-del-a", "sk-del-b"})
	outcome, err := env.store.DeleteAccount(ctx, two.Accounts[0].ID, scope)
	if err != nil || outcome == nil || !outcome.Deleted || outcome.FamilyDeleted {
		t.Fatalf("删除非最后成员结果错误：outcome=%+v err=%v", outcome, err)
	}
	if got := env.queryCell(t, `SELECT deleted_at FROM juhe_business.account_families WHERE id = ?`, two.Family.ID); got != "" {
		t.Fatalf("非最后成员删除不应软删父容器：%q", got)
	}
	outcome, err = env.store.DeleteAccount(ctx, two.Accounts[1].ID, scope)
	if err != nil || outcome == nil || !outcome.FamilyDeleted || outcome.FamilyID != two.Family.ID {
		t.Fatalf("最后成员删除应连带父容器：outcome=%+v err=%v", outcome, err)
	}
	if got := env.queryCell(t, `SELECT deleted_at FROM juhe_business.account_families WHERE id = ?`, two.Family.ID); got == "" {
		t.Fatalf("最后成员删除后父容器应软删")
	}
	if _, err := env.store.GetFamilyDetail(ctx, scope, two.Family.ID); err == nil {
		t.Fatalf("已软删父容器详情应 404")
	}

	// 显式整族删除：全部子账户软删 + 父容器软删。
	explicit := createFamily("整族删除", []string{"sk-del-c", "sk-del-d"})
	deleted, err := env.store.DeleteFamily(ctx, scope, explicit.Family.ID)
	if err != nil || deleted == nil || len(deleted.DeletedAccountIDs) != 2 {
		t.Fatalf("DeleteFamily 失败：%+v err=%v", deleted, err)
	}
	for _, account := range explicit.Accounts {
		if got := env.queryCell(t, `SELECT deleted_at FROM juhe_business.accounts WHERE id = ?`, account.ID); got == "" {
			t.Fatalf("整族删除后子账户 %s 应软删", account.ID)
		}
	}

	// 子账户父基线字段写入拒绝；子账户专属调度字段仍可写。
	guard := createFamily("子账户写保护", []string{"sk-guard-a", "sk-guard-b"})
	childID := guard.Accounts[0].ID
	var childRevision int64
	if err := env.db.QueryRow(`SELECT config_revision FROM juhe_business.accounts WHERE id = $1`, childID).Scan(&childRevision); err != nil {
		t.Fatalf("读取子账户修订号失败：%v", err)
	}
	newURL := "https://api.openai.com/v2"
	if _, err := env.store.Patch(ctx, childID, PatchInput{
		ExpectedConfigRevision: childRevision, BaseURL: &newURL,
	}, scope); err == nil || !strings.Contains(err.Error(), "父账户统一维护") {
		t.Fatalf("子账户 Base URL 写入应拒绝：%v", err)
	}
	priority := 9
	result, err := env.store.Patch(ctx, childID, PatchInput{
		ExpectedConfigRevision: childRevision, Priority: &priority,
	}, scope)
	if err != nil || result == nil || result.ConfigRevision != childRevision+1 {
		t.Fatalf("子账户专属调度字段应可写：%+v err=%v", result, err)
	}
}
