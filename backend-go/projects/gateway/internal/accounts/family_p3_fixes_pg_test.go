package accounts

// P3 复审修复定向 PG 回归：子账户按 ID 深读（人工测试/流量迁移/强制激活）、
// 成员新增防重指纹、未分组父行拒绝、父行状态聚合与多状态筛选、公开面平铺。

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestFamilyP3ReviewFixesPG(t *testing.T) {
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

	created := createFamily("复审修复族", []string{"sk-fix-a", "sk-fix-b"})
	childID := created.Accounts[0].ID

	// B1：子账户按 ID 深读不再被主列表的 family_id IS NULL 排除。
	view, err := env.store.FindAccountForTestView(ctx, scope, childID)
	if err != nil || view == nil {
		t.Fatalf("子账户测试视图应可读：view=%+v err=%v", view, err)
	}
	summary, err := env.store.findTrafficSummary(ctx, childID, scope)
	if err != nil || summary == nil {
		t.Fatalf("子账户流量迁移摘要应可读：summary=%+v err=%v", summary, err)
	}
	forceSummary, err := env.store.findForceActivateSummary(ctx, childID, adminID)
	if err != nil || forceSummary == nil {
		t.Fatalf("子账户强制激活摘要应可读：summary=%+v err=%v", forceSummary, err)
	}
	// 枚举面仍排除子账户。
	mainPage, err := env.store.ListPage(ctx, scope, ListOptions{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("ListPage 失败：%v", err)
	}
	for _, item := range mainPage.Items {
		if item.ID == childID {
			t.Fatalf("子账户仍不得出现在主列表")
		}
	}
	options, err := env.store.ListOptionSummaries(ctx, scope, ListOptions{PageSize: 50})
	if err != nil {
		t.Fatalf("ListOptionSummaries 失败：%v", err)
	}
	for _, option := range options {
		if option.ID == childID {
			t.Fatalf("子账户仍不得出现在 options 枚举面")
		}
	}

	// B2：不同 Key 的成员新增在防重窗口内都应成功；同载荷立即重发才 409。
	addMember := func(key string) (int, map[string]any) {
		t.Helper()
		payload := `{"apiKey":"` + key + `","priority":5}`
		return env.do(t, http.MethodPost, "/__aisys__/api/account-families/"+created.Family.ID+"/members", payload)
	}
	if code, _ := addMember("sk-fix-c"); code != http.StatusCreated {
		t.Fatalf("第一次成员新增应 201，实际 %d", code)
	}
	if code, _ := addMember("sk-fix-d"); code != http.StatusCreated {
		t.Fatalf("不同 Key 的成员新增应 201（防重指纹不得恒定），实际 %d", code)
	}
	if code, _ := addMember("sk-fix-d"); code != http.StatusConflict {
		t.Fatalf("同载荷立即重发应 409，实际 %d", code)
	}

	// M2：未分组父行新增成员拒绝且零写入。
	orphan := createFamily("未分组父行", []string{"sk-fix-e", "sk-fix-f"})
	if _, err := env.db.Exec(`UPDATE juhe_business.account_families SET group_id = NULL WHERE id = $1`, orphan.Family.ID); err != nil {
		t.Fatalf("清空父行分组失败：%v", err)
	}
	if _, _, err := env.store.AddFamilyMember(ctx, scope, orphan.Family.ID, FamilyMemberAddInput{APIKey: "sk-fix-g"}); err == nil ||
		!strings.Contains(err.Error(), "父账户未分组") {
		t.Fatalf("未分组父行新增应拒绝：%v", err)
	}
	if got := env.queryCell(t, `SELECT COUNT(*) FROM juhe_business.accounts WHERE family_id = ? AND deleted_at IS NULL`, orphan.Family.ID); got != "2" {
		t.Fatalf("未分组父行新增必须零写入，成员数=%s", got)
	}

	// M1：限流与质量隔离计入 temporary_unavailable；多状态筛选按聚合状态命中。
	agg := createFamily("状态聚合族", []string{"sk-agg-a", "sk-agg-b"})
	statusFamily := agg.Family.ID
	if _, err := env.db.Exec(`UPDATE juhe_business.accounts SET status = 'rate_limited' WHERE id = $1`, agg.Accounts[0].ID); err != nil {
		t.Fatalf("置限流状态失败：%v", err)
	}
	if _, err := env.db.Exec(`UPDATE juhe_business.accounts SET status = 'quality_isolated' WHERE id = $1`, agg.Accounts[1].ID); err != nil {
		t.Fatalf("置质量隔离状态失败：%v", err)
	}
	page, err := env.store.ListPage(ctx, scope, ListOptions{Page: 1, PageSize: 50, Status: "temporary_unavailable"})
	if err != nil {
		t.Fatalf("状态筛选失败：%v", err)
	}
	found := false
	for _, item := range page.Items {
		if item.ID != statusFamily {
			continue
		}
		found = true
		if item.Status != "temporary_unavailable" || item.StatusCounts == nil ||
			item.StatusCounts.TemporaryUnavailable != 2 {
			t.Fatalf("父行状态聚合错误：status=%s counts=%+v", item.Status, item.StatusCounts)
		}
	}
	if !found {
		t.Fatalf("temporary_unavailable 筛选必须命中父行 %s", statusFamily)
	}
	page, err = env.store.ListPage(ctx, scope, ListOptions{Page: 1, PageSize: 50, Status: "active,disabled"})
	if err != nil {
		t.Fatalf("多状态筛选失败：%v", err)
	}
	for _, item := range page.Items {
		if item.ID == statusFamily {
			t.Fatalf("多状态筛选不得命中聚合状态为 temporary_unavailable 的父行")
		}
	}

	// M4：公开面平铺视图——子账户可见、父容器行不出现。
	flat, err := env.store.ListPage(ctx, scope, ListOptions{Page: 1, PageSize: 50, FlatFamilyView: true})
	if err != nil {
		t.Fatalf("平铺列表失败：%v", err)
	}
	foundChild, foundParent := false, false
	for _, item := range flat.Items {
		if item.ID == childID {
			foundChild = true
		}
		if item.ID == statusFamily {
			foundParent = true
		}
	}
	if !foundChild || foundParent {
		t.Fatalf("公开面平铺口径错误：child=%v parent=%v", foundChild, foundParent)
	}
	// HTTP 面：/my-accounts 必须真正启用平铺视图，父行不可见、子账户仍可见。
	code, payload := env.do(t, http.MethodGet, "/__aisys__/api/my-accounts?page=1&pageSize=50", "")
	if code != http.StatusOK {
		t.Fatalf("my-accounts 列表应 200：%d %v", code, payload)
	}
	httpItems := listItems(t, payload)
	if _, ok := httpItems[statusFamily]; ok {
		t.Fatalf("my-accounts 不得返回父容器行：%v", httpItems[statusFamily])
	}
	if _, ok := httpItems[childID]; !ok {
		t.Fatalf("my-accounts 平铺视图应保留子账户 %s：%v", childID, httpItems)
	}
}
