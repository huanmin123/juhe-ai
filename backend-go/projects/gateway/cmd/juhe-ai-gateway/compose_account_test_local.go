package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/manualtest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/manualtestrepo"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
	"github.com/redis/go-redis/v9"
)

// gatewayAccountTestExecutor 是手动账号测试执行链的进程内装配（去跨进程战役：
// 原 jobsAccountTestDispatchBridge HTTP 桥 + jobs internalapi 派发路由整体删除）。
// 组合根在 gateway 进程内装配共享 backend-go-platform/accounttest 执行链：
//
//	manualtestrepo.Repo（account_test_tasks/_sessions/_session_tasks 双模仓储）
//	→ proberepo.Store（保存账户视图解析）→ accountprobe.Service（分级诊断）
//	→ manualtest.Executor（draft v1 信封解密 → ManualDiagnostics → result_json）
//	→ accounttest.ManualTestQueue（start/sweep 维护 + 本地并发队列，单持有者）。
//
// jobs 不再运行该队列，sweep 从此只有 gateway 一个持有者；会话/任务表读写
// 分工不变（gateway 路由写创建/取消/失败，执行方写 running/结果）。
// 诊断并发沿用原 jobs 约定（JUHE_AI_JOBS_PROBE_CONCURRENCY 默认 512 +
// [10s,20s,30s] / images 120s）。

// 队列旋钮（2026-09-30 C4 收编：原
// JUHE_AI_BACKGROUND_ACCOUNT_TEST_REFILL_MAX_BATCH_SIZE /
// QUEUED_SWEEP_BATCH_SIZE / QUEUED_MAX_WAIT_MS / RUNNING_STALE_MS 四个
// env 全库五源零引用，属内部 batch/微调阈值旋钮，收编为常量，取值=原默认值
// 且边界语义不再适用；JUHE_AI_JOBS_PROBE_CONCURRENCY 在 deploy/README.md
// 现行契约有容量提示记载，保留为 env）。
const (
	envProbeConcurrency       = "JUHE_AI_JOBS_PROBE_CONCURRENCY"
	gatewayTestRefillBatch    = 1_000
	gatewayTestSweepBatch     = 500
	gatewayTestQueuedMaxWait  = 10 * 60_000
	gatewayTestRunningStaleMS = 10 * 60_000
)

// loadGatewayProbeConcurrency 读取探针并发 env；非法取值 fail closed（对齐原
// jobs workerEnvInt 语义：配置错误不允许静默降级）。
func loadGatewayProbeConcurrency(getenv func(string) string) (int, error) {
	probeConcurrency := 512
	value := strings.TrimSpace(getenv(envProbeConcurrency))
	if value == "" {
		return probeConcurrency, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s 必须是整数", envProbeConcurrency)
	}
	if parsed < 1 || parsed > 5096 {
		return 0, fmt.Errorf("%s 必须介于 %d 和 %d 之间", envProbeConcurrency, 1, 5096)
	}
	return int(parsed), nil
}

// gatewayAccountTestDispatch 是 accounts.TestDispatchEffects 的进程内适配器。
type gatewayAccountTestDispatch struct {
	queue       *accounttest.ManualTestQueue
	leaseClient redis.UniversalClient
	namespace   string
}

// ModelRecoveryActive reads the jobs-owned lease, which also exists when the
// first automatic verification has not produced a PostgreSQL fact yet.
func (d *gatewayAccountTestDispatch) ModelRecoveryActive(ctx context.Context, id string, dispatch int64, p accounts.ModelActivityPath) (bool, error) {
	if d.leaseClient == nil {
		return false, fmt.Errorf("模型验证租约服务不可用")
	}
	keys, err := gatewayaccounteffects.NewKeyModelRedisKeys(rediscfg.DomainNamespace(d.namespace, rediscfg.DomainKeyModel))
	if err != nil {
		return false, err
	}
	hash, err := gatewayaccounteffects.CapabilityHash(gatewayaccounteffects.CapabilityKey{
		CredentialSourceAccountID: id, ClientModel: p.Model, ClientEndpointFamily: p.Family,
		FinalUpstreamModel: p.Upstream, UpstreamEndpointMode: p.Mode, DispatchRevision: dispatch,
	})
	if err != nil {
		return false, err
	}
	n, err := d.leaseClient.Exists(ctx, keys.RecoveryLease(hash)).Result()
	return n > 0, err
}

