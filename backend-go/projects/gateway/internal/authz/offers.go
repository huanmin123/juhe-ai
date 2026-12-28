// Offer lifecycle for the simplified send-and-claim model: direct send on
// creation (team grants fan out one pending source per active member),
// pause/resume and revoke. Owner/team approval, cooldown, offer limits,
// suspensions and the notification audit trail no longer exist.
package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// OfferInput is the create contract.
type OfferInput struct {
	ResourceType           string
	ResourceID             string
	GranteeType            string
	GranteeUsername        string
	GranteeSystemAccountID string
	TeamName               string
	TeamID                 string
	Remark                 *string
	ExpiresAt              *string
}

// OfferResult is the create response.
type OfferResult struct {
	GrantID  string `json:"grantId"`
	SourceID string `json:"sourceId,omitempty"`
	Status   string `json:"status"`
	Created  bool   `json:"created"`
}

type offerResourceInfo struct {
	ID            string
	OwnerID       string
	GroupKind     string
	AccountExpiry *string
}

func (s *Store) resolveResource(ctx context.Context, q revisionQueryer, resourceType, resourceID string) (*offerResourceInfo, error) {
	var info offerResourceInfo
	switch resourceType {
	case "account":
		var expiry sql.NullString
		err := q.QueryRowContext(ctx, `SELECT id, system_account_id, account_expires_at
			FROM juhe_business.accounts
			WHERE id = $1 AND deleted_at IS NULL AND authorization_instance_authorization_id IS NULL
				AND family_id IS NULL`, resourceID).
			Scan(&info.ID, &info.OwnerID, &expiry)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if expiry.Valid {
			info.AccountExpiry = &expiry.String
		}
		return &info, nil
	case "group":
		err := q.QueryRowContext(ctx, `SELECT id, system_account_id, COALESCE(group_kind, 'standard')
		FROM juhe_business.groups WHERE id = $1`, resourceID).
			Scan(&info.ID, &info.OwnerID, &info.GroupKind)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &info, nil
	default:
		return nil, failf("请选择授权资源")
	}
}

func (s *Store) resolveGrantee(ctx context.Context, q revisionQueryer, input *OfferInput) (string, string, error) {
	switch input.GranteeType {
	case "system_account":
		query := `SELECT id FROM juhe_business.system_accounts WHERE status = 'active' AND deleted_at IS NULL`
		var arg string
		if strings.TrimSpace(input.GranteeSystemAccountID) != "" {
			query += " AND id = $1"
			arg = strings.TrimSpace(input.GranteeSystemAccountID)
		} else if strings.TrimSpace(input.GranteeUsername) != "" {
			query += " AND lower(username) = lower($1)"
			arg = strings.TrimSpace(input.GranteeUsername)
		} else {
			return "", "", failf("请输入被授权用户名")
		}
		var id string
		err := q.QueryRowContext(ctx, query, arg).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", failCode("grantee_not_found", "被授权用户不存在或已停用")
		}
		if err != nil {
			return "", "", err
		}
		input.GranteeSystemAccountID = id
		return id, "", nil
	case "team":
		query := `SELECT id FROM juhe_business.system_teams WHERE status = 'active' AND deleted_at IS NULL`
		var arg string
		if strings.TrimSpace(input.TeamID) != "" {
			query += " AND id = $1"
			arg = strings.TrimSpace(input.TeamID)
		} else if strings.TrimSpace(input.TeamName) != "" {
			query += " AND name = $1"
			arg = strings.TrimSpace(input.TeamName)
		} else {
			return "", "", failf("请输入授权团队名")
		}
		var id string
		err := q.QueryRowContext(ctx, query, arg).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", failCode("team_not_found", "团队不存在或已停用")
		}
		if err != nil {
			return "", "", err
		}
		input.TeamID = id
		return "", id, nil
	default:
		return "", "", failf("被授权对象类型无效")
	}
}

