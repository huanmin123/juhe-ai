package cleanuprepo

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/retention"
)

// 已删除账户在等待期后只清理业务库中的敏感内容和运行配置；账户、
// 授权归属及历史记录保留。孤儿授权实例仍按原规则先逻辑删除。

// DeletedAccountCleanupBatchSize 是单批及单轮成功清敏的上限。
const DeletedAccountCleanupBatchSize = 20

// internalAccountReadAccessSystemAccountID 照 internalAccountReadAccess。
const internalAccountReadAccessSystemAccountID = "sys_admin"

// DeletedAccountStore 承载 business 库已删除账户清敏访问。
type DeletedAccountStore struct {
	Business *DB
	// StateVersion 是账户运行态版本栅栏写入端口：孤儿账户逻辑删除提交后递增
	// 共享序号，gateway runtime 缓存下一次读重载，不必等 60s。nil 保持既有窗口。
	StateVersion AccountStateVersionBumper
	// LastTargetError 记录最近一个目标失败的诊断信息（组合根可上报）。
	LastTargetError string
	Now             func() time.Time
}

// AccountStateVersionBumper 是 jobs 状态版本栅栏的写入端口（B4）。
type AccountStateVersionBumper interface {
	BumpAccountState(ctx context.Context, accountID string) error
}

func (s *DeletedAccountStore) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// bumpAccountStateVersions 在逻辑删除事务提交后按账户递增共享状态序号；失败
// 只告警，gateway 按既有 60s 窗口回退。
func (s *DeletedAccountStore) bumpAccountStateVersions(ctx context.Context, accountIDs []string) {
	if s.StateVersion == nil || len(accountIDs) == 0 {
		return
	}
	bumpCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	for _, accountID := range uniqueNonEmpty(accountIDs) {
		if err := s.StateVersion.BumpAccountState(bumpCtx, accountID); err != nil {
			slog.Warn("账户运行态版本栅栏写入失败，gateway 按既有缓存窗口回退",
				"event", "account_state_version_bump_failed",
				"accountId", accountID, "error", err)
		}
	}
}

func (s *DeletedAccountStore) table(name string) string {
	return s.Business.Table("juhe_business", name)
}

// deletedAccountCutoff 将一天对应到上个月；上个月没有该日期时取月末，
// 避免 time.AddDate 把 3 月 31 日减一个月归一化到 3 月初而提前清理。
func deletedAccountCutoff(now time.Time) time.Time {
	now = now.UTC()
	lastOfPreviousMonth := time.Date(now.Year(), now.Month(), 0, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
	day := now.Day()
	if day > lastOfPreviousMonth.Day() {
		day = lastOfPreviousMonth.Day()
	}
	return time.Date(lastOfPreviousMonth.Year(), lastOfPreviousMonth.Month(), day,
		now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
}

// CleanupExpired 逐账户清理到期的软删数据，不修改历史明细或统计。
func (s *DeletedAccountStore) CleanupExpired(ctx context.Context) (*retention.ExpiredDeletedAccountSummary, error) {
	// 清空上一轮失败诊断，摘要只反映本轮。
	s.LastTargetError = ""
	now := s.now()
	cutoff := deletedAccountCutoff(now)
	cutoffDeletedAt := ISOOf(cutoff)
	limit := DeletedAccountCleanupBatchSize
	summary := &retention.ExpiredDeletedAccountSummary{CutoffDeletedAt: cutoffDeletedAt}

	// 孤儿实例先逻辑删除，再按自身删除时间进入等待期。
	orphaned, err := s.orphanSweep(ctx, limit)
	if err != nil {
		return nil, err
	}
	summary.OrphanedAuthorizationInstances = int64(len(orphaned))

	// 失败或并发跳过不能让同一批次永远占满候选。只在页已取满且有缺口时
	// 向后续页；复合游标与本轮去重共同防止失败账户被重复尝试。
	seen := make(map[string]struct{})
	var cursor *candidateRow
	for summary.Completed < int64(limit) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pageLimit := limit - int(summary.Completed)
		candidates, err := s.listCandidatesAfter(ctx, cutoffDeletedAt, pageLimit, cursor)
		if err != nil {
			return nil, err
		}
		if len(candidates) == 0 {
			break
		}
		shortfall := false
		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if _, tried := seen[candidate.ID]; tried {
				shortfall = true
				continue
			}
			seen[candidate.ID] = struct{}{}
			summary.Attempted++
			redacted, groupBindings, err := s.redactExpiredAccount(ctx, candidate.ID, cutoffDeletedAt, ISOOf(now))
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				summary.Failed++
				s.LastTargetError = fmt.Sprintf("redactExpiredAccount %s: %v", candidate.ID, err)
				shortfall = true
				continue
			}
			if !redacted {
				// 候选扫描后可能已被合法复活、改期或被其他执行者清理。
				shortfall = true
				continue
			}
			summary.RedactedAccounts++
			summary.PhysicallyDeletedGroupBindings += groupBindings
			summary.Completed++
		}
		if !shortfall || len(candidates) < pageLimit || summary.Completed >= int64(limit) {
			break
		}
		last := candidates[len(candidates)-1]
		cursor = &last
	}
	summary.DeletedRows = summary.PhysicallyDeletedGroupBindings
	summary.LastTargetError = s.LastTargetError
	// 已清敏子账户解除族绑定；仅删除已软删且不再被任何账户引用的父容器。
	if err := s.cleanupDeletedAccountFamilies(ctx); err != nil {
		return nil, err
	}
	return summary, nil
}

