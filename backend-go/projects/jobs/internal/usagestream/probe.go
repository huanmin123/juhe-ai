package usagestream

// ingestgate 三源水位探测（D-142 设计 §5.5）：水位取三源 payload createdAt
// 的最小值（全部按消息 payload 内的 createdAt 字段求值，禁止按 Stream ID
// 直接近似 createdAt——XADD 乱序时 ID 序 ≠ createdAt 序）：
//
//  1. 未投递源：XRANGE 以严格大于 last-delivered-id 为下界（`(id +`，排除
//     已投递消息——含上界会把停流期间最后一条已 ACK 消息误入水位，经
//     ingestgate 停流分支钉死 SafeCreatedBefore）；只读首条 payload
//     createdAt，减乱序余量 O（不遍历全量）。
//  2. pending 源：XPENDING 首条对应消息的 payload createdAt，减同一乱序余
//     量 O（崩溃残留）；以 XINFO STREAM 的最早现存消息 ID（first-entry）作
//     为 XPENDING start 下界，排除已裁剪 ID 段；跳过语义 = 跳过该条、以下
//     一条 pending 为起点继续，直到取得仍存在的首条或 PEL 尽——不得终止
//     pending 源；跳过推进按 XPENDING 分页（每页 64），单轮连续跳过 >1024
//     条即放弃 pending 源本轮（按其余两源取水位，跳过放弃计数登记）。
//  3. consumer 内存源：当前已认领、尚未 ACK/弃权批次的最早 payload
//     createdAt（精确最小值；与认领/ACK/弃权同一互斥锁）。
//
// 读序闭合：probe 按 **未投递源 → pending 源 → 内存源** 顺序读取（U→P→M；
// P→U→M 存在双漏反例）。乱序反例由"首条 − O ≤ 真实最小 createdAt"闭合
// （O 覆盖乱序幅度）；裁剪 PEL 反例由"跳过 + 计数"闭合。
import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// watermarkPendingSkipLimit 是 pending 源单轮连续跳过的放弃阈值（§5.5）。
const watermarkPendingSkipLimit = 1024

// watermarkPendingPageSize 是 pending 源跳过推进的 XPENDING 分页大小（§5.5）。
const watermarkPendingPageSize = 64

// watermarkPayloadProbe 是 payload createdAt 的最小解析投影（payload 由
// shared EncodeUsageStreamPayload 产出，createdAt 为归一化 RFC3339 毫秒）。
type watermarkPayloadProbe struct {
	CreatedAt string `json:"createdAt"`
}

// Watermark 是水位探测结果（cmd 侧适配为 ingestgate.DrainStatus 三字段：
// 未投递 → RedisStreamOldestCreatedAt、pending → PendingUsageRecords-
// OldestCreatedAt、内存 → SnapshotUsageRecordQueueOldestCreatedAt，ingestgate
// 对三字段取最旧）。
type Watermark struct {
	// Ready = 消费循环活跃（心跳距今 ≤120s）。
	Ready bool
	// UndeliveredOldest 是未投递源首条 createdAt − O（空 = 无未投递消息）。
	UndeliveredOldest string
	// PendingOldest 是 pending 源首条（仍存在者）createdAt − O。
	PendingOldest string
	// InFlightOldest 是内存源在途批次最早 createdAt（精确最小值，不减 O）。
	InFlightOldest string
	// OldestCreatedAt 是三源最早值（合成结果）。
	OldestCreatedAt string
	// Stats 是消费侧累计计数快照。
	Stats Stats
}

// Watermark 执行三源水位探测（O(1) 采样：积压数十万条时只取首条，不做全量
// XRANGE/XPENDING 遍历）。
func (c *Consumer) Watermark(ctx context.Context) (Watermark, error) {
	if ctx.Err() != nil {
		return Watermark{}, ctx.Err()
	}
	// 读序即游标安全契约：未投递源 → pending 源 → 内存源（§5.5 读序闭合）。
	watermark := Watermark{Ready: c.Ready()}
	watermark.UndeliveredOldest = c.undeliveredOldestCreatedAt(ctx)
	watermark.PendingOldest = c.pendingOldestCreatedAt(ctx)
	watermark.InFlightOldest = c.inFlightOldestValue()
	watermark.OldestCreatedAt = earliestISO(
		watermark.UndeliveredOldest, watermark.PendingOldest, watermark.InFlightOldest)
	watermark.Stats = c.Stats()
	return watermark, nil
}

