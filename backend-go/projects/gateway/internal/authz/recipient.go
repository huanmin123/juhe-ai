// Receiver-side lifecycle: claim (accept) and decline, plus the
// team/personal aggregate transitions those actions trigger. The simplified
// send-and-claim model has no revision checkpoints: claiming an account
// authorization provisions the instance and binds it into one of the
// grantee's own groups in the same transaction; claiming a group
// authorization takes effect immediately. 归还（return）已随 revision 33
// 退役：接收方终止使用走停用（§5.3）。
package authz

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AcceptInput carries the claim request. TargetGroupID selects the grantee's
// own enabled standard group that receives an account authorization; it is
// required — binding completes the claim and there is no default-group
// fallback (2026-11-22 用户裁决).
type AcceptInput struct {
	TargetGroupID string
}

// AcceptResult is the claim response.
type AcceptResult struct {
	SourceID   string `json:"sourceId"`
	Status     string `json:"status"`
	InstanceID string `json:"instanceId,omitempty"`
	Bound      bool   `json:"bound"`
}

func (s *Store) loadRuntimeForSourceAccept(ctx context.Context, tx *sql.Tx, sourceID string) (*sourceRecord, *runtimeRecord, *offerRecord, error) {
	// Lock order is grant → runtime → source. Reading the two foreign keys
	// without a lock first lets the subsequent FOR UPDATE calls follow that
	// order without deadlocking against claim/revoke paths that update the
	// same rows.
	var grantID, authorizationID string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT COALESCE(grant_id, ''), authorization_id
		FROM `+s.table("resource_authorization_sources")+` WHERE id = ?`), sourceID).
		Scan(&grantID, &authorizationID)
	if errors.Is(err, sql.ErrNoRows) || grantID == "" {
		return nil, nil, nil, failf("授权不存在")
	}
	if err != nil {
		return nil, nil, nil, err
	}
	grant, err := s.getOfferForUpdate(ctx, tx, grantID)
	if err != nil {
		return nil, nil, nil, err
	}
	if grant == nil {
		return nil, nil, nil, failf("授权不存在")
	}
	runtime, err := s.getRuntimeForUpdate(ctx, tx, authorizationID)
	if err != nil {
		return nil, nil, nil, err
	}
	if runtime == nil {
		return nil, nil, nil, failf("授权不存在")
	}
	source, err := s.getSourceForUpdate(ctx, tx, sourceID)
	if err != nil {
		return nil, nil, nil, err
	}
	if source == nil || source.GrantID != grantID || source.AuthorizationID != authorizationID {
		return nil, nil, nil, failf("授权不存在")
	}
	return source, runtime, grant, nil
}

func (s *Store) ensureResourceStillOwned(ctx context.Context, tx *sql.Tx, resourceType, resourceID, ownerID string) (bool, error) {
	switch resourceType {
	case "account":
		var currentOwner string
		err := tx.QueryRowContext(ctx, s.bind(`SELECT system_account_id FROM `+s.table("accounts")+`
			WHERE id = ? AND deleted_at IS NULL AND authorization_instance_authorization_id IS NULL
				AND family_id IS NULL`), resourceID).Scan(&currentOwner)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return currentOwner == ownerID, nil
	case "group":
		var currentOwner string
		err := tx.QueryRowContext(ctx, s.bind(`SELECT system_account_id FROM `+s.table("groups")+`
			WHERE id = ?`), resourceID).Scan(&currentOwner)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return currentOwner == ownerID, nil
	default:
		return false, nil
	}
}

// ClaimSource claims a pending offer. Group authorizations take effect
// immediately; account authorizations provision the instance and bind it into
// the grantee-selected group in the same transaction.
func (s *Store) ClaimSource(ctx context.Context, actorID, sourceID string, input AcceptInput, now string) (*AcceptResult, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	source, runtime, grant, err := s.loadRuntimeForSourceAccept(ctx, tx, sourceID)
	if err != nil {
		return nil, err
	}
	if runtime.GranteeID != actorID {
		return nil, failf("授权不存在")
	}
	if err := s.rejectSuperGroupGrant(ctx, tx, grant); err != nil {
		return nil, err
	}
	if grant.Status == StatusPaused {
		return nil, failCode("state_conflict", "授权已停用，请等待授权方启用后再领取")
	}
	if source.Status != StatusPending {
		return nil, failCode("state_conflict", "该来源当前不可领取")
	}
	if grant.GranteeType == "system_account" {
		if grant.Status != StatusPending && grant.Status != StatusActive {
			return nil, failCode("state_conflict", "授权当前不可领取")
		}
	} else {
		if grant.Status != StatusPending && grant.Status != StatusActive {
			return nil, failCode("state_conflict", "授权当前不可领取")
		}
		// A team source can only be claimed by a current active member of an
		// active team; a missed member-removal cascade must not leave a stale
		// claim path open.
		var teamStatus string
		var teamDeleted sql.NullString
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT status, deleted_at FROM `+s.table("system_teams")+`
			WHERE id = ?`), source.SourceTeamID).Scan(&teamStatus, &teamDeleted); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, failCode("team_not_found", "团队不存在或已停用")
			}
			return nil, err
		}
		if teamStatus != "active" || teamDeleted.Valid {
			return nil, failCode("team_not_found", "团队不存在或已停用")
		}
		var memberCount int
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT count(*) FROM `+s.table("system_team_members")+`
			WHERE team_id = ? AND system_account_id = ? AND status = 'active'`),
			source.SourceTeamID, actorID).Scan(&memberCount); err != nil {
			return nil, err
		}
		if memberCount == 0 {
			return nil, failCode("team_not_found", "你已不是该团队成员，无法领取该授权")
		}
	}
	owned, err := s.ensureResourceStillOwned(ctx, tx, grant.ResourceType, grant.ResourceID, grant.OwnerID)
	if err != nil {
		return nil, err
	}
	if !owned {
		if err := s.revokeSourceForResourceChange(ctx, tx, source, runtime, grant, actorID, now); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		s.invalidateGovernance(ctx, invalidationReasonRevoked)
		return nil, failCode("resource_changed", "授权资源已变化，本次授权已撤销")
	}

	instanceID := ""
	bound := false
	if grant.ResourceType == "account" {
		// Binding completes the claim (2026-11-22 用户裁决): the grantee must
		// choose their own target group; there is no default-group fallback.
		target := strings.TrimSpace(input.TargetGroupID)
		if target == "" {
			return nil, failCode("target_group_required", "请选择领取后绑入的分组")
		}
		provision := authorizedInstanceProvision{
			RuntimeAuthorizationID: runtime.ID,
			SourceAccountID:        grant.ResourceID,
			OwnerID:                grant.OwnerID,
			GranteeID:              runtime.GranteeID,
			TargetGroupID:          &target,
		}
		instance, err := s.ensureAccountAuthorizationInstance(ctx, tx, provision, parseTimeOrNow(now), now)
		if err != nil {
			return nil, err
		}
		if instance == nil || instance.id == "" {
			return nil, failCode("source_unavailable", "来源账户不可用，无法完成领取")
		}
		if err := s.syncInstanceFromSource(ctx, tx, instance.id, grant.ResourceID, now); err != nil {
			return nil, err
		}
		// One step claim: create the instance and bind it into the grantee's
		// own chosen group; the empty target is rejected before provisioning.
		// 领取恒发生状态变化，无条件走提交后的失效扇出。
		if _, err := s.bindInstanceToGranteeGroup(ctx, tx, instance, provision, now); err != nil {
			return nil, err
		}
		instanceID = instance.id
		bound = true
	} else if grant.ResourceType == "group" {
		var groupKind string
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT COALESCE(group_kind, 'standard')
			FROM `+s.table("groups")+` WHERE id = ?`), grant.ResourceID).Scan(&groupKind); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, failCode("group_kind_conflict", "授权分组不存在或已退役")
			}
			return nil, err
		}
		if groupKind != "standard" {
			return nil, failCode("group_kind_conflict", "超级分组不能作为账户授权目标")
		}
		// The settings row's existence plus the runtime status is the whole
		// visibility contract for an authorized group.
		if err := s.recordGroupAuthorizationClaim(ctx, tx, runtime, now); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'active', accepted_at = ?, accepted_by = ?,
			activated_at = COALESCE(activated_at, ?),
			declined_at = NULL, declined_by = NULL,
			ended_at = NULL, ended_reason = NULL, updated_at = ?
		WHERE id = ? AND status = 'pending'`), now, actorID, now, now, source.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = 'active', updated_at = ?
		WHERE id = ? AND status IN ('pending','active')`), now, grant.ID); err != nil {
		return nil, err
	}
	if _, err := s.recomputeRuntime(ctx, tx, runtime.ID, actorID, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateGovernance(ctx, invalidationReasonUpdated)
	return &AcceptResult{SourceID: source.ID, Status: StatusActive, InstanceID: instanceID, Bound: bound}, nil
}

