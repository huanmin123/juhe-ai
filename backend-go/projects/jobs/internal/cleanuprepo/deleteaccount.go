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

// account-delete-cleanup.repository.ts 的过期逻辑删除物理清理移植
// （cleanupExpiredLogicallyDeletedAccounts / Async）。
//
// 边界（显式登记，不静默）：孤儿授权实例扫尾（orphan sweep）为 bulk 终态
// 语义；Node SQLite 同步臂的 per-grant 链（returnResourceAuthorizationGrant →
// syncUserGrantRuntime → refreshResourceAuthorizationEffectiveSource，含
// effective_source 落列与进程内缓存失效）不随迁——扫尾场景（资源账户已删/
// 已逻辑删）下终态等价（都到 revoked，对照 gateway internal/accounts/delete.go
// 注释），effective_source 等运行态列随 revoke 一并置空。物理清理主链逐函数移植。

// DeletedAccountPhysicalCleanupRetentionMonths 照 Node 常量（1 个月）。
const DeletedAccountPhysicalCleanupRetentionMonths = 1

// DeletedAccountPhysicalCleanupBatchSize 照 Node 常量。
const DeletedAccountPhysicalCleanupBatchSize = 20

// internalAccountReadAccessSystemAccountID 照 internalAccountReadAccess。
const internalAccountReadAccessSystemAccountID = "sys_admin"

// DeletedAccountStore 承载 business 库物理清理访问。
type DeletedAccountStore struct {
	Business *DB
	Dataset  *DB
	Stats    *DB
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

// CleanupExpired 照 cleanupExpiredLogicallyDeletedAccounts / Async。
func (s *DeletedAccountStore) CleanupExpired(ctx context.Context) (*retention.ExpiredDeletedAccountSummary, error) {
	// 清空上一轮失败诊断，摘要只反映本轮。
	s.LastTargetError = ""
	now := s.now()
	cutoff := now.UTC().AddDate(0, -DeletedAccountPhysicalCleanupRetentionMonths, 0)
	cutoffDeletedAt := ISOOf(cutoff)
	limit := DeletedAccountPhysicalCleanupBatchSize
	summary := &retention.ExpiredDeletedAccountSummary{CutoffDeletedAt: cutoffDeletedAt}

	// 孤儿授权实例扫尾：统一入口按方言分派（hasRelatedRecordData 同款分派
	// 模式），双模交付即生效。
	orphaned, err := s.orphanSweep(ctx, limit)
	if err != nil {
		return nil, err
	}
	summary.OrphanedAuthorizationInstances = int64(len(orphaned))

	candidates, err := s.listCandidates(ctx, cutoffDeletedAt, limit)
	if err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		summary.Attempted++
		target, err := s.buildTarget(ctx, candidate)
		if err != nil {
			summary.Failed++
			s.LastTargetError = fmt.Sprintf("buildTarget %s: %v", candidate.ID, err)
			continue
		}
		related, err := s.hasRelatedRecordData(ctx, target)
		if err != nil {
			summary.Failed++
			s.LastTargetError = fmt.Sprintf("hasRelatedRecordData %s: %v", candidate.ID, err)
			continue
		}
		if related {
			summary.Deferred++
			summary.RecordCleanupTargets = append(summary.RecordCleanupTargets, retention.ExpiredDeletedAccountTarget{
				AccountID:         candidate.ID,
				SystemAccountID:   candidate.SystemAccountID,
				RelatedAccountIDs: target.RelatedAccountIDs,
				AuthorizationIDs:  target.AuthorizationIDs,
				TeamScopeIDs:      target.TeamScopeIDs,
			})
			continue
		}
		deleted, err := s.physicallyDelete(ctx, candidate.ID, target)
		if err != nil {
			summary.Failed++
			s.LastTargetError = fmt.Sprintf("physicallyDelete %s: %v", candidate.ID, err)
			continue
		}
		summary.PhysicallyDeletedAccounts += deleted.Accounts
		summary.PhysicallyDeletedAuthorizations += deleted.Authorizations
		summary.PhysicallyDeletedGrants += deleted.Grants
		summary.PhysicallyDeletedGroupBindings += deleted.GroupBindings
		summary.Completed++
	}
	summary.DeletedRows = summary.PhysicallyDeletedAccounts + summary.PhysicallyDeletedAuthorizations +
		summary.PhysicallyDeletedGrants + summary.PhysicallyDeletedGroupBindings
	summary.LastTargetError = s.LastTargetError
	// 父子账户一期（设计 §8.2）：子账户物理清理完成后，删除已软删且不再有
	// 任何 accounts 行引用的父容器；异常空族/活子账户只告警，不静默删除。
	if err := s.cleanupDeletedAccountFamilies(ctx); err != nil {
		return nil, err
	}
	return summary, nil
}

