package accounts

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Delete mirrors deleteAccountWithRelatedCleanupAsync (owner mode): the
// scope-checked account is soft deleted (status='disabled', schedulable=0,
// cooldown cleared, deleted_at/deleted_by stamped) together with its
// authorization instances and tag bindings. Authorization
// instances must go through the return flow instead. Before the soft delete
// the account's resource-authorization chain (grants, sources, authorizations
// and the quota scope bindings they produced) is revoked inside the same
// transaction (Node revokeAccountAuthorizationsForDeletedResource), and the
// health-input tombstone outbox rows (kind='tombstone',
// reason='account_deleted') are enqueued for the health-capable deleted
// accounts (Node logicallyDeleteAccounts →
// reserveAndEnqueueAccountHealthJobsInputInTransaction). Returns (false, nil)
// when the account is missing or outside the access scope.
func (s *Store) Delete(ctx context.Context, accountID string, access AccessScope) (bool, error) {
	outcome, err := s.DeleteAccount(ctx, accountID, access)
	if err != nil {
		return false, err
	}
	return outcome != nil && outcome.Deleted, nil
}

// DeleteOutcome 是普通账户删除的结果；最后一个小账户删除时会连带软删父容器。
type DeleteOutcome struct {
	Deleted           bool
	DeletedAccountIDs []string
	FamilyDeleted     bool
	FamilyID          string
}

