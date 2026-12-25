package usagestream

// pending 回收状态机单测（D-142 设计 §12#6）：杀 consumer 留 pending → 回收
// 认领落库；启动登记扫只回填；同页三层集合 C ⊇ L ⊇ R（存活 A / 超预算 B /
// ghost C）；pass 级认领额度 ≤1000 与多 pass 排空；启动扫 cap 满分支；弃权
// 逐候选截断（HLEN=99999+2）；field 上限满回收终态；键名 DomainNamespace
// 同 hash tag 断言。

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// seedFirstSeenFields 以 HSet 批量预置 first-seen field（cap 类用例的 HLEN
// 基线；field 名无消息对应，值随意）。
func seedFirstSeenFields(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys, count int) {
	t.Helper()
	pairs := make([]any, 0, count*2)
	for i := 0; i < count; i++ {
		pairs = append(pairs, fmt.Sprintf("seed-%08d", i), "0")
	}
	if err := client.HSet(context.Background(), keys.FirstSeen, pairs...).Err(); err != nil {
		t.Fatalf("seed first-seen: %v", err)
	}
}

// claimPendingLoop 以消费名读走全部新消息（>UsageBatchSize 时循环）。
func claimPendingLoop(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys) []string {
	t.Helper()
	// 以 XLEN 驱动读取终点（测试键位每次用例重建，XLEN = 待读新消息数，
	// 读满即停）：不依赖 `>` 非阻塞空读返回 Nil——部分 Redis 代理/实例对
	// 裸空读不响应（dev 6380 实测卡死，2026-12-26，T435），读取终点与
	// 服务端空读行为解耦。
	xlen, err := client.XLen(context.Background(), keys.Stream).Result()
	if err != nil {
		t.Fatalf("XLen: %v", err)
	}
	target := int(xlen)
	ids := make([]string, 0, target)
	for len(ids) < target {
		result, err := client.XReadGroup(context.Background(), &goredis.XReadGroupArgs{
			Group: keys.Group, Consumer: consumerName, Streams: []string{keys.Stream, ">"},
			Count: usagewriter.UsageBatchSize,
		}).Result()
		if err != nil {
			if errorsIs(err, goredis.Nil) {
				break
			}
			t.Fatalf("XReadGroup: %v", err)
		}
		if len(result) == 0 {
			break
		}
		for _, message := range result[0].Messages {
			ids = append(ids, message.ID)
		}
		if len(result[0].Messages) < usagewriter.UsageBatchSize && len(ids) >= target {
			break
		}
	}
	return ids
}

// errorsIs 是 errors.Is 的本地短名（recovery.go 既有 errorsIsGroupMissing 的
// 兄弟写法，避免测试里拼错）。
func errorsIs(err, target error) bool {
	return err != nil && (err == target || sameErrorText(err, target))
}

func sameErrorText(err, target error) bool {
	return err.Error() == target.Error()
}

func TestStreamRecoveryClaimsPendingAfterRestart(t *testing.T) {
	// §12#6：杀 consumer 留 pending → 重启后回收 pass（XPENDING + XCLAIM）
	// 认领 → 落库 → 终态 XACK+HDEL；first-seen 由回收回填（②）承接、终态
	// 后无泄漏。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, nil)
	payloadA := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:07.000Z", nil))
	payloadB := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:08.000Z", nil))
	xaddPayload(t, client, keys, payloadA)
	xaddPayload(t, client, keys, payloadB)
	claimAll(t, client, keys)
	if pending := pendingCount(t, client, keys); pending != 2 {
		t.Fatalf("pending=%d", pending)
	}
	// 模拟停机窗口：idle 越过回收阈值。
	server.SetTime(time.Now().Add(61 * time.Second))
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.RowsWritten != 2 || stats.RecoveredClaims != 2 || stats.Backfilled != 2 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d（回收后必须无泄漏）", length)
	}
}

