package modeldemand

import (
	"fmt"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

func TestDemandLedgerBlockedEvidence(t *testing.T) {
	f := setup(t)
	capKeys := accountcapacity.NewKeys("", rediscfg.DomainNamespace("model-demand-test", rediscfg.DomainConcurrency), "")
	probe := capKeys.Account("a") + ":probe"
	paths := []BlockedPath{{SourceID: "a", StateKey: "state", BackoffKey: "backoff"}}
	check := func(want string) {
		t.Helper()
		got, err := f.BlockedReason(f.Context(), paths)
		if err != nil || got != want {
			t.Fatalf("got %q, %v, want %q", got, err, want)
		}
	}
	check("blocked")
	f.server.Set("state", fmt.Sprintf(`{"phase":"OPEN","retryAtMs":%d}`, f.now.Add(time.Minute).UnixMilli()))
	check("backoff")
	f.advance(time.Minute)
	check("blocked")
	f.server.Set("backoff", "demand")
	check("backoff")
	f.server.Set(probe, "cooldown")
	check("cooldown")
	f.server.Set(probe, "held-by-active-probe")
	check("backoff")
	f.server.Del("backoff")
	check("blocked")
}

func TestDemandLedgerSeparatesCreditsAttemptsAndRecovery(t *testing.T) {
	f := setup(t)
	r := sample("standby", 1, false)
	f.submit(r)
	f.finish(f.claim(), false, "cooldown")
	if s := f.status(); s.Targets[0].Reason != "cooldown" || s.StandbyRemaining != 1 {
		t.Fatal(s)
	}
	f.advance(time.Second)
	f.finish(f.claim(), false, "backoff")
	if s := f.status(); s.Targets[0].Reason != "backoff" || s.StandbyRemaining != 1 {
		t.Fatal(s)
	}
	f.advance(time.Second)
	f.finish(f.claim(), true, "stopped")
	if s := f.status().Targets[0]; s.Reason != "limit" || s.Checked != 1 || s.Dispatched != 1 || s.LastRecovery != "" {
		t.Fatal(s)
	}
	r = sample("new", 1, true)
	f.submit(r)
	f.finish(f.claim(), true, "healthy")
	var found bool
	for _, s := range f.status().Targets {
		if s.Model != "new" {
			continue
		}
		found = true
		if s.LastRecovery != "emergency" || s.RecoveredAtMs != f.now.UnixMilli() || s.Reisolated != nil {
			t.Fatal(s)
		}
	}
	if !found {
		t.Fatal("missing emergency confirmation")
	}
	snap, err := f.Snapshot(f.Context(), "other")
	if err != nil || len(snap.Targets) != 0 || len(snap.receipts) != 0 {
		t.Fatal(snap, err)
	}
	if err := snap.RefreshHealth(f.Context(), nil, "other"); err != nil {
		t.Fatal(err)
	}
}

func TestDemandLedgerRecordsOutboundAfterLastWaiterCancelled(t *testing.T) {
	f := setup(t)
	ticket := f.submit(sample("real", 2, true))
	l := f.claim()
	if err := f.Cancel(f.Context(), ticket); err != nil {
		t.Fatal(err)
	}
	f.finish(l, true, "healthy")
	s := f.status()
	if s.EmergencyRemaining != 11 || s.Targets[0].Dispatched != 1 || s.Targets[0].LastRecovery != "emergency" {
		t.Fatal(s)
	}
	if f.take() != nil {
		t.Fatal("cancelled search continued")
	}
}
