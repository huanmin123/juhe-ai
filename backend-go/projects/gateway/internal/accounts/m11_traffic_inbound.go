package accounts

// M11 inbound traffic migration ("全部迁入当前账户", 2026-12-04): resolve the
// target-account scope and every sibling account that can feed the target,
// then let the route reuse the existing unchanged single-source migration
// per source. No account status is written and no scope-level migration
// preference is recorded: the runtime session bindings receive
// TrafficMigrationPreferred so the target is tried first, and the existing
// candidate fallback takes over when the target is busy.

import (
	"context"
	"strings"
)

// TrafficInboundSource is one resolved source account for an inbound
// migration. The route revalidates every source through MigrateTraffic, so
// this row is a candidate projection, not a permission grant.
type TrafficInboundSource struct {
	ID   string
	Name string
}

// TrafficInboundPlan is the resolved target + source set for the inbound
// operation. SystemAccountID is the target's owning/grantee scope used for
// the runtime affinity scope and the operation log. AffinityGroupIDs is the
// runtime group allowlist: the target's primary enabled group plus every
// enabled super group that contains it.
type TrafficInboundPlan struct {
	TargetSummary    *ListItem
	GroupID          string
	SystemAccountID  string
	AffinityGroupIDs []string
	TargetAuthorized bool
	Sources          []TrafficInboundSource
}

// TrafficInboundFailure is the per-source failure entry of the batch
// response. A single source failure never fails the whole request.
type TrafficInboundFailure struct {
	AccountID string `json:"accountId"`
	Name      string `json:"name,omitempty"`
	Message   string `json:"message"`
}

// TrafficInboundResult is the sanitized route response.
type TrafficInboundResult struct {
	TargetAccount        *ListItem               `json:"targetAccount"`
	SourceAccountCount   int                     `json:"sourceAccountCount"`
	MigratedSessionCount int                     `json:"migratedSessionCount"`
	FailedSourceCount    int                     `json:"failedSourceCount"`
	Failures             []TrafficInboundFailure `json:"failures,omitempty"`
}

// ResolveTrafficInboundPlan validates the target and resolves every sibling
// account in the target's primary enabled group. Groups carry accounts but do
// not bind a vendor (2026-12-02 account de-vendoring), so the inbound scope is
// the group + system account only. The per-source MigrateTraffic call remains
// the authority for the account scope and target gate.
func (s *Store) ResolveTrafficInboundPlan(ctx context.Context, targetAccountID string, access AccessScope) (*TrafficInboundPlan, error) {
	ctx = ensureCtx(ctx)
	targetID := strings.TrimSpace(targetAccountID)
	if targetID == "" {
		return nil, nil
	}
	targetSummary, err := s.findTrafficSummary(ctx, targetID, access)
	if err != nil {
		return nil, err
	}
	if targetSummary == nil {
		return nil, nil
	}

	plan := &TrafficInboundPlan{TargetSummary: targetSummary}
	if targetSummary.AccessType == "authorized" {
		if targetSummary.BoundGroupID == nil || strings.TrimSpace(*targetSummary.BoundGroupID) == "" {
			return nil, &trafficMigrationFailure{message: "目标授权账户未绑定分组，不能迁入流量"}
		}
		if message := trafficTargetUnavailableMessage(targetSummary); message != "" {
			return nil, &trafficMigrationFailure{message: message}
		}
		plan.GroupID = strings.TrimSpace(*targetSummary.BoundGroupID)
		plan.TargetAuthorized = true
		if targetSummary.BindingSystemAccountID != nil {
			plan.SystemAccountID = strings.TrimSpace(*targetSummary.BindingSystemAccountID)
		}
		if plan.SystemAccountID == "" {
			plan.SystemAccountID = access.EffectiveViewerID()
		}
	} else {
		targetRow, err := s.trafficManagedRow(ctx, targetID, access)
		if err != nil {
			return nil, err
		}
		if targetRow == nil {
			return nil, nil
		}
		now := s.now()
		targetCooldown := strings.TrimSpace(targetRow.cooldownUntil.String)
		if targetRow.status != "active" || targetRow.schedulable != 1 ||
			isAccountExpired(targetRow.accountExpiresAt.String, now) ||
			isLaterInstant(targetCooldown, isoMillis(now)) {
			return nil, &trafficMigrationFailure{message: "目标账户当前不可调度，请选择正常可用的账户"}
		}
		groupID, err := s.enabledGroupIDForAccount(ctx, targetRow.id, targetRow.systemAccountID)
		if err != nil {
			return nil, err
		}
		if groupID == "" {
			return nil, &trafficMigrationFailure{message: "目标账户当前未加入启用分组，不能迁入流量"}
		}
		plan.GroupID = groupID
		plan.SystemAccountID = targetRow.systemAccountID
		// The route response must use the same owner-scoped summary as the
		// existing single-source route; an admin-wide read projection could
		// carry a broader system-account view.
		ownerSummary, err := s.findTrafficSummary(ctx, targetID, AccessScope{ViewerID: targetRow.systemAccountID})
		if err != nil {
			return nil, err
		}
		if ownerSummary != nil {
			plan.TargetSummary = ownerSummary
		}
	}

	affinityGroupIDs, err := s.trafficInboundAffinityGroupIDs(ctx, plan.GroupID)
	if err != nil {
		return nil, err
	}
	plan.AffinityGroupIDs = affinityGroupIDs
	sources, err := s.trafficInboundSources(ctx, targetID, plan)
	if err != nil {
		return nil, err
	}
	plan.Sources = sources
	return plan, nil
}

