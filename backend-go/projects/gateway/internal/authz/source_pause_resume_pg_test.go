package authz

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 接收方 runtime 级停用/启用钉值（授权发送与领取设计 §3.2 步骤 0 / §5.3 /
// §10.3，revision 33）：接收方 pause 写 runtime 行 grantee_paused_at 标记并
// 投影 paused（路由摘除/账户解绑联动自动触发）；resume 清标记重算，账户授权
// 两臂（无绑定必填 targetGroupId 重绑 / 有绑定请求体必须为空），分组授权忽略
// 请求体且路由绑定不自动还原；授权方 grant 级停用/启用绕不过接收方标记，
// 只有接收方 source 级 resume 清除。

// granteePausedAtFor reads the runtime's grantee_paused_at marker ('' = NULL).
func granteePausedAtFor(t *testing.T, f *fixture, runtimeID string) string {
	t.Helper()
	var marker string
	if err := f.db.QueryRow(fixtureBind(`SELECT COALESCE(grantee_paused_at, '') FROM resource_authorizations
		WHERE id = ?`), runtimeID).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	return marker
}

// runtimeStatusFor reads the materialized runtime status.
func runtimeStatusFor(t *testing.T, f *fixture, runtimeID string) string {
	t.Helper()
	var status string
	if err := f.db.QueryRow(fixtureBind(`SELECT status FROM resource_authorizations WHERE id = ?`), runtimeID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

// pauseSourceForTest drives the receiver pause for one claimed source.
func pauseSourceForTest(t *testing.T, f *fixture, actorID, sourceID string) (*SourceLifecycleResult, error) {
	t.Helper()
	return f.store.PauseSource(context.Background(), actorID, sourceID,
		f.now.Add(time.Second).UTC().Format(time.RFC3339Nano))
}

// TestPauseSourceWritesMarkerAndDisengages：pause 后标记非空、runtime paused、
// 来源/grant 状态不变；分组授权路由绑定被摘（唯一绑定补默认占位）、settings
// 行保留；账户授权 group_accounts 绑定行被删、实例行保留且状态不动（§3.2/
// §10.3.10）。
func TestPauseSourceWritesMarkerAndDisengages(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedGroup(t, "grp_pause", "owner")
	seedGranteeDefaultGroup(t, f, "grantee", "")
	f.now = f.now.Add(time.Second)

	// ---- 分组授权臂 ----
	_, groupSourceID := f.createAcceptedDirectOffer(t, "group", "grp_pause", "grantee")
	seedRouteBinding(t, f, "rs-src-pause", "grantee", "grp_pause")
	groupRuntime := groupRuntimeIDFor(t, f, "grp_pause", "grantee")

	result, err := pauseSourceForTest(t, f, "grantee", groupSourceID)
	if err != nil {
		t.Fatalf("pause group source: %v", err)
	}
	if result.Status != StatusPaused || result.SourceID != groupSourceID {
		t.Fatalf("pause result = %+v, want paused", result)
	}
	if marker := granteePausedAtFor(t, f, groupRuntime); marker == "" {
		t.Fatal("pause must write the grantee_paused_at marker")
	}
	if status := runtimeStatusFor(t, f, groupRuntime); status != StatusPaused {
		t.Fatalf("runtime after receiver pause = %s, want paused", status)
	}
	// 来源状态不变（§3.1）：来源仍 active、父 grant 仍 active。
	var sourceStatus, grantStatus string
	if err := f.db.QueryRow(fixtureBind(`SELECT s.status, g.status FROM resource_authorization_sources s
		JOIN resource_authorization_grants g ON g.id = s.grant_id WHERE s.id = ?`), groupSourceID).
		Scan(&sourceStatus, &grantStatus); err != nil {
		t.Fatal(err)
	}
	if sourceStatus != StatusActive || grantStatus != StatusActive {
		t.Fatalf("source/grant after receiver pause = %s/%s, want active/active", sourceStatus, grantStatus)
	}
	// 路由摘除联动：唯一绑定策略补默认分组占位。
	bindings := routeGroupBindings(t, f, `SELECT group_id, priority, weight, status FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-src-pause'`)
	if len(bindings) != 1 || bindings[0]["group_id"] != "grp-default-grantee" ||
		bindings[0]["priority"] != int64(1) || bindings[0]["weight"] != int64(1) {
		t.Fatalf("route bindings after receiver pause = %v, want the default placeholder", bindings)
	}
	// settings 行保留：分组授权可见性只由 runtime 状态表达。
	var settingsCount int
	if err := f.db.QueryRow(fixtureBind(`SELECT COUNT(*) FROM group_authorization_settings
		WHERE authorization_id = ?`), groupRuntime).Scan(&settingsCount); err != nil {
		t.Fatal(err)
	}
	if settingsCount != 1 {
		t.Fatalf("settings row must stay in place after receiver pause, got %d", settingsCount)
	}

	// ---- 账户授权臂 ----
	f.seedProvisionSource(t, "acc-src-pause", "owner", "接收方停用源", "gpt")
	accountGrantID := f.claimAccountOffer(t, "acc-src-pause", "grantee", "grp-default-grantee")
	_ = accountGrantID
	accountRuntime := accountRuntimeIDFor(t, f, "acc-src-pause", "grantee")
	var accountSourceID string
	if err := f.db.QueryRow(fixtureBind(`SELECT id FROM resource_authorization_sources
		WHERE authorization_id = ? ORDER BY created_at DESC LIMIT 1`), accountRuntime).Scan(&accountSourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := pauseSourceForTest(t, f, "grantee", accountSourceID); err != nil {
		t.Fatalf("pause account source: %v", err)
	}
	if marker := granteePausedAtFor(t, f, accountRuntime); marker == "" {
		t.Fatal("account pause must write the grantee_paused_at marker")
	}
	if status := runtimeStatusFor(t, f, accountRuntime); status != StatusPaused {
		t.Fatalf("account runtime after receiver pause = %s, want paused", status)
	}
	var bindingCount int
	if err := f.db.QueryRow(fixtureBind(`SELECT COUNT(*) FROM group_accounts WHERE account_authorization_id = ?`),
		accountRuntime).Scan(&bindingCount); err != nil {
		t.Fatal(err)
	}
	if bindingCount != 0 {
		t.Fatalf("paused account authorization must delete its binding rows, got %d", bindingCount)
	}
	var instanceStatus string
	if err := f.db.QueryRow(fixtureBind(`SELECT status FROM accounts
		WHERE authorization_instance_authorization_id = ? AND deleted_at IS NULL`), accountRuntime).
		Scan(&instanceStatus); err != nil {
		t.Fatalf("instance row must be retained: %v", err)
	}
	if instanceStatus != "active" {
		t.Fatalf("paused arm must not disable the instance, got %s", instanceStatus)
	}
}

// TestResumeSourceTwoArms 钉 resume 两臂（§5.3）：账户授权无绑定 + 无 body →
// target_group_required；无绑定 + targetGroupId → 重绑回 active；有绑定行
// （存量未解绑）+ 带 body → state_conflict、空 body 直接启用；分组授权带
// body 忽略直接恢复且路由绑定不自动还原。
func TestResumeSourceTwoArms(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedProvisionSource(t, "acc-rz-a", "owner", "启用分支一源", "gpt")
	f.seedProvisionSource(t, "acc-rz-b", "owner", "启用分支二源", "gpt")
	f.seedProvisionSource(t, "acc-rz-c", "owner", "启用分支三源", "gpt")
	f.seedGroup(t, "grp-rz", "owner")
	f.seedGroup(t, "grp-rz-other", "grantee")
	seedGranteeDefaultGroup(t, f, "grantee", "gpt")
	f.now = f.now.Add(time.Second)
	nowText := f.now.Add(time.Second).UTC().Format(time.RFC3339Nano)

	// ---- 分支一：无绑定 + 空 body → target_group_required ----
	f.claimAccountOffer(t, "acc-rz-a", "grantee", "grp-default-grantee")
	runtimeA := accountRuntimeIDFor(t, f, "acc-rz-a", "grantee")
	sourceA := claimSourceIDFor(t, f, runtimeA)
	if _, err := pauseSourceForTest(t, f, "grantee", sourceA); err != nil {
		t.Fatalf("pause a: %v", err)
	}
	_, err := f.store.ResumeSource(context.Background(), "grantee", sourceA, "", nowText)
	var fail *Fail
	if !errors.As(err, &fail) || fail.Code != "target_group_required" {
		t.Fatalf("resume without target must fail target_group_required, got %#v", err)
	}

	// ---- 分支二：无绑定 + targetGroupId → 重绑回 active ----
	f.claimAccountOffer(t, "acc-rz-b", "grantee", "grp-default-grantee")
	runtimeB := accountRuntimeIDFor(t, f, "acc-rz-b", "grantee")
	sourceB := claimSourceIDFor(t, f, runtimeB)
	if _, err := pauseSourceForTest(t, f, "grantee", sourceB); err != nil {
		t.Fatalf("pause b: %v", err)
	}
	resumed, err := f.store.ResumeSource(context.Background(), "grantee", sourceB, "grp-default-grantee", nowText)
	if err != nil {
		t.Fatalf("resume with rebind: %v", err)
	}
	if resumed.Status != StatusActive || !resumed.Bound || resumed.InstanceID == "" {
		t.Fatalf("resume result = %+v, want active/bound", resumed)
	}
	if marker := granteePausedAtFor(t, f, runtimeB); marker != "" {
		t.Fatalf("resume must clear the marker, got %q", marker)
	}
	if status := runtimeStatusFor(t, f, runtimeB); status != StatusActive {
		t.Fatalf("runtime after receiver resume = %s, want active", status)
	}
	var boundGroupID string
	var enabled int
	if err := f.db.QueryRow(fixtureBind(`SELECT ga.group_id, ga.enabled FROM group_accounts ga
		WHERE ga.account_authorization_id = ?`), runtimeB).Scan(&boundGroupID, &enabled); err != nil {
		t.Fatalf("resume must rewrite the binding: %v", err)
	}
	if boundGroupID != "grp-default-grantee" || enabled != 1 {
		t.Fatalf("rebound binding = %s/%d, want grp-default-grantee/enabled", boundGroupID, enabled)
	}

	// ---- 分支三：有绑定行（存量未解绑）+ 带 body → state_conflict；空 body 直接启用 ----
	f.claimAccountOffer(t, "acc-rz-c", "grantee", "grp-default-grantee")
	runtimeC := accountRuntimeIDFor(t, f, "acc-rz-c", "grantee")
	sourceC := claimSourceIDFor(t, f, runtimeC)
	if _, err := pauseSourceForTest(t, f, "grantee", sourceC); err != nil {
		t.Fatalf("pause c: %v", err)
	}
	// 模拟存量未解绑行（revision 33 归并前的终态保留形状）。
	if _, err := f.db.Exec(fixtureBind(`INSERT INTO group_accounts (system_account_id, group_id, account_id, account_authorization_id, enabled, created_at, updated_at)
		SELECT ra.grantee_system_account_id, 'grp-default-grantee', a.id, ra.id, 0, ?, ? FROM resource_authorizations ra
		JOIN accounts a ON a.authorization_instance_authorization_id = ra.id
		WHERE ra.id = ?`), nowText, nowText, runtimeC); err != nil {
		t.Fatal(err)
	}
	_, err = f.store.ResumeSource(context.Background(), "grantee", sourceC, "grp-default-grantee", nowText)
	if !errors.As(err, &fail) || fail.Code != "state_conflict" {
		t.Fatalf("resume with body over retained bindings must fail state_conflict, got %#v", err)
	}
	if _, err := f.store.ResumeSource(context.Background(), "grantee", sourceC, "", nowText); err != nil {
		t.Fatalf("resume without body over retained bindings: %v", err)
	}
	if status := runtimeStatusFor(t, f, runtimeC); status != StatusActive {
		t.Fatalf("runtime after retained-binding resume = %s, want active", status)
	}

	// ---- 分组授权臂：带 body 忽略、直接恢复、路由绑定不自动还原 ----
	_, groupSourceID := f.createAcceptedDirectOffer(t, "group", "grp-rz", "grantee")
	seedRouteBinding(t, f, "rs-src-resume", "grantee", "grp-rz")
	groupRuntime := groupRuntimeIDFor(t, f, "grp-rz", "grantee")
	if _, err := pauseSourceForTest(t, f, "grantee", groupSourceID); err != nil {
		t.Fatalf("pause group: %v", err)
	}
	if bindings := routeGroupBindings(t, f, `SELECT group_id FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-src-resume'`); len(bindings) != 1 || bindings[0]["group_id"] != "grp-default-grantee" {
		t.Fatalf("group pause must disengage the route binding, got %v", bindings)
	}
	if _, err := f.store.ResumeSource(context.Background(), "grantee", groupSourceID, "grp-rz-other", nowText); err != nil {
		t.Fatalf("group resume must ignore the body: %v", err)
	}
	if marker := granteePausedAtFor(t, f, groupRuntime); marker != "" {
		t.Fatalf("group resume must clear the marker, got %q", marker)
	}
	if status := runtimeStatusFor(t, f, groupRuntime); status != StatusActive {
		t.Fatalf("group runtime after resume = %s, want active", status)
	}
	// 路由绑定不自动还原：仍是停用摘除后的占位形状。
	if bindings := routeGroupBindings(t, f, `SELECT group_id FROM route_strategy_groups
		WHERE route_strategy_id = 'rs-src-resume'`); len(bindings) != 1 || bindings[0]["group_id"] != "grp-default-grantee" {
		t.Fatalf("group resume must not restore route bindings, got %v", bindings)
	}
}

// claimSourceIDFor resolves the newest source id of a runtime.
func claimSourceIDFor(t *testing.T, f *fixture, runtimeID string) string {
	t.Helper()
	var id string
	if err := f.db.QueryRow(fixtureBind(`SELECT id FROM resource_authorization_sources
		WHERE authorization_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`), runtimeID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestGrantResumeDoesNotBypassGranteePaused 钉推导步骤 0（§3.2/§10.3.11）：
// 接收方停用后，授权方 grant 级停用/启用循环不解除 runtime paused、标记保持；
// 团队场景成员各自停用互不影响；只有接收方 source 级 resume 才回 active。
func TestGrantResumeDoesNotBypassGranteePaused(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedAccount(t, "teammate", "active")
	f.seedGroup(t, "grp-bypass", "owner")
	f.seedTeamWithMember(t, "team-bypass", "teammate")
	f.now = f.now.Add(time.Second)
	nowText := f.now.Add(time.Second).UTC().Format(time.RFC3339Nano)

	// ---- 个人臂：接收方停用 → 授权方 grant 停用/启用循环绕不过 ----
	_, personalSourceID := f.createAcceptedDirectOffer(t, "group", "grp-bypass", "grantee")
	personalRuntime := groupRuntimeIDFor(t, f, "grp-bypass", "grantee")
	if _, err := pauseSourceForTest(t, f, "grantee", personalSourceID); err != nil {
		t.Fatalf("receiver pause: %v", err)
	}
	if err := f.store.SetOfferPaused(context.Background(), pausedGrantIDFor(t, f, "grp-bypass", "grantee"),
		"owner", true, false, nowText); err != nil {
		t.Fatalf("owner grant pause: %v", err)
	}
	if err := f.store.ResumeOffer(context.Background(), pausedGrantIDFor(t, f, "grp-bypass", "grantee"),
		"owner", ResumeInput{}, false, nowText); err != nil {
		t.Fatalf("owner grant resume: %v", err)
	}
	if status := runtimeStatusFor(t, f, personalRuntime); status != StatusPaused {
		t.Fatalf("runtime after owner grant pause/resume cycle = %s, want paused (grantee marker wins)", status)
	}
	if marker := granteePausedAtFor(t, f, personalRuntime); marker == "" {
		t.Fatal("owner grant cycle must not clear the grantee_paused_at marker")
	}
	// 接收方 source 级 resume 才解除。
	resumed, err := f.store.ResumeSource(context.Background(), "grantee", personalSourceID, "", nowText)
	if err != nil {
		t.Fatalf("receiver resume: %v", err)
	}
	if resumed.Status != StatusActive {
		t.Fatalf("receiver resume status = %s, want active", resumed.Status)
	}
	if status := runtimeStatusFor(t, f, personalRuntime); status != StatusActive {
		t.Fatalf("runtime after receiver resume = %s, want active", status)
	}
	if marker := granteePausedAtFor(t, f, personalRuntime); marker != "" {
		t.Fatalf("receiver resume must clear the marker, got %q", marker)
	}

	// ---- 团队臂：成员各自停用互不影响，grant 级循环同样绕不过成员标记 ----
	offer, err := f.store.CreateOffer(context.Background(), OfferInput{
		ResourceType: "group", ResourceID: "grp-bypass",
		GranteeType: "team", TeamName: "Team team-bypass",
	}, "owner", false, "owner")
	if err != nil {
		t.Fatalf("team offer: %v", err)
	}
	// 团队创建不返回单一 SourceID（按成员扇出）：teammate 是 team-bypass 的
	// 在册成员，领取自己 runtime 上的 pending team 来源。
	teamRuntime := groupRuntimeIDFor(t, f, "grp-bypass", "teammate")
	var teamSourceID string
	if err := f.db.QueryRow(fixtureBind(`SELECT s.id FROM resource_authorization_sources s
		WHERE s.authorization_id = ? AND s.status = 'pending' LIMIT 1`), teamRuntime).Scan(&teamSourceID); err != nil {
		t.Fatalf("teammate pending source: %v", err)
	}
	if _, err := f.store.AcceptSource(context.Background(), "teammate", teamSourceID, AcceptInput{}, nowText); err != nil {
		t.Fatalf("teammate claim: %v", err)
	}
	teamSource := claimSourceIDFor(t, f, teamRuntime)
	if _, err := pauseSourceForTest(t, f, "teammate", teamSource); err != nil {
		t.Fatalf("teammate pause: %v", err)
	}
	if status := runtimeStatusFor(t, f, teamRuntime); status != StatusPaused {
		t.Fatalf("teammate runtime after pause = %s, want paused", status)
	}
	// 个人接收方的 runtime 不受团队成员停用影响。
	if status := runtimeStatusFor(t, f, personalRuntime); status != StatusActive {
		t.Fatalf("personal runtime must be unaffected by teammate pause, got %s", status)
	}
	if err := f.store.SetOfferPaused(context.Background(), offer.GrantID, "owner", true, false, nowText); err != nil {
		t.Fatalf("owner team grant pause: %v", err)
	}
	if err := f.store.ResumeOffer(context.Background(), offer.GrantID, "owner", ResumeInput{}, false, nowText); err != nil {
		t.Fatalf("owner team grant resume: %v", err)
	}
	if status := runtimeStatusFor(t, f, teamRuntime); status != StatusPaused {
		t.Fatalf("teammate runtime after owner team grant cycle = %s, want paused (grantee marker wins)", status)
	}
	if marker := granteePausedAtFor(t, f, teamRuntime); marker == "" {
		t.Fatal("owner team grant cycle must not clear the teammate marker")
	}
}

// TestPauseSourceGuards 钉守卫面：不存在/非接收方 → 授权不存在（与既有 self
// 路由 decline/accept 同语义）；runtime 非 active → state_conflict；重复
// pause / 重复 resume → state_conflict。
func TestPauseSourceGuards(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedAccount(t, "stranger", "active")
	f.seedGroup(t, "grp-guard", "owner")
	f.now = f.now.Add(time.Second)

	// 不存在来源。
	if _, err := f.store.PauseSource(context.Background(), "grantee", "rauthsrc_missing", nowText(f)); err == nil {
		t.Fatal("pause of a missing source must fail")
	}
	if _, err := f.store.ResumeSource(context.Background(), "grantee", "rauthsrc_missing", "", nowText(f)); err == nil {
		t.Fatal("resume of a missing source must fail")
	}
	// 非 active runtime（pending，未领取）不可停用。
	offer, err := f.store.CreateOffer(context.Background(), OfferInput{
		ResourceType: "group", ResourceID: "grp-guard",
		GranteeType: "system_account", GranteeUsername: "grantee",
	}, "owner", false, "owner")
	if err != nil {
		t.Fatalf("create pending offer: %v", err)
	}
	if _, err := f.store.PauseSource(context.Background(), "grantee", offer.SourceID, nowText(f)); err == nil {
		t.Fatal("pause of a pending runtime must fail")
	} else {
		var fail *Fail
		if !errors.As(err, &fail) || fail.Code != "state_conflict" {
			t.Fatalf("pending pause error = %#v, want state_conflict", err)
		}
	}
	// 领取后：非接收方 pause/resume 拒绝（与 decline/accept 的非本人语义一致）。
	if _, err := f.store.AcceptSource(context.Background(), "grantee", offer.SourceID, AcceptInput{}, nowText(f)); err != nil {
		t.Fatalf("claim: %v", err)
	}
	runtime := groupRuntimeIDFor(t, f, "grp-guard", "grantee")
	if _, err := f.store.PauseSource(context.Background(), "stranger", offer.SourceID, nowText(f)); err == nil {
		t.Fatal("pause by a non-grantee must fail")
	}
	if _, err := f.store.ResumeSource(context.Background(), "stranger", offer.SourceID, "", nowText(f)); err == nil {
		t.Fatal("resume by a non-grantee must fail")
	}
	if marker := granteePausedAtFor(t, f, runtime); marker != "" {
		t.Fatalf("rejected pauses must not write the marker, got %q", marker)
	}
	// 未停用时 resume → state_conflict。
	if _, err := f.store.ResumeSource(context.Background(), "grantee", offer.SourceID, "", nowText(f)); err == nil {
		t.Fatal("resume without the marker must fail")
	} else {
		var fail *Fail
		if !errors.As(err, &fail) || fail.Code != "state_conflict" {
			t.Fatalf("resume without marker error = %#v, want state_conflict", err)
		}
	}
	// 正常 pause 后重复 pause → state_conflict。
	if _, err := f.store.PauseSource(context.Background(), "grantee", offer.SourceID, nowText(f)); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if _, err := f.store.PauseSource(context.Background(), "grantee", offer.SourceID, nowText(f)); err == nil {
		t.Fatal("repeat pause must fail")
	} else {
		var fail *Fail
		if !errors.As(err, &fail) || fail.Code != "state_conflict" {
			t.Fatalf("repeat pause error = %#v, want state_conflict", err)
		}
	}
	// resume 后重复 resume（标记已清）→ state_conflict。
	if _, err := f.store.ResumeSource(context.Background(), "grantee", offer.SourceID, "", nowText(f)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if _, err := f.store.ResumeSource(context.Background(), "grantee", offer.SourceID, "", nowText(f)); err == nil {
		t.Fatal("repeat resume must fail")
	} else {
		var fail *Fail
		if !errors.As(err, &fail) || fail.Code != "state_conflict" {
			t.Fatalf("repeat resume error = %#v, want state_conflict", err)
		}
	}
}

// TestTerminalStatusWinsOverGranteePausedMarker 钉终态优先（§3.2 步骤 0，
// 2026-11-23 终审收口）：接收方停用期间授权方回收，runtime 投影为 revoked
// 而非困在 paused——回收/到期/删除等终态不可逆，终态事实优先于停用标记，
// 前端据此不渲染停用态与启用入口（标记残留被终态遮蔽，resume 不再可达）。
func TestTerminalStatusWinsOverGranteePausedMarker(t *testing.T) {
	f := newFixture(t)
	f.seedAccount(t, "owner", "active")
	f.seedAccount(t, "grantee", "active")
	f.seedGroup(t, "grp-terminal", "owner")
	f.now = f.now.Add(time.Second)

	grantID, sourceID := f.createAcceptedDirectOffer(t, "group", "grp-terminal", "grantee")
	runtimeID := groupRuntimeIDFor(t, f, "grp-terminal", "grantee")
	if _, err := pauseSourceForTest(t, f, "grantee", sourceID); err != nil {
		t.Fatalf("receiver pause: %v", err)
	}
	if status := runtimeStatusFor(t, f, runtimeID); status != StatusPaused {
		t.Fatalf("runtime after pause = %s, want paused", status)
	}
	if err := f.store.RevokeOffer(context.Background(), grantID, "owner", false, nowText(f)); err != nil {
		t.Fatalf("revoke while grantee paused: %v", err)
	}
	if status := runtimeStatusFor(t, f, runtimeID); status != StatusRevoked {
		t.Fatalf("runtime after revoke = %s, want revoked (terminal wins over grantee marker)", status)
	}
	// 终态后 resume 已不可达（runtime 非 paused，source resume 守卫拒绝）。
	if _, err := f.store.ResumeSource(context.Background(), "grantee", sourceID, "", nowText(f)); err == nil {
		t.Fatal("resume must be rejected once the grant is terminal")
	}
}

// nowText formats the fixture clock for store calls.
func nowText(f *fixture) string {
	return f.now.Add(time.Second).UTC().Format(time.RFC3339Nano)
}
