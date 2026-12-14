// Team dissolution (revision 33, 授权发送与领取设计 §5.4)：团队 owner 专属动作
// `POST /my-teams/{id}/dissolve`，无管理面端点。单事务内：撤销该团队全部
// 非终态 team 来源与 grant（ended_reason='team_dissolved'，复用
// authz.RevokeAllTeamSourcesTx）→ 删除全部成员行（system_team_members）→
// `system_teams.status='dissolved'`（行保留，授权历史来源行的 source_team_id
// 引用不悬空、授权中心可继续展示团队名）。不可逆；如需继续协作需重建团队
// 并重新发起授权。
package systemteams

import (
	"context"
	"database/sql"
	"errors"
)

// TeamStatusDissolved 是 system_teams.status 的 `dissolved` 终态（无 CHECK
// 约束，应用层裁决，§5.4）。
const TeamStatusDissolved = "dissolved"

// DissolveResult is the dissolve response body.
type DissolveResult struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updatedAt"`
}

// DissolveOutcome mirrors the dissolve route outcomes.
type DissolveOutcome struct {
	Status string // not_found|forbidden|noop|dissolved
	// Name 是事务内已掌握的团队名（T360③）：只供操作日志 ResourceName，不进 API wire。
	Name   string
	Result *DissolveResult
}

// DissolveTeam dissolves one team inside a single transaction. owner 判定用
// created_by（任务口径：owner=created_by，非 owner 403，不存在 404，已
// dissolved 幂等 no-op）。团队授权强制回收含路由摘除/账户停用联动——随
// RevokeAllTeamSourcesTx 内的 runtime 重算投影自动触发（§3.2 出口钩子）。
func (s *Store) DissolveTeam(ctx context.Context, teamID, actorID string) (*DissolveOutcome, error) {
	ctx = ensureCtx(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var createdBy, name, status, updatedAt string
	var deletedAt sql.NullString
	err = tx.QueryRowContext(ctx, s.bind(`SELECT created_by, name, status, updated_at, deleted_at
		FROM `+s.table("system_teams")+` WHERE id = ? FOR UPDATE`), teamID).
		Scan(&createdBy, &name, &status, &updatedAt, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &DissolveOutcome{Status: "not_found"}, nil
	}
	if err != nil {
		return nil, err
	}
	if deletedAt.Valid {
		// 软删除行视同不存在（404）；仅 owner=created_by 可解散，其余 403。
		return &DissolveOutcome{Status: "not_found"}, nil
	}
	if createdBy == "" || createdBy != actorID {
		return &DissolveOutcome{Status: "forbidden"}, nil
	}
	if status == TeamStatusDissolved {
		// 已解散幂等 no-op：版本与状态原样返回。
		return &DissolveOutcome{Status: "noop", Name: name, Result: &DissolveResult{
			ID: teamID, Status: status, UpdatedAt: updatedAt,
		}}, nil
	}
	now := s.canonicalNow()
	if s.authz != nil {
		if err := s.authz.RevokeAllTeamSourcesTx(ctx, tx, teamID, actorID, now, "team_dissolved"); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("system_team_members")+`
		WHERE team_id = ?`), teamID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("system_teams")+`
		SET status = ?, updated_at = ? WHERE id = ? AND status <> ?`),
		TeamStatusDissolved, now, teamID, TeamStatusDissolved); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.afterCommit(ctx, "team_authorization_changed"); err != nil {
		return nil, err
	}
	return &DissolveOutcome{Status: "dissolved", Name: name, Result: &DissolveResult{
		ID: teamID, Status: TeamStatusDissolved, UpdatedAt: now,
	}}, nil
}
