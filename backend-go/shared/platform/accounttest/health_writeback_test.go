package accounttest

import (
	"context"
	"errors"
	"testing"
)

type healthWritebackRepo struct {
	task       *ManualTestTaskRecord
	completed  bool
	fail       bool
	canceled   bool
	writebacks []string
}

func (r *healthWritebackRepo) Maintenance(context.Context, ManualTestMaintenanceInput) (ManualTestMaintenanceResult, error) {
	return ManualTestMaintenanceResult{}, nil
}
func (r *healthWritebackRepo) MarkRunning(context.Context, string) (*ManualTestTaskRecord, error) {
	return r.task, nil
}
func (r *healthWritebackRepo) Complete(context.Context, string, ManualTestTaskExecutorResult, *string) error {
	r.completed = true
	return nil
}
func (r *healthWritebackRepo) Fail(context.Context, string, string, string, *string) error {
	r.fail = true
	return nil
}
func (r *healthWritebackRepo) Cancel(context.Context, string, string, *string) error { return nil }
func (r *healthWritebackRepo) UpdateMessage(context.Context, string, string, *string) error {
	return nil
}
func (r *healthWritebackRepo) FinalizeHealthVerification(ctx context.Context, task ManualTestTaskRecord, result ManualTestTaskExecutorResult, writer HealthWriter) error {
	if result.Canceled || r.canceled {
		r.writebacks = append(r.writebacks, HealthWritebackSkippedCanceled)
		return nil
	}
	outcome := HealthWritebackSkippedUnknown
	if writer != nil {
		var err error
		outcome, err = writer.WriteHealthVerification(ctx, HealthVerificationWriteback{
			Observed: result.HealthObserved, Success: result.Success, ExpectedConfigRevision: task.ExpectedConfigRevision,
		})
		if err != nil {
			return err
		}
	}
	r.completed, r.fail = result.Success, !result.Success
	r.writebacks = append(r.writebacks, outcome)
	return nil
}

type healthWriterFake struct {
	inputs  []HealthVerificationWriteback
	outcome string
	err     error
}

func (w *healthWriterFake) WriteHealthVerification(_ context.Context, input HealthVerificationWriteback) (string, error) {
	w.inputs = append(w.inputs, input)
	return w.outcome, w.err
}

func TestManualTestQueueHealthWritebackFailureIsVisible(t *testing.T) {
	repo := &healthWritebackRepo{task: &ManualTestTaskRecord{ID: "health-error", Purpose: HealthVerificationPurpose}}
	writer := &healthWriterFake{err: errors.New("injected writeback failure")}
	queue := &ManualTestQueue{repo: repo, cfg: ManualTestQueueConfig{HealthWriter: writer}}
	if queue.finalizeHealthTask(context.Background(), *repo.task, ManualTestTaskExecutorResult{Success: true, HealthObserved: true}) {
		t.Fatal("unexpected retry after recording task failure")
	}
	if len(writer.inputs) != 1 || repo.completed || !repo.fail || len(repo.writebacks) != 1 || repo.writebacks[0] != HealthWritebackSkippedUnknown {
		t.Fatalf("writeback failure was not visible: %+v", repo)
	}
}

func TestManualTestQueueHealthWritebackUsesObservedResult(t *testing.T) {
	repo := &healthWritebackRepo{task: &ManualTestTaskRecord{
		ID: "health-task", AccountID: "acct-1", Model: "gpt-4o-mini",
		TestEndpointMode: "chat_json", Purpose: HealthVerificationPurpose,
		ExpectedConfigRevision: 7,
	}}
	writer := &healthWriterFake{outcome: HealthWritebackApplied}
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: false, Message: "upstream 503", HealthObserved: true}, nil
	}, ManualTestQueueConfig{
		RefillMaxBatchSize: 1, QueuedMaxWaitMS: 1, RunningStaleMS: 1,
		QueuedSweepBatchSize: 1, Concurrency: 1, NowMS: func() int64 { return 1 },
		HealthWriter: writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if queue.execute(context.Background(), "health-task") {
		t.Fatal("health task execution should not request maintenance retry")
	}
	if !repo.fail || repo.completed {
		t.Fatalf("expected failed terminal task, completed=%v fail=%v", repo.completed, repo.fail)
	}
	if len(writer.inputs) != 1 || !writer.inputs[0].Observed || writer.inputs[0].Success {
		t.Fatalf("unexpected health writer input: %+v", writer.inputs)
	}
	if writer.inputs[0].ExpectedConfigRevision != 7 {
		t.Fatalf("expected config revision 7, got %d", writer.inputs[0].ExpectedConfigRevision)
	}
	if len(repo.writebacks) != 1 || repo.writebacks[0] != HealthWritebackApplied {
		t.Fatalf("unexpected health writeback marker: %v", repo.writebacks)
	}
}

