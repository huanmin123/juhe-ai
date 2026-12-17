package modelcheckowner

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type schedulerRunnerStub struct {
	request    RunRequest
	resultData any
	err        error
}

func (s *schedulerRunnerStub) Run(_ context.Context, request RunRequest) (RunResult, error) {
	s.request = request
	return RunResult{RunID: "run-1", Status: string(RunCompleted), Data: s.resultData}, s.err
}

func TestSchedulerRunExecutorRejectsIncompleteDurablePolicy(t *testing.T) {
	executor := &SchedulerRunExecutor{Runtime: &Runtime{TimeoutPolicy: testTimeoutPolicySource}, Build: func(context.Context, ScheduledPayload) (RunRequest, error) { return RunRequest{}, nil }}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6"})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err == nil {
		t.Fatal("missing policy revision/threshold must fail closed")
	}
}

func TestSchedulerRunExecutorRejectsLegacyPayloadWithoutSourceRevisions(t *testing.T) {
	buildCalled := false
	executor := &SchedulerRunExecutor{
		Runtime: &Runtime{TimeoutPolicy: testTimeoutPolicySource},
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			buildCalled = true
			return RunRequest{}, nil
		},
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "cfg-4", DispatchRevision: 4, PolicyRevision: "pol-2", ProbeSetVersion: "probe-1", IdentityKey: "identity-1", ScheduleID: "schedule-1", OwnerID: "gateway-1", ScheduleRevision: 1, IntervalMinutes: 60})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err == nil {
		t.Fatal("legacy payload without source revisions must fail closed")
	}
	if buildCalled {
		t.Fatal("legacy payload must be rejected before resolving a runtime request")
	}
}

func TestSchedulerRunExecutorRejectsPayloadWithoutDispatchRevision(t *testing.T) {
	buildCalled := false
	executor := &SchedulerRunExecutor{
		Runtime: &Runtime{TimeoutPolicy: testTimeoutPolicySource},
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
			buildCalled = true
			return RunRequest{}, nil
		},
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "cfg-4", SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "pol-2", ProbeSetVersion: "probe-1", IdentityKey: "identity-1", ScheduleID: "schedule-1", OwnerID: "gateway-1", ScheduleRevision: 1, IntervalMinutes: 60})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err == nil {
		t.Fatal("payload without dispatch revision must fail closed")
	}
	if buildCalled {
		t.Fatal("payload without dispatch revision must be rejected before resolving a runtime request")
	}
}

func TestSchedulerExecutorMuxRoutesHealthSeparately(t *testing.T) {
	mux := &SchedulerExecutorMux{}
	if err := mux.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled}); err == nil {
		t.Fatal("scheduled task without run executor must fail")
	}
	if err := mux.Execute(context.Background(), ScheduleTask{Kind: SchedulerHealthRetry, Payload: []byte(`{}`)}); err == nil {
		t.Fatal("health task without retry executor must fail")
	}
	if err := mux.Execute(context.Background(), ScheduleTask{Kind: "unknown"}); err == nil {
		t.Fatal("unknown scheduler kind must fail")
	}
}

func TestSchedulerRunExecutorMapsDurablePayload(t *testing.T) {
	runner := &schedulerRunnerStub{}
	executor := &SchedulerRunExecutor{Runtime: runner, Build: func(_ context.Context, payload ScheduledPayload) (RunRequest, error) {
		return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
	}, Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil }}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "cfg-2", DispatchRevision: 2, SourceConfigRevision: "src-2", SourceDispatchRevision: 2, PolicyRevision: "pol-3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", ScheduleID: "schedule-6", OwnerID: "gateway-1", ScheduleRevision: 3, IntervalMinutes: 60})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if runner.request.TriggerKind != string(SchedulerScheduled) || runner.request.ScheduleID != "schedule-6" || runner.request.SystemAccountID != "sys" || runner.request.ActorSystemAccountID != "actor" || runner.request.TargetID != "acct" || runner.request.ProviderCode != "openai" || runner.request.Threshold != 70 || runner.request.PenaltyAction != "fallback" || runner.request.ConfigRevision != "cfg-2" || runner.request.DispatchRevision != 2 || runner.request.SourceConfigRevision != "src-2" || runner.request.SourceDispatchRevision != 2 || runner.request.PolicyRevision != "pol-3" {
		t.Fatalf("mapped request=%+v", runner.request)
	}
}

