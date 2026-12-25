package usagestream

// pending 回收（D-142 设计 §5.3 状态机第 3 条回收编排定案 v16/v17）：
// pass（轮扫）为单位由 Go 编排，pass 状态（游标 lastId、边界、本 pass 已认
// 领数 claimedThisPass）由 Go 维护，每页一次 Lua 调用，脚本只处理本页
// ≤1000 候选，禁止脚本内循环分页；页脚本内先判定后认领（cap 检查 → >10min
// 放弃 → 回填 → 页内额度逐条递减），页尾 XCLAIM JUSTID 批量认领，三层集合
// C ⊇ L ⊇ R；存活认领 ID 在 pass 结束后由 Go 统一 pipeline 逐 ID XRANGE 取
// payload（≤1000 次 pipeline ≈ 1 RTT）后交付消费流水线（与正常批同路径、
// 两个独立批次串行经单在途 WriteBatch，不合并）。
//
// pass 开始：XPENDING 摘要形式取 max pending ID 为本轮边界（PEL 空则本轮跳
// 过）；页循环：XPENDING(IDLE 60000, start, boundary, 1000)，start = 无游标
// '-' / 有游标 '('..lastId（独占，排除上一页末候选）；页返回数 < 1000 或页
// 末候选 ID ≥ boundary → 本轮 PEL 到达边界，游标置 '-'（回绕）——该回绕不
// 依赖页是否取满，连续满页高 ID 新批到达场景下低 ID 重 pending 也在下一
// pass 被扫到，不饥饿。游标存进程内存，崩溃/重启后重置重扫（正确性不受影
// 响）。pass 级 cap 只限制"认领交付 Go"的数量，不中断预算检查——每页全部
// 候选都完成放弃判定，pass 全扫到边界不受额度影响。
import (
	"context"
	"fmt"
	"strconv"
	"strings"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// passResult 是一轮 pass 的观测汇总。
type passResult struct {
	abandoned   int64
	capDropped  int64
	ghost       int64
	backfilled  int64
	claimed     int64
	pageCount   int64
	lastID      string
	pageSizeHit bool
}

// executeRecoveryPass 执行单个回收 pass 并交付其存活批（≤1000）。消费循环
// 每轮调用一次（§5.3 固定顺序：回收 pass → 存活批处理 → 新批 XREADGROUP）；
// runRecoveryPasses 仅供测试/显式排空场景连续执行 pass 直至无存活认领。
func (c *Consumer) executeRecoveryPass(ctx context.Context) int64 {
	entries, result, err := c.runRecoveryPass(ctx)
	c.applyRecoveryStats(result)
	if err != nil {
		c.sampledWarn("usage_stream_consumer_recovery_failed",
			"usage 流化回收 pass 失败", map[string]any{"error": err.Error()})
		return 0
	}
	if len(entries) > 0 {
		c.processEntries(ctx, entries)
	}
	return result.claimed
}

// applyRecoveryStats 把单个回收 pass 的计数并入观测面（含失败前的部分页
// 结果，Lua 内已发生的放弃/cap/ghost/回填不丢计数）。
func (c *Consumer) applyRecoveryStats(result passResult) {
	if result.abandoned > 0 {
		c.bump(&c.stats.RetryAbandoned, int(result.abandoned))
	}
	if result.capDropped > 0 {
		c.bump(&c.stats.CapDropped, int(result.capDropped))
	}
	if result.ghost > 0 {
		c.bump(&c.stats.GhostTrimmed, int(result.ghost))
	}
	if result.backfilled > 0 {
		c.bump(&c.stats.Backfilled, int(result.backfilled))
	}
	c.sampledInfo("usage_stream_consumer_recovery_pass",
		"usage 流化回收 pass 完成", map[string]any{
			"claimed":    result.claimed,
			"abandoned":  result.abandoned,
			"capDropped": result.capDropped,
			"ghost":      result.ghost,
			"backfilled": result.backfilled,
			"pages":      result.pageCount,
		})
}

// runRecoveryPasses 连续执行回收 pass 直至无存活认领（排空轮次上界 =
// ⌈pending/1000⌉ + 1，§10：前提 PG 正常、无批重试）。
func (c *Consumer) runRecoveryPasses(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if claimed := c.executeRecoveryPass(ctx); claimed == 0 {
			return
		}
	}
}

