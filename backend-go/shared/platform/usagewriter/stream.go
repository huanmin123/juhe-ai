package usagewriter

// D-142 统计链路 Redis 流化——usage 队列的生产侧载体（设计
// docs/functions/网关统计链路Redis流化设计.md §5.1/§5.2）：gateway 收尾与
// jobs 探针两条生产路径经本交付器把 Normalize 后的 UsageRecordInput 直投
// Redis Stream，进程内零缓冲（recorder/FinalizationQueue/Writer/Spool 全部
// 退役，队列在 Redis）。统计允许丢失语义：任何失败只丢弃计数，不向调用方
// 返回业务错误、不反压请求。

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

// Stream 与消费侧常量（设计 §5.1/§5.3/§5.6；均为代码常量，不设开关）。
const (
	// UsageStreamMaxLen 是 XADD MAXLEN ~ 的折算初始值。折算原则（设计
	// §5.1，第八轮复评修正）：MAXLEN ≈ 200MB ÷ 尾部加权平均体量（正常
	// p50 × 正常占比 + 失败 p95 × 失败占比），再上浮 ≥30% 余量覆盖 Stream
	// 条目头/PEL/字段名等 Redis 开销。初始按"标量均值 ~2KB、失败快照尾部
	// 加权后 ~4KB（×1.3 ≈ 5.2KB）"取 50000 ≈ 200MB/4KB 留余量；实测交付物
	// （设计 §12#13：生产 usage_records 体量分布 + used_memory）复核后如
	// 有出入以实测修订本值。折算是统计目标不是硬上界：真实兜底链 = 保守
	// 折算 → gateway used_memory 熔断（§5.1）→ noeviction OOM 快速失败。
	UsageStreamMaxLen = 50000
	// UsageStreamMaxLenHardCap 是 MAXLEN 折算的硬上限（设计 §5.1）。
	UsageStreamMaxLenHardCap = 500000
	// UsageStreamMaxPayloadBytes 是单条消息体量硬上限 256KB（XADD 前序列
	// 化后度量；超限剥离快照复测，仍超限丢弃，§5.1）。
	UsageStreamMaxPayloadBytes = 256 << 10
	// UsageStreamXADDTimeout 是 XADD 客户端超时（500ms 单次尝试，无内部
	// 重试；失败丢弃计数）。
	UsageStreamXADDTimeout = 500 * time.Millisecond
	// UsageStreamPayloadField 是 Stream 条目承载 payload 的字段名。
	UsageStreamPayloadField = "payload"

	// 消费侧批参数（设计 §5.3/§5.6 原则 2/3）。
	UsageBatchSize          = 1000                   // XREADGROUP 攒批与单批行数上界
	UsageBatchReadIdleBlock = 500 * time.Millisecond // 空闲 BLOCK
	UsageBatchWriteTimeout  = 30 * time.Second       // 单批落库硬超时
	UsageBatchRetryBudget   = 60 * time.Second       // 单次认领内重试总时长上限
	UsageBatchRetryBackoff  = time.Second            // 重试固定退避

	// first-seen 登记状态机（设计 §5.3）。
	UsageFirstSeenTTL      = 2 * time.Hour    // 键 TTL，任何写操作页续键
	UsageFirstSeenFieldCap = 100000           // hash field 数硬上限
	UsageAbandonBudget     = 10 * time.Minute // 跨认领放弃预算（pending 存留总时长）
	UsageRecycleIdleMin    = 60 * time.Second // 回收认领 idle 阈值（XPENDING IDLE 同源）
	UsageRecycleClaimCap   = 1000             // pass 级存活认领额度
	UsageRecyclePageSize   = 1000             // 回收页大小（每页一次 Lua）

	// 熔断与观测阈值（设计 §5.1/§5.6 原则 1/§8）。
	UsageCircuitSampleInterval  = time.Second       // gateway 采样周期
	UsageCircuitUsedMemoryLimit = 850 << 20         // >850MB 熔断（maxmemory 1gb 的 85%）
	UsageCircuitWarnMemory      = 700 << 20         // >700MB 先兆 Warn/Error
	UsageCircuitResumeSeconds   = 5                 // 连续 5 秒 <850MB 恢复
	UsageOrderingMargin         = 60 * time.Second  // 乱序余量 O（直投最坏 30.5s 的 ~2 倍）
	UsageReadyHeartbeatMaxAge   = 120 * time.Second // Ready 心跳阈值（2 倍单批超时余量）

	// ip 策略命中登记（设计 §6，D-142 阶段 E）：gateway 命中一律 Lua 原子
	// 登记 Redis hash，jobs 每 10s 读删后 PG upsert。键位与 usage Stream 同
	// 域（usagequeue），共用 DomainNamespace hash tag。
	// UsageIPHitTTL 是登记键 TTL（2 天；Lua 每次写入都重设 = 活跃续期）。
	UsageIPHitTTL = 48 * time.Hour
	// UsageIPHitFieldCap 是 distinct field（ipHash|statDate|policyId）硬上限：
	// 满员时只丢弃新 distinct field，既有 field 累加不受限（§6）。
	UsageIPHitFieldCap = 5000
	// UsageIPHitTimeout 是 gateway 登记单次尝试超时（失败丢弃计数，无重试）。
	UsageIPHitTimeout = 100 * time.Millisecond
	// UsageIPHitChunkSize 是 jobs 读删后 PG upsert 的分片大小（迁自 gateway
	// recordHitsPostgres 既有口径，语句形状不变）。
	UsageIPHitChunkSize = 500
	// UsageIPHitConsumeInterval 是 jobs 读删消费周期。
	UsageIPHitConsumeInterval = 10 * time.Second
)

