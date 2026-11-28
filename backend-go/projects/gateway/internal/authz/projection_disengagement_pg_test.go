package authz

import (
	"context"
	"errors"
	"testing"
	"time"
)

// revision 33 授权失效路由摘除联动钉值（授权发送与领取设计 §3.2/§10.3）：
// runtime 投影进入 paused / 终态时，接收方 route_strategy_groups 对授权分组
// 的绑定行同事务摘除；摘后无剩余绑定的策略补接收方默认分组占位
// （priority=1、weight=1、status='active'；默认分组=被摘分组或不可用不补），
// 多绑定策略不补；账户授权停用删除绑定行、实例行保留；启用无绑定必须带
// targetGroupId 重写绑定（§5.3）。

// seedRouteBinding inserts one route_strategy_groups row.
func seedRouteBinding(t *testing.T, f *fixture, strategyID, ownerID, groupID string) {
	t.Helper()
	if _, err := f.db.Exec(fixtureBind(`INSERT INTO route_strategies (id, system_account_id, name, status, created_at, updated_at)
		VALUES (?, ?, ?, 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
		ON CONFLICT(id) DO NOTHING`), strategyID, ownerID, "策略 "+strategyID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(fixtureBind(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, 2, 3, 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
		ON CONFLICT(id) DO NOTHING`), "rsg-seed-"+strategyID+"-"+groupID, strategyID, ownerID, groupID); err != nil {
		t.Fatal(err)
	}
}

func routeGroupBindings(t *testing.T, f *fixture, query string, args ...any) []map[string]any {
	t.Helper()
	rows, err := f.db.Query(fixtureBind(query), args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []map[string]any{}
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		values := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, name := range columns {
			if value, ok := values[i].([]byte); ok {
				row[name] = string(value)
			} else {
				row[name] = values[i]
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPauseGroupAuthorizationDisengagesRouteBindings pins the paused arm:
// 停用后两条策略的授权分组绑定行摘除；唯一绑定策略补默认分组占位，多绑定
// 策略不补；settings 行保留（§3.2）。
func TestPauseGroupAuthorizationDisengagesRouteBindings(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedGroup(t, "grp_auth", "owner")
	// 接收方默认分组（seedGranteeDefaultGroup → grp-default-grantee，
	// is_default=1 enabled=1）。
	seedGranteeDefaultGroup(t, f, "grantee", "")
	// 接收方的另一普通分组，供多绑定策略保留剩余绑定。
	f.seedGroup(t, "grp-other", "grantee")
	f.now = f.now.Add(time.Second)

	_, sourceID := f.createAcceptedDirectOffer(t, "group", "grp_auth", "grantee")
	_ = sourceID
	seedRouteBinding(t, f, "rs-single", "grantee", "grp_auth")
	seedRouteBinding(t, f, "rs-multi", "grantee", "grp_auth")
	seedRouteBinding(t, f, "rs-multi", "grantee", "grp-other")

	runtimeID := groupRuntimeIDFor(t, f, "grp_auth", "grantee")
	if err := f.store.SetOfferPaused(context.Background(), pausedGrantIDFor(t, f, "grp_auth", "grantee"),
		"owner", true, false, f.now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("pause: %v", err)
	}
	var status string
	if err := f.db.QueryRow(fixtureBind(`SELECT status FROM resource_authorizations WHERE id = ?`), runtimeID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusPaused {
		t.Fatalf("runtime after pause = %s, want paused", status)
	}

	// rs-single：授权分组绑定被摘、默认分组占位补齐（priority=1 weight=1 active）。
	single := routeGroupBindings(t, f, `SELECT group_id, priority, weight, status FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-single' ORDER BY group_id`)
	if len(single) != 1 {
		t.Fatalf("rs-single bindings after pause = %v, want exactly the placeholder", single)
	}
	placeholder := single[0]
	if placeholder["group_id"] != "grp-default-grantee" ||
		placeholder["priority"] != int64(1) || placeholder["weight"] != int64(1) ||
		placeholder["status"] != "active" {
		t.Fatalf("placeholder drift: %v", placeholder)
	}
	var placeholderID string
	if err := f.db.QueryRow(fixtureBind(`SELECT id FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-single' AND group_id = 'grp-default-grantee'`)).
		Scan(&placeholderID); err != nil {
		t.Fatal(err)
	}
	if placeholderID != "rsg_r33_rs-single_grp-default-grantee" {
		t.Fatalf("placeholder id = %q, want deterministic rsg_r33 form", placeholderID)
	}

	// rs-multi：摘除授权分组行后仍有 grp-other 绑定，不补占位。
	multi := routeGroupBindings(t, f, `SELECT group_id FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-multi' ORDER BY group_id`)
	if len(multi) != 1 || multi[0]["group_id"] != "grp-other" {
		t.Fatalf("rs-multi bindings after pause = %v, want only grp-other retained", multi)
	}

	// settings 行保留：分组授权可见性只由 runtime 状态表达。
	var settingsCount int
	if err := f.db.QueryRow(fixtureBind(`SELECT COUNT(*) FROM group_authorization_settings
		WHERE authorization_id = ?`), runtimeID).Scan(&settingsCount); err != nil {
		t.Fatal(err)
	}
	if settingsCount != 1 {
		t.Fatalf("settings row must stay in place, got %d", settingsCount)
	}
}

// TestRevokeGroupAuthorizationDisengagesRouteBindings pins the terminal arm:
// 回收 → runtime revoked → 绑定摘除 + 唯一绑定策略补占位（终态联动与停用
// 同构；实例停用臂对分组授权无行可停）。
func TestRevokeGroupAuthorizationDisengagesRouteBindings(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedGroup(t, "grp_auth", "owner")
	seedGranteeDefaultGroup(t, f, "grantee", "")
	f.now = f.now.Add(time.Second)

	grantID, _ := f.createAcceptedDirectOffer(t, "group", "grp_auth", "grantee")
	seedRouteBinding(t, f, "rs-solo", "grantee", "grp_auth")

	if err := f.store.RevokeOffer(context.Background(), grantID, "owner", false,
		f.now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	runtimeID := groupRuntimeIDFor(t, f, "grp_auth", "grantee")
	var status string
	if err := f.db.QueryRow(fixtureBind(`SELECT status FROM resource_authorizations WHERE id = ?`), runtimeID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusRevoked {
		t.Fatalf("runtime after revoke = %s, want revoked", status)
	}
	solo := routeGroupBindings(t, f, `SELECT group_id, status FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-solo'`)
	if len(solo) != 1 || solo[0]["group_id"] != "grp-default-grantee" || solo[0]["status"] != "active" {
		t.Fatalf("rs-solo bindings after revoke = %v, want the default-group placeholder", solo)
	}
}

// groupRuntimeIDFor resolves the runtime id of a group authorization.
func groupRuntimeIDFor(t *testing.T, f *fixture, resourceID, granteeID string) string {
	t.Helper()
	var id string
	if err := f.db.QueryRow(fixtureBind(`SELECT id FROM resource_authorizations
		WHERE resource_type = 'group' AND resource_id = ? AND grantee_system_account_id = ?`),
		resourceID, granteeID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// pausedGrantIDFor resolves the grant id of an accepted direct grant.
func pausedGrantIDFor(t *testing.T, f *fixture, resourceID, granteeID string) string {
	t.Helper()
	var id string
	if err := f.db.QueryRow(fixtureBind(`SELECT g.id FROM resource_authorization_grants g
		WHERE g.resource_type = 'group' AND g.resource_id = ? AND g.grantee_system_account_id = ?
		ORDER BY g.created_at DESC LIMIT 1`), resourceID, granteeID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestPauseAccountAuthorizationDisengagesBinding pins the account arm:
// 账户授权停用删除 group_accounts 绑定行，实例行保留、状态不动。
func TestPauseAccountAuthorizationDisengagesBinding(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedProvisionSource(t, "acc-pause", "owner", "停用解绑源", "gpt")
	seedGranteeDefaultGroup(t, f, "grantee", "gpt")
	f.now = f.now.Add(time.Second)

	grantID := f.claimAccountOffer(t, "acc-pause", "grantee", "grp-default-grantee")
	runtimeID := accountRuntimeIDFor(t, f, "acc-pause", "grantee")
	if err := f.store.SetOfferPaused(context.Background(), grantID, "owner", true, false,
		f.now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("pause: %v", err)
	}
	var bindingCount int
	if err := f.db.QueryRow(fixtureBind(`SELECT COUNT(*) FROM group_accounts WHERE account_authorization_id = ?`),
		runtimeID).Scan(&bindingCount); err != nil {
		t.Fatal(err)
	}
	if bindingCount != 0 {
		t.Fatalf("paused account authorization must delete its binding rows, got %d", bindingCount)
	}
	var instanceStatus string
	var instanceDeleted int
	if err := f.db.QueryRow(fixtureBind(`SELECT status, COUNT(deleted_at) FROM accounts
		WHERE authorization_instance_authorization_id = ? AND deleted_at IS NULL GROUP BY status`),
		runtimeID).Scan(&instanceStatus, &instanceDeleted); err != nil {
		t.Fatalf("instance row must be retained: %v", err)
	}
	if instanceStatus != "active" {
		t.Fatalf("paused arm must not disable the instance, got %s", instanceStatus)
	}
}

// TestResumeAccountAuthorizationRebindBranches pins the resume 三分支
// （§5.3）：无绑定无 targetGroupId → target_group_required；无绑定带
// targetGroupId → 校验接收方启用普通分组并重写绑定；有绑定行（存量未解绑）
// 带 targetGroupId → state_conflict。
func TestResumeAccountAuthorizationRebindBranches(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedProvisionSource(t, "acc-b1", "owner", "分支一源", "gpt")
	f.seedProvisionSource(t, "acc-b2", "owner", "分支二源", "gpt")
	f.seedProvisionSource(t, "acc-b3", "owner", "分支三源", "gpt")
	seedGranteeDefaultGroup(t, f, "grantee", "gpt")
	f.now = f.now.Add(time.Second)
	nowText := f.now.UTC().Format(time.RFC3339Nano)

	// 分支一：无绑定 + 空 body → target_group_required。
	grantB1 := f.claimAccountOffer(t, "acc-b1", "grantee", "grp-default-grantee")
	if err := f.store.SetOfferPaused(context.Background(), grantB1, "owner", true, false, nowText); err != nil {
		t.Fatalf("pause b1: %v", err)
	}
	err := f.store.ResumeOffer(context.Background(), grantB1, "owner", ResumeInput{}, false, nowText)
	var fail *Fail
	if !errors.As(err, &fail) || fail.Code != "target_group_required" {
		t.Fatalf("resume without target must fail target_group_required, got %#v", err)
	}

	// 分支二：无绑定 + targetGroupId → 重绑成功、runtime active、实例可用。
	grantB2 := f.claimAccountOffer(t, "acc-b2", "grantee", "grp-default-grantee")
	runtimeB2 := accountRuntimeIDFor(t, f, "acc-b2", "grantee")
	if err := f.store.SetOfferPaused(context.Background(), grantB2, "owner", true, false, nowText); err != nil {
		t.Fatalf("pause b2: %v", err)
	}
	if err := f.store.ResumeOffer(context.Background(), grantB2, "owner",
		ResumeInput{TargetGroupID: "grp-default-grantee"}, false, nowText); err != nil {
		t.Fatalf("resume with rebind: %v", err)
	}
	var status string
	if err := f.db.QueryRow(fixtureBind(`SELECT status FROM resource_authorizations WHERE id = ?`), runtimeB2).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusActive {
		t.Fatalf("runtime after resume = %s, want active", status)
	}
	var boundGroupID string
	var enabled int
	if err := f.db.QueryRow(fixtureBind(`SELECT ga.group_id, ga.enabled FROM group_accounts ga
		WHERE ga.account_authorization_id = ?`), runtimeB2).Scan(&boundGroupID, &enabled); err != nil {
		t.Fatalf("resume must rewrite the binding: %v", err)
	}
	if boundGroupID != "grp-default-grantee" || enabled != 1 {
		t.Fatalf("rebound binding = %s/%d, want grp-default-grantee/enabled", boundGroupID, enabled)
	}

	// 分支三：有绑定行（存量未解绑）+ targetGroupId → state_conflict。
	grantB3 := f.claimAccountOffer(t, "acc-b3", "grantee", "grp-default-grantee")
	runtimeB3 := accountRuntimeIDFor(t, f, "acc-b3", "grantee")
	if err := f.store.SetOfferPaused(context.Background(), grantB3, "owner", true, false, nowText); err != nil {
		t.Fatalf("pause b3: %v", err)
	}
	// 模拟存量未解绑行（revision 33 归并前的终态保留形状）。
	if _, err := f.db.Exec(fixtureBind(`INSERT INTO group_accounts (system_account_id, group_id, account_id, account_authorization_id, enabled, created_at, updated_at)
		SELECT ra.grantee_system_account_id, 'grp-default-grantee', a.id, ra.id, 0, ?, ? FROM resource_authorizations ra
		JOIN accounts a ON a.authorization_instance_authorization_id = ra.id
		WHERE ra.id = ?`), nowText, nowText, runtimeB3); err != nil {
		t.Fatal(err)
	}
	err = f.store.ResumeOffer(context.Background(), grantB3, "owner",
		ResumeInput{TargetGroupID: "grp-default-grantee"}, false, nowText)
	if !errors.As(err, &fail) || fail.Code != "state_conflict" {
		t.Fatalf("resume with body over retained bindings must fail state_conflict, got %#v", err)
	}
	// 空 body 的存量臂直接启用。
	if err := f.store.ResumeOffer(context.Background(), grantB3, "owner", ResumeInput{}, false, nowText); err != nil {
		t.Fatalf("resume without body over retained bindings: %v", err)
	}
}

// TestResumeGroupAuthorizationIgnoresBody pins the group arm: 分组授权启用
// 忽略请求体、路由绑定不自动还原（§5.3）。
func TestResumeGroupAuthorizationIgnoresBody(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedGroup(t, "grp_resume", "owner")
	seedGranteeDefaultGroup(t, f, "grantee", "")
	f.now = f.now.Add(time.Second)
	nowText := f.now.UTC().Format(time.RFC3339Nano)

	grantID, _ := f.createAcceptedDirectOffer(t, "group", "grp_resume", "grantee")
	seedRouteBinding(t, f, "rs-resume", "grantee", "grp_resume")
	if err := f.store.SetOfferPaused(context.Background(), grantID, "owner", true, false, nowText); err != nil {
		t.Fatalf("pause: %v", err)
	}
	// 摘除后仅剩默认分组占位；启用不得还原 grp_resume 绑定。
	if err := f.store.ResumeOffer(context.Background(), grantID, "owner",
		ResumeInput{TargetGroupID: "grp-default-grantee"}, false, nowText); err != nil {
		t.Fatalf("resume with body must be ignored for group authorizations: %v", err)
	}
	bindings := routeGroupBindings(t, f, `SELECT group_id FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-resume' ORDER BY group_id`)
	if len(bindings) != 1 || bindings[0]["group_id"] != "grp-default-grantee" {
		t.Fatalf("group resume must not restore route bindings, got %v", bindings)
	}
}
