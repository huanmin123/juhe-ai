package accounthealth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

type fenceTestBoundary struct{ revision int64 }

func (b fenceTestBoundary) CurrentProbeInput(context.Context, string) (int64, int64, int64, bool, error) {
	return 1, b.revision, 1, true, nil
}

func TestMainProbeFenceOutcomeCASAndReplayPG(t *testing.T) {
	_, dsn := w9hOpenKitDB(t)
	ctx := context.Background()
	store, err := OpenStore(StoreConfig{Mode: StorePostgres, PostgresURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := store.AcquireOwnerLease(ctx, "fence-test", time.Minute)
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	t.Cleanup(func() { _ = store.ReleaseOwnerLease(context.Background(), lease) })
	now := time.Now().UTC().Truncate(time.Microsecond)
	fence := &KeyModelFence{CapabilityHash: strings.Repeat("a", 64), DispatchRevision: 1, OwnerID: "owner"}
	outcome := Outcome{OutcomeID: "success", RequestID: "success", AccountID: "account", Outcome: exactkeyprobe.OutcomeSuccess, ObservedAt: now, InputVersion: 1, ConfigRevision: 1, DispatchRevision: 1, AccountStatus: "active", KeyModelFence: fence}
	appendStoreOutcome(t, store, lease, outcome)
	stored, err := store.loadProbeOutcome(ctx, "success")
	if err != nil || stored == nil || stored.StateApplied == nil || !*stored.StateApplied {
		t.Fatalf("success CAS receipt: %#v %v", stored, err)
	}
	rows := &j1RowStore{}
	attempts := 0
	settleErr := errors.New("redis unavailable")
	runner := NewRunner(Config{Now: func() time.Time { return now }}, store, nil)
	runner.SetProbeRequestDrain(&ProbeRequestDrain{Store: rows, Boundary: fenceTestBoundary{revision: 1}, SettleKeyModelFence: func(_ context.Context, got KeyModelFence, clear bool) error {
		attempts++
		if got != *fence || !clear {
			t.Fatalf("unexpected settlement: %#v clear=%v", got, clear)
		}
		if attempts == 1 {
			return settleErr
		}
		return nil
	}})
	row := ProbeOutboxRow{RequestID: "success", AccountID: "account", Reason: "request_failure", Deadline: now.Add(time.Minute), KeyModelFence: fence}
	if err := runner.consumeOneProbeOutboxRow(ctx, lease, row, now); !errors.Is(err, settleErr) || len(rows.completed) != 0 {
		t.Fatalf("failed settlement must retain row: %v %+v", err, rows.completed)
	}
	if err := runner.consumeOneProbeOutboxRow(ctx, lease, row, now); err != nil || attempts != 2 || len(rows.completed) != 1 {
		t.Fatalf("replay: attempts=%d completed=%v err=%v", attempts, rows.completed, err)
	}
	late := outcome
	late.OutcomeID, late.RequestID, late.ObservedAt = "late", "late", now.Add(-time.Second)
	appendStoreOutcome(t, store, lease, late)
	stored, err = store.loadProbeOutcome(ctx, "late")
	if err != nil || stored == nil || stored.StateApplied == nil || *stored.StateApplied {
		t.Fatalf("miss CAS receipt: %#v %v", stored, err)
	}
	var cleared bool
	runner.probeDrain.SettleKeyModelFence = func(_ context.Context, _ KeyModelFence, clear bool) error { cleared = clear; return nil }
	row.RequestID = "late"
	if err := runner.settleProbeKeyModelFence(ctx, lease, row); err != nil || cleared {
		t.Fatalf("CAS miss: clear=%v err=%v", cleared, err)
	}
	runner.probeDrain.Boundary = fenceTestBoundary{revision: 2}
	row.RequestID = "success"
	if err := runner.settleProbeKeyModelFence(ctx, lease, row); err != nil || cleared {
		t.Fatalf("revision mismatch: clear=%v err=%v", cleared, err)
	}
}

type fenceProbeReader struct {
	input exactkeyprobe.Input
	loads int
}

func (r *fenceProbeReader) LoadDue(context.Context, int) ([]exactkeyprobe.Input, error) {
	return nil, nil
}
func (r *fenceProbeReader) LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error) {
	r.loads++
	return []exactkeyprobe.Input{r.input}, nil
}

func TestMainProbeFenceOutboxVersionBoundaryPG(t *testing.T) {
	_, dsn := w9hOpenKitDB(t)
	ctx := context.Background()
	store, err := OpenStore(StoreConfig{Mode: StorePostgres, PostgresURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := store.AcquireOwnerLease(ctx, "fence-boundary-owner", time.Minute)
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	t.Cleanup(func() { _ = store.ReleaseOwnerLease(context.Background(), lease) })
	var calls atomic.Int64
	question := regexp.MustCompile(`请计算 (\d+)\+(\d+)`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(req.Body)
		match := question.FindSubmatch(body)
		if len(match) != 3 {
			http.Error(w, "missing challenge", http.StatusBadRequest)
			return
		}
		a, _ := strconv.Atoi(string(match[1]))
		b, _ := strconv.Atoi(string(match[2]))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%d"}}]}`, a+b)
	}))
	defer server.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	input := w2bGuardInput(t, server.URL, "fence-account", now)
	input.DispatchRevision = 2
	reader := &fenceProbeReader{input: input}
	rows := &j1RowStore{}
	fence := &KeyModelFence{CapabilityHash: strings.Repeat("b", 64), DispatchRevision: 1, OwnerID: "owner"}
	var decisions []bool
	failNext := false
	redisErr := errors.New("redis temporarily unavailable")
	runner := NewRunner(Config{Now: func() time.Time { return now }, CredentialSecret: w2bSecret, ProbeTimeout: 5 * time.Second, MaxResponseBytes: 1 << 20}, store, nil)
	runner.directInputReader = reader
	runner.SetProbeRequestDrain(&ProbeRequestDrain{Store: rows, Boundary: fenceTestBoundary{revision: 2}, SettleKeyModelFence: func(_ context.Context, got KeyModelFence, clear bool) error {
		if got != *fence {
			t.Fatalf("wrong fence: %#v", got)
		}
		decisions = append(decisions, clear)
		if failNext {
			failNext = false
			return redisErr
		}
		return nil
	}})
	row := ProbeOutboxRow{RequestID: "stale-version", AccountID: input.AccountID, Reason: "request_failure", Deadline: now.Add(time.Minute), KeyModelFence: fence}
	if err := runner.consumeOneProbeOutboxRow(ctx, lease, row, now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || reader.loads != 0 {
		t.Fatalf("旧版本不得读取新输入或探测: calls=%d loads=%d", calls.Load(), reader.loads)
	}
	if stored, err := store.loadProbeOutcome(ctx, row.RequestID); err != nil || stored != nil {
		t.Fatalf("旧版本不得产生 outcome: %#v err=%v", stored, err)
	}
	if _, found, err := store.LoadCurrentState(ctx, input.AccountID); err != nil || found {
		t.Fatalf("旧版本不得改健康状态: found=%v err=%v", found, err)
	}
	if len(decisions) != 1 || decisions[0] || len(rows.completed) != 1 {
		t.Fatalf("旧版本须 unknown 出队: decisions=%v completed=%v", decisions, rows.completed)
	}

	// 匹配版本实际完成一次上游挑战并持久化后，Redis 失败只重试结算。
	reader.input.DispatchRevision = 1
	runner.probeDrain.Boundary = fenceTestBoundary{revision: 1}
	row.RequestID = "matching-version"
	failNext = true
	if err := runner.consumeOneProbeOutboxRow(ctx, lease, row, now); !errors.Is(err, redisErr) {
		t.Fatalf("first settle: %v", err)
	}
	if calls.Load() != 1 || reader.loads != 1 || len(rows.completed) != 1 {
		t.Fatalf("first probe: calls=%d loads=%d completed=%v", calls.Load(), reader.loads, rows.completed)
	}
	stored, err := store.loadProbeOutcome(ctx, row.RequestID)
	if err != nil || stored == nil || stored.Outcome != exactkeyprobe.OutcomeSuccess || stored.StateApplied == nil || !*stored.StateApplied {
		t.Fatalf("probe result: %#v err=%v", stored, err)
	}
	if err := runner.consumeOneProbeOutboxRow(ctx, lease, row, now); err != nil {
		t.Fatalf("settlement retry: %v", err)
	}
	if calls.Load() != 1 || len(rows.completed) != 2 || len(decisions) != 3 || !decisions[1] || !decisions[2] {
		t.Fatalf("retry: calls=%d completed=%v decisions=%v", calls.Load(), rows.completed, decisions)
	}
}
