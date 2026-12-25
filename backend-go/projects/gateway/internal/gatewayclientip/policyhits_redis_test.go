package gatewayclientip

// D-142（设计 §6）命中登记面单测：miniredis 上锁 Lua 登记/累加/TTL/cap 与
// 时区快照行为；失败面（Redis 不可达）锁丢弃计数。

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

func newSinkTestRedis(t *testing.T) (goredis.UniversalClient, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, server
}

func TestRedisPolicyHitSinkRegistersAndAccumulates(t *testing.T) {
	client, _ := newSinkTestRedis(t)
	clock := newManualClock(time.UnixMilli(1_700_000_000_000))
	sink, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{Client: client, RootNamespace: "devlocal", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	key := usagewriter.IPPolicyHitsKey("devlocal")
	if !strings.Contains(key, "{") {
		t.Fatalf("键必须带 hash tag: %s", key)
	}
	ipHash := hashOf("10.0.0.1")
	if err := sink.RegisterPolicyHit(context.Background(), ipHash, "p1"); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if err := sink.RegisterPolicyHit(context.Background(), ipHash, "p1"); err != nil {
		t.Fatal(err)
	}
	value, err := client.HGet(context.Background(), key, ipHash+"|2023-11-14|p1").Result()
	if err != nil {
		t.Fatal(err)
	}
	if value != "2|2023-11-14T22:13:21.000Z" {
		t.Fatalf("value=%q", value)
	}
	stats := sink.Stats()
	if stats.Registered != 2 || stats.DroppedCap != 0 || stats.DroppedFailures != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	// EXPIRE 活跃续期：TTL 接近 48h。
	ttl, err := client.TTL(context.Background(), key).Result()
	if err != nil || ttl <= 0 {
		t.Fatalf("ttl=%v err=%v", ttl, err)
	}
	if ttl > usagewriter.UsageIPHitTTL {
		t.Fatalf("ttl=%v 超过 48h", ttl)
	}
}

func TestRedisPolicyHitSinkCapDropsOnlyNewFields(t *testing.T) {
	client, _ := newSinkTestRedis(t)
	clock := newManualClock(time.UnixMilli(1_700_000_000_000))
	sink, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{Client: client, RootNamespace: "devlocal", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	key := usagewriter.IPPolicyHitsKey("devlocal")
	ctx := context.Background()
	fields := make([]any, 0, 2*usagewriter.UsageIPHitFieldCap)
	for i := 0; i < usagewriter.UsageIPHitFieldCap; i++ {
		fields = append(fields, hashIndexOf(i)+"|2023-11-14|p", "1|2023-11-14T22:13:20.000Z")
	}
	if err := client.HSet(ctx, key, fields...).Err(); err != nil {
		t.Fatal(err)
	}
	// 新 distinct field：满员丢弃计数，不算失败。
	if err := sink.RegisterPolicyHit(ctx, hashIndexOf(9000), "p"); err != nil {
		t.Fatalf("cap 丢弃必须无错返回: %v", err)
	}
	stats := sink.Stats()
	if stats.DroppedCap != 1 || stats.Registered != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	// 既有 field 累加不受限。
	if err := sink.RegisterPolicyHit(ctx, hashIndexOf(0), "p"); err != nil {
		t.Fatal(err)
	}
	value, err := client.HGet(ctx, key, hashIndexOf(0)+"|2023-11-14|p").Result()
	if err != nil || !strings.HasPrefix(value, "2|") {
		t.Fatalf("既有 field 累加失败: value=%q err=%v", value, err)
	}
	length, err := client.HLen(ctx, key).Result()
	if err != nil || length != usagewriter.UsageIPHitFieldCap {
		t.Fatalf("HLen=%d err=%v", length, err)
	}
}

func TestRedisPolicyHitSinkStatDateUsesTimezoneSnapshot(t *testing.T) {
	client, _ := newSinkTestRedis(t)
	clock := newManualClock(time.UnixMilli(1_700_000_000_000)) // UTC 2023-11-14 22:13:20
	calls := 0
	sink, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{
		Client: client, RootNamespace: "devlocal", Clock: clock,
		Timezone: func(context.Context) (string, error) {
			calls++
			return "Asia/Shanghai", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ipHash := hashOf("10.0.0.1")
	ctx := context.Background()
	if err := sink.RegisterPolicyHit(ctx, ipHash, "p1"); err != nil {
		t.Fatal(err)
	}
	// Asia/Shanghai 下 2023-11-14 22:13 UTC = 2023-11-15 06:13 +08。
	value, err := client.HGet(ctx, usagewriter.IPPolicyHitsKey("devlocal"), ipHash+"|2023-11-15|p1").Result()
	if err != nil {
		t.Fatalf("statDate 未按快照时区解析: %v", err)
	}
	if !strings.HasPrefix(value, "1|") {
		t.Fatalf("value=%q", value)
	}
	// 60s 快照：第二次登记不再读时区源。
	clock.advance(time.Second)
	if err := sink.RegisterPolicyHit(ctx, ipHash, "p1"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("timezone calls=%d want 1", calls)
	}
}

func TestRedisPolicyHitSinkFailureDropsCounted(t *testing.T) {
	client, server := newSinkTestRedis(t)
	clock := newManualClock(time.UnixMilli(1_700_000_000_000))
	sink, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{Client: client, RootNamespace: "devlocal", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	if err := sink.RegisterPolicyHit(context.Background(), hashOf("10.0.0.1"), "p1"); err == nil {
		t.Fatal("Redis 不可达必须返回错误给调用方")
	}
	stats := sink.Stats()
	if stats.DroppedFailures != 1 || stats.Registered != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if _, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{RootNamespace: "devlocal"}); err == nil {
		t.Fatal("nil client 必须构造报错")
	}
}

// TestRedisPolicyHitSinkConcurrentRegistration 验证并发登记的 Lua 原子性
// （§12：竞态不丢不重）：同 field 多 goroutine 累加恰好等于总次数（脚本内
// 读改写单次执行，无 lost update）；不同 field 并发各计 1 次。miniredis 对
// 命令（含 EVAL）串行执行，与真 Redis 单线程模型等价。
func TestRedisPolicyHitSinkConcurrentRegistration(t *testing.T) {
	client, _ := newSinkTestRedis(t)
	clock := newManualClock(time.UnixMilli(1_700_000_000_000))
	sink, err := NewRedisPolicyHitSink(RedisPolicyHitSinkConfig{Client: client, RootNamespace: "devlocal", Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	const goroutines = 16
	const repeats = 50
	key := usagewriter.IPPolicyHitsKey("devlocal")
	ipHash := hashOf("10.0.0.1")

	// ① 同 field 并发累加。
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	recordErr := func(err error) {
		errMu.Lock()
		defer errMu.Unlock()
		if firstErr == nil {
			firstErr = err
		}
	}
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < repeats; i++ {
				if err := sink.RegisterPolicyHit(context.Background(), ipHash, "p1"); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("并发登记失败: %v", firstErr)
	}
	value, err := client.HGet(context.Background(), key, ipHash+"|2023-11-14|p1").Result()
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(goroutines * repeats)
	if !strings.HasPrefix(value, want+"|") {
		t.Fatalf("并发累加丢失: value=%q want count=%s", value, want)
	}
	stats := sink.Stats()
	if stats.Registered != goroutines*repeats {
		t.Fatalf("Registered=%d want %d", stats.Registered, goroutines*repeats)
	}

	// ② 不同 field 并发：每个 field 恰好 1 次，HLEN == field 数。
	fields := goroutines
	for g := 0; g < fields; g++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			ipHash := hashOf(fmt.Sprintf("10.0.%d.%d", n/256, n%256))
			if err := sink.RegisterPolicyHit(context.Background(), ipHash, "p2"); err != nil {
				recordErr(err)
			}
		}(g)
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("并发登记失败: %v", firstErr)
	}
	length, err := client.HLen(context.Background(), key).Result()
	if err != nil {
		t.Fatal(err)
	}
	if length != int64(fields+1) {
		t.Fatalf("HLEN=%d want %d（并发不得丢 field）", length, fields+1)
	}
}
