// Runtime projection for the send-and-claim model. The runtime row is the
// only status the gateway reads, so every source mutation funnels through
// recomputeRuntime. The resolution is deliberately simple: the earliest
// activated source whose parent grant is live makes the runtime active;
// otherwise a claimable source keeps it pending, a paused grant keeps it
// paused, and otherwise the latest terminal source decides.
package authz

import (
	"context"
	"database/sql"
	"errors"
)

type projectionDecision struct {
	Status          string
	EffectiveType   string
	EffectiveTeamID string
	ExpiresAt       string
	ParentGrantID   string
}

// recomputeRuntime locks the runtime and all of its sources, resolves the
// projection, then writes it. The caller must already hold the runtime row
// lock in the same transaction.
func (s *Store) recomputeRuntime(ctx context.Context, tx *sql.Tx, runtimeID, actor, now string) (*runtimeRecord, error) {
	runtime, err := s.getRuntimeForUpdate(ctx, tx, runtimeID)
	if err != nil {
		return nil, err
	}
	if runtime == nil {
		return nil, nil
	}
	sources, err := s.listSourcesForRuntime(ctx, tx, runtimeID)
	if err != nil {
		return nil, err
	}
	parents := map[string]*offerRecord{}
	for _, source := range sources {
		if source.GrantID == "" {
			// fail closed: an unmigrated source must never make the runtime
			// schedulable.
			continue
		}
		if _, ok := parents[source.GrantID]; ok {
			continue
		}
		parent, err := s.getOfferForUpdate(ctx, tx, source.GrantID)
		if err != nil {
			return nil, err
		}
		parents[source.GrantID] = parent
	}

	parentLive := func(parent *offerRecord) bool {
		return parent != nil && parent.Status == StatusActive &&
			(parent.ExpiresAt == "" || parent.ExpiresAt > now)
	}
	var activeSource *sourceRecord
	var activeParent *offerRecord
	var pendingParent *offerRecord
	var pausedParent *offerRecord
	var latestTerminal *sourceRecord
	var latestTerminalParent *offerRecord
	for i := range sources {
		source := &sources[i]
		parent := parents[source.GrantID]
		if parent == nil {
			continue
		}
		if isTerminalStatus(source.Status) {
			if latestTerminal == nil || source.EndedAt > latestTerminal.EndedAt ||
				(source.EndedAt == latestTerminal.EndedAt && source.ID > latestTerminal.ID) {
				latestTerminal = source
				latestTerminalParent = parent
			}
			continue
		}
		if source.Status == StatusActive && parentLive(parent) {
			if activeSource == nil || source.ActivatedAt < activeSource.ActivatedAt ||
				(source.ActivatedAt == activeSource.ActivatedAt && source.ID < activeSource.ID) {
				activeSource = source
				activeParent = parent
			}
			continue
		}
		if source.Status == StatusPending &&
			(parent.Status == StatusPending || parentLive(parent)) {
			if pendingParent == nil {
				pendingParent = parent
			}
			continue
		}
		if parent.Status == StatusPaused {
			pausedParent = parent
		}
	}

	decision := projectionDecision{}
	switch {
	case activeSource != nil:
		decision.Status = StatusActive
		decision.EffectiveType = activeSource.SourceType
		decision.EffectiveTeamID = activeSource.SourceTeamID
		decision.ParentGrantID = activeSource.GrantID
		decision.ExpiresAt = activeParent.ExpiresAt
	case pendingParent != nil:
		decision.Status = StatusPending
		decision.ParentGrantID = pendingParent.ID
	case pausedParent != nil:
		decision.Status = StatusPaused
		decision.ParentGrantID = pausedParent.ID
	case latestTerminal != nil:
		decision.Status = latestTerminal.Status
		if latestTerminalParent != nil {
			decision.ParentGrantID = latestTerminalParent.ID
		}
	default:
		decision.Status = StatusRevoked
	}
	// §3.2 步骤 0（revision 33）：接收方停用标记遮蔽一切非终态推导——
	// 标记非空时 runtime 投影为 paused，覆盖 active/pending/paused 来源结果。
	// 终态（expired/revoked/declined）不遮蔽：回收/到期/分组删除不可逆，
	// 终态事实优先于停用标记展示（否则已回收授权会显示成「已停用」且暴露
	// 启用入口）。该标记只有接收方 resume 端点清除；授权方恢复 grant、
	// 来源重推、到期延长等重算路径均绕不过它。投影写 status 列；标记列
	// 独立于本 UPDATE，重算不影响。
	if runtime.GranteePausedAt != "" && !isTerminalStatus(decision.Status) {
		decision.Status = StatusPaused
		decision.ParentGrantID = ""
	}

	if decision.ExpiresAt == "" && decision.ParentGrantID != "" {
		if parent := parents[decision.ParentGrantID]; parent != nil {
			decision.ExpiresAt = parent.ExpiresAt
		}
	}
	// Non-terminal projections always mirror the effective source, including
	// clearing the expiry when the new parent grant never expires. Only a
	// terminal projection with no source expiry preserves the last value for
	// audit; every other empty decision must become NULL, otherwise a stale
	// past expiry permanently blocks a re-claim.
	preserveExpiresAt := isTerminalStatus(decision.Status) && decision.ExpiresAt == ""
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorizations")+`
		SET status = ?,
			effective_source_type = NULLIF(?, ''), effective_source_team_id = NULLIF(?, ''),
			expires_at = CASE WHEN ? THEN expires_at ELSE NULLIF(?, '') END,
			last_source_changed_at = ?, updated_at = ?
		WHERE id = ?`),
		decision.Status,
		decision.EffectiveType, decision.EffectiveTeamID,
		preserveExpiresAt, decision.ExpiresAt,
		now, now, runtimeID); err != nil {
		return nil, err
	}
	if isTerminalStatus(decision.Status) {
		if err := s.disableRuntimeBindings(ctx, tx, runtimeID, now); err != nil {
			return nil, err
		}
	}
	// revision 33 授权失效路由摘除联动（授权发送与领取设计 §3.2）：paused /
	// 终态投影在同一事务内摘除接收方路由拓扑；幂等，重复执行无副作用。
	if err := s.applyRuntimeRouteDisengagement(ctx, tx, runtime, decision.Status, now); err != nil {
		return nil, err
	}
	return s.getRuntimeForUpdate(ctx, tx, runtimeID)
}

// disableRuntimeBindings is the durable-exit side effect: only a terminal
// runtime stops bindings and instance scheduling. The rows are retained for
// history; a re-claim re-enables them. The group authorization settings row
// stays in place: visibility is driven by the runtime status alone.
func (s *Store) disableRuntimeBindings(ctx context.Context, tx *sql.Tx, runtimeID, now string) error {
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("group_accounts")+`
		SET enabled = 0, updated_at = ? WHERE account_authorization_id = ? AND enabled = 1`), now, runtimeID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+`
		SET status = 'disabled', schedulable = 0, updated_at = ?
		WHERE authorization_instance_authorization_id = ? AND deleted_at IS NULL AND status <> 'disabled'`), now, runtimeID); err != nil {
		return err
	}
	return nil
}

// applyRuntimeRouteDisengagement 是 revision 33 的授权失效路由摘除联动
// （授权发送与领取设计 §3.2）：runtime 投影进入 paused 或终态时，在同一事务
// 内摘除接收方侧的授权资源拓扑：
//   - resource_type='group'：删除 route_strategy_groups 中
//     system_account_id=接收方 且 group_id=授权分组的全部绑定行；摘除后无任何
//     剩余绑定的策略补一行接收方默认分组占位（priority=1、weight=1、
//     status='active'；接收方无可用默认分组或默认分组即被摘分组时不补，
//     策略留空由调度按无目标处理）。
//   - resource_type='account' 且 paused：删除授权实例的 group_accounts 绑定行
//     （实例账户行保留、状态不动）；终态保持上方 disableRuntimeBindings 的
//     保留语义（行 enabled=0）且无路由摘除。
//
// 幂等：先 SELECT 判存在再写，重复执行无副作用。authz 不 import
// routestrategies（会成环）：绑定表按业务表直写，与 instance_provision.go
// 的既有边界一致。提交后的网关运行时缓存失效走既有 invalidateGovernance
// 扇出（§8.4）。
func (s *Store) applyRuntimeRouteDisengagement(ctx context.Context, tx *sql.Tx, runtime *runtimeRecord, status, now string) error {
	if status != StatusPaused && !isTerminalStatus(status) {
		return nil
	}
	switch runtime.ResourceType {
	case "group":
		return s.disengageGroupRouteBindings(ctx, tx, runtime.GranteeID, runtime.ResourceID, now)
	case "account":
		if status == StatusPaused {
			if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("group_accounts")+`
				WHERE account_authorization_id = ?`), runtime.ID); err != nil {
				return err
			}
		}
		return nil
	default:
		return nil
	}
}

// disengageGroupRouteBindings deletes the grantee's route_strategy_groups rows
// for the authorized group and backfills one default-group placeholder per
// strategy left without any binding.
func (s *Store) disengageGroupRouteBindings(ctx context.Context, tx *sql.Tx, granteeID, groupID, now string) error {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT DISTINCT route_strategy_id FROM `+s.table("route_strategy_groups")+`
		WHERE system_account_id = ? AND group_id = ?`), granteeID, groupID)
	if err != nil {
		return err
	}
	var strategyIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		strategyIDs = append(strategyIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(strategyIDs) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("route_strategy_groups")+`
		WHERE system_account_id = ? AND group_id = ?`), granteeID, groupID); err != nil {
		return err
	}
	for _, strategyID := range strategyIDs {
		var remaining int
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT count(*) FROM `+s.table("route_strategy_groups")+`
			WHERE route_strategy_id = ?`), strategyID).Scan(&remaining); err != nil {
			return err
		}
		if remaining > 0 {
			continue
		}
		if err := s.backfillRouteStrategyPlaceholder(ctx, tx, strategyID, granteeID, groupID, now); err != nil {
			return err
		}
	}
	return nil
}

// backfillRouteStrategyPlaceholder inserts the default-group placeholder row
// for one emptied strategy. The grantee's default group resolves as the most
// recently updated enabled default group；默认分组=被摘分组不补、查不到不补
// （§3.2）。占位行存在性先查后写（id 确定式 'rsg_r33_<strategy>_<group>'），
// 重放保持 no-op。
func (s *Store) backfillRouteStrategyPlaceholder(ctx context.Context, tx *sql.Tx, strategyID, granteeID, disengagedGroupID, now string) error {
	var defaultGroupID string
	err := tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("groups")+`
		WHERE system_account_id = ? AND is_default = 1 AND enabled = 1
		ORDER BY updated_at DESC, id ASC LIMIT 1`), granteeID).Scan(&defaultGroupID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if defaultGroupID == disengagedGroupID {
		return nil
	}
	var existing string
	err = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("route_strategy_groups")+`
		WHERE route_strategy_id = ? AND group_id = ? LIMIT 1`), strategyID, defaultGroupID).Scan(&existing)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	placeholderID := "rsg_r33_" + strategyID + "_" + defaultGroupID
	_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("route_strategy_groups")+`
		(id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, 1, 'active', ?, ?)`),
		placeholderID, strategyID, granteeID, defaultGroupID, now, now)
	return err
}
