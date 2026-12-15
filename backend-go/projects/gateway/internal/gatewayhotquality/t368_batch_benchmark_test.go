package gatewayhotquality

// T368 对照基准（隔离 miniredis，不接触 dev/prod）：
// 同一批候选下比较逐项 EVAL 与 64 项 pipeline 批量的端到端
// OrderGatewayAccountsByHotQuality 耗时与分配；候选数 130/1000/3000。

import (
	"context"
	"fmt"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

func t368BenchHotQualityStore(b *testing.B, count int, sequential bool) *RedisHotQualityStore {
	b.Helper()
	server, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(server.Close)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	b.Cleanup(func() { _ = client.Close() })
	now := int64(1_000_000)
	var runner ScriptRunner
	if sequential {
		runner = &t368SequentialRunner{inner: NewRedisScriptRunner(client)}
	} else {
		runner = NewRedisScriptRunner(client)
	}
	store, err := NewRedisHotQualityStore(runner, RedisHotQualityStoreOptions{
		Namespace: "t368bench", Now: func() int64 { return now },
	})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	pipe := client.Pipeline()
	for index := 0; index < count; index++ {
		view := testAccount(fmt.Sprintf("acc-%05d", index), 0)
		scope, err := hotQualityScopeForAccount(view, "text", nil)
		if err != nil {
			b.Fatal(err)
		}
		normalized, err := NormalizeHotQualityScope(scope)
		if err != nil {
			b.Fatal(err)
		}
		scopeKey, err := HotQualityScopeKey(normalized)
		if err != nil {
			b.Fatal(err)
		}
		entryKey := redisHotQualityEntryKey(store.keys, scopeKey)
		pipe.Set(ctx, entryKey, t368EntryJSON(normalized, scopeKey, now+60_000), time.Hour)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		b.Fatal(err)
	}
	return store
}

func BenchmarkT368HotQualityOrder(b *testing.B) {
	for _, count := range []int{130, 1000, 3000} {
		b.Run(fmt.Sprintf("n=%d", count), func(b *testing.B) {
			for _, variant := range []struct {
				name       string
				sequential bool
			}{
				{name: "batch"},
				{name: "sequential", sequential: true},
			} {
				b.Run(variant.name, func(b *testing.B) {
					store := t368BenchHotQualityStore(b, count, variant.sequential)
					runtime, _, _ := newTestRuntime(store, &mockExplorationStore{})
					accounts := make([]GatewayHotQualityAccountView, count)
					for index := range accounts {
						accounts[index] = testAccount(fmt.Sprintf("acc-%05d", index), 0)
					}
					input := GatewayHotQualityCandidateOrderInput[GatewayHotQualityAccountView]{
						Accounts: accounts, Base: baseView, Mode: HotQualityModeCostFirst,
						SystemAccountID: "sys", GroupID: "t368bench", RequestLane: "text",
						RequestID: "t368bench-req", NowMs: int64Ptr(1_000_000),
					}
					ctx := context.Background()
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						result, err := OrderGatewayAccountsByHotQuality(ctx, runtime, input)
						if err != nil {
							b.Fatal(err)
						}
						if len(result.Accounts) != count {
							b.Fatalf("accounts=%d want %d", len(result.Accounts), count)
						}
					}
				})
			}
		})
	}
}
