package main

// gateway → Redis Stream 用量直投（D-142 统计链路 Redis 流化，设计
// docs/functions/网关统计链路Redis流化设计.md §5.1/§5.2）：删除 T188 的
// gateway→PG Writer 装配（usageWriterDeliverer/usagewriter.Writer/溢出
// spool/死信 spool 全部退役），改组合根装配 UsageStreamProducer（XADD
// 500ms 超时单次）+ 1 秒容量熔断采样器（used_memory >850MB 熔断 + XTRIM
// 折半释放 + 连续 5 秒去抖恢复）+ usageStreamDeliverer（快照收紧 + 直投）。
// gateway 对 usage 链路零 PG 写（验收 §12#1），队列在 Redis，进程内零缓冲。

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// usageStreamRuntime 承载用量 Stream 生产面的生命周期（Redis 客户端、熔断
// 采样器、producer）：组合根装配一次，shutdown 链统一停止。
type usageStreamRuntime struct {
	client   redis.UniversalClient
	writer   redis.UniversalClient
	circuit  *chainUsageCircuit
	producer *usagewriter.UsageStreamProducer
}

// newUsageStreamRuntime 装配生产侧 Stream 面。客户端开启
// ContextTimeoutEnabled（rediscfg 默认关闭时 go-redis 会把命令 ctx 换成
// Background，500ms XADD / 1s 采样预算不会生效，与 oauthStateClient 同款
// 约定）。返回 nil 仅在 Redis 客户端构造失败时发生，由调用方 fail-fast。
func newUsageStreamRuntime(redisURL string, redisMode rediscfg.Mode, redisPassword, rootNamespace string, logger *slog.Logger) (*usageStreamRuntime, error) {
	cfg := rediscfg.Config{
		URL:                   redisURL,
		Mode:                  redisMode,
		Password:              redisPassword,
		ContextTimeoutEnabled: true,
	}
	client, err := rediscfg.NewUniversalClient(cfg)
	if err != nil {
		return nil, err
	}
	// INFO / XLEN / XTRIM 保留普通客户端的重试策略。
	writer, err := rediscfg.NewSingleAttemptClient(cfg)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	keys := usagewriter.NewUsageStreamKeys(rootNamespace)
	circuit := newChainUsageCircuit(chainUsageCircuitConfig{
		Client: client,
		Keys:   keys,
		Logger: logger,
	})
	producer := usagewriter.NewUsageStreamProducer(usagewriter.UsageStreamProducerConfig{
		Client: writer,
		Keys:   keys,
		// 熔断检查（§5.1）：used_memory >850MB 停止 XADD 并计数；1 秒采样
		// 循环独立执行 XTRIM 释放。
		Circuit: circuit,
		Logger:  logger,
	})
	return &usageStreamRuntime{client: client, writer: writer, circuit: circuit, producer: producer}, nil
}

// Start 启动熔断采样循环。
func (r *usageStreamRuntime) Start() {
	r.circuit.Start()
}

// Close 停止采样循环并关闭客户端（停机排空 = 在途收尾协程完成，无队列排空）。
func (r *usageStreamRuntime) Close() {
	r.circuit.Stop()
	_ = r.writer.Close()
	_ = r.client.Close()
}

// usageStreamDeliverer 把归一化后的用量记录收紧快照并直投 Redis Stream
// （D-142 设计 §5.1）：PricingSnapshot any→*CostBreakdown 收紧下沉 shared
// （usagewriter.TightenUsageRecordPricing，两侧共用）；体量检查（256KB 剥离
// 复测）与 XADD 失败/熔断丢弃均在 producer 内承接并计数。
type usageStreamDeliverer struct {
	producer *usagewriter.UsageStreamProducer
}

