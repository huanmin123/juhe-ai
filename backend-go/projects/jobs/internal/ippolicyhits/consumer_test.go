package ippolicyhits

// D-142（设计 §6）读删消费面单测：miniredis 锁 HGETALL+DEL 原子读删与解析
// 守卫，pgtestkit 隔离 PG 库锁 500 chunk upsert 的累加/newest-wins 语句形状
// （迁自 gateway recordHitsPostgres 的生产同款 DDL）。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

func newConsumerTestRedis(t *testing.T) (goredis.UniversalClient, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, server
}

func newConsumerTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS juhe_stats;
			CREATE TABLE juhe_stats.client_ip_policy_hits (
				ip_hash TEXT NOT NULL,
				stat_date TEXT NOT NULL,
				policy_id TEXT NOT NULL,
				hit_count INTEGER NOT NULL,
				last_hit_at TEXT,
				updated_at TEXT NOT NULL,
				PRIMARY KEY (ip_hash, stat_date, policy_id)
			)`)
		return err
	})
}

func TestParseHitRowShapes(t *testing.T) {
	row, ok := parseHitRow("hash|2023-11-14|p1", "3|2023-11-14T22:13:20.000Z")
	if !ok || row.IPHash != "hash" || row.StatDate != "2023-11-14" || row.PolicyID != "p1" || row.HitCount != 3 || row.LastHitAt != "2023-11-14T22:13:20.000Z" {
		t.Fatalf("row=%+v ok=%v", row, ok)
	}
	for _, tc := range []struct{ field, value string }{
		{"hash|2023-11-14", "3|t"},          // field 段数不足
		{"hash|2023-11-14|p1|extra", "3|t"}, // field 段数过多
		{"|2023-11-14|p1", "3|t"},           // ipHash 空
		{"hash|2023-11-14| ", "3|t"},        // policyId 空
		{"hash|2023-11-14|p1", "3"},         // value 缺 lastHitAt
		{"hash|2023-11-14|p1", "abc|t"},     // count 非数字
		{"hash|2023-11-14|p1", "0|t"},       // count < 1
		{"hash|2023-11-14|p1", "3|"},        // lastHitAt 空
	} {
		if _, ok := parseHitRow(tc.field, tc.value); ok {
			t.Fatalf("shape (%q, %q) 必须解析失败", tc.field, tc.value)
		}
	}
}

func TestConsumeOnceReadsDeletesAndUpserts(t *testing.T) {
	client, _ := newConsumerTestRedis(t)
	db := newConsumerTestDB(t)
	consumer, err := NewConsumer(client, "devlocal", db, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := usagewriter.IPPolicyHitsKey("devlocal")
	ctx := context.Background()
	if err := client.HSet(ctx, key,
		"a|2023-11-14|p1", "3|2023-11-14T22:13:20.000Z",
		"b|2023-11-15|p2", "1|2023-11-15T01:00:00.000Z",
		"bad-shape", "1|x",
	).Err(); err != nil {
		t.Fatal(err)
	}
	rows, err := consumer.ConsumeOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("rows=%d want 2（坏 shape 跳过）", rows)
	}
	// 读删原子：hash 已清空（DEL 连 TTL 一起移除）。
	if length, _ := client.HLen(ctx, key).Result(); length != 0 {
		t.Fatalf("读删后 HLen=%d", length)
	}
	if ttl, _ := client.TTL(ctx, key).Result(); ttl > 0 {
		t.Fatalf("DEL 必须移除 TTL: ttl=%v", ttl)
	}
	var count int64
	var lastHitAt string
	if err := db.QueryRow(`SELECT hit_count, last_hit_at FROM juhe_stats.client_ip_policy_hits WHERE ip_hash = 'a'`).Scan(&count, &lastHitAt); err != nil {
		t.Fatal(err)
	}
	if count != 3 || lastHitAt != "2023-11-14T22:13:20.000Z" {
		t.Fatalf("count=%d lastHitAt=%s", count, lastHitAt)
	}
	var statDate string
	if err := db.QueryRow(`SELECT stat_date FROM juhe_stats.client_ip_policy_hits WHERE ip_hash = 'b'`).Scan(&statDate); err != nil {
		t.Fatal(err)
	}
	if statDate != "2023-11-15" {
		t.Fatalf("statDate=%s", statDate)
	}
	// 空键轮询：无错 0 行（ip-policy-hits-consumer 10s 常态路径）。
	rows, err = consumer.ConsumeOnce(ctx)
	if err != nil || rows != 0 {
		t.Fatalf("空键 rows=%d err=%v", rows, err)
	}
}

func TestConsumeOnceUpsertAccumulatesAcrossRounds(t *testing.T) {
	client, _ := newConsumerTestRedis(t)
	db := newConsumerTestDB(t)
	consumer, err := NewConsumer(client, "devlocal", db, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := usagewriter.IPPolicyHitsKey("devlocal")
	ctx := context.Background()
	// 两轮读删同一 field：hit_count 累加（5 = 3+2）、last_hit_at newest-wins。
	for _, round := range []struct {
		count int
		at    string
	}{
		{3, "2023-11-14T22:13:20.000Z"},
		{2, "2023-11-14T23:00:00.000Z"},
	} {
		if err := client.HSet(ctx, key, "a|2023-11-14|p1",
			fmt.Sprintf("%d|%s", round.count, round.at)).Err(); err != nil {
			t.Fatal(err)
		}
		if _, err := consumer.ConsumeOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	var lastHitAt string
	if err := db.QueryRow(`SELECT hit_count, last_hit_at FROM juhe_stats.client_ip_policy_hits WHERE ip_hash = 'a'`).Scan(&count, &lastHitAt); err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("count=%d want 5", count)
	}
	if lastHitAt != "2023-11-14T23:00:00.000Z" {
		t.Fatalf("lastHitAt=%s want newest", lastHitAt)
	}
}

func TestUpsertHitRowsChunked(t *testing.T) {
	db := newConsumerTestDB(t)
	rows := make([]HitRow, 0, usagewriter.UsageIPHitChunkSize+1)
	at := "2023-11-14T22:13:20.000Z"
	for i := 0; i < usagewriter.UsageIPHitChunkSize+1; i++ {
		rows = append(rows, HitRow{
			IPHash:    fmt.Sprintf("%04d", i) + strings.Repeat("a", 60),
			StatDate:  "2023-11-14",
			PolicyID:  "p1",
			HitCount:  2,
			LastHitAt: at,
		})
	}
	if err := UpsertHitRows(context.Background(), db, rows, time.Now().UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}
	var total int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM juhe_stats.client_ip_policy_hits`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != usagewriter.UsageIPHitChunkSize+1 {
		t.Fatalf("rows=%d want %d（chunk 循环）", total, usagewriter.UsageIPHitChunkSize+1)
	}
}

func TestNewConsumerRequiresClientAndDB(t *testing.T) {
	client, _ := newConsumerTestRedis(t)
	if _, err := NewConsumer(nil, "devlocal", nil, nil); err == nil {
		t.Fatal("nil client 必须报错")
	}
	if _, err := NewConsumer(client, "devlocal", nil, nil); err == nil {
		t.Fatal("nil db 必须报错")
	}
}