// cleanupDeletedAccountFamilies 处理 account_families 的保留期清理：父容器
// 已软删且全部子账户（含其他关联实例行）已物理删除后，删除父容器行；父容器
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
		LIMIT ?`, s.table("account_families"), s.table("accounts"))), DeletedAccountPhysicalCleanupBatchSize)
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
		LIMIT ?`, s.table("account_families"), s.table("accounts"))), DeletedAccountPhysicalCleanupBatchSize)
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
	ID                                   string
	SystemAccountID                      string
	AuthorizationInstanceAuthorizationID string
	AuthorizationInstanceSourceAccountID string
	DeletedAt                            string
	UpdatedAt                            string
}

func (s *DeletedAccountStore) listCandidates(ctx context.Context, cutoffDeletedAt string, limit int) ([]candidateRow, error) {
	rootQuery := s.Business.Bind(fmt.Sprintf(`
      SELECT id, system_account_id, authorization_instance_authorization_id,
        authorization_instance_source_account_id, deleted_at, updated_at
      FROM %s
      WHERE deleted_at IS NOT NULL
        AND deleted_at <= ?
        AND authorization_instance_authorization_id IS NULL
      ORDER BY deleted_at ASC, updated_at ASC, id ASC
      LIMIT ?
	`, s.table("accounts")))
	rootRows, err := queryRows(ctx, s.Business, rootQuery, cutoffDeletedAt, limit)
	if err != nil {
		return nil, err
	}
	var output []candidateRow
	for _, row := range rootRows {
		output = append(output, candidateFromRow(row))
	}
	remaining := limit - len(output)
	if remaining <= 0 {
		return output, nil
	}
	instanceQuery := s.Business.Bind(fmt.Sprintf(`
      SELECT child.id, child.system_account_id, child.authorization_instance_authorization_id,
        child.authorization_instance_source_account_id, child.deleted_at, child.updated_at
      FROM %s child
      LEFT JOIN %s source_accounts ON source_accounts.id = child.authorization_instance_source_account_id
      WHERE child.deleted_at IS NOT NULL
        AND child.deleted_at <= ?
        AND child.authorization_instance_authorization_id IS NOT NULL
        AND (
          child.authorization_instance_source_account_id IS NULL
          OR source_accounts.id IS NULL
          OR source_accounts.deleted_at IS NULL
          OR source_accounts.deleted_at > ?
        )
      ORDER BY child.deleted_at ASC, child.updated_at ASC, child.id ASC
      LIMIT ?
	`, s.table("accounts"), s.table("accounts")))
	instanceRows, err := queryRows(ctx, s.Business, instanceQuery, cutoffDeletedAt, cutoffDeletedAt, remaining)
	if err != nil {
		return nil, err
	}
	for _, row := range instanceRows {
		output = append(output, candidateFromRow(row))
	}
	return output, nil
}

func candidateFromRow(row row) candidateRow {
	return candidateRow{
		ID:                                   textOf(row["id"]),
		SystemAccountID:                      textOf(row["system_account_id"]),
		AuthorizationInstanceAuthorizationID: textOf(row["authorization_instance_authorization_id"]),
		AuthorizationInstanceSourceAccountID: textOf(row["authorization_instance_source_account_id"]),
		DeletedAt:                            textOf(row["deleted_at"]),
		UpdatedAt:                            textOf(row["updated_at"]),
	}
}

