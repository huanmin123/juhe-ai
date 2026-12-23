package modelcheckowner

// w15a_lease_renewal_test.go 覆盖调度租约续租（2026-12-16 裁决）：执行期按
// lease/3 续租，续租失败取消 run；run 自身不再有总预算 deadline。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type leaseRenewSpy struct {
	mu       sync.Mutex
	renewals int
	forgets  int
	err      error
	renewed  chan struct{}
}

func newLeaseRenewSpy(err error) *leaseRenewSpy {
	return &leaseRenewSpy{err: err, renewed: make(chan struct{}, 64)}
}

func (s *leaseRenewSpy) RenewLease(ctx context.Context, _ ScheduleTask, lease time.Duration, now time.Time) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	s.renewals++
	err := s.err
	s.mu.Unlock()
	select {
	case s.renewed <- struct{}{}:
	default:
	}
	if err != nil {
		return time.Time{}, err
	}
	return now.Add(lease), nil
}

func (s *leaseRenewSpy) ForgetLease(ScheduleTask) {
	s.mu.Lock()
	s.forgets++
	s.mu.Unlock()
}

func (s *leaseRenewSpy) counts() (renewals, forgets int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewals, s.forgets
}

func TestSchedulerLeaseRenewalRepeatsAndStopsIdempotently(t *testing.T) {
	spy := newLeaseRenewSpy(nil)
	ctx, cancel := context.WithCancelCause(context.Background())
	renewal := startSchedulerLeaseRenewal(ctx, cancel, spy, ScheduleTask{}, 30*time.Millisecond)
	defer renewal.stopAndWait()
	for i := 0; i < 2; i++ {
		select {
		case <-spy.renewed:
		case <-time.After(time.Second):
			t.Fatalf("renewal %d did not fire", i+1)
		}
	}
	renewal.stopAndWait()
	first, _ := spy.counts()
	renewal.stopAndWait()
	time.Sleep(20 * time.Millisecond)
	second, _ := spy.counts()
	if second != first {
		t.Fatalf("renewals continued after stop: before=%d after=%d", first, second)
	}
	if cause := context.Cause(ctx); cause != nil {
		t.Fatalf("graceful stop must not cancel the run: %v", cause)
	}
}

func TestSchedulerLeaseRenewalCancelsRunOnLeaseLost(t *testing.T) {
	spy := newLeaseRenewSpy(ErrLeaseLost)
	ctx, cancel := context.WithCancelCause(context.Background())
	renewal := startSchedulerLeaseRenewal(ctx, cancel, spy, ScheduleTask{}, 30*time.Millisecond)
	defer renewal.stopAndWait()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("lease lost must cancel the run context")
	}
	if !errors.Is(context.Cause(ctx), ErrLeaseLost) {
		t.Fatalf("cause=%v, want ErrLeaseLost", context.Cause(ctx))
	}
}

func TestSchedulerLeaseRenewalWrapsDatabaseError(t *testing.T) {
	sentinel := errors.New("database temporarily unavailable")
	spy := newLeaseRenewSpy(sentinel)
	ctx, cancel := context.WithCancelCause(context.Background())
	renewal := startSchedulerLeaseRenewal(ctx, cancel, spy, ScheduleTask{}, 30*time.Millisecond)
	defer renewal.stopAndWait()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("renewal failure must cancel the run context")
	}
	cause := context.Cause(ctx)
	var renewalErr *LeaseRenewalError
	if !errors.As(cause, &renewalErr) || !errors.Is(cause, sentinel) {
		t.Fatalf("cause=%v, want wrapped renewal error preserving the original", cause)
	}
	if !strings.Contains(cause.Error(), "J3b model check lease renewal failed: database temporarily unavailable") {
		t.Fatalf("cause text=%q", cause.Error())
	}
}

// leaseCompletionRunner waits for the first successful renewal and records
// whether the run context carried a whole-run deadline.
type leaseCompletionRunner struct {
	renewed     chan struct{}
	hasDeadline bool
}

func (r *leaseCompletionRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	_, r.hasDeadline = ctx.Deadline()
	select {
	case <-r.renewed:
	case <-time.After(2 * time.Second):
		return RunResult{}, errors.New("lease was not renewed before the run completed")
	}
	return RunResult{RunID: "run-renewed", Status: string(RunCompleted)}, nil
}

// leaseCancelCauseRunner blocks until the executor cancels the run and returns
// the cancellation cause as the runner error.
type leaseCancelCauseRunner struct {
	cause       error
	hasDeadline bool
}

func (r *leaseCancelCauseRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	_, r.hasDeadline = ctx.Deadline()
	<-ctx.Done()
	r.cause = context.Cause(ctx)
	return RunResult{}, r.cause
}

func scheduledLeasePayload(leaseSeconds int64) []byte {
	payload, _ := json.Marshal(ScheduledPayload{
		SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct",
		Model: "gpt-5.6", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback",
		ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4,
		PolicyRevision: "3", IdentityKey: "identity-5",
		ScheduleID: "sch-1", OwnerID: "gateway-1", ScheduleRevision: 2, ActiveIntervalMinutes: 60, IdleIntervalMinutes: 60, PenaltyFailureThreshold: 2, ConsecutiveFailuresBefore: 0, LeaseSeconds: leaseSeconds,
	})
	return payload
}

