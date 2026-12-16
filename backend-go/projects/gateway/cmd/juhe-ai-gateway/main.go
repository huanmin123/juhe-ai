package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	httppprof "net/http/pprof"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/auditlog"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	circuitcontrolplane "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/circuit_control_plane"
	circuitprojector "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/circuit_projector"
	circuitruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/circuit_runtime"
	gatewaydispatch "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/gateway_dispatch"
	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	sessionretention "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/session_retention"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckactive"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckowner"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckquestionbank"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/operationlog"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/pgpool"
	"github.com/huanminabc/juhe-ai/backend-go-platform/configregistry"
	"github.com/huanminabc/juhe-ai/backend-go-platform/ownermode"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgcfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/processlog"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schemagate"
	"github.com/huanminabc/juhe-ai/backend-go-platform/supervisor"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
	"github.com/huanminabc/juhe-ai/backend-go-platform/version"
)

// corsSurfacePrefixes scopes the CORS middleware to the Node system-api app
// mount prefixes (system-api-app.ts): the management face /__aisys__ (the SPA
// plus /__aisys__/api) and the public /__aipublic__ family. The /v1 gateway
// chain (browser-less API-key clients) is intentionally outside the CORS
// surface.
var corsSurfacePrefixes = []string{"/__aisys__", "/__aipublic__"}

// pprofMux registers the standard net/http/pprof endpoints once at package
// initialization: /debug/pprof/ (Index dispatches heap/allocs/goroutine/
// block/mutex/threadcreate by path suffix), cmdline, profile, symbol and
// trace. It is a read-only diagnostics surface for production heap/goroutine
// investigation — NOT a business feature and deliberately without a toggle.
// It shares the health listener (loopback publishing contract: the listener
// binds 127.0.0.1 by default and compose must only publish it as
// 127.0.0.1:<port> on the host) so no extra port is opened; it must never be
// routed through Caddy or any reverse proxy / public entrypoint.
var pprofMux = func() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", httppprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", httppprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", httppprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", httppprof.Trace)
	return mux
}()

// newHealthServerHandler builds the health-listener handler chain: GET
// /__aisys__/metrics renders the process metrics registry, GET
// /debug/pprof/... serves the read-only pprof diagnostics endpoints, and
// everything else falls through to the /health readiness handler unchanged.
func newHealthServerHandler(healthHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodGet && request.URL.Path == "/__aisys__/metrics" {
			// D-190（BUG-0175）指标端点：promhttp HandlerFor 渲染进程
			// Registry（标准 go_*/process_* 收集器 + HTTP/网关指标族），
			// 挂健康监听；Node 兼容族已删除，无 Pushgateway。
			gatewayusage.MetricsHandler().ServeHTTP(response, request)
			return
		}
		if request.Method == http.MethodGet && strings.HasPrefix(request.URL.Path, "/debug/pprof/") {
			// pprof 只读诊断端点：与 metrics 同挂健康监听，依赖既有
			// loopback 发布契约（默认绑 127.0.0.1；compose 仅按
			// 127.0.0.1:<port> 发布到宿主），不得经 Caddy/反代或任何
			// 公网入口暴露。仅 GET 进入；非 GET 落回 healthHandler。
			pprofMux.ServeHTTP(response, request)
			return
		}
		healthHandler.ServeHTTP(response, request)
	})
}

