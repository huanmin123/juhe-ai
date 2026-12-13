package accounts

// 父子账户 P4 整族启停防重定向 PG 回归：同一族 TTL 内停用后立即启用不得被
// 幂等防重误判（复审 M3，status 参与默认防重指纹）。

import (
	"context"
	"net/http"
	"testing"
)

func TestFamilyP4StatusDedupeAllowsReversePG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P4启停族", []string{"sk-p4-status-a", "sk-p4-status-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p4-status-a", "sk-p4-status-b"}, scope)
	if err != nil || created.Family == nil {
		t.Fatalf("CreateBatchFamily 失败：%v", err)
	}
	path := "/__aisys__/api/account-families/" + created.Family.ID + "/status"
	code, payload := env.do(t, http.MethodPost, path, `{"status":"disabled"}`)
	if code != http.StatusOK {
		t.Fatalf("整族停用应 200：%d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodPost, path, `{"status":"active"}`)
	if code != http.StatusOK {
		t.Fatalf("TTL 内反向启用不得被判重复：%d %v", code, payload)
	}
}