// DispatchAccountTestTasks 逐任务本地入队。ctx 参数只满足端口签名；入队是
// 纯内存操作，绝不把请求 ctx 传给执行链（执行使用队列自身生命周期 ctx）。
// 原 quirk 修正：EnqueueLocal 返回 false（任务已在本进程 pending/running）按
// 幂等成功处理并记日志，不得把 running 任务置败；路由 503 分支仅在队列已
// 停止（停机中拒收）时保留。
func (d *gatewayAccountTestDispatch) DispatchAccountTestTasks(ctx context.Context, taskIDs []string) bool {
	_ = ctx
	if d.queue.Stopped() {
		return false
	}
	for _, taskID := range taskIDs {
		normalized, ok := accounttest.NormalizeTaskID(taskID)
		if !ok {
			continue
		}
		if !d.queue.EnqueueLocal(normalized) {
			slog.Warn("账号测试任务已在本进程队列中，重复派发按幂等成功处理",
				"event", "account_test_dispatch_idempotent", "taskId", normalized)
		}
	}
	return true
}

// DispatchAccountTestCancel 进程内取消：中止本地在跑任务或移除 pending；
// DB 取消写使用独立超时 ctx（fire-and-forget，与原 loopback 桥的尽力而为
// 语义一致，不阻塞取消响应）。
func (d *gatewayAccountTestDispatch) DispatchAccountTestCancel(taskID string) {
	normalized, ok := accounttest.NormalizeTaskID(taskID)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.queue.CancelLocal(ctx, normalized, "已停止测试")
}