// UsageStreamKeys 是 usage 流化队列的键位集合。`<ns>` 由 rediscfg
// DomainNamespace 按"根 namespace + 域段（usagequeue）"合成（设计 §5.1），
// 不得把 `{usagequeue}` 字面量传给 TaggedNamespacedKey，否则会再套一层
// namespace 造成跨环境键冲突。
type UsageStreamKeys struct {
	// Namespace 是合成后的域 namespace（`root:usagequeue`）。
	Namespace string
	// Stream 是 `juhe-ai:{<ns>}:queue:usage-events`。
	Stream string
	// Group 是消费者组名 `juhe-ai:{<ns>}:usage-events-writers`。
	Group string
	// FirstSeen 是 first-seen 登记键 `juhe-ai:{<ns>}:usage-events:first-seen`
	// （与 Stream 同 hash tag 同 slot，回收 Lua 多键原子可行）。
	FirstSeen string
}

// NewUsageStreamKeys 按根 namespace 合成 usage 流化队列键位。
func NewUsageStreamKeys(rootNamespace string) UsageStreamKeys {
	ns := rediscfg.DomainNamespace(rootNamespace, rediscfg.DomainUsageQueue)
	return UsageStreamKeys{
		Namespace: ns,
		Stream:    rediscfg.TaggedNamespacedKey("queue:usage-events", ns),
		Group:     rediscfg.TaggedNamespacedKey("usage-events-writers", ns),
		FirstSeen: rediscfg.TaggedNamespacedKey("usage-events:first-seen", ns),
	}
}

// IPPolicyHitsKey 返回 ip 策略命中登记键 `juhe-ai:{<ns>}:stats:ip-policy-hits`
// （设计 §6）。与 usage Stream 同 usagequeue 域 namespace（同 hash tag 同
// slot）：rediscfg factory 注释已声明该域承载 usage Stream、first-seen 登记
// 与 ip 命中登记，gateway 登记侧与 jobs 读删消费侧共用同一键。
func IPPolicyHitsKey(rootNamespace string) string {
	ns := rediscfg.DomainNamespace(rootNamespace, rediscfg.DomainUsageQueue)
	return rediscfg.TaggedNamespacedKey("stats:ip-policy-hits", ns)
}

// UsageStreamCircuit 是 XADD 前的容量熔断检查端口（设计 §5.1）：gateway
// 实现是独立 1 秒采样循环（used_memory >850MB 熔断 + XTRIM 释放），jobs
// 探针实现是只读本地采样器（不执行 XTRIM）。nil 电路 = 不熔断（测试）。
type UsageStreamCircuit interface {
	Tripped() bool
}