func (s *Store) findOpenOffer(ctx context.Context, q revisionQueryer, resourceType, resourceID, granteeType, userID, teamID string) (*offerRecord, error) {
	query := `SELECT ` + offerColumns + ` FROM juhe_business.resource_authorization_grants g
		WHERE g.resource_type = $1 AND g.resource_id = $2 AND g.grantee_type = $3`
	args := []any{resourceType, resourceID, granteeType}
	if granteeType == "team" {
		query += " AND g.grantee_team_id = $4"
		args = append(args, teamID)
	} else {
		query += " AND g.grantee_system_account_id = $4"
		args = append(args, userID)
	}
	query += " AND g.status IN ('pending','active','paused') LIMIT 1"
	row, err := scanOffer(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CreateOffer sends an authorization directly: the grant is created pending
// and every receiver immediately sees a claimable source. A personal grant
// carries one manual source; a team grant fans out one team source per active
// member (members joining later get theirs through the membership cascade).
// It never provisions an instance, writes group_accounts or binds groups.
func (s *Store) CreateOffer(ctx context.Context, input OfferInput, actorID string, isAdmin bool, ownerScope string) (*OfferResult, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	nowTime := s.now().UTC()
	now := formatTime(nowTime)

	if strings.TrimSpace(input.ResourceType) == "" || strings.TrimSpace(input.ResourceID) == "" {
		return nil, failf("请选择授权资源")
	}
	resource, err := s.resolveResource(ctx, tx, input.ResourceType, input.ResourceID)
	if err != nil {
		return nil, err
	}
	if resource == nil {
		return nil, failf("授权资源不存在")
	}
	if isAdmin {
		if strings.TrimSpace(ownerScope) == "" || ownerScope != resource.OwnerID {
			return nil, failf("授权资源不存在")
		}
	} else if actorID != resource.OwnerID {
		return nil, failf("授权资源不存在")
	}
	if input.ResourceType == "group" && resource.GroupKind != "standard" {
		return nil, failCode("group_kind_conflict", "超级分组不能作为授权资源发送")
	}
	normalizedExpires, err := normalizeAuthorizationExpiresAt(input.ExpiresAt)
	if err != nil {
		return nil, err
	}
	normalizedExpires, err = validateAuthorizationCreateExpiresAt(normalizedExpires, resource.AccountExpiry, nowTime)
	if err != nil {
		return nil, err
	}
	input.ExpiresAt = normalizedExpires
	granteeUserID, teamID, err := s.resolveGrantee(ctx, tx, &input)
	if err != nil {
		return nil, err
	}
	if granteeUserID == resource.OwnerID {
		return nil, failCode("self_authorization_forbidden", "不能授权给资源所有者自己")
	}

	existing, err := s.findOpenOffer(ctx, tx, input.ResourceType, input.ResourceID, input.GranteeType, granteeUserID, teamID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		switch existing.Status {
		case StatusPending:
			sourceID := ""
			_ = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("resource_authorization_sources")+`
				WHERE grant_id = ? AND status = 'pending'
				ORDER BY created_at DESC LIMIT 1`), existing.ID).Scan(&sourceID)
			return &OfferResult{GrantID: existing.ID, SourceID: sourceID, Status: existing.Status, Created: false}, nil
		case StatusActive, StatusPaused:
			return nil, failCode("offer_already_active", "该资源已授权给该接收方并处于生效状态")
		}
	}

	baseline, _, err := s.sourceCurrentRevision(ctx, tx, input.ResourceType, input.ResourceID, resource.OwnerID)
	if err != nil {
		return nil, err
	}
	var grantID string
	// 开放 grant（pending/active/paused）之外的旧 grant 一律不复用：重发就是
	// 一条全新 pending grant，历史终态行保持归档语义。
	err = tx.QueryRowContext(ctx, s.bind(`INSERT INTO `+s.table("resource_authorization_grants")+`
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
		 grantee_system_account_id, grantee_team_id, scope, status, remark, expires_at,
		 created_by, source_revision, expiry_cycle, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), 'use', ?, ?, ?, ?, ?, 0, ?, ?)
		RETURNING id`),
		newGrantID(s.now), input.ResourceType, input.ResourceID, resource.OwnerID, input.GranteeType,
		granteeUserID, teamID, StatusPending, nullIfEmpty(stringValue(input.Remark)),
		nullIfEmpty(stringValue(input.ExpiresAt)), actorID, baseline, now, now).Scan(&grantID)
	if err != nil {
		return nil, err
	}

	sourceID := ""
	if input.GranteeType == "system_account" {
		runtime, err := s.ensureRuntime(ctx, tx, input.ResourceType, input.ResourceID, resource.OwnerID, granteeUserID, actorID, now)
		if err != nil {
			return nil, err
		}
		if runtime.Status != StatusPending {
			if err := s.resetRuntimeForOffer(ctx, tx, runtime.ID, now); err != nil {
				return nil, err
			}
		}
		sourceID, err = s.appendManualPendingSource(ctx, tx, grantID, input.ResourceType, input.ResourceID,
			resource.OwnerID, granteeUserID, baseline, 0, actorID, now, stringValue(input.ExpiresAt))
		if err != nil {
			return nil, err
		}
		if _, err := s.recomputeRuntime(ctx, tx, runtime.ID, actorID, now); err != nil {
			return nil, err
		}
	} else {
		members, err := s.teamActiveMembers(ctx, tx, teamID, resource.OwnerID)
		if err != nil {
			return nil, err
		}
		for _, memberID := range members {
			if err := s.appendTeamPendingSource(ctx, tx, grantID, teamID, input.ResourceType,
				input.ResourceID, resource.OwnerID, memberID, baseline, 0, actorID, now); err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateGovernance(ctx, invalidationReasonCreated)
	return &OfferResult{GrantID: grantID, SourceID: sourceID, Status: StatusPending, Created: true}, nil
}

func (s *Store) resetRuntimeForOffer(ctx context.Context, tx *sql.Tx, runtimeID, now string) error {
	_, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorizations")+`
		SET status = 'pending',
			effective_source_type = NULL, effective_source_team_id = NULL,
			revoked_by = NULL, revoked_at = NULL, revoked_reason = NULL,
			last_source_changed_at = ?, updated_at = ?
		WHERE id = ?`), now, now, runtimeID)
	return err
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func (s *Store) appendManualPendingSource(ctx context.Context, tx *sql.Tx, grantID, resourceType, resourceID,
	ownerID, granteeID, revision string, expiryCycle int, actor, now, expiresAt string) (string, error) {
	id := newSourceID(s.now)
	// Idempotent duplicate pending source returns the existing row.
	var existingID string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? AND source_type = 'manual' AND status = 'pending' LIMIT 1`), grantID).Scan(&existingID)
	if err == nil {
		return existingID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	result, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("resource_authorization_sources")+`
		(id, grant_id, authorization_id, source_type, source_team_id, status, expiry_cycle,
		 created_by, created_at, updated_at)
		SELECT ?, ?, ra.id, 'manual', NULL, 'pending', ?, ?, ?, ?
		FROM `+s.table("resource_authorizations")+` ra
		WHERE ra.resource_type = ? AND ra.resource_id = ? AND ra.grantee_system_account_id = ?`),
		id, grantID, expiryCycle, actor, now, now, resourceType, resourceID, granteeID)
	if err != nil {
		return "", err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return "", fmt.Errorf("authz: receiver runtime missing for grant %s", grantID)
	}
	_ = revision
	_ = expiresAt
	return id, nil
}

