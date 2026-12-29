package manualtestrepo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

type testHealthWriter func(context.Context, accounttest.HealthVerificationWriteback) (string, error)

func (f testHealthWriter) WriteHealthVerification(ctx context.Context, in accounttest.HealthVerificationWriteback) (string, error) {
	return f(ctx, in)
}

func TestFinalizeHealthVerificationAtomicPG(t *testing.T) {
	repo, db, _ := openTestRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, `ALTER TABLE juhe_business.account_test_tasks
		ADD COLUMN purpose text DEFAULT 'health_verification',
		ADD COLUMN config_revision bigint DEFAULT 7,
		ADD COLUMN health_writeback text;
		CREATE TABLE juhe_business.test_health (task_id text PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	claim := func(id string) accounttest.ManualTestTaskRecord {
		seedTask(t, db, id, "queued", 0, time.Now())
		task, err := repo.MarkRunning(ctx, id)
		if err != nil || task == nil || task.ExpectedConfigRevision != 7 || task.StartedAt == nil {
			t.Fatalf("claim: task=%v error=%v", task, err)
		}
		return *task
	}
	check := func(id, wantStatus, wantMarker string, wantFact bool) string {
		t.Helper()
		var status, marker, resultJSON string
		var fact bool
		err := db.QueryRowContext(ctx, `SELECT status, COALESCE(health_writeback, ''),
			COALESCE(result_json, ''),
			EXISTS (SELECT 1 FROM juhe_business.test_health WHERE task_id = $1)
			FROM juhe_business.account_test_tasks WHERE id = $1`, id).Scan(&status, &marker, &resultJSON, &fact)
		if err != nil || status != wantStatus || marker != wantMarker || fact != wantFact {
			t.Fatalf("%s: status=%s marker=%s result=%s fact=%t error=%v", id, status, marker, resultJSON, fact, err)
		}
		return resultJSON
	}
	success := accounttest.ManualTestTaskExecutorResult{
		Success:      true,
		HealthObserved: true,
		ResultJSON:   `{"accountId":"acc-1","message":"通过","traceId":"trace-health","statusCode":200,"durationMs":12}`,
	}
	var committed []string
	repo.verificationCommitted = func(ctx context.Context, next accounttest.HealthVerificationTransition) {
		committed = append(committed, next.TaskID)
	}
	write := func(ctx context.Context, in accounttest.HealthVerificationWriteback) (string, error) {
		if in.Tx == nil || !in.Success || !in.Observed || in.ExpectedConfigRevision != 7 {
			return "", errors.New("invalid writeback arguments")
		}
		in.StageTransition(accounttest.HealthVerificationTransition{TaskID: in.TaskID})
		_, err := in.Tx.ExecContext(ctx, `INSERT INTO juhe_business.test_health VALUES ($1)`, in.TaskID)
		return accounttest.HealthWritebackApplied, err
	}
	task := claim("atomic")
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- repo.FinalizeHealthVerification(ctx, task, success, testHealthWriter(func(ctx context.Context, in accounttest.HealthVerificationWriteback) (string, error) {
			outcome, err := write(ctx, in)
			close(entered)
			select {
			case <-release:
				return outcome, err
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}))
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("write skipped: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// This is a separate database connection, like the browser poll.
	check(task.ID, "running", "", false)
	if len(committed) != 0 {
		t.Fatal("transition published before task commit")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := check(task.ID, "success", "applied", true); got == "" {
		t.Fatal("成功健康任务必须保留安全诊断结果")
	}

	task = claim("rollback")
	injected := errors.New("writeback failed")
	err := repo.FinalizeHealthVerification(ctx, task, success, testHealthWriter(func(ctx context.Context, in accounttest.HealthVerificationWriteback) (string, error) {
		if _, err := write(ctx, in); err != nil {
			return "", err
		}
		return "", injected
	}))
	if !errors.Is(err, injected) {
		t.Fatalf("missing writeback error: %v", err)
	}
	check(task.ID, "running", "", false)
	if err := repo.FinalizeHealthVerification(ctx, task, accounttest.ManualTestTaskExecutorResult{Message: "writeback failed"}, nil); err != nil {
		t.Fatal(err)
	}
	check(task.ID, "failed", "skipped_unknown", false)

	task = claim("cancel")
	if _, err := db.ExecContext(ctx, `UPDATE juhe_business.account_test_tasks SET cancel_requested = true WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinalizeHealthVerification(ctx, task, success, testHealthWriter(write)); err != nil {
		t.Fatal(err)
	}
	if got := check(task.ID, "canceled", "skipped_canceled", false); got != "" {
		t.Fatalf("取消健康任务不得保留诊断结果: %s", got)
	}

	task = claim("reclaimed")
	if _, err := db.ExecContext(ctx, `UPDATE juhe_business.account_test_tasks SET started_at = started_at + interval '1 second' WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinalizeHealthVerification(ctx, task, success, testHealthWriter(write)); err != nil {
		t.Fatal(err)
	}
	check(task.ID, "running", "", false)
	if len(committed) != 1 || committed[0] != "atomic" {
		t.Fatalf("only committed verification may change runtime state: %v", committed)
	}
}
