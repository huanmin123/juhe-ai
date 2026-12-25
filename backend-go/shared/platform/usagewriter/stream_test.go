package usagewriter

// Stream 键合成与生产侧交付器单测（D-142 设计 §5.1/§5.2）。

import (
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestNewUsageStreamKeys(t *testing.T) {
	keys := NewUsageStreamKeys("dev")
	wantStream := "juhe-ai:{dev:usagequeue}:queue:usage-events"
	if keys.Stream != wantStream {
		t.Fatalf("stream = %s, want %s", keys.Stream, wantStream)
	}
	if keys.Group != "juhe-ai:{dev:usagequeue}:usage-events-writers" {
		t.Fatalf("group = %s", keys.Group)
	}
	if keys.FirstSeen != "juhe-ai:{dev:usagequeue}:usage-events:first-seen" {
		t.Fatalf("firstSeen = %s", keys.FirstSeen)
	}
	if keys.Namespace != "dev:usagequeue" {
		t.Fatalf("namespace = %s", keys.Namespace)
	}
	// 不得嵌套 hash tag：键内只允许一个 `{`（§5.1 禁止把 {usagequeue} 字面
	// 量传给 TaggedNamespacedKey）。
	for name, key := range map[string]string{"stream": keys.Stream, "firstSeen": keys.FirstSeen} {
		if strings.Count(key, "{") != 1 || strings.Count(key, "}") != 1 {
			t.Fatalf("%s key nested hash tag: %s", name, key)
		}
	}
	// 空 root：域段独占 namespace，同样不得嵌套。
	empty := NewUsageStreamKeys("")
	if empty.Stream != "juhe-ai:{usagequeue}:queue:usage-events" {
		t.Fatalf("empty root stream = %s", empty.Stream)
	}
}

func TestUsageStreamProducerDeliversAndCounts(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	producer := NewUsageStreamProducer(UsageStreamProducerConfig{
		Client: client,
		Keys:   NewUsageStreamKeys("devtest"),
	})
	input := UsageRecordInput{TraceID: "t1", TrafficSource: TrafficSourceGateway, SystemAccountID: "sys", Success: true}

	for i := 0; i < 3; i++ {
		if err := producer.Deliver(t.Context(), input); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}
	if got, _ := client.XLen(t.Context(), keysStreamName("devtest")).Result(); got != 3 {
		t.Fatalf("xlen = %d, want 3", got)
	}
	stats := producer.Stats()
	if stats.Accepted != 3 || stats.DroppedXADD != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	// payload 字段可解码回记录。
	entries, err := client.XRange(t.Context(), NewUsageStreamKeys("devtest").Stream, "-", "+").Result()
	if err != nil || len(entries) != 3 {
		t.Fatalf("xrange: %v len=%d", err, len(entries))
	}
	payload := []byte(entries[0].Values[UsageStreamPayloadField].(string))
	decoded, err := DecodeUsageStreamPayload(payload)
	if err != nil {
		t.Fatalf("stored payload decode: %v", err)
	}
	if decoded.TraceID != "t1" || decoded.SystemAccountID != "sys" {
		t.Fatalf("stored payload drifted: %+v", decoded)
	}
}

func TestUsageStreamProducerCircuitOpenDrops(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	producer := NewUsageStreamProducer(UsageStreamProducerConfig{
		Client:  client,
		Keys:    NewUsageStreamKeys("devtest"),
		Circuit: UsageStreamCircuitFunc(func() bool { return true }),
	})
	input := UsageRecordInput{TraceID: "t1", TrafficSource: TrafficSourceGateway}

	if err := producer.Deliver(t.Context(), input); err != nil {
		t.Fatalf("deliver must not surface business errors: %v", err)
	}
	if got, _ := client.XLen(t.Context(), keysStreamName("devtest")).Result(); got != 0 {
		t.Fatalf("circuit-open must not XADD, xlen=%d", got)
	}
	stats := producer.Stats()
	if stats.DroppedCircuitOpen != 1 || stats.Accepted != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestUsageStreamProducerOversizeStripsSnapshotsThenDrops(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	producer := NewUsageStreamProducer(UsageStreamProducerConfig{
		Client: client,
		Keys:   NewUsageStreamKeys("devtest"),
	})

	// 快照超限：剥离后复测通过，快照剥离计数、标量保留落 Stream。
	hugeSnapshot := NewOrderedObject().Set("bodyText", strings.Repeat("x", UsageStreamMaxPayloadBytes))
	input := UsageRecordInput{TraceID: "t1", TrafficSource: TrafficSourceGateway, RequestSnapshot: hugeSnapshot, ResponseSnapshot: hugeSnapshot}
	if err := producer.Deliver(t.Context(), input); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	stats := producer.Stats()
	if stats.SnapshotStripped != 1 || stats.DroppedOversize != 0 || stats.Accepted != 1 {
		t.Fatalf("stats after strip = %+v", stats)
	}
	entries, _ := client.XRange(t.Context(), NewUsageStreamKeys("devtest").Stream, "-", "+").Result()
	if len(entries) != 1 {
		t.Fatalf("stripped record must be delivered, entries=%d", len(entries))
	}
	decoded, err := DecodeUsageStreamPayload([]byte(entries[0].Values[UsageStreamPayloadField].(string)))
	if err != nil {
		t.Fatalf("stripped payload decode: %v", err)
	}
	if decoded.RequestSnapshot != nil || decoded.ResponseSnapshot != nil || decoded.TraceID != "t1" {
		t.Fatalf("stripped payload drifted: %+v", decoded)
	}

	// 剥离后仍超限（标量本体过大，异常实现兜底）：丢弃 + oversize 原因标，
	// 禁止 XADD。
	oversize := UsageRecordInput{TraceID: "t2", TrafficSource: TrafficSourceGateway, ErrorMessage: strings.Repeat("y", UsageStreamMaxPayloadBytes+1024)}
	if err := producer.Deliver(t.Context(), oversize); err != nil {
		t.Fatalf("deliver oversize: %v", err)
	}
	stats = producer.Stats()
	if stats.DroppedOversize != 1 || stats.Accepted != 1 {
		t.Fatalf("stats after oversize = %+v", stats)
	}
	entries, _ = client.XRange(t.Context(), NewUsageStreamKeys("devtest").Stream, "-", "+").Result()
	if len(entries) != 1 {
		t.Fatalf("oversize record must not be delivered, entries=%d", len(entries))
	}
}

func TestUsageStreamProducerXADDFailureDrops(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	keys := NewUsageStreamKeys("devtest")
	producer := NewUsageStreamProducer(UsageStreamProducerConfig{Client: client, Keys: keys})
	mr.Close() // Redis 不可达：XADD 失败丢弃计数，不返回业务错误。

	if err := producer.Deliver(t.Context(), UsageRecordInput{TraceID: "t1"}); err != nil {
		t.Fatalf("deliver must not surface business errors: %v", err)
	}
	stats := producer.Stats()
	if stats.DroppedXADD != 1 || stats.Accepted != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

// keysStreamName 是测试内从 root namespace 推导 Stream 键名的 helper。
func keysStreamName(root string) string {
	return NewUsageStreamKeys(root).Stream
}

func TestUsageStreamProducerConcurrentDeliverAndStats(t *testing.T) {
	// 请求收尾协程并发 Deliver、/health 并发读 Stats：计数必须无数据竞争且
	// 精确汇总（-race 下验证）。
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	producer := NewUsageStreamProducer(UsageStreamProducerConfig{
		Client: client,
		Keys:   NewUsageStreamKeys("devtest"),
	})
	const goroutines, perGoroutine = 8, 25
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				if err := producer.Deliver(t.Context(), UsageRecordInput{TraceID: "t", TrafficSource: TrafficSourceGateway}); err != nil {
					t.Errorf("deliver: %v", err)
				}
				_ = producer.Stats()
			}
		}()
	}
	wg.Wait()
	stats := producer.Stats()
	if stats.Accepted != goroutines*perGoroutine || stats.DroppedXADD != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}