// UsageStreamCircuitFunc 把函数适配为 UsageStreamCircuit。
type UsageStreamCircuitFunc func() bool

// Tripped implements UsageStreamCircuit.
func (f UsageStreamCircuitFunc) Tripped() bool { return f() }

// UsageStreamProducerStats 是生产侧计数快照（§8 观测：生产速率 = Accepted、
// 丢弃面 = DroppedCircuitOpen + DroppedXADD 按原因标拆分）。
type UsageStreamProducerStats struct {
	Accepted           uint64
	DroppedCircuitOpen uint64
	DroppedXADD        uint64
	DroppedOversize    uint64
	SnapshotStripped   uint64
}

// UsageStreamProducerConfig 是生产侧交付器构造输入。
type UsageStreamProducerConfig struct {
	// Client 由 gateway / jobs 组合根通过 rediscfg.NewSingleAttemptClient
	// 构造并持有，确保 500ms 截止时间生效且回复丢失后不会重发 XADD。
	Client redis.UniversalClient
	// Keys 由 NewUsageStreamKeys 合成。
	Keys UsageStreamKeys
	// Circuit 是容量熔断检查端口；nil = 不熔断（测试/消费侧回放）。
	Circuit UsageStreamCircuit
	// MaxLen 是 XADD MAXLEN ~ 取值；≤0 回落 UsageStreamMaxLen，超过硬上限
	// 截到 UsageStreamMaxLenHardCap。
	MaxLen int
	// Logger 接收丢弃告警（nil 回落 slog.Default()）。
	Logger *slog.Logger
}

// UsageStreamProducer 是 usage 队列的生产侧交付器：Normalize 后的记录 →
// 序列化 → 体量检查（>256KB 剥离快照复测）→ 熔断检查 → XADD（500ms 超时
// 单次）。任何失败只丢弃计数（§8），不返回业务错误。
type UsageStreamProducer struct {
	client  redis.UniversalClient
	keys    UsageStreamKeys
	maxlen  int
	circuit UsageStreamCircuit
	logger  *slog.Logger

	// 计数在请求收尾协程并发写入、/health 并发读取，统一使用原子计数。
	accepted           atomic.Uint64
	droppedCircuitOpen atomic.Uint64
	droppedXADD        atomic.Uint64
	droppedOversize    atomic.Uint64
	snapshotStripped   atomic.Uint64
	logged             atomic.Uint64
}

// NewUsageStreamProducer 构造生产侧交付器。
func NewUsageStreamProducer(config UsageStreamProducerConfig) *UsageStreamProducer {
	if config.Client == nil {
		panic("usagewriter: UsageStreamProducer 缺少 Redis 客户端")
	}
	maxlen := config.MaxLen
	if maxlen <= 0 {
		maxlen = UsageStreamMaxLen
	}
	if maxlen > UsageStreamMaxLenHardCap {
		maxlen = UsageStreamMaxLenHardCap
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &UsageStreamProducer{
		client:  config.Client,
		keys:    config.Keys,
		maxlen:  maxlen,
		circuit: config.Circuit,
		logger:  logger,
	}
}

// Deliver 直投一条已 Normalize 的用量记录。统计允许丢失语义：序列化失败/
// 超限/熔断/XADD 失败均丢弃并计数（采样告警），恒返回 nil——不反压请求、
// 不带业务错误进收尾路径。error 返回值仅为交付接口形状保留。
func (p *UsageStreamProducer) Deliver(ctx context.Context, input UsageRecordInput) error {
	payload, err := EncodeUsageStreamPayload(input)
	if err != nil {
		// 序列化失败只可能是实现异常（结构体无不可序列化字段）：丢弃计数
		// 归入 xadd_dropped（原因标 serialize，§8）。
		p.drop("serialize", input, err)
		return nil
	}
	if len(payload) > UsageStreamMaxPayloadBytes {
		stripped := StripUsageStreamSnapshots(input)
		strippedPayload, stripErr := EncodeUsageStreamPayload(stripped)
		if stripErr != nil || len(strippedPayload) > UsageStreamMaxPayloadBytes {
			// 剥离后复测仍超限：丢弃该记录（原因标 oversize，§5.1/§8），
			// 标量部分常态数百字节，复测超限只可能是异常实现。
			p.dropOversize(input)
			return nil
		}
		p.snapshotStripped.Add(1)
		payload = strippedPayload
	}
	if p.circuit != nil && p.circuit.Tripped() {
		p.dropCircuitOpen(input)
		return nil
	}
	// XADD 500ms 超时单次：与请求收尾 ctx 解耦（WithoutCancel）——客户端
	// 断开/收尾 ctx 取消不应吞掉统计投递预算；500ms 内未完成按失败丢弃。
	if ctx == nil {
		ctx = context.Background()
	}
	addCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), UsageStreamXADDTimeout)
	defer cancel()
	if err := p.client.XAdd(addCtx, &redis.XAddArgs{
		Stream: p.keys.Stream,
		MaxLen: int64(p.maxlen),
		Approx: true,
		Values: []any{UsageStreamPayloadField, payload},
	}).Err(); err != nil {
		p.drop("xadd", input, err)
		return nil
	}
	p.accepted.Add(1)
	return nil
}