// AcceptSource keeps the historical entry point name for existing callers.
func (s *Store) AcceptSource(ctx context.Context, actorID, sourceID string, input AcceptInput, now string) (*AcceptResult, error) {
	return s.ClaimSource(ctx, actorID, sourceID, input, now)
}

// ChangeSourceGroup rebinds a claimed account authorization source into
// another of the grantee's own enabled standard groups (§5.2 换绑段，2026-11-22
// 用户裁决，仅账户授权支持). Same group is a no-op and a different group moves
// the binding with the claim move semantics, preserving the instance's local
// dispatch flags. Source-side field sync is intentionally skipped: rebinding
// must not reactivate an instance the grantee disabled. Group authorizations
// have no binding concept, so they are rejected here.
func (s *Store) ChangeSourceGroup(ctx context.Context, actorID, sourceID, targetGroupID, now string) (*AcceptResult, error) {
	target := strings.TrimSpace(targetGroupID)
	if target == "" {
		return nil, failCode("target_group_required", "请选择换绑的目标分组")
	}
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	source, runtime, grant, err := s.loadRuntimeForSourceAccept(ctx, tx, sourceID)
	if err != nil {
		return nil, err
	}
	if runtime.GranteeID != actorID {
		return nil, failf("授权不存在")
	}
	if grant.ResourceType != "account" {
		return nil, failCode("state_conflict", "分组授权没有绑定分组，无需换绑")
	}
	if grant.Status == StatusPaused {
		return nil, failCode("state_conflict", "授权已停用，请等待授权方启用后再换绑分组")
	}
	if source.Status != StatusActive {
		return nil, failCode("state_conflict", "该来源当前不可换绑分组")
	}
	owned, err := s.ensureResourceStillOwned(ctx, tx, grant.ResourceType, grant.ResourceID, grant.OwnerID)
	if err != nil {
		return nil, err
	}
	if !owned {
		if err := s.revokeSourceForResourceChange(ctx, tx, source, runtime, grant, actorID, now); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		s.invalidateGovernance(ctx, invalidationReasonRevoked)
		return nil, failCode("resource_changed", "授权资源已变化，本次授权已撤销")
	}
	provision := authorizedInstanceProvision{
		RuntimeAuthorizationID: runtime.ID,
		SourceAccountID:        grant.ResourceID,
		OwnerID:                grant.OwnerID,
		GranteeID:              runtime.GranteeID,
		TargetGroupID:          &target,
	}
	instance, err := s.ensureAccountAuthorizationInstance(ctx, tx, provision, parseTimeOrNow(now), now)
	if err != nil {
		return nil, err
	}
	if instance == nil || instance.id == "" {
		return nil, failCode("source_unavailable", "来源账户不可用，无法换绑分组")
	}
	changed, err := s.bindInstanceToGranteeGroup(ctx, tx, instance, provision, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// 同组 no-op 不改变任何绑定行：保持幂等无操作静默（不触发失效扇出）。
	if changed {
		s.invalidateGovernance(ctx, invalidationReasonUpdated)
	}
	return &AcceptResult{SourceID: source.ID, Status: StatusActive, InstanceID: instance.id, Bound: true}, nil
}

func (s *Store) revokeSourceForResourceChange(ctx context.Context, tx *sql.Tx, source *sourceRecord,
	runtime *runtimeRecord, grant *offerRecord, actor, now string) error {
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'revoked', ended_at = ?, ended_reason = 'resource_changed', updated_at = ?
		WHERE id = ? AND status IN ('pending','active','paused')`), now, now, source.ID); err != nil {
		return err
	}
	if grant.GranteeType == "system_account" {
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
			SET status = 'revoked', ended_at = ?, ended_reason = 'resource_changed', updated_at = ?
			WHERE id = ? AND status NOT IN ('revoked','declined','expired')`), now, now, grant.ID); err != nil {
			return err
		}
	}
	if _, err := s.recomputeRuntime(ctx, tx, runtime.ID, actor, now); err != nil {
		return err
	}
	return nil
}