// teamActiveMembers lists the active members eligible for the initial fan-out:
// every active account except the resource owner.
func (s *Store) teamActiveMembers(ctx context.Context, tx *sql.Tx, teamID, ownerID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT m.system_account_id
		FROM `+s.table("system_team_members")+` m
		JOIN `+s.table("system_accounts")+` a ON a.id = m.system_account_id
		WHERE m.team_id = ? AND a.status = 'active' AND a.deleted_at IS NULL
		  AND m.system_account_id <> ?
		ORDER BY m.system_account_id`), teamID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// appendTeamPendingSource creates the member's pending team source on their
// runtime unless that grant already has a pending/active source for them.
func (s *Store) appendTeamPendingSource(ctx context.Context, tx *sql.Tx, grantID, teamID, resourceType, resourceID,
	ownerID, memberID, revision string, expiryCycle int, actor, now string) error {
	runtime, err := s.ensureRuntime(ctx, tx, resourceType, resourceID, ownerID, memberID, actor, now)
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? AND authorization_id = ? AND source_type = 'team' AND status IN ('pending','active') LIMIT 1`),
		grantID, runtime.ID).Scan(&existing)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	sourceID := newSourceID(s.now)
	if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("resource_authorization_sources")+`
		(id, grant_id, authorization_id, source_type, source_team_id, status, expiry_cycle,
		 created_by, created_at, updated_at)
		VALUES (?, ?, ?, 'team', ?, 'pending', ?, ?, ?, ?)`),
		sourceID, grantID, runtime.ID, teamID, expiryCycle, actor, now, now); err != nil {
		return err
	}
	if runtime.Status != StatusPending {
		if err := s.resetRuntimeForOffer(ctx, tx, runtime.ID, now); err != nil {
			return err
		}
	}
	_ = revision
	if _, err := s.recomputeRuntime(ctx, tx, runtime.ID, actor, now); err != nil {
		return err
	}
	return nil
}