// cleanupDeletedAccountFamilies 处理 account_families 的保留期清理：父容器
// 已软删且没有子账户（含关联实例）引用时，删除父容器行；父容器
// 未软删却无子账户、或父已软删仍有未删除子账户时 fail-closed，仅告警。
func (s *DeletedAccountStore) cleanupDeletedAccountFamilies(ctx context.Context) error {
	if _, err := s.Business.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(`
		DELETE FROM %s families
		WHERE families.deleted_at IS NOT NULL
			AND NOT EXISTS (
				SELECT 1 FROM %s accounts WHERE accounts.family_id = families.id
			)`, s.table("account_families"), s.table("accounts")))); err != nil {
		return err
	}
	orphanRows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
		SELECT families.id
		FROM %s families
		WHERE families.deleted_at IS NULL
			AND NOT EXISTS (
				SELECT 1 FROM %s accounts WHERE accounts.family_id = families.id
			)
		ORDER BY families.id ASC
		LIMIT ?`, s.table("account_families"), s.table("accounts"))), DeletedAccountCleanupBatchSize)
	if err != nil {
		return err
	}
	for _, row := range orphanRows {
		slog.Warn("父账户没有子账户且未软删，保留期清理 fail-closed 不删除",
			"event", "account_family_empty_active", "familyId", textOf(row["id"]))
	}
	liveRows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
		SELECT families.id
		FROM %s families
		WHERE families.deleted_at IS NOT NULL
			AND EXISTS (
				SELECT 1 FROM %s accounts
				WHERE accounts.family_id = families.id AND accounts.deleted_at IS NULL
			)
		ORDER BY families.id ASC
		LIMIT ?`, s.table("account_families"), s.table("accounts"))), DeletedAccountCleanupBatchSize)
	if err != nil {
		return err
	}
	for _, row := range liveRows {
		slog.Warn("父账户已软删但仍有活子账户，保留期清理 fail-closed 不删除",
			"event", "account_family_deleted_with_live_members", "familyId", textOf(row["id"]))
	}
	return nil
}

type candidateRow struct {
	ID        string
	DeletedAt string
	UpdatedAt string
}

