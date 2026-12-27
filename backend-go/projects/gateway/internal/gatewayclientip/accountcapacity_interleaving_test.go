package gatewayclientip

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	"github.com/redis/go-redis/v9"
)

// A queued EVAL carries the client's timestamp sampled before the Redis call.
// Two clients 1 ms apart model the order seen by Redis at the minute boundary.
func capacityClient(t *testing.T, server *miniredis.Miniredis, now int64) *RedisAccountConcurrency {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), PoolSize: 8, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	tracker, err := NewRedisAccountConcurrency(RedisAccountConcurrencyOptions{
		Client: client, Namespace: "capacity-test", Clock: func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return tracker
}

// Saturate 24 slots before queuing 136 pollers. Half the cancellations lose
// their explicit departure, so only the waiter lease can let a probe proceed.
func TestRedisAccountConcurrencyCanceledQueue(t *testing.T) {
	s := miniredis.RunT(t)
	now := time.Unix(1_800_000_000, 0)
	s.SetTime(now)
	r := capacityClient(t, s, now.UnixMilli())
	ctx := t.Context()
	const id, limit = "source", 24
	key := r.keys.Account(id)
	acquire := func(i int, want bool) string {
		slot, err := r.AcquireAccountConcurrencyForWaiter(ctx, id, "text", 90_000, limit, limit, 0, fmt.Sprint(i))
		if err != nil || slot.Acquired != want {
			t.Errorf("poller %d: got %+v, err %v, want acquired=%v", i, slot, err, want)
		}
		return slot.Token
	}
	release := func(token string) {
		if err := r.ReleaseAccountConcurrency(ctx, id, "text", token); err != nil {
			t.Error(err)
		}
	}
	var holders []string
	for i := range limit {
		holders = append(holders, acquire(i, true))
	}
	var wg sync.WaitGroup
	for i := limit; i < 160; i++ {
		wg.Go(func() { acquire(i, false) })
	}
	wg.Wait()
	if count, err := r.client.ZCard(ctx, key+":waiters").Result(); err != nil || count != 136 {
		t.Fatalf("queued=%d err=%v", count, err)
	}
	for i := limit; i < limit+16; i++ {
		if err := r.LeaveAccountWait(ctx, id, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, token := range holders {
		release(token)
	}
	for i := limit + 32; i < 160; i++ {
		release(acquire(i, true))
	}
	if total := r.CurrentAccountConcurrency(id, ""); total != 0 {
		t.Fatalf("leaked business slots=%d", total)
	}
	if count, err := r.client.ZCard(ctx, key+":waiters").Result(); err != nil || count != 16 {
		t.Fatalf("lost departures=%d err=%v", count, err)
	}
	probe := func(want bool) {
		t.Helper()
		slot, err := r.keys.Acquire(ctx, r.client, accountcapacity.Request{AccountID: id, Lane: "text",
			Token: "probe", TTLms: 90_000, TotalLimit: limit, Automatic: true, NowMs: now.UnixMilli()})
		if err != nil || slot.Acquired != want {
			t.Fatalf("probe: got %+v, err %v, want acquired=%v", slot, err, want)
		}
	}
	probe(false)
	s.FastForward(time.Second)
	s.SetTime(now.Add(time.Second))
	probe(true)
}

func TestRedisAccountConcurrencyDelayedWindow(t *testing.T) {
	s := miniredis.RunT(t)
	old, current := capacityClient(t, s, 1_859_999), capacityClient(t, s, 1_860_000)
	ctx := t.Context()
	const reset = 1_920_000
	for _, op := range []string{"refund", "probe", "retry", "read"} {
		t.Run(op, func(t *testing.T) {
			first, err := old.AcquireAccountConcurrency(ctx, op, "text", 90_000, 4, 4, 1)
			if err != nil || !first.Acquired || first.RPMResetAtMs != 1_860_000 {
				t.Fatalf("old minute: %+v, %v", first, err)
			}
			next, err := current.AcquireAccountConcurrency(ctx, op, "text", 90_000, 4, 4, 1)
			if err != nil || !next.Acquired || next.RPMResetAtMs != reset {
				t.Fatalf("new minute: %+v, %v", next, err)
			}
			switch op {
			case "refund":
				if err := old.ReleaseAccountConcurrencyUnusedRPM(ctx, op, "text", first.Token, first.RPMResetAtMs); err != nil {
					t.Fatal(err)
				}
			case "probe":
				out, err := old.keys.Acquire(ctx, old.client, accountcapacity.Request{
					AccountID: op, Lane: "text", Token: "late", TTLms: 90_000, TotalLimit: 4,
					Automatic: true, RPMLimit: 1, NowMs: old.clock(), ClockOverride: "1859999",
				})
				if err != nil || out.Acquired || out.RPMResetAtMs != reset {
					t.Errorf("delayed probe: %+v, %v", out, err)
				}
			case "retry":
				if ok, used, end, err := old.ConsumeRPM(ctx, op, 1); err != nil || ok || used != 1 || end != reset {
					t.Errorf("delayed consume: %v %d %d, %v", ok, used, end, err)
				}
			case "read":
				state := old.CurrentAccountRPM(op)
				all, err := old.LoadAccountRPMByID(ctx, []string{op})
				if err != nil || state.Used != 1 || state.ResetAtMs != reset || all[op] != state {
					t.Errorf("delayed read: %+v %+v, %v", state, all, err)
				}
			}
			if ok, used, end, err := current.ConsumeRPM(ctx, op, 1); err != nil || ok || used != 1 || end != reset {
				t.Fatalf("new minute was reopened: allowed=%v used=%d reset=%d err=%v", ok, used, end, err)
			}
		})
	}
	t.Run("refund_observed_minute", func(t *testing.T) {
		const id = "partial"
		if ok, _, _, err := current.ConsumeRPM(ctx, id, 2); err != nil || !ok {
			t.Fatalf("new minute: allowed=%v err=%v", ok, err)
		}
		slot, err := old.AcquireAccountConcurrency(ctx, id, "text", 90_000, 1, 1, 2)
		if err != nil || !slot.Acquired || slot.RPMResetAtMs != reset || slot.RPMCurrent != 2 {
			t.Fatalf("delayed acquire: %+v, %v", slot, err)
		}
		if err := old.ReleaseAccountConcurrencyUnusedRPM(ctx, id, "text", slot.Token, slot.RPMResetAtMs); err != nil {
			t.Fatal(err)
		}
		if got := current.CurrentAccountRPM(id); got.Used != 1 || got.ResetAtMs != reset {
			t.Fatalf("same-window refund: %+v", got)
		}
	})
}

func TestRedisAccountConcurrencyProbeContention(t *testing.T) {
	s := miniredis.RunT(t)
	ctx := t.Context()
	const now, callers, limit = 1_860_000, 256, 40
	clients := []*RedisAccountConcurrency{capacityClient(t, s, now), capacityClient(t, s, now)}
	type admission struct {
		probe bool
		slot  accountcapacity.Outcome
	}
	for _, rpm := range []int{1, 17, 100} {
		t.Run(fmt.Sprintf("rpm-%d", rpm), func(t *testing.T) {
			id := t.Name()
			var wg sync.WaitGroup
			start := make(chan struct{})
			results := make(chan admission, callers)
			for i := range callers {
				wg.Go(func() {
					r := clients[i%2]
					<-start
					probe := i%4 < 2
					out, err := r.keys.Acquire(ctx, r.client, accountcapacity.Request{
						AccountID: id, Lane: "text", Token: fmt.Sprint(i), TTLms: 90_000,
						TotalLimit: limit, LaneLimit: limit, RPMLimit: int64(rpm),
						NowMs: now, ClockOverride: "1860000", Automatic: probe,
					})
					if err != nil {
						t.Error(err)
					} else if out.Acquired {
						results <- admission{probe, out}
					}
				})
			}
			close(start)
			wg.Wait()
			close(results)
			got := len(results)
			r := clients[0]
			if used := r.CurrentAccountRPM(id).Used; got != min(rpm, limit) || used != got || r.CurrentAccountConcurrency(id, "") != got {
				t.Fatalf("admitted=%d rpm=%d active=%d", got, used, r.CurrentAccountConcurrency(id, ""))
			}
			probes, retained := 0, 0
			for a := range results {
				if a.probe {
					probes++
				}
				// Keep one real charge so clamping at zero cannot hide duplicate refunds.
				unused := a.probe || retained != 0
				if !unused {
					retained++
				}
				for _, c := range clients {
					wg.Go(func() {
						release := accountcapacity.Release{AccountID: id, Member: "text:" + a.slot.Token,
							NowMs: now, Unused: unused}
						if unused {
							release.RefundResetAtMs = a.slot.RPMResetAtMs
						}
						if a.probe {
							release.AutoTTLms = 90_000
						}
						if err := c.keys.Release(ctx, c.client, release); err != nil {
							t.Error(err)
						}
					})
				}
			}
			wg.Wait()
			total, lane, used := r.CurrentAccountConcurrency(id, ""), r.CurrentAccountConcurrency(id, "text"), r.CurrentAccountRPM(id).Used
			t.Logf("callers=%d admitted=%d automatic=%d duplicate refunds=%d remaining total/lane/rpm=%d/%d/%d", callers, got, probes, got-retained, total, lane, used)
			if probes > 1 || total != 0 || lane != 0 || used != retained || s.Exists(r.keys.Account(id)+":probe") {
				t.Fatal("invalid mixed admission or release")
			}
		})
	}
}