// syncInstanceFromSource refreshes the static configuration the instance
// inherits and reactivates a previously disabled instance on re-claim.
func (s *Store) syncInstanceFromSource(ctx context.Context, tx *sql.Tx, instanceID, sourceAccountID, now string) error {
	// revision 38（设计 §9.11）：protocol 两列退役，实例同步不再复制协议身份
	// （读面由连接 registry surface 派生）。
	// revision 45：vendor_code 列已删，实例继承只同步 connection_driver_code
	//（CHECK 曾强制两者恒等，值恒等）。
	_, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+` inst
		SET connection_driver_code = src.connection_driver_code,
			capability_domain = COALESCE(src.capability_domain, 'chat'),
			background_probe_enabled = COALESCE(src.background_probe_enabled, 1),
			temporary_unavailable_continuous_probe_enabled = COALESCE(src.temporary_unavailable_continuous_probe_enabled, 0),
			health_check_endpoint_mode = COALESCE(src.health_check_endpoint_mode, ''),
			status = 'active', schedulable = 1, updated_at = ?
		FROM `+s.table("accounts")+` src
		WHERE inst.id = ? AND src.id = ? AND src.deleted_at IS NULL`), now, instanceID, sourceAccountID)
	return err
}

// recordGroupAuthorizationClaim upserts the group authorization settings row
// for a claimed group grant.
func (s *Store) recordGroupAuthorizationClaim(ctx context.Context, tx *sql.Tx, runtime *runtimeRecord, now string) error {
	_, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("group_authorization_settings")+`
		(authorization_id, system_account_id, group_id, group_type, created_at, updated_at)
		VALUES (?, ?, ?, 'personal', ?, ?)
		ON CONFLICT (authorization_id) DO UPDATE SET updated_at = excluded.updated_at`),
		runtime.ID, runtime.GranteeID, runtime.ResourceID, now, now)
	return err
}