func main() {
	pgcfg.PrepareProcessEnv("juhe-ai-gateway")
	if redisCfg, redisErr := rediscfg.FromEnv(os.Getenv); redisErr == nil {
		rediscfg.Configure(redisCfg)
	}
	printVersion := flag.Bool("version", false, "print the gateway build version, commit and schema revision")
	check := flag.Bool("check-boundary", false, "verify the scaffold boundary")
	operationLegacyPostgresMigration := flag.Bool("migrate-operation-log-legacy-postgres", false, "offline F4 legacy PostgreSQL schema migration")
	initCircuitRuntimeIndex := flag.Bool("init-account-circuit-runtime-index", false, "one-shot backfill of the J3b account circuit Redis runtime index from the authoritative business dispatch revisions (performance-mode bootstrap; exits after completion)")
	nodeStopped := flag.Bool("node-stopped", false, "confirm Node is stopped for the offline migration")
	goStopped := flag.Bool("go-stopped", false, "confirm all Go owners are stopped for the offline migration")
	backupConfirmed := flag.Bool("backup-confirmed", false, "confirm a recoverable backup was verified for the offline migration")
	healthAddress := flag.String("health-listen-address", envOrDefault("JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS", "127.0.0.1:3306"), "loopback health listen address")
	var operationMigration operationlog.LegacyMigrationOptions
	flag.Parse()
	if *printVersion {
		fmt.Printf("juhe-ai-gateway version=%s commit=%s buildTime=%s schemaRevision=%d\n", version.Version, version.Commit, version.BuildTime, contracts.SchemaRevision)
		return
	}
	if *check {
		fmt.Println("juhe-ai-gateway boundary=ready runtime=audit-operation-owner")
		return
	}
	if flag.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unsupported gateway arguments: %v\n", flag.Args())
		os.Exit(2)
	}
	operationMigration.NodeStopped, operationMigration.GoStopped, operationMigration.BackupConfirmed = *nodeStopped, *goStopped, *backupConfirmed
	// 2026-10-24 存储形态收口：--migrate-audit-log-legacy-sqlite 与
	// --migrate-operation-log-legacy-sqlite 两个 sqlite 形态一次性命令随
	// sqlite 存储形态物理删除；PG→PG 迁移命令（-migrate-operation-log-legacy-
	// postgres）保留为唯一离线迁移形态。
	if *operationLegacyPostgresMigration {
		runOperationLogLegacyPostgresMigration(operationMigration)
		return
	}
	if *initCircuitRuntimeIndex {
		runAccountCircuitRuntimeIndexInit()
		return
	}

	// JUHE_AI_LOG_LEVEL (Node log-level.ts): trace..silent resolved before any
	// store opens; an invalid value fails fast like the Node startup guard.
	logLevel, err := processlog.LoadLevel(os.Getenv)
	if err != nil {
		fail(err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	// 2026-09-28 日志治理：oauthmgmt/aipublic/taskruns 等并行装配面以及
	// safego/inval 的兜底路径统一走 slog.Default()，这里把进程 JSON logger
	// 设为默认。
	slog.SetDefault(logger)
	// D-93：Codex/Responses 历史脱敏生产接线。此前 hook 恒 nil，Grok 等上游
	// 产生的 history item id 会随会话切换原样发给真实 GPT 上游并被拒绝（用户
	// 实证：Grok 转 GPT 给下游用后，上下文切到真实 GPT 账户时上游不认 Grok
	// 的 item id）。接线后 Front/Post/Adapter 三阶段按归档 Node 语义清理。
	wireCodexHistorySanitizer()
	// 构建身份首行（升级兼容与迁移账本设计 §6.3）：每次启动一次性输出，供运维从日志直接辨识运行版本。
	logger.Info("juhe-ai-gateway starting",
		"version", version.Version,
		"commit", version.Commit,
		"schemaRevision", contracts.SchemaRevision)
	// 配置注册表诊断（升级兼容与迁移账本设计 §12.2）：未登记的 JUHE_AI_*
	// 变量单条 WARN 列出（不阻断启动；手工 shell 残留不应 fail）。
	if unknownEnv := configregistry.UnknownFromEnviron(os.Environ()); len(unknownEnv) > 0 {
		logger.Warn("存在未登记的 JUHE_AI_* 环境变量（请核对是否为已删除/改名变量的残留）",
			"count", len(unknownEnv), "names", strings.Join(unknownEnv, ", "))
	}
	processlog.CatchPanic(logger)
	processlog.KeepAliveOnBrokenOutputPipe()
	ownerMode, err := ownermode.Load(os.Getenv)
	if err != nil {
		fail(err)
	}
	if !ownerMode.OwnsWork() {
		runPassiveGateway(*healthAddress, ownerMode, logger)
		return
	}
	// G20 composition root: runtime config mirrors the Node env contract
	// (runtime.ts); an enabled chain gate fails fast with the missing adapter
	// list, and the system-api composition requires the proven business owner
	// handoff before any store is opened.
	runtimeCfg, err := loadRuntimeConfig(os.Getenv)
	if err != nil {
		fail(fmt.Errorf("load gateway runtime config: %w", err))
	}
	// BUG-0195：文件日志写侧装配。runtimeCfg 就绪后立即切换最终 logger 并
	// 重设 slog.Default()——下方全部 compose 面（compose.go 的
	// slog.Default() 消费点与 chain_compose.go:356 的
	// kernel.NewSlogRequestEventSink）都在此之后求值，/v1 链与 HTTP 访问
	// 日志因此进入 stdout+文件多路 JSONL。此前的启动段（fail/passive 健康
	// 进程）保持上方 stdout-only logger，行为不变。
	finalLogger, logSink, sinkErr := newRuntimeLogger(runtimeCfg, os.Stdout, logLevel)
	if sinkErr != nil {
		fail(fmt.Errorf("assemble runtime log file sink: %w", sinkErr))
	}
	logger = finalLogger
	slog.SetDefault(logger)
	if logSink != nil {
		defer logSink.Close()
	}
	// 首登强制改密门禁旁路是 dev 联调专用能力(生产在 loadRuntimeConfig 处
	// 直接启动失败),开启时保持与 dev 自动登录同级别的可见性。
	if runtimeCfg.MustChangePasswordGateDisabled {
		logger.Warn("首登强制改密门禁已关闭:JUHE_AI_AUTH_MUST_CHANGE_PASSWORD_GATE_DISABLED 仅限非生产环境使用", "event", "auth_must_change_password_gate_disabled")
	}
	// 验证码关闭是登录面唯一被文档要求"所有环境开启时必须输出明确 warn
	// 日志"的旁路（安全与日志策略.md）；此前只有解析与装配、没有告警，
	// 生产误开时无任何可见信号。与上方门禁旁路同级别输出一次启动告警。
	if runtimeCfg.CaptchaDisabled {
		logger.Warn("登录验证码已关闭:JUHE_AI_AUTH_CAPTCHA_DISABLED 仅限非生产环境使用，登录面退化为密码+失败限频", "event", "auth_captcha_disabled")
	}
	if err := gateGatewayChain(runtimeCfg.ChainEnabled); err != nil {
		fail(err)
	}
	if err := runtimeCfg.businessOwnerGate(); err != nil {
		fail(fmt.Errorf("verify business owner gates: %w", err))
	}
	// 清理批次 C1（2026-09-30）：cutover evidence 校验链已随切流门禁退役
	//（Node 已于 2026-09-05 清零，门禁 env 家族在所有现存部署零配置，
	// 证据分支不可达）。
	// The owner contract is parsed before any gateway stores/listeners are
	// opened. Until the J3b runtime is actually attached to this process, an
	// enabled flag must fail closed rather than silently serving a partial owner.
	j3bConfig, err := modelcheckowner.LoadConfig(os.Getenv)
	if err != nil {
		fail(fmt.Errorf("load J3b gateway owner config: %w", err))
	}
	if j3bConfig.Enabled {
		// secrets 未显式配置时按主配置同款零配置约定回落内置开发密钥；
		// 生产环境主配置已强制 JUHE_AI_SECRET 强度，这里继承其值。
		if j3bConfig.CredentialSecret == "" {
			j3bConfig.CredentialSecret = defaultRuntimeSecret
		}
		if j3bConfig.IdentitySecret == "" {
			j3bConfig.IdentitySecret = defaultRuntimeSecret
		}
	}
	operationConfig, err := operationlog.LoadConfig(os.Getenv)
	if err != nil {
		fail(fmt.Errorf("load F4 operation-log config: %w", err))
	}
	// 多副本：每个 gateway 实例持有自己的写入 lease（producer 专用，丢失后
	// 由 F4 operation-log-writer-lease-reviver 组件复活）；retention 使用
	// 独立的全局 owner lease 键单活（见 F4 operation-log-owner 组件）。
	operationConfig.LeaseKey = operationlog.LeaseKeyForInstance(operationConfig.InstanceID)
	// 2026-10-24 存储形态收口：零配置 sqlite seed preflight 块（业务库文件
	// ensure+seed 自举）随 sqlite 存储形态删除——业务 schema/seed 预置由外部
	// juhe-ai-maintenance --ensure-schema --seed 流程承担，组合根启动期不做
	// 业务 schema 预置 DDL，只做只读契约校验。F3/F4 owner 与 juhe_business
	// outbox 各自的加法幂等 ensure（下方 auditStore/operationStore 的
	// EnsureSchema 与 outbox 懒 DDL，见 Go去跨进程战役报告-20260907「双侧
	// 幂等 ensure」）属各组件自身职责，不在"不做启动期 DDL"之列。
	var j3bHostComponent supervisor.Component
	var j3bManagementServer *http.Server
	var j3bManagementListener net.Listener
	var j3bManagementServeErr chan error
	// 2026-09-21 起模型检测管理面同权挂上主端口：该闭包把 /auth/、
	// /model-checks/ 与 /__aisys__/api/{,my-}model-checks/ 四族路由装到任意
	// mux（3307 兼容别名与主端口根 mux 各装一份）；nil 表示 J3b owner 未装配。
	var j3bManagementMount func(*http.ServeMux)
	// 模型检测统一超时策略由 system API 组合根里的唯一 settings store 投影；
	// holder 在 J3b owner 构造前创建，组合根就绪后绑定共享 store，未绑定或
	// 读取失败时探针构造与题库测试 fail-closed（见 docs/functions/模型检测设计.md §1.2）。
	modelCheckTimeouts := &timeoutPolicyHolder{}
	// R7-A I-H4：题库 handlers 声明提升到 J3b 块外，供 system API 组合根
	// 就绪后两阶段注入审计 sink（SetAuditSink）；构造仍在 J3b 块内。
	var questionBankAdmin, questionBankSelf *modelcheckquestionbank.HTTPHandlers
	var retentionComponent supervisor.Component
	var retentionEnabled bool
	var retentionRunning atomic.Bool
	var circuitRuntimeComponent supervisor.Component
	var circuitRuntimeEnabled bool
	var circuitRuntimeRunning atomic.Bool
	var keyModelStore *keymodelruntime.RedisStore
	if j3bConfig.Enabled {
		// 2026-10-24 存储形态收口：业务连接恒 PostgreSQL（原 sqlite/postgres
		// 按 JUHE_AI_J3B_STORE 的映射收敛为常量）。
		businessConnection, openErr := modelcheckowner.OpenBusinessTargetConnection(context.Background(), j3bConfig)
		if openErr != nil {
			fail(fmt.Errorf("open J3b Business owner connection: %w", openErr))
		}
		defer businessConnection.Close()
		// 升级启动门禁（升级兼容与迁移账本设计 §11.1）：库未被本二进制的
		// upgrade 收敛时 fail-fast 并给出可执行提示；只读检查，绝不自动迁移
		// （§2.2-5 不做自动升级）。expand 中断时旧二进制放行并 WARN。
		gate := schemagate.Check(context.Background(), businessConnection.DB)
		if !gate.OK {
			fail(errors.New(gate.Message))
		}
		if gate.Warning != "" {
			logger.Warn("upgrade schema gate warning", "warning", gate.Warning)
		}
		businessSource := businessConnection.Source
		authenticator, authErr := modelcheckauth.New(businessConnection.DB, modelcheckauth.Postgres, time.Now)
		if authErr != nil {
			fail(fmt.Errorf("create J3b Gateway authenticator: %w", authErr))
		}
		// 与 compose.go 主管理面同一开关同判：J3b 自助面的登录与 token 认证
		// 都走本 authenticator,不得各自解析 env(布尔语法漂移同款约束)。
		authenticator.SetInitialPasswordGateDisabled(runtimeCfg.MustChangePasswordGateDisabled)
		if authErr := authenticator.CheckContract(context.Background()); authErr != nil {
			fail(fmt.Errorf("verify J3b Gateway auth contract: %w", authErr))
		}
		retentionGate := sessionretention.OwnerGate{Confirmed: j3bConfig.BusinessHandoffConfirmed, SchemaReady: j3bConfig.SchemaReady}
		retentionStore, retentionErr := sessionretention.New(businessConnection.DB, "juhe_business", retentionGate)
		if retentionErr != nil {
			fail(fmt.Errorf("create J3b Gateway session retention owner: %w", retentionErr))
		}
		if retentionErr := retentionStore.CheckContract(context.Background()); retentionErr != nil {
			fail(fmt.Errorf("verify J3b Gateway session retention contract: %w", retentionErr))
		}
		// 2026-09-20 零配置自动认领：未配置 Redis 时 key-model 前台准入
		// 回退进程内 memory store（单进程 owner，重启即重置，语义与主链路
		// 准入可旁路一致），账户熔断以进程内 memory gate 恒装配（2026-09-22
		// 起，无 projector 循环）；配置 Redis 后恢复完整 Redis 链路。
		var keyModelGate gatewaydispatch.KeyModelGate
		var probeCircuit gatewaydispatch.AccountCircuitGate
		if j3bConfig.CircuitRuntimeRedisURL != "" {
			circuitGate := circuitcontrolplane.OwnerGate{
				Confirmed:   j3bConfig.BusinessHandoffConfirmed,
				SchemaReady: j3bConfig.SchemaReady,
			}
			circuitStore, circuitErr := circuitcontrolplane.New(businessConnection.DB, "juhe_business", circuitGate)
			if circuitErr != nil {
				fail(fmt.Errorf("create J3b Gateway circuit control-plane owner: %w", circuitErr))
			}
			if circuitErr := circuitStore.CheckContract(context.Background()); circuitErr != nil {
				fail(fmt.Errorf("verify J3b Gateway circuit control-plane contract: %w", circuitErr))
			}
			runtimeStore, runtimeErr := circuitruntime.New(circuitruntime.Config{URL: j3bConfig.CircuitRuntimeRedisURL, Namespace: j3bConfig.CircuitRuntimeRedisNamespace, Capacity: j3bConfig.CircuitRuntimeCapacity, Retention: j3bConfig.CircuitRuntimeRetention}, circuitruntime.OwnerGate{Confirmed: j3bConfig.BusinessHandoffConfirmed, SchemaReady: j3bConfig.SchemaReady})
			if runtimeErr != nil {
				fail(fmt.Errorf("create J3b Gateway circuit runtime owner: %w", runtimeErr))
			}
			if pingErr := runtimeStore.Ping(context.Background()); pingErr != nil {
				_ = runtimeStore.Close()
				fail(fmt.Errorf("ping J3b Gateway circuit runtime Redis: %w", pingErr))
			}
			if readyErr := runtimeStore.CheckReady(context.Background()); readyErr != nil {
				_ = runtimeStore.Close()
				fail(fmt.Errorf("verify J3b Gateway circuit runtime owner fence: %w", readyErr))
			}
			keyModelStore, runtimeErr = keymodelruntime.NewRedisStore(j3bConfig.CircuitRuntimeRedisURL, j3bConfig.CircuitRuntimeRedisNamespace, keymodelruntime.OwnerGate{Confirmed: j3bConfig.BusinessHandoffConfirmed, SchemaReady: j3bConfig.SchemaReady})
			if runtimeErr != nil {
				_ = runtimeStore.Close()
				fail(fmt.Errorf("create J3b Gateway key-model runtime owner: %w", runtimeErr))
			}
			if pingErr := keyModelStore.Ping(context.Background()); pingErr != nil {
				_ = keyModelStore.Close()
				_ = runtimeStore.Close()
				fail(fmt.Errorf("ping J3b Gateway key-model runtime Redis: %w", pingErr))
			}
			projector, projectorErr := circuitprojector.New(circuitStore, runtimeStore, j3bConfig.InstanceID)
			if projectorErr != nil {
				_ = runtimeStore.Close()
				fail(fmt.Errorf("create J3b Gateway circuit projector: %w", projectorErr))
			}
			circuitRuntimeEnabled = true
			circuitRuntimeComponent = supervisor.Component{Name: "J3b account-circuit-runtime-owner", Run: func(runCtx context.Context) error {
				circuitRuntimeRunning.Store(true)
				defer circuitRuntimeRunning.Store(false)
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					if err := runtimeStore.CheckReady(runCtx); err != nil {
						return err
					}
					if _, err := projector.RunOnce(runCtx, time.Now().UTC(), 500); err != nil {
						return err
					}
					select {
					case <-runCtx.Done():
						return runCtx.Err()
					case <-ticker.C:
					}
				}
			}, Close: runtimeStore.Close}
			keyModelGate = keyModelStore
			probeCircuit = gatewaydispatch.RuntimeCircuitGate{Store: runtimeStore}
		} else {
			// 2026-09-22 单机零配置：账户熔断对齐 /v1 主链路
			// newChainAccountCircuitService 的 redis/memory 双模先例，以进程内
			// memory gate 恒装配（决策层语义与 RuntimeCircuitGate 同构，重启即
			// 重置），健康字段 accountCircuitRuntimeReady 与 Redis 模式同语义
			// 恒为 true。常驻组件只负责把 readiness 原子置真，无 projector
			// 循环。
			keyModelGate = newJ3bMemoryKeyModelGate()
			probeCircuit = gatewaydispatch.NewMemoryCircuitGate()
			circuitRuntimeEnabled = true
			circuitRuntimeComponent = supervisor.Component{Name: "J3b account-circuit-memory-gate", Run: func(runCtx context.Context) error {
				circuitRuntimeRunning.Store(true)
				defer circuitRuntimeRunning.Store(false)
				<-runCtx.Done()
				return runCtx.Err()
			}}
		}
		retentionInterval, retentionLimit, retentionConfigErr := loadSessionRetentionConfig(os.Getenv)
		if retentionConfigErr != nil {
			fail(fmt.Errorf("load J3b Gateway session retention config: %w", retentionConfigErr))
		}
		retentionEnabled = true
		retentionComponent = supervisor.Component{
			Name: "J3b session-retention-owner",
			Run: func(runCtx context.Context) error {
				return runSessionRetention(runCtx, retentionStore, retentionInterval, retentionLimit, func() { retentionRunning.Store(true) })
			},
		}
		enforcement, enforcementErr := modelcheckowner.NewBusinessEnforcementApplier(businessConnection.DB)
		if enforcementErr != nil {
			fail(fmt.Errorf("create J3b Gateway enforcement owner: %w", enforcementErr))
		}
		recovery, recoveryErr := modelcheckowner.NewBusinessRecoveryApplier(businessConnection.DB)
		if recoveryErr != nil {
			fail(fmt.Errorf("create J3b Gateway recovery owner: %w", recoveryErr))
		}
		quality, qualityErr := modelcheckowner.NewBusinessQualityManager(businessConnection.DB)
		if qualityErr != nil {
			fail(fmt.Errorf("create J3b Gateway quality manager: %w", qualityErr))
		}
		// 题库域装配（计划阶段 2/3）：业务库句柄与 BusinessQualityManager
		// 同源（PostgreSQL 单形态）。store 同时充当质量配置
		// 写入侧的 approved 存在性校验端口与运行时题目解析端口。审计 sink
		// （R7-A I-H4）：F4 operation-log producer 在本块之后的 system API
		// 装配段才存在，构造点只能传 nil；组合根就绪后经 SetAuditSink 两
		// 阶段补注真实 sink（见下方 composeSystemAPI 成功后的注入点），写
		// 操作审计自此恢复留痕，不再恒为 no-op。
		questionBankStore, questionBankErr := modelcheckquestionbank.NewStore(businessConnection.DB)
		if questionBankErr != nil {
			fail(fmt.Errorf("create J3b Gateway question bank store: %w", questionBankErr))
		}
		// 提交门禁测试执行器（检测题库提交门禁设计）：businessSource 在本块
		// 之前已构造（businessConnection.Source）。Dispatcher 取下方
		// HostDependencies 装配的检测 ProbeAdapter 同款组合（同 KeyModel gate
		// 与熔断 gate，独立实例同语义，Diagnostic 探针中性结算）；派发语义
		// 与检测探针链一致，套件侧由 suiteFor 携带 Capability 准入键，
		// dispatcher 为 nil 时 probe 才回退直连。
		// 模型检测探针出站安全（T164/D-192）：与 /v1 主链共用同一
		// UpstreamURLSecurity 配置。Dispatcher 在准入前校验目标（覆盖
		// 账户代理分支：代理 transport 校验的是代理主机而非目标），直连
		// 客户端再用同一 guard 作为拨号钩子钉住已校验地址。
		probeURLGuard := sharedupstreamhttp.NewDialGuard(runtimeCfg.UpstreamURLSecurity, nil, nil)
		probeTransport, probeTransportErr := sharedupstreamhttp.NewTransport("", sharedupstreamhttp.TransportOptions{DialGuard: probeURLGuard})
		if probeTransportErr != nil {
			fail(fmt.Errorf("create J3b Gateway probe transport: %w", probeTransportErr))
		}
		probeHTTPClient := &http.Client{Transport: probeTransport}
		questionTestRunner := modelcheckowner.NewQuestionTestRunner(businessSource.Resolver(), &gatewaydispatch.ProbeAdapter{Dispatcher: &gatewaydispatch.Dispatcher{Client: probeHTTPClient, KeyModel: keyModelGate, Circuit: probeCircuit, DialGuard: probeURLGuard}}, modelCheckTimeouts.Load)
		questionBankAdmin = modelcheckquestionbank.NewHTTPHandlers(questionBankStore, nil, time.Now, true, questionTestRunner)
		questionBankSelf = modelcheckquestionbank.NewHTTPHandlers(questionBankStore, nil, time.Now, false, questionTestRunner)
		quality.SetQuestionBankVerifier(questionBankStore)
		schedulerSource := &modelcheckowner.BusinessSchedulerSource{Business: businessConnection.DB, OwnerID: j3bConfig.InstanceID}
		if schedulerErr := schedulerSource.CheckContract(context.Background()); schedulerErr != nil {
			fail(fmt.Errorf("verify J3b Gateway scheduler contract: %w", schedulerErr))
		}
		tokenizer, tokenizerErr := modelcheckprobe.NewO200kTokenizer()
		if tokenizerErr != nil {
			fail(fmt.Errorf("create J3b Gateway tokenizer: %w", tokenizerErr))
		}
		modelLimits, modelLimitsErr := modelcheckowner.NewVersionedModelLimits(businessConnection.DB)
		if modelLimitsErr != nil {
			fail(fmt.Errorf("create J3b Gateway model-limit source: %w", modelLimitsErr))
		}
		healthStatHour, healthStatHourErr := modelcheckowner.LoadBusinessHealthStatHour(context.Background(), businessConnection.DB)
		if healthStatHourErr != nil {
			fail(fmt.Errorf("load J3b Gateway usage stats timezone: %w", healthStatHourErr))
		}
		// dev 自动登录接入 J3b 面（2026-10-01，BUG-0256）：与 authsys.
		// sessionMiddleware 的 developmentAutoLogin 同语义，仅对"完全无
		// 凭证"（ErrLoginRequired）回退 dev 身份；生产由 runtime.go 的
		// production fail-fast 门禁禁用，此处不重复门禁。OpenHost 默认面
		// 与下方 MountScoped 的管理/自助两面共用同一组 Authorize 变量。
		adminAuthorize := modelcheckowner.NewAdminAuthorize(authenticator)
		selfAuthorize := modelcheckowner.NewSelfAuthorize(authenticator)
		if runtimeCfg.DevAutoLoginUsername != "" {
			// 显式 OwnerGate（不用无 gate 的 legacy 形式）：dev 自动登录的
			// 账号查询与主面 system-accounts 走同一 handoff 证据链。
			devAutoLoginAccounts, devAutoLoginErr := authsys.NewAccountStore(businessConnection.DB, modelcheckauth.Postgres, time.Now, authsys.OwnerGate{
				Confirmed:   j3bConfig.BusinessHandoffConfirmed,
				SchemaReady: j3bConfig.SchemaReady,
			})
			if devAutoLoginErr != nil {
				fail(fmt.Errorf("create J3b Gateway dev auto-login account store: %w", devAutoLoginErr))
			}
			devAutoLoginSource := func(ctx context.Context) (modelcheckowner.DevAutoLoginAccount, bool) {
				summary, err := devAutoLoginAccounts.FindByUsername(ctx, runtimeCfg.DevAutoLoginUsername)
				if err != nil || summary.ID == "" || summary.Status != "active" {
					return modelcheckowner.DevAutoLoginAccount{}, false
				}
				return modelcheckowner.DevAutoLoginAccount{SystemAccountID: summary.ID, Role: summary.Role}, true
			}
			adminAuthorize = modelcheckowner.NewDevAutoLoginAuthorize(adminAuthorize, devAutoLoginSource, true)
			selfAuthorize = modelcheckowner.NewDevAutoLoginAuthorize(selfAuthorize, devAutoLoginSource, false)
		}
		j3bHost, hostErr := modelcheckowner.OpenHost(context.Background(), j3bConfig, modelcheckowner.HostDependencies{
			Resolve:           businessSource.Resolver(),
			ResolveComparison: businessSource.ComparisonResolver(),
			AccountOptions:    businessSource,
			Authorize:         adminAuthorize,
			Build:             businessSource.BuildRequest,
			BuildScoped:       businessSource.BuildScopedRequest,
			Dispatcher:        &gatewaydispatch.ProbeAdapter{Dispatcher: &gatewaydispatch.Dispatcher{Client: probeHTTPClient, KeyModel: keyModelGate, Circuit: probeCircuit, DialGuard: probeURLGuard}},
			TimeoutPolicy:     modelCheckTimeouts.Load,
			Enforcement:       enforcement,
			Quality:           quality,
			Tokenizer:         tokenizer,
			ModelLimits:       modelLimits,
			HealthStatHour:    healthStatHour,
			QuestionBankAdmin: questionBankAdmin,
			QuestionBankSelf:  questionBankSelf,
			QuestionBank:      questionBankStore,
			SchedulerFactory: func(store *modelcheckowner.Store, runtime *modelcheckowner.Runtime, projector *modelcheckowner.QualityProjector) (modelcheckowner.SchedulerSource, modelcheckowner.SchedulerExecutor) {
				source := schedulerSource
				source.Store = store
				// D5：lastRunScore 数据源是 J3b 库的 model_check_runs（与业务库
				// 不同源），在 J3b store 就绪处注入读取端口。
				quality.SetRunScoreReader(store)
				build := func(ctx context.Context, payload modelcheckowner.ScheduledPayload) (modelcheckowner.RunRequest, error) {
					trigger := "scheduled"
					if payload.EnforcementID != "" {
						trigger = "quality_recovery"
					}
					target, err := businessSource.Resolve(ctx, modelcheckowner.RunRequest{SystemAccountID: payload.SystemAccountID, TargetType: payload.TargetType, TargetID: payload.TargetID, Model: payload.Model, ConfigRevision: payload.ConfigRevision, DispatchRevision: payload.DispatchRevision, SourceConfigRevision: payload.SourceConfigRevision, SourceDispatchRevision: payload.SourceDispatchRevision, TriggerKind: trigger})
					if err != nil {
						return modelcheckowner.RunRequest{}, err
					}
					if target.ConfigRevision != payload.ConfigRevision {
						return modelcheckowner.RunRequest{}, errors.New("J3b scheduled account config revision is stale")
					}
					return modelcheckowner.RunRequest{TargetType: payload.TargetType, TargetID: payload.TargetID, Model: payload.Model, Profile: payload.Profile, SystemAccountID: payload.SystemAccountID, ActorSystemAccountID: payload.ActorSystemAccountID, ProviderCode: target.ProviderCode, Threshold: payload.Threshold, PenaltyAction: payload.PenaltyAction, ConfigRevision: payload.ConfigRevision, SourceConfigRevision: payload.SourceConfigRevision, SourceDispatchRevision: payload.SourceDispatchRevision, PolicyRevision: payload.PolicyRevision, ProbeSetVersion: payload.ProbeSetVersion, IdentityKey: payload.IdentityKey, DispatchRevision: payload.DispatchRevision}, nil
				}
				// 调度租约不再推导 run 总预算：执行期按 lease/3 续租，续租失败
				// 取消 run（scheduled/recovery 同语义）；LeaseRelease 是属主围栏
				// 释放端口，结算未落库（回写错误/panic）时尽力清租约，避免锁窗
				// 拖到自然到期。
				executor := &modelcheckowner.SchedulerExecutorMux{Runs: &modelcheckowner.SchedulerRunExecutor{Runtime: runtime, Build: build, Recovery: recovery.Complete, Scheduled: source.CompleteScheduled, FailedRuns: store, LeaseRelease: source, LeaseRenew: source}, Health: &modelcheckowner.HealthSyncRetryExecutor{Projector: projector}}
				return source, executor
			},
			// 计划立即执行（D3/D4）：受理快照 -> businessSource.Resolve（恢复类
			// 门禁对 schedule_now 放行被本计划处罚的账户）-> runtime 异步执行；
			// 处罚恢复复用 BusinessRecoveryApplier 的 CAS 语义。
			RunNowFactory: func(store *modelcheckowner.Store, runtime *modelcheckowner.Runtime, active *modelcheckactive.Registry) *modelcheckowner.ScheduleRunNowService {
				return &modelcheckowner.ScheduleRunNowService{
					Source:  schedulerSource,
					Store:   store,
					Runtime: runtime,
					Restore: recovery,
					Active:  active,
					Build: func(ctx context.Context, snapshot modelcheckowner.ScheduleRunNowSnapshot) (modelcheckowner.RunRequest, error) {
						target, err := businessSource.Resolve(ctx, modelcheckowner.RunRequest{SystemAccountID: snapshot.SystemAccountID, TargetType: "account", TargetID: snapshot.AccountID, Model: snapshot.Model, ConfigRevision: strconv.Itoa(snapshot.ConfigRevision), DispatchRevision: int64(snapshot.DispatchRevision), TriggerKind: modelcheckowner.TriggerKindScheduleNow})
						if err != nil {
							return modelcheckowner.RunRequest{}, err
						}
						if target.ConfigRevision != strconv.Itoa(snapshot.ConfigRevision) {
							return modelcheckowner.RunRequest{}, errors.New("J3b run-now account config revision is stale")
						}
						return modelcheckowner.RunRequest{SystemAccountID: snapshot.SystemAccountID, ActorSystemAccountID: snapshot.SystemAccountID, TargetType: "account", TargetID: snapshot.AccountID, Model: snapshot.Model, Profile: snapshot.Profile, ProviderCode: target.ProviderCode, ConfigRevision: target.ConfigRevision, DispatchRevision: target.DispatchRevision, SourceConfigRevision: target.SourceConfigRevision, SourceDispatchRevision: target.SourceDispatchRevision, SourceEndpointFamily: string(target.SourceEndpointFamily), UpstreamEndpointFamily: string(target.UpstreamEndpointFamily), UpstreamProtocol: string(target.UpstreamProtocol), UpstreamEndpointMode: target.UpstreamEndpointMode}, nil
					},
				}
			},
		})
		if hostErr != nil {
			if keyModelStore != nil {
				_ = keyModelStore.Close()
			}
			fail(fmt.Errorf("open J3b Gateway owner host: %w", hostErr))
		}
		if keyModelStore != nil {
			defer keyModelStore.Close()
		}
		// 验证码开关只读已加载的 runtimeCfg.CaptchaDisabled（loadRuntimeConfig
		// 内 strictEnvBool 统一解析），与管理面同判；此处不得再直接解析 env，
		// 否则两装配面对同一变量各自解析会产生布尔语法漂移（如 `1` 只在一面生效）。
		var captchaService modelcheckauth.CaptchaIssuer
		if !runtimeCfg.CaptchaDisabled {
			// DR-P15：J3b /auth 与主管理面共用 auth_captcha Redis 运行态，
			// 多实例下签发/校验可跨进程；状态存储故障由 handler 按 fail-closed
			// 回 500，与主面 BUG-0171 口径一致。
			sharedCaptcha, closeCaptcha, captchaErr := authsys.NewRedisCaptchaService(
				runtimeCfg.RedisURL,
				rediscfg.DomainNamespace(runtimeCfg.RedisNamespace, rediscfg.DomainAuthState),
				time.Now,
			)
			if captchaErr != nil {
				fail(fmt.Errorf("create J3b shared captcha service: %w", captchaErr))
			}
			captchaService = sharedCaptcha
			defer closeCaptcha()
		}
		// R7-A A-H1：J3b 登录守卫与主面共享 Redis 运行态驱动（主面 authDeps
		// 用 DomainAuthState 域，这里必须同域；根 namespace 会让两侧各自计数，
		// 同一凭据获得两份锁定预算）。此前 J3b 面惰性构造独立纯内存守卫：
		// 重启清零、无 fail-closed 臂、反代后全员共享代理 IP 桶。注入后
		// 失败计数/锁定预算与主面同库共享，Check/Failed 携带错误的
		// fail-closed 语义随之生效（状态存储故障回 500 而非读作未锁定）。
		j3bSharedLoginGuard, j3bSharedLoginGuardClose, j3bGuardErr := authsys.NewRedisLoginGuard(runtimeCfg.RedisURL, rediscfg.DomainNamespace(runtimeCfg.RedisNamespace, rediscfg.DomainAuthState), time.Now)
		if j3bGuardErr != nil {
			fail(fmt.Errorf("create J3b shared login guard: %w", j3bGuardErr))
		}
		defer j3bSharedLoginGuardClose()
		// R7-A A-H1/A-H3/A-H8：J3b /auth/ 面单例构造——两次挂载（3307 兼容
		// 别名与主端口根 mux）共享同一 handler 实例，即共享同一守卫实例与
		// 预算、同一 cookie 属性与 clientIP 契约；此前闭包内两次构造会产生
		// 两个独立内存守卫（双预算）。守卫/cookie/trustProxy 均与主面同源：
		// SharedGuard 复用主面 Redis 运行态，CookieSecure 取 cfg.CookieSecure，
		// TrustProxyCount 复用 trustProxyCount(cfg.TrustProxy) 转换。
		j3bAuthHandler := &modelcheckauth.HTTPHandler{
			Auth:                       authenticator,
			Captcha:                    captchaService,
			TemporaryAccessIPAllowlist: runtimeCfg.TemporaryAccessIPAllowlist,
			SharedGuard:                j3bSharedLoginGuard,
			CookieSecure:               runtimeCfg.CookieSecure,
			TrustProxyCount:            trustProxyCount(runtimeCfg.TrustProxy),
		}
		j3bManagementMount = func(mux *http.ServeMux) {
			mux.Handle("/auth/", http.StripPrefix("/auth", j3bAuthHandler))
			if err := j3bHost.MountScoped(mux, "/__aisys__/api/model-checks/", adminAuthorize, true); err != nil {
				fail(fmt.Errorf("mount J3b Gateway administrator routes: %w", err))
			}
			if err := j3bHost.MountScoped(mux, "/__aisys__/api/my-model-checks/", selfAuthorize, false); err != nil {
				fail(fmt.Errorf("mount J3b Gateway self routes: %w", err))
			}
			if err := j3bHost.Mount(mux, "/model-checks/"); err != nil {
				fail(fmt.Errorf("mount J3b Gateway management routes: %w", err))
			}
		}
		managementMux := http.NewServeMux()
		j3bManagementMount(managementMux)
		managementAddress := envOrDefault("JUHE_AI_J3B_MANAGEMENT_LISTEN_ADDRESS", "127.0.0.1:3307")
		var listenErr error
		j3bManagementListener, listenErr = net.Listen("tcp", managementAddress)
		if listenErr != nil {
			// 2026-09-21 起管理面同权挂主端口，本 listener 降级为兼容别名：
			// 端口被占（同机第二实例/残留进程）只告警不阻断启动——主端口仍
			// 完整服务模型检测管理面，能力无缺失，多实例同机零配置。
			logger.Warn("J3b management alias endpoint unavailable; model-checks management is served on the main listener", "address", managementAddress, "error", listenErr.Error())
			j3bManagementListener = nil
		}
		if j3bManagementListener != nil {
			defer j3bManagementListener.Close()
			// 注意：该 server 先于 gatewayusage.SetAuditCapturedDroppedTotal 注入
			// （main 下方）启动，但其 mux 只挂 /auth/ 与 model-checks 族，不含
			// /__aisys__/metrics——若未来把 metrics 挂上该 mux，注入顺序即成为
			// 真竞争，必须把注入移到本 Serve 之前。
			j3bManagementServer = &http.Server{
				Handler:           managementMux,
				ReadHeaderTimeout: 5 * time.Second,
				// 管理别名只承载 /auth 与 model-checks 族的小 JSON 请求；
				// 5 分钟覆盖慢客户端，同时给请求体读取一个硬上限（2026-11-06
				// 安全基线，防慢速 body 占连）。
				ReadTimeout: 5 * time.Minute,
			}
			j3bManagementServeErr = make(chan error, 1)
			go func() { j3bManagementServeErr <- j3bManagementServer.Serve(j3bManagementListener) }()
		}
		j3bHostComponent = j3bHost.Component()
	}
	postgresPools := pgpool.NewRegistry()
	// 连接池生命周期观测：与 jobs 侧同一 sqlpool observer 契约，事件字段已
	// 脱敏（不含 URL/userinfo），Debug 级透传；进程 logger 为 nil 时回落
	// slog.Default()。
	pgpoolObserverLogger := logger
	if pgpoolObserverLogger == nil {
		pgpoolObserverLogger = slog.Default()
	}
	postgresPools.SetObserver(func(event pgpool.PoolEvent) {
		pgpoolObserverLogger.Debug("gateway_pgpool_event",
			"event", event.Kind,
			"role", event.Role,
			"maxOpen", event.MaxOpen,
			"maxIdle", event.MaxIdle,
			"refs", event.Refs,
			"open", event.DBStats.OpenConnections,
			"inUse", event.DBStats.InUse,
			"idle", event.DBStats.Idle,
			"waitCount", event.DBStats.WaitCount,
			"waitDurationMs", event.DBStats.WaitDuration.Milliseconds(),
		)
	})
	defer func() {
		if err := postgresPools.Close(); err != nil {
			pgpoolObserverLogger.Error("gateway postgres 连接池关闭失败", "event", "gateway_pgpool_close_failed", "component", "gateway_pgpool", "error", err)
		}
	}()
	auditConfig, err := auditlog.LoadConfig(os.Getenv)
	if err != nil {
		fail(fmt.Errorf("load F3 audit-log config: %w", err))
	}
	// 多副本：写入 lease 每实例独立；retention 使用独立的全局 lease 键，
	// 由 F3 audit-log-owner 组件单独获取（与旧二进制的单 owner 键相同，
	// 滚动升级期间不会与新实例同时跑 retention）。
	auditConfig.LeaseKey = auditlog.LeaseKeyForInstance(auditConfig.InstanceID)
	auditConfig.PostgresPool, err = postgresPools.Acquire(auditConfig.PostgresURL, "gateway-store", auditConfig.PostgresMaxOpenConns, auditConfig.PostgresMaxIdleConns)
	if err != nil {
		fail(fmt.Errorf("open shared F3 PostgreSQL pool: %w", err))
	}
	auditStore, err := auditlog.OpenStore(auditConfig)
	if err != nil {
		fail(fmt.Errorf("open F3 audit-log store: %w", err))
	}
	defer auditStore.Close()
	if err := auditStore.EnsureSchema(context.Background()); err != nil {
		fail(fmt.Errorf("initialize F3 audit-log schema: %w", err))
	}
	// retention 使用独立的 store 句柄和全局 lease 键，避免与 producer 的
	// 每实例写入 lease 混用；首次滚动时它仍会等待旧二进制释放旧键。
	auditRetentionConfig := auditConfig
	auditRetentionConfig.LeaseKey = auditlog.DefaultLeaseKey
	auditRetentionConfig.PostgresPool, err = postgresPools.Acquire(auditConfig.PostgresURL, "gateway-store", auditConfig.PostgresMaxOpenConns, auditConfig.PostgresMaxIdleConns)
	if err != nil {
		fail(fmt.Errorf("open F3 retention PostgreSQL pool: %w", err))
	}
	auditRetentionStore, err := auditlog.OpenStore(auditRetentionConfig)
	if err != nil {
		fail(fmt.Errorf("open F3 audit-log retention store: %w", err))
	}
	defer auditRetentionStore.Close()
	// The F3 write lease below is the per-instance producer lease (chain
	// dispatch, compose.go); the resident owner (retention) holds a separate
	// lease under the default global key, so the two keepers are independent
	// and neither fences the other out. The writer keeper is watched by the
	// F3 audit-writer-lease-reviver component: after lease loss it retries
	// Revive(ctx) until the fence rotates, and the producer resumes because
	// it reads Lease() per record. 去跨进程战役第四刀：loopback F3 input
	// server 删除，producer 是唯一的链审计写入口。
	// ownerLeaseAcquireWait 在 F3/F4 两个启动获取点之前解析一次、共用同一
	// 等待值；解析失败在此 fail 一次。默认 0 时两个获取点与既有 fail-fast
	// 契约完全一致。
	ownerLeaseAcquireWait, waitErr := loadOwnerLeaseAcquireWait(os.Getenv)
	if waitErr != nil {
		fail(waitErr)
	}
	auditLease, ok, keeperErr := startLeaseKeeperWithWait(logger, "F3 audit", ownerLeaseAcquireWait, func() (*auditlog.LeaseKeeper, bool, error) {
		return auditlog.StartLeaseKeeper(context.Background(), auditStore, auditConfig.InstanceID, auditConfig.OwnerLease, logger)
	})
	if keeperErr != nil {
		fail(fmt.Errorf("acquire F3 audit owner lease: %w", keeperErr))
	}
	if !ok {
		fail(errors.New("F3 audit owner lease held by another owner process"))
	}
	// Registered ahead of auditStore.Close so the LIFO defer order releases
	// the lease first and closes the store handle last.
	defer auditLease.Close()
	// DD3-F3：启动期失败出口 fail 经 os.Exit 跳过本 defer 链；租约获取成功
	// 即注册进启动期释放钩子，fail 在 exit 前尽力释放（幂等 Close）。
	startupLeaseRelease = auditLease.Close
	// The F3 producer is the process-wide chain audit sink; it writes under
	// the per-instance lease above and only extends it per record (the
	// audit-writer-lease-reviver component restores this keeper after loss).
	auditProducer := auditlog.NewProducer(auditStore, auditLease, auditConfig, producerLogger{})
	// Queue-saturation drops become a Prometheus gauge seam (before Serve, so
	// the write happens before any scrape goroutine reads it).
	gatewayusage.SetAuditCapturedDroppedTotal(auditProducer.DroppedTotal)
	// T351 写租约指标面（F3 audit 流）：keeper 计数观察者 + 抓取时 gauge 的
	// keeper 状态访问器。F3 写 keeper 恒装配（producer 门禁），audit 流序列
	// 恒存在；Server 启动前注入，先于任何 scrape。
	auditLease.SetMetricsObserver(gatewayusage.NewLogWriterLeaseMetrics("audit"))
	gatewayusage.SetLogWriterLeaseProbe("audit", auditLease.LeaseHeld, auditLease.LastLeaseRenewSuccess)
	// 复活计数观察者在此构造（早于复活组件首次 Run）：revives 零值序列随
	// 装配即出现，与本面「启动即暴露」的口径一致。
	auditLeaseReviveMetrics := gatewayusage.LogWriterLeaseReviveMetrics("audit")
	// W14 队列可观测面：深度/字节驻留 gauge + 单条持久化时延直方图（生产者经
	// 观察者回调上报，result ∈ ok|error|panic）。
	gatewayusage.SetAuditLogQueueGauges(auditProducer.QueueDepth, auditProducer.QueueBytes)
	auditProducer.SetPersistDurationObserver(func(result string, durationMS int64) {
		gatewayusage.RecordAuditLogPersistDuration(result, float64(durationMS)/1000)
	})
	var operationStore operationlog.Store
	var operationRetentionStore operationlog.Store
	if operationConfig.Enabled {
		operationConfig.PostgresPool, err = postgresPools.Acquire(operationConfig.PostgresURL, "gateway-store", operationConfig.PostgresMaxOpenConns, operationConfig.PostgresMaxIdleConns)
		if err != nil {
			fail(fmt.Errorf("open shared F4 PostgreSQL pool: %w", err))
		}
		operationStore, err = operationlog.OpenStore(operationConfig)
		if err != nil {
			fail(fmt.Errorf("open F4 operation-log store: %w", err))
		}
		defer operationStore.Close()
		if err := operationStore.EnsureSchema(context.Background()); err != nil {
			fail(fmt.Errorf("initialize F4 operation-log schema: %w", err))
		}
		// retention 使用独立的全局 lease 键，避免与 producer 的每实例写入
		// lease 混用；滚动升级时仍与旧二进制的单 owner 键互斥。
		operationRetentionConfig := operationConfig
		operationRetentionConfig.LeaseKey = operationlog.DefaultLeaseKey
		operationRetentionConfig.PostgresPool, err = postgresPools.Acquire(operationConfig.PostgresURL, "gateway-store", operationConfig.PostgresMaxOpenConns, operationConfig.PostgresMaxIdleConns)
		if err != nil {
			fail(fmt.Errorf("open F4 retention PostgreSQL pool: %w", err))
		}
		operationRetentionStore, err = operationlog.OpenStore(operationRetentionConfig)
		if err != nil {
			fail(fmt.Errorf("open F4 operation-log retention store: %w", err))
		}
		defer operationRetentionStore.Close()
	}

	var auditRunning atomic.Bool
	var operationRunning atomic.Bool
	var j3bRunning atomic.Bool
	// The F4 write lease below is the per-instance producer lease
	// (management-plane writes, compose.go); the resident owner (retention)
	// holds a separate lease under the default global key, so the two
	// keepers are independent and neither fences the other out. The writer
	// keeper is watched by the F4 operation-log-writer-lease-reviver
	// component, which retries Revive(ctx) until the fence rotates.
	// 去跨进程战役第四刀：loopback F4 input server 删除，producer 是本进程
	// 唯一写入方。
	var operationLease *operationlog.LeaseKeeper
	var operationLeaseReviveMetrics func(result string)
	if runtimeCfg.SystemAPIEnabled && operationConfig.Enabled {
		keeper, ok, keeperErr := startLeaseKeeperWithWait(logger, "F4 operation log", ownerLeaseAcquireWait, func() (*operationlog.LeaseKeeper, bool, error) {
			return operationlog.StartLeaseKeeper(context.Background(), operationStore, operationConfig.InstanceID, operationConfig.OwnerLease, logger)
		})
		if keeperErr != nil {
			fail(fmt.Errorf("acquire F4 operation-log owner lease: %w", keeperErr))
		}
		if !ok {
			fail(errors.New("F4 operation log owner lease held by another owner process"))
		}
		operationLease = keeper
		// T351 写租约指标面（F4 operation 流）：与 F3 同构，但仅在 keeper
		// 装配（SystemAPIEnabled && operationConfig.Enabled）时注入；F4 关闭
		// 态 operation 流序列整体缺席，不造零值假序列。
		operationLease.SetMetricsObserver(gatewayusage.NewLogWriterLeaseMetrics("operation"))
		gatewayusage.SetLogWriterLeaseProbe("operation", operationLease.LeaseHeld, operationLease.LastLeaseRenewSuccess)
		// 与 F3 同构：复活计数观察者随 keeper 装配构造，早于复活组件首次 Run。
		operationLeaseReviveMetrics = gatewayusage.LogWriterLeaseReviveMetrics("operation")
		// DD-RC-A2：运行期失败出口 failRuntime 经 os.Exit 跳过下方 defer（含
		// lease 释放），继任进程需等 lease TTL 才能接管；把 Close 注入为排空
		// 后的尽力释放钩子。Close 幂等（closed 守卫 + closeOnce），与正常停机
		// 路径（F4 组件 Close 与本 defer）重复调用安全。
		runtimeLeaseRelease = operationLease.Close
		// DD3-F3：F4 租约并入启动期释放钩子（LIFO：先 F4 后 F3，与 defer 链
		// 逆序一致）；两个 keeper 在此均已获取成功、非 nil。
		startupLeaseRelease = func() {
			operationLease.Close()
			auditLease.Close()
		}
		// Registered ahead of composed.Shutdown so the LIFO defer order
		// drains the producer first and releases the lease last.
		defer operationLease.Close()
	}
	if j3bHostComponent.Run != nil {
		baseJ3bComponent := j3bHostComponent
		j3bHostComponent = supervisor.Component{
			Name: baseJ3bComponent.Name,
			Run: func(runCtx context.Context) error {
				j3bRunning.Store(true)
				defer j3bRunning.Store(false)
				return baseJ3bComponent.Run(runCtx)
			},
			Close: baseJ3bComponent.Close,
		}
	}
	components := []supervisor.Component{
		{
			// F3 resident owner (去跨进程战役第四刀)：loopback input server
			// 删除后组件只承载 retention 节拍；owner lease 续租循环迁移到
			// 共享的 auditlog.LeaseKeeper（原 RunInputServer 节拍不变：
			// OwnerLease/3、最低 1s），retention 节拍与失败语义不变。
			Name: "F3 audit-log-owner",
			Run: func(runCtx context.Context) error {
				auditRunning.Store(true)
				defer auditRunning.Store(false)
				// 写入 lease 每实例独立；retention 使用全局 lease 单活。
				return runRetentionOwnerWithLease(runCtx, "F3 audit-log", logger,
					func(startCtx context.Context) (*auditlog.LeaseKeeper, bool, error) {
						return auditlog.StartLeaseKeeper(startCtx, auditRetentionStore,
							auditConfig.InstanceID, auditConfig.OwnerLease, logger)
					},
					func(ownerCtx context.Context, keeper *auditlog.LeaseKeeper) error {
						return auditlog.RunOwner(ownerCtx, auditRetentionStore, keeper, auditConfig, logger)
					},
					func(keeper *auditlog.LeaseKeeper) { keeper.Close() })
			},
			// DD3-F1：Close 必须先释放共享 F3 lease 再关 store（f3OwnerClose，
			// 与 F4 组件 Close 内联实现同构）——store.Close 释放共享
			// "gateway-store" 池引用，refs 归零即物理关池，之后租约释放必失败
			// （仅 Warn），继任进程只能等 TTL 过期接管。
			Close: f3OwnerClose(auditLease.Close, auditStore),
		},
		{
			// T203 写租约复活组件：auditLease 是 producer 使用的每实例写
			// keeper，租约丢失后 producer 门禁停摆；本组件按固定周期重试
			// Revive 直到复活，fence 递增后 producer 逐条直读 Lease() 自动
			// 恢复写放行。keeper 生命周期归上方 f3OwnerClose 与 main defer
			// 链，本组件无自有释放动作。
			Name: "F3 audit-writer-lease-reviver",
			Run: func(runCtx context.Context) error {
				return runWriterLeaseReviver(runCtx, auditLease, 0, logger, auditLeaseReviveMetrics)
			},
		},
	}
	if j3bHostComponent.Run != nil {
		components = append(components, j3bHostComponent)
	}
	if retentionEnabled {
		baseRetentionComponent := retentionComponent
		retentionComponent = supervisor.Component{
			Name: baseRetentionComponent.Name,
			Run: func(runCtx context.Context) error {
				defer retentionRunning.Store(false)
				return baseRetentionComponent.Run(runCtx)
			},
			Close: baseRetentionComponent.Close,
		}
		components = append(components, retentionComponent)
	}
	if circuitRuntimeEnabled {
		components = append(components, circuitRuntimeComponent)
	}
	if operationConfig.Enabled {
		components = append(components, supervisor.Component{
			// F4 resident owner (去跨进程战役第四刀)：loopback input server
			// 删除后组件只承载 retention 节拍（原 RunInputServerSharedLease
			// select 循环中的 retention ticker 迁移到 operationlog.RunOwner，
			// 节拍/失败语义不变）；进程内 producer 是本进程唯一写入方。
			Name: "F4 operation-log-owner",
			Run: func(runCtx context.Context) error {
				operationRunning.Store(true)
				defer operationRunning.Store(false)
				// 写入 lease 每实例独立；retention 使用全局 lease 单活，
				// 未抢到的实例只等待重试，不阻止启动。
				return runRetentionOwnerWithLease(runCtx, "F4 operation-log", logger,
					func(startCtx context.Context) (*operationlog.LeaseKeeper, bool, error) {
						return operationlog.StartLeaseKeeper(startCtx, operationRetentionStore,
							operationConfig.InstanceID, operationConfig.OwnerLease, logger)
					},
					func(ownerCtx context.Context, keeper *operationlog.LeaseKeeper) error {
						return operationlog.RunOwner(ownerCtx, operationRetentionStore, keeper, operationConfig, logger)
					},
					func(keeper *operationlog.LeaseKeeper) { keeper.Close() })
			},
			Close: func() error {
				// Release the shared lease while the store handle is still
				// open so a successor process can take over immediately.
				if operationLease != nil {
					operationLease.Close()
				}
				return operationStore.Close()
			},
		})
		if operationLease != nil {
			// T203 写租约复活组件：与 operationLease 的创建条件严格同界
			// （上方租约获取分支 = SystemAPIEnabled && operationConfig.Enabled）；
			// operationLease 为 nil（system API 未启用）时整体跳过。keeper
			// 生命周期归上方 F4 组件 Close 与 main defer 链，本组件无自有
			// 释放动作。
			components = append(components, supervisor.Component{
				Name: "F4 operation-log-writer-lease-reviver",
				Run: func(runCtx context.Context) error {
					return runWriterLeaseReviver(runCtx, operationLease, 0, logger, operationLeaseReviveMetrics)
				},
			})
		}
	}

	// Owner readiness is wired once here and shared by the loopback /health
	// listener and the main-port GET /__aisys__/health route (compose.go), so
	// every probe face reports identical owner facts.
	ownerHealth := &gatewayOwnerHealth{
		ownerMode:             ownerMode,
		auditRunning:          &auditRunning,
		operationEnabled:      operationConfig.Enabled,
		operationRunning:      &operationRunning,
		j3bWired:              j3bHostComponent.Run != nil,
		j3bRunning:            &j3bRunning,
		retentionEnabled:      retentionEnabled,
		retentionRunning:      &retentionRunning,
		circuitRuntimeEnabled: circuitRuntimeEnabled,
		circuitRuntimeRunning: &circuitRuntimeRunning,
	}

	listener, err := listenLoopback(*healthAddress)
	if err != nil {
		fail(fmt.Errorf("listen gateway health endpoint %q: %w", *healthAddress, err))
	}
	defer listener.Close()

	// G20 system-api composition root: opens the business-owned stores and
	// mounts every ready route family on the kernel. The composition shares
	// this process' lifetime; its HTTP listener binds the Node-compatible
	// JUHE_AI_HOST:JUHE_AI_PORT entry (main HTTP entry of the flip).
	var composed *composition
	var mainListener net.Listener
	var mainServer *http.Server
	var mainServeErr chan error
	// 主端点在途连接计数（T355）：预算用尽的 WARN 事件据此报告仍在途的连接
	// 数；未启用 system-api 时保持 nil。
	var mainActiveConns *activeConnCounter
	if runtimeCfg.SystemAPIEnabled {
		// X04: the F3 audit config backs the audit-logs read face (dataset
		// handle pool, hot-search and payload-blob roots); the in-process
		// producer built above is the chain audit write face.
		composed, err = composeSystemAPI(runtimeCfg, postgresPools, operationStore, operationLease, auditProducer, auditConfig, ownerHealth)
		if err != nil {
			fail(fmt.Errorf("compose gateway system api: %w", err))
		}
		defer composed.Shutdown()
		// 模型检测统一超时策略：settings store 只由组合根持有，此处先读取一次
		// 验证启动配置，再把 store 绑定给 holder；之后每个 run 的 Load 都重新
		// 投影 settings（复用 store 既有缓存），管理面 PATCH 对下一次 run 生效。
		// 读取失败保留原始错误并终止启动；scheduler supervisor 在本块之后启动，
		// 因此晚于本注入点，运行期不会看到未绑定策略。
		timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 5*time.Second)
		if _, timeoutErr := readModelCheckTimeoutPolicy(timeoutCtx, composed.settingsStore); timeoutErr != nil {
			cancelTimeout()
			fail(fmt.Errorf("read J3b model check timeout policy: %w", timeoutErr))
		}
		cancelTimeout()
		if attachErr := modelCheckTimeouts.Attach(composed.settingsStore); attachErr != nil {
			fail(fmt.Errorf("initialize J3b model check timeout policy: %w", attachErr))
		}
		// T351 F4 持久化失败计数：producer 三个失败臂（续租失败丢弃、Persist
		// 写失败、panic 隔离）打点进 log_writer_persist_failures_total，观察
		// 者构造即预创建 operation 流零值序列。先于下方任何 sink 注入完成
		// （sink 是写入到达 producer、worker 启动的前提），persistFailure 字段
		// 只在启动期单线程写入。
		composed.producer.SetPersistFailureObserver(gatewayusage.OperationLogPersistFailureObserver())
		// R7-A I-H4：题库写操作审计 sink 两阶段注入。handlers 在 J3b owner
		// 块先于 F4 producer 构造（构造点 nil 降级 no-op），组合根就绪后把
		// 进程内 producer sink 补注给管理面/自助面两实例；提交/更新/审核/
		// 删除/测试写操作自此恢复操作日志留痕（3307 兼容别名与主端口根 mux
		// 共享同一 handler 指针，注入对两次挂载同时生效）。
		//
		// 注入必然晚于 J3b 管理 listener 的 Serve（sink 依赖 composeSystemAPI），
		// 因此启动窗口内到达的写操作会与 SetAuditSink 并发：handlers 内部用
		// RWMutex 保护 sink 读写（数据竞态已消除），窗口内读到 nil 的写操作按
		// 既有 no-op 契约不留审计——这是已知的启动期降级，不是数据竞争。
		questionBankAdmin.SetAuditSink(composed.authDeps.Sink)
		questionBankSelf.SetAuditSink(composed.authDeps.Sink)
		// DD-G2：运行期失败出口（failRuntime）经 runtimeDrain 复用同一排空
		// 链，并在排空后尽力释放 F4 operation lease（runtimeLeaseRelease，见
		// 上方 F4 组合块）再 exit——错误路径不经过 main 的 defer 链，F3/F4
		// store 不显式关闭（连接池随进程退出释放，跨进程接管语义只由租约承
		// 载）；正常路径由 defer 链逆序执行全部释放（composed.Shutdown → F4
		// lease/store → F3 store）。两条路径在单进程生命周期内互斥，排空与
		// 释放都不会重复执行。
		runtimeDrain = composed.Shutdown
		// 2026-10-02 日志与审计设置：审计日志手动清理 API 挂到系统 API kernel
		// （POST /__aisys__/api/audit-logs/cleanup，仅管理员 + 防重放 + 操作
		// 日志）。与后台 retention 共用同一 store、共享 keeper lease 与生效值
		// 合成（DB 行 → env 固化值）；业务设置 reader 进程生命周期持有（只读
		// 单句柄，停机随进程释放，Serve 之前完成注册）。
		(&auditlog.Deps{
			Store:    auditStore,
			Lease:    auditLease,
			Config:   auditConfig,
			Settings: auditlog.NewBusinessSettingsReader(auditConfig),
			Auth:     composed.authDeps,
			Sink:     composed.authDeps.Sink,
		}).Mount(composed.kernel, composed.authDeps)
		// F4 队列丢弃计数出口（F3 同款 seam，main.go 上方）：producer 在组合
		// 根内构造，这里在 Server 启动前注入访问器，先于任何 scrape 读取。
		gatewayusage.SetOperationLogDroppedTotal(composed.producer.DroppedTotal)
		// 主业务池 DBStats 进 Prometheus（2026-10-16：六序列无标签，四 gauge +
		// 两累计 counter）。F3/F4 同款 seam：Server 启动前注入，先于任何
		// scrape 读取。2026-10-24 存储形态收口：业务句柄恒为共享池对象，
		// 注入无条件执行（原 pgDialect 恒真条件去除）。
		gatewayusage.SetDBPoolStats(func() sql.DBStats { return composed.db.Stats() })
		// T6d gateway-side consumption: re-project the runtime rows and quota
		// scope bindings the jobs expiry sweep cannot touch (jobregistry
		// GoBinding freeze). Best-effort compensator: failures never stop the
		// owner, so the component is not health-gated.
		if composed.AuthzStore != nil {
			components = append(components, newAuthzExpiryRuntimeSyncComponent(composed.AuthzStore))
			// TTL 到期与来源修订对账同属 gateway authz 状态机，不能由 jobs
			// 跨 module 调用；best-effort，单轮失败不拖垮 owner。
			components = append(components, newAuthzGovernanceSweepComponent(composed.AuthzStore))
		}
		mainListener, err = net.Listen("tcp", fmt.Sprintf("%s:%d", runtimeCfg.Host, runtimeCfg.Port))
		if err != nil {
			fail(fmt.Errorf("listen gateway system api endpoint %s:%d: %w", runtimeCfg.Host, runtimeCfg.Port, err))
		}
		defer mainListener.Close()
		// The CORS middleware guards the management surface on the main
		// JUHE_AI_HOST:JUHE_AI_PORT listener. This is a deliberate Go-side
		// hardening addition (the archived Node chain defined the origin
		// contract but never mounted CORS; see kernel.CORSMiddleware and the
		// from-scratch review report §7-D12). Requests without an Origin
		// header and the whole /v1 gateway chain stay byte-for-byte unchanged;
		// the middleware itself never rejects a request.
		// 2026-09-21 起模型检测管理面同权挂上主端口（/auth/、/model-checks/、
		// /__aisys__/api/{,my-}model-checks/ 四族前缀在根 mux 命中更长模式，
		// 优先于 "/" 的 kernel 分发）：handler、authorize 与 3307 兼容别名
		// 完全同份同语义，不经 CORS/kernel api 中间件；多实例同机不再需要
		// 任何端口配置。
		mainHandler := kernel.CORSMiddleware(runtimeCfg.corsPolicy(), corsSurfacePrefixes...)(composed.Kernel)
		if j3bManagementMount != nil {
			rootMux := http.NewServeMux()
			j3bManagementMount(rootMux)
			rootMux.Handle("/", mainHandler)
			mainHandler = rootMux
		}
		// 大请求体路由在监听最外层延长读 deadline（/v1/files 512MiB、
		// 图片/音频 64MiB 车道），必须在全部 writer 包装之前执行。
		mainHandler = withLargeUploadReadTimeout(mainHandler)
		mainActiveConns = &activeConnCounter{}
		mainServer = &http.Server{
			Handler:           mainHandler,
			ReadHeaderTimeout: 30 * time.Second,
			// 请求体读取硬上限（2026-11-06 安全基线）：头部慢速攻击已由
			// ReadHeaderTimeout 覆盖，此处的 10 分钟约束的是常规请求的
			// body 慢速占连。/v1/files（512MiB）与 64MiB 图片/音频车道由
			// withLargeUploadReadTimeout 在监听最外层单独延长到 60/30 分钟，
			// 避免按带宽下限截断契约允许的大文件。SSE 响应不受 ReadTimeout
			// 影响，realtime WS 在 hijack 后由桥接层覆盖为会话 idle deadline。
			ReadTimeout: 10 * time.Minute,
			// T355：标准库公开连接状态钩子，按连接去重统计在途连接数，仅供
			// 停机排空预算用尽的 WARN 事件报告，不碰请求路径。
			ConnState: mainActiveConns.setState,
		}
		mainServeErr = make(chan error, 1)
		go func() { mainServeErr <- mainServer.Serve(mainListener) }()
		// Node server.ts:181 启动序列：网关 API Key 校验缓存 fire-and-forget
		// 预热（失败仅告警），compose_prewarm.go 承载。链条关闭时缓存未装配，
		// 无预热面。
		if composed.chainServices != nil {
			startGatewayAPIKeyCachePrewarm(composed.chainServices.Cache, logger)
		}
		logger.Info("gateway system api composed",
			"address", mainListener.Addr().String(),
			"chainEnabled", runtimeCfg.ChainEnabled,
		)
	}

	// W4-B（BUG-0175）D-135：内部网关注册表启动接线（Node
	// startInternalGatewayRegistryWhenReady，server.ts:561-563——dbService 就绪
	// 且 HTTP 监听后启动；此处 mainServer 已开始 Serve，supervisor 组件在
	// health/supervisor 生命周期内发布心跳，ctx 结束时注销 boot id）。
	// 2026-10-24 存储形态收口：原 `RuntimeMode=="performance" &&
	// RuntimeStateDriver=="redis"` 判据随双模式删除无条件化（PostgreSQL +
	// Redis 是唯一形态）。ReaderEnabled 是 performance 控制
	// 面（control/control-replica db-service）的读侧开关——Go 网关进程没有
	// 对等的内部源点消费面，保持 false（ListEndpoints 返回空集）。
	if runtimeCfg.SystemAPIEnabled {
		// NewRegistry 的三个错误判据（RedisURL 空、Secret 空、redis.ParseURL）
		// 均已被先行排除：同一 RedisStateURL 已在 compose 的 NewRedisLoginGuard
		// 内急切解析，Secret 已被 compose 的 apikeys.NewStore 空秘钥守卫拒绝
		// （w2 登记，纯重复判据）。
		registry, _ := gatewayruntimecache.NewRegistry(gatewayruntimecache.RegistryConfig{
			RedisURL:         runtimeCfg.RedisURL,
			Namespace:        runtimeCfg.RedisNamespace,
			Secret:           runtimeCfg.Secret,
			InstanceID:       newCompositionID("gateway"),
			Port:             runtimeCfg.Port,
			PublisherEnabled: true,
			ReaderEnabled:    false,
		})
		// 2026-09-28 日志治理：publish/unregister 失败告警经进程 logger（30s
		// 节流），Start 前注入。
		registry.SetLogger(logger)
		components = append(components, supervisor.Component{
			Name: "Internal gateway registry",
			Run: func(componentCtx context.Context) error {
				registry.Start()
				<-componentCtx.Done()
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer stopCancel()
				return registry.Stop(stopCtx)
			},
			Close: registry.Close,
		})
	}

	healthHandler := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/health" {
			http.NotFound(response, request)
			return
		}
		status, payload := ownerHealth.readiness()
		response.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			response.WriteHeader(status)
		}
		_ = json.NewEncoder(response).Encode(payload)
	})
	healthServer := &http.Server{
		Handler:           newHealthServerHandler(healthHandler),
		ReadHeaderTimeout: 5 * time.Second,
		// 健康监听只接受 GET /health 与只读诊断端点；30s 覆盖探测并限制
		// body 慢速占连（2026-11-06 安全基线）。
		ReadTimeout: 30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- healthServer.Serve(listener) }()
	logger.Info("juhe-ai-gateway started", "healthAddress", listener.Addr().String(), "f4Enabled", operationConfig.Enabled)
	// DD-G1 停机顺序：supervisor 在全部组件 Run 退出后按注册逆序执行 Close。
	// 把 HTTP 排空注册为最后一个组件，其 Close 最先执行——mainServer /
	// j3bManagement / health 三个监听先完成有界排空（在途请求在此窗口内正常
	// 写审计与操作日志），之后 F4 operationLease/operationStore 与 F3
	// auditStore 才在后续逆序 Close 中释放，共享 "gateway-store" 池在排空
	// 窗口内保持打开（架构总览「正常退出先有限排空活动捕获和审计投递」）。
	components = appendHTTPDrainLast(components, func() error {
		if err := shutdownGatewayHTTPServers(gatewayHTTPServers{
			mainServer:            mainServer,
			mainServeErr:          mainServeErr,
			mainActiveConns:       mainActiveConns,
			j3bManagementServer:   j3bManagementServer,
			j3bManagementServeErr: j3bManagementServeErr,
			healthServer:          healthServer,
			healthServeErr:        serveErr,
		}); err != nil {
			// 仅 Serve 异常退出 / 监听器关闭失败（非预算用尽错误）与 health
			// 端点 Shutdown 任何错误（含其预算用尽）走 failRuntime：先有界
			// 排空 composed（recorder/deliverer）、随后尽力释放 F4 operation
			// lease，再 exit(1)（DD-RC-A2）。主端点与 J3b 端点的排空预算用尽
			// 已在 shutdownGatewayHTTPServers 内降为 WARN 并继续有序关闭
			// （T355），不进入本分支；health 端点的同口径降级另见待办 T363。
			failRuntime(err)
		}
		return nil
	})
	// supervisor.Run 的错误出口仅剩空组件表与"组件定义不完整"预检（组件运行
	// 错误只重试不回传）；main 的全部组件静态完整（j3b/retention/circuit 均在
	// 启用分支内追加且 Run 非 nil），F3 组件无条件追加，runErr 恒 nil（w2 登记）。
	_ = supervisor.Run(ctx, components, logger)
}