func (s *DeletedAccountStore) listCandidatesAfter(ctx context.Context, cutoffDeletedAt string, limit int, cursor *candidateRow) ([]candidateRow, error) {
	query := fmt.Sprintf(`
      SELECT id, deleted_at, updated_at
      FROM %s
      WHERE deleted_at IS NOT NULL
        AND deleted_at <= ?
        AND deleted_data_cleared_at IS NULL`, s.table("accounts"))
	args := []any{cutoffDeletedAt}
	if cursor != nil {
		query += ` AND (deleted_at, updated_at, id) > (?, ?, ?)`
		args = append(args, cursor.DeletedAt, cursor.UpdatedAt, cursor.ID)
	}
	query += `
      ORDER BY deleted_at ASC, updated_at ASC, id ASC
      LIMIT ?`
	args = append(args, limit)
	rows, err := queryRows(ctx, s.Business, s.Business.Bind(query), args...)
	if err != nil {
		return nil, err
	}
	output := make([]candidateRow, 0, len(rows))
	for _, row := range rows {
		output = append(output, candidateRow{
			ID: textOf(row["id"]), DeletedAt: textOf(row["deleted_at"]), UpdatedAt: textOf(row["updated_at"]),
		})
	}
	return output, nil
}

// redactExpiredAccount 只处理已锁定的单个账户；锁后的谓词同时阻止对
// 已复活、未到期和已经完成清敏的行写入。标记与子表变更同事务提交。
func (s *DeletedAccountStore) redactExpiredAccount(ctx context.Context, accountID, cutoffDeletedAt, clearedAt string) (bool, int64, error) {
	tx, err := s.Business.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var lockedID string
	err = tx.QueryRowContext(ctx, s.Business.Bind(fmt.Sprintf(`
      SELECT id FROM %s
      WHERE id = ? AND deleted_at IS NOT NULL AND deleted_at <= ?
        AND deleted_data_cleared_at IS NULL
      FOR UPDATE`, s.table("accounts"))), accountID, cutoffDeletedAt).Scan(&lockedID)
	if err == sql.ErrNoRows {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}

	// 非级联外键先解除；其余敏感字段和可调度配置同时复位。
	if _, err = tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(`
      UPDATE %s SET
        name = '账户已删除', credentials_encrypted = '', credential_mask = '',
        credential_fingerprint = NULL, proxy_profile_id = NULL, proxy_pool_id = NULL,
        status = 'disabled', schedulable = 0, concurrency_limit = 5000, rpm_limit = 0,
        priority = 0, super_priority_enabled = 0, fallback_enabled = 0,
        availability_schedule_json = NULL, availability_schedule_next_check_at = NULL,
        availability_schedule_gate = NULL, notes = NULL, account_expires_at = NULL,
        last_used_at = NULL, cooldown_until = NULL, last_error_code = NULL,
        last_error_message = NULL, last_error_trace_id = NULL,
        cooldown_retest_failure_count = 0, cooldown_retest_observation_started_at = NULL,
        cooldown_retest_generation = NULL, cooldown_retest_last_at = NULL,
        cooldown_retest_last_status_code = NULL, background_probe_enabled = 0,
        temporary_unavailable_continuous_probe_enabled = 0, expedited_recovery_enabled = 0,
        family_id = NULL, health_check_connection_id = NULL,
        health_check_supported_model_id = NULL, health_check_endpoint_mode = NULL,
        last_health_check_at = NULL, next_health_check_at = NULL, last_health_success_at = NULL,
        health_check_failure_count = 0, health_check_failure_started_at = NULL,
        last_health_check_status_code = NULL, last_health_check_error_code = NULL,
        last_health_check_error_message = NULL, last_health_check_trace_id = NULL,
        stream_failure_count = 0, stream_failure_window_started_at = NULL,
        balance_query_enabled = 0, balance_query_config_json = '{}',
        balance_query_next_refresh_at = NULL, deleted_data_cleared_at = ?, updated_at = ?
      WHERE id = ?`, s.table("accounts"))), clearedAt, clearedAt, lockedID); err != nil {
		return false, 0, err
	}

	// 手动测试的草稿可能另存账户凭据。只处理该账户的任务，保留终态；
	// 未结束任务取消后，执行者不会再提交使用旧草稿的结果。
	if _, err = tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(`
      UPDATE %s SET account_name = '账户已删除', draft_account_encrypted = NULL,
        status_message = NULL, result_json = NULL, error_message = NULL,
        status = CASE WHEN status IN ('queued', 'running') THEN 'canceled' ELSE status END,
        cancel_requested = CASE WHEN status IN ('queued', 'running') THEN TRUE ELSE cancel_requested END,
        finished_at = CASE WHEN status IN ('queued', 'running') THEN COALESCE(finished_at, ?::timestamptz) ELSE finished_at END,
        updated_at = ?::timestamptz
      WHERE account_id = ?`, s.table("account_test_tasks"))), clearedAt, clearedAt, lockedID); err != nil {
		return false, 0, err
	}

	groupBindings, err := execChangedQ(ctx, tx, s.Business.Bind(fmt.Sprintf(
		`DELETE FROM %s WHERE account_id = ?`, s.table("group_accounts"))), lockedID)
	if err != nil {
		return false, 0, err
	}
	// 入口映射先于支持模型和连接删除，连接端点由连接的级联外键清理。
	for _, table := range []string{
		"account_entry_mappings", "account_supported_models", "account_connections",
		"account_tag_bindings", "account_proxy_leases", "account_lock_states",
		"account_quality_enforcements", "model_quality_schedules", "account_circuit_outbox",
		"account_circuit_incidents", "account_list_availability_projections",
		"account_list_availability_runtime_overlays",
	} {
		if _, err = tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(
			`DELETE FROM %s WHERE account_id = ?`, s.table(table))), lockedID); err != nil {
			return false, 0, err
		}
	}
	// 保留健康输入的版本与投递屏障，避免复活时重用版本或丢失待投递的墓碑。
	if _, err = tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(
		`UPDATE %s SET last_error = NULL WHERE account_id = ?`, s.table("account_health_jobs_input_outbox"))), lockedID); err != nil {
		return false, 0, err
	}
	if err = tx.Commit(); err != nil {
		return false, 0, err
	}
	return true, groupBindings, nil
}

