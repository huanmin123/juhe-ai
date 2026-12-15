package gatewayproxyhealth

// T368 对照基准（隔离 miniredis，不接触 dev/prod）：
// 同一批候选下比较逐 key GET 与批量严格 Lua GET 的端到端桶排序耗时、
// 分配与调用形状；候选数 130/1000/3000（同 vendor，唯一桶键 N+1）。

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type t368SequentialBucketStore struct {
	*RedisRuntimeStateStore
}

func (s *t368SequentialBucketStore) GetJSONManyStrict(ctx context.Context, keys []string) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, len(keys))
	for index, key := range keys {
		raw, err := s.GetJSON(ctx, key)
		if err != nil {
			return nil, err
		}
		out[index] = raw
	}
	return out, nil
}

func t368BenchSetup(b *testing.B, count int) (
	[]gatewayruntimecache.OpenAIAccountSecret,
	*ProxyHealthService,
	*ProxyHealthService,
) {
	b.Helper()
	server, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(server.Close)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	b.Cleanup(func() { _ = client.Close() })
	store, err := NewRedisRuntimeStateStore(client, "t368bench", "proxy")
	if err != nil {
		b.Fatal(err)
	}
	accounts := make([]gatewayruntimecache.OpenAIAccountSecret, count)
	seen := map[string]struct{}{}
	var keys []string
	for index := range accounts {
		accounts[index] = accountFixture{
			id:              fmt.Sprintf("acc-%05d", index),
			systemAccountID: "sys",
			vendorCode:      "p",
			baseURL:         fmt.Sprintf("https://u%05d.example.com", index),
		}.build()
		for _, key := range GatewayUpstreamBucketKeys(accounts[index], BucketScopeAll) {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			keys = append(keys, key)
		}
	}
	ctx := context.Background()
	pipe := client.Pipeline()
	for _, key := range keys {
		encoded, err := json.Marshal(upstreamBucketFailureEntry{
			Key: key, Reason: "upstream_transport_failure", FailureCount: 1,
			FirstFailedAtMs: 1_000_000, LastFailedAtMs: 1_000_000,
		})
		if err != nil {
			b.Fatal(err)
		}
		pipe.Set(ctx, store.key(redisBucketStateKey(key)), string(encoded), 10*time.Minute)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		b.Fatal(err)
	}
	now := newFakeClock(1_000_000)
	batchService := NewProxyHealthService(now.Now, store, ProxyHealthOptions{}, nil)
	seqService := NewProxyHealthService(now.Now, &t368SequentialBucketStore{RedisRuntimeStateStore: store}, ProxyHealthOptions{}, nil)
	return accounts, batchService, seqService
}

func BenchmarkT368ProxyHealthBucketRead(b *testing.B) {
	for _, count := range []int{130, 1000, 3000} {
		b.Run(fmt.Sprintf("n=%d", count), func(b *testing.B) {
			accounts, batchService, seqService := t368BenchSetup(b, count)
			for _, variant := range []struct {
				name    string
				service *ProxyHealthService
			}{
				{name: "batch", service: batchService},
				{name: "sequential", service: seqService},
			} {
				b.Run(variant.name, func(b *testing.B) {
					ctx := context.Background()
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if _, err := variant.service.OrderGatewayAccountsByUpstreamBucketHealthAsync(ctx, accounts, nil); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}