// gateway 关停排空预算（契约见 docs/architecture/Go三项目架构基线.md §6
// 「gateway 进程关停契约」）：主 system-api 端点 10s、J3b 管理别名 5s、回环
// health 5s，三段之和必须小于部署宽限期（compose stop_grace_period: 30s）。
// 包级变量仅供白盒测试注入短预算，生产路径不改值。
var (
	mainEndpointDrainBudget   = 10 * time.Second
	j3bManagementDrainBudget  = 5 * time.Second
	healthEndpointDrainBudget = 5 * time.Second
)

// gatewayHTTPServers 聚合 main 持有的三个 HTTP 监听与其 Serve 错误通道，
// 供停机排空一次性接管。nil 的 server（未启用的装配面）在排空时跳过。
type gatewayHTTPServers struct {
	mainServer   *http.Server
	mainServeErr chan error
	// mainActiveConns 是主端点 ConnState 钩子维护的在途连接计数（按连接去重，
	// 见 shutdown_active_conns.go），供预算用尽的 WARN 事件报告仍在途的连接
	// 数；nil（测试装配未挂钩子）时 WARN 报 0（生产路径 mainServer 存在即非 nil）。
	mainActiveConns       *activeConnCounter
	j3bManagementServer   *http.Server
	j3bManagementServeErr chan error
	healthServer          *http.Server
	healthServeErr        chan error
}

