package statsagg

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/statsprefix"
)

// prefixCompletenessBatchSize 是启动完整性检查的单批上限。它是变量而非常量，
// 仅为测试能缩小批次验证“循环修到零缺行”的收敛路径；生产值固定 2000。
var prefixCompletenessBatchSize = 2000

// PrefixRefreshResult 是 usage-scope-prefix-refresh 单轮运行结果。
type PrefixRefreshResult struct {
	Today             string `json:"today"`
	Scopes            int    `json:"scopes"`
	Rows              int    `json:"rows"`
	DirtyRemaining    int64  `json:"dirtyRemaining"`
	DirtyDeferred     int64  `json:"dirtyDeferred"`
	DirtyOldest       string `json:"dirtyOldest,omitempty"`
	DirtyLagDays      int    `json:"dirtyLagDays"`
	DurationMs        int64  `json:"durationMs"`
	FullRebuilds      int    `json:"fullRebuilds"`
	IncompleteScopes  int    `json:"incompleteScopes"`
	MissingAnchors    int    `json:"missingAnchors"`
	VerifyDriftScopes int    `json:"verifyDriftScopes"`
	Verified          bool   `json:"verified"`
	FinishedAtUnix    int64  `json:"finishedAtUnix"`
}

// RefreshUsageScopePrefix 执行滚动累计前缀刷新：启动完整性检查、今日
// carry-forward、脏范围分批增量、窗口清理。任务本身不带 watermark skip，
// 因为前缀表的 updated_at 每轮都会变化，且脏表是唯一权威增量来源。
func (w *WindowRefresher) RefreshUsageScopePrefix(ctx context.Context, batchLimit int) (PrefixRefreshResult, error) {
	result := PrefixRefreshResult{}
	startedAt := w.now()
	timezone, err := w.Clock.StatsTimezone(ctx)
	if err != nil {
		return result, err
	}
	now := w.now()
	todayKey := dateKey(now, timezone)
	updatedAt := FormatRFC3339Millis(now)
	result.Today = todayKey
	store := statsprefix.NewStore(w.DB)
	if batchLimit <= 0 {
		batchLimit = 500
	}

	// carry-forward 必须先于完整性检查：昨日行存在时直接复制今日行，
	// 避免每个 scope 在跨日后都被判为“缺今日行”而做一次 35 行全量重建。
	if _, err := store.RollForward(ctx, todayKey, updatedAt); err != nil {
		return result, err
	}

	startupCompletenessCheck := !w.prefixCompletenessChecked
	if startupCompletenessCheck {
		// 停机跨多个午夜或首次上线时可能同时有几千个 scope 缺行；必须循环
		// 修到没有 incomplete 为止，不能只修一批就把 latch 置为已完成，否则
		// 剩余 scope 会被读面的 INNER JOIN 永久排除且只能重启进程再修。
		for {
			incomplete, err := store.ListIncompleteScopes(ctx, todayKey, prefixCompletenessBatchSize)
			if err != nil {
				return result, err
			}
			result.IncompleteScopes += len(incomplete)
			if len(incomplete) == 0 {
				break
			}
			for _, scope := range incomplete {
				written, err := store.FullRebuildScope(ctx, scope.Scope, todayKey, updatedAt)
				if err != nil {
					return result, fmt.Errorf("prefix 完整性重建 %s/%s/%s: %w", scope.SystemAccountID, scope.ScopeType, scope.ScopeID, err)
				}
				result.Scopes++
				result.Rows += written
				result.FullRebuilds++
			}
			if len(incomplete) < prefixCompletenessBatchSize {
				break
			}
		}
		w.prefixCompletenessChecked = true
	}

	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		tx, err := w.DB.BeginTx(ctx, nil)
		if err != nil {
			return result, err
		}
		txStore := *store
		txStore.DB = tx
		dirty, err := txStore.ClaimDirty(ctx, todayKey, batchLimit)
		if err != nil {
			_ = tx.Rollback()
			return result, err
		}
		if len(dirty) == 0 {
			_ = tx.Rollback()
			break
		}
		toDelete := make([]statsprefix.DirtyScope, 0, len(dirty))
		for _, item := range dirty {
			refreshed, err := txStore.RefreshScope(ctx, item.Scope, item.MinChangedDate, todayKey, updatedAt)
			if err != nil {
				_ = tx.Rollback()
				return result, fmt.Errorf("prefix 刷新 %s/%s/%s: %w", item.SystemAccountID, item.ScopeType, item.ScopeID, err)
			}
			result.Scopes++
			result.Rows += refreshed.Rows
			if refreshed.FullRebuild {
				result.FullRebuilds++
			}
			// 同一 scope 可能同时有今日与未来日期的日桶；min_changed_date 只
			// 记录最早日期，刷新到今日后不能直接删脏行，否则未来日期到达时
			// 少了这条增量。把脏标记推迟到下一个未来日桶，等该日成为今日
			// 再按锚点并入。
			nextDate, hasFuture, err := txStore.NextDailyDateAfter(ctx, item.Scope, todayKey)
			if err != nil {
				_ = tx.Rollback()
				return result, fmt.Errorf("prefix 查找未来日桶 %s/%s/%s: %w", item.SystemAccountID, item.ScopeType, item.ScopeID, err)
			}
			if hasFuture {
				deferred, err := txStore.DeferDirty(ctx, item, nextDate, updatedAt)
				if err != nil {
					_ = tx.Rollback()
					return result, fmt.Errorf("prefix 推迟脏标记 %s/%s/%s: %w", item.SystemAccountID, item.ScopeType, item.ScopeID, err)
				}
				if !deferred {
					_ = tx.Rollback()
					return result, fmt.Errorf("prefix 推迟脏标记未命中 generation CAS %s/%s/%s", item.SystemAccountID, item.ScopeType, item.ScopeID)
				}
				continue
			}
			toDelete = append(toDelete, item)
		}
		if err := txStore.DeleteDirty(ctx, toDelete); err != nil {
			_ = tx.Rollback()
			return result, err
		}
		if err := tx.Commit(); err != nil {
			return result, err
		}
		if len(dirty) < batchLimit {
			break
		}
	}

	if _, err := store.Prune(ctx, todayKey); err != nil {
		return result, err
	}
	if startupCompletenessCheck {
		// 启动/重建后做一次全窗口完整性 + 日增量对拍；缺行或值漂移在本轮
		// 已由脏范围/完整性循环修复，这里暴露剩余缺口供告警。
		verification, err := store.Verify(ctx, todayKey)
		if err != nil {
			return result, err
		}
		result.MissingAnchors = verification.MissingAnchors
		result.VerifyDriftScopes = verification.DriftScopes
		result.Verified = true
		if verification.MissingAnchors > 0 || verification.DriftScopes > 0 {
			slog.Warn("统计前缀完整性校验存在缺口",
				"missingAnchors", verification.MissingAnchors,
				"driftScopes", verification.DriftScopes,
				"activeScopes", verification.ActiveScopes,
				"prefixScopes", verification.PrefixScopes)
		}
	}
	remaining, err := store.CountDirtyDue(ctx, todayKey)
	if err != nil {
		return result, err
	}
	result.DirtyRemaining = remaining
	deferred, err := store.CountDirtyDeferred(ctx, todayKey)
	if err != nil {
		return result, err
	}
	result.DirtyDeferred = deferred
	oldest, err := store.OldestDueDirtyDate(ctx, todayKey)
	if err != nil {
		return result, err
	}
	result.DirtyOldest = oldest
	if oldest != "" {
		oldestTime, parseErr := time.Parse("2006-01-02", oldest)
		todayTime, todayErr := time.Parse("2006-01-02", todayKey)
		if parseErr == nil && todayErr == nil && todayTime.After(oldestTime) {
			result.DirtyLagDays = int(todayTime.Sub(oldestTime).Hours() / 24)
		}
	}
	finishedAt := w.now()
	result.DurationMs = finishedAt.Sub(startedAt).Milliseconds()
	result.FinishedAtUnix = finishedAt.Unix()
	return result, nil
}