// DeleteAccount 是 Delete 的带结果版本：除返回是否删除外，还告诉调用方
// 被删账户集合与最后成员删除时连带删除的父容器。
func (s *Store) DeleteAccount(ctx context.Context, accountID string, access AccessScope) (*DeleteOutcome, error) {
	ctx = ensureCtx(ctx)
	id := strings.TrimSpace(accountID)
	if id == "" {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	accountIDs, familyID, familyDeleted, err := s.softDeleteAccountInTx(ctx, tx, id, access)
	if err != nil {
		return nil, err
	}
	if len(accountIDs) == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.finishDeleteSideEffects(ctx, accountIDs)
	return &DeleteOutcome{
		Deleted: true, DeletedAccountIDs: accountIDs,
		FamilyDeleted: familyDeleted, FamilyID: familyID,
	}, nil
}

// softDeleteAccountInTx 在调用方事务内软删账户及其授权实例；若该账户是族内
// 最后一个活子账户，同事务软删父容器（设计 §5.3/§8.1）。返回空 accountIDs
// 表示账户不存在或越权。
func (s *Store) softDeleteAccountInTx(ctx context.Context, tx *sql.Tx, accountID string, access AccessScope) ([]string, string, bool, error) {
	scoped := access.ManageableID()
	scopeClause := ""
	args := []any{accountID}
	if scoped != "" {
		scopeClause = " AND accounts.system_account_id = ?"
		args = append(args, scoped)
	}
	var rowID, systemAccountID string
	var authorizationID sql.NullString
	var familyID sql.NullString
	err := tx.QueryRowContext(ctx, s.bind(`SELECT id, system_account_id, authorization_instance_authorization_id, family_id
		FROM `+s.table("accounts")+`
		WHERE id = ?
			AND deleted_at IS NULL`+scopeClause), args...).
		Scan(&rowID, &systemAccountID, &authorizationID, &familyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if authorizationID.Valid && authorizationID.String != "" {
		return nil, "", false, &ValidationError{Message: "授权账户请使用归还操作"}
	}
	// 父行先锁（与 DeleteFamily 的 global 顺序一致：父 → 子），再计数与判定
	// 最后成员。两个并发删除各自删掉一个子账户时，无锁会都看到对方未提交行
	// 仍存活而漏删父容器；父行 FOR UPDATE 把最后成员判定串行化。
	familyRowLocked := false
	if familyID.Valid && strings.TrimSpace(familyID.String) != "" {
		var lockedFamilyID string
		lockErr := tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_families")+`
			WHERE id = ? FOR UPDATE`), familyID.String).Scan(&lockedFamilyID)
		if lockErr != nil && !errors.Is(lockErr, sql.ErrNoRows) {
			return nil, "", false, lockErr
		}
		familyRowLocked = lockErr == nil
	}

	actor := access.ViewerID
	deletedAt := isoMillis(s.now())
	// Node deletes the resource-owner authorization chain first, inside the
	// same transaction (account-delete-cleanup.repository.ts:145-148).
	if err := s.revokeAccountAuthorizationsForDeletedResource(ctx, tx, rowID, actor, deletedAt); err != nil {
		return nil, "", false, err
	}
	instanceRows, err := tx.QueryContext(ctx, s.bind(`SELECT id
	FROM `+s.table("accounts")+`
	WHERE authorization_instance_source_account_id = ?
		AND deleted_at IS NULL
	ORDER BY created_at ASC, id ASC`), rowID)
	if err != nil {
		return nil, "", false, err
	}
	accountIDs := []string{rowID}
	for instanceRows.Next() {
		var instanceID string
		if err := instanceRows.Scan(&instanceID); err != nil {
			instanceRows.Close()
			return nil, "", false, err
		}
		accountIDs = append(accountIDs, instanceID)
	}
	instanceRows.Close()
	if err := instanceRows.Err(); err != nil {
		return nil, "", false, err
	}

	for _, account := range accountIDs {
		result, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+`
			SET status = 'disabled',
				schedulable = 0,
				cooldown_until = NULL,
				deleted_at = ?,
				deleted_by = ?,
				updated_at = ?
			WHERE deleted_at IS NULL AND id = ?`), deletedAt, actor, deletedAt, account)
		if err != nil {
			return nil, "", false, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			return nil, "", false, nil
		}
	}
	// Health-input tombstones ride the same transaction for the health-capable
	// providers/types (account-delete-cleanup.repository.ts:259-275).
	if err := s.enqueueDeletedAccountHealthTombstones(ctx, tx, accountIDs, deletedAt); err != nil {
		return nil, "", false, err
	}
	for _, account := range accountIDs {
		if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("account_tag_bindings")+` WHERE account_id = ?`), account); err != nil {
			return nil, "", false, err
		}
	}
	familyDeleted := false
	familyIDValue := ""
	if familyRowLocked {
		familyIDValue = familyID.String
		var remaining int
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.table("accounts")+`
			WHERE family_id = ? AND deleted_at IS NULL`), familyIDValue).Scan(&remaining); err != nil {
			return nil, "", false, err
		}
		if remaining == 0 {
			if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
				SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL`),
				deletedAt, deletedAt, familyIDValue); err != nil {
				return nil, "", false, err
			}
			familyDeleted = true
		}
	} else if familyID.Valid {
		// 父行已不存在或并发的整族删除已接管：仍返回族 ID 供调用方刷新，
		// 但不谎报本次删除了父容器。
		familyIDValue = familyID.String
	}
	return accountIDs, familyIDValue, familyDeleted, nil
}

