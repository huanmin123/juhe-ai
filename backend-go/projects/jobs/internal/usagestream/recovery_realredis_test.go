package usagestream

// 真实 Redis 回收/水位集成测试（D-142 设计 §12#6/#7 依赖真 Redis 语义的
// 用例）：ghost 三层集合（miniredis 对已删除条目的 pending 直接过滤）、
// '(' 独占起点多页排空（miniredis 的 XPENDING 不支持 '(' 前缀，报
// "Invalid stream ID"）、水位 pending 源裁剪跳过与 >1024 放弃。
// 需要 JUHE_AI_TEST_EXTERNAL=1 与 JUHE_AI_TEST_REDIS_URL（可选
// JUHE_AI_TEST_REDIS_NAMESPACE，默认 dev-test-d142 一次性 namespace），
// 未设置一律 Skip；测后按前缀清理本组键。

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// newRealStreamConsumer 构造真 Redis 消费组件（脚本化 PG 驱动复用
// pipeline_test.go 的 streamDBState/scriptedConnector；Now/Clock 省略回落
// wall clock——脚本内 now 与 XPENDING idle 同源 Redis 时钟）。返回前执行
// XGROUP CREATE；Cleanup 销毁组并删除本组两键。
func newRealStreamConsumer(t *testing.T) (*Consumer, *streamDBState, goredis.UniversalClient, usagewriter.UsageStreamKeys) {
	t.Helper()
	if os.Getenv("JUHE_AI_TEST_EXTERNAL") != "1" {
		t.Skip("需要 JUHE_AI_TEST_EXTERNAL=1")
	}
	url := os.Getenv("JUHE_AI_TEST_REDIS_URL")
	if url == "" {
		t.Skip("JUHE_AI_TEST_REDIS_URL 未设置，跳过真实 Redis 集成测试")
	}
	namespace := os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE")
	if namespace == "" {
		namespace = "dev-test-d142"
	}
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: url})
	if err != nil {
		t.Fatalf("create redis client: %v", err)
	}
	keys := usagewriter.NewUsageStreamKeys(namespace)
	ctx := context.Background()
	state := &streamDBState{}
	consumer := NewConsumer(ConsumerConfig{
		Client: client,
		Keys:   keys,
		Store: usagewriter.NewPostgresShardStore(usagewriter.PostgresShardStoreConfig{
			DB:         openStreamScriptedDB(t, state),
			ShardCount: usagewriter.DefaultUsageShardCount,
		}),
	})
	if err := consumer.ensureGroup(ctx); err != nil {
		t.Fatalf("ensureGroup: %v", err)
	}
	t.Cleanup(func() {
		_ = client.XGroupDestroy(ctx, keys.Stream, keys.Group).Err()
		_ = client.Del(ctx, keys.Stream, keys.FirstSeen).Err()
		_ = client.Close()
	})
	return consumer, state, client, keys
}

