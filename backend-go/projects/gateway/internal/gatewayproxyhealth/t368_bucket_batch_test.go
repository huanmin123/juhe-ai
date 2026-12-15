package gatewayproxyhealth

// T368：上游桶读路径批量化的语义与规模评测锁定。
//   - 同批唯一桶键只发生一次批量读（GetJSONMany / Redis 严格 Lua GET 批量）；
//   - 与逐 key 读取给出完全一致的排序结果；
//   - 缺键、过期、坏 JSON 按无条目处理并清理坏 JSON；整体错误/数量不符传播；
//   - Redis 严格批量保留 GET 的 WRONGTYPE 失败关闭语义（MGET 会静默当缺失），
//     超时与取消错误传播。

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type t368BatchStore struct {
	*MemoryRuntimeStateStore
	getJSONCalls     int
	getJSONManyCalls int
	lastKeys         []string
	manyErr          error
	manyReturn       []json.RawMessage
}

func (s *t368BatchStore) GetJSON(ctx context.Context, key string) (json.RawMessage, error) {
	s.getJSONCalls++
	return s.MemoryRuntimeStateStore.GetJSON(ctx, key)
}

func (s *t368BatchStore) GetJSONMany(ctx context.Context, keys []string) ([]json.RawMessage, error) {
	s.getJSONManyCalls++
	s.lastKeys = append([]string(nil), keys...)
	if s.manyErr != nil {
		return nil, s.manyErr
	}
	if s.manyReturn != nil {
		return s.manyReturn, nil
	}
	return s.MemoryRuntimeStateStore.GetJSONMany(ctx, keys)
}

type t368PerKeyStore struct {
	*t368BatchStore
}

func (s *t368PerKeyStore) GetJSONMany(ctx context.Context, keys []string) ([]json.RawMessage, error) {
	s.getJSONManyCalls++
	out := make([]json.RawMessage, len(keys))
	for i, key := range keys {
		raw, err := s.GetJSON(ctx, key)
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

func TestT368ProxyHealthBucketBatchReadEquivalenceAndRoundTrip(t *testing.T) {
	clock := newFakeClock(1_000_000)
	store := &t368BatchStore{MemoryRuntimeStateStore: NewMemoryRuntimeStateStore(clock.Now)}
	service := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{}, nil)
	a := accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	b := accountFixture{id: "b", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	c := accountFixture{id: "c", systemAccountID: "sys", vendorCode: "q", baseURL: "https://y.example.com"}.build()
	accounts := []gatewayruntimecache.OpenAIAccountSecret{a, b, c}

	if _, err := service.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), a, "err", FailureRecordOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), b, "err", FailureRecordOptions{}); err != nil {
		t.Fatal(err)
	}
	// 只统计排序读阶段，不把播种写入计入。
	store.getJSONCalls = 0
	store.getJSONManyCalls = 0
	store.lastKeys = nil

	batchResult, err := service.OrderGatewayAccountsByUpstreamBucketHealthAsync(contextBackground(), accounts, nil)
	if err != nil {
		t.Fatalf("batch order: %v", err)
	}
	if store.getJSONManyCalls != 1 || store.getJSONCalls != 0 {
		t.Fatalf("批量排序必须只读一次批量: many=%d get=%d", store.getJSONManyCalls, store.getJSONCalls)
	}
	if len(store.lastKeys) != 4 {
		t.Fatalf("同桶账号的唯一桶键应去重为 4 个，got=%d %v", len(store.lastKeys), store.lastKeys)
	}

	// 逐 key 读取替身共享同一底层状态，模拟改造前语义。
	perKey := &t368PerKeyStore{t368BatchStore: &t368BatchStore{MemoryRuntimeStateStore: store.MemoryRuntimeStateStore}}
	perKeyService := NewProxyHealthService(clock.Now, perKey, ProxyHealthOptions{}, nil)
	perKeyResult, err := perKeyService.OrderGatewayAccountsByUpstreamBucketHealthAsync(contextBackground(), accounts, nil)
	if err != nil {
		t.Fatalf("per-key order: %v", err)
	}
	if perKey.getJSONManyCalls != 1 || perKey.getJSONCalls != 4 {
		t.Fatalf("逐 key 替身应发生 4 次 GetJSON: many=%d get=%d", perKey.getJSONManyCalls, perKey.getJSONCalls)
	}
	if !reflect.DeepEqual(batchResult, perKeyResult) {
		t.Fatalf("批量与逐 key 排序不一致:\nbatch=%+v\nperKey=%+v", batchResult, perKeyResult)
	}
}