func (s *Store) revokeAccountAuthorizationsForDeletedResource(ctx context.Context, tx *sql.Tx, accountID, actor, deletedAt string) error {
	var authorizationIDs []string
	authRows, err := tx.QueryContext(ctx, s.bind(`SELECT id
		FROM `+s.table("resource_authorizations")+`
		WHERE resource_type = 'account'
			AND resource_id = ?`), accountID)
	if err != nil {
		return err
	}
	for authRows.Next() {
		var authID string
		if err := authRows.Scan(&authID); err != nil {
			authRows.Close()
			return err
		}
		if strings.TrimSpace(authID) != "" {
			authorizationIDs = append(authorizationIDs, authID)
		}
	}
	authRows.Close()
	if err := authRows.Err(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, s.bind(`DELETE FROM `+s.table("request_quota_hourly_window_scope_bindings")+`
		WHERE source_type = 'resource_authorization_grant'
			AND source_id IN (
				SELECT id FROM `+s.table("resource_authorization_grants")+`
				WHERE resource_type = 'account' AND resource_id = ?
			)`), accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_grants")+`
		SET status = 'revoked',
			ended_at = COALESCE(ended_at, ?),
			ended_reason = COALESCE(ended_reason, 'account_deleted'),
						revoked_by = COALESCE(revoked_by, ?),
			revoked_at = COALESCE(revoked_at, ?),
			updated_at = ?
		WHERE resource_type = 'account'
			AND resource_id = ?
			AND status NOT IN ('revoked', 'declined', 'expired')`), deletedAt, actor, deletedAt, deletedAt, accountID); err != nil {
		return err
	}
	if len(authorizationIDs) == 0 {
		return nil
	}
	idsClause := strings.TrimRight(strings.Repeat("?, ", len(authorizationIDs)), ", ")
	authArgs := stringSliceToAny(authorizationIDs)
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorization_sources")+`
		SET status = 'revoked',
			ended_at = COALESCE(ended_at, ?),
			ended_reason = COALESCE(ended_reason, 'account_deleted'),
			revoked_by = ?,
			revoked_at = ?,
			updated_at = ?
		WHERE authorization_id IN (`+idsClause+`)
			AND status IN ('pending', 'active')`),
		append([]any{deletedAt, actor, deletedAt, deletedAt}, authArgs...)...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("resource_authorizations")+`
		SET status = 'revoked',
			effective_source_type = NULL,
			effective_source_team_id = NULL,
			revoked_by = COALESCE(revoked_by, ?),
			revoked_at = COALESCE(revoked_at, ?),
			revoked_reason = COALESCE(revoked_reason, 'account_deleted'),
			last_source_changed_at = ?,
			updated_at = ?
		WHERE id IN (`+idsClause+`)
			AND status NOT IN ('revoked','declined','expired')`),
		// 占位符恰 4 个（revoked_by/revoked_at/last_source_changed_at/updated_at）：
		// 此前实参多带一个 leading deletedAt 且 revoked_by 误绑 deletedAt，
		// 参数计数错位使任何持有授权行的资源账户删除整体 500（基线既有缺陷，
		// 随 revision 33 排除谓词收敛一并修复）。
		append([]any{actor, deletedAt, deletedAt, deletedAt}, authArgs...)...); err != nil {
		return err
	}
	// Terminal runtimes must not leave any schedulable binding behind.
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("group_accounts")+`
		SET enabled = 0, updated_at = ? WHERE account_authorization_id IN (`+idsClause+`) AND enabled = 1`),
		append([]any{deletedAt}, authArgs...)...); err != nil {
		return err
	}
	// group_authorization_settings 行不动（授权发送与领取设计 §3.2）：分组
	// 授权可见性只由 runtime 状态表达，settings 的 enabled 列已随 revision 31
	// 退役——遗留的 enabled 写入在目标 schema 下会因列缺失使账户删除整体
	// 回滚，随 revision 33 收敛删除。

	_, err = tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("accounts")+`
		SET status = 'disabled', schedulable = 0, updated_at = ?
		WHERE authorization_instance_authorization_id IN (`+idsClause+`) AND deleted_at IS NULL`),
		append([]any{deletedAt}, authArgs...)...)
	return err
}

// accountHealthTombstoneProviderCodes carries the health-capable
// connection-driver vocabulary of logicallyDeleteAccounts：健康能力按
// connection_driver_code IN 词表判定（vendor_code 列停写退役，CHECK 恒等换轨
// 零行为变化）；空驱动（generic_http 历史形态）与纯媒体厂商（minimax）不参与
// 对话健康投影，不再有独立连接器分支。volcengine/qwen 的对话形态自本批起进
// 入 J1，删除时必须同样写 tombstone。
var (
	accountHealthTombstoneProviderCodes = []string{"gpt", "xai", "anthropic", "deepseek", "glm", "gemini", "volcengine", "qwen"}
)

// enqueueDeletedAccountHealthTombstones mirrors the tombstone arm of
// logicallyDeleteAccounts(Async): for the just-deleted health-capable
// accounts, reserve the next health-input epoch and write the
// kind='tombstone', reason='account_deleted' outbox row in the caller's
// transaction, so the health projection consumes the version-fenced removal.
func (s *Store) enqueueDeletedAccountHealthTombstones(ctx context.Context, tx *sql.Tx, accountIDs []string, deletedAt string) error {
	idsClause := strings.TrimRight(strings.Repeat("?, ", len(accountIDs)), ", ")
	providerClause := strings.TrimRight(strings.Repeat("?, ", len(accountHealthTombstoneProviderCodes)), ", ")
	lockSuffix := " FOR UPDATE"
	args := []any{deletedAt}
	args = append(args, stringSliceToAny(accountIDs)...)
	args = append(args, stringSliceToAny(accountHealthTombstoneProviderCodes)...)
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id, config_revision, dispatch_revision
		FROM `+s.table("accounts")+`
		WHERE deleted_at = ?
			AND id IN (`+idsClause+`)
			-- B4 W2 健康能力判定随供应商解耦重述（设计 §1.1/§2.1/§8）：按
			-- connection_driver_code 词表判定（vendor_code 列停写退役，词表值集
			-- 不变）；provider_code 已停写，不得再作判定键；
			-- generic_http 退场后不再有空 vendor 通配臂。
			AND COALESCE(connection_driver_code, '') IN (`+providerClause+`)
			ORDER BY id ASC`+lockSuffix), args...)
	if err != nil {
		return err
	}
	type tombstoneRow struct {
		accountID        string
		configRevision   int64
		dispatchRevision int64
	}
	tombstones := []tombstoneRow{}
	for rows.Next() {
		var row tombstoneRow
		if err := rows.Scan(&row.accountID, &row.configRevision, &row.dispatchRevision); err != nil {
			rows.Close()
			return err
		}
		tombstones = append(tombstones, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, tombstone := range tombstones {
		if err := s.reserveAndEnqueueAccountHealthTombstone(ctx, tx, tombstone.accountID,
			tombstone.configRevision, tombstone.dispatchRevision, deletedAt); err != nil {
			return err
		}
	}
	return nil
}

// reserveAndEnqueueAccountHealthTombstone mirrors
// reserveAndEnqueueAccountHealthJobsInputInTransaction for the delete path:
// bump account_health_jobs_input_versions (or seed it at 1), then insert the
// pending tombstone intent keyed by the reserved version.
func (s *Store) reserveAndEnqueueAccountHealthTombstone(ctx context.Context, tx *sql.Tx, accountID string, configRevision, dispatchRevision int64, now string) error {
	normalized := strings.TrimSpace(accountID)
	if normalized == "" {
		return errors.New("J1 snapshot version 缺少 account ID")
	}
	var currentVersion sql.NullInt64
	err := tx.QueryRowContext(ctx, s.bind(`SELECT current_version FROM `+s.table("account_health_jobs_input_versions")+`
		WHERE account_id = ?`), normalized).Scan(&currentVersion)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	nextVersion := int64(1)
	if err == nil && currentVersion.Valid {
		nextVersion = currentVersion.Int64 + 1
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_health_jobs_input_versions")+`
			SET current_version = ?, reserved_at = ? WHERE account_id = ?`), nextVersion, now, normalized); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_health_jobs_input_versions")+`
			(account_id, current_version, reserved_at) VALUES (?, ?, ?)`), normalized, nextVersion, now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_health_jobs_input_outbox")+`
		(event_id, account_id, input_version, event_kind, reason,
		 config_revision, dispatch_revision, status, available_at,
		 created_at, updated_at)
		VALUES (?, ?, ?, 'tombstone', 'account_deleted', ?, ?, 'pending', ?, ?, ?)`),
		s.newI("acchev"), normalized, nextVersion, configRevision, dispatchRevision, now, now, now)
	return err
}
