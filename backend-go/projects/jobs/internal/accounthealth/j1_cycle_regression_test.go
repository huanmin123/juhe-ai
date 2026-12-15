package accounthealth

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

type j1EmptyConnector struct{ onQuery func(string) }

func (c j1EmptyConnector) Connect(context.Context) (driver.Conn, error) {
	return j1EmptyConn{c.onQuery}, nil
}
func (c j1EmptyConnector) Driver() driver.Driver { return j1EmptyDriver{} }

type j1EmptyDriver struct{}

func (j1EmptyDriver) Open(string) (driver.Conn, error) { return j1EmptyConn{}, nil }

type j1EmptyConn struct{ onQuery func(string) }

func (j1EmptyConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected prepare") }
func (j1EmptyConn) Close() error                        { return nil }
func (j1EmptyConn) Begin() (driver.Tx, error)           { return nil, errors.New("unexpected transaction") }
func (c j1EmptyConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.onQuery != nil {
		c.onQuery(q)
	}
	return j1EmptyRows{}, nil
}

type j1EmptyRows struct{}

func (j1EmptyRows) Columns() []string         { return []string{"empty"} }
func (j1EmptyRows) Close() error              { return nil }
func (j1EmptyRows) Next([]driver.Value) error { return io.EOF }

func j1ValidInput(id string, now time.Time) exactkeyprobe.Input {
	return exactkeyprobe.Input{
		AccountID: id, InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1,
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		Eligibility: exactkeyprobe.Eligibility{AccountStatus: "active", Schedulable: true, BoundGroup: true, AuthorizationEligible: true},
		Schedule:    exactkeyprobe.Schedule{HealthIntervalMS: 60000, FailureThreshold: 3, FailureRetryMS: 3000},
	}
}

func TestJ1ScheduledBudgetStartsAfterQueueAndKeepsDueKey(t *testing.T) {
	scan := time.Now().UTC()
	current := scan.Add(3 * time.Minute) // 已超过扫描时刻的 95s，但 input 仍有效。
	db := sql.OpenDB(j1EmptyConnector{})
	defer db.Close()
	runner := NewRunner(Config{Now: func() time.Time { return current }, ProbeTimeout: 95 * time.Second}, &Store{db: db}, nil)
	input := j1ValidInput("queued", scan)
	task, err := runner.prepareScheduledInput(context.Background(), OwnerLease{}, input, scan)
	if err != nil || !task.ready {
		t.Fatalf("prepare: ready=%v err=%v", task.ready, err)
	}
	if task.outcome.ErrorCode != "account_credential_missing" {
		t.Fatalf("排队不应消耗预算，结果=%s", task.outcome.ErrorCode)
	}
	if want := scheduledRequestID(input, "health", input.IssuedAt); task.outcome.RequestID != want {
		t.Fatalf("due 幂等键改变: %s != %s", task.outcome.RequestID, want)
	}
}

type j1OrderReader struct {
	inputs []exactkeyprobe.Input
	seen   []string
}

func (r *j1OrderReader) LoadDue(context.Context, int) ([]exactkeyprobe.Input, error) {
	return r.inputs, nil
}
func (*j1OrderReader) LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error) {
	return nil, nil
}
func (r *j1OrderReader) LoadAccountConfigRevision(_ context.Context, id string) (accountFreshnessFacts, bool, error) {
	r.seen = append(r.seen, id)
	return accountFreshnessFacts{ConfigRevision: 1, BackgroundProbeEnabled: false}, true, nil
}
func TestJ1CyclePreservesReaderPriority(t *testing.T) {
	now := time.Now().UTC()
	reader := &j1OrderReader{inputs: []exactkeyprobe.Input{j1ValidInput("z-pending", now), j1ValidInput("y-expedited", now), j1ValidInput("a-normal", now)}}
	runner := NewRunner(Config{Now: func() time.Time { return now }, IOConcurrency: 1, DBConcurrency: 1}, nil, nil)
	runner.directInputReader, runner.inputFreshness = reader, reader
	if err := runner.runCycle(context.Background(), OwnerLease{}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"z-pending", "y-expedited", "a-normal"}; !reflect.DeepEqual(reader.seen, want) {
		t.Fatalf("dispatch order = %v, want %v", reader.seen, want)
	}
}

