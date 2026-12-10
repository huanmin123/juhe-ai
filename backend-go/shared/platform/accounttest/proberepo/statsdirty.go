package proberepo

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// 账户状态写入后的运行态版本栅栏与受影响账户展开辅助。
//
// 账户多 key 退役（2026-12-10）：原 key 级冷却复测（RecordKeySuccess/Failure）
// 的分组统计标脏链（markRuntimeStateChanged → group_account_stats_dirty，
// reason=account_api_key_runtime）随 account_api_key_runtime_states 表（schema
// rev46 DROP）与 `account-api-key-cooldown-retest` worker 整体退役；precheck
// 写 accounts.status 后的账户状态版本 bump（gateway 运行态重载信号）保留。

// bumpAccountStateVersions 在账户状态写入提交后按受影响账户递增共享序号；失败
// 只告警，gateway 按既有 60s/2min 窗口回退。
func (s *Store) bumpAccountStateVersions(ctx context.Context, accountIDs []string) {
	if s.stateVersion == nil || len(accountIDs) == 0 {
		return
	}
	bumpCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	for _, accountID := range normalizeDirtyAccountIds(accountIDs) {
		if err := s.stateVersion.BumpAccountState(bumpCtx, accountID); err != nil {
			slog.Warn("Key 运行态版本栅栏写入失败，gateway 按既有缓存窗口回退",
				"event", "account_state_version_bump_failed",
				"accountId", accountID, "error", err)
		}
	}
}

// affectedAccountIdsBySourceAccount 等价 accountIdsAffectedBySourceAccount(Async)：
// 来源账户 + 以其为授权实例源的全部账户（与 Node 一致不过滤 deleted_at）。
func (s *Store) affectedAccountIdsBySourceAccount(ctx context.Context, sourceAccountID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(fmt.Sprintf(`
    SELECT id FROM %s
    WHERE id = ? OR authorization_instance_source_account_id = ?
  `, s.table("accounts"))), sourceAccountID, sourceAccountID)
	if err != nil {
		return nil, fmt.Errorf("读取 key 运行态标脏受影响账户失败: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.String != "" {
			ids = append(ids, id.String)
		}
	}
	return ids, rows.Err()
}

// normalizeDirtyAccountIds 对齐 Node 调用侧的 trim + 去重 + 空值过滤。
func normalizeDirtyAccountIds(accountIds []string) []string {
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range accountIds {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		ids = append(ids, trimmed)
	}
	return ids
}
