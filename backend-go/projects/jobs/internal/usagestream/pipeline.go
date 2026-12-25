package usagestream

// 消费流水线（D-142 设计 §5.3）：解码（shared 递归保序解码器）→ 快照收紧
// （shared helper）→ 逐条 BuildWritePlan 校验（附消息 ID 映射）→ 合法批
// WriteBatch（30s 硬超时 + 单次认领内 60s 重试预算 + 确定性错误拆批二分定位
// 毒条目）→ 终态 XACK + HDEL 原子 Lua。消费并发恒为 1（leader 单副本单循
// 环），任意时刻在途 WriteBatch 恒为 1；回收存活批与新批为两个独立批次，不
// 合并（§5.6 原则 3 / 第十五轮 N17）。
import (
	"context"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// streamEntry 是一条已认领消息（XREADGROUP 正常批或回收存活批统一形状），
// input 在解码后填充。
type streamEntry struct {
	ID      string
	Payload []byte
	input   usagewriter.UsageRecordInput
}

// decodeEntries 解码消息 payload；解码失败逐条跳过（不阻塞队列）并返回待
// 终态 ID 列表。
func decodeEntries(entries []streamEntry) (valid []streamEntry, invalidIDs []string) {
	for _, entry := range entries {
		input, err := usagewriter.DecodeUsageStreamPayload(entry.Payload)
		if err != nil {
			invalidIDs = append(invalidIDs, entry.ID)
			continue
		}
		entry.input = input
		valid = append(valid, entry)
	}
	return valid, invalidIDs
}

// planGroup 对组内记录逐条 BuildWritePlan（与 usagewriter.BuildWritePlan-
// Isolated 同语义：记录级错误隔离、合法记录合并计划），并保持条目与拒绝的
// 对应关系——Isolated 的 RejectedRecord 不暴露输入索引，消费侧需要
// "拒绝 → 消息 ID 终态"的精确映射，故本地复用同一逐条校验入口
// （BuildWritePlan 为唯一事实源，合并逻辑与 mergeWritePlan 等价）。
func planGroup(ctx context.Context, entries []streamEntry, shardCount int, clock usagewriter.Clock) (usagewriter.WritePlan, []streamEntry) {
	plan := usagewriter.WritePlan{}
	shardIndex := map[string]int{}
	rejected := make([]streamEntry, 0)
	for _, entry := range entries {
		single, err := usagewriter.BuildWritePlan(ctx, []usagewriter.UsageRecordInput{entry.input},
			usagewriter.WritePlanOptions{ShardCount: shardCount}, clock)
		if err != nil {
			rejected = append(rejected, entry)
			continue
		}
		mergePlans(&plan, shardIndex, single)
	}
	return plan, rejected
}

// mergePlans 与 shared mergeWritePlan 等价：按分片首次出现顺序并入累计计划。
func mergePlans(plan *usagewriter.WritePlan, shardIndex map[string]int, single usagewriter.WritePlan) {
	for _, shard := range single.RowsByShard {
		index, exists := shardIndex[shard.ShardKey]
		if !exists {
			index = len(plan.RowsByShard)
			shardIndex[shard.ShardKey] = index
			plan.RowsByShard = append(plan.RowsByShard, usagewriter.ShardRows{ShardKey: shard.ShardKey})
		}
		plan.RowsByShard[index].Rows = append(plan.RowsByShard[index].Rows, shard.Rows...)
	}
}

// deliverGroup 把一组合法记录落库并终态（§5.3 拒绝与终态分类）：
//   - WriteBatch 成功 → 整批终态 XACK+HDEL（批内 ON CONFLICT 跳过不算错误，
//     行差值计 conflictSkipped 观测计数）；
//   - 瞬时错误 → tryWriteBatch 内固定退避重试，60s 预算耗尽 → 弃权（消息留
//     pending + first-seen 弃权登记 Lua，交回收 pass）；
//   - 确定性错误 → 拆批二分定位毒条目（上界 O(N) 次额外 WriteBatch；毒条目
//     跳过 + 终态 + 计数，其余正常落库——毒记录不进 pending、不压水位）。
func (c *Consumer) deliverGroup(ctx context.Context, group []streamEntry, deadline time.Time) {
	if len(group) == 0 {
		return
	}
	plan, rejected := planGroup(ctx, group, c.config.ShardCount, c.config.Clock)
	// kept = 计划合法条目（拒绝条目已单独终态，成功终态只覆盖合法子集）。
	rejectedSet := map[string]bool{}
	for _, entry := range rejected {
		rejectedSet[entry.ID] = true
	}
	kept := make([]streamEntry, 0, len(group))
	for _, entry := range group {
		if !rejectedSet[entry.ID] {
			kept = append(kept, entry)
		}
	}
	if len(rejected) > 0 {
		// plan 非法（空 SystemAccountID、未知 trafficSource 等）：逐条跳过 +
		// 计数 + 终态 XACK+HDEL，不阻塞队列。
		c.bump(&c.stats.InvalidRecordSkipped, len(rejected))
		c.finalize(ctx, entryIDs(rejected), "invalid_record")
	}
	if len(plan.RowsByShard) == 0 {
		return
	}
	rows, err := c.tryWriteBatch(ctx, plan, deadline)
	if err == nil {
		c.bump(&c.stats.RowsWritten, rows)
		if conflict := len(kept) - rows; conflict > 0 {
			c.bump(&c.stats.ConflictSkipped, conflict)
		}
		c.finalize(ctx, entryIDs(kept), "write_success")
		return
	}
	if classifyWriteError(err) {
		c.splitGroup(ctx, kept, deadline)
		return
	}
	// 瞬时错误重试预算耗尽：弃权——合法子集消息留 pending，交回收 pass
	// XCLAIM 认领；first-seen 弃权登记（value = now − 重试预算，逐候选 cap
	// 判定）。拒绝条目已终态，不再留 pending。
	c.abandonGroup(ctx, entryIDs(kept))
}

// tryWriteBatch 单批落库：30s 硬超时（每次尝试独立 ctx，且不超过剩余
// 重试预算）；瞬时错误固定退避 1s 重试，总时长上限 60s（单次认领内，§5.3）；
// 确定性错误立即上抛交拆批。每次尝试前更新 Ready 心跳（§5.5 心跳定义：
// 批次开始 + 重试尝试前）。
func (c *Consumer) tryWriteBatch(ctx context.Context, plan usagewriter.WritePlan, deadline time.Time) (int, error) {
	backoff := usagewriter.UsageBatchRetryBackoff
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		remaining := deadline.Sub(c.config.Now())
		if remaining <= 0 {
			return 0, errTransientRetryBudgetExhausted
		}
		timeout := usagewriter.UsageBatchWriteTimeout
		if remaining < timeout {
			timeout = remaining
		}
		c.heartbeat()
		writeCtx, cancel := context.WithTimeout(ctx, timeout)
		rows, err := c.config.Store.WriteBatch(writeCtx, plan)
		cancel()
		if err == nil {
			return rows, nil
		}
		if classifyWriteError(err) {
			return 0, err
		}
		if deadline.Sub(c.config.Now()) <= backoff {
			return 0, errTransientRetryBudgetExhausted
		}
		c.sampledWarn("usage_stream_consumer_write_retry",
			"usage 流化批落库失败，固定退避重试（单次认领内 60s 预算）", map[string]any{
				"attempt": attempt + 1,
				"error":   err.Error(),
			})
		sleepFor(ctx, backoff)
	}
}