// shutdownGatewayHTTPServers 按既定预算有界排空三个 HTTP 监听：主
// system-api 端口 10s（等待在途请求完成；Hijacked 连接不被 Shutdown 等待
// 属 Go 语义，realtime 停机截断另见待办 T362）、J3b 管理别名 5s（沿用既有行为，
// Shutdown 错误忽略）、回环 health 5s；随后回收各 Serve goroutine 的错误
// 值。主端点预算用尽（context.DeadlineExceeded）是「有界排空、超预算截断」
// 的既定结果而非运行失败（T355）：记一条 WARN 后继续执行后续步骤并最终返
// 回 nil，超预算的在途请求随进程退出截断；其余错误以可鉴别消息返回，由调
// 用方决定终止路径（drain Close → failRuntime）。
func shutdownGatewayHTTPServers(servers gatewayHTTPServers) error {
	if servers.mainServer != nil {
		mainDrainStarted := time.Now()
		mainShutdownCtx, mainShutdownCancel := context.WithTimeout(context.Background(), mainEndpointDrainBudget)
		mainShutdownErr := servers.mainServer.Shutdown(mainShutdownCtx)
		mainShutdownCancel()
		if mainShutdownErr != nil && !errors.Is(mainShutdownErr, context.DeadlineExceeded) {
			return fmt.Errorf("shutdown gateway system api endpoint: %w", mainShutdownErr)
		}
		if mainShutdownErr != nil {
			var activeConnections int64
			if servers.mainActiveConns != nil {
				activeConnections = servers.mainActiveConns.load()
			}
			slog.Default().Warn("gateway 主端点关停排空预算用尽，超预算的在途请求随进程退出截断",
				"event", "gateway_shutdown_drain_budget_exceeded",
				"budget", mainEndpointDrainBudget.String(),
				"elapsedMs", time.Since(mainDrainStarted).Milliseconds(),
				"activeConnections", activeConnections)
		}
		if mainServeResult := <-servers.mainServeErr; mainServeResult != nil && !errors.Is(mainServeResult, http.ErrServerClosed) {
			return fmt.Errorf("gateway system api endpoint stopped: %w", mainServeResult)
		}
	}
	if servers.j3bManagementServer != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), j3bManagementDrainBudget)
		_ = servers.j3bManagementServer.Shutdown(shutdownCtx)
		shutdownCancel()
		if servers.j3bManagementServeErr != nil {
			serveErrValue := <-servers.j3bManagementServeErr
			if serveErrValue != nil && !errors.Is(serveErrValue, http.ErrServerClosed) {
				return fmt.Errorf("J3b management endpoint stopped: %w", serveErrValue)
			}
		}
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), healthEndpointDrainBudget)
	shutdownErr := servers.healthServer.Shutdown(shutdownCtx)
	shutdownCancel()
	serveResult := <-servers.healthServeErr
	if shutdownErr != nil {
		return fmt.Errorf("shutdown gateway health endpoint: %w", shutdownErr)
	}
	if serveResult != nil && !errors.Is(serveResult, http.ErrServerClosed) {
		return fmt.Errorf("gateway health endpoint stopped: %w", serveResult)
	}
	return nil
}