// Persist 实现 usageRecordDeliverer。统计允许丢失语义：producer 内任何失败
// 只丢弃计数，不向收尾路径返回业务错误（error 恒 nil）。
func (d usageStreamDeliverer) Persist(ctx gatewayusage.Ctx, input gatewayusage.UsageRecordInput) error {
	tightened, err := usagewriter.TightenUsageRecordPricing(input)
	if err != nil {
		// 收紧失败保留原值（TightenUsageRecordPricing 语义，error 恒 nil）；
		// 此分支按现行契约不可达，防御保留为投递失败计数。
		return d.producer.Deliver(ctx, input)
	}
	return d.producer.Deliver(ctx, tightened)
}

// ---------------------------------------------------------------------------
// 容量熔断采样器（D-142 设计 §5.1）
// ---------------------------------------------------------------------------

// chainUsageCircuitConfig 是熔断采样器构造输入。
type chainUsageCircuitConfig struct {
	Client redis.UniversalClient
	Keys   usagewriter.UsageStreamKeys
	// MaxLen 是 XADD MAXLEN ~ 取值（XTRIM 折半目标 min(MaxLen/2, XLEN/2)）；
	// ≤0 回落 usagewriter.UsageStreamMaxLen，超过硬上限截到
	// UsageStreamMaxLenHardCap。
	MaxLen int
	Logger *slog.Logger
	// Interval 注入采样周期（测试确定性；零值回落 1s）。
	Interval time.Duration
}