func TestSchedulerRunExecutorFailsClosedForStaleDispatchPayload(t *testing.T) {
	var resolved RunRequest
	var completion RunResult
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store: &Store{},
		Resolve: func(_ context.Context, request RunRequest) (Target, error) {
			resolved = request
			return Target{Endpoint: "https://example.invalid", Prompt: "probe", DispatchRevision: 7}, nil
		},
	}
	executor := &SchedulerRunExecutor{
		Runtime: runtime,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{DispatchRevision: 99}, nil
		},
		Scheduled: func(_ context.Context, _ ScheduledPayload, result RunResult) error {
			completion = result
			return nil
		},
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "cfg-2", DispatchRevision: 6, SourceConfigRevision: "src-2", SourceDispatchRevision: 2, PolicyRevision: "pol-3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", ScheduleID: "schedule-6", OwnerID: "gateway-1", ScheduleRevision: 3, IntervalMinutes: 60})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err != nil {
		t.Fatalf("stale scheduled dispatch should be recorded as failed: %v", err)
	}
	if resolved.DispatchRevision != 6 {
		t.Fatalf("scheduler must preserve payload dispatch revision, request=%+v", resolved)
	}
	if completion.Status != string(RunFailed) {
		t.Fatalf("stale dispatch should fail closed, completion=%+v", completion)
	}
}

func TestSchedulerRunExecutorFailsClosedWithoutRecoveryCAS(t *testing.T) {
	runner := &schedulerRunnerStub{}
	executor := &SchedulerRunExecutor{Runtime: runner, Build: func(_ context.Context, payload ScheduledPayload) (RunRequest, error) {
		return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
	}}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5"})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: payload}); err == nil {
		t.Fatal("quality recovery must fail closed without a Business CAS completion owner")
	}
}

func TestSchedulerRecoveryRequiresCompleteAvailableScore(t *testing.T) {
	var passed []bool
	runner := &schedulerRunnerStub{}
	executor := &SchedulerRunExecutor{
		Runtime: runner,
		Build: func(_ context.Context, payload ScheduledPayload) (RunRequest, error) {
			return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
		},
		Recovery: func(_ context.Context, _ RecoveryPayload, value bool) error {
			passed = append(passed, value)
			return nil
		},
	}
	base := ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 10}
	encoded, _ := json.Marshal(base)
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 1 || passed[0] {
		t.Fatalf("missing durable score keys must keep account isolated: %#v", passed)
	}
	// 低分：分数可用且完整，但未达冻结阈值，保持隔离。
	runner.resultData = map[string]any{"score": 69, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": false}
	encoded, _ = json.Marshal(base)
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 2 || passed[1] {
		t.Fatalf("low score must keep account isolated: %#v", passed)
	}
	// 完整可用分数达到冻结阈值即恢复（不再要求辅助证据 formed/trusted）。
	runner.resultData = map[string]any{"score": 70, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 3 || !passed[2] {
		t.Fatalf("complete threshold score should pass recovery: %#v", passed)
	}
	runner.resultData = map[string]any{"score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "unavailable", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 4 || passed[3] {
		t.Fatalf("unavailable result must keep account isolated: %#v", passed)
	}
	// 部分判定（complete=false）或未验证不得恢复。
	runner.resultData = map[string]any{"score": 100, "scoreAvailable": true, "scoreComplete": false, "modelCheckUnverified": false, "level": "uncertain", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	runner.resultData = map[string]any{"score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": true, "level": "success", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encoded}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 6 || passed[4] || passed[5] {
		t.Fatalf("partial or unverified result must keep account isolated: %#v", passed)
	}
}

// quick/full 恢复门槛统一：不要求辅助证据 formed/trusted，完整可用分数达标
// 即可解除隔离；suspicious、hardFailure 与 unverified 不放行。
func TestSchedulerRecoveryProfileEligibility(t *testing.T) {
	var passed []bool
	runner := &schedulerRunnerStub{}
	executor := &SchedulerRunExecutor{
		Runtime: runner,
		Build: func(_ context.Context, payload ScheduledPayload) (RunRequest, error) {
			return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
		},
		Recovery: func(_ context.Context, _ RecoveryPayload, value bool) error {
			passed = append(passed, value)
			return nil
		},
	}
	quick := ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 10}
	encodedQuick, _ := json.Marshal(quick)
	// quick 100 分、辅助证据未形成：通过恢复门槛。
	runner.resultData = map[string]any{"evidenceFormed": false, "trustFormed": false, "score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encodedQuick}); err != nil {
		t.Fatal(err)
	}
	// quick suspicious：不通过。
	runner.resultData = map[string]any{"score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "suspicious", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encodedQuick}); err != nil {
		t.Fatal(err)
	}
	// quick hardFailure：分数达标也不通过。
	runner.resultData = map[string]any{"score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": true}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encodedQuick}); err != nil {
		t.Fatal(err)
	}
	// full 同样不因辅助证据未形成而阻断：完整可用分数达标即通过。
	full := quick
	full.Profile = "full"
	encodedFull, _ := json.Marshal(full)
	runner.resultData = map[string]any{"evidenceFormed": false, "trustFormed": false, "score": 100, "scoreAvailable": true, "scoreComplete": true, "modelCheckUnverified": false, "level": "success", "hardFailure": false}
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: encodedFull}); err != nil {
		t.Fatal(err)
	}
	if len(passed) != 4 || !passed[0] || passed[1] || passed[2] || !passed[3] {
		t.Fatalf("recovery eligibility=%#v, want [true false false true]", passed)
	}
}