// ResumeInput carries the optional resume request body（§5.3）：账户授权启用
// 无 group_accounts 绑定行时 targetGroupId 必填，有绑定行时请求体必须为空。
type ResumeInput struct {
	TargetGroupID string
}

// SetOfferPaused pauses/resumes an active offer. 无请求体的恢复走空
// ResumeInput（分组授权与存量绑定臂不受影响）。
func (s *Store) SetOfferPaused(ctx context.Context, grantID, actorID string, pause bool, isAdmin bool, now string) error {
	return s.setOfferPaused(ctx, grantID, actorID, pause, ResumeInput{}, isAdmin, now)
}

// ResumeOffer serves POST .../resume with the optional targetGroupId body
// （§5.3 启用重绑）。三分支见 applyResumeRebind。
func (s *Store) ResumeOffer(ctx context.Context, grantID, actorID string, input ResumeInput, isAdmin bool, now string) error {
	return s.setOfferPaused(ctx, grantID, actorID, false, input, isAdmin, now)
}

func (s *Store) setOfferPaused(ctx context.Context, grantID, actorID string, pause bool, resume ResumeInput, isAdmin bool, now string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	grant, err := s.getOfferForUpdate(ctx, tx, grantID)
	if err != nil {
		return err
	}
	if grant == nil {
		return failf("授权不存在")
	}
	if !isAdmin && actorID != grant.OwnerID {
		return failf("授权不存在")
	}
	if err := s.rejectSuperGroupGrant(ctx, tx, grant); err != nil {
		return err
	}
	if pause && grant.Status != StatusActive {
		return failCode("state_conflict", "只有生效中的授权可以停用")
	}
	if !pause && grant.Status != StatusPaused {
		return failCode("state_conflict", "只有停用中的授权可以启用")
	}
	if !pause {
		// 停用联动的对偶臂（§5.3）：先完成启用重绑判定/写入，再翻状态重算
		// runtime，摘除与重绑在状态出口保持同事务一致。
		if err := s.applyResumeRebind(ctx, tx, grant, resume, now); err != nil {
			return err
		}
	}
	next := StatusPaused
	if !pause {
		next = StatusActive
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = ?, updated_at = ? WHERE id = ? AND status = ?`), next, now, grantID, grant.Status); err != nil {
		return err
	}
	if err := s.recomputeGrantRuntimes(ctx, tx, grantID, actorID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateGovernance(ctx, invalidationReasonUpdated)
	return nil
}

// applyResumeRebind implements the resume two-arm contract for account
// authorizations（授权发送与领取设计 §5.3，revision 33）：
//   - 分组授权忽略（路由绑定不自动还原，接收方需要时在路由策略页重绑）；
//   - 团队账户授权忽略单一目标分组（接收方是各成员，重绑走成员自己的
//     change-group）;
//   - 个人账户授权：runtime 存在 group_accounts 绑定行（存量未解绑数据）时
//     直接启用、请求体必须为空（带 targetGroupId 拒绝 state_conflict）；
//     无绑定行（停用已解绑）时 targetGroupId 必填（target_group_required），
//     校验口径与领取一致（接收方自己的启用普通分组）并复用 instance_provision
//     的绑定写入语义（实例复用 + 字段同步 + bindInstanceToGranteeGroup）。
func (s *Store) applyResumeRebind(ctx context.Context, tx *sql.Tx, grant *offerRecord, resume ResumeInput, now string) error {
	if grant.ResourceType != "account" || !isPersonalGrant(grant) {
		return nil
	}
	target := strings.TrimSpace(resume.TargetGroupID)
	var runtimeID string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT authorization_id FROM `+s.table("resource_authorization_sources")+`
		WHERE grant_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`), grant.ID).Scan(&runtimeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var bindingCount int
	if err := tx.QueryRowContext(ctx, s.bind(`SELECT count(*) FROM `+s.table("group_accounts")+`
		WHERE account_authorization_id = ?`), runtimeID).Scan(&bindingCount); err != nil {
		return err
	}
	if bindingCount > 0 {
		if target != "" {
			return failCode("state_conflict", "授权仍有绑定分组，启用请求体必须为空")
		}
		return nil
	}
	if target == "" {
		return failCode("target_group_required", "请选择启用后绑入的分组")
	}
	runtime, err := s.getRuntimeForUpdate(ctx, tx, runtimeID)
	if err != nil {
		return err
	}
	if runtime == nil {
		return nil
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
		return err
	}
	if instance == nil || instance.id == "" {
		return failCode("source_unavailable", "来源账户不可用，无法完成启用重绑")
	}
	if err := s.syncInstanceFromSource(ctx, tx, instance.id, grant.ResourceID, now); err != nil {
		return err
	}
	if _, err := s.bindInstanceToGranteeGroup(ctx, tx, instance, provision, now); err != nil {
		return err
	}
	return nil
}

