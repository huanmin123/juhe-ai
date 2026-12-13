package accounts

// 父行族级操作（AI账户父子账户与多Key容器设计 §6.3/§13.5）：族级锁死、整族
// 停用/启用、整族流量迁移。族级锁死与特权只写父表；停用/迁移覆盖全部子账户，
// 按子账户汇总成功/跳过。

import (
	"context"
	"strings"
)

// FamilyStatusResult 是整族停用/启用响应。
type FamilyStatusResult struct {
	FamilyID             string `json:"familyId"`
	Status               string `json:"status"`
	ChangedCount         int    `json:"changedCount"`
	SkippedCount         int    `json:"skippedCount"`
	ConfigRevision       int64  `json:"configRevision"`
	ownerSystemAccountID string
	familyName           string
}

// SetFamilyLock 只写父表 lock_enabled，并推进父修订号；不写子账户锁死。
func (s *Store) SetFamilyLock(ctx context.Context, access AccessScope, familyID string, enabled bool) (*FamilyDetail, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	changed := false
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		parent, loadErr := s.loadFamilyPatchParent(ctx, tx, familyID, access)
		if loadErr != nil {
			return struct{}{}, loadErr
		}
		if parent.lockEnabled != enabled {
			changed = true
			if _, updateErr := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
				SET lock_enabled = ?, config_revision = config_revision + 1, updated_at = ?
				WHERE id = ? AND deleted_at IS NULL`), enabled, isoMillis(s.now()), familyID); updateErr != nil {
				return struct{}{}, updateErr
			}
		}
		return struct{}{}, tx.Commit()
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.invalidateFamilyRuntime(accountFamilyRuntimeInvalidationReason, familyID)
	}
	return s.GetFamilyDetail(ctx, access, familyID)
}

// SetFamilyStatus 停用写全部子账户；启用只恢复已停用子账户。
func (s *Store) SetFamilyStatus(ctx context.Context, access AccessScope, familyID, status string) (*FamilyStatusResult, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	status = strings.TrimSpace(status)
	if status != "disabled" && status != "active" {
		return nil, &ValidationError{Message: "状态只支持 disabled 或 active"}
	}
	var result *FamilyStatusResult
	var results []*PatchResult
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		parent, loadErr := s.loadFamilyPatchParent(ctx, tx, familyID, access)
		if loadErr != nil {
			return struct{}{}, loadErr
		}
		rows, queryErr := tx.QueryContext(ctx, s.bind(`SELECT id, status, config_revision
			FROM `+s.table("accounts")+`
			WHERE family_id = ? AND deleted_at IS NULL
			ORDER BY id ASC FOR UPDATE`), familyID)
		if queryErr != nil {
			return struct{}{}, queryErr
		}
		type memberRow struct {
			id             string
			status         string
			configRevision int64
		}
		members := []memberRow{}
		for rows.Next() {
			var member memberRow
			if scanErr := rows.Scan(&member.id, &member.status, &member.configRevision); scanErr != nil {
				rows.Close()
				return struct{}{}, scanErr
			}
			members = append(members, member)
		}
		rows.Close()
		if rowsErr := rows.Err(); rowsErr != nil {
			return struct{}{}, rowsErr
		}
		if len(members) == 0 {
			return struct{}{}, &ValidationError{Message: "父账户没有子账户，无法整族启停"}
		}
		changed, skipped := 0, 0
		for _, member := range members {
			if status == "disabled" && member.status == "disabled" {
				skipped++
				continue
			}
			if status == "active" && member.status != "disabled" {
				skipped++
				continue
			}
			value := status
			patched, patchErr := s.patchBody(ctx, tx, member.id, PatchInput{
				ExpectedConfigRevision: member.configRevision,
				Status:                 &value,
			}, access, false, false)
			if patchErr != nil {
				return struct{}{}, patchErr
			}
			if patched == nil {
				skipped++
				continue
			}
			changed++
			results = append(results, patched)
		}
		nextRevision := parent.configRevision + 1
		if _, updateErr := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
			SET config_revision = config_revision + 1, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL`), isoMillis(s.now()), familyID); updateErr != nil {
			return struct{}{}, updateErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		result = &FamilyStatusResult{
			FamilyID: familyID, Status: status, ChangedCount: changed,
			SkippedCount: skipped, ConfigRevision: nextRevision,
			ownerSystemAccountID: parent.systemAccountID, familyName: parent.name,
		}
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	for _, patched := range results {
		s.finishPatchPostCommit(ctx, patched)
	}
	return result, nil
}