type cleanupTarget struct {
	AccountID         string
	SystemAccountID   string
	RelatedAccountIDs []string
	AccountIDs        []string
	AuthorizationIDs  []string
	TeamScopeIDs      []string
	GrantIDs          []string
}

// buildTarget 照 buildExpiredDeletedAccountBusinessCleanupTarget / Async。
func (s *DeletedAccountStore) buildTarget(ctx context.Context, candidate candidateRow) (*cleanupTarget, error) {
	isAuthorizationInstance := candidate.AuthorizationInstanceAuthorizationID != ""
	var relatedRows []row
	var err error
	if !isAuthorizationInstance {
		relatedRows, err = queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
        SELECT id, authorization_instance_authorization_id
        FROM %s
        WHERE authorization_instance_source_account_id = ?
        ORDER BY created_at ASC, id ASC
		`, s.table("accounts"))), candidate.ID)
		if err != nil {
			return nil, err
		}
	}
	relatedAccountIDs := make([]string, 0, len(relatedRows))
	for _, relatedRow := range relatedRows {
		relatedAccountIDs = append(relatedAccountIDs, textOf(relatedRow["id"]))
	}
	relatedAccountIDs = uniqueNonEmpty(relatedAccountIDs)
	accountIDs := uniqueNonEmpty(append([]string{candidate.ID}, relatedAccountIDs...))
	authorizationInstanceIDsByAuthorizationID := map[string]string{}
	if candidate.AuthorizationInstanceAuthorizationID != "" {
		authorizationInstanceIDsByAuthorizationID[candidate.AuthorizationInstanceAuthorizationID] = candidate.ID
	}
	for _, relatedRow := range relatedRows {
		authorizationID := strings.TrimSpace(textOf(relatedRow["authorization_instance_authorization_id"]))
		accountID := strings.TrimSpace(textOf(relatedRow["id"]))
		if authorizationID != "" && accountID != "" {
			authorizationInstanceIDsByAuthorizationID[authorizationID] = accountID
		}
	}
	authorizationRows, err := s.loadAuthorizationRows(ctx, accountIDs, mapValues(authorizationInstanceIDsByAuthorizationID))
	if err != nil {
		return nil, err
	}
	loadedAuthorizationIDs := make([]string, 0, len(authorizationRows))
	authorizationResourceIDByID := map[string]string{}
	for _, authorizationRow := range authorizationRows {
		loadedAuthorizationIDs = append(loadedAuthorizationIDs, authorizationRow.ID)
		if authorizationRow.ResourceID != "" {
			authorizationResourceIDByID[authorizationRow.ID] = authorizationRow.ResourceID
		}
	}
	loadedAuthorizationIDs = uniqueNonEmpty(loadedAuthorizationIDs)
	activeAuthorizationIDs := map[string]bool{}
	if isAuthorizationInstance {
		activeAuthorizationIDs, err = s.loadActiveAuthorizationInstanceIDs(ctx, loadedAuthorizationIDs)
		if err != nil {
			return nil, err
		}
	}
	authorizationIDs := make([]string, 0, len(loadedAuthorizationIDs))
	for _, authorizationID := range loadedAuthorizationIDs {
		if !activeAuthorizationIDs[authorizationID] {
			authorizationIDs = append(authorizationIDs, authorizationID)
		}
	}
	teamScopeIDs, err := s.loadTeamScopeIDs(ctx, authorizationIDs, authorizationInstanceIDsByAuthorizationID, authorizationResourceIDByID, candidate.ID)
	if err != nil {
		return nil, err
	}
	var grantIDs []string
	if isAuthorizationInstance {
		grantIDs, err = s.loadAuthorizationInstanceGrantIDs(ctx, authorizationIDs)
	} else {
		grantIDs, err = s.loadSourceAccountGrantIDs(ctx, accountIDs)
	}
	if err != nil {
		return nil, err
	}
	return &cleanupTarget{
		AccountID:         candidate.ID,
		SystemAccountID:   candidate.SystemAccountID,
		RelatedAccountIDs: relatedAccountIDs,
		AccountIDs:        accountIDs,
		AuthorizationIDs:  authorizationIDs,
		TeamScopeIDs:      teamScopeIDs,
		GrantIDs:          grantIDs,
	}, nil
}

type authorizationRow struct {
	ID         string
	ResourceID string
	GranteeID  string
}

func (s *DeletedAccountStore) loadAuthorizationRows(ctx context.Context, accountIDs, authorizationInstanceAuthorizationIDs []string) ([]authorizationRow, error) {
	rowsByID := map[string]authorizationRow{}
	for _, chunk := range chunkValues(uniqueNonEmpty(accountIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT id, resource_id, grantee_system_account_id
      FROM %s
      WHERE resource_type = 'account'
        AND resource_id IN (%s)
		`, s.table("resource_authorizations"), s.Business.BindIn(len(chunk)))), stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if id := textOf(row["id"]); id != "" {
				rowsByID[id] = authorizationRow{ID: id, ResourceID: textOf(row["resource_id"]), GranteeID: textOf(row["grantee_system_account_id"])}
			}
		}
	}
	for _, chunk := range chunkValues(uniqueNonEmpty(authorizationInstanceAuthorizationIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT id, resource_id, grantee_system_account_id
      FROM %s
      WHERE id IN (%s)
		`, s.table("resource_authorizations"), s.Business.BindIn(len(chunk)))), stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if id := textOf(row["id"]); id != "" {
				rowsByID[id] = authorizationRow{ID: id, ResourceID: textOf(row["resource_id"]), GranteeID: textOf(row["grantee_system_account_id"])}
			}
		}
	}
	output := make([]authorizationRow, 0, len(rowsByID))
	for _, value := range rowsByID {
		output = append(output, value)
	}
	return output, nil
}

func mapValues(source map[string]string) []string {
	output := make([]string, 0, len(source))
	for key := range source {
		output = append(output, key)
	}
	return output
}

func (s *DeletedAccountStore) loadActiveAuthorizationInstanceIDs(ctx context.Context, authorizationIDs []string) (map[string]bool, error) {
	output := map[string]bool{}
	for _, chunk := range chunkValues(uniqueNonEmpty(authorizationIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT DISTINCT authorization_instance_authorization_id
      FROM %s
      WHERE authorization_instance_authorization_id IN (%s)
        AND deleted_at IS NULL
		`, s.table("accounts"), s.Business.BindIn(len(chunk)))), stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if id := strings.TrimSpace(textOf(row["authorization_instance_authorization_id"])); id != "" {
				output[id] = true
			}
		}
	}
	return output, nil
}