func (s *Store) recomputeGrantRuntimes(ctx context.Context, tx *sql.Tx, grantID, actor, now string) error {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id FROM `+s.table("resource_authorizations")+`
		WHERE id IN (SELECT authorization_id FROM `+s.table("resource_authorization_sources")+` WHERE grant_id = ?)
		ORDER BY id`), grantID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.recomputeRuntime(ctx, tx, id, actor, now); err != nil {
			return err
		}
	}
	return nil
}

// grantResourceName 按授权 grant 的资源引用解析操作日志展示名（T360③）：
// 与治理读面同款解析（resource_type=account → accounts.name；group →
// groups.name；COALESCE 先 account）。grant 不存在、资源行已物理删除或类型
// 未知时返回空串——写入点不硬造名称，前端按「已删除或未知」中文占位兜底。
// 注意 JOIN 不过滤 deleted_at：软删账户仍返回名称。
// 查询失败（非无行）同样返回空串，但打 WARN 保留原始错误：ResourceName 是
// 日志的展示增强字段，调用点在业务写入提交之后，不能阻断已成功的响应。
func (s *Store) grantResourceName(ctx context.Context, grantID string) string {
	var name sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT COALESCE(a.name, g2.name, '')
		FROM `+s.table("resource_authorization_grants")+` g
		LEFT JOIN `+s.table("accounts")+` a ON g.resource_type = 'account' AND a.id = g.resource_id
		LEFT JOIN `+s.table("groups")+` g2 ON g.resource_type = 'group' AND g2.id = g.resource_id
		WHERE g.id = ?`), grantID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) || !name.Valid {
		return ""
	}
	if err != nil {
		slog.Warn("授权操作日志资源名解析失败，按空名继续",
			"event", "authz_operation_log_resource_name_failed",
			"grantId", grantID, "error", err)
		return ""
	}
	return name.String
}

// RevokeOffer revokes all non-terminal sources and materializes runtime terminal
// states. Historical rows are retained.
func (s *Store) RevokeOffer(ctx context.Context, grantID, actorID string, isAdmin bool, now string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	grant, err := s.getOfferForUpdate(ctx, tx, grantID)
	if err != nil {
		return err
	}
	if grant == nil {
		return failf("授权不存在")
	}
	if !isAdmin && actorID != grant.OwnerID {
		return failf("授权不存在")
	}
	if grant.Status == StatusRevoked {
		return nil
	}
	if isTerminalStatus(grant.Status) {
		return failCode("state_conflict", "终态授权不可回收")
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = 'revoked', ended_at = COALESCE(ended_at, ?), ended_reason = COALESCE(ended_reason, 'authorization_revoked'),
			updated_at = ? WHERE id = ?`), now, now, grantID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'revoked', ended_at = COALESCE(ended_at, ?), ended_reason = COALESCE(ended_reason, 'authorization_revoked'),
			revoked_by = ?, revoked_at = ?, updated_at = ?
		WHERE grant_id = ? AND status IN ('pending','active')`),
		now, actorID, now, now, grantID); err != nil {
		return err
	}
	if err := s.recomputeGrantRuntimes(ctx, tx, grantID, actorID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateGovernance(ctx, invalidationReasonRevoked)
	return nil
}
