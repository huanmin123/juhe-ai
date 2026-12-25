package main

// worker_ingestgate.go 组合根的 ingest 排干门控装配（D-142 统计链路 Redis
// 流化改写，设计 docs/functions/网关统计链路Redis流化设计.md §5.5）：
// usage 链路改为 gateway 直投 Redis Stream + jobs usage-events-consumer 消
// 费落库后，水位探测由消费组件的三源 payload createdAt 探测承接（未投递源
// XRANGE 严格大于 last-delivered-id 首条 − O、pending 源 XPENDING 首条仍存
// 在消息 − O、consumer 内存源在途批次最早值），writer 运行态/spool 水位随
// Writer/usagespooldrain 退役。T93-6 的 gateway buffer 保守下界
// （DefaultGatewayBufferMaxAge 5min）保留为最终钳制下界——直投形态下
// gateway 无本地缓冲，O=60s 乱序余量已覆盖滞留，水位只会更早、聚合延迟上
// 界不变。
//
// Ready = 消费循环活跃（心跳距今 ≤120s）：心跳更新点 = 每轮循环开始 + 批次
// 开始前 + 重试尝试前；空载回归与停滞可区分（§5.5 心跳定义）。

import (
	"context"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/ingestgate"
	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/usagestream"
)

// gateFunc 将门控闭包适配为包侧 IngestDrainGate port（accountquality 与
// statsverify 各自定义同形消费端接口，一个适配器同时满足）。
type gateFunc func(ctx context.Context) error

// EnsureUsageRecordsIngested 实现 accountquality.IngestDrainGate /
// statsverify.IngestDrainGate。
func (f gateFunc) EnsureUsageRecordsIngested(ctx context.Context) error { return f(ctx) }

// ingestDrainProbe 把消费组件的三源水位探测适配为 ingestgate.Probe。消费组
// 件未装配时返回 (nil, nil)：等价 Node ingest worker 不可达，门控按"快照不
// 可用"失败本轮，不静默放行。
func (a *workerAssembly) ingestDrainProbe() ingestgate.Probe {
	return func(ctx context.Context) (*ingestgate.DrainStatus, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		consumer := a.usageStream
		if consumer == nil {
			return nil, nil
		}
		watermark, err := consumer.Watermark(ctx)
		if err != nil {
			return nil, err
		}
		return assembleIngestDrainStatus(watermark), nil
	}
}

// assembleIngestDrainStatus 把三源水位装配为 DrainStatus。三源读序（未投递
// → pending → 内存）是游标安全契约，由 usagestream.Watermark 内部固定：
// probe 期间被认领的消息——认领时刻起进入内存源（与认领/ACK/弃权同一互斥
// 锁），内存源读取最后执行，必然可见；弃权留 pending 的消息被 pending 源
// 覆盖；崩溃后内存清空由 pending 源覆盖（§5.5 读序闭合论证）。
func assembleIngestDrainStatus(watermark usagestream.Watermark) *ingestgate.DrainStatus {
	return &ingestgate.DrainStatus{
		// Ready = 消费循环活跃（Ready 心跳距今 ≤120s）。
		Ready: watermark.Ready,
		// 未投递源 → Redis Stream 段（首条未投递 createdAt − O）。
		RedisStreamOldestCreatedAt: watermark.UndeliveredOldest,
		// pending 源 → pending 段（首条仍存在 pending 的 createdAt − O；
		// 覆盖崩溃残留与弃权消息）。
		PendingUsageRecordsOldestCreatedAt: watermark.PendingOldest,
		// 内存源 → 消费进程内在途批次段（精确最早值，不减 O）。
		SnapshotUsageRecordQueueOldestCreatedAt: watermark.InFlightOldest,
		// FlushFailureCount/DeadLetterCount/DroppedCount 随 Writer 退役置零
		// 值；D-142 消费侧新计数并入 Probe 载荷（§8）。
		UsageStreamConsumer: watermark.Stats,
	}
}

// ingestDrainGate 返回 Node ensureUsageRecordsSafeForStatsAggregation 的
// Go 等价门控闭包（失败本轮，不产出 safeCreatedBefore）。
func (a *workerAssembly) ingestDrainGate() func(ctx context.Context) error {
	return ingestgate.Gate(a.ingestDrainProbe(), time.Now)
}

// ingestDrainSafety 执行门控并返回游标安全截止时间
// （usage-stats-aggregation 专用：Node 把 safety.safeCreatedBefore 传给
// aggregate_usage_stats）。T93-6 的保守下界注入点保留：默认取
// ingestgate.DefaultGatewayBufferMaxAge（5min），最终值 =
// min(now−5min, oldest−1ms)（§5.5：300 秒为延迟 SLA，不是钳制）。
func (a *workerAssembly) ingestDrainSafety(ctx context.Context) (ingestgate.Safety, error) {
	return ingestgate.CheckWithOptions(ctx, a.ingestDrainProbe(), time.Now(), ingestgate.Options{
		GatewayBufferMaxAge: ingestgate.DefaultGatewayBufferMaxAge,
	})
}