// orphanSweep 扫描并逻辑删除来源失效的授权实例。
func (s *DeletedAccountStore) orphanSweep(ctx context.Context, limit int) ([]string, error) {
	return s.orphanSweepPostgres(ctx, limit)
}

// scanOrphanAuthorizationInstanceRows 扫描孤儿授权实例账户行（双方言通用：
// LEFT JOIN 三段孤儿判定，仅 LIMIT ? 一个占位符）。命中条件：账户未逻辑删除
// 且持有实例授权，而授权行缺失 / 资源类型非 account / source 账户行缺失 /
// source 已逻辑删 / 资源账户行缺失 / 资源账户已逻辑删。
func (s *DeletedAccountStore) scanOrphanAuthorizationInstanceRows(ctx context.Context, limit int) ([]row, error) {
	return queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
    SELECT accounts.id, accounts.system_account_id,
      accounts.authorization_instance_authorization_id,
      accounts.authorization_instance_source_account_id,
      accounts.deleted_at,
      source_accounts.deleted_at AS source_deleted_at,
      resource_accounts.deleted_at AS resource_deleted_at
    FROM %s accounts
    LEFT JOIN %s ra ON ra.id = accounts.authorization_instance_authorization_id
    LEFT JOIN %s source_accounts ON source_accounts.id = accounts.authorization_instance_source_account_id
    LEFT JOIN %s resource_accounts ON resource_accounts.id = ra.resource_id
    WHERE accounts.deleted_at IS NULL
      AND accounts.authorization_instance_authorization_id IS NOT NULL
      AND (
        ra.id IS NULL
        OR ra.resource_type <> 'account'
        OR (accounts.authorization_instance_source_account_id IS NOT NULL AND source_accounts.id IS NULL)
        OR source_accounts.deleted_at IS NOT NULL
        OR resource_accounts.id IS NULL
        OR resource_accounts.deleted_at IS NOT NULL
      )
    ORDER BY accounts.updated_at ASC, accounts.id ASC
    LIMIT ?
	`, s.table("accounts"), s.table("resource_authorizations"), s.table("accounts"), s.table("accounts"))), limit)
}

// orphanSweepPostgres 照 logicallyDeleteOrphanedAuthorizationInstancesForDeletedSourcesAsync
// （PG bulk 语义：grants/sources/authorizations 批量 revoke + 逻辑删除实例账户 +
// tombstone outbox）。
func (s *DeletedAccountStore) orphanSweepPostgres(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.scanOrphanAuthorizationInstanceRows(ctx, limit)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []string{}, nil
	}
	actor := internalAccountReadAccessSystemAccountID
	fallbackDeletedAt := ISOOf(s.now())
	var deletedIDs []string
	for _, row := range rows {
		accountID := textOf(row["id"])
		authorizationID := textOf(row["authorization_instance_authorization_id"])
		tx, err := s.Business.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		if err := s.revokeAuthorizationInstancePostgres(ctx, tx, authorizationID, actor, fallbackDeletedAt); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		ids, err := s.logicallyDeleteAccountsTx(ctx, tx, []string{accountID}, actor, fallbackDeletedAt)
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		s.bumpAccountStateVersions(ctx, ids)
		deletedIDs = append(deletedIDs, ids...)
	}
	return uniqueNonEmpty(deletedIDs), nil
}

// revokeAuthorizationInstancePostgres 照 revokeAuthorizationInstanceForDeletedSourceAccountAsync。
func (s *DeletedAccountStore) revokeAuthorizationInstancePostgres(ctx context.Context, tx *sql.Tx, authorizationID, actor, deletedAt string) error {
	if authorizationID == "" {
		return nil
	}
	var resourceType sql.NullString
	var resourceID sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT resource_type, resource_id FROM juhe_business.resource_authorizations WHERE id = $1 LIMIT 1`, authorizationID).Scan(&resourceType, &resourceID)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && resourceType.String == "account" && resourceID.String != "" {
		if err := revokeAccountAuthorizationsPostgres(ctx, tx, resourceID.String, actor, deletedAt); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
    UPDATE juhe_business.resource_authorization_sources
    SET status = 'revoked',
        ended_at = COALESCE(ended_at, $1),
        ended_reason = COALESCE(ended_reason, 'account_deleted'),
        revoked_by = $2,
        revoked_at = $1,
        updated_at = $1
    WHERE authorization_id = $3
      AND status IN ('active', 'superseded')
	`, deletedAt, actor, authorizationID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
    UPDATE juhe_business.resource_authorizations
    SET status = 'revoked',
        effective_source_type = NULL,
        effective_source_team_id = NULL,
        revoked_by = COALESCE(revoked_by, $2),
        revoked_at = COALESCE(revoked_at, $1),
        revoked_reason = COALESCE(revoked_reason, 'account_deleted'),
        last_source_changed_at = $1,
        updated_at = $1
    WHERE id = $3
	`, deletedAt, actor, authorizationID)
	return err
}