// runRecoveryPass 执行一轮回收 pass：idle ≥60s 的 pending 逐页判定 → 认领
// 存活 ID → pipeline XRANGE 取 payload → 交付消费流水线。
func (c *Consumer) runRecoveryPass(ctx context.Context) ([]streamEntry, passResult, error) {
	summary, err := c.config.Client.XPending(ctx, c.config.Keys.Stream, c.config.Keys.Group).Result()
	if err != nil {
		if errorsIsGroupMissing(err) {
			return nil, passResult{}, nil
		}
		return nil, passResult{}, fmt.Errorf("XPENDING 摘要失败: %w", err)
	}
	result := passResult{}
	if summary.Count == 0 || summary.Higher == "" {
		return nil, result, nil
	}
	boundary := summary.Higher
	cursor := "-"
	claimedThisPass := 0
	claimedIDs := make([]string, 0)
	for {
		if ctx.Err() != nil {
			return nil, result, nil
		}
		remaining := usagewriter.UsageRecycleClaimCap - claimedThisPass
		if remaining < 0 {
			remaining = 0
		}
		reply, err := c.evalScript(ctx, scriptRecoveryPage, []any{
			c.config.Keys.Group,
			consumerName,
			cursor,
			boundary,
			usagewriter.UsageRecycleIdleMin.Milliseconds(),
			remaining,
			usagewriter.UsageAbandonBudget.Milliseconds(),
			usagewriter.UsageFirstSeenFieldCap,
			usagewriter.UsageRecyclePageSize,
			int(usagewriter.UsageFirstSeenTTL.Seconds()),
		}, nil)
		if err != nil {
			return nil, result, fmt.Errorf("回收页脚本失败: %w", err)
		}
		page, parseErr := parseRecoveryPage(reply)
		if parseErr != nil {
			return nil, result, fmt.Errorf("回收页脚本返回解析失败: %w", parseErr)
		}
		claimedThisPass += len(page.claimedIDs)
		claimedIDs = append(claimedIDs, page.claimedIDs...)
		result.abandoned += page.abandoned
		result.capDropped += page.capDropped
		result.ghost += page.ghost
		result.backfilled += page.backfilled
		result.claimed += int64(len(page.claimedIDs))
		result.pageCount++
		result.lastID = page.lastCandidate
		result.pageSizeHit = page.pageCount >= usagewriter.UsageRecyclePageSize

		if page.lastCandidate == "" {
			// 页内无候选：PEL 到达边界。
			break
		}
		if page.pageCount < usagewriter.UsageRecyclePageSize ||
			streamIDAtLeast(page.lastCandidate, boundary) {
			// 页返回数 < 1000 或页末候选 ID ≥ boundary → 本轮 PEL 到达边界，
			// 游标置 '-'（回绕）。
			break
		}
		cursor = "(" + page.lastCandidate
	}
	if len(claimedIDs) == 0 {
		return nil, result, nil
	}
	if ctx.Err() != nil {
		// 认领后进程退出：payload 未取，消息留 pending（idle 已重置），
		// 由下次回收按 60s idle 重新认领。
		return nil, result, nil
	}
	// pass 结束后存活认领 ID 统一 pipeline XRANGE 取 payload（≤1000 次
	// pipeline ≈ 1 RTT）；认领成功但 payload 取不到（MAXLEN 裁剪掉）→ 二段
	// ghost：XACK + HDEL + trimmed 计数。Redis 读取错误不等同 ghost——返回
	// 错误、消息留 pending 待后续回收（不得误终态丢弃）。
	entries, ghostIDs, fetchErr := c.fetchClaimedPayloads(ctx, claimedIDs)
	if fetchErr != nil {
		return nil, result, fetchErr
	}
	if len(ghostIDs) > 0 {
		c.bump(&c.stats.GhostTrimmed, len(ghostIDs))
		c.finalize(ctx, ghostIDs, "ghost_payload_missing")
	}
	if len(entries) > 0 {
		c.bump(&c.stats.RecoveredClaims, len(entries))
	}
	return entries, result, nil
}