func (s *Store) updatePersonalGrantAggregate(ctx context.Context, tx *sql.Tx, grantID, actor, now string) error {
	if grantID == "" {
		return nil
	}
	var live int
	if err := tx.QueryRowContext(ctx, s.bind(`SELECT count(*) FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? AND status IN ('pending','active','paused')`), grantID).Scan(&live); err != nil {
		return err
	}
	if live > 0 {
		return nil
	}
	var status, endedAt, endedReason string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT status, COALESCE(ended_at, ''), COALESCE(ended_reason, '')
		FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? ORDER BY COALESCE(ended_at, '') DESC, id DESC LIMIT 1`), grantID).
		Scan(&status, &endedAt, &endedReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = ?, ended_at = COALESCE(NULLIF(?, ''), ?), ended_reason = COALESCE(NULLIF(?, ''), 'all_sources_ended'),
			updated_at = ?
		WHERE id = ? AND status NOT IN ('revoked','declined','expired')`),
		status, endedAt, now, endedReason, now, grantID)
	return err
}

// recomputeTeamGrantAggregate derives the team grant status from its member
// sources: a grant is terminal only when every member source is terminal.
// The caller must hold the grant row lock.
func (s *Store) recomputeTeamGrantAggregate(ctx context.Context, tx *sql.Tx, grant *offerRecord, actor, now string) error {
	if grant.GranteeType != "team" {
		return nil
	}
	switch grant.Status {
	case StatusPending, StatusActive, StatusPaused:
	default:
		return nil
	}
	type agg struct {
		status       string
		reason       string
		claimed      bool
		expiredCycle bool
	}
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT status, COALESCE(ended_reason, ''),
			COALESCE(accepted_at, '') <> '',
			expiry_cycle = ?
		FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? ORDER BY id`), grant.ExpiryCycle, grant.ID)
	if err != nil {
		return err
	}
	var items []agg
	live := 0
	currentCycle := 0
	for rows.Next() {
		var status, reason string
		var claimed, current bool
		if err := rows.Scan(&status, &reason, &claimed, &current); err != nil {
			rows.Close()
			return err
		}
		items = append(items, agg{status: status, reason: reason, claimed: claimed, expiredCycle: current})
		if current {
			currentCycle++
		}
		if isLiveStatus(status) {
			live++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if live > 0 {
		return nil
	}
	if currentCycle == 0 {
		if grant.Status == StatusActive || grant.Status == StatusPaused {
			return s.terminalTeamGrant(ctx, tx, grant, StatusRevoked, "no_sources", actor, now)
		}
		return nil
	}
	allExpired, allRevoked, allDeclined, allRemoved := true, true, true, true
	everClaimed := false
	resourceDeleted := ""
	for _, item := range items {
		if !item.expiredCycle {
			continue
		}
		if item.claimed {
			everClaimed = true
		}
		if item.status != StatusExpired {
			allExpired = false
		}
		if item.status != StatusRevoked {
			allRevoked = false
		}
		if item.status != StatusDeclined {
			allDeclined = false
		}
		if item.status != StatusRevoked || item.reason != "member_removed" {
			allRemoved = false
		}
		if item.status == StatusRevoked && (item.reason == "source_deleted" || item.reason == "group_deleted") {
			resourceDeleted = item.reason
		}
	}
	switch {
	case resourceDeleted != "":
		return s.terminalTeamGrant(ctx, tx, grant, StatusRevoked, resourceDeleted, actor, now)
	case allRemoved:
		return s.terminalTeamGrant(ctx, tx, grant, StatusDeclined, "all_members_removed", actor, now)
	case allExpired:
		return s.terminalTeamGrant(ctx, tx, grant, StatusExpired, "authorization_expired", actor, now)
	case everClaimed:
		return s.terminalTeamGrant(ctx, tx, grant, StatusDeclined, "all_members_ended", actor, now)
	case allDeclined:
		return s.terminalTeamGrant(ctx, tx, grant, StatusDeclined, "all_members_declined", actor, now)
	case allRevoked:
		return s.terminalTeamGrant(ctx, tx, grant, StatusRevoked, "all_members_revoked", actor, now)
	default:
		return s.terminalTeamGrant(ctx, tx, grant, StatusDeclined, "all_members_ended", actor, now)
	}
}

func (s *Store) terminalTeamGrant(ctx context.Context, tx *sql.Tx, grant *offerRecord, status, reason, actor, now string) error {
	_, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = ?, ended_at = COALESCE(ended_at, ?), ended_reason = COALESCE(ended_reason, ?),
			updated_at = ?
		WHERE id = ? AND status IN ('pending','active','paused')`),
		status, now, reason, now, grant.ID)
	if err != nil {
		return err
	}
	grant.Status = status
	grant.EndedAt = now
	grant.EndedReason = reason
	_ = actor
	return nil
}

