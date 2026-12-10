package statsverify

// BUG-0386 回归（client-ip 聚合，真实 PG）：水位标记按 (created_at, id) 复合
// 等值定位时，定位键的 created_at 必须是选行 SELECT 读到的库内原始值
// （ParseRFC3339 + NowIso 规范化之前保留的 RawCreatedAt）。
//
// 本用例让库内 created_at 与规范化结果形态不同（秒精度 vs 毫秒精度）：若误把
// 规范化后的 CreatedAt 当定位键，复合等值 UPDATE 匹配不到行、行保持未标记、
// 下一轮被重新选中——据此断言回归。

import (
	"context"
	"testing"
	"time"
)

func TestClientIPStatsAggregationMarksRawCreatedAtOnPG(t *testing.T) {
	store, _ := w10cSvOpenKitStore(t)
	ctx := context.Background()
	now := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)
	mustExec(t, ctx, store.db, `INSERT INTO juhe_business.system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'usageStatsTimezone', $1, $2) ON CONFLICT (system_account_id, key) DO UPDATE SET value_json = EXCLUDED.value_json`,
		mustJSONString("UTC"), NowIso(now))

	// rec-raw 库内原始 created_at = 秒精度；scan 规范化后 CreatedAt =
	// 2026-04-18T10:00:00.000Z，与库内 text 不逐字节相等。
	bug0345SeedClientIPUsage(t, store, "rec-raw", "gateway", "1.1.1.1", "2026-04-18T10:00:00Z")

	processed, err := store.AggregateClientIPStatsBatch(ctx, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	if processed != 1 {
		t.Fatalf("首批 processed = %d want 1", processed)
	}
	if got := bug0345ClientIPAggregatedCount(t, store); got != 1 {
		t.Fatalf("已消费行数 = %d want 1（用规范化值当定位键会匹配不到行、保持 NULL）", got)
	}
	// 同批下轮不再被选中（标记未命中的行会留在待消费队列形成无限重放）。
	processed, err = store.AggregateClientIPStatsBatch(ctx, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	if processed != 0 {
		t.Fatalf("重复执行 processed = %d want 0", processed)
	}
}