// chainUsageCircuit implements usagewriter.UsageStreamCircuit（§5.1）：独立
// 1 秒后台采样循环（非请求路径触发）采样 INFO memory used_memory 与 Stream
// XLEN/MEMORY USAGE。
//
//   - used_memory > 850MB 即熔断：①收尾路径 XADD 前经 Tripped() 丢弃计数
//     （producer 承接）；②本次采样 >850MB 即执行 XTRIM MAXLEN ~
//     min(MaxLen/2, XLEN/2)（裁剪判据与熔断判据统一为单次采样值，无观察期
//     免裁，折半目标闭合低条数高字节反例，多轮累计折半对数轮次释放内存）；
//   - 恢复条件：used_memory 连续 5 秒 <850MB（去抖；期间任何一次超限清零
//     连续计数并照常 XTRIM）；
//   - XLEN 折半至极小（<100 条）仍超限 = 主因运行态键域，熔断持续，诊断
//     三元组（XLEN/Stream MEMORY USAGE/used_memory）随 Error 日志输出。
type chainUsageCircuit struct {
	client   redis.UniversalClient
	keys     usagewriter.UsageStreamKeys
	maxlen   int
	logger   *slog.Logger
	interval time.Duration

	// tripped 熔断态（原子读：XADD 前置检查在请求收尾协程）。
	tripped atomic.Bool
	// consecutiveOK 是 <850MB 连续采样计数（去抖恢复）。
	consecutiveOK int

	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func newChainUsageCircuit(config chainUsageCircuitConfig) *chainUsageCircuit {
	maxlen := config.MaxLen
	if maxlen <= 0 {
		maxlen = usagewriter.UsageStreamMaxLen
	}
	if maxlen > usagewriter.UsageStreamMaxLenHardCap {
		maxlen = usagewriter.UsageStreamMaxLenHardCap
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	interval := config.Interval
	if interval <= 0 {
		interval = usagewriter.UsageCircuitSampleInterval
	}
	return &chainUsageCircuit{
		client:   config.Client,
		keys:     config.Keys,
		maxlen:   maxlen,
		logger:   logger,
		interval: interval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Tripped implements usagewriter.UsageStreamCircuit。
func (c *chainUsageCircuit) Tripped() bool {
	return c.tripped.Load()
}

// Start 启动采样循环（组合根 shutdown 链负责 Stop）。
func (c *chainUsageCircuit) Start() {
	go c.run()
}

// Stop 停止采样循环。
func (c *chainUsageCircuit) Stop() {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
}

func (c *chainUsageCircuit) run() {
	defer close(c.done)
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			c.sample()
		}
	}
}

// sample 执行一轮采样（§5.1）：读 used_memory → 超限熔断 + XTRIM 折半 /
// 未超限去抖恢复 / 700MB 先兆 Warn。
func (c *chainUsageCircuit) sample() {
	ctx, cancel := context.WithTimeout(context.Background(), c.interval)
	info, err := c.client.Info(ctx, "memory").Result()
	cancel()
	if err != nil {
		// 采样失败不熔断（Redis 不可达时 XADD 自身快速失败丢弃，§5.2），
		// 采样告警对齐熔断 Error 节流；恢复需连续有效采样，失败清零连续计数。
		if c.tripped.Load() {
			c.consecutiveOK = 0
		}
		c.logger.Warn("usage Stream 容量采样失败",
			"event", "gateway_usage_circuit_sample_failed",
			"error", err.Error())
		return
	}
	usedMemory := usagewriter.ParseRedisUsedMemory(info)
	if usedMemory < 0 {
		return
	}
	if usedMemory > usagewriter.UsageCircuitUsedMemoryLimit {
		c.trip(usedMemory)
		return
	}
	if c.tripped.Load() {
		c.consecutiveOK++
		if c.consecutiveOK >= usagewriter.UsageCircuitResumeSeconds {
			c.tripped.Store(false)
			c.consecutiveOK = 0
			c.logger.Info("usage Stream 容量熔断恢复",
				"event", "gateway_usage_circuit_resumed",
				"usedMemoryBytes", usedMemory)
		}
		return
	}
	c.consecutiveOK = 0
	if usedMemory > usagewriter.UsageCircuitWarnMemory {
		c.logger.Warn("Redis used_memory 超过 700MB 先兆线",
			"event", "gateway_usage_circuit_warn",
			"usedMemoryBytes", usedMemory)
	}
}

// trip 熔断分支：置位 + XTRIM 折半（min(MaxLen/2, XLEN/2)）+ Error 采样
// 日志携带诊断三元组。XTRIM 使用独立超时预算（不被 INFO 耗时挤占）。
func (c *chainUsageCircuit) trip(usedMemory int64) {
	ctx, cancel := context.WithTimeout(context.Background(), c.interval)
	defer cancel()
	wasTripped := c.tripped.Swap(true)
	c.consecutiveOK = 0
	xlen, xlenErr := c.client.XLen(ctx, c.keys.Stream).Result()
	streamMemory, memErr := c.client.MemoryUsage(ctx, c.keys.Stream).Result()
	// XTRIM 折半目标 = min(MaxLen/2, XLEN/2)（§5.1；XLEN 读取失败时按
	// MaxLen/2 裁剪，Redis 对超长 MAXLEN ~ 为空操作，不破坏正确性）。
	target := int64(c.maxlen / 2)
	if xlenErr == nil && xlen/2 > 0 && xlen/2 < target {
		target = xlen / 2
	}
	if trimErr := c.client.XTrimMaxLenApprox(ctx, c.keys.Stream, target, 0).Err(); trimErr != nil {
		c.logger.Warn("usage Stream XTRIM 释放失败",
			"event", "gateway_usage_circuit_trim_failed",
			"error", trimErr.Error())
	}
	c.logger.Error("Redis used_memory 超过 850MB 熔断线，XADD 停止并折半裁剪 Stream",
		"event", "gateway_usage_circuit_open",
		"usedMemoryBytes", usedMemory,
		"streamXLen", xlen,
		"streamMemoryBytes", streamMemory,
		"streamMemoryReadFailed", memErr != nil,
		"trimTarget", target,
		// XLEN 已折半至极小仍超限 = 主因运行态键域（XTRIM 无能为力，人工
		// 介入，§5.1 熔断④/§10）。
		"lowXLenSuspectRuntimeKeys", xlenErr == nil && xlen < 100,
		"alreadyTripped", wasTripped)
}
