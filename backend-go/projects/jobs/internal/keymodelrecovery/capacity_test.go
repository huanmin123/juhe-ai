package keymodelrecovery

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	"github.com/redis/go-redis/v9"
)

type capacityFixture struct {
	t       *testing.T
	server  *miniredis.Miniredis
	now     time.Time
	workers [2]*ProbeCapacity
}

func newCapacityFixture(t *testing.T) *capacityFixture {
	f := &capacityFixture{t: t, server: miniredis.RunT(t), now: time.Unix(1_800_000_000, 0)}
	f.server.SetTime(f.now)
	for i := range f.workers {
		client := redis.NewClient(&redis.Options{Addr: f.server.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		f.workers[i] = NewProbeCapacity(&RedisStore{client: client}, "juhe-ai:devtest")
		f.workers[i].now = func() time.Time { return f.now }
	}
	if key := f.workers[0].keys.Account("src"); key != "juhe-ai:{devtest:concurrency}:gateway-account-concurrency:account-concurrency:src" {
		t.Fatalf("gateway key mismatch %s", key)
	}
	return f
}

func (f *capacityFixture) advance(d time.Duration) {
	f.now = f.now.Add(d)
	f.server.FastForward(d)
	f.server.SetTime(f.now)
}

func (f *capacityFixture) probe(worker int, limit, rpm int64, want bool) *ProbeCapacityLease {
	f.t.Helper()
	lease, err := f.workers[worker].TryAcquire(context.Background(), "src", limit, rpm)
	if err != nil || (lease != nil) != want {
		f.t.Fatalf("probe admitted=%t want=%t err=%v", lease != nil, want, err)
	}
	return lease
}

func (f *capacityFixture) business(token string, limit, rpm int64, want bool) {
	f.t.Helper()
	w := f.workers[1]
	out, err := w.keys.Acquire(context.Background(), w.client, accountcapacity.Request{
		AccountID: "src", Lane: "text", Token: token, WaiterID: token, TTLms: 90000, TotalLimit: limit, LaneLimit: limit,
		RPMLimit: rpm, NowMs: f.now.UnixMilli(),
	})
	if err != nil || out.Acquired != want {
		f.t.Fatalf("business=%s got=%+v want=%t err=%v", token, out, want, err)
	}
}

func TestProbeCapacitySharesLimitsAndYieldsToWaitingBusiness(t *testing.T) {
	f := newCapacityFixture(t)
	ctx := context.Background()
	w := f.workers[1]
	f.business("first", 1, 2, true)
	f.probe(0, 1, 2, false)
	f.business("waiting", 1, 2, false)
	if err := w.keys.Release(ctx, w.client, accountcapacity.Release{AccountID: "src", Member: "text:first", NowMs: f.now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	f.probe(0, 1, 2, false) // last foreground rejection is still waiting to retry
	f.advance(time.Second)
	lease := f.probe(0, 1, 2, true)
	f.business("during-probe", 1, 2, false)
	f.advance(time.Second)
	if err := lease.Finish(ctx, true, true); err != nil {
		t.Fatal(err)
	}
	f.advance(9 * time.Second)
	f.probe(0, 1, 2, false) // slot and cooldown clear; same RPM bucket is still full
	f.business("rpm", 1, 2, false)
	f.advance(time.Minute)
	f.probe(1, 1, 2, true)
}

func TestProbeCapacityCooldownAcrossWorkersAndModels(t *testing.T) {
	f := newCapacityFixture(t)
	ctx := context.Background()
	lease := f.probe(0, 2, 0, true)
	f.probe(1, 2, 0, false)
	f.business("during", 2, 0, true)
	f.advance(30 * time.Second)
	if err := lease.Finish(ctx, true, true); err != nil {
		t.Fatal(err)
	}
	f.business("immediate", 2, 0, true)
	f.advance(270*time.Second - time.Millisecond)
	f.probe(1, 2, 0, false)
	f.advance(time.Millisecond)
	second := f.probe(1, 2, 0, true)
	if err := lease.Finish(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	f.probe(0, 2, 0, false) // late completion cannot delete the new owner's guard
	if err := second.Finish(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	f.probe(0, 2, 0, true)
}

func TestProbeCapacityUnknownHoldsUntilLeaseExpiry(t *testing.T) {
	f := newCapacityFixture(t)
	lease := f.probe(0, 1, 0, true)
	f.advance(5 * time.Second)
	if err := lease.Finish(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	f.advance(85*time.Second - time.Millisecond)
	f.business("too-early", 1, 0, false)
	f.advance(time.Millisecond)
	f.business("after-lease", 1, 0, true)
	f.advance(810*time.Second - time.Millisecond)
	f.probe(1, 1, 0, false)
	f.advance(time.Millisecond)
	f.probe(1, 1, 0, true)
}

func TestProbeCapacityConcurrentAndUnusedRefund(t *testing.T) {
	f := newCapacityFixture(t)
	ctx := context.Background()
	const count = 100
	type result struct {
		lease *ProbeCapacityLease
		err   error
	}
	results := make(chan result, count)
	start := make(chan struct{})
	for i := range count {
		go func(w *ProbeCapacity) {
			<-start
			lease, err := w.TryAcquire(ctx, "src", 100, 100)
			results <- result{lease, err}
		}(f.workers[i%2])
	}
	close(start)
	var winner *ProbeCapacityLease
	for range count {
		r := <-results
		if r.err != nil {
			t.Error(r.err)
		}
		if r.lease != nil {
			if winner != nil {
				t.Error("duplicate probe admitted")
			}
			winner = r.lease
		}
	}
	if winner == nil {
		t.Fatal("no admission")
	}
	key := f.workers[0].keys.Account("src")
	if got := f.server.HGet(key, "rpm_count"); got != "1" {
		t.Fatalf("rpm before return %s", got)
	}
	f.advance(time.Second)
	if err := winner.Finish(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	f.probe(1, 1, 1, true)
	if got := f.server.HGet(key, "rpm_count"); got != "1" {
		t.Fatalf("rpm after replacement %s", got)
	}
}

func (f *capacityFixture) releaseBusiness(token string) {
	f.t.Helper()
	w := f.workers[1]
	err := w.keys.Release(context.Background(), w.client, accountcapacity.Release{
		AccountID: "src", Member: "text:" + token, NowMs: f.now.UnixMilli(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// MM-AC-09: A2 was already waiting when B entered. Later A3 cannot starve
// B, and once B gets its one turn it cannot take a second slot before A3.
func TestProbeCapacityEmergencyOrderAcrossWorkers(t *testing.T) {
	f := newCapacityFixture(t)
	ctx := context.Background()
	f.business("A1", 1, 0, true)
	f.business("A2", 1, 0, false)
	until := time.Now().Add(5 * time.Second)
	f.workers[1].hasWaiters = func(context.Context) (bool, error) { return true, nil }
	rounds := 0
	f.workers[0].hasWaiters = func(context.Context) (bool, error) {
		rounds++
		switch rounds {
		case 2:
			f.releaseBusiness("A1")
			f.business("A3", 1, 0, false)
			f.probe(1, 1, 0, false)
			if got, err := f.workers[1].TryAcquireEmergency(ctx, "src", 1, 0, until); err != nil || got != nil {
				t.Fatalf("second emergency took the first turn: %v, %v", got, err)
			}
		case 3:
			f.business("A2", 1, 0, true)
			f.business("A3", 1, 0, false)
			f.releaseBusiness("A2")
			f.business("A3", 1, 0, false)
		}
		return true, nil
	}
	lease, err := f.workers[0].TryAcquireEmergency(ctx, "src", 1, 0, until)
	if err != nil || lease == nil || rounds != 3 {
		t.Fatalf("emergency got %v after %d polls: %v", lease, rounds, err)
	}
	f.advance(100 * time.Millisecond)
	if err := lease.Finish(ctx, true, true); err != nil {
		t.Fatal(err)
	}
	if next, err := f.workers[1].TryAcquireEmergency(ctx, "src", 1, 0, until); err != nil || next != nil {
		t.Fatalf("second emergency bypassed cooldown: %v, %v", next, err)
	}
	f.business("A3", 1, 0, true)
}

func TestProbeCapacityEmergencyWithdrawalAndSpareCapacity(t *testing.T) {
	f := newCapacityFixture(t)
	f.business("A1", 2, 0, true)
	f.business("A2", 2, 0, true)
	polls := 0
	f.workers[0].hasWaiters = func(context.Context) (bool, error) {
		polls++
		if polls == 1 {
			return true, nil
		}
		f.releaseBusiness("A1")
		f.releaseBusiness("A2")
		f.business("free", 2, 0, true)
		f.business("blocked", 2, 0, false)
		return false, nil
	}
	got, err := f.workers[0].TryAcquireEmergency(context.Background(), "src", 2, 0, time.Now().Add(5*time.Second))
	if err != nil || got != nil || polls != 2 {
		t.Fatalf("did not withdraw on lost audience: got=%v err=%v polls=%d", got, err, polls)
	}
	f.business("blocked", 2, 0, true)
}

func TestProbeCapacityEmergencyExpiryAndNoWait(t *testing.T) {
	f := newCapacityFixture(t)
	ctx := context.Background()
	w := f.workers[0]
	f.business("active", 1, 0, true)
	if got, err := w.TryAcquireEmergency(ctx, "src", 1, 0, time.Time{}); err != nil || got != nil {
		t.Fatalf("no deadline must not queue: %v %v", got, err)
	}
	w.hasWaiters = func(context.Context) (bool, error) { return true, nil }
	if got, err := w.TryAcquireEmergency(ctx, "src", 1, 0, time.Now().Add(40*time.Millisecond)); err != nil || got != nil {
		t.Fatalf("expired request: %v %v", got, err)
	}
	f.releaseBusiness("active")
	f.business("next", 1, 0, true)
	f.releaseBusiness("next")
	f.business("spent", 1, 1, true)
	f.releaseBusiness("spent")
	if got, err := w.TryAcquireEmergency(ctx, "src", 1, 1, time.Now().Add(5*time.Second)); err != nil || got != nil {
		t.Fatalf("exhausted RPM should defer: %v %v", got, err)
	}
	if f.server.Exists(w.keys.Account("src") + ":emergency") {
		t.Fatal("orphan emergency blocked normal business")
	}
}