// wireInProcessAccountTestDispatch 装配进程内执行链并把适配器接线到
// accounts.Store。业务库契约表缺失时按 nil 端口降级（路由保持 Node
// worker-unavailable 契约：任务置败 + 503），不阻塞组合根。
func wireInProcessAccountTestDispatch(composed *composition, cfg runtimeConfig, accountStore *accounts.Store) error {
	probeConcurrency, err := loadGatewayProbeConcurrency(os.Getenv)
	if err != nil {
		return err
	}
	repo, err := manualtestrepo.New(manualtestrepo.Config{
		DB: composed.db,
		VerificationCommitted: func(ctx context.Context, next accounttest.HealthVerificationTransition) {
			// PG 已提交，Redis 运行态写入失败也不能将已完成的任务改判失败。
			var runtime *gatewayaccounteffects.RedisKeyModelRuntimeStore
			if composed.chainServices != nil {
				runtime, _ = composed.chainServices.KeyModelStore.(*gatewayaccounteffects.RedisKeyModelRuntimeStore)
			}
			if runtime == nil {
				slog.Warn("模型验证恢复运行态不可用", "taskId", next.TaskID)
				return
			}
			path := gatewayaccounteffects.CapabilityKey{
				CredentialSourceAccountID: next.AccountID, DispatchRevision: next.DispatchRevision,
				ClientModel: next.ClientModel, ClientEndpointFamily: next.ClientEndpointFamily,
				FinalUpstreamModel: next.FinalUpstreamModel, UpstreamEndpointMode: next.UpstreamEndpointMode,
			}
			if err := runtime.RecordManualVerification(context.WithoutCancel(ctx), path, next.TaskID, next.ConfigRevision, next.RetiredConfigRevision, next.ObservedAtMs, next.Success); err != nil {
				slog.Warn("同步模型验证恢复运行态失败", "taskId", next.TaskID, "error", err)
			}
		},
	})
	if err != nil {
		return err
	}
	if err := repo.ValidateCoreTables(context.Background()); err != nil {
		slog.Warn("手动账号测试契约表缺失，进程内测试队列不装配（路由保持 503 契约）",
			"event", "account_test_queue_tables_missing", "error", err.Error())
		return nil
	}
	savedStore, err := proberepo.NewStore(proberepo.Config{
		DB:     composed.db,
		Secret: cfg.Secret,
	})
	if err != nil {
		return err
	}
	probeService, err := accountprobe.NewService(accountprobe.Options{
		Source:      savedStore,
		Secret:      cfg.Secret,
		Concurrency: probeConcurrency,
		// 手动账户测试与 /v1 派发共用同一部署级 URL 安全配置（D-192/D-146）：
		// 请求期 DialGuard 对每次新连接解析-校验-钉扎拨号，strict 模式
		//（JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS=false/0）下只有全部解析地址
		// 命中保留段才拒绝；直连/本地解析 SOCKS5 只拨校验通过的地址。
		DialGuard: sharedupstreamhttp.NewDialGuard(cfg.UpstreamURLSecurity, nil, nil),
	})
	if err != nil {
		return err
	}
	executor, err := manualtest.NewExecutor(manualtest.ExecutorOptions{
		AcquireVerification: verificationAdmission(composed, accountStore),
		Probe:               probeService,
		SavedAccounts:       savedStore,
		Secret:              cfg.Secret,
		// 草稿测试的出站代理解析：海外上游直连不可达，必须经账户绑定的
		// 代理档案出站（与保存账户路径的 loadProxyURL 同一解析器）。
		ProxyResolver: savedStore.LoadProxyURL,
	})
	if err != nil {
		return err
	}
	queue, err := accounttest.NewManualTestQueue(repo, executor.Execute, accounttest.ManualTestQueueConfig{
		RefillMaxBatchSize:   gatewayTestRefillBatch,
		QueuedMaxWaitMS:      gatewayTestQueuedMaxWait,
		RunningStaleMS:       gatewayTestRunningStaleMS,
		QueuedSweepBatchSize: gatewayTestSweepBatch,
		Concurrency:          probeConcurrency,
		NowMS:                func() int64 { return time.Now().UnixMilli() },
		// The accounts store implements HealthWriter when the model-health
		// phase is mounted. Type assertion keeps the diagnostic queue usable
		// during schema convergence and in legacy test compositions.
		HealthWriter: func() accounttest.HealthWriter {
			writer, _ := any(accountStore).(accounttest.HealthWriter)
			return writer
		}(),
	})
	if err != nil {
		return err
	}

	// 启动维护失败仅告警（sweep/refill 会重试；对齐原 jobs 队列组件语义），
	// 随后启动 sweep 循环与本地队列消费循环（Run 的 ctx 只随停机取消）。
	if resumed, err := queue.Start(context.Background()); err != nil {
		slog.Warn("账号测试队列启动维护失败", "event", "account_test_queue_start_maintenance_failed", "error", err.Error())
	} else if len(resumed) > 0 {
		slog.Info("账号测试队列恢复中断任务", "event", "account_test_queue_resumed", "count", len(resumed))
	}
	queueCtx, stopQueue := context.WithCancel(context.Background())
	go func() {
		defer safego.Recover("juheai.compose_account_test_local.queue_run")
		_ = queue.Run(queueCtx)
	}()
	composed.shutdowns = append(composed.shutdowns, func() {
		stopQueue()
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		queue.Stop(stopCtx)
	})

	dispatch := &gatewayAccountTestDispatch{queue: queue, namespace: cfg.RedisNamespace}
	if composed.chainServices != nil {
		dispatch.leaseClient = composed.chainServices.RecoveryLeaseClient
	}
	accountStore.SetTestDispatchEffects(dispatch)
	return nil
}