type j1RowBoundary struct{ errs map[string]error }

func (b j1RowBoundary) CurrentProbeInput(_ context.Context, id string) (int64, int64, int64, bool, error) {
	return 0, 0, 0, false, b.errs[id]
}

type j1RowStore struct {
	rows        []ProbeOutboxRow
	mu          sync.Mutex
	completed   []string
	claimErr    error
	completeErr map[string]error
}

func (s *j1RowStore) ClaimPendingProbeRequests(context.Context, int, time.Time) ([]ProbeOutboxRow, error) {
	return s.rows, s.claimErr
}
func (s *j1RowStore) CompleteProbeRequest(_ context.Context, id string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.completeErr[id]; err != nil {
		return false, err
	}
	s.completed = append(s.completed, id)
	return true, nil
}
func TestJ1OutboxRowFailureDoesNotBlockScheduledAndPreservesError(t *testing.T) {
	now := time.Now().UTC()
	rowErr := errors.New("boundary row failure")
	store := &j1RowStore{rows: []ProbeOutboxRow{{RequestID: "bad", AccountID: "bad", Reason: "failure"}, {RequestID: "good", AccountID: "good", Reason: "failure"}}}
	reader := &j1OrderReader{inputs: []exactkeyprobe.Input{j1ValidInput("scheduled", now)}}
	var logs bytes.Buffer
	runner := NewRunner(Config{Now: func() time.Time { return now }, IOConcurrency: 1, DBConcurrency: 1}, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	runner.directInputReader, runner.inputFreshness = reader, reader
	runner.SetProbeRequestDrain(&ProbeRequestDrain{Store: store, Boundary: j1RowBoundary{errs: map[string]error{"bad": rowErr}}})
	if err := runner.runCycle(context.Background(), OwnerLease{}); !errors.Is(err, rowErr) {
		t.Fatalf("原始行错误丢失: %v", err)
	}
	if !reflect.DeepEqual(reader.seen, []string{"scheduled"}) {
		t.Fatalf("定时巡检被阻断: %v", reader.seen)
	}
	if !reflect.DeepEqual(store.completed, []string{"good"}) {
		t.Fatalf("失败行应保留 pending: %v", store.completed)
	}
	if !strings.Contains(logs.String(), rowErr.Error()) {
		t.Fatalf("缺少原始错误日志: %s", logs.String())
	}
}
func TestJ1OutboxFatalOverridesEarlierRowFailure(t *testing.T) {
	for _, concurrency := range []int{1, 2} {
		t.Run(string(rune('0'+concurrency)), func(t *testing.T) {
			now := time.Now().UTC()
			store := &j1RowStore{rows: []ProbeOutboxRow{{RequestID: "bad", AccountID: "bad", Reason: "failure"}, {RequestID: "lost", AccountID: "lost", Reason: "failure"}}}
			reader := &j1OrderReader{inputs: []exactkeyprobe.Input{j1ValidInput("scheduled", now)}}
			runner := NewRunner(Config{Now: func() time.Time { return now }, IOConcurrency: 1, DBConcurrency: 1}, nil, nil)
			runner.directInputReader, runner.inputFreshness = reader, reader
			runner.SetProbeRequestDrain(&ProbeRequestDrain{Store: store, Concurrency: concurrency, Boundary: j1RowBoundary{errs: map[string]error{"bad": errors.New("row"), "lost": ErrOwnerLeaseLost}}})
			if err := runner.runCycle(context.Background(), OwnerLease{}); !errors.Is(err, ErrOwnerLeaseLost) {
				t.Fatalf("失租必须优先上抛: %v", err)
			}
			if len(reader.seen) != 0 {
				t.Fatalf("失租后不得定时探测: %v", reader.seen)
			}
		})
	}
}

func TestJ1OutboxClaimCancellationAndCompletion(t *testing.T) {
	now := time.Now().UTC()
	rowErr := errors.New("complete failed")
	claimErr := errors.New("claim failed")
	run := func(store *j1RowStore, ctx context.Context) (error, []string) {
		reader := &j1OrderReader{inputs: []exactkeyprobe.Input{j1ValidInput("scheduled", now)}}
		runner := NewRunner(Config{Now: func() time.Time { return now }, IOConcurrency: 1, DBConcurrency: 1}, nil, nil)
		runner.directInputReader, runner.inputFreshness = reader, reader
		runner.SetProbeRequestDrain(&ProbeRequestDrain{Store: store, Boundary: j1RowBoundary{}})
		err := runner.runCycle(ctx, OwnerLease{})
		return err, reader.seen
	}
	t.Run("claim failure stops cycle", func(t *testing.T) {
		err, seen := run(&j1RowStore{claimErr: claimErr}, context.Background())
		if !errors.Is(err, claimErr) || len(seen) != 0 {
			t.Fatalf("err=%v seen=%v", err, seen)
		}
	})
	t.Run("cancellation stops cycle", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err, seen := run(&j1RowStore{}, ctx)
		if !errors.Is(err, context.Canceled) || len(seen) != 0 {
			t.Fatalf("err=%v seen=%v", err, seen)
		}
	})
	t.Run("completion failure keeps row and runs schedule", func(t *testing.T) {
		store := &j1RowStore{rows: []ProbeOutboxRow{{RequestID: "bad", AccountID: "bad", Reason: "failure"}}, completeErr: map[string]error{"bad": rowErr}}
		err, seen := run(store, context.Background())
		if !errors.Is(err, rowErr) || !reflect.DeepEqual(seen, []string{"scheduled"}) || len(store.completed) != 0 {
			t.Fatalf("err=%v seen=%v completed=%v", err, seen, store.completed)
		}
	})
}