// appendHTTPDrainLast 把 HTTP 排空登记为最后一个 supervisor 组件。supervisor
// 在全部组件 Run 退出后按注册逆序执行 Close，最后注册的 Close 最先执行，
// 从而保证三个 HTTP 监听的有界排空先于 F4/F3 owner 组件的租约释放与 store
// 关闭。组件 Run 只等 ctx 取消，与其余组件同批退出，不引入额外停机延迟。
func appendHTTPDrainLast(components []supervisor.Component, drain func() error) []supervisor.Component {
	return append(components, supervisor.Component{
		Name: "Main HTTP drain",
		Run: func(runCtx context.Context) error {
			<-runCtx.Done()
			return runCtx.Err()
		},
		Close: drain,
	})
}

// runPassiveGateway never initializes F3/F4 stores or input servers. It is a
// health-only process for a standby/draining blue-green slot.
func runPassiveGateway(healthAddress string, ownerMode ownermode.Mode, logger *slog.Logger) {
	listener, err := listenLoopback(healthAddress)
	if err != nil {
		fail(fmt.Errorf("listen passive gateway health endpoint %q: %w", healthAddress, err))
	}
	defer listener.Close()
	server := &http.Server{
		Handler:           passiveGatewayHealthHandler(ownerMode),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	logger.Info("juhe-ai-gateway passive", "healthAddress", listener.Addr().String(), "ownerMode", ownerMode)
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownErr := server.Shutdown(shutdownCtx)
	cancel()
	serveResult := <-serveErr
	if shutdownErr != nil {
		fail(fmt.Errorf("shutdown passive gateway health endpoint: %w", shutdownErr))
	}
	if serveResult != nil && !errors.Is(serveResult, http.ErrServerClosed) {
		fail(fmt.Errorf("passive gateway health endpoint stopped: %w", serveResult))
	}
}

// listenLoopback 默认强制 health/metrics 只绑回环地址（fail-closed：防止
// 未鉴权的 metrics 端点意外暴露）。容器内 Prometheus 抓取需要集群内可达时，
// 显式设置 JUHE_AI_GATEWAY_HEALTH_ALLOW_NON_LOOPBACK=true 放行私网/未指定
// 地址（RFC1918 与 0.0.0.0）；公网地址任何情况下拒绝。
// validateHealthListenHost 实现 health 监听地址的 fail-closed 校验：默认只允许
// localhost/回环；JUHE_AI_GATEWAY_HEALTH_ALLOW_NON_LOOPBACK=true 时放行私网与
// 未指定地址（容器内 Prometheus 集群内抓取场景）；公网地址任何情况下拒绝。
func validateHealthListenHost(host string) error {
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return nil
	}
	allowNonLoopback := strings.EqualFold(os.Getenv("JUHE_AI_GATEWAY_HEALTH_ALLOW_NON_LOOPBACK"), "true")
	if allowNonLoopback && ip != nil && (ip.IsPrivate() || ip.IsUnspecified()) {
		return nil
	}
	return fmt.Errorf("host must be localhost or a loopback IP")
}

