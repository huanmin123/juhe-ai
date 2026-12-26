package main

// usage Stream 消费家族装配（D-142 统计链路 Redis 流化，设计
// docs/functions/网关统计链路Redis流化设计.md §5.3/§5.4/§7）：退役
// wireUsageWriterFamily 的 Writer/溢出 spool/死信 spool/usagespooldrain 回放
// （gateway 已直投 XADD，jobs 改为 Stream 消费者落库），装配：
//   - usage-events-consumer（internal/usagestream.Consumer，leader 门控单副
//     本单循环，批 1000 自适应连续消费，回收 pass + first-seen 状态机 +
//     ingestgate 三源水位探测）；
//   - PostgresShardStore + 账户行副作用延迟补写节流（§7，30s 窗 + 独立
//     500ms 补写 ticker，不依赖消费循环）；
//   - 探针用量 XADD 面（worker_health_usage.go probeUsageWriter）：继承
//     容量熔断检查与体量上限，本地熔断采样器只读判断、不执行 XTRIM
//     （释放由 gateway 熔断采样器承接）。
// 队列在 Redis，jobs 对 usage 链路进程内零缓冲（§4 直投定案）。
import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/usagestream"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// wireUsageStreamFamily 打开 usage Stream 域的 Redis 客户端与 usage_records
// 写面，装配消费组件与探针 XADD 面。Redis 连接独立于运行态池（§5.3：
// crossprocessstate 客户端承载跨进程状态，此处为 usage 队列域独立客户端，
// 开启 ContextTimeoutEnabled 使 500ms XADD / 采样预算生效）。
func (a *workerAssembly) wireUsageStreamFamily() error {
	handle, err := a.acquirePool(a.config.PostgresURL, "usage-stream")
	if err != nil {
		return err
	}
	// usage_records 写面与业务库同库；定价目录装配退役——定价冻结已前移
	// gateway 生产侧（§5.2），消费侧 BuildWritePlan 以 nil Catalog 复用已冻
	// 结快照（PricingSnapshotForWrite 语义，不重解释、不回源）。
	cfg := rediscfg.Config{
		URL:                   a.config.RedisURL,
		Mode:                  a.config.RedisMode,
		Password:              a.config.RedisPassword,
		ContextTimeoutEnabled: true,
	}
	client, err := rediscfg.NewUniversalClient(cfg)
	if err != nil {
		return err
	}
	// 探针 XADD 不可重放。消费者和只读采样器继续使用原客户端。
	writer, err := rediscfg.NewSingleAttemptClient(cfg)
	if err != nil {
		_ = client.Close()
		return err
	}
	keys := usagewriter.NewUsageStreamKeys(a.config.RedisNamespace)

	// 账户行副作用延迟补写节流（§7）：30s 账户级窗 + 独立 500ms 补写 ticker
	// （在途 ≤10、单次 5s、指数退避；合并按字段取最大、空值不覆盖非空）。
	// HealthInterval 复用 store.HealthBaseInterval（60s 缓存），经闭包延迟
	// 绑定（节流先于 store 构造）。
	var store *usagewriter.PostgresShardStore
	throttle := usagewriter.NewSideEffectThrottle(usagewriter.SideEffectThrottleConfig{
		DB: handle.DB(),
		HealthInterval: func(requestCtx context.Context) (time.Duration, error) {
			if store == nil {
				return 0, errors.New("usage_records 写面未装配，健康列补写跳过")
			}
			return store.HealthBaseInterval(requestCtx)
		},
		Logger: a.logger,
	})
	store = usagewriter.NewPostgresShardStore(usagewriter.PostgresShardStoreConfig{
		DB:                 handle.DB(),
		ShardCount:         usagewriter.DefaultUsageShardCount,
		SideEffectThrottle: throttle,
	})
	throttle.Start()

	consumer := usagestream.NewConsumer(usagestream.ConsumerConfig{
		Client: client,
		Keys:   keys,
		Store:  store,
		Logger: a.logger,
		Leader: func() bool {
			return a.leaderGate == nil || a.leaderGate.IsLeader()
		},
	})

	// 探针用量 XADD 面（§5.4）：同一 deliverer 入口，继承容量熔断检查与体量
	// 上限；熔断为 jobs 本地只读采样器（不执行 XTRIM）。
	probeCircuit := newProbeUsageCircuit(client, a.logger)
	probeCircuit.Start()
	a.probeUsageCircuit = probeCircuit
	producer := usagewriter.NewUsageStreamProducer(usagewriter.UsageStreamProducerConfig{
		Client:  writer,
		Keys:    keys,
		Circuit: probeCircuit,
		Logger:  a.logger,
	})

	a.usageStream = consumer
	a.usageStreamThrottle = throttle
	a.usageStreamProducer = producer
	// closer 逆序执行：先停补写（等待在途 UPDATE 收敛），再停探针熔断采样、
	// 关 Redis 客户端，最后关业务库/写面池（节流补写等待期间 DB 句柄有效）。
	a.addCloser(func() error {
		if handle != nil {
			// usage_records 写面池与业务库同库，句柄挂在既有 closer 链。
			return handle.Close()
		}
		return nil
	})
	a.addCloser(client.Close)
	a.addCloser(writer.Close)
	a.addCloser(func() error {
		probeCircuit.Stop()
		return nil
	})
	a.addCloser(func() error {
		throttle.Stop()
		return nil
	})
	a.logger.Info("usage 流化消费家族已接线",
		"event", "usage_stream_consumer_family_wired",
		"stream", keys.Stream)
	return nil
}

