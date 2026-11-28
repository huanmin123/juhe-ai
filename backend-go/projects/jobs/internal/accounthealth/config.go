package accounthealth

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/sqlpool"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamlimit"
)

const (
	defaultScanInterval = 5 * time.Second
	// defaultOwnerLease 必须大于 defaultProbeTimeout（LoadConfig 强制校验）；
	// 2026-11-22 随预算回正 65s→95s 同步上调，保持租约 ≥ 单账户最坏耗时余量。
	defaultOwnerLease = 120 * time.Second
	// defaultProbeTimeout 是定时臂单账户探针硬预算（2026-11-22 从 65s 回正
	// 95s：文档契约《账号健康检测设计》2026-10-07 已随阶梯 20s/30s/40s 上调
	// 95s，gateway 侧 outbox deadline env 默认同为 95000——jobs 侧默认漂移
	// 65s 会把第三档 40s 截成 15s，阶梯晋级名存实亡）。
	defaultProbeTimeout     = 95 * time.Second
	defaultMaxResponseBytes = int64(256 * 1024)
	// defaultInputTTL 对齐 Node runtime.ts:1345（D-208，BUG-0175）：
	// integerConfig('JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS', 24*60*60_000,
	// 60_000, 7*24*60*60_000)。Go 曾误取 15 分钟——未显式配置 env 的部署
	// 过期窗口比 Node 缩短 96%，PG 直读输入会提前失效。
	defaultInputTTL             = 24 * time.Hour
	defaultDirectInputLimit     = 512
	defaultPostgresPoolSize     = 16
	defaultPostgresMaxIdleConns = sqlpool.MaxIdleConns
	defaultPostgresConcurrency  = 512
	defaultDBConcurrency        = 16
	defaultDBQueueSize          = 512
	minJ1Concurrency            = 1
	maxJ1Concurrency            = 5096
	maxJ1Capacity               = 5096
)

// Config 是 J1 账户健康机制的终态配置：机制强制常开（2026-09-19 产品决策），
// LoadConfig 恒走完整校验路径、缺失必填项即 fail-fast。原「deliberately
// opt-in」开关（JUHE_AI_ACCOUNT_HEALTH_ENABLED）的防双 owner 理由已随 Node
// 后端归档（Node 归档，已移出仓库，git 历史可溯）
// 失效，开关与 Config.Enabled 字段一并移除。存储形态唯一为 PostgreSQL
// （Store.Mode 恒 StorePostgres），InputSource 恒 postgres 直读业务库。
type Config struct {
	InstanceID                      string
	Store                           StoreConfig
	InputSource                     string
	BusinessPostgresURL             string
	DirectInputLimit                int
	DirectInputPostgresMaxOpenConns int
	DirectInputPostgresMaxIdleConns int
	CredentialSecret                string
	InputTTL                        time.Duration
	ScanInterval                    time.Duration
	OwnerLease                      time.Duration
	ProbeTimeout                    time.Duration
	MaxResponseBytes                int64
	MaxConcurrency                  int
	IOConcurrency                   int
	DBConcurrency                   int
	DBQueueSize                     int
	Now                             func() time.Time
	// DialGuard 是健康探针出站的 SSRF 守卫（部署级 URLSecurityConfig 的请求期
	// 一半）：LoadConfig 按 JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS /
	// JUHE_AI_UPSTREAM_BASE_URL_PRIVATE_ALLOWLIST 构建一次，scheduler 透传到
	// exactkeyprobe.ProbeOptions。默认放行私网/本机时 rangeCheckAllowed 直接
	// 放行，安装守卫不改变既有出站行为。
	DialGuard *upstreamhttp.DialGuard
	// UpstreamLimiter 是 J1 探针的同上游 origin 并发桶（2026-11-22 用户裁决：
	// 同一上游 base_url 的在途模型探针 ≤ 桶上限，不同上游并行；总并发 512
	// 不降）。组合根注入与 accountprobe.Service 共享的 jobs 进程级单实例，
	// 使「同一上游 ≤ N 并发」跨 J1 与探针族统一计数；nil 不启用（测试形态）。
	UpstreamLimiter *upstreamlimit.Limiter
}