func (s *DeletedAccountStore) loadTeamScopeIDs(ctx context.Context, authorizationIDs []string, authorizationInstanceIDsByAuthorizationID map[string]string, authorizationResourceIDByID map[string]string, fallbackAccountID string) ([]string, error) {
	var teamScopeIDs []string
	for _, chunk := range chunkValues(uniqueNonEmpty(authorizationIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT authorization_id, source_team_id
      FROM %s
      WHERE authorization_id IN (%s)
        AND source_team_id IS NOT NULL
		`, s.table("resource_authorization_sources"), s.Business.BindIn(len(chunk)))), stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			authorizationID := strings.TrimSpace(textOf(row["authorization_id"]))
			teamID := strings.TrimSpace(textOf(row["source_team_id"]))
			if authorizationID == "" || teamID == "" {
				continue
			}
			accountID, ok := authorizationInstanceIDsByAuthorizationID[authorizationID]
			if !ok {
				accountID = authorizationResourceIDByID[authorizationID]
			}
			if accountID == "" {
				accountID = fallbackAccountID
			}
			teamScopeIDs = append(teamScopeIDs, accountID+":"+teamID)
		}
	}
	return uniqueNonEmpty(teamScopeIDs), nil
}

func (s *DeletedAccountStore) loadSourceAccountGrantIDs(ctx context.Context, accountIDs []string) ([]string, error) {
	var grantIDs []string
	for _, chunk := range chunkValues(uniqueNonEmpty(accountIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT id
      FROM %s
      WHERE resource_type = 'account'
        AND resource_id IN (%s)
		`, s.table("resource_authorization_grants"), s.Business.BindIn(len(chunk)))), stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			grantIDs = append(grantIDs, textOf(row["id"]))
		}
	}
	return uniqueNonEmpty(grantIDs), nil
}

