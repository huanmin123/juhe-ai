package statsagg

// BUG-0386 回归（真实 PG）：水位标记按 (created_at, id) 复合等值定位时，定位键
// 的 created_at 必须是选行 SELECT 读到的库内原始值，且命中数必须与 keys 数一致
// （精确命中护栏）。
//
// 基础用例让库内 created_at 与规范化结果形态不同（秒精度 vs 毫秒精度）：若实现
// 误把规范化后的 CreatedAt 当定位键，复合等值 UPDATE 匹配不到行、行保持未
// 标记、下一轮被重新选中——据此断言回归。批内同时放一条规范形态行，锁定
// unnest 两数组 zip 行对在真实 PG 上的下标对齐。
//
// 另补两个复审 A2 证据用例：
//  1. 分区形态：kit 载体是非分区最小表，生产 usage_records 是 PARTITION BY
//     RANGE (created_at) 分区表——复合定位的「每分区主键索引点查」路径只能在
//     分区形态上验证。测试内以最小列集重建分区父表 + 子表（隔离库随测试删除，
//     无残留；kit DDL 无引用 usage_records 的 FK）。
//  2. 批规模：一次标记调用携带 >=2000 个复合键，命中数与 keys 数一致（大数组
//     unnest 参数路径）。

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestMarkUsageRecordsConsumedMatchesRawCreatedAtOnPG(t *testing.T) {
	env := newPGTestEnv(t)
	// rec-raw 库内原始 created_at = 秒精度；scan 规范化后 CreatedAt =
	// 2026-04-18T10:15:00.000Z，与库内 text 不逐字节相等。
	env.seedUsageRecord(UsageStatsRecordRow{
		ID: "rec-raw", SystemAccountID: "bob", TraceID: "tr-raw", TrafficSource: "gateway",
		ProviderCode: strPtr("openai"), Model: strPtr("gpt-5"), Success: 1,
		InputTokens: f64Ptr(3), CostUsd: f64Ptr(0.01),
		CreatedAt: "2026-04-18T10:15:00Z",
	})
	env.seedUsageRecord(UsageStatsRecordRow{
		ID: "rec-canonical", SystemAccountID: "bob", TraceID: "tr-canonical", TrafficSource: "gateway",
		ProviderCode: strPtr("openai"), Model: strPtr("gpt-5"), Success: 1,
		InputTokens: f64Ptr(5), CostUsd: f64Ptr(0.01),
		CreatedAt: "2026-04-18T10:20:00.000Z",
	})
	aggregator := env.aggregator()
	ctx := context.Background()

	processed, err := aggregator.AggregateUsageStatsBatch(ctx, AggregateOptions{BatchSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	if processed != 2 {
		t.Fatalf("首批 processed = %d want 2", processed)
	}
	// 复合定位命中库内原始值：两条水位列均已打点（用规范化值当定位键时
	// rec-raw 匹配不到行、保持 NULL）。
	if marked := env.queryFloats(`SELECT count(*) FROM juhe_usage.usage_records WHERE usage_stats_aggregated_at IS NOT NULL`); len(marked) != 1 || marked[0] != 2 {
		t.Fatalf("已消费行数 = %v want 2", marked)
	}
	if pending := env.queryFloats(`SELECT count(*) FROM juhe_usage.usage_records WHERE usage_stats_aggregated_at IS NULL`); len(pending) != 1 || pending[0] != 0 {
		t.Fatalf("待消费行数 = %v want 0", pending)
	}
	// 同批下轮不再被选中（标记未命中的行会留在待消费队列形成无限重放）。
	processed, err = aggregator.AggregateUsageStatsBatch(ctx, AggregateOptions{BatchSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	if processed != 0 {
		t.Fatalf("重复执行 processed = %d want 0", processed)
	}
}

// TestMarkUsageRecordsConsumedHitsPartitionedTableOnPG 覆盖分区形态（复审 A2）：
// 生产 usage_records 是 PARTITION BY RANGE (created_at) 分区表、主键
// (created_at, id)，复合定位的「每分区主键索引点查」路径只能在分区形态上
// 验证。kit 载体是非分区最小表且无其他表引用 usage_records（kit DDL 无 FK），
// 测试内 DROP 后按生产对齐的最小列集重建分区父表 + 子表。
func TestMarkUsageRecordsConsumedHitsPartitionedTableOnPG(t *testing.T) {
	env := newPGTestEnv(t)
	env.exec(`DROP TABLE IF EXISTS juhe_usage.usage_records CASCADE`)
	env.exec(`CREATE TABLE juhe_usage.usage_records (
		id text NOT NULL,
		usage_stats_aggregated_at text,
		client_ip_stats_aggregated_at text,
		created_at text NOT NULL,
		PRIMARY KEY (created_at, id)
	) PARTITION BY RANGE (created_at)`)
	env.exec(`CREATE TABLE juhe_usage.usage_records_20260418 PARTITION OF juhe_usage.usage_records
		FOR VALUES FROM ('2026-04-18') TO ('2026-04-19')`)
	env.exec(`INSERT INTO juhe_usage.usage_records (id, created_at) VALUES ('rec-part', '2026-04-18T10:15:00Z')`)
	ctx := context.Background()

	// 复合定位在分区表上命中：秒精度原始值等值匹配库内 text，水位列经分区
	// 路由到子表打点。
	if err := MarkUsageRecordsConsumed(ctx, env.db, UsageRecordConsumptionUsageStats,
		[]UsageRecordKey{{CreatedAt: "2026-04-18T10:15:00Z", ID: "rec-part"}},
		"2026-04-18T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if marked := env.queryFloats(`SELECT count(*) FROM juhe_usage.usage_records WHERE usage_stats_aggregated_at IS NOT NULL`); len(marked) != 1 || marked[0] != 1 {
		t.Fatalf("分区表已消费行数 = %v want 1", marked)
	}
	// 分区形态上同样触发精确命中护栏：规范化形态 created_at 匹配不到行，
	// 命中 0/1 显式报错而非静默成功。
	err := MarkUsageRecordsConsumed(ctx, env.db, UsageRecordConsumptionClientIPStats,
		[]UsageRecordKey{{CreatedAt: "2026-04-18T10:15:00.000Z", ID: "rec-part"}},
		"2026-04-18T11:00:00.000Z")
	if err == nil || !strings.Contains(err.Error(), "命中 0/1 行") {
		t.Fatalf("分区表 0 行命中应报错, got %v", err)
	}
}

// TestMarkUsageRecordsConsumedBatchScaleOnPG 覆盖批规模（复审 A2）：一次标记
// 调用携带 2000 个复合键（大数组 unnest 参数路径），命中数必须与 keys 数一致
// （精确命中护栏下，不一致会直接报错）。
func TestMarkUsageRecordsConsumedBatchScaleOnPG(t *testing.T) {
	env := newPGTestEnv(t)
	const batchSize = 2000
	// 单条 INSERT ... SELECT 批量播种；id 唯一、created_at 共用秒精度原始形态
	// （(created_at, id) 复合键靠 id 区分，覆盖 unnest zip 行对的重复 a 值）。
	env.exec(fmt.Sprintf(`INSERT INTO juhe_usage.usage_records
		(id, system_account_id, trace_id, traffic_source, created_at)
		SELECT 'rec-' || g, 'bob', 'tr-' || g, 'gateway', '2026-04-18T10:15:00Z'
		FROM generate_series(1, %d) AS g`, batchSize))
	keys := make([]UsageRecordKey, 0, batchSize)
	for i := 1; i <= batchSize; i++ {
		keys = append(keys, UsageRecordKey{CreatedAt: "2026-04-18T10:15:00Z", ID: fmt.Sprintf("rec-%d", i)})
	}

	if err := MarkUsageRecordsConsumed(context.Background(), env.db, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if marked := env.queryFloats(`SELECT count(*) FROM juhe_usage.usage_records WHERE usage_stats_aggregated_at IS NOT NULL`); len(marked) != 1 || marked[0] != batchSize {
		t.Fatalf("批规模已消费行数 = %v want %d", marked, batchSize)
	}
}
