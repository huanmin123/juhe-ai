package modeldemand

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type fixture struct {
	*testing.T
	*Store
	now    time.Time
	server *miniredis.Miniredis
}

func setup(t *testing.T) *fixture {
	t.Helper()
	server := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	now := time.Now().UTC()
	server.SetTime(now)
	return &fixture{t, New(c, "model-demand-test"), now, server}
}
func (f *fixture) advance(d time.Duration) {
	f.now = f.now.Add(d)
	f.server.FastForward(d)
	f.server.SetTime(f.now)
}
func sample(model string, n int, emergency bool) Request {
	req := Request{GroupID: "group", Model: model, Family: "responses", Emergency: emergency}
	for i := 0; i <= n; i++ {
		id := fmt.Sprintf("a%03d", i)
		c := Candidate{AccountID: id, SourceID: id, UpstreamModel: model, Mode: "responses_json", ConfigRevision: 1, DispatchRevision: 1}
		if i == n {
			if !emergency {
				req.Healthy = []Candidate{c}
			}
		} else {
			req.Candidates = append(req.Candidates, c)
		}
	}
	if emergency {
		req.WaitUntil = time.Now().Add(time.Minute)
	}
	return req
}
func (f *fixture) submit(req Request) Ticket {
	f.Helper()
	ticket, err := f.Nominate(f.Context(), req)
	if err != nil {
		f.Fatal(err)
	}
	return ticket
}
func (f *fixture) take() *Lease {
	f.Helper()
	l, err := f.Take(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	return l
}
func (f *fixture) claim() *Lease {
	f.Helper()
	l := f.take()
	if l == nil {
		f.Fatal("missing lease")
	}
	if ok, err := f.Start(f.Context(), l); !ok || err != nil {
		f.Fatalf("cannot start: %v", err)
	}
	return l
}
func (f *fixture) finish(l *Lease, sent bool, reason string) {
	f.Helper()
	var c Candidate
	if len(l.Ordered) > 0 {
		c = l.Ordered[0]
	}
	if err := f.Complete(f.Context(), l, c, sent, reason); err != nil {
		f.Fatal(err)
	}
}
func (f *fixture) status() GroupSnapshot {
	f.Helper()
	snapshot, err := f.Snapshot(f.Context(), "group")
	if err != nil {
		f.Fatal(err)
	}
	return snapshot
}

func TestDemandStandbyMergeAndRefund(t *testing.T) {
	f := setup(t)
	r := sample("one", 3, false)
	for i := 0; i < 100; i++ {
		f.submit(r)
	}
	l := f.claim()
	if f.take() != nil {
		t.Fatal("duplicate reservation")
	}
	f.finish(l, false, "blocked")
	f.finish(l, false, "blocked")
	if f.status().StandbyRemaining != 1 {
		t.Fatal("blocked reservation charged")
	}
	f.advance(time.Second)
	f.finish(f.claim(), true, "stopped")
	if f.status().StandbyRemaining != 0 {
		t.Fatal("attempt was free")
	}
	f.advance(time.Hour)
	if f.take() != nil {
		t.Fatal("one nomination caused multiple attempts")
	}
	f.submit(r)
	l = f.claim()
	if l.Ordered[0].SourceID != "a001" {
		t.Fatalf("cursor lost: %v", l.Ordered)
	}
	f.submit(r)
	f.finish(l, true, "stopped")
	f.advance(time.Hour)
	l = f.claim()
	if l.Ordered[0].SourceID != "a002" {
		t.Fatal("demand arriving after launch lost")
	}
	f.finish(l, true, "stopped")
	f.advance(time.Hour)
	f.submit(r)
	l = f.claim()
	if len(l.Ordered) != 0 {
		t.Fatal("exhausted candidates revived")
	}
	f.finish(l, false, "exhausted")
	r.Candidates[0].ConfigRevision++
	f.submit(r)
	if got := f.claim().Ordered; len(got) != 1 || got[0].SourceID != "a000" {
		t.Fatalf("changed generation: %v", got)
	}
}

func TestDemandStandbyRotation(t *testing.T) {
	f := setup(t)
	var requests []Request
	for i := 0; i < 9; i++ {
		r := sample(fmt.Sprint(i), 18, false)
		requests = append(requests, r)
		if i > 0 {
			if err := f.SetPriority(f.Context(), "group", r.Model, r.Family, true); err != nil {
				t.Fatal(err)
			}
		}
		f.submit(r)
	}
	counts := map[string]int{}
	for i := 0; i < 144; i++ {
		if i%24 == 0 {
			for _, r := range requests {
				f.submit(r)
			}
		}
		l := f.claim()
		counts[l.Request.Model]++
		f.finish(l, true, "stopped")
		f.submit(l.Request)
		f.advance(time.Hour)
	}
	if counts["0"] != 8 {
		t.Fatal(counts)
	}
	for i := 1; i <= 8; i++ {
		if counts[fmt.Sprint(i)] != 17 {
			t.Fatal(counts)
		}
	}
	if status := f.status(); status.Version != 8 || len(status.Priority) != 8 {
		t.Fatal(status)
	}
}

func TestDemandEmergencySharedBalanceAndResume(t *testing.T) {
	f := setup(t)
	r := sample("zero", 99, true)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Go(func() {
			if _, err := New(f.redis, "model-demand-test").Nominate(f.Context(), r); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := 0; i < 12; i++ {
		l := f.claim()
		if f.take() != nil || l.Ordered[0].SourceID != fmt.Sprintf("a%03d", i) {
			t.Fatal("incorrect rotation", i)
		}
		f.finish(l, true, "stopped")
	}
	snap := f.status()
	if snap.EmergencyRemaining != 0 || snap.Targets[0].Checked != 12 || snap.Targets[0].Remaining != 87 || snap.EmergencyRefillAtMs != f.now.Add(5*time.Minute).UnixMilli() {
		t.Fatal(snap)
	}
	if f.submit(r).round != "" {
		t.Fatal("waiting for future refill")
	}
	f.advance(5 * time.Minute)
	if f.take() != nil {
		t.Fatal("refill woke an expired request")
	}
	ticket := f.submit(r)
	l := f.claim()
	if l.Ordered[0].SourceID != "a012" {
		t.Fatal("reset cursor")
	}
	f.finish(l, true, "healthy")
	if ok, err := f.Wait(f.Context(), ticket); err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.advance(48 * time.Hour)
	if f.take() != nil || f.status().EmergencyRemaining != 12 {
		t.Fatal("refill reused old demand")
	}
}

func TestDemandEmergencyParallelAndCancelled(t *testing.T) {
	f := setup(t)
	a := sample("a", 4, true)
	w1, w2 := f.submit(a), f.submit(a)
	f.submit(sample("b", 4, true))
	f.submit(sample("c", 4, true))
	first, second := f.claim(), f.claim()
	if f.take() != nil || f.status().EmergencyRunning != 2 {
		t.Fatal("emergency concurrency limit")
	}
	ctx := f.WithWaiters(f.Context(), first)
	for _, w := range []Ticket{w1, w2} {
		if ok, err := HasWaiters(ctx); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if err := f.Cancel(f.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := HasWaiters(ctx); err != nil || ok {
		t.Fatal(ok, err)
	}
	if f.take() != nil {
		t.Fatal("cancellation released an occupied slot")
	}
	f.finish(first, true, "stopped")
	if l := f.claim(); l.Request.Model != "c" {
		t.Fatal("starved waiting target")
	}
	f.finish(second, false, "blocked")
	f.finish(second, false, "blocked")
	if snap := f.status(); snap.EmergencyRemaining != 10 {
		t.Fatal(snap)
	}
}

func TestDemandExpiryAndNoWait(t *testing.T) {
	f := setup(t)
	r := sample("one", 4, false)
	f.submit(r)
	f.advance(48 * time.Hour)
	if f.take() != nil {
		t.Fatal("expired standby")
	}
	f.submit(r)
	f.advance(48*time.Hour - time.Minute)
	f.finish(f.claim(), true, "stopped")
	r = sample("two", 4, true)
	r.WaitUntil = time.Time{}
	f.submit(r)
	f.finish(f.claim(), true, "stopped")
	if f.take() != nil || f.status().EmergencyRemaining != 11 {
		t.Fatal("background request expanded")
	}
}

func TestDemandFirstSourceCoalescesAcrossModelsAndGroups(t *testing.T) {
	f := setup(t)
	for i := 0; i < 100; i++ {
		r := sample(fmt.Sprint(i), 1, false)
		r.GroupID = fmt.Sprint(i)
		r.FirstSource = true
		if err := f.Assist(f.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	f.finish(f.claim(), true, "healthy")
	if f.take() != nil {
		t.Fatal("one probe per unverified model")
	}
}

func TestDemandNewAudienceDoesNotExtendExistingSearch(t *testing.T) {
	f := setup(t)
	r := sample("one", 3, true)
	r.WaitUntil = time.Now().Add(3 * time.Second)
	first := f.submit(r)
	l := f.claim()
	f.advance(2 * time.Second)
	r.WaitUntil = time.Now().Add(2 * time.Minute)
	second := f.submit(r)
	if first.round != second.round {
		t.Fatal("concurrent requests did not merge")
	}
	f.advance(2 * time.Second)
	if ok, err := HasWaiters(f.WithWaiters(f.Context(), l)); err != nil || ok {
		t.Fatal(ok, err)
	}
	f.finish(l, true, "stopped")
	if f.take() != nil || f.status().EmergencyRemaining != 11 {
		t.Fatal("caller extended original search")
	}
}

func TestDemandSupersededAndLostLeases(t *testing.T) {
	f := setup(t)
	r := sample("one", 3, false)
	f.submit(r)
	standby := f.take()
	r.Emergency = true
	r.Healthy = nil
	r.WaitUntil = time.Now().Add(2 * time.Minute)
	f.submit(r)
	if ok, err := f.Start(f.Context(), standby); ok || err != nil {
		t.Fatal("obsolete standby started", err)
	}
	f.finish(standby, false, "stopped")
	abandoned := f.claim()
	f.advance(46 * time.Second)
	if f.take() != nil {
		t.Fatal("abandoned reservation was blindly repeated")
	}
	f.submit(r)
	replacement := f.claim()
	f.finish(abandoned, false, "blocked")
	if s := f.status(); s.EmergencyRemaining != 10 || s.EmergencyRunning != 1 || s.StandbyRemaining != 1 {
		t.Fatal(s)
	}
	f.finish(replacement, true, "healthy")
}

func TestDemandStandbyCannotBeRevivedByPriorityChange(t *testing.T) {
	f := setup(t)
	r := sample("one", 1, false)
	f.submit(r)
	f.finish(f.claim(), true, "stopped")
	f.advance(30 * 24 * time.Hour)
	if err := f.SetPriority(f.Context(), r.GroupID, r.Model, r.Family, true); err != nil {
		t.Fatal(err)
	}
	f.submit(r)
	l := f.claim()
	if len(l.Ordered) != 0 {
		t.Fatal("priority or demand expiry reset consumed attempts")
	}
	f.finish(l, false, "exhausted")
	r.Candidates[0].LastSuccessAt = f.now
	f.submit(r)
	if len(f.claim().Ordered) != 1 {
		t.Fatal("new successful evidence was ignored")
	}
}
