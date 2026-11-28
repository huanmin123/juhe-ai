package groups

import (
	"net/http"
	"testing"
)

// TestPausedAuthorizedGroupHiddenFromListAndDetail pins the revision-33
// 用户裁决（授权发送与领取设计 §5.3/§10.3.10）：接收方停用（paused）或授权
// 失效（expired）后，授权分组从「我的分组」列表与分组详情整体不可见，
// 恢复 active 后重新出现；owner 自有分组不受影响（authorizedArmWhere /
// 详情臂 status = 'active'）。
func TestPausedAuthorizedGroupHiddenFromListAndDetail(t *testing.T) {
	env := newTestEnv(t)
	ownerID := env.login(t, "owner", "owner-pass", "user")
	groupID, _ := env.createGroup(t, "/__aisys__/api/my-groups", "authorized-visible")
	granteeID := env.login(t, "grantee", "grantee-pass", "user")
	now := "2026-11-23T00:00:00Z"
	env.exec(t, `INSERT INTO group_authorization_settings (authorization_id, system_account_id, group_id, group_type, created_at, updated_at)
		VALUES ('authz-visibility-1', ?, ?, 'personal', ?, ?)`, granteeID, groupID, now, now)
	env.exec(t, `INSERT INTO resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id, scope, status, created_by, created_at, updated_at)
		VALUES ('authz-visibility-1', 'group', ?, ?, ?, 'use', 'active', ?, ?, ?)`, groupID, ownerID, granteeID, ownerID, now, now)

	// active：授权分组对接收方可见（列表 + 详情）。
	code, body := env.do(t, http.MethodGet, "/__aisys__/api/my-groups", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, body)
	}
	if !listContainsGroup(t, body, "authorized-visible") {
		t.Fatal("active authorized group must be listed for grantee")
	}
	if code, _ := env.do(t, http.MethodGet, "/__aisys__/api/my-groups/"+groupID, ""); code != http.StatusOK {
		t.Fatalf("detail: %d", code)
	}

	// paused（接收方停用）：列表与详情整体不可见。
	env.exec(t, `UPDATE resource_authorizations SET status = 'paused' WHERE id = 'authz-visibility-1'`)
	code, body = env.do(t, http.MethodGet, "/__aisys__/api/my-groups", "")
	if code != http.StatusOK {
		t.Fatalf("paused list: %d %v", code, body)
	}
	if listContainsGroup(t, body, "authorized-visible") {
		t.Fatal("paused authorized group must be hidden from grantee list (revision 33 用户裁决)")
	}
	if code, detail := env.do(t, http.MethodGet, "/__aisys__/api/my-groups/"+groupID, ""); code == http.StatusOK {
		t.Fatalf("paused authorized group detail must not resolve: %d %v", code, detail)
	}

	// expired（授权到期）：同样不可见。
	env.exec(t, `UPDATE resource_authorizations SET status = 'expired' WHERE id = 'authz-visibility-1'`)
	if _, body := env.do(t, http.MethodGet, "/__aisys__/api/my-groups", ""); listContainsGroup(t, body, "authorized-visible") {
		t.Fatal("expired authorized group must be hidden from grantee list")
	}

	// 恢复 active：重新可见。
	env.exec(t, `UPDATE resource_authorizations SET status = 'active' WHERE id = 'authz-visibility-1'`)
	if _, body := env.do(t, http.MethodGet, "/__aisys__/api/my-groups", ""); !listContainsGroup(t, body, "authorized-visible") {
		t.Fatal("reactivated authorized group must be listed again")
	}
}

// listContainsGroup reports whether the my-groups list payload contains a
// group with the given name ({data:{items:[{name}]}} envelope).
func listContainsGroup(t *testing.T, payload any, name string) bool {
	t.Helper()
	envelope, ok := payload.(map[string]any)
	if !ok {
		t.Fatalf("unexpected list payload: %v", payload)
	}
	data, ok := envelope["data"].(map[string]any)
	if !ok {
		t.Fatalf("list payload has no data envelope: %v", envelope)
	}
	items, ok := data["items"].([]any)
	if !ok {
		t.Fatalf("list payload has no items: %v", data)
	}
	for _, item := range items {
		itemMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if itemMap["name"] == name {
			return true
		}
	}
	return false
}