func listenLoopback(address string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid loopback listen address %q: %w", address, err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return nil, fmt.Errorf("invalid loopback listen address %q: port must be between 1 and 65535", address)
	}
	if err := validateHealthListenHost(host); err != nil {
		return nil, fmt.Errorf("invalid loopback listen address %q: %w", address, err)
	}
	return net.Listen("tcp", address)
}

func passiveGatewayHealthHandler(ownerMode ownermode.Mode) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/health" {
			http.NotFound(response, request)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(map[string]any{
			"ready":             false,
			"ownerReady":        false,
			"ownerMode":         ownerMode,
			"auditLogReady":     false,
			"operationLogReady": false,
		})
	})
}

// runOperationLogLegacyPostgresMigration runs the only remaining offline F4
// migration form (PostgreSQL in-place legacy schema upgrade). The two legacy
// SQLite migration commands were deleted together with the sqlite storage
// shape (2026-10-24 存储形态收口).
func runOperationLogLegacyPostgresMigration(options operationlog.LegacyMigrationOptions) {
	config, err := operationlog.LoadConfig(os.Getenv)
	if err != nil {
		fail(fmt.Errorf("load F4 operation-log config: %w", err))
	}
	result, err := operationlog.MigrateLegacyPostgres(context.Background(), config, options)
	if err != nil {
		fail(fmt.Errorf("F4 operation-log legacy migration failed: %w", err))
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fail(fmt.Errorf("encode F4 operation-log migration result: %w", err))
	}
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envBool(name string) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(name)))
	return value == "1" || value == "true" || value == "yes" || value == "on"
}