func LoadConfig(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Config{Now: time.Now}
	// 探针出站 URL 安全配置与 gateway 同源（2026-09-19 决策：默认放行私网/
	// 本机，显式 false/0 恢复限制；allowlist 逐项规范化）。非法取值启动即失败。
	securityConfig, securityErr := upstreamhttp.URLSecurityConfigFromEnv(getenv)
	if securityErr != nil {
		return Config{}, securityErr
	}
	cfg.DialGuard = upstreamhttp.NewDialGuard(securityConfig, nil, nil)
	// OWNER 缺省视为 go；显式设置非 go 值（trim + 大小写不敏感）拒绝。
	if owner := strings.TrimSpace(getenv("JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER")); owner != "" && !strings.EqualFold(owner, "go") {
		return Config{}, errors.New("JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER 仅支持 go")
	}
	cfg.InstanceID = strings.TrimSpace(getenv("JUHE_AI_ACCOUNT_HEALTH_INSTANCE_ID"))
	if cfg.InstanceID == "" {
		hostname, hostErr := os.Hostname()
		if hostErr != nil || strings.TrimSpace(hostname) == "" {
			hostname = "juhe-ai-jobs"
		}
		cfg.InstanceID = hostname
	}
	var err error
	// STORE 恒 postgres，且与 gateway/jobs 主库同源（JUHE_AI_POSTGRES_URL）。
	postgresURL := strings.TrimSpace(getenv("JUHE_AI_POSTGRES_URL"))
	cfg.Store = StoreConfig{Mode: StorePostgres, PostgresURL: postgresURL}
	if cfg.Store.PostgresURL == "" {
		return Config{}, errors.New("postgres 模式缺少 JUHE_AI_POSTGRES_URL")
	}
	// 清理批次 C4（2026-09-30）：连接池 env 族零引用收编为默认常量。
	cfg.Store.PostgresMaxOpenConns = defaultPostgresPoolSize
	cfg.Store.PostgresMaxIdleConns = defaultPostgresMaxIdleConns
	// InputSource 恒 postgres（D12：sqlite 直读臂与 files 臂删除，
	// JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE env 退役；字段保留供启动日志与
	// runner 装配语义）。签名 request 文件输入通道已于 A02 整包退役，
	// J1 输入唯一来源为 PG 直读。
	cfg.InputSource = "postgres"
	if cfg.DirectInputLimit, err = configInt(getenv, "JUHE_AI_ACCOUNT_HEALTH_DIRECT_INPUT_LIMIT", defaultDirectInputLimit, 1, maxJ1Capacity); err != nil {
		return Config{}, err
	}
	cfg.BusinessPostgresURL = strings.TrimSpace(getenv("JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL"))
	if cfg.BusinessPostgresURL == "" {
		return Config{}, errors.New("postgres direct input 缺少 JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL")
	}
	// 清理批次 C4（2026-09-30）：direct input 连接池 env 族零引用收编常量。
	cfg.DirectInputPostgresMaxOpenConns = defaultPostgresPoolSize
	cfg.DirectInputPostgresMaxIdleConns = defaultPostgresMaxIdleConns
	// 凭据封套密钥：显式 CREDENTIAL_SECRET 优先；缺省回退 JUHE_AI_SECRET；
	// 两者均空时非生产回退与 gateway defaultRuntimeSecret 同值的开发密钥
	// （探针解密凭据要求与 gateway 加密侧同值），production 仍 fail-fast。
	cfg.CredentialSecret = strings.TrimSpace(getenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET"))
	if cfg.CredentialSecret == "" {
		cfg.CredentialSecret = strings.TrimSpace(getenv("JUHE_AI_SECRET"))
	}
	if cfg.CredentialSecret == "" {
		if strings.EqualFold(strings.TrimSpace(getenv("NODE_ENV")), "production") {
			return Config{}, errors.New("production 模式必须配置 JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET 或 JUHE_AI_SECRET（凭据封套密钥）")
		}
		cfg.CredentialSecret = "juhe-ai-dev-secret-change-me"
	}
	if cfg.InputTTL, err = configMilliseconds(getenv, "JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS", defaultInputTTL, time.Minute, 7*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.ScanInterval, err = configDuration(getenv, "JUHE_AI_ACCOUNT_HEALTH_SCAN_INTERVAL", defaultScanInterval, 5*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.OwnerLease, err = configDuration(getenv, "JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE", defaultOwnerLease, 15*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ProbeTimeout, err = configDuration(getenv, "JUHE_AI_ACCOUNT_HEALTH_PROBE_TIMEOUT", defaultProbeTimeout, time.Second); err != nil {
		return Config{}, err
	}
	if cfg.OwnerLease <= cfg.ProbeTimeout {
		return Config{}, errors.New("JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE 必须大于 JUHE_AI_ACCOUNT_HEALTH_PROBE_TIMEOUT")
	}
	if cfg.MaxResponseBytes, err = configInt64(getenv, "JUHE_AI_ACCOUNT_HEALTH_MAX_RESPONSE_BYTES", defaultMaxResponseBytes, 1, 16*1024*1024); err != nil {
		return Config{}, err
	}
	concurrencyDefault := defaultPostgresConcurrency
	if cfg.MaxConcurrency, err = configInt(getenv, "JUHE_AI_ACCOUNT_HEALTH_MAX_CONCURRENCY", concurrencyDefault, minJ1Concurrency, maxJ1Concurrency); err != nil {
		return Config{}, err
	}
	// 清理批次 C4（2026-09-30）：IO/DB 并发 env 零引用收编为常量语义。
	cfg.IOConcurrency = cfg.MaxConcurrency
	cfg.DBConcurrency = defaultDBConcurrency
	if cfg.DBQueueSize, err = configInt(getenv, "JUHE_AI_ACCOUNT_HEALTH_DB_QUEUE_SIZE", defaultDBQueueSize, minJ1Concurrency, maxJ1Capacity); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func configDuration(getenv func(string) string, name string, fallback, minimum time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed < minimum {
		return 0, fmt.Errorf("%s 必须是不少于 %s 的 duration", name, minimum)
	}
	return parsed, nil
}

func configInt(getenv func(string) string, name string, fallback, minimum, maximum int) (int, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minimum || parsed > maximum {
		return 0, fmt.Errorf("%s 必须在 %d..%d", name, minimum, maximum)
	}
	return parsed, nil
}

func configPositiveInt(getenv func(string) string, name string, fallback int) (int, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 {
		return 0, fmt.Errorf("%s 必须是正整数", name)
	}
	return parsed, nil
}

func configInt64(getenv func(string) string, name string, fallback, minimum, maximum int64) (int64, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < minimum || parsed > maximum {
		return 0, fmt.Errorf("%s 必须在 %d..%d", name, minimum, maximum)
	}
	return parsed, nil
}

func configMilliseconds(getenv func(string) string, name string, fallback, minimum, maximum time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	milliseconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || milliseconds < 1 {
		return 0, fmt.Errorf("%s 必须是有效毫秒数", name)
	}
	if milliseconds > int64(maximum/time.Millisecond) {
		return 0, fmt.Errorf("%s 必须在 %s..%s", name, minimum, maximum)
	}
	result := time.Duration(milliseconds) * time.Millisecond
	if result < minimum || result > maximum {
		return 0, fmt.Errorf("%s 必须在 %s..%s", name, minimum, maximum)
	}
	return result, nil
}