// splitGroup 拆批二分定位毒条目（确定性错误）：递归对半拆分重试，单条即
// 确定性失败按毒条目跳过 + 终态 + 计数；瞬时错误在子批内沿用同一 60s 预算
// （预算耗尽按瞬时弃权整组剩余）。上界 O(N) 次额外 WriteBatch（§5.3）。
func (c *Consumer) splitGroup(ctx context.Context, group []streamEntry, deadline time.Time) {
	if len(group) == 1 {
		c.bump(&c.stats.PoisonSkipped, 1)
		c.finalize(ctx, []string{group[0].ID}, "poison_skipped")
		return
	}
	mid := len(group) / 2
	c.deliverGroup(ctx, group[:mid], deadline)
	c.deliverGroup(ctx, group[mid:], deadline)
}

// abandonGroup 批重试弃权登记（§5.3 状态机第 2 条）：HSETNX(field,
// value = now − 60s)（已存在不覆盖；60s 重试时间经 value 直接计入 pending
// 存留预算）；逐候选 cap 判定（超限候选 XACK 终态跳过，不留 pending）。
// 消息本体留 pending 交回收 pass。
func (c *Consumer) abandonGroup(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	result, err := c.evalScript(ctx, scriptAbandonRegister,
		[]any{c.config.Keys.Group, int(usagewriter.UsageFirstSeenTTL.Seconds()),
			usagewriter.UsageFirstSeenFieldCap, usagewriter.UsageBatchRetryBudget.Milliseconds()},
		ids)
	if err != nil {
		// 登记失败不放弃终态语义：消息仍在 pending，回收 pass 的回填路径
		// （② field 缺失 → HSETNX(now − idle)）兜底承接，此处仅采样留痕。
		c.sampledWarn("usage_stream_consumer_abandon_register_failed",
			"usage 流化批弃权登记失败，由回收回填兜底", map[string]any{
				"ids":   len(ids),
				"error": err.Error(),
			})
		return
	}
	capDropped := int(luaIntAt(result, 1))
	if capDropped > 0 {
		c.bump(&c.stats.CapDropped, capDropped)
	}
	abandoned := len(ids) - capDropped
	if abandoned < 0 {
		abandoned = 0
	}
	if abandoned > 0 {
		// cap 超限候选已 XACK 终态（计入 CapDropped），统计上不计入重试弃权。
		c.bump(&c.stats.RetryAbandoned, abandoned)
		c.sampledWarn("usage_stream_consumer_retry_abandoned",
			"usage 流化批瞬时错误重试预算耗尽，弃权留 pending 交回收", map[string]any{
				"ids":        abandoned,
				"capDropped": capDropped,
			})
	}
}

// finalize 消费流水线终态（§5.3）：XACK + HDEL 原子 Lua（field 不存在时
// HDEL 为空操作）。reason 仅用于观测日志。
func (c *Consumer) finalize(ctx context.Context, ids []string, reason string) {
	if len(ids) == 0 {
		return
	}
	result, err := c.evalScript(ctx, scriptFinalize,
		[]any{c.config.Keys.Group, int(usagewriter.UsageFirstSeenTTL.Seconds())}, ids)
	if err != nil {
		// 终态脚本失败：消息留 pending，回收 pass 会重新认领并重放（幂等，
		// ON CONFLICT 兜底重复投递）；采样留痕，不阻塞批次推进。
		c.sampledWarn("usage_stream_consumer_finalize_failed",
			"usage 流化批终态 XACK+HDEL 失败，由回收重放兜底", map[string]any{
				"ids":    len(ids),
				"reason": reason,
				"error":  err.Error(),
			})
		return
	}
	c.logFinalize(result, len(ids), reason)
}

func entryIDs(entries []streamEntry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

// sleepFor 退避等待，ctx 取消即提前返回。
func sleepFor(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
