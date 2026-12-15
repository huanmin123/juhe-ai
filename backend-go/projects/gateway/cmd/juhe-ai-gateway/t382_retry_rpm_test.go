package main

import (
	"context"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	redis "github.com/redis/go-redis/v9"
)

type t382Clock struct{ nowMs *int64 }

func (c t382Clock) Now() time.Time { return time.UnixMilli(*c.nowMs) }

func TestT382RetryRPMAdapters(t *testing.T) {
	for _, driver := range []string{"memory", "redis"} {
		for _, scenario := range []string{"same-new-window", "cross-window", "zero", "normal-release"} {
			t.Run(driver+"/"+scenario, func(t *testing.T) {
				now := int64(1_800_000)
				var tracker accountConcurrencyTracker
				if driver == "memory" {
					tracker = gatewayclientip.NewMemoryAccountConcurrency(t382Clock{&now})
				} else {
					server := miniredis.RunT(t)
					client := redis.NewClient(&redis.Options{Addr: server.Addr()})
					t.Cleanup(func() { _ = client.Close() })
					var err error
					tracker, err = gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{Client: client, Namespace: "t382-rpm", Clock: func() int64 { return now }})
					if err != nil {
						t.Fatal(err)
					}
				}
				store := newChainConcurrencyStore(tracker)
				ctx := context.Background()
				slot, err := store.TryAcquireAsync(ctx, "account", 1, gatewaydispatchAcquireOptions())
				if err != nil || !slot.Acquired || slot.ReleaseUnusedRetryRPM == nil {
					t.Fatalf("acquire: %+v, %v", slot, err)
				}
				// 先跨窗，再续次消费，证明退还使用续次窗口而非占槽窗口。
				now += 60_000
				allowed, _, reset, err := store.ConsumeRPM(ctx, "account", 2)
				if err != nil || !allowed || reset == slot.RPMResetAtMs {
					t.Fatalf("consume: %v %d %v", allowed, reset, err)
				}
				want := 0
				switch scenario {
				case "cross-window":
					now += 60_000
					allowed, _, _, err = store.ConsumeRPM(ctx, "account", 2)
					if err != nil || !allowed {
						t.Fatalf("new-window consume: %v %v", allowed, err)
					}
					want = 1
				case "zero":
					reset = 0
					want = 1
				case "normal-release":
					slot.Release()
					want = 1
				}
				slot.ReleaseUnusedRetryRPM(reset)
				slot.ReleaseUnusedRetryRPM(reset)
				slot.ReleaseUnused()
				slot.Release()
				if got := tracker.CurrentAccountRPM("account").Used; got != want {
					t.Fatalf("RPM = %d, want %d", got, want)
				}
				if got := tracker.CurrentAccountConcurrency("account", ""); got != 0 {
					t.Fatalf("concurrency = %d", got)
				}
			})
		}
	}
}

func TestT382RetryRPMReservationRoundTrip(t *testing.T) {
	for _, take := range []bool{false, true} {
		t.Run(map[bool]string{false: "abort", true: "take"}[take], func(t *testing.T) {
			now := int64(1_800_000)
			tracker := gatewayclientip.NewMemoryAccountConcurrency(t382Clock{&now})
			store := newChainConcurrencyStore(tracker)
			loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
			loop.c.engine.Concurrency = store
			ctx := context.Background()
			reservation, err := gatewayhotquality.ReserveSpeedFirstCutoverTarget(ctx, gatewayhotquality.SpeedFirstCutoverReservationInput{
				Targets:      []gatewayhotquality.GatewayAccountConcurrencyLimitIdentity{{ID: "account", ConcurrencyLimit: 1}},
				Lane:         gatewayhotquality.AccountConcurrencyLaneText,
				SlotAcquirer: loop.speedFirstSlotAcquirer(loop.current, []gatewaydispatch.AccountCandidate{{ID: "account", RPMLimit: 2}}),
			})
			if err != nil || reservation == nil {
				t.Fatalf("reserve: %v", err)
			}
			if !take {
				reservation.Abort()
				reservation.Abort()
				if got := tracker.CurrentAccountRPM("account").Used; got != 0 {
					t.Fatalf("abort RPM = %d", got)
				}
			} else {
				slot, ok := speedFirstReservationHandleOf(reservation).TakeForAccount(gatewaydispatch.AccountCandidate{ID: "account"})
				if !ok || slot.ReleaseUnusedRetryRPM == nil {
					t.Fatal("take missing retry refund")
				}
				reservation.Abort()
				allowed, _, reset, err := store.ConsumeRPM(ctx, "account", 2)
				if err != nil || !allowed {
					t.Fatalf("consume: %v %v", allowed, err)
				}
				slot.ReleaseUnusedRetryRPM(reset)
				slot.Release()
				slot.ReleaseUnused()
				reservation.Abort()
				if got := tracker.CurrentAccountRPM("account").Used; got != 1 {
					t.Fatalf("take RPM = %d", got)
				}
			}
			if got := tracker.CurrentAccountConcurrency("account", ""); got != 0 {
				t.Fatalf("concurrency = %d", got)
			}
		})
	}
}