// runStartupScan 启动登记扫（§5.3 状态机第 3 条）：进入消费循环前执行一轮
// IDLE 过滤置 0 的只回填扫——逐候选 cap 检查（cap 满分支 = XACK+HDEL+
// cap_dropped，崩溃循环下无登记 pending 持续累积的阻断终态）；否则无 field
// 候选 HSETNX(now − idle) 回填。**不认领不放弃**——不执行 XCLAIM 与 10 分钟
// 放弃判定（放弃判定仍由常规回收在 idle ≥60s 后执行），cap 终态除外。
// 成本 = 同回收 pass 的 O(M) 全扫（M ≤ ~10.2 万，C 层毫秒级），在消费循环
// 开始前完成。
func (c *Consumer) runStartupScan(ctx context.Context) {
	summary, err := c.config.Client.XPending(ctx, c.config.Keys.Stream, c.config.Keys.Group).Result()
	if err != nil {
		if !errorsIsGroupMissing(err) {
			c.sampledWarn("usage_stream_consumer_startup_scan_failed",
				"usage 流化启动登记扫失败", map[string]any{"error": err.Error()})
		}
		return
	}
	if summary.Count == 0 || summary.Higher == "" {
		return
	}
	boundary := summary.Higher
	cursor := "-"
	backfilled, capDropped := int64(0), int64(0)
	for {
		if ctx.Err() != nil {
			return
		}
		reply, err := c.evalScript(ctx, scriptStartupScanPage, []any{
			c.config.Keys.Group,
			cursor,
			boundary,
			usagewriter.UsageRecyclePageSize,
			usagewriter.UsageFirstSeenFieldCap,
			int(usagewriter.UsageFirstSeenTTL.Seconds()),
		}, nil)
		if err != nil {
			c.sampledWarn("usage_stream_consumer_startup_scan_page_failed",
				"usage 流化启动登记扫页失败", map[string]any{"error": err.Error()})
			return
		}
		page, parseErr := parseStartupScanPage(reply)
		if parseErr != nil {
			c.sampledWarn("usage_stream_consumer_startup_scan_page_invalid",
				"usage 流化启动登记扫页返回解析失败", map[string]any{"error": parseErr.Error()})
			return
		}
		backfilled += page.backfilled
		capDropped += page.capDropped
		if page.lastCandidate == "" || page.pageCount < usagewriter.UsageRecyclePageSize ||
			streamIDAtLeast(page.lastCandidate, boundary) {
			break
		}
		cursor = "(" + page.lastCandidate
	}
	if backfilled > 0 {
		c.bump(&c.stats.Backfilled, int(backfilled))
	}
	if capDropped > 0 {
		c.bump(&c.stats.CapDropped, int(capDropped))
	}
	if backfilled > 0 || capDropped > 0 {
		c.logger.Info("usage 流化启动登记扫完成（崩溃残留当场登记）",
			"event", "usage_stream_consumer_startup_scan",
			"backfilled", backfilled,
			"capDropped", capDropped,
			"pending", summary.Count)
	}
}

// fetchClaimedPayloads 在 pass 结束后统一 pipeline 逐 ID XRANGE(key, id, id)
// 取 payload（≤1000 次 pipeline ≈ 1 RTT）。缺失消息/无 payload = 二段 ghost
// 返回 ghostIDs；任何 Redis 读取错误返回 error（不得按 ghost 终态丢弃）。
func (c *Consumer) fetchClaimedPayloads(ctx context.Context, ids []string) ([]streamEntry, []string, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	cmds := make([]*goredis.XMessageSliceCmd, len(ids))
	_, _ = c.config.Client.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
		for i, id := range ids {
			cmds[i] = pipe.XRangeN(ctx, c.config.Keys.Stream, id, id, 1)
		}
		return nil
	})
	entries := make([]streamEntry, 0, len(ids))
	ghosts := make([]string, 0)
	for i, id := range ids {
		messages, err := cmds[i].Result()
		if err != nil {
			return nil, nil, fmt.Errorf("回收认领 payload pipeline 读取失败（id=%s）: %w", id, err)
		}
		if len(messages) == 0 {
			ghosts = append(ghosts, id)
			continue
		}
		entry, ok := streamEntryFromMessage(id, messages[0])
		if !ok {
			ghosts = append(ghosts, id)
			continue
		}
		entries = append(entries, entry)
	}
	return entries, ghosts, nil
}

