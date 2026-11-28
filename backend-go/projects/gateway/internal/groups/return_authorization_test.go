package groups

import (
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
)

// findSinkEntry returns the recorded operation-log entry with the given
// module/action pair (the sink records synchronously at the route boundary).
func findSinkEntry(env *testEnv, module, action string) *authsys.OperationLogEntry {
	env.sink.mu.Lock()
	defer env.sink.mu.Unlock()
	for i := range env.sink.entries {
		entry := &env.sink.entries[i]
		if entry.Module == module && entry.Action == action {
			return entry
		}
	}
	return nil
}

// TestGroupsDeleteAuditTargetsLockedIn closes the M05 handover: the delete
// audit record carries the affected route-strategy sample targets next to the
// count metadata (Node groups.routes.ts delete log).
func TestGroupsDeleteAuditTargetsLockedIn(t *testing.T) {
	env := newTestEnv(t)
	ownerID := env.login(t, "owner", "owner-pass", "user")

	groupID, _ := env.createGroup(t, "/__aisys__/api/my-groups", "audited")
	// The BUG-0163 delete guard keeps the last enabled group of a bound
	// strategy alive: bind an alternative enabled group so both strategies
	// survive the delete as affected (not blocking).
	alternativeID, _ := env.createGroup(t, "/__aisys__/api/my-groups", "alternative")
	for _, strategyID := range []string{"rs-a", "rs-b"} {
		env.exec(t, `INSERT INTO route_strategies (id, system_account_id, name, status) VALUES (?, ?, ?, 'active')`,
			strategyID, ownerID, "策略 "+strategyID)
		env.bindRouteStrategy(t, strategyID, ownerID, groupID, "active")
		env.bindRouteStrategy(t, strategyID, ownerID, alternativeID, "active")
	}

	code, payload := env.do(t, http.MethodDelete, "/__aisys__/api/my-groups/"+groupID, "")
	if code != http.StatusNoContent {
		t.Fatalf("delete: %d %v", code, payload)
	}
	entry := findSinkEntry(env, "groups", "delete")
	if entry == nil {
		t.Fatal("delete operation log missing")
	}
	if len(entry.Targets) != 2 {
		t.Fatalf("delete targets must carry the affected route strategies: %+v", entry.Targets)
	}
	for index, target := range entry.Targets {
		wantID := []string{"rs-a", "rs-b"}[index]
		if target.TargetType != "route_strategy" || target.TargetID != wantID ||
			target.TargetName != "策略 "+wantID || target.Relation != "affected" ||
			target.TargetOwnerSystemAccountID != ownerID {
			t.Fatalf("target %d drift: %+v", index, target)
		}
	}
	for _, change := range entry.Changes {
		if change.Field != "deleted" {
			continue
		}
		// safeChange('deleted', '删除状态', false, true): booleans stay native.
		if change.BeforeValue != false || change.AfterValue != true {
			t.Fatalf("deleted change must carry native booleans: %+v", change)
		}
		if change.Before != "" || change.After != "" {
			t.Fatalf("deleted change must not fall back to strings: %+v", change)
		}
	}
}

// TestReturnAuthorizationRoutesRetired pins the revision-33 归还退役（§6.2）：
// POST /my-groups/{id}/return-authorization 与管理面
// POST /groups/{id}/return-authorization 均不再挂载，内核按 404 应答，且
// 不写任何授权审计记录。接收方终止使用只有「停用」一条路径（§5.3）。
func TestReturnAuthorizationRoutesRetired(t *testing.T) {
	env := newTestEnv(t)
	_ = env.login(t, "owner", "owner-pass", "user")
	groupID, _ := env.createGroup(t, "/__aisys__/api/my-groups", "not-returnable")
	_ = env.login(t, "grantee", "grantee-pass", "user")
	env.login(t, "root", "root-pass", "super_admin")

	if code, _ := env.do(t, http.MethodPost, "/__aisys__/api/my-groups/"+groupID+"/return-authorization", ""); code != http.StatusNotFound {
		t.Fatalf("retired my-groups return route = %d, want 404", code)
	}
	// 管理面代归还入口（revision 28 批已移除，revision 33 不恢复）。
	if code, _ := env.do(t, http.MethodPost, "/__aisys__/api/groups/"+groupID+"/return-authorization?systemAccountId=grantee", ""); code != http.StatusNotFound {
		t.Fatalf("retired admin return route = %d, want 404", code)
	}
	if code, _ := env.do(t, http.MethodPost, "/__aisys__/api/groups/"+groupID+"/return-authorization", ""); code != http.StatusNotFound {
		t.Fatalf("retired admin return route (no scope) = %d, want 404", code)
	}
	if entry := findSinkEntry(env, "authorizations", "return"); entry != nil {
		t.Fatalf("retired return routes must not write an audit record: %+v", entry)
	}
}
