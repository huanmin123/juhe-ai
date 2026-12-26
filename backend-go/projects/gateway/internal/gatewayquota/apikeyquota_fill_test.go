package gatewayquota

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// 真实隔离 PG 走完整成本查询，miniredis 只统计决策缓存命令，不计握手。
func TestAPIKeyQuotaRedisMissCommands(t *testing.T) {
	db := newTestDB(t, "quota-redis-miss")
	statsSchema(t, db)
	stats, err := NewStatsStore(db)
	if err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock(time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC))
	server, shared, snapshot, _ := newRedisQuotaStack(t, clock)
	var commands []string
	shared.client = w14cHookedClient(t, server, nil, func(cmd redis.Cmder) {
		if len(cmd.Args()) > 1 {
			if key, ok := cmd.Args()[1].(string); ok && strings.HasPrefix(key, "juhe-ai:") {
				commands = append(commands, cmd.Name())
			}
		}
	})
	service, err := NewAPIKeyQuotaService(APIKeyQuotaConfig{
		Modes: Modes{RedisCache: true, RedisRuntimeState: true}, Stats: stats,
		Timezone: mustTZ(t, time.UTC), Snapshot: snapshot, Shared: shared, Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key := APIKeyRow{ID: "ak", SystemAccountID: "sys", QuotaLimitsJSON: testQuotaLimits}
	seedCost(t, db, "usage_stats_daily", []string{"system_account_id", "scope_type", "scope_id", "stat_date", "success_cost_usd"},
		[]any{"sys", "api_key", "ak", "2026-09-04", 20})
	if err := server.Set(shared.versionKey, "v1"); err != nil {
		t.Fatal(err)
	}
	if got, err := service.CheckAPIKeyQuotaAsync(ctx, APIKeyRow{ID: "free"}); err != nil || !got.Allowed || len(commands) != 0 {
		t.Fatalf("disabled quota: %+v %v, commands=%v", got, err, commands)
	}
	checkDenied := func(want []string) {
		t.Helper()
		commands = nil
		got, err := service.CheckAPIKeyQuotaAsync(ctx, key)
		t.Logf("decision cache commands (%d): %v", len(commands), commands)
		if err != nil || got != DeniedDecision(APIKeyQuotaExceededMessage) || !slices.Equal(commands, want) {
			t.Fatalf("got %+v %v, want denial and commands %v", got, err, want)
		}
	}
	miss := []string{"get", "get", "set", "zadd", "pexpire", "zcard"}
	checkDenied(miss)
	location := shared.keyPrefix + "v1:" + sharedCacheKey(mustAPIKeyCacheKey(t, service, key, clock.Now()))
	if server.TTL(location) != apiKeyQuotaCacheTTL || server.TTL(shared.indexKeyPrefix+"v1") != time.Minute {
		t.Fatalf("decision TTL=%v, index TTL=%v", server.TTL(location), server.TTL(shared.indexKeyPrefix+"v1"))
	}
	server.FastForward(time.Second)
	checkDenied([]string{"get", "get"})
	if server.TTL(location) != apiKeyQuotaCacheTTL-time.Second {
		t.Fatal("cache hit renewed decision")
	}
	server.FastForward(apiKeyQuotaCacheTTL)
	checkDenied(miss)
	service.InvalidateByID(ctx, key.ID)
	if server.Exists(location) || server.Exists(shared.indexKeyPrefix+"v1") {
		t.Fatal("invalidation did not remove the indexed decision")
	}
	checkDenied(miss)
}

func TestQuotaNamespaceVersionRaceReadError(t *testing.T) {
	server := miniredis.RunT(t)
	client := w14cHookedClient(t, server, map[string]int{"get": 2}, func(cmd redis.Cmder) {
		if w14cIsSetNX(cmd) {
			if err := server.Set(cmd.Args()[1].(string), "concurrent"); err != nil {
				t.Fatal(err)
			}
		}
	})
	shared, err := NewRedisSharedCache(client, "dev", "quota-race")
	if err != nil {
		t.Fatal(err)
	}
	if err := shared.Set(context.Background(), "k", CachedDecision{}, apiKeyQuotaCacheTTL); err == nil || err.Error() != "w14c 注入故障" {
		t.Fatalf("lost version race must preserve GET error: %v", err)
	}
	if keys := server.Keys(); !slices.Equal(keys, []string{shared.versionKey}) {
		t.Fatalf("unexpected writes after version error: %v", keys)
	}
}

func TestQuotaDecisionFillRaces(t *testing.T) {
	ctx := context.Background()
	server, cache, _, _ := newRedisQuotaStack(t, newFakeClock(time.Unix(1800000000, 0)))
	const key = "race"
	var entry CachedDecision
	if hit, err := cache.Get(ctx, key, &entry); err != nil || hit || server.Exists(cache.versionKey) {
		t.Fatalf("read-only miss created a version: hit=%v err=%v", hit, err)
	}
	readMiss := func() string {
		t.Helper()
		version, hit, err := cache.getVersioned(ctx, key, &entry, true)
		if err != nil || hit || version == "" || server.TTL(cache.versionKey) != sharedCacheVersionTTL {
			t.Fatalf("miss: version=%q hit=%v err=%v", version, hit, err)
		}
		return version
	}
	// 两个请求均未命中；先完成的拒绝决策不应被后到的旧放行覆盖或续期。
	slow := readMiss()
	fast := readMiss()
	if fast != slow {
		t.Fatal("concurrent misses must share the same version")
	}
	winner := newCachedDecision(DeniedDecision(APIKeyQuotaExceededMessage), 2)
	late := newCachedDecision(AllowedDecision(), 1)
	if err := cache.setVersioned(ctx, key, winner, apiKeyQuotaCacheTTL, fast); err != nil {
		t.Fatal(err)
	}
	server.FastForward(time.Second)
	if err := cache.setVersioned(ctx, key, late, apiKeyQuotaCacheTTL, slow); err != nil {
		t.Fatal(err)
	}
	if hit, err := cache.Get(ctx, key, &entry); err != nil || !hit || entry != winner {
		t.Fatalf("concurrent fill changed the winner: %+v hit=%t err=%v", entry, hit, err)
	}
	if server.TTL(cache.keyPrefix+fast+":"+key) != apiKeyQuotaCacheTTL-time.Second || server.TTL(cache.indexKeyPrefix+fast) != time.Minute-time.Second {
		t.Fatal("lost race refreshed decision or index TTL")
	}
	// 旧请求回源期间失效。新版本即使没有决策，也不能读到旧请求的迟到写入。
	if err := cache.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cache.setVersioned(ctx, key, late, apiKeyQuotaCacheTTL, slow); err != nil {
		t.Fatal(err)
	}
	if hit, err := cache.Get(ctx, key, &entry); err != nil || hit {
		t.Fatalf("old decision crossed namespace rotation: hit=%v err=%v", hit, err)
	}
	server.FastForward(time.Minute)
	if keys := server.Keys(); !slices.Equal(keys, []string{cache.versionKey}) {
		t.Fatalf("old decision or index survived TTL: %v", keys)
	}
}
