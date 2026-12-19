package main

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

// TestChainConcurrencyStoreRedisCrossInstance 验证生产接线后的多副本语义：
// 两个 gateway 适配器共享同一 Redis 计数，第二个实例能看到第一个实例的槽。
func TestChainConcurrencyStoreRedisCrossInstance(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	newStore := func() *chainConcurrencyStore {
		tracker, err := gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{
			Client:    client,
			Namespace: "chain-concurrency-test",
		})
		if err != nil {
			t.Fatalf("NewRedisAccountConcurrency: %v", err)
		}
		return newChainConcurrencyStore(tracker)
	}
	storeA := newStore()
	storeB := newStore()
	ctx := context.Background()

	slotA, err := storeA.TryAcquireAsync(ctx, "acc-cross", 1, gatewaydispatchAcquireOptions())
	if err != nil || !slotA.Acquired || slotA.Current != 1 {
		t.Fatalf("A 首次占位失败: slot=%+v err=%v", slotA, err)
	}
	slotB, err := storeB.TryAcquireAsync(ctx, "acc-cross", 1, gatewaydispatchAcquireOptions())
	if err != nil {
		t.Fatalf("B 占位返回错误: %v", err)
	}
	if slotB.Acquired || slotB.Current != 1 {
		t.Fatalf("B 必须看到 A 的占槽并拒绝: %+v", slotB)
	}
	slotA.Release()

	slotB, err = storeB.TryAcquireAsync(ctx, "acc-cross", 1, gatewaydispatchAcquireOptions())
	if err != nil || !slotB.Acquired || slotB.Current != 1 {
		t.Fatalf("A 释放后 B 应占位成功: slot=%+v err=%v", slotB, err)
	}
	slotB.Release()
}

func gatewaydispatchAcquireOptions() gatewaydispatch.AccountConcurrencyAcquireOptions {
	return gatewaydispatch.AccountConcurrencyAcquireOptions{
		Lane:     gatewayclientip.AccountConcurrencyLaneText,
		RPMLimit: 2,
	}
}

func TestChainConcurrencyInstanceExpiry(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()
	newStore := func() *chainConcurrencyStore {
		tracker, err := gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{Client: client, Namespace: "owner-expiry"})
		if err != nil {
			t.Fatal(err)
		}
		return newChainConcurrencyStore(tracker)
	}
	start := time.Now()
	server.SetTime(start)
	a, b := newStore(), newStore()
	ctx := context.Background()
	acquire := func(store *chainConcurrencyStore) gatewaydispatch.ConcurrencySlot {
		slot, err := store.TryAcquireAsync(ctx, "owner-test", 2, gatewaydispatch.AccountConcurrencyAcquireOptions{Lane: "text"})
		if err != nil || !slot.Acquired {
			t.Fatalf("acquire: %+v %v", slot, err)
		}
		return slot
	}
	orphan, live := acquire(a), acquire(b)
	a.stopHeartbeats()
	defer b.stopHeartbeats()
	defer orphan.Release()
	defer live.Release()
	for sec := 20; sec <= 80; sec += 20 {
		server.SetTime(start.Add(time.Duration(sec) * time.Second))
		orphan.Refresh() // 停机后晚到的 WS ping 也不得再续租。
		live.Refresh()
	}
	server.SetTime(start.Add(91 * time.Second))
	if counts, err := b.LoadCurrentAsync(ctx, []string{"owner-test"}); err != nil || counts["owner-test"] != 1 {
		t.Fatalf("orphan not reclaimed or live slot lost: %v %v", counts, err)
	}
	next := acquire(b)
	defer next.Release()
	orphan.Release()
	if counts, err := b.LoadCurrentByLaneAsync(ctx, []string{"owner-test"}, "text"); err != nil || counts["owner-test"] != 2 {
		t.Fatalf("late release affected new owner: %v %v", counts, err)
	}
}

func TestChainConcurrencyHeartbeatLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newChainConcurrencyStore(nil)
		stop := make(chan struct{})
		var calls int
		go store.heartbeat(stop, func() bool { calls++; return true })
		synctest.Wait()
		time.Sleep(4*time.Hour + 29*time.Minute)
		synctest.Wait()
		if calls != 807 {
			t.Fatalf("heartbeats=%d want 807", calls)
		}
		close(stop)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if calls != 807 {
			t.Fatal("heartbeat survived release")
		}
		store.stopHeartbeats()
	})
}

func TestChainConcurrencyHeartbeatPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
		defer slog.SetDefault(previous)

		store := newChainConcurrencyStore(nil)
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("unhandled heartbeat panic: %v", p)
				}
			}()
			store.heartbeat(stop, func() bool { panic("test refresh failure") })
		}()
		<-done
		close(stop)
		store.stopHeartbeats()
		if !bytes.Contains(log.Bytes(), []byte("goroutine_panic_recovered")) ||
			!bytes.Contains(log.Bytes(), []byte("juhe-ai-gateway.accountConcurrencyHeartbeat")) {
			t.Errorf("missing heartbeat panic log: %s", log.String())
		}
	})
}