func TestT368ProxyHealthBucketBatchSkipsMissingExpiredBadJSON(t *testing.T) {
	clock := newFakeClock(1_000_000)
	store := NewMemoryRuntimeStateStore(clock.Now)
	service := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{}, nil)
	valid := accountFixture{id: "valid", systemAccountID: "sys", vendorCode: "p", baseURL: "https://valid.example.com"}.build()
	bad := accountFixture{id: "bad", systemAccountID: "sys", vendorCode: "p", baseURL: "https://bad.example.com"}.build()
	expired := accountFixture{id: "expired", systemAccountID: "sys", vendorCode: "p", baseURL: "https://expired.example.com"}.build()
	missing := accountFixture{id: "missing", systemAccountID: "sys", vendorCode: "p", baseURL: "https://missing.example.com"}.build()
	validKey := GatewayUpstreamBucketKeys(valid, BucketScopeUpstream)[0]
	badKey := GatewayUpstreamBucketKeys(bad, BucketScopeUpstream)[0]
	expiredKey := GatewayUpstreamBucketKeys(expired, BucketScopeUpstream)[0]

	entry := upstreamBucketFailureEntry{
		Key: validKey, Reason: "upstream_transport_failure", FailureCount: 1,
		FirstFailedAtMs: clock.NowMs(), LastFailedAtMs: clock.NowMs(),
	}
	if err := store.SetJSON(contextBackground(), redisBucketStateKey(validKey), entry, 60_000); err != nil {
		t.Fatal(err)
	}
	whSeedRaw(store, clock, redisBucketStateKey(badKey), json.RawMessage(`{not-json`), 60_000)
	if err := store.SetJSON(contextBackground(), redisBucketStateKey(expiredKey), entry, 10); err != nil {
		t.Fatal(err)
	}
	clock.Advance(20)

	entries, err := service.loadRedisBucketEntriesForAccounts(contextBackground(), []gatewayruntimecache.OpenAIAccountSecret{valid, bad, expired, missing})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, ok := entries.Load(validKey); !ok {
		t.Fatal("有效条目必须保留")
	}
	if _, ok := entries.Load(badKey); ok {
		t.Fatal("坏 JSON 必须按无条目处理")
	}
	if _, ok := entries.Load(expiredKey); ok {
		t.Fatal("过期条目必须按无条目处理")
	}
	if len(entries.m) != 1 {
		t.Fatalf("entries=%v", entries.m)
	}
}

func TestT368ProxyHealthBucketBatchPropagatesErrors(t *testing.T) {
	clock := newFakeClock(1_000_000)
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://a.example.com"}.build(),
		accountFixture{id: "b", systemAccountID: "sys", vendorCode: "q", baseURL: "https://b.example.com"}.build(),
	}

	t.Run("read_error", func(t *testing.T) {
		injected := errors.New("批量读取故障")
		store := &t368BatchStore{
			MemoryRuntimeStateStore: NewMemoryRuntimeStateStore(clock.Now),
			manyErr:                 injected,
		}
		service := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{}, nil)
		if _, err := service.loadRedisBucketEntriesForAccounts(contextBackground(), accounts); !errors.Is(err, injected) {
			t.Fatalf("错误必须传播, err=%v", err)
		}
		if store.getJSONCalls != 0 {
			t.Fatalf("批量失败不得回退逐 key 读取: get=%d", store.getJSONCalls)
		}
		if _, err := service.OrderGatewayAccountsByUpstreamBucketHealthAsync(contextBackground(), accounts, nil); !errors.Is(err, injected) {
			t.Fatalf("排序入口错误必须传播, err=%v", err)
		}
	})

	t.Run("result_length_mismatch", func(t *testing.T) {
		store := &t368BatchStore{
			MemoryRuntimeStateStore: NewMemoryRuntimeStateStore(clock.Now),
			manyReturn:              []json.RawMessage{json.RawMessage(`{}`)},
		}
		service := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{}, nil)
		if _, err := service.loadRedisBucketEntriesForAccounts(contextBackground(), accounts); err == nil ||
			!strings.Contains(err.Error(), "数量不一致") {
			t.Fatalf("数量不一致必须报错, err=%v", err)
		}
	})
}

