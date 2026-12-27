package modelcheckowner

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

func TestModelQualityTargetRunsAgainstSimulatedUpstream(t *testing.T) {
	m, db, input := targetFixture(t)
	ctx := context.Background()
	plan, err := m.CreateSchedule(ctx, "sys", input)
	if err != nil {
		t.Fatal(err)
	}
	var passed, busy atomic.Bool
	var requests, held, acquired atomic.Int32
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{{ID: "q1", Title: "题目", Question: "QUESTION-ONE", ReferenceAnswer: "OK"}}, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		if passed.Load() && strings.Contains(string(body), "Reference answer:") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"pass\",\"reason\":\"OK\"}","usage":{"total_tokens":2}}`))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rev49ContractProbeHandler(w, r)
	})
	runtime.Now = time.Now
	oldResolve := runtime.Resolve
	runtime.Resolve = func(ctx context.Context, req RunRequest) (Target, error) {
		if req.QualityProtocol != "responses" {
			t.Errorf("protocol %q", req.QualityProtocol)
		}
		v, err := oldResolve(ctx, req)
		v.ConfigRevision, v.SourceConfigRevision, v.SourceDispatchRevision = "1", "1", 1
		return v, err
	}
	runtime.QualityAdmission = func(context.Context, string, string) (int, modelcheckprobe.AttemptAdmission, error) {
		return 1, func(context.Context) (func(bool), error) {
			if busy.Load() {
				return nil, ErrQualityCapacity
			}
			if held.Add(1) != 1 {
				t.Error("parallel probes exceeded account concurrency")
			}
			acquired.Add(1)
			return func(bool) { held.Add(-1) }, nil
		}, nil
	}
	source := &BusinessSchedulerSource{Business: db, Store: store, OwnerID: "gateway-test"}
	executor := &SchedulerRunExecutor{Runtime: runtime, Scheduled: source.CompleteScheduled, LeaseRelease: source, LeaseRenew: source,
		Build: func(context.Context, ScheduledPayload) (RunRequest, error) { return RunRequest{}, nil }}
	run := func() QualityScheduleView {
		t.Helper()
		now := time.Now().UTC()
		w11eExec(t, db, `UPDATE model_quality_targets SET next_run_at=?,recovery_due_at=CASE WHEN enforced=1 THEN ? END WHERE id=?`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), plan.ID)
		tasks, err := source.Claim(ctx, SchedulerScheduled, now, 2)
		if err != nil || len(tasks) != 1 {
			t.Fatalf("claim=%d err=%v", len(tasks), err)
		}
		if err = executor.Execute(ctx, tasks[0]); err != nil {
			t.Fatal(err)
		}
		view, err := m.scheduleByID(ctx, "sys", plan.ID)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	busy.Store(true)
	if v := run(); v.Enforced || v.LastRunID != nil || v.ConsecutiveFailures != 0 || requests.Load() != 0 {
		t.Fatalf("capacity miss affected verdict: %+v", v)
	}
	busy.Store(false)
	if v := run(); v.Enforced || v.ConsecutiveFailures != 1 {
		t.Fatalf("first failure: %+v", v)
	}
	if v := run(); !v.Enforced {
		t.Fatalf("confirmed failure: %+v", v)
	}
	if v := run(); !v.Enforced || v.ConsecutiveFailures != 0 {
		t.Fatalf("failed recheck must retain a single isolation generation: %+v", v)
	}
	passed.Store(true)
	if v := run(); v.Enforced || v.ConsecutiveFailures != 0 {
		t.Fatalf("recovery: %+v", v)
	}
	if requests.Load() == 0 || requests.Load() != acquired.Load() || held.Load() != 0 {
		t.Fatalf("requests=%d acquired=%d held=%d", requests.Load(), acquired.Load(), held.Load())
	}
}
