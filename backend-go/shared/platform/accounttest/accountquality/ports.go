package accountquality

import (
	"context"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timeclock"
)

// Clock/SystemClock 收敛到 shared/platform/timeclock（签名相同，别名零
// 调用点改动；硬门禁不变：时间可 Mock）。
type Clock = timeclock.Clock

// SystemClock 真实时间。
type SystemClock = timeclock.SystemClock

// SettingsNumber 读取系统设置（Node settingsNumber(key, min, max) 语义：
// 越界回落边界值）。由宿主进程注入；测试用 map 实现。
type SettingsNumber func(key string, min, max int) int

// 默认间隔常量（Node scheduler 注册处的取值范围）。
// 账户多 key 退役（2026-12-10）：`account-api-key-cooldown-retest`（按 key
// 指纹逐 key 复测）worker 整体退役，cooldown 复测参数常量随之删除；账户级
// 冷却复测由 J1 冷却恢复道承载（见 jobs accounthealth）。
const (
	AccountQualityRefreshIntervalMinSeconds = 60
	AccountQualityRefreshIntervalMaxSeconds = 3600
	AccountQualityWindowMinMinutes          = 1
	AccountQualityWindowMaxMinutes          = 60
)

// 批大小默认值（Node runtimeConfig.background 默认）。
const (
	DefaultPrecheckBatchSize = 10
)

// QueueConcurrency 返回全局共享队列并发（Node globalSharedQueueConcurrency）。
type QueueConcurrency func() int

// Prober 是与 gateway 的窄衔接 port：执行一次账户诊断探针。
// Go jobs 不直接实现 Node 诊断栈（testOpenAIAccountDiagnosticAttempt 属于
// gateway/账户域），由宿主注入实现；测试用 mock 闭环。
type Prober interface {
	// Probe 执行一次有界诊断。实现负责超时与传输层证据收集；
	// 返回 (nil, nil) 表示没有产生诊断结果（等价 Node missing diagnostic result）。
	Probe(ctx context.Context, req ProbeRequest) (*ProbeObservation, error)
}

// ProbeRequest 描述一次探针的目标账户与约束。
type ProbeRequest struct {
	// AccountID 业务账户 ID。
	AccountID string
	// SystemAccountID 归属系统账户。
	SystemAccountID string
	// GroupID 绑定分组。
	GroupID string
	// TrafficSource 取值 runtime_recovery_probe（precheck）| cooldown_retest。
	TrafficSource string
	// Full 为 true 时 precheck 使用 full 诊断；恢复探测使用 limited。
	// 账户多 key 退役（2026-12-10）后两者都是单 key（账户唯一 key）分级诊断。
	Full bool
	// ProbeModel 钉住本次探针使用的上游模型（可空）。账户电路恢复探测传入
	// 熔断 scope 的 modelBucket，使探测模型与熔断作用域一致（真实流量用的
	// 就是这个模型）；钉住模型不走健康检查模型的 SupportedModels 校验——
	// 上游对该模型的裁决（含 404 model_not_found）就是真实探针结果。为空时
	// 保持账户健康检查模型默认逻辑，既有调用方（quality-refresh、
	// speed-first、手动测试）行为不变。
	ProbeModel string
}

// AccountForTest 是 loadAccountForTest 的最小视图
// （等价 Node find_account_for_test 返回的被消费字段）。
type AccountForTest struct {
	ID                   string
	Name                 string
	Status               string
	Schedulable          bool
	BoundGroupID         string
	OwnerSystemAccountID string
	SystemAccountID      string
	ProtocolCode         string
	AccountExpiresAt     string
	EffectiveAvailable   bool
	HasEffectiveAvail    bool
	QuotaRecoveryPolicy  map[string]any
	// BackgroundProbeEnabled 是后台自动探测总开关（accounts.background_probe_enabled，
	// 总开关设计 §3）：nil = 读取面未带出（视为开启，默认路径不变）；false =
	// 手动模式，后台探针家族消费端按此丢弃候选、不发起上游探测。手动测试/
	// 手动刷新等显式操作不消费该字段，不受影响。
	BackgroundProbeEnabled *bool
}

// AccountReader 是 find_account_for_test / find_openai_account_for_group 的
// 窄 port（Node 经 DB-service IPC；Go jobs 由宿主注入直查或网关读取器）。
type AccountReader interface {
	FindAccountForTest(ctx context.Context, accountID string) (*AccountForTest, error)
	// FindAccountForGroup 返回可执行候选（includeUnavailable/ignoreAvailability=true）。
	FindAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*OpenAIAccountCandidate, error)
}

// OpenAIAccountCandidate 是 find_openai_account_for_group 的最小视图。
type OpenAIAccountCandidate struct {
	ID                  string
	Name                string
	Status              string
	DispatchRevision    int64
	HasDispatchRevision bool
	QuotaRecoveryPolicy map[string]any
}

// PrecheckMutationResult 等价 DB-service mark_account_precheck_temporary_unavailable
// 的返回：updated 或 skippedReason。
type PrecheckMutationResult struct {
	Updated       bool
	SkippedReason string
}

// PrecheckMutation 是 mark_account_precheck_temporary_unavailable 的窄 port。
// 实现方必须按 Node precheckTemporaryUnavailableSkipReason 的 fence 校验顺序
// 返回 skippedReason（invalid_precheck_fence / account_missing / hard_unavailable /
// stale_dispatch_revision / stale_account_status / invalid_runtime_state /
// newer_health_success / stale_account_updated）。
type PrecheckMutation interface {
	MarkPrecheckTemporaryUnavailable(ctx context.Context, input PrecheckMutationInput) (PrecheckMutationResult, error)
}

// PrecheckMutationInput 携带 fence 与理由文本（reason 由本包按 Node 模板生成）。
type PrecheckMutationInput struct {
	AccountID                string
	Reason                   string
	PrecheckStartedAt        string
	ExpectedDispatchRevision int64
	ExpectedStatus           string
}

// RuntimeCacheInvalidator 对应 clearGatewayRuntimeCache()：质量缓存刷新后
// 通知 gateway 失效运行时缓存。实现方决定通道（进程内钩子/消息）。
type RuntimeCacheInvalidator interface {
	ClearGatewayRuntimeCache(ctx context.Context)
}

// IngestDrainGate 对应 Node runAccountQualityRefresh 的
// ensureUsageRecordsIngestedBeforeStatsAggregation 依赖
// （background/account-probe-jobs.ts:46 → ensureUsageRecordsSafeForStatsAggregation）：
// 统计游标推进前确认 ingest 队列已排干/安全；未排干时返回错误使本轮刷新
// 跳过（Node 让该错误使任务本轮失败）。组合根经 internal/ingestgate 构造。
type IngestDrainGate interface {
	EnsureUsageRecordsIngested(ctx context.Context) error
}

// Logger 接收结构化字段事件；字段键与 Node 日志事件一致。
type Logger interface {
	Debug(event string, fields map[string]any, message string)
	Info(event string, fields map[string]any, message string)
	Warn(event string, fields map[string]any, message string)
	Error(event string, fields map[string]any, message string)
}

// NopLogger 丢弃全部日志（测试可选）。
type NopLogger struct{}

func (NopLogger) Debug(string, map[string]any, string) {}
func (NopLogger) Info(string, map[string]any, string)  {}
func (NopLogger) Warn(string, map[string]any, string)  {}
func (NopLogger) Error(string, map[string]any, string) {}
