// Package usagestream 是 D-142 统计链路 Redis 流化的 jobs 消费组件（设计
// docs/functions/网关统计链路Redis流化设计.md §5.3/§5.5/§7）：消费
// `juhe-ai:{<ns>}:queue:usage-events` Stream（XGROUP 起始 ID=0，leader 门控
// 单副本），批 1000 自适应连续消费（积压时短 BLOCK 连续取批，仅空批且暂无
// 新消息时 500ms BLOCK 等待），落库经 shared usagewriter
// （BuildWritePlan → WriteBatch → 终态 XACK+HDEL 原子 Lua）；pending 回收
// pass（Go 编排边界回绕 + 每页一次 Lua，first-seen 状态机：成功零写入/弃权
// HSETNX/回收回填/超限终态）；实现 ingestgate 三源水位探测（未投递 → pending
// → 内存，probe.go）；账户行副作用延迟补写 ticker 独立于消费循环装配（消费
// 组件 Start 时启动 shared SideEffectWritebackThrottle）。
//
// 失控防护（§5.6）：消费并发恒 1、单批 30s 硬超时、单次认领内 60s 重试预算、
// 跨认领 10 分钟放弃预算、field 上限 100000 超限终态、回收 pass 存活认领
// ≤1000/pass；每轮检查 Redis used_memory >700MB 记 Error 采样日志（先兆）。
package usagestream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// continuousReadBlock 是积压连续消费模式的短 BLOCK（XREADGROUP 攒批连续取，
// 不吃固定 tick）；空批且暂无新消息时回落 UsageBatchReadIdleBlock（500ms）。
const continuousReadBlock = 10 * time.Millisecond

// consumerName 是消费者组内消费名（leader 单副本，固定名；failover 后新
// leader 以同名接管，pending 由回收 pass XCLAIM 认领）。
const consumerName = "usage-events-consumer"

// ConsumerConfig 是消费组件构造输入。
type ConsumerConfig struct {
	Client redis.UniversalClient
	Keys   usagewriter.UsageStreamKeys
	Store  *usagewriter.PostgresShardStore
	Logger *slog.Logger
	Clock  usagewriter.Clock
	// Now 注入时间源（测试确定性；nil 回落 wall clock）。
	Now func() time.Time
	// Leader 注入 leader 门禁（jobs 进程级）；nil = 恒 leader（测试/单实例）。
	// 非 leader 轮次不读流（XREADGROUP ">" 会推进 last-delivered-id，standby
	// 读流会吞掉消息）。
	Leader func() bool
	// ShardCount 是 usage 记录分片基数（BuildWritePlan 需要；对齐
	// usagewriter.DefaultUsageShardCount 收编常量）。<=0 回落默认。
	ShardCount int
}

// Stats 是消费侧累计计数快照（§8 观测面；进 ingestgate Probe 载荷与
// /health，只观测不硬门控）。
type Stats struct {
	// Rounds 是消费循环轮数（含空读/BLOCK 轮）。
	Rounds int64
	// Batches 是处理的批次数（正常批 + 回收存活批）。
	Batches int64
	// RowsWritten 是 WriteBatch 成功插入行数。
	RowsWritten int64
	// ConflictSkipped 是 ON CONFLICT 幂等跳过行数（重复投递不重复落库）。
	ConflictSkipped int64
	// InvalidPayloadSkipped 是 JSON 解析失败跳过条数。
	InvalidPayloadSkipped int64
	// InvalidRecordSkipped 是 plan 非法（空 SystemAccountID、未知
	// trafficSource 等）跳过条数。
	InvalidRecordSkipped int64
	// PoisonSkipped 是确定性错误拆批定位的毒条目跳过数。
	PoisonSkipped int64
	// RetryAbandoned 是瞬时错误 60s 重试预算耗尽弃权的消息数。
	RetryAbandoned int64
	// CapDropped 是 first-seen field 上限（100000）超限终态跳过数。
	CapDropped int64
	// GhostTrimmed 是裁剪 ghost 清理数（XCLAIM 回复缺失 + payload 取不到）。
	GhostTrimmed int64
	// Backfilled 是回收/启动扫回填的 first-seen 登记数。
	Backfilled int64
	// RecoveredClaims 是回收 pass 认领交付消费流水线的消息数。
	RecoveredClaims int64
	// WatermarkTrimSkipped 是水位探测 pending 源裁剪条目跳过数。
	WatermarkTrimSkipped int64
	// WatermarkPendingGiveup 是水位探测 pending 源单轮放弃次数（连续跳过
	// >1024 条，§5.5）。
	WatermarkPendingGiveup int64
	// UsedMemoryWarnCount 是 Redis used_memory >700MB 先兆 Error 采样计数。
	UsedMemoryWarnCount int64
	// LagTrimmedCount 是 lag=NULL（未投递条目被裁剪、不可判定）Error 计数。
	LagTrimmedCount int64
	// BacklogAlertCount 是积压越过告警线（min(100000, MAXLEN/2)）Error 计数。
	BacklogAlertCount int64
}

