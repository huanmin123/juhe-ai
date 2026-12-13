package accounts

// 父子账户 P3 定向 PG 回归：relationMode=family 批量创建、主列表父行聚合与
// 子账户排除、成员端点（列表 + 新增）、options 枚举排除、子账户克隆拒绝。

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestFamilyP3ListMembersAndBatchPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P3族", []string{"sk-p3-a", "sk-p3-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p3-a", "sk-p3-b"}, scope)
	if err != nil {
		t.Fatalf("CreateBatchFamily 失败：%v", err)
	}
	if created.Family == nil || created.Family.MemberCount != 2 || len(created.Accounts) != 2 {
		t.Fatalf("父子批量创建结果不完整：%+v", created)
	}
	familyID := created.Family.ID

	// 主列表：父行出现、子账户不出现。
	page, err := env.store.ListPage(ctx, scope, ListOptions{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("ListPage 失败：%v", err)
	}
	foundFamily := false
	for _, item := range page.Items {
		if item.ID == familyID {
			foundFamily = true
			if item.RowType != "family" || item.MemberCount == nil || *item.MemberCount != 2 {
				t.Fatalf("父行聚合不完整：%+v", item)
			}
			if item.StatusCounts == nil {
				t.Fatalf("父行缺状态计数：%+v", item)
			}
			// 父行可用性投影使用账户行同词汇（复审 minor #3）：子账户可调度时
			// 父行 effectiveAvailability=available，presentation 同步可映射。
			if !item.EffectiveAvailability.Available || item.EffectiveAvailability.Status != "available" {
				t.Fatalf("父行可用性投影错误：%+v", item.EffectiveAvailability)
			}
			if item.AvailabilityPresentation == nil || item.AvailabilityPresentation.Status != "available" ||
				item.AvailabilityPresentation.Label != "可调度" {
				t.Fatalf("父行 availabilityPresentation 缺失或未映射：%+v", item.AvailabilityPresentation)
			}
		}
		for _, account := range created.Accounts {
			if item.ID == account.ID {
				t.Fatalf("子账户 %s 不应出现在主列表", account.ID)
			}
		}
	}
	if !foundFamily {
		t.Fatalf("主列表缺父行 %s：%+v", familyID, page.Items)
	}

	// 成员端点：行形状与主列表一致，带 familyId 与 Key 掩码，按创建顺序返回。
	members, err := env.store.ListFamilyMembers(ctx, scope, familyID)
	if err != nil {
		t.Fatalf("ListFamilyMembers 失败：%v", err)
	}
	if len(members) != 2 || members[0].ID != created.Accounts[0].ID || members[1].ID != created.Accounts[1].ID {
		t.Fatalf("成员列表不一致：%+v", members)
	}
	for _, member := range members {
		if member.FamilyID == nil || *member.FamilyID != familyID || member.APIKeyPreview == "" {
			t.Fatalf("成员行缺 familyId/apiKeyPreview：%+v", member)
		}
	}

	// options 枚举面不含子账户。
	options, err := env.store.ListOptionSummaries(ctx, scope, ListOptions{PageSize: 50})
	if err != nil {
		t.Fatalf("ListOptionSummaries 失败：%v", err)
	}
	for _, option := range options {
		for _, account := range created.Accounts {
			if option.ID == account.ID {
				t.Fatalf("子账户 %s 不应出现在 options", account.ID)
			}
		}
	}

	// 成员新增：继承父共享配置，父 configRevision 同事务推进。
	revisionBefore := created.Family.ConfigRevision
	priority := 7
	member, revisionAfter, err := env.store.AddFamilyMember(ctx, scope, familyID, FamilyMemberAddInput{
		APIKey: "sk-p3-c", Priority: &priority,
	})
	if err != nil {
		t.Fatalf("AddFamilyMember 失败：%v", err)
	}
	if revisionAfter != revisionBefore+1 || member.ID == "" {
		t.Fatalf("成员新增结果不一致：member=%+v revision=%d", member, revisionAfter)
	}
	if got := env.count(t, `SELECT count(*) FROM juhe_business.accounts WHERE family_id = ?`, familyID); got != 3 {
		t.Fatalf("成员数 = %d，want 3", got)
	}
	if got := env.queryCell(t, `SELECT c.base_url FROM juhe_business.account_connections c WHERE c.account_id = ?`, member.ID); got != base.BaseURL {
		t.Fatalf("新成员未继承父 Base URL：%q", got)
	}
	if _, _, err := env.store.AddFamilyMember(ctx, scope, familyID, FamilyMemberAddInput{APIKey: "sk-p3-c"}); err == nil ||
		!strings.Contains(err.Error(), "同一族内 API Key 不能重复") {
		t.Fatalf("同族重复 Key 应拒绝：%v", err)
	}

	// 子账户不提供克隆。
	if _, err := env.store.FindCloneContext(ctx, created.Accounts[0].ID, scope); err == nil ||
		!strings.Contains(err.Error(), "子账户不提供克隆") {
		t.Fatalf("子账户克隆应拒绝：%v", err)
	}

	// HTTP 入口：relationMode=family 创建 1 父 + 2 子，响应带 family 摘要。
	payload := `{"providerCode":"gpt","name":"HTTP族","protocolFamily":"openai",` +
		`"baseUrl":"https://api.openai.com/v1","groupId":"grp-default-` + adminID + `",` +
		`"credentials":{"api_key":"sk-http-a"},` +
		`"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],` +
		`"healthCheckModel":"gpt-4o-mini","status":"active","apiKeys":["sk-http-a","sk-http-b"],` +
		`"relationMode":"family"}`
	code, response := env.do(t, http.MethodPost, "/__aisys__/api/accounts/batch", payload)
	if code != http.StatusCreated {
		t.Fatalf("relationMode=family HTTP 创建失败：%d %+v", code, response)
	}
	data := dataMap(t, response)
	familyData, _ := data["family"].(map[string]any)
	accountsData, _ := data["accounts"].([]any)
	if familyData == nil || familyData["id"] == nil || len(accountsData) != 2 {
		t.Fatalf("HTTP 父子创建响应不完整：%+v", data)
	}
}

