package usagestream

// ingestgate 三源水位探测单测（D-142 设计 §12#7）：未投递源乱序覆盖（ID 序
// 与 createdAt 序相反、偏移 ≤ O 时首条 − O 覆盖真实最小，不遍历全量）、
// XRANGE 严格边界（停流最后一条已 ACK 不入水位）、pending 源、内存源与
// Ready 心跳。pending 源裁剪跳过 / >1024 放弃依赖真实 Redis 语义
// （miniredis 对已删除 pending 条目直接过滤），见 recovery_realredis_test.go。

import (
	"context"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// watermarkTestCases 构造三条 createdAt 与 ID 序相反的消息（首条最新）。
func watermarkTestCases(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys) []string {
	t.Helper()
	inputs := []usagewriter.UsageRecordInput{
		streamTestInput(t, "2026-12-26T12:03:00.000Z", nil), // ID 最小、createdAt 最新
		streamTestInput(t, "2026-12-26T12:02:30.000Z", nil),
		streamTestInput(t, "2026-12-26T12:02:10.000Z", nil), // 真实最小
	}
	ids := make([]string, 0, len(inputs))
	for _, input := range inputs {
		ids = append(ids, xaddPayload(t, client, keys, streamTestPayload(t, input)))
	}
	return ids
}

func TestStreamWatermarkUndeliveredOrderingCoversReversedCreatedAt(t *testing.T) {
	// §12#7 未投递源乱序场景：ID 序与 createdAt 序相反、偏移 ≤ O=60s——
	// probe 只取首条（ID 最小 = createdAt 最新）减 O，覆盖真实最小值
	// （12:02:10），不遍历全量。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	watermarkTestCases(t, client, keys)
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 首条 12:03:00 − 60s = 12:02:00 ≤ 真实最小 12:02:10 ✓。
	oldest, err := timefmt.RequiredRFC3339Instant(watermark.UndeliveredOldest, "水位")
	if err != nil {
		t.Fatalf("watermark=%+v err=%v", watermark, err)
	}
	stamp, parseErr := time.Parse(time.RFC3339Nano, oldest)
	if parseErr != nil {
		t.Fatalf("oldest=%q", oldest)
	}
	want := time.Date(2026, 12, 26, 12, 2, 0, 0, time.UTC)
	if !stamp.Equal(want) {
		t.Fatalf("oldest=%s want %s", oldest, timefmt.FormatRFC3339Millis(want))
	}
	if watermark.PendingOldest != "" || watermark.InFlightOldest != "" {
		t.Fatalf("无 pending/内存源时必须为空: %+v", watermark)
	}
	if watermark.Ready {
		t.Fatal("循环未启动 Ready 必须 false")
	}
}

func TestStreamWatermarkStrictBoundaryExcludesAckedLastMessage(t *testing.T) {
	// §12#7 XRANGE 严格边界：停流最后一条已 ACK 消息（last-delivered）不入
	// 水位——'(id' 排除已投递消息；ACK 后 PEL 亦空，pending 源为空。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	inputs := []usagewriter.UsageRecordInput{
		streamTestInput(t, "2026-12-26T12:03:00.000Z", nil),
		streamTestInput(t, "2026-12-26T12:02:30.000Z", nil),
	}
	var ids []string
	for _, input := range inputs {
		ids = append(ids, xaddPayload(t, client, keys, streamTestPayload(t, input)))
	}
	messages := claimAll(t, client, keys)
	if len(messages) != 2 {
		t.Fatalf("claim=%d", len(messages))
	}
	if _, err := client.XAck(context.Background(), keys.Stream, keys.Group, ids...).Result(); err != nil {
		t.Fatal(err)
	}
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if watermark.UndeliveredOldest != "" || watermark.PendingOldest != "" {
		t.Fatalf("已投递且已 ACK 消息不得入水位: %+v", watermark)
	}
}

func TestStreamWatermarkPendingSource(t *testing.T) {
	// §12#7 pending 源：全部已认领未终态 → 未投递源为空，pending 首条
	// createdAt − O 承接水位（崩溃残留可见）。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	inputs := []usagewriter.UsageRecordInput{
		streamTestInput(t, "2026-12-26T12:03:00.000Z", nil),
		streamTestInput(t, "2026-12-26T12:02:30.000Z", nil),
	}
	var ids []string
	for _, input := range inputs {
		ids = append(ids, xaddPayload(t, client, keys, streamTestPayload(t, input)))
	}
	messages := claimAll(t, client, keys)
	if len(messages) != 2 {
		t.Fatalf("claim=%d", len(messages))
	}
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if watermark.UndeliveredOldest != "" {
		t.Fatalf("全部已投递时未投递源必须为空: %+v", watermark)
	}
	// pending 首条 12:03:00 − 60s = 12:02:00。
	oldest, parseErr := timefmt.RequiredRFC3339Instant(watermark.PendingOldest, "水位")
	if parseErr != nil {
		t.Fatalf("watermark=%+v err=%v", watermark, parseErr)
	}
	stamp, err := time.Parse(time.RFC3339Nano, oldest)
	if err != nil {
		t.Fatalf("oldest=%q", oldest)
	}
	want := time.Date(2026, 12, 26, 12, 2, 0, 0, time.UTC)
	if !stamp.Equal(want) {
		t.Fatalf("oldest=%s want %s", oldest, timefmt.FormatRFC3339Millis(want))
	}
}

func TestStreamWatermarkInFlightSource(t *testing.T) {
	consumer, _, _, _, _, _ := newStreamTestConsumer(t, nil)
	// 内存源：在途批次最早 createdAt（精确最小值，不减 O）。
	consumer.setInFlightOldest("2026-12-26T12:00:30.000Z")
	defer consumer.clearInFlightOldest()
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if watermark.InFlightOldest != "2026-12-26T12:00:30.000Z" {
		t.Fatalf("inFlight=%q", watermark.InFlightOldest)
	}
	if watermark.OldestCreatedAt != "2026-12-26T12:00:30.000Z" {
		t.Fatalf("oldest=%q", watermark.OldestCreatedAt)
	}
}

func TestStreamWatermarkReadyHeartbeat(t *testing.T) {
	// §12#7 Ready 心跳：未启动 = false；心跳后 = true；心跳距今 >120s =
	// false（空载与停滞可区分）。
	consumer, _, _, _, _, _ := newStreamTestConsumer(t, nil)
	if consumer.Ready() {
		t.Fatal("循环未启动 Ready 必须 false")
	}
	consumer.heartbeat()
	if !consumer.Ready() {
		t.Fatal("心跳后必须 Ready")
	}
	consumer.heartbeatUnixNano.Store(time.Now().Add(-121 * time.Second).UnixNano())
	if consumer.Ready() {
		t.Fatal("心跳超 120s 必须 false")
	}
}

func TestStreamEarliestISO(t *testing.T) {
	if got := earliestISO("", "", ""); got != "" {
		t.Fatalf("全空=%q", got)
	}
	earliest := earliestISO("2026-12-26T12:00:05.000Z", "2026-12-26T12:00:01.000Z", "2026-12-26T12:00:03.000Z")
	if earliest != "2026-12-26T12:00:01.000Z" {
		t.Fatalf("earliest=%q", earliest)
	}
	if got := earliestISO("bad", "2026-12-26T12:00:01.000Z"); got != "2026-12-26T12:00:01.000Z" {
		t.Fatalf("非法串必须跳过: %q", got)
	}
}