// probeUsageCircuit 是 jobs 侧只读容量熔断采样器（§5.4/§13）：独立 1 秒采样
// 循环读 INFO memory，used_memory >850MB 置 Tripped()=true（XADD 侧停止投
// 递、丢弃计数）；**只读判断、不执行 XTRIM**——内存释放由 gateway 熔断采样
// 器承接（ jobs 停机/未部署时 Redis 容量防线仍在 gateway 侧生效）。
type probeUsageCircuit struct {
	client   redis.UniversalClient
	logger   *slog.Logger
	tripped  atomic.Bool
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func newProbeUsageCircuit(client redis.UniversalClient, logger *slog.Logger) *probeUsageCircuit {
	return &probeUsageCircuit{
		client: client,
		logger: logger,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
}

// Tripped implements usagewriter.UsageStreamCircuit。
func (s *probeUsageCircuit) Tripped() bool { return s.tripped.Load() }

// Start 启动采样循环（wireUsageStreamFamily 装配；close 链统一 Stop）。
func (s *probeUsageCircuit) Start() {
	go s.run()
}

// Stop 停止采样循环。
func (s *probeUsageCircuit) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.done
}

func (s *probeUsageCircuit) run() {
	defer close(s.done)
	ticker := time.NewTicker(usagewriter.UsageCircuitSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.sample()
		}
	}
}

func (s *probeUsageCircuit) sample() {
	ctx, cancel := context.WithTimeout(context.Background(), usagewriter.UsageCircuitSampleInterval)
	defer cancel()
	info, err := s.client.Info(ctx, "memory").Result()
	if err != nil {
		// 采样失败不熔断（Redis 不可达时 XADD 自身快速失败丢弃）。
		return
	}
	usedMemory := usagewriter.ParseRedisUsedMemory(info)
	if usedMemory < 0 {
		return
	}
	wasTripped := s.tripped.Swap(usedMemory > usagewriter.UsageCircuitUsedMemoryLimit)
	if wasTripped != s.tripped.Load() {
		// 熔断沿变化只读留痕（不裁剪：gateway 采样器承接 XTRIM 释放）。
		s.logger.Warn("jobs 探针 XADD 容量熔断沿变化（只读判断，不执行 XTRIM）",
			"event", "probe_usage_circuit_flipped",
			"tripped", s.tripped.Load(),
			"usedMemoryBytes", usedMemory)
	}
}
