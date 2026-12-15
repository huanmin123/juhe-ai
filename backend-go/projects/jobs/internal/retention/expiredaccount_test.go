package retention

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestExpiredDeletedAccountMissingResult(t *testing.T) {
	logger, buffer := newTestLogger()
	db := &fakeDbService{} // summary nil
	job := &ExpiredDeletedAccountJob{DB: db, Logger: logger}
	err := job.Run(context.Background())
	if err == nil || err.Error() != "DB service 未返回逻辑删除 AI 账户清理结果" {
		t.Fatalf("error = %v, want the missing-result message", err)
	}
	assertLogContains(t, buffer,
		"background_expired_deleted_account_cleanup_failed",
		"超过一个月的逻辑删除 AI 账户敏感数据清理失败",
	)
}

func TestExpiredDeletedAccountErrorPropagatesAndLogs(t *testing.T) {
	logger, buffer := newTestLogger()
	db := &fakeDbService{expiredErr: errors.New("business db down")}
	job := &ExpiredDeletedAccountJob{DB: db, Logger: logger}
	if err := job.Run(context.Background()); err == nil || err.Error() != "business db down" {
		t.Fatalf("error = %v, want business db down", err)
	}
	assertLogContains(t, buffer, "background_expired_deleted_account_cleanup_failed")
}

func TestExpiredDeletedAccountSummary(t *testing.T) {
	for _, tt := range []struct {
		name    string
		summary ExpiredDeletedAccountSummary
	}{
		{"redacted", ExpiredDeletedAccountSummary{Attempted: 2, Completed: 2, RedactedAccounts: 2}},
		{"empty", ExpiredDeletedAccountSummary{}},
		{"orphans", ExpiredDeletedAccountSummary{OrphanedAuthorizationInstances: 3}},
		{"failure", ExpiredDeletedAccountSummary{Attempted: 3, Completed: 1, Failed: 2, LastTargetError: "redact acc-9: boom"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logger, buffer := newTestLogger()
			job := &ExpiredDeletedAccountJob{DB: &fakeDbService{expiredSummary: &tt.summary}, Logger: logger}
			if err := job.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tt.summary.Attempted == 0 && tt.summary.OrphanedAuthorizationInstances == 0 {
				if buffer.Len() != 0 {
					t.Fatalf("无工作不应报告清理结果: %s", buffer.String())
				}
				return
			}
			assertLogContains(t, buffer, "background_expired_deleted_account_cleanup_completed", "敏感数据清理与孤儿授权实例扫尾完成")
			if tt.summary.RedactedAccounts > 0 {
				assertLogContains(t, buffer, `"redactedAccounts":2`)
			}
			if strings.Contains(buffer.String(), "recordCleanupTargets") || strings.Contains(buffer.String(), "physicallyDeletedAccounts") {
				t.Fatal("清敏任务不得再报告旧账户物理删除或明细清理")
			}
			if tt.summary.Failed > 0 {
				assertLogContains(t, buffer, "background_expired_deleted_account_cleanup_target_failed", "acc-9", `"level":"ERROR"`, `"failed":2`, `"attempted":3`)
			} else if strings.Contains(buffer.String(), "background_expired_deleted_account_cleanup_target_failed") {
				t.Fatalf("本轮无失败目标: %s", buffer.String())
			}
		})
	}
}
