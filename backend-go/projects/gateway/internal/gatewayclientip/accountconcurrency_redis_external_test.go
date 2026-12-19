package gatewayclientip

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

// TestRedisAccountConcurrencyExternal 在真实 Redis 上验证跨实例占槽/拒绝/
// RPM 窗口与释放；需要 JUHE_AI_TEST_REDIS_URL（可选
// JUHE_AI_TEST_REDIS_NAMESPACE，默认 dev-test）指向一次性 namespace。
func TestRedisAccountConcurrencyExternal(t *testing.T) {
	if os.Getenv("JUHE_AI_TEST_EXTERNAL") != "1" {
		t.Skip("需要 JUHE_AI_TEST_EXTERNAL=1")
	}
	url := os.Getenv("JUHE_AI_TEST_REDIS_URL")
	if url == "" {
		t.Skip("JUHE_AI_TEST_REDIS_URL 未设置，跳过真实 Redis 并发集成测试")
	}
	namespace := os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE")
	if namespace == "" {
		namespace = "dev-test"
	}
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: url})
	if err != nil {
		t.Fatalf("create redis client: %v", err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("close client: %v", err)
		}
	})
	ctx := context.Background()
	name := "rpm-it-" + time.Now().UTC().Format("20060102150405.000000000")
	newTracker := func() *RedisAccountConcurrency {
		tracker, err := NewRedisAccountConcurrency(RedisAccountConcurrencyOptions{
			Client:    client,
			Namespace: namespace,
			Name:      name,
		})
		if err != nil {
			t.Fatalf("new tracker: %v", err)
		}
		return tracker
	}
	trackerA := newTracker()
	trackerB := newTracker()
	key := trackerA.accountConcurrencyKey("acc-external")
	t.Cleanup(func() {
		keys := []string{key, trackerA.slotsKey("acc-external"), trackerA.laneSlotsKey("acc-external", AccountConcurrencyLaneText)}
		if err := client.Del(ctx, keys...).Err(); err != nil {
			t.Errorf("test key cleanup: %v", err)
			return
		}
		if left, err := client.Exists(ctx, keys...).Result(); err != nil || left != 0 {
			t.Errorf("unexpected remaining keys: %d %v", left, err)
		}
	})

	outcome, err := trackerA.AcquireAccountConcurrency(ctx, "acc-external", AccountConcurrencyLaneText, time.Minute.Milliseconds(), 1, 1, 2)
	if err != nil || !outcome.Acquired {
		t.Fatalf("A acquire: outcome=%+v err=%v", outcome, err)
	}
	rejected, err := trackerB.AcquireAccountConcurrency(ctx, "acc-external", AccountConcurrencyLaneText, time.Minute.Milliseconds(), 1, 1, 2)
	if err != nil || rejected.Acquired || rejected.Total != 1 {
		t.Fatalf("B must see A's slot and reject: outcome=%+v err=%v", rejected, err)
	}
	allowed, current, _, err := trackerB.ConsumeRPM(ctx, "acc-external", 2)
	if err != nil || !allowed || current != 2 {
		t.Fatalf("B consume RPM: allowed=%v current=%d err=%v", allowed, current, err)
	}
	if err := trackerA.ReleaseAccountConcurrency(ctx, "acc-external", AccountConcurrencyLaneText, outcome.Token); err != nil {
		t.Fatalf("release: %v", err)
	}
	currentConcurrency, err := trackerB.LoadAccountCurrentConcurrencyByID(ctx, []string{"acc-external"})
	if err != nil || currentConcurrency["acc-external"] != 0 {
		t.Fatalf("release visibility: %v err=%v", currentConcurrency, err)
	}

	// 真实 Redis 短租期模拟 A 停止心跳，B 续租后必须仍在，A 的迟到心跳不能复活。
	const account, lane = "acc-external", AccountConcurrencyLaneText
	orphan, err := trackerA.AcquireAccountConcurrency(ctx, account, lane, 500, 2, 2, 0)
	if err != nil || !orphan.Acquired {
		t.Fatalf("orphan acquire: %+v %v", orphan, err)
	}
	live, err := trackerB.AcquireAccountConcurrency(ctx, account, lane, 5000, 2, 2, 0)
	if err != nil || !live.Acquired {
		t.Fatalf("active acquire: %+v %v", live, err)
	}
	if ok, err := trackerB.RefreshAccountConcurrency(ctx, account, lane, live.Token, 90000); err != nil || !ok {
		t.Fatalf("active refresh: %v %v", ok, err)
	}
	time.Sleep(600 * time.Millisecond)
	if ok, err := trackerA.RefreshAccountConcurrency(ctx, account, lane, orphan.Token, 90000); err != nil || ok {
		t.Fatalf("expired refresh: %v %v", ok, err)
	}
	next, err := trackerB.AcquireAccountConcurrency(ctx, account, lane, 90000, 2, 2, 0)
	if err != nil || !next.Acquired || next.Total != 2 || next.LaneCurrent != 2 {
		t.Fatalf("reclaim: %+v %v", next, err)
	}
	if err := trackerA.ReleaseAccountConcurrency(ctx, account, lane, orphan.Token); err != nil {
		t.Fatal(err)
	}
	if current, err := trackerB.LoadAccountCurrentConcurrencyByID(ctx, []string{account}); err != nil || current[account] != 2 {
		t.Fatalf("late release: %v %v", current, err)
	}

}
