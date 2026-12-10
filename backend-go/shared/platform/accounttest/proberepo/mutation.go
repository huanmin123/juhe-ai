package proberepo

import (
	"context"
	crand "crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

// 本文件移植 mark_account_precheck_temporary_unavailable（db-service-handlers 的
// precheckTemporaryUnavailableSkipReason 顺序 + markAccountTemporaryUnavailable
// 的 dispatch_revision/status 围栏写入）。
//
// 账户多 key 退役（2026-12-10）：原同文件承载的 key 级冷却复测写面
// （ListDueForProbe / claimProbeCandidates / RecordKeySuccess / RecordKeyFailure /
// DeferKeyProbe / ReleaseProbeClaim，读写 account_api_key_runtime_states）
// 随 `account-api-key-cooldown-retest` worker 与该表（schema rev46 DROP）整体
// 退役；账户级冷却复测由 J1 冷却恢复道承载，precheck 写面保留。

// 预检围栏写入按 Node markAccountTemporaryUnavailable 语义固定 3s 冷却锚点；
// 原 key 级复测退避常量（initialProbeBackoffSeconds/maxProbeBackoffSeconds）
// 随冷却复测退役删除。

// MarkPrecheckTemporaryUnavailable 实现 accountquality.PrecheckMutation。
func (s *Store) MarkPrecheckTemporaryUnavailable(ctx context.Context, input accountquality.PrecheckMutationInput) (accountquality.PrecheckMutationResult, error) {
	startedAtMS := int64(0)
	if text := strings.TrimSpace(input.PrecheckStartedAt); text != "" {
		parsed, err := instantMS(text)
		if err != nil {
			return skipped("invalid_precheck_fence"), nil
		}
		startedAtMS = parsed
	} else {
		return skipped("invalid_precheck_fence"), nil
	}
	if input.ExpectedDispatchRevision < 1 {
		return skipped("invalid_precheck_fence"), nil
	}
	state, err := s.loadPrecheckState(ctx, input.AccountID)
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	if state == nil {
		return skipped("account_missing"), nil
	}
	if state.status == "disabled" || state.status == "error" {
		return skipped("hard_unavailable"), nil
	}
	if state.dispatchRevision != input.ExpectedDispatchRevision {
		return skipped("stale_dispatch_revision"), nil
	}
	if state.status != input.ExpectedStatus {
		return skipped("stale_account_status"), nil
	}
	if state.lastHealthSuccessAt != "" {
		healthMS, err := instantMS(state.lastHealthSuccessAt)
		if err != nil {
			return skipped("invalid_runtime_state"), nil
		}
		if healthMS >= startedAtMS {
			return skipped("newer_health_success"), nil
		}
	}
	if state.updatedAt != "" {
		updatedMS, err := instantMS(state.updatedAt)
		if err != nil {
			return skipped("invalid_runtime_state"), nil
		}
		if updatedMS > startedAtMS && state.updatedAt != state.lastUsedAt {
			return skipped("stale_account_updated"), nil
		}
	}
	// 冷却恢复锚点（cooldown_until + 观察起点 + generation）与网关传输失败
	// 路径（markAccountCooldown）同构：temporary_unavailable 的恢复探测只认
	// 这组五元 fence，缺失会把账户永久隔离在 J1 候选之外（BUG-0282）。
	now := s.now()
	nowText := now.UTC().Format(rfc3339Milli)
	cooldownUntil := now.Add(3 * time.Second).UTC().Format(rfc3339Milli)
	generation := "cooldown:" + newUUIDv4()
	query := fmt.Sprintf(`
    UPDATE %s
    SET status = 'temporary_unavailable',
        schedulable = 1,
        last_error_code = 'precheck_temporary_unavailable',
        last_error_message = ?,
        last_error_trace_id = NULL,
        cooldown_until = ?,
        cooldown_retest_failure_count = 0,
        cooldown_retest_observation_started_at = ?,
        cooldown_retest_generation = ?,
        cooldown_retest_last_at = NULL,
        cooldown_retest_last_status_code = NULL,
        stream_failure_count = 0,
        stream_failure_window_started_at = NULL,
        dispatch_revision = dispatch_revision + 1,
        updated_at = ?
    WHERE id = ?
      AND deleted_at IS NULL
      AND dispatch_revision = ?
      AND status = ?
  `, s.table("accounts"))
	result, err := s.db.ExecContext(ctx, s.bind(query),
		input.Reason, cooldownUntil, nowText, generation, nowText,
		input.AccountID, input.ExpectedDispatchRevision, input.ExpectedStatus)
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return accountquality.PrecheckMutationResult{}, err
	}
	if changed > 0 {
		// 相邻 B4 缺口：precheck 写 accounts.status 后同样要触发 gateway
		// 重载；按来源 + 授权实例展开，失败只告警。
		affected, affectedErr := s.affectedAccountIdsBySourceAccount(ctx, input.AccountID)
		if affectedErr != nil {
			slog.Warn("precheck 状态版本栅栏受影响账户展开失败，仅 bump 源账户",
				"event", "precheck_state_version_affected_expand_failed",
				"accountId", input.AccountID, "error", affectedErr)
		}
		if affectedErr != nil || len(affected) == 0 {
			affected = []string{input.AccountID}
		}
		s.bumpAccountStateVersions(ctx, affected)
		return accountquality.PrecheckMutationResult{Updated: true}, nil
	}
	return skipped("stale_dispatch_revision"), nil
}

type precheckState struct {
	status              string
	dispatchRevision    int64
	lastHealthSuccessAt string
	updatedAt           string
	lastUsedAt          string
}

func (s *Store) loadPrecheckState(ctx context.Context, accountID string) (*precheckState, error) {
	query := fmt.Sprintf(`
    SELECT status, dispatch_revision, last_health_success_at, updated_at, last_used_at
    FROM %s WHERE id = ? AND deleted_at IS NULL LIMIT 1
  `, s.table("accounts"))
	var (
		status              sql.NullString
		dispatchRevision    sql.NullInt64
		lastHealthSuccessAt sql.NullString
		updatedAt           sql.NullString
		lastUsedAt          sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, s.bind(query), accountID).
		Scan(&status, &dispatchRevision, &lastHealthSuccessAt, &updatedAt, &lastUsedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &precheckState{
		status:              status.String,
		dispatchRevision:    dispatchRevision.Int64,
		lastHealthSuccessAt: lastHealthSuccessAt.String,
		updatedAt:           updatedAt.String,
		lastUsedAt:          lastUsedAt.String,
	}, nil
}

func skipped(reason string) accountquality.PrecheckMutationResult {
	return accountquality.PrecheckMutationResult{Updated: false, SkippedReason: reason}
}

func newUUIDv4() string {
	var bytes [16]byte
	if _, err := crand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16])
}