func TestSchedulerRecoveryRunErrorReschedulesThroughCompletion(t *testing.T) {
	runner := &schedulerRunnerStub{err: errors.New("upstream unavailable")}
	var passed bool
	called := false
	executor := &SchedulerRunExecutor{
		Runtime: runner,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
		},
		Recovery: func(_ context.Context, _ RecoveryPayload, value bool) error {
			called, passed = true, value
			return nil
		},
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "quality_isolate", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", EnforcementID: "enf-1", Generation: 2, RecoveryIntervalMinutes: 10})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerQualityRecovery, Payload: payload}); err != nil {
		t.Fatalf("runtime error should be handled by recovery completion: %v", err)
	}
	if !called || passed {
		t.Fatalf("recovery completion=%v passed=%v, want called with false", called, passed)
	}
}

func TestSchedulerScheduledRunErrorCompletesAsFailed(t *testing.T) {
	runner := &schedulerRunnerStub{err: errors.New("upstream unavailable")}
	var status string
	executor := &SchedulerRunExecutor{
		Runtime: runner,
		Build: func(_ context.Context, _ ScheduledPayload) (RunRequest, error) {
			return RunRequest{Endpoint: "https://example.invalid", Prompt: "probe"}, nil
		},
		Scheduled: func(_ context.Context, _ ScheduledPayload, result RunResult) error {
			status = result.Status
			return nil
		},
	}
	payload, _ := json.Marshal(ScheduledPayload{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "full", ProviderCode: "openai", Threshold: 70, PenaltyAction: "fallback", ConfigRevision: "4", DispatchRevision: 4, SourceConfigRevision: "src-4", SourceDispatchRevision: 4, PolicyRevision: "3", ProbeSetVersion: "probe-4", IdentityKey: "identity-5", OwnerID: "gateway-1", ScheduleID: "sch-1", ScheduleRevision: 2, IntervalMinutes: 60})
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, Payload: payload}); err != nil {
		t.Fatalf("runtime error should be recorded by scheduled completion: %v", err)
	}
	if status != string(RunFailed) {
		t.Fatalf("scheduled completion status=%q, want failed", status)
	}
}