// openStreamScriptedDB 用脚本化驱动打开 DB（与 newStreamTestConsumer 一致：
// database/sql Connector 注入，无需全局注册）。
func openStreamScriptedDB(t *testing.T, state *streamDBState) *sql.DB {
	t.Helper()
	db := sql.OpenDB(scriptedConnector{state: state})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// bumpIdle 以原生命令 XCLAIM 提升 pending idle（XClaimArgs 无 Idle 字段；
// 语法 XCLAIM key group consumer min-idle id... IDLE ms，选项在 ID 列表
// 之后）。
func bumpIdle(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys, idle time.Duration, ids ...string) {
	t.Helper()
	args := []any{"XCLAIM", keys.Stream, keys.Group, consumerName, "0"}
	args = append(args, anySlice(ids)...)
	args = append(args, "IDLE", strconv.FormatInt(idle.Milliseconds(), 10))
	if err := client.Do(context.Background(), args...).Err(); err != nil {
		t.Fatalf("XCLAIM IDLE: %v", err)
	}
}

func anySlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func TestStreamRecoveryExternalGhostThreeLayers(t *testing.T) {
	// §12#6 三层集合 C ⊇ L ⊇ R 完整形态：A 无 field 回填认领存活落库；
	// B field 超 10min 放弃预算放弃；C 消息被 XDEL（payload 丢失）→
	// XCLAIM 省略 → ghost 计数且 PEL 清空（真 Redis：XDEL 后 PEL 项仍在，
	// 与 miniredis 直接过滤不同）。
	consumer, _, client, keys := newRealStreamConsumer(t)
	idLive := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:18.000Z", nil)))
	idOver := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:19.000Z", nil)))
	idGhost := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:20.000Z", nil)))
	claimAll(t, client, keys)
	if pending := pendingCount(t, client, keys); pending != 3 {
		t.Fatalf("pending=%d", pending)
	}
	// 顺序约束：先提升 idle（消息全在，XCLAIM 才能置 IDLE），再 XDEL——
	// XCLAIM 对已删消息（探针实证）会直接删 PEL 项并省略该 ID，ghost 就
	// 活不到回收页脚本。
	bumpIdle(t, client, keys, 61*time.Second, idLive, idOver, idGhost)
	redisNow := redisNowMs(t, client)
	if err := client.HSet(context.Background(), keys.FirstSeen, idOver, redisNow-11*60_000).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.XDel(context.Background(), keys.Stream, idGhost).Err(); err != nil {
		t.Fatal(err)
	}
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	// Backfilled=2：A（存活回填认领）与 C（回填后才判 ghost，field 随
	// ghost 分支 HDEL 清理）。
	if stats.RecoveredClaims != 1 || stats.Backfilled != 2 {
		t.Fatalf("A 必须回填认领落库、C 回填后判 ghost: stats=%+v", stats)
	}
	if stats.RowsWritten != 1 {
		t.Fatalf("A 必须落库: stats=%+v", stats)
	}
	if stats.RetryAbandoned != 1 {
		t.Fatalf("B 必须按预算放弃: stats=%+v", stats)
	}
	if stats.GhostTrimmed != 1 {
		t.Fatalf("C 必须计 ghost: stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("ghost 的 PEL 项必须清空: pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamRecoveryExternalMultiPageDrain(t *testing.T) {
	// §12#6/#10：1050 pending（> 页大小 1000）两次 pass 排空——页 1 满 1000
	// 认领，页 2 以 '(' 独占起点取余 50（额度耗尽只回填），pass 2 认领余量。
	consumer, _, client, keys := newRealStreamConsumer(t)
	ids := make([]string, 0, 1050)
	for i := 0; i < 1050; i++ {
		createdAt := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).
			Add(time.Duration(i) * time.Millisecond)
		payload := streamTestPayload(t, streamTestInput(t, timefmt.FormatRFC3339Millis(createdAt), nil))
		ids = append(ids, xaddPayload(t, client, keys, payload))
	}
	claimPendingLoop(t, client, keys)
	if pending := pendingCount(t, client, keys); pending != 1050 {
		t.Fatalf("pending=%d", pending)
	}
	bumpIdle(t, client, keys, 61*time.Second, ids...)
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.RecoveredClaims != 1050 || stats.RowsWritten != 1050 || stats.Backfilled != 1050 {
		t.Fatalf("1050 条必须两 pass 全排空: stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamWatermarkExternalPendingTrimSkip(t *testing.T) {
	// §12#7 pending 源裁剪跳过：m0 ACK 存流（FirstEntry 锚点）、m1/m2
	// pending、m1 XDEL → XPENDING 仍列出 m1（真 Redis PEL 残留）→ XRANGE
	// 落空跳过计数，下一条 m2 承接水位。
	consumer, _, client, keys := newRealStreamConsumer(t)
	xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:01:00.000Z", nil))) // m0
	xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:01:30.000Z", nil))) // m1
	xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:02:00.000Z", nil))) // m2
	messages := claimAll(t, client, keys)
	if len(messages) != 3 {
		t.Fatalf("claim=%d", len(messages))
	}
	// m0 ACK（留 stream 锚定 FirstEntry），m1 XDEL（PEL 残留）。
	idM0 := messages[0].ID
	idM1 := messages[1].ID
	if _, err := client.XAck(context.Background(), keys.Stream, keys.Group, idM0).Result(); err != nil {
		t.Fatal(err)
	}
	if err := client.XDel(context.Background(), keys.Stream, idM1).Err(); err != nil {
		t.Fatal(err)
	}
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if watermark.UndeliveredOldest != "" {
		t.Fatalf("全部已投递时未投递源必须为空: %+v", watermark)
	}
	if watermark.Stats.WatermarkTrimSkipped != 1 {
		t.Fatalf("m1 必须计裁剪跳过: stats=%+v", watermark.Stats)
	}
	// m2 12:02:00 − O(60s) = 12:01:00。
	oldest, parseErr := timefmt.RequiredRFC3339Instant(watermark.PendingOldest, "水位")
	if parseErr != nil {
		t.Fatalf("watermark=%+v err=%v", watermark, parseErr)
	}
	if oldest != "2026-12-26T12:01:00.000Z" {
		t.Fatalf("oldest=%q", oldest)
	}
}

func TestStreamWatermarkExternalPendingGiveup(t *testing.T) {
	// §12#7 单轮连续跳过 >1024：1025 条 pending 全部 XDEL（真 Redis PEL 全
	// 残留，FirstEntry 空 → start='-' 全枚举）→ 放弃 pending 源并计数。
	consumer, _, client, keys := newRealStreamConsumer(t)
	ids := make([]string, 0, 1025)
	for i := 0; i < 1025; i++ {
		payload := streamTestPayload(t, streamTestInput(t, timefmt.FormatRFC3339Millis(
			time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Millisecond)), nil))
		ids = append(ids, xaddPayload(t, client, keys, payload))
	}
	// claimAll 单批 Count=1000 只认领 1000 条，必须循环读满（PEL 1025 项
	// 全枚举才够触发 >1024 放弃阈值）。
	claimPendingLoop(t, client, keys)
	if pending := pendingCount(t, client, keys); pending != 1025 {
		t.Fatalf("pending=%d", pending)
	}
	for _, id := range ids {
		if err := client.XDel(context.Background(), keys.Stream, id).Err(); err != nil {
			t.Fatal(err)
		}
	}
	watermark, err := consumer.Watermark(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if watermark.Stats.WatermarkTrimSkipped != 1025 || watermark.Stats.WatermarkPendingGiveup != 1 {
		t.Fatalf("stats=%+v", watermark.Stats)
	}
	if watermark.PendingOldest != "" || watermark.OldestCreatedAt != "" {
		t.Fatalf("放弃后必须按其余两源取水位: %+v", watermark)
	}
}

func TestStreamRecoveryExternalGhostPayloadFetchAfterTrim(t *testing.T) {
	// §12#6 二段 ghost 的 Go 面（设计 §5.3 recovery.go 注释分支）：认领后
	// payload 被 MAXLEN 裁剪 → fetchPayload false → 显式 finalize（XACK +
	// HDEL）清 PEL 与 field。消息在 Lua 认领与取数之间被裁剪的完整路径
	// 无法确定性注入，此处以单元形态验证两段行为。
	consumer, _, client, keys := newRealStreamConsumer(t)
	id := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:21.000Z", nil)))
	claimAll(t, client, keys)
	if err := client.HSet(context.Background(), keys.FirstSeen, id, redisNowMs(t, client)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.XDel(context.Background(), keys.Stream, id).Err(); err != nil {
		t.Fatal(err)
	}
	if _, ok := consumer.fetchPayload(context.Background(), id); ok {
		t.Fatal("已裁剪消息 fetchPayload 必须 false")
	}
	consumer.finalize(context.Background(), []string{id}, "ghost_payload_missing")
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("显式 ACK 后 pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("显式 HDEL 后 field 必须清空")
	}
}

func TestStreamRecoveryExternalPartialPageCap(t *testing.T) {
	// §12#6 pass 级 cap 部分页反例（v17 阻断 1）：页 1 = 1 存活 + 999 超预
	// 算、页 2 = 1000 存活 → 单 pass 实际认领 R = 1000（页内额度逐条递减：
	// 页 1 claimedThisPass=1，页 2 只认领 999），余 1 存活下一 pass 认领。
	consumer, _, client, keys := newRealStreamConsumer(t)
	ids := make([]string, 0, 2000)
	for i := 0; i < 2000; i++ {
		payload := streamTestPayload(t, streamTestInput(t, timefmt.FormatRFC3339Millis(
			time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Millisecond)), nil))
		ids = append(ids, xaddPayload(t, client, keys, payload))
	}
	claimPendingLoop(t, client, keys)
	if pending := pendingCount(t, client, keys); pending != 2000 {
		t.Fatalf("pending=%d", pending)
	}
	bumpIdle(t, client, keys, 61*time.Second, ids...)
	// 页 1 的 m2..m1000 预写超预算 field（value = now − 11min）。
	redisNow := redisNowMs(t, client)
	overBudget := make([]any, 0, 999*2)
	for i := 1; i < 1000; i++ {
		overBudget = append(overBudget, ids[i], redisNow-11*60_000)
	}
	if err := client.HSet(context.Background(), keys.FirstSeen, overBudget...).Err(); err != nil {
		t.Fatal(err)
	}
	entries, result, err := consumer.runRecoveryPass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.claimed != 1000 || result.abandoned != 999 || result.backfilled != 1001 {
		t.Fatalf("pass 1 R 必须=1000（1+999）、放弃 999: result=%+v entries=%d", result, len(entries))
	}
	if len(entries) != 1000 {
		t.Fatalf("存活批=%d", len(entries))
	}
	// pass 2：认领剩余 1 条存活（页 2 第 1000 条被额度跳过只回填）。
	entries2, result2, err := consumer.runRecoveryPass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result2.claimed != 1 || len(entries2) != 1 {
		t.Fatalf("pass 2 R 必须=1: result=%+v", result2)
	}
	// 直接调用 runRecoveryPass 不交付落库（executeRecoveryPass 职责）：
	// RowsWritten/RetryAbandoned 不入 stats；认领未 ACK 的 1000+1 条留 pending。
	if stats := consumer.Stats(); stats.RecoveredClaims != 1001 {
		t.Fatalf("RecoveredClaims=%d want 1001: stats=%+v", stats.RecoveredClaims, stats)
	}
	if pending := pendingCount(t, client, keys); pending != 1001 {
		t.Fatalf("认领未 ACK 的 pending=%d want 1001", pending)
	}
}

func TestStreamRecoveryExternalGhostQuotaSkip(t *testing.T) {
	// §12#6 ghost 额度跳过（v17 阻断 2）：1000 存活在前、ghost 在后 → pass 1
	// 额度耗尽时 ghost 被跳过留 pending，pass 2 获得额度时清理，field 不泄漏。
	consumer, _, client, keys := newRealStreamConsumer(t)
	ids := make([]string, 0, 1001)
	for i := 0; i < 1001; i++ {
		payload := streamTestPayload(t, streamTestInput(t, timefmt.FormatRFC3339Millis(
			time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Millisecond)), nil))
		ids = append(ids, xaddPayload(t, client, keys, payload))
	}
	claimPendingLoop(t, client, keys)
	// 顺序约束（同 ghost 三层）：先提 idle（消息全在），再 XDEL 末条。
	bumpIdle(t, client, keys, 61*time.Second, ids...)
	if err := client.XDel(context.Background(), keys.Stream, ids[1000]).Err(); err != nil {
		t.Fatal(err)
	}
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.RecoveredClaims != 1000 || stats.GhostTrimmed != 1 {
		t.Fatalf("ghost 须在获得额度的 pass 内清理: stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d（回填 field 须随 ghost 清理）", length)
	}
}

func TestStreamRecoveryExternalRepeatedCrashBackfillOnce(t *testing.T) {
	// §12#6 短间隔反复崩溃（v16 阻断 3 的简化变体）：崩溃残留 → 启动扫回填
	// → 回收认领 → 再次崩溃残留（field 已登记不重复回填）→ 回收排空。
	consumer, _, client, keys := newRealStreamConsumer(t)
	id := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:22.000Z", nil)))
	claimAll(t, client, keys)
	// 第一次"崩溃"：启动扫回填残留。
	consumer.runStartupScan(context.Background())
	if stats := consumer.Stats(); stats.Backfilled != 1 {
		t.Fatalf("首次回填必须=1: stats=%+v", stats)
	}
	// idle 越过阈值 → 回收认领落库。
	bumpIdle(t, client, keys, 61*time.Second, id)
	consumer.runRecoveryPasses(context.Background())
	if stats := consumer.Stats(); stats.RowsWritten != 1 || stats.RecoveredClaims != 1 {
		t.Fatalf("首次回收: stats=%+v", stats)
	}
	// 第二次"崩溃"残留（新消息认领后不处理，field 由终态 Lua 已删）。
	id2 := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:23.000Z", nil)))
	claimAll(t, client, keys)
	consumer.runStartupScan(context.Background())
	// 回填语义：首次回收终态已删 field → 残留无 field → 再次回填 1。
	if stats := consumer.Stats(); stats.Backfilled != 2 {
		t.Fatalf("第二次残留回填必须=1（累计 2）: stats=%+v", stats)
	}
	bumpIdle(t, client, keys, 61*time.Second, id2)
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.RowsWritten != 2 || stats.RecoveredClaims != 2 {
		t.Fatalf("第二次回收: stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamRecoveryExternalFirstSeenTTLExpiry(t *testing.T) {
	// §12#6 键 TTL 过期（v17 N14 降级态）：已登记 field 随键过期丢失 → 回收
	// 回填重建（value = now − idle，≈61s < 10min 预算）→ 认领落库不放弃。
	consumer, _, client, keys := newRealStreamConsumer(t)
	ids := make([]string, 0, 2)
	for i, createdAt := range []string{"2026-12-26T12:00:24.000Z", "2026-12-26T12:00:25.000Z"} {
		payload := streamTestPayload(t, streamTestInput(t, createdAt, nil))
		ids = append(ids, xaddPayload(t, client, keys, payload))
		_ = i
	}
	claimAll(t, client, keys)
	bumpIdle(t, client, keys, 61*time.Second, ids...)
	// 预置已登记 field（模拟在途条目已被回收登记），使 DEL 真实覆盖
	// "已登记 field 随键过期丢失"分支，而非空键删除。
	if err := client.HSet(context.Background(), keys.FirstSeen,
		map[string]any{ids[0]: "60000", ids[1]: "60000"}).Err(); err != nil {
		t.Fatal(err)
	}
	// 模拟键 TTL 过期：整键删除（field 全部丢失）。
	if err := client.Del(context.Background(), keys.FirstSeen).Err(); err != nil {
		t.Fatal(err)
	}
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.Backfilled != 2 || stats.RowsWritten != 2 || stats.RetryAbandoned != 0 {
		t.Fatalf("TTL 过期后回填重建并正常落库: stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
}