// Consumer 是 usage-events Stream 消费组件。
type Consumer struct {
	config ConsumerConfig
	logger *slog.Logger

	// heartbeatUnixNano 是 Ready 心跳时间戳（原子；更新点 = 每轮循环开始 +
	// 每个批次处理开始前 + 每次 WriteBatch 重试尝试前，§5.5）。启动登记扫
	// 期间不更新（Ready=false 仅持续到循环启动）。
	heartbeatUnixNano atomic.Int64
	// stopping 由 Stop 置位（Run 优雅退出）。
	stopping atomic.Bool

	// inFlightMu 保护 inFlightOldest（内存源水位）：与认领/ACK/弃权同一
	// 互斥锁（§5.5 读序闭合：probe 的内存源读取最后执行，必然可见）。
	inFlightMu     sync.Mutex
	inFlightOldest string

	stats Stats

	// sampler 是事件级日志采样计数（helpers.go eventSampler）。
	sampler eventSampler

	// backlogSample 是 §8 积压感知面的窗口采样基线（仅消费循环 goroutine
	// 读写，无需锁）：生产速率 = last-generated-id 增量（ID 单调、不受
	// MAXLEN 裁剪影响），落库速率 = RowsWritten 窗口差值。
	backlogSample struct {
		lastGeneratedID string
		lastRows        int64
		sampleAt        time.Time
	}
}

// NewConsumer 构造消费组件。
func NewConsumer(config ConsumerConfig) *Consumer {
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Clock == nil {
		config.Clock = usagewriter.ClockFunc(func() time.Time { return config.Now() })
	}
	if config.ShardCount < 1 {
		config.ShardCount = usagewriter.DefaultUsageShardCount
	}
	return &Consumer{config: config, logger: logger}
}

// Run 启动消费循环（supervisor Run 形态：ctx 取消即优雅退出）。账户行副作用
// 补写 ticker 由 jobs 组合根（worker_usage_stream.go）独立启停，不依赖消费
// 循环（批次 60s 重试期间补写照常，§7）。
func (c *Consumer) Run(ctx context.Context) error {
	if err := c.ensureGroup(ctx); err != nil {
		return err
	}
	// 启动登记扫（§5.3 状态机第 3 条）：进入消费循环前执行一轮 IDLE 置 0
	// 的只回填扫，崩溃残留当场登记；此间心跳未开始（Ready=false 仅持续到
	// 循环启动）。
	c.runStartupScan(ctx)
	c.heartbeat()
	c.logger.Info("usage 流化消费循环启动",
		"event", "usage_stream_consumer_started",
		"stream", c.config.Keys.Stream,
		"group", c.config.Keys.Group)

	idleMode := true
	for {
		if ctx.Err() != nil || c.stopping.Load() {
			c.logger.Info("usage 流化消费循环退出",
				"event", "usage_stream_consumer_stopped",
				"rounds", atomic.LoadInt64(&c.stats.Rounds))
			return nil
		}
		if !c.isLeader() {
			// standby 不读流（推进 last-delivered-id 会吞消息）；心跳不更新
			// （standby 的 Probe Ready=false，统计任务只在 leader 运行）。
			sleepFor(ctx, time.Second)
			continue
		}
		c.heartbeat()
		c.sampleUsedMemory(ctx)

		// §5.3 固定顺序：每轮先执行一个回收 pass（存活认领 ≤1000/pass，pass
		// 结束后 pipeline 取 payload 并交付消费流水线），再 XREADGROUP 取新批
		// （独立 ≤1000）；两个独立批次串行经同一单在途 WriteBatch，不合并。
		c.executeRecoveryPass(ctx)
		if ctx.Err() != nil || c.stopping.Load() {
			continue
		}

		block := usagewriter.UsageBatchReadIdleBlock
		if !idleMode {
			block = continuousReadBlock
		}
		messages, err := c.readBatch(ctx, block)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			c.sampledWarn("usage_stream_consumer_read_failed",
				"usage 流化 XREADGROUP 失败", map[string]any{"error": err.Error()})
			sleepFor(ctx, time.Second)
			continue
		}
		c.bump(&c.stats.Rounds, 1)
		c.observeBacklog(ctx)
		if len(messages) == 0 {
			idleMode = true
			continue
		}
		// 自适应消费（§5.3）：满批视为仍有积压 → 连续模式短 BLOCK；未满批
		// 视为暂无新消息 → 下一轮回落 500ms BLOCK 等待。
		idleMode = len(messages) < usagewriter.UsageBatchSize
		c.processEntries(ctx, entriesFromMessages(messages))
	}
}

