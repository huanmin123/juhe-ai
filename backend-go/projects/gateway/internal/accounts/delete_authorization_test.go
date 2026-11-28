package accounts

import (
	"net/http"
	"testing"
)

// 资源授权链回收终态断言：Delete 的资源授权链回收镜像归档 PG 异步臂
// (revokeAccountAuthorizationsForDeletedResourceAsync,
// account-delete-cleanup.repository.ts:420-492)。归档两个方言在该链路上都
// 终态 'revoked'。revision 33 归还退役后的边界保留规则（returned 排除谓词
// 已收敛，退役状态不再写入；终态排除集收敛为 revoked/declined/expired）：
//   - grants：status NOT IN ('revoked','declined','expired') 过滤，COALESCE
//     保留既有 revoked_by/revoked_at；
//   - sources：只翻 'pending'/'active'，COALESCE 保留 ended_at，ended_reason
//     缺省 'account_deleted'；
//   - authorizations：终态排除集同 grants（已终态行完全不动），COALESCE 保留
//     revoked_by/revoked_at/revoked_reason，effective source 置空；
//   - 配额小时窗绑定按资源全量删除（含已终态 grant 名下的绑定）；
//   - group_authorization_settings 行不动（§3.2，enabled 列已随 revision 31
//     退役）。
func TestDeleteAuthorizationChainTerminalStatePreservation(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", createPayload("alpha"))
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, payload)
	}
	id := dataMap(t, payload)["id"].(string)
	now := "2026-09-01T00:00:00.000Z"
	e := func(q string, args ...any) {
		t.Helper()
		env.exec(t, q, args...)
	}

	// Grant already at a terminal state must stay untouched (including its
	// earlier ended stamps).
	e(`INSERT INTO resource_authorization_grants (id, resource_type, resource_id, resource_owner_system_account_id,
		grantee_type, grantee_system_account_id, status, ended_at, ended_reason, created_by, created_at, updated_at)
		VALUES ('rg-declined', 'account', ?, ?, 'system_account', 'sys-grantee', 'declined', '2026-08-01T00:00:00.000Z',
		'declined', 'sys-grantee', ?, ?)`, id, adminID, now, now)
	// Live grant becomes revoked with the deleting actor.
	e(`INSERT INTO resource_authorization_grants (id, resource_type, resource_id, resource_owner_system_account_id,
		grantee_type, grantee_system_account_id, status, created_by, created_at, updated_at)
		VALUES ('rg-active', 'account', ?, ?, 'system_account', 'sys-grantee', 'active', 'sys-grantee', ?, ?)`,
		id, adminID, now, now)

	// Authorization already terminal (declined): excluded by the terminal
	// status filter and fully preserved（来源行随授权选择集进入回收臂，见下；
	// runtime 表终态痕迹在 revoked_* 列，declined 行保持 revoked_reason 为空）.
	e(`INSERT INTO resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id,
		grantee_system_account_id, status, effective_source_type, created_by, created_at, updated_at)
		VALUES ('ra-declined', 'account', ?, ?, 'sys-grantee', 'declined', 'manual', 'sys-grantee', ?, ?)`,
		id, adminID, now, now)
	e(`INSERT INTO resource_authorization_sources (id, authorization_id, source_type, status, created_by, created_at, updated_at)
		VALUES ('rs-of-declined', 'ra-declined', 'manual', 'active', 'sys-grantee', ?, ?)`, now, now)

	// Live authorization: revoked with reason account_deleted, earlier
	// revoked_by preserved via COALESCE, effective source nulled.
	e(`INSERT INTO resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id,
		grantee_system_account_id, status, effective_source_type, revoked_by, created_by, created_at, updated_at)
		VALUES ('ra-active', 'account', ?, ?, 'sys-grantee', 'active', 'manual', 'prev-actor', 'sys-grantee', ?, ?)`,
		id, adminID, now, now)
	// Pending source flips too; an earlier ended_at survives the COALESCE.
	e(`INSERT INTO resource_authorization_sources (id, authorization_id, source_type, status, ended_at, created_by, created_at, updated_at)
		VALUES ('rs-pending', 'ra-active', 'team', 'pending', '2026-08-15T00:00:00.000Z', 'sys-grantee', ?, ?)`, now, now)
	// Quota bindings ride the whole-resource deletion (even for the terminal
	// grant).
	e(`INSERT INTO request_quota_hourly_window_scope_bindings (system_account_id, scope_type, scope_id,
		source_type, source_id, window_hours, created_at, updated_at)
		VALUES ('sys-grantee', 'account_authorization', 'ra-active', 'resource_authorization_grant', 'rg-active', 1, ?, ?)`, now, now)
	e(`INSERT INTO request_quota_hourly_window_scope_bindings (system_account_id, scope_type, scope_id,
		source_type, source_id, window_hours, created_at, updated_at)
		VALUES ('sys-grantee', 'account_authorization', 'ra-declined', 'resource_authorization_grant', 'rg-declined', 1, ?, ?)`, now, now)

	code, body := env.do(t, http.MethodDelete, "/__aisys__/api/accounts/"+id, "")
	if code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, body)
	}

	// Grants: terminal row untouched, live row revoked by the actor.
	if env.count(t, `SELECT COUNT(*) FROM resource_authorization_grants WHERE id = 'rg-declined'
		AND status = 'declined' AND ended_reason = 'declined'`) != 1 {
		t.Fatal("terminal grant must stay declined with its original stamps")
	}
	if env.count(t, `SELECT COUNT(*) FROM resource_authorization_grants WHERE id = 'rg-active'
		AND status = 'revoked' AND revoked_by = ? AND revoked_at IS NOT NULL`, adminID) != 1 {
		t.Fatal("live grant must be revoked by the deleting actor")
	}

	// Authorizations: terminal row fully preserved, live row terminal.
	if env.count(t, `SELECT COUNT(*) FROM resource_authorizations WHERE id = 'ra-declined'
		AND status = 'declined' AND effective_source_type = 'manual' AND revoked_reason IS NULL`) != 1 {
		t.Fatal("terminal authorization must be excluded from the bulk revoke")
	}
	if env.count(t, `SELECT COUNT(*) FROM resource_authorizations WHERE id = 'ra-active'
		AND status = 'revoked' AND revoked_reason = 'account_deleted' AND revoked_by = 'prev-actor'
		AND effective_source_type IS NULL AND effective_source_team_id IS NULL
		AND last_source_changed_at IS NOT NULL`) != 1 {
		t.Fatal("live authorization must reach the revoked terminal state with preserved stamps")
	}

	// Sources: the pending source flips with reason account_deleted and its
	// earlier ended_at survives; the declined authorization's active source is
	// inside the resource selection set and flips as well.
	if env.count(t, `SELECT COUNT(*) FROM resource_authorization_sources WHERE id = 'rs-pending'
		AND status = 'revoked' AND ended_reason = 'account_deleted'
		AND ended_at = '2026-08-15T00:00:00.000Z'`) != 1 {
		t.Fatal("pending source must flip with preserved ended_at and reason account_deleted")
	}
	if env.count(t, `SELECT COUNT(*) FROM resource_authorization_sources WHERE id = 'rs-of-declined'
		AND status = 'revoked' AND ended_reason = 'account_deleted' AND ended_at IS NOT NULL`) != 1 {
		t.Fatal("active source under a terminal authorization must flip with the resource revoke arm")
	}

	// Quota scope bindings: dropped for the whole resource.
	if env.count(t, `SELECT COUNT(*) FROM request_quota_hourly_window_scope_bindings
		WHERE source_id IN ('rg-active', 'rg-declined')`) != 0 {
		t.Fatal("quota scope bindings of the resource must be dropped regardless of grant state")
	}
}