// revokeAccountAuthorizationsPostgres 照 revokeAccountAuthorizationsForDeletedResourceAsync。
// 'returned' 排除谓词已随 revision 33 归还退役收敛（该状态不再写入，存量由
// 迁移归并为 paused）。
func revokeAccountAuthorizationsPostgres(ctx context.Context, tx *sql.Tx, accountID, actor, deletedAt string) error {
	rows, err := tx.QueryContext(ctx, `
    SELECT id FROM juhe_business.resource_authorizations
    WHERE resource_type = 'account' AND resource_id = $1
	`, accountID)
	if err != nil {
		return err
	}
	var authorizationIDs []string
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if id.String != "" {
			authorizationIDs = append(authorizationIDs, id.String)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if _, err := tx.ExecContext(ctx, `
    DELETE FROM juhe_business.request_quota_hourly_window_scope_bindings
    WHERE source_type = 'resource_authorization_grant'
      AND source_id IN (
        SELECT id FROM juhe_business.resource_authorization_grants
        WHERE resource_type = 'account' AND resource_id = $1
      )
	`, accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
    UPDATE juhe_business.resource_authorization_grants
    SET status = 'revoked',
        revoked_by = COALESCE(revoked_by, $2),
        revoked_at = COALESCE(revoked_at, $1),
        updated_at = $1
    WHERE resource_type = 'account'
      AND resource_id = $3
      AND status <> 'revoked'
	`, deletedAt, actor, accountID); err != nil {
		return err
	}
	if len(authorizationIDs) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
    UPDATE juhe_business.resource_authorization_sources
    SET status = 'revoked',
        ended_at = COALESCE(ended_at, $2),
        ended_reason = COALESCE(ended_reason, 'account_deleted'),
        revoked_by = $3,
        revoked_at = $2,
        updated_at = $2
    WHERE authorization_id = ANY($1::text[])
      AND status IN ('active', 'superseded')
	`, authorizationIDs, deletedAt, actor); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
    UPDATE juhe_business.resource_authorizations
    SET status = 'revoked',
        effective_source_type = NULL,
        effective_source_team_id = NULL,
        revoked_by = COALESCE(revoked_by, $3),
        revoked_at = COALESCE(revoked_at, $2),
        revoked_reason = COALESCE(revoked_reason, 'account_deleted'),
        last_source_changed_at = $2,
        updated_at = $2
    WHERE id = ANY($1::text[])
	`, authorizationIDs, deletedAt, actor)
	return err
}

func (s *DeletedAccountStore) logicallyDeleteAccountsTx(ctx context.Context, tx *sql.Tx, accountIDs []string, actor, deletedAt string) ([]string, error) {
	ids := uniqueNonEmpty(accountIDs)
	if len(ids) == 0 {
		return []string{}, nil
	}
	var deletedIDs []string
	for _, chunk := range chunkValues(ids, 900) {
		// BUG-0239：IN 列表必须用未编号的 `?` 序列（placeholderList）让外层
		// Bind 统一编号；BindIn 已产出 $n，SET 的 `?` 再经 Bind 会从 $1 重编
		// 并与 IN 列表撞号，pgx 按最大序号计参数即报
		// "mismatched param and argument count"。
		if _, err := tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(`
      UPDATE %s
      SET status = 'disabled',
          schedulable = 0,
          cooldown_until = NULL,
          deleted_at = ?,
          deleted_by = ?,
          updated_at = ?
      WHERE deleted_at IS NULL
        AND id IN (%s)
		`, s.table("accounts"), placeholderList(len(chunk)))),
			append([]any{deletedAt, actor, deletedAt}, stringSliceToAny(chunk)...)...); err != nil {
			return nil, err
		}
		// 同上（BUG-0239）：WHERE 前置 `?` 与 IN 列表必须由同一次 Bind 编号。
		rows, err := queryRows(ctx, tx, s.Business.Bind(fmt.Sprintf(
			`SELECT id FROM %s WHERE deleted_at = ? AND id IN (%s)`, s.table("accounts"), placeholderList(len(chunk)))),
			append([]any{deletedAt}, stringSliceToAny(chunk)...)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if id := textOf(row["id"]); id != "" {
				deletedIDs = append(deletedIDs, id)
			}
		}
	}
	if len(deletedIDs) > 0 {
		lockSuffix := " FOR UPDATE"
		// 同上（BUG-0239）：tombstone SELECT 的前置 `?` 与 IN 列表由同一次
		// Bind 编号；lockSuffix（FOR UPDATE）无占位符不受影响。
		// 供应商身份按目标列集判定：generic_http / 空 vendor 账户已退役（
		// revision 45 起 vendor_code 列已删，connection_driver_code NOT NULL）,
		// 这里只需按真实厂商连接驱动筛选健康投影；纯媒体
		// minimax 不参与 J1 对话健康投影，volcengine/qwen 的对话形态自本批起
		// 进入 J1，删除时必须同样写 tombstone。账户类型维度已随 revision 39
		// DROP（PLAN-20261130T030430596Z），不再按 type 过滤。
		tombstones, err := queryRows(ctx, tx, s.Business.Bind(fmt.Sprintf(`
	      SELECT id, config_revision, dispatch_revision
	      FROM %s
	      WHERE deleted_at = ?
	        AND id IN (%s)
	        AND connection_driver_code IN ('gpt', 'xai', 'anthropic', 'deepseek', 'glm', 'gemini', 'volcengine', 'qwen')
      ORDER BY id ASC%s
		`, s.table("accounts"), placeholderList(len(deletedIDs)), lockSuffix)),
			append([]any{deletedAt}, stringSliceToAny(deletedIDs)...)...)
		if err != nil {
			return nil, err
		}
		for _, tombstone := range tombstones {
			if err := enqueueTombstoneOutboxTx(ctx, tx, s.Business, textOf(tombstone["id"]),
				int64(numberOf(tombstone["config_revision"])), int64(numberOf(tombstone["dispatch_revision"])), deletedAt); err != nil {
				return nil, err
			}
		}
		for _, chunk := range chunkValues(deletedIDs, 900) {
			if _, err := tx.ExecContext(ctx, s.Business.Bind(fmt.Sprintf(
				`DELETE FROM %s WHERE account_id IN (%s)`, s.table("account_tag_bindings"), s.Business.BindIn(len(chunk)))),
				stringSliceToAny(chunk)...); err != nil {
				return nil, err
			}
		}
	}
	return deletedIDs, nil
}

// enqueueTombstoneOutboxTx 照 reserveAndEnqueueAccountHealthJobsInputInTransaction
// （kind='tombstone'，reason='account_deleted'）。
func enqueueTombstoneOutboxTx(ctx context.Context, tx *sql.Tx, db *DB, accountID string, configRevision, dispatchRevision int64, now string) error {
	normalizedAccountID := strings.TrimSpace(accountID)
	if normalizedAccountID == "" {
		return fmt.Errorf("J1 snapshot version 缺少 account ID")
	}
	var currentVersion sql.NullInt64
	err := tx.QueryRowContext(ctx, db.Bind(
		fmt.Sprintf(`SELECT current_version FROM %s WHERE account_id = ?`, db.Table("juhe_business", "account_health_jobs_input_versions"))), normalizedAccountID).Scan(&currentVersion)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	nextVersion := int64(1)
	if err == nil && currentVersion.Valid {
		nextVersion = currentVersion.Int64 + 1
	}
	if err == nil && currentVersion.Valid {
		if _, err := tx.ExecContext(ctx, db.Bind(
			fmt.Sprintf(`UPDATE %s SET current_version = ?, reserved_at = ? WHERE account_id = ?`, db.Table("juhe_business", "account_health_jobs_input_versions"))),
			nextVersion, now, normalizedAccountID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, db.Bind(
			fmt.Sprintf(`INSERT INTO %s (account_id, current_version, reserved_at) VALUES (?, ?, ?)`, db.Table("juhe_business", "account_health_jobs_input_versions"))),
			normalizedAccountID, nextVersion, now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, db.Bind(fmt.Sprintf(`
    INSERT INTO %s (
      event_id, account_id, input_version, event_kind, reason,
      config_revision, dispatch_revision, status, available_at,
      created_at, updated_at
    ) VALUES (?, ?, ?, 'tombstone', 'account_deleted', ?, ?, 'pending', ?, ?, ?)
	`, db.Table("juhe_business", "account_health_jobs_input_outbox"))), newEventID(), normalizedAccountID, nextVersion, configRevision, dispatchRevision, now, now, now)
	return err
}

func newEventID() string {
	return fmt.Sprintf("%s-%s", randomHex32()[:8], randomHex32())
}

// ISOOf 是 cleanuprepo 共享的 UTC 毫秒精度时间戳格式化（原定义在已退役的
// codexcontext.go，2026-11-07 codex-context 退役批迁入 deleteaccount.go）。
func ISOOf(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}