func loadSessionRetentionConfig(getenv func(string) string) (time.Duration, int, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	interval := 15 * time.Minute
	if raw := strings.TrimSpace(getenv("JUHE_AI_SESSION_RETENTION_INTERVAL")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return 0, 0, fmt.Errorf("JUHE_AI_SESSION_RETENTION_INTERVAL must be a positive duration: %q", raw)
		}
		interval = parsed
	}
	// This is a transaction-size/recovery window, not a product throughput
	// limit. Keep the default high; operators can raise it when the storage
	// backend and transaction budget support larger cleanup batches.
	// 清理批次 C4（2026-09-30）：BATCH_SIZE env 零引用收编为常量默认。
	limit := 10000
	return interval, limit, nil
}

// ownerLeaseAcquireWaitEnv 允许部署侧为进程启动时的 owner 租约获取注入有界
// 等待（Go duration，time.ParseDuration 解析）。
const ownerLeaseAcquireWaitEnv = "JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT"

// loadOwnerLeaseAcquireWait 解析 ownerLeaseAcquireWaitEnv：空字符串 = 0；
// 非空但解析失败或为负视为配置错误（与 loadSessionRetentionConfig 同款
// "must be a positive duration" 风格），由调用方 fail 阻止带病启动。
func loadOwnerLeaseAcquireWait(getenv func(string) string) (time.Duration, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv(ownerLeaseAcquireWaitEnv))
	if raw == "" {
		return 0, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("%s must be a positive duration: %q", ownerLeaseAcquireWaitEnv, raw)
	}
	return parsed, nil
}

