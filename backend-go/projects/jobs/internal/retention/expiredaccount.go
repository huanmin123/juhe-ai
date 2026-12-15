package retention

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// expiredDeletedAccountCleanupDbServiceTimeoutMs mirrors the Node constant.
const (
	ExpiredDeletedAccountDbServiceTimeout = 60 * time.Second
	// Schedule constants mirror the ops-worker registry entry for
	// expired-deleted-account-cleanup in background-jobs.ts.
	ExpiredDeletedAccountInterval     = 24 * time.Hour
	ExpiredDeletedAccountInitialDelay = 14 * time.Minute
	ExpiredDeletedAccountLeaseTTL     = 10 * time.Minute
)

// ExpiredDeletedAccountJob 仅清理账户敏感配置，不为删除账户投递历史数据清理任务。
type ExpiredDeletedAccountJob struct {
	DB     DbService
	Logger *slog.Logger
	// Timeout overrides ExpiredDeletedAccountDbServiceTimeout when non-zero.
	Timeout time.Duration
}

// Run wraps run with the shared failure log (Node try/catch: the catch logs
// and rethrows, including the missing-result guard error).
func (j *ExpiredDeletedAccountJob) Run(ctx context.Context) error {
	if err := j.run(ctx); err != nil {
		j.logger().Error("超过一个月的逻辑删除 AI 账户敏感数据清理失败",
			"event", "background_expired_deleted_account_cleanup_failed", "error", err)
		return err
	}
	return nil
}

func (j *ExpiredDeletedAccountJob) run(ctx context.Context) error {
	if j == nil || j.DB == nil {
		return errors.New("retention db service 未初始化")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	timeout := j.Timeout
	if timeout <= 0 {
		timeout = ExpiredDeletedAccountDbServiceTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	summary, err := j.DB.CleanupExpiredDeletedAccounts(runCtx)
	if err != nil {
		return err
	}
	if summary == nil {
		return errors.New("DB service 未返回逻辑删除 AI 账户清理结果")
	}
	if summary.Failed > 0 {
		j.logger().Error("逻辑删除 AI 账户敏感数据清理存在失败目标，已保留待重试",
			"event", "background_expired_deleted_account_cleanup_target_failed",
			"attempted", summary.Attempted,
			"failed", summary.Failed,
			"lastTargetError", summary.LastTargetError)
	}
	if summary.Attempted > 0 || summary.OrphanedAuthorizationInstances > 0 {
		j.logger().Info("逻辑删除 AI 账户敏感数据清理与孤儿授权实例扫尾完成",
			append([]any{"event", "background_expired_deleted_account_cleanup_completed"}, summary.Values()...)...)
	}
	return nil
}

func (j *ExpiredDeletedAccountJob) logger() *slog.Logger {
	if j.Logger != nil {
		return j.Logger
	}
	return slog.Default()
}

// Values 保持原有诊断字段，改用 redactedAccounts 报告实际清敏数。
func (s ExpiredDeletedAccountSummary) Values() []any {
	return []any{
		"cutoffDeletedAt", s.CutoffDeletedAt,
		"orphanedAuthorizationInstances", s.OrphanedAuthorizationInstances,
		"attempted", s.Attempted,
		"completed", s.Completed,
		"deferred", s.Deferred,
		"failed", s.Failed,
		"deletedRows", s.DeletedRows,
		"redactedAccounts", s.RedactedAccounts,
		"physicallyDeletedGroupBindings", s.PhysicallyDeletedGroupBindings,
	}
}
