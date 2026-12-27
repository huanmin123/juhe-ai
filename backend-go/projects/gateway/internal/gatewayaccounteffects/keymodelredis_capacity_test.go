package gatewayaccounteffects

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// TestRedisRecordFailureCapacityPathExecutesLua 覆盖状态容量打满分支的真实
// Lua 执行：脚本访问 closed 索引必须使用调用方传入的 KEYS 数量范围内的下
// 标，否则 Redis 返回 "KEYS[9] out of bounds" 而不是 capacity_exhausted。
func TestRedisRecordFailureCapacityPathExecutesLua(t *testing.T) {
	server := miniredis.RunT(t)
	store, err := NewRedisKeyModelRuntimeStore(KeyModelRedisStoreOptions{
		RedisURL:  "redis://" + server.Addr(),
		Namespace: "capacity-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// 容量键直接抬到上限，让新 capability 进入清理/拒绝分支。
	if err := client.Set(ctx, store.Keys().Capacity(), "50000", 0).Err(); err != nil {
		t.Fatal(err)
	}
	result, err := store.RecordFailure(ctx, memoryIntent(testCapability(), "intent-cap", time.Now().UnixMilli()))
	if err != nil {
		t.Fatalf("capacity path Lua error: %v", err)
	}
	if result.Status != "capacity_exhausted" {
		t.Fatalf("status = %q, want capacity_exhausted", result.Status)
	}
	// 已满时回收空闲休眠路径，正被按需恢复的快照和它的回收索引必须保留。
	for i, hash := range []string{"inflight", "dormant"} {
		if err := client.Set(ctx, store.Keys().State(hash), `{"phase":"DORMANT"}`, 0).Err(); err != nil {
			t.Fatal(err)
		}
		if err := client.ZAdd(ctx, store.Keys().Closed(), redis.Z{Score: float64(i), Member: hash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Set(ctx, store.Keys().Prefix+":lease:inflight", "owner", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	result, err = store.RecordFailure(ctx, memoryIntent(testCapability(), "intent-reclaim", time.Now().UnixMilli()))
	if err != nil || result.Status != "applied" {
		t.Fatalf("reclaim: %s %v", result.Status, err)
	}
	if n, err := client.Exists(ctx, store.Keys().State("dormant")).Result(); err != nil || n != 0 {
		t.Fatalf("unused dormant retained: %d %v", n, err)
	}
	if n, err := client.Exists(ctx, store.Keys().State("inflight")).Result(); err != nil || n != 1 {
		t.Fatalf("in-flight removed: %d %v", n, err)
	}
	if got, err := client.ZRange(ctx, store.Keys().Closed(), 0, -1).Result(); err != nil || len(got) != 1 || got[0] != "inflight" {
		t.Fatalf("closed ledger: %v %v", got, err)
	}
	if n, err := client.Get(ctx, store.Keys().Capacity()).Int(); err != nil || n != 50000 {
		t.Fatalf("capacity: %d %v", n, err)
	}
}