// TestFamilyP4AvailableCountHonorsScheduleGatePG：父行 availableCount 必须
// 排除时间计划外子账户；statusCounts 把时间计划外单独成桶，不静默并入 active
// （父子账户设计 §6.1）。
func TestFamilyP4AvailableCountHonorsScheduleGatePG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P4时间计划族", []string{"sk-p4-sched-a", "sk-p4-sched-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p4-sched-a", "sk-p4-sched-b"}, scope)
	if err != nil || created.Family == nil {
		t.Fatalf("CreateBatchFamily 失败：%v", err)
	}
	env.exec(t, `UPDATE accounts SET availability_schedule_gate = 0 WHERE id = ?`, created.Accounts[0].ID)

	page, err := env.store.ListPage(ctx, scope, ListOptions{IDs: []string{created.Family.ID}, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("ListPage 失败：%v", err)
	}
	for _, item := range page.Items {
		if item.ID != created.Family.ID {
			continue
		}
		if item.AvailableCount == nil || *item.AvailableCount != 1 {
			t.Fatalf("availableCount 必须排除时间计划外子账户：%+v", item.AvailableCount)
		}
		if item.StatusCounts == nil || item.StatusCounts.Active != 1 || item.StatusCounts.ScheduleOutOfWindow != 1 {
			t.Fatalf("statusCounts 时间计划外未单独成桶：%+v", item.StatusCounts)
		}
		if !item.EffectiveAvailability.Available {
			t.Fatalf("仍有可调度成员时父行应可调度：%+v", item.EffectiveAvailability)
		}
		env.exec(t, `UPDATE accounts SET availability_schedule_gate = 0 WHERE family_id = ?`, created.Family.ID)
		page, err = env.store.ListPage(ctx, scope, ListOptions{IDs: []string{created.Family.ID}, Page: 1, PageSize: 10})
		if err != nil {
			t.Fatalf("ListPage（全部时段外）失败：%v", err)
		}
		for _, allOut := range page.Items {
			if allOut.ID != created.Family.ID {
				continue
			}
			if allOut.AvailableCount == nil || *allOut.AvailableCount != 0 ||
				allOut.StatusCounts == nil || allOut.StatusCounts.Active != 0 ||
				allOut.StatusCounts.ScheduleOutOfWindow != 2 {
				t.Fatalf("全部时段外父行聚合错误：%+v %+v", allOut.AvailableCount, allOut.StatusCounts)
			}
			if allOut.EffectiveAvailability.Available || allOut.EffectiveAvailability.Status != "schedule_out_of_window" {
				t.Fatalf("全部时段外父行应映射为非时间段：%+v", allOut.EffectiveAvailability)
			}
			return
		}
		t.Fatalf("未找到全部时段外的父行：%+v", page.Items)
	}
	t.Fatalf("未找到父行 %s：%+v", created.Family.ID, page.Items)
}