// fetchPayload 取单条消息 payload（测试/诊断辅助；消费路径使用 pass 级
// pipeline fetchClaimedPayloads）。
func (c *Consumer) fetchPayload(ctx context.Context, id string) (streamEntry, bool) {
	messages, err := c.config.Client.XRangeN(ctx, c.config.Keys.Stream, id, id, 1).Result()
	if err != nil || len(messages) == 0 {
		return streamEntry{}, false
	}
	return streamEntryFromMessage(id, messages[0])
}

// streamEntryFromMessage 从 Stream 消息提取 payload 字段；payload 缺失/为空
// 返回 false（批内按无效 payload 路径/回收二段 ghost 路径处理）。
func streamEntryFromMessage(id string, message goredis.XMessage) (streamEntry, bool) {
	var payload []byte
	switch typed := message.Values[usagewriter.UsageStreamPayloadField].(type) {
	case string:
		payload = []byte(typed)
	case []byte:
		payload = typed
	}
	if len(payload) == 0 {
		return streamEntry{}, false
	}
	return streamEntry{ID: id, Payload: payload}, true
}

// recoveryPage 是页脚本的返回解析结果。
type recoveryPage struct {
	claimedIDs    []string
	abandoned     int64
	capDropped    int64
	ghost         int64
	backfilled    int64
	lastCandidate string
	pageCount     int64
}

// parseRecoveryPage 解析 scriptRecoveryPage 返回
// {claimed, abandoned, capDropped, ghost, backfilled, lastCandidate, pageCount}。
func parseRecoveryPage(reply any) (recoveryPage, error) {
	items, ok := reply.([]any)
	if !ok || len(items) < 7 {
		return recoveryPage{}, fmt.Errorf("回收页脚本返回形状不符: %v", reply)
	}
	page := recoveryPage{
		abandoned:  luaIntAt(items, 1),
		capDropped: luaIntAt(items, 2),
		ghost:      luaIntAt(items, 3),
		backfilled: luaIntAt(items, 4),
	}
	if lastCandidate, ok := items[5].(string); ok {
		page.lastCandidate = lastCandidate
	}
	page.pageCount = luaIntAt(items, 6)
	if claimed, ok := items[0].([]any); ok {
		for _, id := range claimed {
			if text, ok := id.(string); ok {
				page.claimedIDs = append(page.claimedIDs, text)
			}
		}
	}
	return page, nil
}

// startupScanPage 是启动扫页脚本的返回解析结果。
type startupScanPage struct {
	backfilled    int64
	capDropped    int64
	lastCandidate string
	pageCount     int64
}

// parseStartupScanPage 解析 scriptStartupScanPage 返回
// {backfilled, capDropped, lastCandidate, pageCount}。
func parseStartupScanPage(reply any) (startupScanPage, error) {
	items, ok := reply.([]any)
	if !ok || len(items) < 4 {
		return startupScanPage{}, fmt.Errorf("启动扫页脚本返回形状不符: %v", reply)
	}
	page := startupScanPage{
		backfilled: luaIntAt(items, 0),
		capDropped: luaIntAt(items, 1),
		pageCount:  luaIntAt(items, 3),
	}
	if lastCandidate, ok := items[2].(string); ok {
		page.lastCandidate = lastCandidate
	}
	return page, nil
}

// streamIDAtLeast 判定 Stream ID（ms-seq）数值上是否 ≥ boundary（游标回绕
// 判定；ID 数值比较不能用字典序——毫秒位数字数不同时字典序会误判）。
func streamIDAtLeast(id, boundary string) bool {
	idMs, idSeq, idOK := parseStreamID(id)
	bMs, bSeq, bOK := parseStreamID(boundary)
	if !idOK || !bOK {
		return id >= boundary
	}
	if idMs != bMs {
		return idMs > bMs
	}
	return idSeq >= bSeq
}

// parseStreamID 拆解 "ms-seq" 形态的 Stream ID。
func parseStreamID(id string) (int64, int64, bool) {
	msText, seqText, found := strings.Cut(id, "-")
	if !found {
		return 0, 0, false
	}
	ms, err := strconv.ParseInt(msText, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	seq, err := strconv.ParseInt(seqText, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return ms, seq, true
}

// errorsIsGroupMissing 判定 NOGROUP（组/键尚不存在：消费早期或键被重建）。
func errorsIsGroupMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), "NOGROUP")
}
