package authz

import (
	"context"
	"database/sql"
	"errors"
)

const superGroupRetirementActor = "system:super-group-retirement"

// RetireSuperGroupAuthorizations 收敛历史上误把超级分组作为授权资源的开放
// grant。超级分组仍可作为其 owner 的路由目标，但不能作为跨 owner 授权资源。
// 每轮由 gateway/jobs 的授权治理扫描调用，状态翻转、runtime 重算和路由摘除
// 在同一事务内完成，历史行保留用于审计。
func (s *Store) RetireSuperGroupAuthorizations(ctx context.Context, now string, limit int) (int, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT g.id
		FROM `+s.table("resource_authorization_grants")+` g
		JOIN `+s.table("groups")+` gr ON gr.id = g.resource_id
		WHERE g.resource_type = 'group'
		  AND COALESCE(gr.group_kind, 'standard') = 'super'
		  AND g.status IN ('pending','active','paused')
		ORDER BY g.id LIMIT ?`), limit)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	retired := 0
	for _, id := range ids {
		changed, err := s.retireSuperGroupGrant(ctx, id, now)
		if err != nil {
			return retired, err
		}
		if changed {
			retired++
		}
	}
	return retired, nil
}

func (s *Store) retireSuperGroupGrant(ctx context.Context, grantID, now string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	grant, err := s.getOfferForUpdate(ctx, tx, grantID)
	if err != nil || grant == nil {
		return false, err
	}
	if grant.ResourceType != "group" || !isOpenAuthorizationStatus(grant.Status) {
		return false, nil
	}
	var kind string
	err = tx.QueryRowContext(ctx, s.bind(`SELECT COALESCE(group_kind, 'standard') FROM `+s.table("groups")+` WHERE id = ?`), grant.ResourceID).Scan(&kind)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if kind != "super" {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = 'revoked', ended_at = COALESCE(ended_at, ?),
			ended_reason = COALESCE(ended_reason, 'super_group_authorization_retired'),
			revoked_by = ?, revoked_at = COALESCE(revoked_at, ?), updated_at = ?
		WHERE id = ? AND status IN ('pending','active','paused')`), now, superGroupRetirementActor, now, now, grant.ID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'revoked', ended_at = COALESCE(ended_at, ?),
			ended_reason = COALESCE(ended_reason, 'super_group_authorization_retired'),
			revoked_by = ?, revoked_at = COALESCE(revoked_at, ?), updated_at = ?
		WHERE grant_id = ? AND status IN ('pending','active','paused')`), now, superGroupRetirementActor, now, now, grant.ID); err != nil {
		return false, err
	}
	if err := s.recomputeGrantRuntimes(ctx, tx, grant.ID, superGroupRetirementActor, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.invalidateGovernance(ctx, invalidationReasonRevoked)
	return true, nil
}

func isOpenAuthorizationStatus(status string) bool {
	return status == StatusPending || status == StatusActive || status == StatusPaused
}

func (s *Store) rejectSuperGroupGrant(ctx context.Context, tx *sql.Tx, grant *offerRecord) error {
	if grant == nil || grant.ResourceType != "group" {
		return nil
	}
	var kind string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT COALESCE(group_kind, 'standard') FROM `+s.table("groups")+` WHERE id = ?`), grant.ResourceID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return failCode("group_kind_conflict", "授权分组不存在或已退役")
	}
	if err != nil {
		return err
	}
	if kind == "super" {
		return failCode("group_kind_conflict", "超级分组授权已退役")
	}
	return nil
}