// DeclineSource rejects a pending member offer.
func (s *Store) DeclineSource(ctx context.Context, actorID, sourceID, now string) error {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	source, runtime, grant, err := s.loadRuntimeForSourceAccept(ctx, tx, sourceID)
	if err != nil {
		return err
	}
	if runtime.GranteeID != actorID {
		return failf("授权不存在")
	}
	if source.Status != StatusPending {
		return failCode("state_conflict", "该来源当前不可拒绝")
	}
	result, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'declined', declined_at = ?, declined_by = ?, ended_at = ?,
			ended_reason = 'source_declined', updated_at = ?
		WHERE id = ? AND status = 'pending'`), now, actorID, now, now, source.ID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return &Conflict{}
	}
	if grant.GranteeType == "system_account" {
		if err := s.updatePersonalGrantAggregate(ctx, tx, grant.ID, actorID, now); err != nil {
			return err
		}
	} else {
		if err := s.recomputeTeamGrantAggregate(ctx, tx, grant, actorID, now); err != nil {
			return err
		}
	}
	if _, err := s.recomputeRuntime(ctx, tx, runtime.ID, actorID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateGovernance(ctx, invalidationReasonUpdated)
	return nil
}

// 归还动作已随 revision 33 退役（授权发送与领取设计 §5.4）：接收方终止使用
// 只有「停用」一条路径（§5.3，可逆）；授权方终止对方使用用「回收」。

// PauseSource 停用接收方自己的授权（runtime 级，授权发送与领取设计 §5.3，
// revision 33 核心动作）：仅接收方本人、仅 runtime `active` 可停用（其余
// `state_conflict`）。同事务写 runtime 行 `grantee_paused_at` 标记并重算投影
// ——步骤 0（§3.2）把标记落地后，重算恒推 `paused`，路由摘除 / 账户解绑
// 联动（applyRuntimeRouteDisengagement）随之自动触发。来源状态不变（§3.1）。
func (s *Store) PauseSource(ctx context.Context, actorID, sourceID, now string) (*SourceLifecycleResult, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	source, runtime, _, err := s.loadRuntimeForSourceAccept(ctx, tx, sourceID)
	if err != nil {
		return nil, err
	}
	if runtime.GranteeID != actorID {
		return nil, failf("授权不存在")
	}
	if runtime.Status != StatusActive {
		return nil, failCode("state_conflict", "只有生效中的授权可以停用")
	}
	result, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorizations")+`
		SET grantee_paused_at = ?, updated_at = ?
		WHERE id = ? AND grantee_paused_at IS NULL`), now, now, runtime.ID)
	if err != nil {
		return nil, err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return nil, failCode("state_conflict", "只有生效中的授权可以停用")
	}
	// 标记已落地，重算经步骤 0 恒推 paused 并触发路由摘除/账户解绑联动。
	recomputed, err := s.recomputeRuntime(ctx, tx, runtime.ID, actorID, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateGovernance(ctx, invalidationReasonUpdated)
	return &SourceLifecycleResult{SourceID: source.ID, Status: recomputed.Status}, nil
}

// ResumeSource 启用接收方停用中的授权（runtime 级，§5.3）：仅接收方本人、
// 仅 `grantee_paused_at` 非空的 runtime（否则 `state_conflict`）。同事务清空
// 标记并重算：分组授权直接恢复（路由绑定不自动还原，接收方需要时在路由
// 策略页重绑）；账户授权两臂——存在 group_accounts 绑定行（不看 enabled，
// 存量未解绑形状）时请求体必须为空（带 targetGroupId 拒 `state_conflict`），
// 无绑定行时 `targetGroupId` 必填（缺省 `target_group_required`，校验口径与
// 领取一致：接收方自己的启用普通分组），复用 ensureAccountAuthorizationInstance
// + syncInstanceFromSource + bindInstanceToGranteeGroup 写入绑定（与 grant 级
// applyResumeRebind 尾段同构，粒度是给定 runtime 而非 grant 的第一个 source）。
func (s *Store) ResumeSource(ctx context.Context, actorID, sourceID, targetGroupID, now string) (*SourceLifecycleResult, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	source, runtime, grant, err := s.loadRuntimeForSourceAccept(ctx, tx, sourceID)
	if err != nil {
		return nil, err
	}
	if runtime.GranteeID != actorID {
		return nil, failf("授权不存在")
	}
	if err := s.rejectSuperGroupGrant(ctx, tx, grant); err != nil {
		return nil, err
	}
	if runtime.GranteePausedAt == "" {
		return nil, failCode("state_conflict", "只有接收方停用中的授权可以启用")
	}
	// 终态优先（§3.2 步骤 0）：回收/到期/删除后的 runtime 不可逆，停用标记
	// 被终态遮蔽，不得再走启用（否则清标记为空洞操作且响应状态误导）。
	if isTerminalStatus(runtime.Status) {
		return nil, failCode("state_conflict", "授权已结束，不能启用")
	}
	target := strings.TrimSpace(targetGroupID)
	instanceID := ""
	bound := false
	if grant.ResourceType == "account" {
		var bindingCount int
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT count(*) FROM `+s.table("group_accounts")+`
			WHERE account_authorization_id = ?`), runtime.ID).Scan(&bindingCount); err != nil {
			return nil, err
		}
		if bindingCount > 0 {
			if target != "" {
				return nil, failCode("state_conflict", "授权仍有绑定分组，启用请求体必须为空")
			}
		} else {
			if target == "" {
				return nil, failCode("target_group_required", "请选择启用后绑入的分组")
			}
			provision := authorizedInstanceProvision{
				RuntimeAuthorizationID: runtime.ID,
				SourceAccountID:        grant.ResourceID,
				OwnerID:                grant.OwnerID,
				GranteeID:              runtime.GranteeID,
				TargetGroupID:          &target,
			}
			instance, err := s.ensureAccountAuthorizationInstance(ctx, tx, provision, parseTimeOrNow(now), now)
			if err != nil {
				return nil, err
			}
			if instance == nil || instance.id == "" {
				return nil, failCode("source_unavailable", "来源账户不可用，无法完成启用重绑")
			}
			if err := s.syncInstanceFromSource(ctx, tx, instance.id, grant.ResourceID, now); err != nil {
				return nil, err
			}
			if _, err := s.bindInstanceToGranteeGroup(ctx, tx, instance, provision, now); err != nil {
				return nil, err
			}
			instanceID = instance.id
			bound = true
		}
	}
	// 分组授权忽略请求体：直接清标记重算，路由绑定不自动还原（§5.3）。
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorizations")+`
		SET grantee_paused_at = NULL, updated_at = ?
		WHERE id = ? AND grantee_paused_at IS NOT NULL`), now, runtime.ID); err != nil {
		return nil, err
	}
	recomputed, err := s.recomputeRuntime(ctx, tx, runtime.ID, actorID, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateGovernance(ctx, invalidationReasonUpdated)
	return &SourceLifecycleResult{SourceID: source.ID, Status: recomputed.Status, InstanceID: instanceID, Bound: bound}, nil
}

// SourceLifecycleResult is the pause/resume source response（§5.3）：与
// accept/change-group 的返回形态对齐；status 是重算后的 runtime 投影
// （父 grant 仍停用时 resume 返回 paused，前端以刷新后的列表为准）。
type SourceLifecycleResult struct {
	SourceID   string `json:"sourceId"`
	Status     string `json:"status"`
	InstanceID string `json:"instanceId,omitempty"`
	Bound      bool   `json:"bound"`
}