// Stop 请求消费循环退出（配合 ctx 取消双保险）。
func (c *Consumer) Stop() { c.stopping.Store(true) }

// Stats 返回累计计数快照。
func (c *Consumer) Stats() Stats {
	return Stats{
		Rounds:                 atomic.LoadInt64(&c.stats.Rounds),
		Batches:                atomic.LoadInt64(&c.stats.Batches),
		RowsWritten:            atomic.LoadInt64(&c.stats.RowsWritten),
		ConflictSkipped:        atomic.LoadInt64(&c.stats.ConflictSkipped),
		InvalidPayloadSkipped:  atomic.LoadInt64(&c.stats.InvalidPayloadSkipped),
		InvalidRecordSkipped:   atomic.LoadInt64(&c.stats.InvalidRecordSkipped),
		PoisonSkipped:          atomic.LoadInt64(&c.stats.PoisonSkipped),
		RetryAbandoned:         atomic.LoadInt64(&c.stats.RetryAbandoned),
		CapDropped:             atomic.LoadInt64(&c.stats.CapDropped),
		GhostTrimmed:           atomic.LoadInt64(&c.stats.GhostTrimmed),
		Backfilled:             atomic.LoadInt64(&c.stats.Backfilled),
		RecoveredClaims:        atomic.LoadInt64(&c.stats.RecoveredClaims),
		WatermarkTrimSkipped:   atomic.LoadInt64(&c.stats.WatermarkTrimSkipped),
		WatermarkPendingGiveup: atomic.LoadInt64(&c.stats.WatermarkPendingGiveup),
		UsedMemoryWarnCount:    atomic.LoadInt64(&c.stats.UsedMemoryWarnCount),
		LagTrimmedCount:        atomic.LoadInt64(&c.stats.LagTrimmedCount),
		BacklogAlertCount:      atomic.LoadInt64(&c.stats.BacklogAlertCount),
	}
}

// Ready 报告消费循环活跃（Ready 心跳距今 ≤ 120s，§5.5）：心跳更新点 = 每轮
// 循环开始 + 批次开始前 + 重试尝试前；空载轮次间隔 ≤500ms，单段无心跳间隔
// 上界 = 单批落库 30s。仅循环死亡/死锁 >120s 才 Ready=false（空载与停滞可
// 区分）。
func (c *Consumer) Ready() bool {
	stamp := c.heartbeatUnixNano.Load()
	if stamp == 0 {
		return false
	}
	return time.Since(time.Unix(0, stamp)) <= usagewriter.UsageReadyHeartbeatMaxAge
}

func (c *Consumer) heartbeat() { c.heartbeatUnixNano.Store(time.Now().UnixNano()) }

func (c *Consumer) isLeader() bool {
	if c.config.Leader == nil {
		return true
	}
	return c.config.Leader()
}