// trafficInboundAffinityGroupIDs resolves the runtime group allowlist: the
// target's normal group plus enabled super groups that contain it. Sessions
// routed through a containing super group keep the super group as their
// affinity boundary (超级分组设计 §4.1), so they are in the target's
// scheduling scope and must be migrated too.
func (s *Store) trafficInboundAffinityGroupIDs(ctx context.Context, groupID string) ([]string, error) {
	normalGroupID := strings.TrimSpace(groupID)
	if normalGroupID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT g.id
		FROM `+s.table("super_group_members")+` m
		INNER JOIN `+s.table("groups")+` g ON g.id = m.super_group_id
		WHERE m.member_group_id = ?
			AND m.enabled = 1
			AND g.enabled = 1
			AND g.group_kind = 'super'
		ORDER BY g.id ASC`), normalGroupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groupIDs := make([]string, 0, 2)
	groupIDs = append(groupIDs, normalGroupID)
	for rows.Next() {
		var superGroupID string
		if err := rows.Scan(&superGroupID); err != nil {
			return nil, err
		}
		groupIDs = append(groupIDs, superGroupID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return groupIDs, nil
}

// trafficInboundSources resolves every account whose primary enabled group
// (updated_at DESC, group_id ASC) equals the target group. The group is the
// only scope boundary: groups do not bind a connection driver identity, so no
// connection_driver_code filter is applied（vendor_code 列已随 revision 45 退
// 役，账户列表模型系列筛选与 vendor_code 退役设计 §4.1——入站源圈定与连接
// 驱动身份无关，跨源准入仍由 per-source MigrateTraffic 的守卫复核）. The
// per-source MigrateTraffic call revalidates the account scope; the
// inbound-only AllowCrossVendor switch keeps a cross-identity source eligible
// while the single-source outbound route retains its identity guard.
func (s *Store) trafficInboundSources(ctx context.Context, targetID string, plan *TrafficInboundPlan) ([]TrafficInboundSource, error) {
	if plan.GroupID == "" || plan.SystemAccountID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT a.id, a.name
		FROM `+s.table("accounts")+` a
		JOIN LATERAL (
			SELECT ga.group_id
			FROM `+s.table("group_accounts")+` ga
			WHERE ga.account_id = a.id
				AND ga.system_account_id = a.system_account_id
				AND ga.enabled = 1
			ORDER BY ga.updated_at DESC, ga.group_id ASC
			LIMIT 1
		) primary_group ON TRUE
		WHERE a.deleted_at IS NULL
			AND a.family_id IS NULL
			AND a.id <> ?
			AND primary_group.group_id = ?
			AND a.system_account_id = ?
		ORDER BY a.name ASC, a.id ASC`), targetID, plan.GroupID, plan.SystemAccountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := make([]TrafficInboundSource, 0, 8)
	for rows.Next() {
		var source TrafficInboundSource
		if err := rows.Scan(&source.ID, &source.Name); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sources, nil
}
