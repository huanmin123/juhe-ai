package gatewayproxyhealth

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	redis "github.com/redis/go-redis/v9"
)

func t376Setup(t *testing.T) (*ProxyHealthService, *RedisRuntimeStateStore, *fakeClock, gatewayruntimecache.OpenAIAccountSecret) {
	t.Helper()
	srv := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store, err := NewRedisRuntimeStateStore(client, "test", "bucket")
	if err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock(1_000_000)
	s := NewProxyHealthService(clock.Now, store, ProxyHealthOptions{CASMaxAttempts: 4}, nil)
	a := accountFixture{id: "a", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	return s, store, clock, a
}

// 原始旧结构，不通过当前结构体序列化构造，确保缺少新增字段。
func t376Legacy(t *testing.T, store *RedisRuntimeStateStore, account gatewayruntimecache.OpenAIAccountSecret, until int64) {
	t.Helper()
	for _, key := range GatewayUpstreamBucketKeys(account, BucketScopeUpstream) {
		legacy := map[string]any{"key": key, "reason": "maintenance", "accountSamples": [][]any{{"a", 1_000_000}}, "failureCount": 1, "firstFailedAtMs": 1_000_000, "lastFailedAtMs": 1_000_000, "avoidUntilMs": until}
		if err := store.SetJSON(contextBackground(), redisBucketStateKey(key), legacy, 600_000); err != nil {
			t.Fatal(err)
		}
	}
}

func t376AssertKeys(t *testing.T, store *RedisRuntimeStateStore, a gatewayruntimecache.OpenAIAccountSecret, want bool) {
	t.Helper()
	for _, key := range GatewayUpstreamBucketKeys(a, BucketScopeUpstream) {
		raw, err := store.GetJSON(contextBackground(), redisBucketStateKey(key))
		if err != nil || (raw != nil) != want {
			t.Fatalf("key=%s present=%t want=%t err=%v", key, raw != nil, want, err)
		}
	}
}

func TestT376LegacyBypassSuccessAndExpiry(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	t376Legacy(t, store, a, 1_300_000)
	result, err := s.OrderGatewayAccountsByUpstreamBucketHealthAsync(contextBackground(), []gatewayruntimecache.OpenAIAccountSecret{a}, nil)
	if err != nil || !result.BypassedAllAvoided {
		t.Fatalf("bypass=%+v err=%v", result, err)
	}
	clock.Advance(1_000)
	cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream})
	if err != nil || cleared {
		t.Fatalf("active legacy cleared=%t err=%v", cleared, err)
	}
	t376AssertKeys(t, store, a, true)
	clock.Advance(299_000)
	cleared, err = s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream})
	if err != nil || !cleared {
		t.Fatalf("expired legacy cleared=%t err=%v", cleared, err)
	}
	t376AssertKeys(t, store, a, false)
}

func TestT376LegacyMutationRollingAndAutomatic(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	t376Legacy(t, store, a, 1_300_000)
	// 新失败不得丢弃旧显式截止，且显式策略续期不得缩短它。
	if _, err := s.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), a, "transport", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SuppressGatewayUpstreamBucketForSecondsAsync(contextBackground(), a, 60, "new policy", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
		t.Fatal(err)
	}
	for _, key := range GatewayUpstreamBucketKeys(a, BucketScopeUpstream) {
		raw, err := store.GetJSON(contextBackground(), redisBucketStateKey(key))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if string(doc["explicitUntilMs"]) != "1300000" {
			t.Fatalf("lost legacy deadline: %s", raw)
		}
		// 模拟旧版读取后重写，旧结构丢弃所有新字段。
		delete(doc, "explicitUntilMs")
		delete(doc, "bucketFormatVersion")
		if err := store.SetJSON(contextBackground(), redisBucketStateKey(key), doc, 600_000); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(1_000)
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || cleared {
		t.Fatalf("rolling cleared=%t err=%v", cleared, err)
	}
	clock.Advance(299_000)
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || !cleared {
		t.Fatalf("expired cleared=%t err=%v", cleared, err)
	}
	// 新格式纯自动桶，不因旧格式兼容而延迟清理。
	b := accountFixture{id: "b", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	for _, account := range []gatewayruntimecache.OpenAIAccountSecret{a, b} {
		if _, err := s.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), account, "transport", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
			t.Fatal(err)
		}
	}
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || !cleared {
		t.Fatalf("automatic cleared=%t err=%v", cleared, err)
	}
	t376AssertKeys(t, store, a, false)
}

// 清理 CAS 失败后重读旧写入：不能把竞争期间出现的旧显式期限删除。
type t376RacingStore struct {
	*RedisRuntimeStateStore
	injected bool
	legacy   map[string]any
}

