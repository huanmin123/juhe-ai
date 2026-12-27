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

func TestDemandEmergencyResumeSkipsBusySourcesAcrossSearches(t *testing.T) {
	f := setup(t)
	// One credit per search. Busy A is skipped on the first search and
	// busy C on the next. Cursor alone would send B twice before trying C.
	f.submit(sample("drain", 11, true))
	for range 11 {
		f.finish(f.claim(), true, "stopped")
	}
	r := sample("resume", 3, true)
	for i, want := range []string{"a001", "a000", "a002"} {
		if i > 0 {
			f.advance(5 * time.Minute)
		}
		f.submit(r)
		l := f.claim()
		index := 1
		if i == 2 {
			index = 0
		}
		if len(l.Ordered) <= index || l.Ordered[index].SourceID != want {
			t.Fatalf("search %d: want %s, got %+v", i+1, want, l.Ordered)
		}
		if err := f.Complete(f.Context(), l, l.Ordered[index], true, "stopped"); err != nil {
			t.Fatal(err)
		}
		if f.take() != nil {
			t.Fatal("search outlived its budget")
		}
	}
	for _, row := range f.status().Targets {
		if row.Model == r.Model && (row.Checked != 3 || row.Remaining != 0 || row.Dispatched != 1) {
			t.Fatal(row)
		}
	}
	f.advance(5 * time.Minute)
	f.submit(r)
	if l := f.claim(); len(l.Ordered) != 3 || l.Ordered[0].SourceID != "a000" {
		t.Fatalf("cycle did not restart: %+v", l.Ordered)
	}
}

func TestDemandEmergencyOnlyNewRequestCanRestartCycle(t *testing.T) {
	f := setup(t)
	r := sample("single", 1, true)
	for range 2 {
		f.submit(r)
		l := f.claim()
		if len(l.Ordered) != 1 {
			t.Fatal("single candidate never revisited")
		}
		f.finish(l, true, "stopped")
		f.advance(5 * time.Minute)
		if f.take() != nil {
			t.Fatal("refill started another search")
		}
	}
	r.Candidates = sample("single", 2, true).Candidates
	f.submit(r)
	l := f.claim()
	if len(l.Ordered) != 1 || l.Ordered[0].SourceID != "a001" {
		t.Fatalf("new candidate should be the only untried source: %+v", l.Ordered)
	}
	f.finish(l, true, "stopped")
	if f.take() != nil {
		t.Fatal("a single search wrapped and tried sources from the previous search")
	}
}

func TestDemandEmergencyConcurrentReservationStress(t *testing.T) {
	f := setup(t)
	ctx := f.Context()
	// All callers share a group across distinct store instances. Release each
	// wave together, then inspect the ledger before any worker can settle.
	burst := func(n int, work func(int)) {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Go(func() {
				<-start
				work(i)
			})
		}
		close(start)
		wg.Wait()
	}
	const models = 16
	burst(256, func(i int) {
		r := sample(fmt.Sprint(i%models), 3, true)
		r.RequestID = fmt.Sprint(i)
		if _, err := New(f.redis, "model-demand-test").Nominate(ctx, r); err != nil {
			t.Error(err)
		}
	})
	if rows := f.status().Targets; len(rows) != models {
		t.Fatalf("merged %d targets, want %d", len(rows), models)
	}
	var previous []*Lease
	for wave := range 6 {
		claims := make(chan *Lease, 32)
		burst(cap(claims), func(i int) {
			store := New(f.redis, "model-demand-test")
			if previous != nil {
				// A late refund must not replace the receipt of a real dispatch.
				if err := store.Complete(ctx, previous[i%2], Candidate{}, false, "blocked"); err != nil {
					t.Error(err)
				}
			}
			if l, err := store.Take(ctx); err != nil {
				t.Error(err)
			} else if l != nil {
				claims <- l
			}
		})
		if len(claims) != 2 {
			t.Fatalf("wave %d: got %d leases", wave, len(claims))
		}
		previous = []*Lease{<-claims, <-claims}
		if previous[0].target == previous[1].target {
			t.Fatal("duplicate work on the same target")
		}
		for _, l := range previous {
			if ok, err := f.Start(ctx, l); err != nil || !ok {
				t.Fatalf("start: %v %v", ok, err)
			}
		}
		if s := f.status(); s.EmergencyRunning != 2 || s.EmergencyRemaining != 10-2*wave {
			t.Fatalf("wave %d: running=%d remaining=%d", wave, s.EmergencyRunning, s.EmergencyRemaining)
		}
		burst(16, func(i int) {
			l := previous[i%2]
			if err := f.Complete(ctx, l, l.Ordered[0], true, "stopped"); err != nil {
				t.Error(err)
			}
		})
	}
	if f.take() != nil {
		t.Fatal("exceeded the shared emergency budget")
	}
	s := f.status()
	dispatched := 0
	for _, row := range s.Targets {
		dispatched += row.Dispatched
		if row.Dispatched > 1 {
			t.Fatalf("starved an untried waiting model: %+v", row)
		}
	}
	if s.EmergencyRemaining != 0 || s.EmergencyRunning != 0 || dispatched != 12 {
		t.Fatalf("remaining=%d running=%d dispatched=%d", s.EmergencyRemaining, s.EmergencyRunning, dispatched)
	}
	t.Logf("256 concurrent nominations, 16 models, 192 claims, 96 completions, 160 stale refunds: %d dispatches, peak reserved=2, remaining=%d", dispatched, s.EmergencyRemaining)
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

func TestDemandStandbyMetadataKeepsExhaustedPaths(t *testing.T) {
	f := setup(t)
	r := sample("mapped", 2, false)
	for i := range r.Candidates {
		r.Candidates[i].PathIdentity = "origin"
		r.Candidates[i].SourceConfigRevision = 10
	}
	f.submit(r)
	f.finish(f.claim(), true, "stopped")
	f.advance(time.Hour)
	r.Candidates[0].SourceConfigRevision++ // Notes only.
	r.Candidates[0].ConfigRevision++
	f.submit(r)
	l := f.take()
	if l == nil || len(l.Ordered) != 1 || l.Ordered[0].SourceID != "a001" {
		t.Fatalf("metadata reset the first candidate: %+v", l)
	}
	// Source a001 has already been tried by another group. The start
	// guard may run only after filtering out already exhausted candidates.
	for range 2 {
		if err := f.MarkExhausted(f.Context(), l, l.Ordered[0]); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := f.Start(f.Context(), l); err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.finish(l, false, "limit")
	if row := f.status().Targets[0]; row.Checked != 2 || row.Dispatched != 0 || row.Remaining != 0 {
		t.Fatal(row)
	}
	r.Candidates[0].PathIdentity = "different-connection"
	f.submit(r)
	if got := f.claim().Ordered; len(got) != 1 || got[0].SourceID != "a000" {
		t.Fatalf("changed path not distinguished: %+v", got)
	}
}