// undeliveredOldestCreatedAt 未投递源（源 1）：XRANGE `(last-delivered +`
// 首条 payload createdAt − O。
func (c *Consumer) undeliveredOldestCreatedAt(ctx context.Context) string {
	groups, err := c.config.Client.XInfoGroups(ctx, c.config.Keys.Stream).Result()
	if err != nil {
		return ""
	}
	lastDelivered := ""
	for _, group := range groups {
		if group.Name == c.config.Keys.Group {
			lastDelivered = group.LastDeliveredID
			break
		}
	}
	if lastDelivered == "" {
		return ""
	}
	// 严格大于 last-delivered-id（排除已投递消息，含停流期间最后一条已 ACK
	// 消息）。
	messages, err := c.config.Client.XRangeN(ctx, c.config.Keys.Stream, "("+lastDelivered, "+", 1).Result()
	if err != nil || len(messages) == 0 {
		return ""
	}
	return c.firstEntryCreatedAtMinusMargin(messages[0].Values)
}

// pendingOldestCreatedAt pending 源（源 2）：XPENDING 首条仍存在消息的
// payload createdAt − O；裁剪条目跳过 + 计数，连续跳过 >1024 放弃本轮。
func (c *Consumer) pendingOldestCreatedAt(ctx context.Context) string {
	summary, err := c.config.Client.XPending(ctx, c.config.Keys.Stream, c.config.Keys.Group).Result()
	if err != nil || summary.Count == 0 {
		return ""
	}
	// XINFO STREAM 最早现存消息 ID 作为 XPENDING start 下界，排除已裁剪 ID
	// 段（保证"只取首条"与跳过裁剪条目不冲突）。
	start := "-"
	if info, err := c.config.Client.XInfoStream(ctx, c.config.Keys.Stream).Result(); err == nil &&
		info.FirstEntry.ID != "" && info.FirstEntry.ID != "0-0" && info.FirstEntry.ID != "0-1" {
		start = info.FirstEntry.ID
	}
	skips := 0
	for {
		if ctx.Err() != nil {
			return ""
		}
		page, err := c.config.Client.XPendingExt(ctx, &redis.XPendingExtArgs{
			Stream: c.config.Keys.Stream,
			Group:  c.config.Keys.Group,
			Idle:   0,
			Start:  start,
			End:    "+",
			Count:  watermarkPendingPageSize,
		}).Result()
		if err != nil || len(page) == 0 {
			return ""
		}
		for _, candidate := range page {
			messages, err := c.config.Client.XRangeN(ctx, c.config.Keys.Stream, candidate.ID, candidate.ID, 1).Result()
			if err != nil || len(messages) == 0 {
				// 已裁剪条目：跳过该条、下一条 pending 为起点继续（不得终止
				// pending 源——终止会让并发裁剪窗口后真实存在的 pending 记录
				// 逃过水位）。
				skips++
				c.bump(&c.stats.WatermarkTrimSkipped, 1)
				if skips > watermarkPendingSkipLimit {
					// 单轮连续跳过 >1024 条：放弃 pending 源本轮（按其余两源
					// 取水位，跳过放弃计数登记）。
					c.bump(&c.stats.WatermarkPendingGiveup, 1)
					return ""
				}
				continue
			}
			if value := c.firstEntryCreatedAtMinusMargin(messages[0].Values); value != "" {
				return value
			}
			// 无 payload 条目：跳过 + 计数，不报错。
			skips++
			c.bump(&c.stats.WatermarkTrimSkipped, 1)
			if skips > watermarkPendingSkipLimit {
				c.bump(&c.stats.WatermarkPendingGiveup, 1)
				return ""
			}
		}
		// 下一页（独占起点，排除本页末候选）。
		start = "(" + page[len(page)-1].ID
	}
}

// firstEntryCreatedAtMinusMargin 从单条消息 payload 解析 createdAt 并减乱序
// 余量 O（payload 缺失/不可解析返回空串——跳过该源条目，不报错）。
func (c *Consumer) firstEntryCreatedAtMinusMargin(values map[string]any) string {
	var raw []byte
	switch typed := values[usagewriter.UsageStreamPayloadField].(type) {
	case string:
		raw = []byte(typed)
	case []byte:
		raw = typed
	}
	if len(raw) == 0 {
		return ""
	}
	probe, err := decodeWatermarkPayload(raw)
	if err != nil || probe.CreatedAt == "" {
		return ""
	}
	createdAt, err := timefmt.RequiredRFC3339Instant(probe.CreatedAt, "使用记录 createdAt")
	if err != nil {
		return ""
	}
	stamp, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return ""
	}
	return timefmt.FormatRFC3339Millis(stamp.Add(-usagewriter.UsageOrderingMargin).UTC())
}

// earliestISO 取多个 RFC3339 毫秒串的最早值（空值跳过；非法串视为无值——
// 由产出端保证规范形态，防御不报错）。
func earliestISO(values ...string) string {
	earliest := ""
	var earliestMs int64
	for _, value := range values {
		if value == "" {
			continue
		}
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			continue
		}
		ms := stamp.UnixMilli()
		if earliest == "" || ms < earliestMs {
			earliest = value
			earliestMs = ms
		}
	}
	return earliest
}