// FamilyTrafficMigrationResult 是整族迁出汇总。MigratedCount 是成功处理的
// 子账户数；MigratedSessionCount 是运行时迁移器实际搬移的会话数。
type FamilyTrafficMigrationResult struct {
	FamilyID             string `json:"familyId"`
	MigratedCount        int    `json:"migratedCount"`
	SkippedCount         int    `json:"skippedCount"`
	MigratedSessionCount int    `json:"migratedSessionCount"`
	ConfigRevision       int64  `json:"configRevision"`
	members              []*TrafficMigrationResult
	migrated             []familyTrafficMigratedMember
	ownerSystemAccountID string
	familyName           string
}

// familyTrafficMigratedMember 记录事务内已改写源状态的子账户，提交后据此
// 重建响应摘要并执行运行时交接。
type familyTrafficMigratedMember struct {
	id       string
	preview  *TrafficMigrationResult
	cooldown string
}

// MigrateFamilyTraffic 对全部可调度子账户整族迁出：先做只读预检校验目标与
// 每个子账户的可见性，再在单个数据库事务内完成全部子账户源状态改写与父行
// 修订号推进；任一子账户写入失败整批回滚，绝不留下部分子账户已改写的中间态
// （父子账户设计 §13.5）。不可调度子账户跳过并计数；运行时会话交接与缓存失效
// 属于提交后副作用，与单账户迁移同口径。
func (s *Store) MigrateFamilyTraffic(ctx context.Context, access AccessScope, familyID string, input TrafficMigrationInput) (*FamilyTrafficMigrationResult, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	detail, err := s.GetFamilyDetail(ctx, access, familyID)
	if err != nil {
		return nil, err
	}
	// 目标必须是独立账户（父子账户设计 §13.5）；先于任何成员写入校验，避免
	// 迁移到半途才发现目标不合法。
	if targetFamilyID, familyErr := s.accountFamilyID(ctx, input.TargetAccountID); familyErr != nil {
		return nil, familyErr
	} else if targetFamilyID != "" {
		return nil, &trafficMigrationFailure{message: "目标账户必须是独立账户，不能是父子账户的子账户"}
	}
	members, err := s.ListFamilyMembers(ctx, access, familyID)
	if err != nil {
		return nil, err
	}
	// 只读预检：对每个可调度成员先走一遍 unchanged 迁移，校验目标可用性、
	// 同分组/同供应商与源可见性；任一失败在写入前返回，避免部分子账户已被
	// 改写后才暴露目标不合法。预检结果同时复用为 unchanged 模式的响应。
	previewInput := input
	previewInput.SourceStatus = trafficSourceUnchanged
	candidates := make([]ListItem, 0, len(members))
	previews := make(map[string]*TrafficMigrationResult, len(members))
	for _, member := range members {
		if member.Status != "active" || !member.EffectiveAvailability.Available {
			continue
		}
		preview, previewErr := s.MigrateTraffic(ctx, member.ID, previewInput, access)
		if previewErr != nil {
			return nil, previewErr
		}
		candidates = append(candidates, member)
		if preview != nil {
			previews[member.ID] = preview
		}
	}
	skippedBase := len(members) - len(candidates)

	sourceStatus := input.SourceStatus
	if sourceStatus == "" {
		sourceStatus = trafficSourceTemporaryUnavailable
	}
	if sourceStatus == trafficSourceUnchanged {
		// 只读模式不改写子账户源状态，只推进父修订号（与历史整族迁出同口径）。
		results := make([]*TrafficMigrationResult, 0, len(candidates))
		skipped := skippedBase
		for _, member := range candidates {
			preview := previews[member.ID]
			if preview == nil {
				skipped++
				continue
			}
			results = append(results, preview)
		}
		nextRevision, revisionErr := s.bumpFamilyConfigRevision(ctx, familyID)
		if revisionErr != nil {
			return nil, revisionErr
		}
		return &FamilyTrafficMigrationResult{
			FamilyID: familyID, MigratedCount: len(results), SkippedCount: skipped,
			ConfigRevision: nextRevision, members: results,
			ownerSystemAccountID: detail.OwnerSystemAccountID, familyName: detail.Name,
		}, nil
	}

	var result *FamilyTrafficMigrationResult
	_, err = retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		parent, loadErr := s.loadFamilyPatchParent(ctx, tx, familyID, access)
		if loadErr != nil {
			return struct{}{}, loadErr
		}
		ownerAccess := AccessScope{ViewerID: parent.systemAccountID}
		now := s.now()
		migrated := make([]familyTrafficMigratedMember, 0, len(candidates))
		skipped := skippedBase
		for _, member := range candidates {
			row, rowErr := s.trafficManagedRowQuery(ctx, tx, member.ID, ownerAccess)
			if rowErr != nil {
				return struct{}{}, rowErr
			}
			// 预检后成员被删除或移出本族：无可迁会话，按不可调度跳过。
			if row == nil || strings.TrimSpace(row.familyID.String) != familyID {
				skipped++
				continue
			}
			// 预检后并发变成不可调度同样按“不可调度跳过并计数”，不写入。
			if message, gateErr := s.trafficSourceBlockedMessage(ctx, tx, row.id, row.status, row.schedulable == 1); gateErr != nil {
				return struct{}{}, gateErr
			} else if message != "" {
				skipped++
				continue
			}
			exec, cooldown, updateErr := s.updateTrafficSourceStatus(ctx, tx, row, sourceStatus, now)
			if updateErr != nil {
				return struct{}{}, updateErr
			}
			if affected, _ := exec.RowsAffected(); affected != 1 {
				return struct{}{}, &trafficMigrationFailure{message: "子账户状态已变化，请刷新后重试"}
			}
			migrated = append(migrated, familyTrafficMigratedMember{
				id: row.id, preview: previews[row.id], cooldown: cooldown,
			})
		}
		nextRevision := parent.configRevision + 1
		if _, updateErr := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
			SET config_revision = config_revision + 1, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL`), isoMillis(s.now()), familyID); updateErr != nil {
			return struct{}{}, updateErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		result = &FamilyTrafficMigrationResult{
			FamilyID: familyID, MigratedCount: len(migrated), SkippedCount: skipped,
			ConfigRevision: nextRevision, migrated: migrated,
			ownerSystemAccountID: parent.systemAccountID, familyName: parent.name,
		}
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	// 提交后副作用：先失效每个已迁移子账户的网关运行态，再重建响应摘要。
	for _, item := range result.migrated {
		s.invalidateTrafficMigrationRuntime(item.id)
	}
	ownerAccess := AccessScope{ViewerID: result.ownerSystemAccountID}
	var targetSummary *ListItem
	var fallbackGroupID *string
	for _, item := range result.migrated {
		if item.preview == nil {
			continue
		}
		if targetSummary == nil {
			targetSummary = item.preview.TargetAccount
		}
		if fallbackGroupID == nil {
			fallbackGroupID = item.preview.GroupID
		}
	}
	if targetSummary == nil {
		targetSummary, err = s.findTrafficSummary(ctx, input.TargetAccountID, ownerAccess)
		if err != nil {
			return nil, err
		}
	}
	memberResults := make([]*TrafficMigrationResult, 0, len(result.migrated))
	for _, item := range result.migrated {
		sourceSummary, summaryErr := s.findTrafficSummary(ctx, item.id, ownerAccess)
		if summaryErr != nil {
			return nil, summaryErr
		}
		target := targetSummary
		if item.preview != nil && item.preview.TargetAccount != nil {
			target = item.preview.TargetAccount
		}
		if sourceSummary == nil || target == nil {
			result.MigratedCount--
			result.SkippedCount++
			continue
		}
		groupID := fallbackGroupID
		if item.preview != nil && item.preview.GroupID != nil {
			groupID = item.preview.GroupID
		}
		memberResult := &TrafficMigrationResult{
			SourceAccount: sourceSummary,
			TargetAccount: target,
			SourceStatus:  string(sourceStatus),
			GroupID:       groupID,
		}
		if item.cooldown != "" {
			cooldown := item.cooldown
			memberResult.SourceCooldownUntil = &cooldown
		}
		memberResults = append(memberResults, memberResult)
	}
	result.members = memberResults
	return result, nil
}

// bumpFamilyConfigRevision 推进父行修订号并返回新值（只读 unchanged 模式）。
func (s *Store) bumpFamilyConfigRevision(ctx context.Context, familyID string) (int64, error) {
	var next int64
	err := s.db.QueryRowContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
		SET config_revision = config_revision + 1, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL
		RETURNING config_revision`), isoMillis(s.now()), familyID).Scan(&next)
	if err != nil {
		return 0, err
	}
	return next, nil
}