// ensureGroup 幂等建组：XGROUP CREATE ... MKSTREAM，起始 ID=0（从 Stream 中
// 任何已有消息开始消费——新 Stream 无存量，但回滚重放/重建场景下宁可重复
// 消费由幂等兜底，不漏）。
func (c *Consumer) ensureGroup(ctx context.Context) error {
	err := c.config.Client.XGroupCreateMkStream(ctx, c.config.Keys.Stream, c.config.Keys.Group, "0").Err()
	if err != nil && !stringsContainsBusyGroup(err) {
		return fmt.Errorf("usage 流化消费组建组失败（stream=%s group=%s）: %w",
			c.config.Keys.Stream, c.config.Keys.Group, err)
	}
	return nil
}

// stringsContainsBusyGroup 判定 BUSYGROUP（组已存在的幂等建组重复调用）。
func stringsContainsBusyGroup(err error) bool {
	return err != nil && err.Error() == "BUSYGROUP Consumer Group name already exists"
}

// readBatch 读一批新消息（XREADGROUP ">"）。Redis 连接独立于运行态池（§5.3）。
func (c *Consumer) readBatch(ctx context.Context, block time.Duration) ([]redis.XMessage, error) {
	result, err := c.config.Client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    c.config.Keys.Group,
		Consumer: consumerName,
		// 流 ID 传参形态：Streams = [stream, ">"]（新消息）。
		Streams: []string{c.config.Keys.Stream, ">"},
		Count:   usagewriter.UsageBatchSize,
		Block:   block,
	}).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result[0].Messages, nil
}

// entriesFromMessages 把 XREADGROUP 消息转为统一条目（payload 缺失视为
// 解码失败路径的空 payload——decodeEntries 对空 payload 报错跳过 + 终态，
// 不阻塞队列）。
func entriesFromMessages(messages []redis.XMessage) []streamEntry {
	entries := make([]streamEntry, 0, len(messages))
	for _, message := range messages {
		var payload []byte
		switch typed := message.Values[usagewriter.UsageStreamPayloadField].(type) {
		case string:
			payload = []byte(typed)
		case []byte:
			payload = typed
		}
		entries = append(entries, streamEntry{ID: message.ID, Payload: payload})
	}
	return entries
}

// processEntries 处理一批条目（正常批与回收存活批同路径、串行经同一单在途
// WriteBatch）：解码 → 收紧 → 内存源登记 → plan 隔离 → 落库/弃权/拆批 →
// 终态。
func (c *Consumer) processEntries(ctx context.Context, entries []streamEntry) {
	if len(entries) == 0 {
		return
	}
	c.heartbeat()
	c.bump(&c.stats.Batches, 1)
	valid, invalidIDs := decodeEntries(entries)
	if len(invalidIDs) > 0 {
		c.bump(&c.stats.InvalidPayloadSkipped, len(invalidIDs))
	}
	// 内存源登记（§5.5 源 3）：与认领/ACK/弃权同一互斥锁；批次终态（落库
	// 成功/跳过/弃权）后清空。弃权消息由 pending 源覆盖。
	c.setInFlightOldest(collectOldestCreatedAt(valid))
	defer c.clearInFlightOldest()
	for index := range valid {
		// 收紧失败保留原值（TightenUsageRecordPricing 语义：error 恒 nil，
		// 防御分支不改行为）。
		if tightened, err := usagewriter.TightenUsageRecordPricing(valid[index].input); err == nil {
			valid[index].input = tightened
		}
	}
	deadline := c.config.Now().Add(usagewriter.UsageBatchRetryBudget)
	c.deliverGroup(ctx, valid, deadline)
	if len(invalidIDs) > 0 {
		c.finalize(ctx, invalidIDs, "invalid_payload")
	}
}

// setInFlightOldest / clearInFlightOldest / inFlightOldestValue 维护内存源
// 水位（与认领/ACK/弃权同一互斥锁）。
func (c *Consumer) setInFlightOldest(oldest string) {
	c.inFlightMu.Lock()
	c.inFlightOldest = oldest
	c.inFlightMu.Unlock()
}