// startLeaseKeeperWithWait 包裹进程启动时的 owner 租约获取：前任 owner 被
// 强杀（defer 释放未执行）后，租约要等 TTL 过期才能被安全接管。部署侧通过
// JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT 注入有界等待（Go duration），默认空 /
// 0 保持既有 fail-fast 契约——活 owner 并存场景必须快速失败而非静默排队。
//
// ok=false 且 wait>0 时按 1s 间隔重试 start（末次间隔截断到总 deadline），
// deadline 到仍被持有则返回 ok=false，由调用方维持原文案 fail-fast；wait < 1s
// 时自然退化为一次性等待后重试一次。err 非 nil 立即返回不重试——传输错误与
// "被持有"是不同语义，保持现有行为。首条 Info 只在进入等待时打一次，不逐秒
// 刷屏。supervisor 运行期分支（runCtx 那处）不经过这里：组件失败已由
// supervisor 有界退避无限重试覆盖。
func startLeaseKeeperWithWait[T any](logger *slog.Logger, label string, wait time.Duration, start func() (T, bool, error)) (T, bool, error) {
	keeper, ok, err := start()
	if err != nil || ok || wait <= 0 {
		return keeper, ok, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	deadline := time.Now().Add(wait)
	logger.Info("owner lease held by another owner process, waiting for predecessor lease expiry",
		"lease", label, "waitBudget", wait.String())
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return keeper, ok, err
		}
		step := time.Second
		if remaining < step {
			step = remaining
		}
		time.Sleep(step)
		keeper, ok, err = start()
		if err != nil || ok {
			return keeper, ok, err
		}
	}
}

func runSessionRetention(ctx context.Context, store *sessionretention.Store, interval time.Duration, limit int, markReady func()) error {
	if store == nil || interval <= 0 || limit <= 0 {
		return errors.New("session retention component configuration is invalid")
	}
	cleanup := func() error {
		if _, err := store.Cleanup(ctx, sessionretention.CleanupInput{Limit: limit}); err != nil {
			return err
		}
		return nil
	}
	if err := cleanup(); err != nil {
		return err
	}
	if markReady != nil {
		markReady()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := cleanup(); err != nil {
				return err
			}
		}
	}
}

func fail(err error) {
	// 2026-09-28 日志治理：fail 在进程 logger 构造前也可能被调用（如
	// JUHE_AI_LOG_LEVEL 解析失败），此时 slog.Default() 落到标准 stderr
	// handler；JSON logger 就绪后则进入 stdout JSON 流。原 stderr 输出与
	// 退出码保持不变。
	slog.Default().Error("gateway startup failed", "error", err.Error())
	fmt.Fprintln(os.Stderr, err)
	// DD3-F3：os.Exit 跳过 main 的全部 defer，先尽力释放启动期已获取的
	// F3/F4 owner 租约，继任进程不必等 TTL 接管；租约未获取时钩子为 nil
	// （no-op）。store 连接池随进程退出释放，不在此关闭。
	startupFailureCleanup(startupLeaseRelease)
	os.Exit(1)
}

// runtimeDrain 是运行期失败退出前的进程内排空钩子；组合根在 composed 构建
// 成功后注入 composed.Shutdown（recorder/deliverer、空闲
// 连接释放）。启动早期失败保持 nil：此时无在途请求，fail 直接退出不做
// 排空（DD-G2 允许的启动期快速 no-op）。
var runtimeDrain func()

// runtimeLeaseRelease 是运行期失败退出前的 F4 owner lease 尽力释放钩子
// （DD-RC-A2）；组合根在 operationLease 获取成功后注入 operationLease.Close
// （幂等，正常停机路径的 defer 重复调用安全）。nil（未启用 system-api/F4
// 或启动早期）为 no-op。F3/F4 store 不在此释放：连接池随进程退出释放，
// 跨进程接管语义只由租约承载。
var runtimeLeaseRelease func()

// startupLeaseRelease 是启动期失败出口（fail）的 owner 租约尽力释放钩子
// （DD3-F3）：fail 经 os.Exit 跳过 main 的全部 defer，已获取的 F3/F4 租约
// 否则滞留到 TTL 过期，TTL 内重启（默认无 ACQUIRE_WAIT）即 fail-fast。组合
// 根在 F3 租约获取成功后注册、F4 租约获取成功后并入（LIFO：先 F4 后 F3）。
// nil（租约未获取的启动早期失败）为 no-op。与运行期钩子互斥：fail 只服务
// 启动期（supervisor.Run 之前），运行期失败走 failRuntime /
// runtimeFailureCleanup，两者在单进程生命周期内不会同时触发。
var startupLeaseRelease func()

// runtimeDrainBudget 约束运行期失败路径的排空预算：排空链卡死时到点强制
// 退出，不把错误退出变成无限挂起。
const runtimeDrainBudget = 10 * time.Second

// failRuntime 是运行期（HTTP Serve 已启动后）的失败出口：与启动期 fail
// 一样记录原始错误并保留退出码 1，但先执行一次有界进程内排空 + F4 租约
// 释放——否则 os.Exit 会跳过 main 的全部 defer（含 composed.Shutdown 的
// recorder/deliverer 排空与 F4 operationLease 释放）。触发源：任一端点
// Serve 异常返回、主端点 Shutdown 非预算用尽失败（监听器关闭失败）、
// health 端点 Shutdown 任何错误（含其 5s 预算用尽）；主端点排空预算用尽
// 已降级为 WARN 并继续有序关闭（T355），不进入本路径。仅 main 尾部的停机
// 排空组件调用本函数。
func failRuntime(err error) {
	slog.Default().Error("gateway runtime failure", "error", err.Error())
	fmt.Fprintln(os.Stderr, err)
	runtimeFailureCleanup(runtimeDrain, runtimeLeaseRelease)
	os.Exit(1)
}

// runtimeFailureCleanup 是运行期失败退出前的清理序列（DD-RC-A2）：先有界
// 排空（超时到点强制返回），随后尽力释放 F4 owner lease——lease 是错误
// 退出路径上唯一的跨进程语义（继任进程不必等 TTL 接管），store 连接池随
// 进程退出释放。单独成函数供白盒测试钉住「排空 → 释放」顺序与 nil 钩子
// 的惰性。
func runtimeFailureCleanup(drain func(), releaseLease func()) {
	drainRuntimeBeforeExit(drain, runtimeDrainBudget)
	if releaseLease != nil {
		releaseLease()
	}
}

// drainRuntimeBeforeExit 以硬预算执行一次排空钩子：钩子为 nil 时直接返回；
// 超时后不再等待（排空 goroutine 随 os.Exit 终止），保证错误退出路径有界。
func drainRuntimeBeforeExit(drain func(), budget time.Duration) {
	if drain == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		drain()
	}()
	select {
	case <-done:
	case <-time.After(budget):
		slog.Default().Warn("运行期排空预算超时，强制退出",
			"event", "runtime_drain_budget_exceeded", "budget", budget.String())
	}
}

// startupFailureCleanup 是启动期失败退出前的清理序列（DD3-F3）：尽力释放
// 已获取的 F3/F4 owner 租约（lease 是错误退出路径上唯一的跨进程接管语义），
// store 连接池随进程退出释放、不在此关闭。钩子为 nil（租约未获取）时
// no-op。单独成函数供白盒测试钉住 nil 钩子的惰性（与 runtimeFailureCleanup
// 同款收口）。
func startupFailureCleanup(releaseLease func()) {
	if releaseLease != nil {
		releaseLease()
	}
}

// f3OwnerClose 返回 F3 owner 组件的 Close：先释放共享 F3 lease——此时 store
// 句柄仍打开，继任进程可立即接管——再关闭 store。store.Close 释放共享
// "gateway-store" 池引用（refs 归零即物理关池），之后租约释放必失败，顺序
// 不能颠倒（DD3-F1；与 F4 组件 Close 的内联实现同构）。releaseLease 由组合
// 根以 auditLease.Close 方法值注入（注册点在租约获取成功之后，恒非 nil）；
// nil 钩子惰性跳过仅为测试与未来装配面兜底。auditLease.Close 幂等（closed
// 守卫 + closeOnce），与 main defer 重复调用安全；main 的 defer
// auditLease.Close 保留作为启动失败路径兜底。
func f3OwnerClose(releaseLease func(), store interface{ Close() error }) func() error {
	return func() error {
		if releaseLease != nil {
			releaseLease()
		}
		return store.Close()
	}
}
