package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// 预约已消费后才可续租。每个租期最多有两次刷新机会，进程退出后的
// 回收时间仍然不超过原有的 300 秒。到达事故死期后不再占用续租资源。
func (s *chainAccountLocks) startRetryLeaseRenewal(parent context.Context, row *chainAccountLockRow, leaseID string, validUntil, deadlineMs int64) func() {
	if parent.Err() != nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	ticker := time.NewTicker(chainAccountLockDispatchLeaseDurationMs * time.Millisecond / 3)
	go func() {
		defer safego.Recover("gateway.account_lock.retry_lease_renewal")
		defer cancel()
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := s.now()
			if ctx.Err() != nil || now.UnixMilli() >= validUntil {
				return
			}
			until := min(deadlineMs, now.UnixMilli()+chainAccountLockDispatchLeaseDurationMs)
			op, stop := context.WithTimeout(ctx, 5*time.Second)
			renewed, err := s.renewRetryLease(op, row, leaseID, now, until)
			stop()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("账户锁死重试续租失败", "accountId", row.accountID, "error", sanitizeDiagnosticText(err.Error()))
				continue
			}
			if !renewed || until == deadlineMs {
				return
			}
			validUntil = until
		}
	}()
	return cancel
}

func (s *chainAccountLocks) renewRetryLease(ctx context.Context, row *chainAccountLockRow, leaseID string, now time.Time, until int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_lock_states")+`
		SET lease_until_ms = ?, updated_at = ?
		WHERE account_id = ? AND enabled = 1 AND lock_state = 'ENGAGED' AND generation = ?
		  AND incident_id = ? AND lease_id = ? AND lease_until_ms > ? AND deadline_at = ?`),
		until, isoMillisOf(now), row.accountID, row.generation, row.incidentID.String, leaseID, now.UnixMilli(), row.deadlineAt.String)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}