func TestManualTestQueueHealthWritebackUnknownObservationPreservesState(t *testing.T) {
	repo := &healthWritebackRepo{task: &ManualTestTaskRecord{
		ID: "health-unknown", AccountID: "acct-1", Model: "gpt-4o-mini",
		Purpose: HealthVerificationPurpose,
	}}
	writer := &healthWriterFake{outcome: HealthWritebackSkippedUnknown}
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: false, Message: "账户不存在", HealthObserved: false}, nil
	}, ManualTestQueueConfig{
		RefillMaxBatchSize: 1, QueuedMaxWaitMS: 1, RunningStaleMS: 1,
		QueuedSweepBatchSize: 1, Concurrency: 1, NowMS: func() int64 { return 1 },
		HealthWriter: writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.execute(context.Background(), "health-unknown")
	if len(writer.inputs) != 1 || writer.inputs[0].Observed {
		t.Fatalf("unknown observation should preserve state: %+v", writer.inputs)
	}
	if len(repo.writebacks) != 1 || repo.writebacks[0] != HealthWritebackSkippedUnknown {
		t.Fatalf("unexpected unknown writeback marker: %v", repo.writebacks)
	}
}

func TestManualTestQueueHealthWritebackCanceledDoesNotCallWriter(t *testing.T) {
	repo := &healthWritebackRepo{task: &ManualTestTaskRecord{
		ID: "health-canceled", AccountID: "acct-1", Model: "gpt-4o-mini",
		Purpose: HealthVerificationPurpose,
	}}
	writer := &healthWriterFake{outcome: HealthWritebackApplied}
	queue, err := NewManualTestQueue(repo, func(ctx context.Context, _ ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Canceled: true}, nil
	}, ManualTestQueueConfig{
		RefillMaxBatchSize: 1, QueuedMaxWaitMS: 1, RunningStaleMS: 1,
		QueuedSweepBatchSize: 1, Concurrency: 1, NowMS: func() int64 { return 1 },
		HealthWriter: writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.execute(context.Background(), "health-canceled")
	if len(writer.inputs) != 0 {
		t.Fatalf("canceled task must not call health writer: %+v", writer.inputs)
	}
	if len(repo.writebacks) != 1 || repo.writebacks[0] != HealthWritebackSkippedCanceled {
		t.Fatalf("unexpected canceled writeback marker: %v", repo.writebacks)
	}
}

func TestManualTestQueueHealthWritebackRechecksCancellationAfterProbe(t *testing.T) {
	repo := &healthWritebackRepo{canceled: true, task: &ManualTestTaskRecord{
		ID: "health-late-cancel", AccountID: "acct-1", Model: "gpt-4o-mini",
		TestEndpointMode: "chat_json", Purpose: HealthVerificationPurpose,
	}}
	writer := &healthWriterFake{outcome: HealthWritebackApplied}
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: true, HealthObserved: true}, nil
	}, ManualTestQueueConfig{
		RefillMaxBatchSize: 1, QueuedMaxWaitMS: 1, RunningStaleMS: 1,
		QueuedSweepBatchSize: 1, Concurrency: 1, NowMS: func() int64 { return 1 },
		HealthWriter: writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.execute(context.Background(), "health-late-cancel")
	if len(writer.inputs) != 0 {
		t.Fatalf("late-canceled task must not write health: %+v", writer.inputs)
	}
	if len(repo.writebacks) != 1 || repo.writebacks[0] != HealthWritebackSkippedCanceled {
		t.Fatalf("unexpected late-canceled marker: %v", repo.writebacks)
	}
}

func TestManualDiagnosticTaskDoesNotWriteModelHealth(t *testing.T) {
	repo := &healthWritebackRepo{task: &ManualTestTaskRecord{
		ID: "diagnostic-task", AccountID: "acct-1", Model: "gpt-4o-mini",
		TestEndpointMode: "chat_json", Purpose: "diagnostic",
	}}
	writer := &healthWriterFake{outcome: HealthWritebackApplied}
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: true, HealthObserved: true}, nil
	}, ManualTestQueueConfig{
		RefillMaxBatchSize: 1, QueuedMaxWaitMS: 1, RunningStaleMS: 1,
		QueuedSweepBatchSize: 1, Concurrency: 1, NowMS: func() int64 { return 1 },
		HealthWriter: writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.execute(context.Background(), "diagnostic-task")
	if len(writer.inputs) != 0 {
		t.Fatalf("diagnostic task must not write model health: %+v", writer.inputs)
	}
	if len(repo.writebacks) != 0 {
		t.Fatalf("diagnostic task must not persist health writeback marker: %v", repo.writebacks)
	}
}