func (s *DeletedAccountStore) loadAuthorizationInstanceGrantIDs(ctx context.Context, authorizationIDs []string) ([]string, error) {
	var grantIDs []string
	for _, chunk := range chunkValues(uniqueNonEmpty(authorizationIDs), 900) {
		// chunkValues 不产出空块，空块守卫已按 w13e 收尾授权删除。
		rows, err := queryRows(ctx, s.Business, s.Business.Bind(fmt.Sprintf(`
      SELECT DISTINCT grants.id
      FROM %s grants
      INNER JOIN %s authorizations
        ON authorizations.resource_type = grants.resource_type
        AND authorizations.resource_id = grants.resource_id
        AND authorizations.resource_owner_system_account_id = grants.resource_owner_system_account_id
        AND grants.grantee_type = 'system_account'
        AND grants.grantee_system_account_id = authorizations.grantee_system_account_id
      INNER JOIN %s sources
        ON sources.authorization_id = authorizations.id
        AND sources.source_type = 'manual'
      WHERE authorizations.id IN (%s)
		`, s.table("resource_authorization_grants"), s.table("resource_authorizations"),
			s.table("resource_authorization_sources"), s.Business.BindIn(len(chunk)))),
			stringSliceToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			grantIDs = append(grantIDs, textOf(row["id"]))
		}
	}
	return uniqueNonEmpty(grantIDs), nil
}