// Stats 返回计数快照（/health 观测面，§8）。
func (p *UsageStreamProducer) Stats() UsageStreamProducerStats {
	return UsageStreamProducerStats{
		Accepted:           p.accepted.Load(),
		DroppedCircuitOpen: p.droppedCircuitOpen.Load(),
		DroppedXADD:        p.droppedXADD.Load(),
		DroppedOversize:    p.droppedOversize.Load(),
		SnapshotStripped:   p.snapshotStripped.Load(),
	}
}

// dropCircuitOpen 记一次熔断丢弃（原因 = circuit-open，§4/§8）。
func (p *UsageStreamProducer) dropCircuitOpen(input UsageRecordInput) {
	p.droppedCircuitOpen.Add(1)
	p.sampledWarn("gateway_usage_circuit_open_dropped", "circuit-open", input, nil)
}

// dropOversize 记一次超限丢弃（剥离复测仍超限，原因标 oversize）。
func (p *UsageStreamProducer) dropOversize(input UsageRecordInput) {
	p.droppedOversize.Add(1)
	p.droppedXADD.Add(1)
	p.sampledWarn("gateway_usage_xadd_dropped", "oversize", input, nil)
}

// drop 记一次 XADD 侧丢弃（reason: xadd/serialize，§8 原因标）。
func (p *UsageStreamProducer) drop(reason string, input UsageRecordInput, cause error) {
	p.droppedXADD.Add(1)
	p.sampledWarn("gateway_usage_xadd_dropped", reason, input, cause)
}

// sampledWarn 丢弃告警采样：前 10 条逐条、之后每 100 条一条（与现行
// finalizationEnqueueFailures 采样口径一致）。
func (p *UsageStreamProducer) sampledWarn(event, reason string, input UsageRecordInput, cause error) {
	count := p.logged.Add(1)
	if count > 10 && count%100 != 0 {
		return
	}
	fields := []any{
		"event", event,
		"reason", reason,
		"traceId", input.TraceID,
		"trafficSource", input.TrafficSource,
		"stream", p.keys.Stream,
	}
	if cause != nil {
		fields = append(fields, "error", cause.Error())
	}
	p.logger.Warn("usage 记录投递丢弃", fields...)
}

// ParseRedisUsedMemory 从 INFO memory 输出解析 used_memory 字节数；缺失或
// 不可解析返回 -1（调用方跳过本轮，不熔断）。gateway 容量熔断采样器与 jobs
// 消费侧 used_memory 先兆检查共用（D-142 设计 §5.1/§5.6）。
func ParseRedisUsedMemory(info string) int64 {
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "used_memory:") {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimPrefix(line, "used_memory:"), 10, 64)
		if err != nil {
			return -1
		}
		return value
	}
	return -1
}