func TestJ1ExplicitDeadlineAndInputExpirationUnchanged(t *testing.T) {
	now := time.Now().UTC()
	input := j1ValidInput("account", now)
	request := ProbeRequest{RequestID: "explicit", AccountID: input.AccountID, InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, Deadline: now}
	outcome, err := ExecuteInputProbe(context.Background(), nil, OwnerLease{}, input, request, exactkeyprobe.ProbeOptions{Now: func() time.Time { return now }})
	if err != nil || outcome.ErrorCode != "request_deadline_elapsed" {
		t.Fatalf("显式投递 deadline 未生效: outcome=%#v err=%v", outcome, err)
	}
	input.ExpiresAt = now
	if err := validateScheduledInput(input, now); err == nil {
		t.Fatal("已过期输入不得放行")
	}
}

type j1LeaseConnector struct {
	rowErr  error
	blocked chan struct{}
}

func (c j1LeaseConnector) Connect(context.Context) (driver.Conn, error) {
	return j1LeaseConn{c.rowErr, c.blocked}, nil
}
func (j1LeaseConnector) Driver() driver.Driver { return j1EmptyDriver{} }

type j1LeaseConn struct {
	rowErr  error
	blocked chan struct{}
}

func (j1LeaseConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected prepare") }
func (j1LeaseConn) Close() error                        { return nil }
func (c j1LeaseConn) Begin() (driver.Tx, error) {
	if c.blocked != nil {
		<-c.blocked
	}
	return j1LeaseTx{}, nil
}
func (c j1LeaseConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "account_health_current_state") && args[0].Value == "bad" {
		return nil, c.rowErr
	}
	return j1EmptyRows{}, nil
}

type j1LeaseTx struct{}

func (j1LeaseTx) Commit() error   { return nil }
func (j1LeaseTx) Rollback() error { return nil }

type j1LeaseReader struct {
	inputs   []exactkeyprobe.Input
	mu       sync.Mutex
	seen     []string
	canceled chan struct{}
	blocked  chan struct{}
}