func (c *Consumer) clearInFlightOldest() {
	c.inFlightMu.Lock()
	c.inFlightOldest = ""
	c.inFlightMu.Unlock()
}

// inFlightOldestValue 返回内存源水位（空串 = 无在途批次）。
func (c *Consumer) inFlightOldestValue() string {
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return c.inFlightOldest
}

// collectOldestCreatedAt 取批内最早 payload createdAt（RFC3339 毫秒串，精确
// 最小值；源规模 = 批内条数，内存遍历无成本）。
func collectOldestCreatedAt(entries []streamEntry) string {
	oldest := ""
	for _, entry := range entries {
		createdAt := entry.input.CreatedAt
		if createdAt == "" {
			continue
		}
		if oldest == "" || createdAt < oldest {
			oldest = createdAt
		}
	}
	return oldest
}

// sampleUsedMemory 每轮检查 Redis used_memory（§5.6 原则 1 / §8）：>700MB
// 记 Error 采样日志（先兆；jobs 停机场景的容量观测由 gateway 熔断采样承接，
// 此处为消费侧感知面）。
func (c *Consumer) sampleUsedMemory(ctx context.Context) {
	info, err := c.config.Client.Info(ctx, "memory").Result()
	if err != nil {
		return
	}
	usedMemory := usagewriter.ParseRedisUsedMemory(info)
	if usedMemory <= usagewriter.UsageCircuitWarnMemory {
		return
	}
	c.bump(&c.stats.UsedMemoryWarnCount, 1)
	c.logger.Error("Redis used_memory 超过 700MB 先兆线（usage 流化消费侧）",
		"event", "usage_stream_consumer_used_memory_warn",
		"usedMemoryBytes", usedMemory,
		"warnCount", atomic.LoadInt64(&c.stats.UsedMemoryWarnCount))
}

// observeBacklog 每轮积压观测（§8）：积压指标 = 未投递条数（lag）+ pending
// 条数——不得用 XLEN 作积压判据（XACK 不删除 Stream 消息，消费越正常 XLEN
// 越涨）；lag=NULL 仅当未投递条目被裁剪时出现，直接记 Error（不退化、不与
// pending 重复计算）；告警线 = min(100000, MAXLEN × 1/2)（与 MAXLEN 关联）。
// 积压感知面逐项输出（§8 外部复核补充）：容量占比、生产速率（last-generated-id
// 窗口增量，ID 单调不受裁剪影响）、落库速率（RowsWritten 窗口差值）、丢弃量
// （各项丢弃计数快照）与告警分支的最老消息等待时间（复用 §5.5 水位）。
func (c *Consumer) observeBacklog(ctx context.Context) {
	groups, err := c.config.Client.XInfoGroups(ctx, c.config.Keys.Stream).Result()
	if err != nil {
		return
	}
	for _, group := range groups {
		if group.Name != c.config.Keys.Group {
			continue
		}
		backlog := group.Pending
		if group.Lag < 0 {
			// lag=NULL（go-redis 映射 -1）：未投递条目被 MAXLEN 裁剪，积压已
			// 触发裁剪、不可判定——最强信号，直接 Error（不做数字退化）。
			c.bump(&c.stats.LagTrimmedCount, 1)
			c.sampledError("usage_stream_consumer_lag_trimmed",
				"usage 流化积压已触发裁剪：lag 不可判定（未投递条目被 MAXLEN 裁剪）", map[string]any{
					"pending":      group.Pending,
					"oldestWaitMs": c.oldestWatermarkWaitMs(ctx),
				})
			return
		}
		backlog += group.Lag
		alertLine := usagewriter.UsageStreamMaxLen / 2
		if alertLine > usagewriter.UsageFirstSeenFieldCap {
			alertLine = usagewriter.UsageFirstSeenFieldCap
		}
		if backlog > int64(alertLine) {
			c.bump(&c.stats.BacklogAlertCount, 1)
			c.sampledError("usage_stream_consumer_backlog_alert",
				"usage 流化积压越过告警线", map[string]any{
					"lag":           group.Lag,
					"pending":       group.Pending,
					"backlog":       backlog,
					"alertLine":     alertLine,
					"capacityRatio": float64(backlog) / float64(usagewriter.UsageStreamMaxLen),
					"oldestWaitMs":  c.oldestWatermarkWaitMs(ctx),
				})
			c.logBacklogThroughput()
			return
		}
		c.sampledInfo("usage_stream_consumer_backlog",
			"usage 流化积压观测", map[string]any{
				"lag":           group.Lag,
				"pending":       group.Pending,
				"backlog":       backlog,
				"capacityRatio": float64(backlog) / float64(usagewriter.UsageStreamMaxLen),
			})
		c.logBacklogThroughput()
		return
	}
}