func TestStreamFetchClaimedPayloadsPipelineGhostAndError(t *testing.T) {
	// 回收 pass 结束后统一 pipeline 取 payload：存在消息返回 entry、缺失消息
	// 归 ghostIDs；Redis 读取错误必须返回 error（不得按 ghost 终态丢弃）。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, nil)
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:13.000Z", nil))
	id := xaddPayload(t, client, keys, payload)
	entries, ghosts, err := consumer.fetchClaimedPayloads(context.Background(), []string{id, "9999999999999-0"})
	if err != nil {
		t.Fatalf("fetchClaimedPayloads: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != id || len(entries[0].Payload) == 0 {
		t.Fatalf("entries=%+v", entries)
	}
	if len(ghosts) != 1 || ghosts[0] != "9999999999999-0" {
		t.Fatalf("ghosts=%v", ghosts)
	}
	server.Close()
	if _, ghosts, err := consumer.fetchClaimedPayloads(context.Background(), []string{id}); err == nil || len(ghosts) != 0 {
		t.Fatalf("Redis 读取错误不得当 ghost: err=%v ghosts=%v", err, ghosts)
	}
}

func TestStreamStartupScanBackfillsWithoutClaim(t *testing.T) {
	// 启动登记扫：idle < 60s 的崩溃残留当场登记（不认领不放弃）；此后越过
	// idle 阈值由常规回收认领。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, nil)
	payloadA := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:09.000Z", nil))
	payloadB := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:10.000Z", nil))
	xaddPayload(t, client, keys, payloadA)
	xaddPayload(t, client, keys, payloadB)
	claimAll(t, client, keys)
	consumer.runStartupScan(context.Background())
	stats := consumer.Stats()
	if stats.Backfilled != 2 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 2 {
		t.Fatalf("启动扫不得认领/放弃: pending=%d", pending)
	}
	// 常规回收：idle ≥60s 后认领落库。
	server.SetTime(time.Now().Add(61 * time.Second))
	consumer.runRecoveryPasses(context.Background())
	stats = consumer.Stats()
	if stats.RowsWritten != 2 || stats.RecoveredClaims != 2 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamRecoverySamePageAbandonBudgetAndBackfill(t *testing.T) {
	// §12#6 三层集合的 miniredis 可表达子集（存活 A 回填认领 + 超预算 B 放
	// 弃）：C（ghost）与 >1000 pending 的独占起点分页依赖真实 Redis 语义
	// （miniredis 的 XPENDING/XCLAIM 对已删除条目直接过滤、不支持 '(' 独占
	// 起点），见 recovery_realredis_test.go。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, nil)
	live := streamTestInput(t, "2026-12-26T12:00:11.000Z", nil)
	overBudget := streamTestInput(t, "2026-12-26T12:00:12.000Z", nil)
	idLive := xaddPayload(t, client, keys, streamTestPayload(t, live))
	idOver := xaddPayload(t, client, keys, streamTestPayload(t, overBudget))
	claimAll(t, client, keys)
	redisNow := redisNowMs(t, client)
	if err := client.HSet(context.Background(), keys.FirstSeen, idOver, redisNow-11*60_000).Err(); err != nil {
		t.Fatal(err)
	}
	server.SetTime(time.Now().Add(61 * time.Second))
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.RecoveredClaims != 1 || stats.Backfilled != 1 {
		t.Fatalf("R 必须={A}: stats=%+v", stats)
	}
	if stats.RetryAbandoned != 1 {
		t.Fatalf("B 必须被放弃: stats=%+v", stats)
	}
	if stats.RowsWritten != 1 {
		t.Fatalf("A 必须落库: stats=%+v", stats)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, idOver).Result(); exists {
		t.Fatal("B field 必须删除")
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, idLive).Result(); exists {
		t.Fatal("A 终态后 field 必须删除")
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
}

func TestStreamStartupScanCapFullTerminatesResidue(t *testing.T) {
	// §12#6 启动扫 cap 满分支（v17）：HLEN=100000 + 崩溃残留 → 残留
	// XACK+HDEL+cap_dropped，无登记 pending 不增长。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	seedFirstSeenFields(t, client, keys, usagewriter.UsageFirstSeenFieldCap)
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:14.000Z", nil))
	id := xaddPayload(t, client, keys, payload)
	claimAll(t, client, keys)
	consumer.runStartupScan(context.Background())
	stats := consumer.Stats()
	if stats.CapDropped != 1 || stats.Backfilled != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("cap 满残留必须 XACK: pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("cap 满不得登记")
	}
	if length := firstSeenLen(t, client, keys); length != usagewriter.UsageFirstSeenFieldCap {
		t.Fatalf("HLEN=%d", length)
	}
}

func TestStreamAbandonRegisterTruncatesAtCap(t *testing.T) {
	// §12#6 弃权路径逐候选截断（v17 N11）：HLEN=99999 + 同批 2 条无 field
	// 弃权登记 → 只写 1 条、另 1 条 XACK+cap_dropped、HLEN=100000。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	seedFirstSeenFields(t, client, keys, usagewriter.UsageFirstSeenFieldCap-1)
	idA := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:15.000Z", nil)))
	idB := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:16.000Z", nil)))
	claimAll(t, client, keys)
	consumer.abandonGroup(context.Background(), []string{idA, idB})
	stats := consumer.Stats()
	if stats.CapDropped != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	if length := firstSeenLen(t, client, keys); length != usagewriter.UsageFirstSeenFieldCap {
		t.Fatalf("HLEN=%d", length)
	}
	// idA 登记、idB 终态跳过（XACK）→ pending 只剩 1。
	if pending := pendingCount(t, client, keys); pending != 1 {
		t.Fatalf("pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, idA).Result(); !exists {
		t.Fatal("idA 必须登记")
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, idB).Result(); exists {
		t.Fatal("idB 不得登记")
	}
}

func TestStreamRecoveryCapFullTerminatesWithoutClaim(t *testing.T) {
	// §12#6 field 上限满（≥100000）：回收 Lua 对无 field 候选直接
	// XACK + cap_dropped，无残留 pending、消息不无限重试。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, nil)
	seedFirstSeenFields(t, client, keys, usagewriter.UsageFirstSeenFieldCap)
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:17.000Z", nil))
	xaddPayload(t, client, keys, payload)
	claimAll(t, client, keys)
	server.SetTime(time.Now().Add(61 * time.Second))
	consumer.runRecoveryPasses(context.Background())
	stats := consumer.Stats()
	if stats.CapDropped != 1 || stats.RecoveredClaims != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != usagewriter.UsageFirstSeenFieldCap {
		t.Fatalf("HLEN=%d", length)
	}
}

func TestStreamFirstSeenKeysShareHashTag(t *testing.T) {
	// §12#6 键名经 DomainNamespace 合成（usagequeue 域）：Stream 与
	// first-seen 同 hash tag 同 slot，且不嵌套第二层 namespace。
	_, keys, _ := newStreamTestRedis(t)
	for _, key := range []string{keys.Stream, keys.FirstSeen, keys.Group} {
		if strings.Count(key, "{") != 1 || strings.Count(key, "}") != 1 {
			t.Fatalf("键必须恰好一层 hash tag: %s", key)
		}
	}
	openStream := strings.Index(keys.Stream, "{")
	closeStream := strings.Index(keys.Stream, "}")
	tag := keys.Stream[openStream : closeStream+1]
	if !strings.Contains(keys.FirstSeen, tag) {
		t.Fatalf("first-seen 必须与 Stream 同 hash tag: %s vs %s", keys.FirstSeen, tag)
	}
	if !strings.Contains(keys.Group, tag) {
		t.Fatalf("group 键必须与 Stream 同 hash tag: %s", keys.Group)
	}
}