func TestSchedulerRunExecutorRenewsLeaseAndForgetsOnCompletion(t *testing.T) {
	spy := newLeaseRenewSpy(nil)
	runner := &leaseCompletionRunner{renewed: spy.renewed}
	var status string
	executor := &SchedulerRunExecutor{
		Runtime:    runner,
		LeaseRenew: spy,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: func(_ context.Context, _ ScheduledPayload, result RunResult) error {
			status = result.Status
			return nil
		},
	}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: scheduledLeasePayload(1)}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if status != string(RunCompleted) {
		t.Fatalf("completion status=%q", status)
	}
	if runner.hasDeadline {
		t.Fatal("run context must not carry a whole-run deadline")
	}
	renewals, forgets := spy.counts()
	if renewals < 1 || forgets != 1 {
		t.Fatalf("renewals=%d forgets=%d, want >=1 renewal and one forget", renewals, forgets)
	}
}

func TestSchedulerRunExecutorLeaseLostCancelsRunAndCompletesFailed(t *testing.T) {
	spy := newLeaseRenewSpy(ErrLeaseLost)
	runner := &leaseCancelCauseRunner{}
	var status string
	executor := &SchedulerRunExecutor{
		Runtime:    runner,
		LeaseRenew: spy,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: func(_ context.Context, _ ScheduledPayload, result RunResult) error {
			status = result.Status
			return nil
		},
	}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: scheduledLeasePayload(1)}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if status != string(RunFailed) {
		t.Fatalf("completion status=%q, want failed", status)
	}
	if !errors.Is(runner.cause, ErrLeaseLost) {
		t.Fatalf("run cause=%v, want ErrLeaseLost", runner.cause)
	}
	if runner.hasDeadline {
		t.Fatal("run context must not carry a whole-run deadline")
	}
}

func TestSchedulerRunExecutorRenewalFailurePreservesOriginalError(t *testing.T) {
	sentinel := errors.New("database transient")
	spy := newLeaseRenewSpy(sentinel)
	runner := &leaseCancelCauseRunner{}
	executor := &SchedulerRunExecutor{
		Runtime:    runner,
		LeaseRenew: spy,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: scheduledLeasePayload(1)}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	var renewalErr *LeaseRenewalError
	if !errors.As(runner.cause, &renewalErr) || !errors.Is(runner.cause, sentinel) {
		t.Fatalf("run cause=%v, want wrapped renewal error", runner.cause)
	}
}

func TestSchedulerRunExecutorWithoutRenewerHasNoDeadline(t *testing.T) {
	runner := &leaseCompletionRunner{renewed: make(chan struct{})}
	close(runner.renewed)
	executor := &SchedulerRunExecutor{
		Runtime: runner,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: scheduledLeasePayload(0)}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if runner.hasDeadline {
		t.Fatal("run context must not carry a whole-run deadline")
	}
}

// TestSchedulerLeaseTokenLazyEviction pins the recordedAt pruning contract:
// a token that has not been claimed or renewed for two lease windows is stale
// and must not accumulate in the in-memory map.
func TestSchedulerLeaseTokenLazyEviction(t *testing.T) {
	source := &BusinessSchedulerSource{}
	now := time.Now().UTC()
	oldTask := ScheduleTask{ID: "old-task"}
	source.recordLeaseToken(oldTask, "gateway-1", now.Add(-time.Minute), now.Add(-2*businessLeaseDefault-time.Minute))
	newTask := ScheduleTask{ID: "new-task"}
	source.recordLeaseToken(newTask, "gateway-1", now.Add(time.Minute), now)
	if _, ok := source.leaseTokenExpiry(oldTask); ok {
		t.Fatal("stale lease token must be evicted on the next record")
	}
	if _, ok := source.leaseTokenExpiry(newTask); !ok {
		t.Fatal("fresh lease token must survive pruning")
	}
}

type leasePanicRunner struct{}

func (leasePanicRunner) Run(context.Context, RunRequest) (RunResult, error) {
	panic("probe runtime panic")
}

// TestSchedulerRunExecutorStopsRenewalOnPanic pins the panic fence ordering:
// the executor's deferred stopAndWait must stop the renewal loop before the
// scheduler's panic arm releases the lease, otherwise a still-running renewal
// can extend the row after release and keep it unclaimable.
func TestSchedulerRunExecutorStopsRenewalOnPanic(t *testing.T) {
	spy := newLeaseRenewSpy(nil)
	executor := &SchedulerRunExecutor{
		Runtime:    leasePanicRunner{},
		LeaseRenew: spy,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			return RunRequest{}, nil
		},
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	recovered := false
	func() {
		defer func() { recovered = recover() != nil }()
		_ = executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: scheduledLeasePayload(1)})
	}()
	if !recovered {
		t.Fatal("expected the runtime panic to propagate")
	}
	before, _ := spy.counts()
	time.Sleep(600 * time.Millisecond)
	after, _ := spy.counts()
	if after != before {
		t.Fatalf("renewal continued after panic: before=%d after=%d", before, after)
	}
}