// oldestWatermarkWaitMs 取水位最老消息等待毫秒（now − 三源水位最早
// createdAt，§5.5）；水位为空（无积压可见）或解析失败返回 0。
func (c *Consumer) oldestWatermarkWaitMs(ctx context.Context) int64 {
	watermark, err := c.Watermark(ctx)
	if err != nil || watermark.OldestCreatedAt == "" {
		return 0
	}
	stamp, err := time.Parse(time.RFC3339Nano, watermark.OldestCreatedAt)
	if err != nil {
		return 0
	}
	wait := c.config.Now().Sub(stamp).Milliseconds()
	if wait < 0 {
		return 0
	}
	return wait
}

// logBacklogThroughput 输出生产/落库速率与丢弃量快照（§8 积压感知面；
// 生产速率 = last-generated-id 窗口增量，落库速率 = RowsWritten 窗口差值；
// 首轮无基线只登记基线不输出速率）。同时刷新采样基线。
func (c *Consumer) logBacklogThroughput() {
	now := c.config.Now()
	rows := atomic.LoadInt64(&c.stats.RowsWritten)
	if c.backlogSample.sampleAt.IsZero() {
		c.backlogSample.lastRows = rows
		c.backlogSample.sampleAt = now
		c.backlogSample.lastGeneratedID = c.lastGeneratedIDSnapshot()
		return
	}
	lastID := c.lastGeneratedIDSnapshot()
	elapsed := now.Sub(c.backlogSample.sampleAt).Seconds()
	fields := map[string]any{
		"rowsWritten":  rows,
		"discardStats": c.Stats(),
	}
	if elapsed > 0 {
		// 空流基线（"" / "0-0"）不得参与生产速率差分：parseStreamID("0-0")
		// 得 ms=0，与首条真实 ID 差分会产生天文数字窗口速率（增量复评捕获）。
		if hasRealGeneratedID(lastID) && hasRealGeneratedID(c.backlogSample.lastGeneratedID) {
			if lastMs, _, lastOK := parseStreamID(lastID); lastOK {
				if prevMs, _, prevOK := parseStreamID(c.backlogSample.lastGeneratedID); prevOK {
					produced := lastMs - prevMs
					if produced < 0 {
						produced = 0
					}
					fields["producedWindow"] = produced
					fields["producedPerSec"] = float64(produced) / elapsed
				}
			}
		}
		written := rows - c.backlogSample.lastRows
		if written < 0 {
			written = 0
		}
		fields["writtenWindow"] = written
		fields["writtenPerSec"] = float64(written) / elapsed
	}
	fields["windowSeconds"] = elapsed
	c.sampledInfo("usage_stream_consumer_throughput",
		"usage 流化消费吞吐观测", fields)
	c.backlogSample.lastRows = rows
	c.backlogSample.sampleAt = now
	c.backlogSample.lastGeneratedID = lastID
}

// hasRealGeneratedID 判定 last-generated-id 是否为真实消息 ID（空流返回
// "0-0" 或读失败空串时为 false，速率差分跳过该基线）。
func hasRealGeneratedID(id string) bool {
	ms, _, ok := parseStreamID(id)
	return ok && ms > 0
}

// lastGeneratedIDSnapshot 读 XINFO STREAM 的 last-generated-id（读失败返回
// 空串，速率窗口顺延）。
func (c *Consumer) lastGeneratedIDSnapshot() string {
	info, err := c.config.Client.XInfoStream(context.Background(), c.config.Keys.Stream).Result()
	if err != nil {
		return ""
	}
	return info.LastGeneratedID
}