func TestT368RedisStateStoreStrictBatchSemantics(t *testing.T) {
	server, client := whRedisForTest(t)
	store, err := NewRedisRuntimeStateStore(client, "t368", "proxy")
	if err != nil {
		t.Fatal(err)
	}
	ctx := contextBackground()
	entry := upstreamBucketFailureEntry{Key: "k-valid", Reason: "upstream_transport_failure", FailureCount: 1}
	if err := store.SetJSON(ctx, "k-valid", entry, 60_000); err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, store.key("k-bad"), "{not-json", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if err := store.SetJSON(ctx, "k-expired", entry, 5); err != nil {
		t.Fatal(err)
	}
	server.FastForward(10 * time.Millisecond)
	if _, err := client.LPush(ctx, store.key("k-wrongtype"), "not-json").Result(); err != nil {
		t.Fatal(err)
	}

	got, err := store.GetJSONManyStrict(ctx, []string{"k-valid", "k-bad", "k-expired", "k-missing"})
	if err != nil {
		t.Fatalf("strict batch: %v", err)
	}
	if len(got) != 4 || got[0] == nil || got[1] != nil || got[2] != nil || got[3] != nil {
		t.Fatalf("strict batch 值不符: %+v", got)
	}
	if server.Exists(store.key("k-bad")) {
		t.Fatal("坏 JSON 必须被清理")
	}

	// WRONGTYPE 必须与单 key GetJSON 一样失败关闭（MGET 会静默视为缺失）。
	if _, err := store.GetJSONManyStrict(ctx, []string{"k-valid", "k-wrongtype"}); err == nil ||
		!strings.Contains(strings.ToUpper(err.Error()), "WRONGTYPE") {
		t.Fatalf("WRONGTYPE 必须传播, err=%v", err)
	}

	// 超时/取消传播。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.GetJSONManyStrict(canceled, []string{"k-valid"}); err == nil {
		t.Fatal("取消上下文必须报错")
	}
}

func TestT368ProxyHealthRedisBatchOrderUsesStrictRead(t *testing.T) {
	server, client := whRedisForTest(t)
	_ = server
	clock := newFakeClock(1_000_000)
	store, err := NewRedisRuntimeStateStore(client, "t368", "proxy-order")
	if err != nil {
		t.Fatal(err)
	}
	service := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{}, nil)
	valid := accountFixture{id: "valid", systemAccountID: "sys", vendorCode: "p", baseURL: "https://valid.example.com"}.build()
	bad := accountFixture{id: "bad", systemAccountID: "sys", vendorCode: "q", baseURL: "https://bad.example.com"}.build()
	wt := accountFixture{id: "wt", systemAccountID: "sys", vendorCode: "r", baseURL: "https://wt.example.com"}.build()
	validKey := GatewayUpstreamBucketKeys(valid, BucketScopeUpstream)[0]
	badKey := GatewayUpstreamBucketKeys(bad, BucketScopeUpstream)[0]
	wtKey := GatewayUpstreamBucketKeys(wt, BucketScopeUpstream)[0]
	if err := store.SetJSON(contextBackground(), redisBucketStateKey(validKey),
		upstreamBucketFailureEntry{Key: validKey, Reason: "upstream_transport_failure", FailureCount: 1}, 60_000); err != nil {
		t.Fatal(err)
	}
	if err := client.Set(contextBackground(), store.key(redisBucketStateKey(badKey)), "{bad", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.LPush(contextBackground(), store.key(redisBucketStateKey(wtKey)), "x").Result(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.loadRedisBucketEntriesForAccounts(contextBackground(),
		[]gatewayruntimecache.OpenAIAccountSecret{valid, bad}); err != nil {
		t.Fatalf("有效+坏 JSON 批量读不应失败: %v", err)
	}
	if server.Exists(store.key(redisBucketStateKey(badKey))) {
		t.Fatal("坏 JSON 桶条目必须清理")
	}
	if _, err := service.loadRedisBucketEntriesForAccounts(contextBackground(),
		[]gatewayruntimecache.OpenAIAccountSecret{valid, wt}); err == nil ||
		!strings.Contains(strings.ToUpper(err.Error()), "WRONGTYPE") {
		t.Fatalf("桶排序读遇 WRONGTYPE 必须失败关闭, err=%v", err)
	}
}
