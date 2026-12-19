package circuitstore

import (
	"context"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

func TestOverlayBatchReplay(t *testing.T) {
	testOverlayBatchReplay(t, newOverlayStore(t, miniredis.RunT(t)))
}

func TestOverlayClaimExternal(t *testing.T) {
	url := os.Getenv("JUHE_AI_TEST_REDIS_URL")
	ns := os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE")
	if os.Getenv("JUHE_AI_TEST_EXTERNAL") != "1" || url == "" || ns == "" {
		t.Skip("需要显式启用外部测试并指定 Redis URL 和测试命名空间")
	}
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	store, err := NewOverlayRedisStore(OverlayRedisConfig{Namespace: ns + ":overlay-" + rand.Text()}, client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		keys := []string{store.dirtyKey(), store.generationKey(), store.claimsKey(), store.claimSequenceKey()}
		if err := client.Del(ctx, keys...).Err(); err != nil {
			t.Error(err)
		}
		if left, err := client.Exists(ctx, keys...).Result(); err != nil || left != 0 {
			t.Errorf("remaining overlay test keys=%d err=%v", left, err)
		}
	})
	testOverlayBatchReplay(t, store)
}

// 两次 List 使用相同的请求号和参数，模拟 Redis 客户端重发。
// 第一次确认已清空账户，期间又有新占槽从代次 1 开始。
func testOverlayBatchReplay(t *testing.T, store *OverlayRedisStore) {
	t.Helper()
	ctx := t.Context()
	mark := func(id string, score float64) {
		t.Helper()
		if err := store.client.HIncrBy(ctx, store.generationKey(), id, 1).Err(); err != nil {
			t.Fatal(err)
		}
		if err := store.client.ZAdd(ctx, store.dirtyKey(), redis.Z{Score: score, Member: id}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []opsjobs.OverlayEntry {
		t.Helper()
		batch, err := store.listDirtyEntries(ctx, 2, "same-command")
		if err != nil || len(batch) != 2 || batch[0].AccountID != "gone" || batch[1].AccountID != "live" {
			t.Fatalf("list: %+v %v", batch, err)
		}
		return batch
	}
	ack := func(batch []opsjobs.OverlayEntry) {
		t.Helper()
		if err := store.Acknowledge(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	mark("gone", 1)
	mark("live", 2)
	old := list()
	ack(old[:1])
	ack(old[1:])
	mark("gone", 1)
	mark("live", 2)
	current := list()
	if current[1].Generation != 1 || current[1].ClaimToken == "" || current[1].ClaimToken == old[1].ClaimToken {
		t.Fatalf("claim reused or split ACK failed: %+v %+v", old, current)
	}
	ack(old[1:])
	ack(current[:1])
	if got, err := store.client.HGet(ctx, store.claimsKey(), "live").Result(); err != nil || got != current[1].ClaimToken {
		t.Fatalf("live claim changed: %q %v", got, err)
	}
	if got, err := store.client.HGet(ctx, store.generationKey(), "live").Result(); err != nil || got != "1" {
		t.Fatalf("live generation changed: %q %v", got, err)
	}
	if score, err := store.client.ZScore(ctx, store.dirtyKey(), "live").Result(); err != nil || score != 2 {
		t.Fatalf("live dirty lost: %f %v", score, err)
	}
	ack(current[1:])
	if left, err := store.client.Exists(ctx, store.dirtyKey(), store.generationKey(), store.claimsKey()).Result(); err != nil || left != 0 {
		t.Fatalf("unfinished batch: %d %v", left, err)
	}
}