// physicallyDelete 照 physicallyDeleteExpiredDeletedAccountBusinessRows / Async。
func (s *DeletedAccountStore) physicallyDelete(ctx context.Context, rootAccountID string, target *cleanupTarget) (struct {
	Accounts       int64
	Authorizations int64
	Grants         int64
	GroupBindings  int64
}, error) {
	result := struct {
		Accounts       int64
		Authorizations int64
		Grants         int64
		GroupBindings  int64
	}{}
	accountIDs := uniqueNonEmpty(target.AccountIDs)
	var relatedAccountIDs []string
	for _, accountID := range accountIDs {
		if accountID != rootAccountID {
			relatedAccountIDs = append(relatedAccountIDs, accountID)
		}
	}
	authorizationIDs := uniqueNonEmpty(target.AuthorizationIDs)
	grantIDs := uniqueNonEmpty(target.GrantIDs)

	tx, err := s.Business.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()

	exec := func(query string, args ...any) (int64, error) {
		return execChangedQ(ctx, tx, s.Business.Bind(query), args...)
	}
	for _, chunk := range chunkValues(accountIDs, 900) {
		args := stringSliceToAny(chunk)
		affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE account_id IN (%s)`, s.table("group_accounts"), s.Business.BindIn(len(chunk))), args...)
		if err != nil {
			return result, err
		}
		result.GroupBindings += affected
		// 检查模型引用没有级联外键，必须先解除引用再删子表。
		if _, err = exec(fmt.Sprintf(`UPDATE %s SET health_check_supported_model_id = NULL WHERE id IN (%s)`, s.table("accounts"), s.Business.BindIn(len(chunk))), args...); err != nil {
			return result, err
		}
		// 入口映射先于支持模型（target_supported_model_id 无级联外键）；
		// 旧的模型映射表已退役，由入口映射表取代。
		for _, table := range []string{"account_entry_mappings", "account_supported_models", "account_tag_bindings"} {
			if _, err = exec(fmt.Sprintf(`DELETE FROM %s WHERE account_id IN (%s)`, s.table(table), s.Business.BindIn(len(chunk))), args...); err != nil {
				return result, err
			}
		}
		// API Key 运行态表（account_api_key_runtime_states）清理段已随账户
		// 多 key 退役删除（2026-12-10）：该表由 schema rev46 DROP，账户删除
		// 链不再显式清理。
	}
	for _, chunk := range chunkValues(authorizationIDs, 900) {
		args := stringSliceToAny(chunk)
		affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE account_authorization_id IN (%s)`, s.table("group_accounts"), s.Business.BindIn(len(chunk))), args...)
		if err != nil {
			return result, err
		}
		result.GroupBindings += affected
		if _, err = exec(fmt.Sprintf(`DELETE FROM %s WHERE authorization_id IN (%s)`, s.table("resource_authorization_sources"), s.Business.BindIn(len(chunk))), args...); err != nil {
			return result, err
		}
		if _, err = exec(fmt.Sprintf(
			`DELETE FROM %s WHERE scope_type IN ('account_authorization', 'group_authorization') AND scope_id IN (%s)`,
			s.table("request_quota_hourly_window_scope_bindings"), s.Business.BindIn(len(chunk))), args...); err != nil {
			return result, err
		}
	}
	for _, chunk := range chunkValues(grantIDs, 900) {
		args := stringSliceToAny(chunk)
		if _, err = exec(fmt.Sprintf(
			`DELETE FROM %s WHERE source_type = 'resource_authorization_grant' AND source_id IN (%s)`,
			s.table("request_quota_hourly_window_scope_bindings"), s.Business.BindIn(len(chunk))), args...); err != nil {
			return result, err
		}
		affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE id IN (%s)`, s.table("resource_authorization_grants"), s.Business.BindIn(len(chunk))), args...)
		if err != nil {
			return result, err
		}
		result.Grants += affected
	}
	for _, chunk := range chunkValues(relatedAccountIDs, 900) {
		affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE id IN (%s)`, s.table("accounts"), s.Business.BindIn(len(chunk))), stringSliceToAny(chunk)...)
		if err != nil {
			return result, err
		}
		result.Accounts += affected
	}
	affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE id = ?`, s.table("accounts")), rootAccountID)
	if err != nil {
		return result, err
	}
	result.Accounts += affected
	for _, chunk := range chunkValues(authorizationIDs, 900) {
		affected, err := exec(fmt.Sprintf(`DELETE FROM %s WHERE id IN (%s)`, s.table("resource_authorizations"), s.Business.BindIn(len(chunk))), stringSliceToAny(chunk)...)
		if err != nil {
			return result, err
		}
		result.Authorizations += affected
	}
	err = tx.Commit()
	return result, err
}

// orphanSweep 双方言统一入口（hasRelatedRecordData 同款分派模式）。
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
		`SELECT current_version FROM account_health_jobs_input_versions WHERE account_id = ?`), normalizedAccountID).Scan(&currentVersion)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	nextVersion := int64(1)
	if err == nil && currentVersion.Valid {
		nextVersion = currentVersion.Int64 + 1
	}
	if err == nil && currentVersion.Valid {
		if _, err := tx.ExecContext(ctx, db.Bind(
			`UPDATE account_health_jobs_input_versions SET current_version = ?, reserved_at = ? WHERE account_id = ?`),
			nextVersion, now, normalizedAccountID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, db.Bind(
			`INSERT INTO account_health_jobs_input_versions (account_id, current_version, reserved_at) VALUES (?, ?, ?)`),
			normalizedAccountID, nextVersion, now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, db.Bind(fmt.Sprintf(`
    INSERT INTO account_health_jobs_input_outbox (
      event_id, account_id, input_version, event_kind, reason,
      config_revision, dispatch_revision, status, available_at,
      created_at, updated_at
    ) VALUES (?, ?, ?, 'tombstone', 'account_deleted', ?, ?, 'pending', ?, ?, ?)
	`)), newEventID(), normalizedAccountID, nextVersion, configRevision, dispatchRevision, now, now, now)
	return err
}

func newEventID() string {
	return fmt.Sprintf("%s-%s", randomHex32()[:8], randomHex32())
}

func (s *DeletedAccountStore) hasRelatedRecordData(ctx context.Context, target *cleanupTarget) (bool, error) {
	return s.hasRelatedRecordDataPostgres(ctx, target)
}

// ISOOf 是 cleanuprepo 共享的 UTC 毫秒精度时间戳格式化（原定义在已退役的
// codexcontext.go，2026-11-07 codex-context 退役批迁入 deleteaccount.go）。
func ISOOf(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}