func (s *t376RacingStore) CompareDeleteJSON(ctx context.Context, key string, expected json.RawMessage) (bool, error) {
	if !s.injected {
		s.injected = true
		if err := s.SetJSON(ctx, key, s.legacy, 600_000); err != nil {
			return false, err
		}
		return false, nil
	}
	return s.RedisRuntimeStateStore.CompareDeleteJSON(ctx, key, expected)
}
func TestT376CASReloadLegacyDeadline(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	key := GatewayUpstreamBucketKeys(a, BucketScopeUpstream)[0]
	if _, err := s.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), a, "transport", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
		t.Fatal(err)
	}
	racing := &t376RacingStore{RedisRuntimeStateStore: store, legacy: map[string]any{"key": key, "reason": "maintenance", "accountSamples": [][]any{}, "failureCount": 1, "firstFailedAtMs": clock.NowMs(), "lastFailedAtMs": clock.NowMs(), "avoidUntilMs": clock.NowMs() + 300_000}}
	s.stateStore = racing
	cleared, err := s.clearRedisBucketAfterSuccessObservation(contextBackground(), key, s.nextObservation(clock.NowMs()))
	if err != nil || cleared {
		t.Fatalf("CAS legacy cleared=%t err=%v", cleared, err)
	}
}

func TestT376LegacyHalfOpenThenNewFailure(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	t376Legacy(t, store, a, 1_010_000)
	clock.Advance(10_000)
	_, err := s.OrderGatewayAccountsByUpstreamBucketHealthAsync(contextBackground(), []gatewayruntimecache.OpenAIAccountSecret{a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range GatewayUpstreamBucketKeys(a, BucketScopeUpstream) {
		raw, err := store.GetJSON(contextBackground(), redisBucketStateKey(key))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if string(doc["halfOpenAccountId"]) != `"a"` || string(doc["explicitUntilMs"]) != "1010000" || string(doc["bucketFormatVersion"]) != "1" {
			t.Fatalf("half-open lease: %s", raw)
		}
	}
	// 半开续写已经到期的旧期限后，探测失败建立的新自动避让仍可由成功清理。
	if _, err := s.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), a, "transport", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
		t.Fatal(err)
	}
	for _, key := range GatewayUpstreamBucketKeys(a, BucketScopeUpstream) {
		raw, err := store.GetJSON(contextBackground(), redisBucketStateKey(key))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if string(doc["explicitUntilMs"]) != "1010000" || string(doc["bucketFormatVersion"]) != "1" {
			t.Fatalf("half-open write: %s", raw)
		}
	}
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || !cleared {
		t.Fatalf("post-expiry automatic cleared=%t err=%v", cleared, err)
	}
}

func TestT376NewExplicitAndAutomaticDeadlinesStayDistinct(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	b := accountFixture{id: "b", systemAccountID: "sys", vendorCode: "p", baseURL: "https://x.example.com"}.build()
	if _, err := s.SuppressGatewayUpstreamBucketForSecondsAsync(contextBackground(), a, 10, "policy", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(1_000)
	for _, account := range []gatewayruntimecache.OpenAIAccountSecret{a, b} {
		if _, err := s.RecordGatewayUpstreamBucketFailureAsync(contextBackground(), account, "transport", FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil {
			t.Fatal(err)
		}
	}
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || cleared {
		t.Fatalf("explicit deadline cleared=%t err=%v", cleared, err)
	}
	clock.Advance(9_000)
	if cleared, err := s.RecordGatewayUpstreamBucketSuccessAsync(contextBackground(), a, FailureRecordOptions{BucketScope: BucketScopeUpstream}); err != nil || !cleared {
		t.Fatalf("expired explicit cleared=%t err=%v", cleared, err)
	}
	t376AssertKeys(t, store, a, false)
}

type t376MutationRacingStore struct {
	*RedisRuntimeStateStore
	injected bool
	legacy   map[string]any
}

func (s *t376MutationRacingStore) CompareSetJSON(ctx context.Context, key string, expected json.RawMessage, next any, ttl int64) (bool, error) {
	if !s.injected {
		s.injected = true
		if err := s.SetJSON(ctx, key, s.legacy, 600_000); err != nil {
			return false, err
		}
		return false, nil
	}
	return s.RedisRuntimeStateStore.CompareSetJSON(ctx, key, expected, next, ttl)
}
func TestT376CASMutationReloadLegacyDeadline(t *testing.T) {
	s, store, clock, a := t376Setup(t)
	key := GatewayUpstreamBucketKeys(a, BucketScopeUpstream)[0]
	racing := &t376MutationRacingStore{RedisRuntimeStateStore: store, legacy: map[string]any{"key": key, "reason": "old policy", "accountSamples": [][]any{}, "failureCount": 1, "firstFailedAtMs": clock.NowMs(), "lastFailedAtMs": clock.NowMs(), "avoidUntilMs": clock.NowMs() + 300_000}}
	s.stateStore = racing
	if _, err := s.recordGatewayUpstreamBucketFailureKeyAsync(contextBackground(), a, key, "transport"); err != nil {
		t.Fatal(err)
	}
	raw, err := store.GetJSON(contextBackground(), redisBucketStateKey(key))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["explicitUntilMs"]) != "1300000" || string(doc["bucketFormatVersion"]) != "1" {
		t.Fatalf("CAS lost legacy deadline: %s", raw)
	}
}