func (r *j1LeaseReader) LoadDue(context.Context, int) ([]exactkeyprobe.Input, error) {
	return r.inputs, nil
}
func (*j1LeaseReader) LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error) {
	return nil, nil
}
func (r *j1LeaseReader) LoadAccountConfigRevision(ctx context.Context, id string) (accountFreshnessFacts, bool, error) {
	r.mu.Lock()
	r.seen = append(r.seen, id)
	r.mu.Unlock()
	if id == "blocked" {
		close(r.blocked)
		<-ctx.Done()
		close(r.canceled)
		return accountFreshnessFacts{}, false, ctx.Err()
	}
	return accountFreshnessFacts{ConfigRevision: 1, BackgroundProbeEnabled: true}, true, nil
}

func TestJ1ScheduledLeaseLossCancelsAndOverridesEarlierError(t *testing.T) {
	now := time.Now().UTC()
	rowErr := errors.New("ordinary scheduled error")
	blocked := make(chan struct{})
	db := sql.OpenDB(j1LeaseConnector{rowErr: rowErr, blocked: blocked})
	defer db.Close()
	reader := &j1LeaseReader{inputs: []exactkeyprobe.Input{j1ValidInput("bad", now), j1ValidInput("lost", now), j1ValidInput("blocked", now), j1ValidInput("queued", now)}, canceled: make(chan struct{}), blocked: blocked}
	runner := NewRunner(Config{Now: func() time.Time { return now }, IOConcurrency: 1, DBConcurrency: 1}, newStore(db, nil), nil)
	runner.directInputReader, runner.inputFreshness = reader, reader
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	err := runner.runCycle(ctx, OwnerLease{})
	if !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("失租必须覆盖普通错误: %v", err)
	}
	select {
	case <-reader.canceled:
	default:
		t.Fatal("在途任务未被失租取消")
	}
	reader.mu.Lock()
	defer reader.mu.Unlock()
	for _, id := range reader.seen {
		if id == "queued" {
			t.Fatalf("失租后派发排队输入: %v", reader.seen)
		}
	}
}

func TestJ1ReplacedOwnerCannotReprojectPG(t *testing.T) {
	_, dsn := w9hOpenKitDB(t)
	ctx := context.Background()
	store, err := OpenStore(StoreConfig{Mode: StorePostgres, PostgresURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	old, ok, err := store.AcquireOwnerLease(ctx, "previous", time.Minute)
	if err != nil || !ok {
		t.Fatalf("first lease: acquired=%v err=%v", ok, err)
	}
	if err := store.ReleaseOwnerLease(ctx, old); err != nil {
		t.Fatal(err)
	}
	current, ok, err := store.AcquireOwnerLease(ctx, "replacement", time.Minute)
	if err != nil || !ok {
		t.Fatalf("replacement lease: acquired=%v err=%v", ok, err)
	}
	t.Cleanup(func() { _ = store.ReleaseOwnerLease(context.Background(), current) })
	runner := NewRunner(Config{}, store, nil)
	runner.terminalProjector = &OutcomeProjector{}
	err = runner.applyCooldownTerminalReproject(ctx, old, Outcome{AccountID: "stale-owner"}, false)
	if !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("旧 owner 在补投影前未被拦截: %v", err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM juhe_jobs.account_health_outcomes WHERE account_id=$1", "stale-owner").Scan(&count); err != nil || count != 0 {
		t.Fatalf("旧 owner 不应留下投影结果: count=%d err=%v", count, err)
	}
}

func TestJ1ScheduledLeaseLossPreventsTerminalProjection(t *testing.T) {
	db := sql.OpenDB(j1LeaseConnector{})
	defer db.Close()
	// An unconfigured projector panics if reached, proving the lease gate precedes it.
	runner := NewRunner(Config{}, &Store{db: db}, nil)
	runner.terminalProjector = &OutcomeProjector{}
	err := runner.applyCooldownTerminalReproject(context.Background(), OwnerLease{}, Outcome{AccountID: "account"}, false)
	if !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("补投影失租应立即返回: %v", err)
	}
}
