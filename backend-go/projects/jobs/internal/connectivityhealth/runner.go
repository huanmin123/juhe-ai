// Package connectivityhealth 是非对话账户（图像 / 音频 / 视频，以及只声明
// embeddings / rerank / count_tokens 等输入型能力的 chat 账户）的后台连通性
// 健康检查通道。
//
// 语义（《AI账户检查模型与人工测试设计》测试方式分层）：
//   - 只验证 API Key 与上游地址可达，不调用模型、不生成产物；
//   - 2xx 或注册表登记的预期拒绝码 = 成功；
//   - 401/403 = 凭证失效，账户落 error 且不进入冷却；
//   - 网络 / 5xx / 其他非认证失败 = 只记录健康事实，不改调度状态。
//
// 本包不复制请求构造：探测规格与执行链来自 contracts 连接器注册表与
// accountprobe 连接测试入口；账户视图与凭据解密来自 proberepo。
package connectivityhealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/proberepo"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-platform/healthschedule"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamlimit"
)

const (
	// DefaultInterval 在系统设置缺失时使用；正常部署由 accountHealthCheckIntervalHours
	// 提供（与 J1 模型检查同源），默认 1 小时。
	DefaultInterval = healthschedule.DefaultBaseInterval
	// transientRetryDelay 是网络/5xx 等非认证失败的复测间隔上限：只记录事实、
	// 不改账户状态，但也不按 24h 周期把上游故障拖到一天后才重试。
	transientRetryDelay = 5 * time.Minute
	probeTimeout        = 60 * time.Second
	defaultConcurrency  = 4
	// maxConcurrency 是连通性通道的总并发上限（2026-11-22 用户裁决：与对话
	// 通道 J1/ProbeConcurrency 的默认 512 对齐；goroutine 不占真实线程）；
	// perUpstreamConcurrency 是同一上游 base_url origin 的并发上限（2026-11-22
	// 用户二裁 8 → 60：候选池内同上游账户通常不多，8 并发波次严重串行）。
	// maxBatchSize 是单轮候选批量上限，独立于并发钳制：job 调度 timeout 为
	// 15 分钟，最坏一轮（512 候选全同上游）= ceil(512/60) = 9 波 × 60s =
	// 540s（叠加每波 ~3s 写库 ≈ 567s）< 900s。跨上游场景峰值并发 = 批量
	// 512/轮，吞吐 512/分钟。
	maxConcurrency         = 512
	maxBatchSize           = 512
	perUpstreamConcurrency = 60
)

// AccountReader 是 proberepo.Store 的窄读取面。
type AccountReader interface {
	LoadAccountForTest(ctx context.Context, accountID string) (*proberepo.AccountForTestView, error)
	LoadAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*proberepo.CandidateAccount, error)
}

// ProbeRunner 是 accountprobe.Service 的连接测试诊断面。
type ProbeRunner interface {
	ManualConnectivityDiagnostics(ctx context.Context, view *accountprobe.View, limited bool) (*accountquality.ProbeObservation, error)
}

// StateVersionBumper 在账户状态写入成功后通知 gateway 运行态缓存失效。
type StateVersionBumper interface {
	BumpAccountState(ctx context.Context, accountID string) error
}

// HourlyObservation 是连通性检查写入 account_health_hourly 的小时条带观测。
// 只在账户健康事实写入成功后产生；SystemAccountID 取账户行 system_account_id，
// ProviderCode 取探测视图投影（空由写入方归 unknown），OutcomeID 使用
// connectivity:<ObservedAt UTC UnixNano> 作为 newest-wins 平局裁决键。
type HourlyObservation struct {
	AccountID       string
	ProviderCode    string
	SystemAccountID string
	ObservedAt      time.Time
	OutcomeID       string
	Success         bool
	StatusCode      int
	ErrorCode       string
	ErrorMessage    string
}

// HourlySink 是连通性检查写入统计库小时条带的窄口；缺席时跳过条带写入。
type HourlySink interface {
	RecordConnectivityHourly(ctx context.Context, observation HourlyObservation) error
}

// Config 是 Runner 的装配输入。
type Config struct {
	DB           *sql.DB
	Reader       AccountReader
	Prober       ProbeRunner
	StateVersion StateVersionBumper
	Hourly       HourlySink
	Logger       *slog.Logger
	Now          func() time.Time
	BatchSize    int
	Concurrency  int
}

// Runner 每轮扫描到期账户并执行一次连通性探测。
type Runner struct {
	db           *sql.DB
	reader       AccountReader
	prober       ProbeRunner
	stateVersion StateVersionBumper
	hourly       HourlySink
	logger       *slog.Logger
	now          func() time.Time
	batchSize    int
	concurrency  int
}

// CycleResult 是一轮扫描的结构化结果（日志与测试消费）。
type CycleResult struct {
	Scanned       int
	Probed        int
	Succeeded     int
	AuthFailed    int
	Transient     int
	Restored      int
	Skipped       int
	Stale         int
	NextDueAt     time.Time
	IntervalHours int
}

// NewRunner 构造连通性健康检查 Runner。
func NewRunner(cfg Config) (*Runner, error) {
	if cfg.DB == nil {
		return nil, errors.New("connectivity health: business DB 不能为空")
	}
	if cfg.Reader == nil {
		return nil, errors.New("connectivity health: account reader 不能为空")
	}
	if cfg.Prober == nil {
		return nil, errors.New("connectivity health: probe runner 不能为空")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = maxBatchSize
	}
	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = defaultConcurrency
	}
	batchSize, concurrency = clampConnectivityBudget(batchSize, concurrency)
	return &Runner{
		db:           cfg.DB,
		reader:       cfg.Reader,
		prober:       cfg.Prober,
		stateVersion: cfg.StateVersion,
		hourly:       cfg.Hourly,
		logger:       logger,
		now:          now,
		batchSize:    batchSize,
		concurrency:  concurrency,
	}, nil
}

// clampConnectivityBudget 把全局探针并发（JUHE_AI_JOBS_PROBE_CONCURRENCY 默认
// 512，同时服务 J1/J2）收敛为本通道独立预算：并发不超过 maxConcurrency，批量
// 不超过 maxBatchSize 且不超过并发。最坏一轮（候选全同上游）=
// ceil(batch/perUpstreamConcurrency) 波 × probeTimeout，见 maxConcurrency
// 注释的算式。
func clampConnectivityBudget(batchSize, concurrency int) (int, int) {
	if concurrency > maxConcurrency {
		concurrency = maxConcurrency
	}
	if batchSize > maxBatchSize {
		batchSize = maxBatchSize
	}
	if batchSize > concurrency {
		batchSize = concurrency
	}
	return batchSize, concurrency
}

// Run 执行一轮健康检查。返回 error 仅代表扫描/加载级故障；单账户探测失败
// 已落库并计入结果，不会中断整轮。
func (r *Runner) Run(ctx context.Context) (CycleResult, error) {
	var result CycleResult
	now := r.now().UTC()
	schedule := r.loadSchedule(ctx)
	result.IntervalHours = int(schedule.Interval / time.Hour)
	if result.IntervalHours < 1 {
		result.IntervalHours = 1
	}
	candidates, err := r.loadCandidates(ctx, now)
	if err != nil {
		return result, err
	}
	result.Scanned = len(candidates)
	if len(candidates) == 0 {
		return result, nil
	}
	sem := make(chan struct{}, r.concurrency)
	// 同上游限流按 view.BaseURL 的 origin 在探测前收口（候选层无 base_url：
	// accounts 表不落该列，凭据 JSON 也不再承载，探测视图从健康检查连接行
	// 装载后才可派生）。获取顺序固定为全局 → 同上游，单向获取无死锁。每轮
	// 新建 limiter：候选批量 ≤ 总并发，桶数 ≤ 批量。排队发生在探测预算
	// probeCtx 创建之前，等桶不占单账户 60s 硬顶——accountprobe.Service 的
	// 进程级桶对本通道（ConnectivityOnly）跳过，避免同源积压吃掉探测预算。
	limiter := upstreamlimit.NewLimiter(perUpstreamConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, candidate := range candidates {
		candidate := candidate
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			observation := r.processCandidate(ctx, candidate, schedule, limiter)
			mu.Lock()
			defer mu.Unlock()
			switch observation.outcome {
			case outcomeSuccess:
				result.Probed++
				result.Succeeded++
			case outcomeAuthFailed:
				result.Probed++
				result.AuthFailed++
			case outcomeTransient:
				result.Probed++
				result.Transient++
			case outcomeRestored:
				result.Probed++
				result.Succeeded++
				result.Restored++
			case outcomeStale:
				result.Probed++
				result.Stale++
			default:
				result.Skipped++
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	r.logger.Info("account connectivity health cycle",
		"scanned", result.Scanned,
		"probed", result.Probed,
		"succeeded", result.Succeeded,
		"auth_failed", result.AuthFailed,
		"transient", result.Transient,
		"restored", result.Restored,
		"skipped", result.Skipped,
		"stale", result.Stale,
		"interval_hours", result.IntervalHours,
	)
	return result, nil
}

type candidate struct {
	ID                     string
	CapabilityDomain       string
	Status                 string
	LastErrorCode          string
	ConfigRevision         int64
	DispatchRevision       int64
	FailureCount           int
	FailureStartedAt       sql.NullString
	NextHealthCheckAt      sql.NullString
	BalanceQueryEnabled    int
	BalanceQueryConfigJSON string
	LastHealthSuccessAt    sql.NullString
	NonAuthorizedInstance  bool
	ActivityAt             *time.Time
}

func (r *Runner) loadCandidates(ctx context.Context, now time.Time) ([]candidate, error) {
	nowText := now.Format(time.RFC3339Nano)
	rows, err := r.db.QueryContext(ctx, connectivityCandidateSQL, nowText, r.batchSize)
	if err != nil {
		return nil, fmt.Errorf("读取非对话账户连通性健康候选失败: %w", err)
	}
	defer rows.Close()
	output := make([]candidate, 0, r.batchSize)
	for rows.Next() {
		var item candidate
		var activityAt sql.NullTime
		if err := rows.Scan(
			&item.ID, &item.CapabilityDomain, &item.Status, &item.LastErrorCode,
			&item.ConfigRevision, &item.DispatchRevision,
			&item.FailureCount, &item.FailureStartedAt, &item.NextHealthCheckAt,
			&item.BalanceQueryEnabled, &item.BalanceQueryConfigJSON,
			&item.LastHealthSuccessAt, &item.NonAuthorizedInstance,
			&activityAt,
		); err != nil {
			return nil, fmt.Errorf("解码非对话账户连通性健康候选失败: %w", err)
		}
		if activityAt.Valid {
			value := activityAt.Time.UTC()
			item.ActivityAt = &value
		}
		output = append(output, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return output, nil
}

// connectivityCandidateSQL 选出所有到期且属于连接测试口径的账户：媒体域
// 与向量/重排域全部（向量/重排拆分设计 §7：新域恒连接测试），或 chat 域
// 只声明非对话形态的账户。对话生成形态账户留给 J1 模型检查，两者不重叠。
var connectivityCandidateSQL = `
SELECT a.id, a.capability_domain, a.status, COALESCE(a.last_error_code, ''),
  a.config_revision, a.dispatch_revision,
  a.health_check_failure_count, a.health_check_failure_started_at,
  a.next_health_check_at,
  a.balance_query_enabled, COALESCE(NULLIF(a.balance_query_config_json, ''), '{}'),
  a.last_health_success_at,
  (a.authorization_instance_authorization_id IS NULL AND a.authorization_instance_source_account_id IS NULL) AS non_authorized,
  ` + healthschedule.SQLActivityAt("a") + ` AS activity_at
FROM juhe_business.accounts a
LEFT JOIN juhe_business.accounts source ON source.id = a.authorization_instance_source_account_id AND source.deleted_at IS NULL
WHERE a.deleted_at IS NULL
  -- 授权实例跟随来源账户的后台自动探测总开关（总开关设计 §3）。
  AND (CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.background_probe_enabled ELSE COALESCE(source.background_probe_enabled, 1) END) = 1
  -- 恢复态（T261）：J1 冷却候选的形态白名单只含真实对话生成形态（chat/
  -- responses/messages/generate_content/interactions），形态归位的非对话
  -- 账户进入 temporary_unavailable / rate_limited 后 J1 不再圈定，恢复
  -- 探测由本通道承担；缺失会让恢复态账户既不自动恢复、也等不到 J1 的 7 天
  -- 观察终态，永久滞留。
  AND a.status IN ('active', 'pending_test', 'error', 'temporary_unavailable', 'rate_limited')
  -- J1 冷却栅栏期内不打（fence 未到期的恢复态账户仍归 J1 节奏，J2 不抢跑）。
  AND (a.cooldown_until IS NULL OR a.cooldown_until <= $1)
  AND (a.availability_schedule_gate IS NULL OR a.availability_schedule_gate = 1)
  AND (a.account_expires_at IS NULL OR a.account_expires_at > $1)
  AND (a.next_health_check_at IS NULL OR a.next_health_check_at <= $1
    OR (a.status = 'pending_test' AND a.last_health_check_at IS NULL))
  -- 正常 active 最近 1 小时成功跳过；active/error 超过 90 天活动停止过滤。
  -- pending_test、错误认证恢复态与恢复态不应用两条过滤（设计 §5.1 / D-141）。
  AND (a.status <> 'active' OR COALESCE(` + healthschedule.SQLRecentSuccess("a", "$1") + `, FALSE) = FALSE)
  AND (a.status NOT IN ('active', 'error') OR NOT ` + healthschedule.SQLActivityStopped("a", "$1") + `)
  -- 连接测试账户：媒体域与向量/重排域全部（向量/重排拆分设计 §7：新域恒
  -- 连接测试），或 chat 域只声明非对话形态的账户。
  AND (
    a.capability_domain IN ('video', 'audio', 'image', 'embedding', 'rerank')
    OR (
      a.capability_domain = 'chat'
      AND EXISTS (
        SELECT 1 FROM juhe_business.account_connections c
        JOIN juhe_business.account_endpoint_modes m ON m.connection_id = c.id
        WHERE c.account_id = CASE WHEN a.authorization_instance_authorization_id IS NULL
            THEN a.id ELSE a.authorization_instance_source_account_id END
          AND c.enabled = 1
      )
      AND NOT EXISTS (
        SELECT 1 FROM juhe_business.account_connections c
        JOIN juhe_business.account_endpoint_modes m ON m.connection_id = c.id
        WHERE c.account_id = CASE WHEN a.authorization_instance_authorization_id IS NULL
            THEN a.id ELSE a.authorization_instance_source_account_id END
          AND c.enabled = 1
          AND m.endpoint_mode IN ('chat_json', 'chat_sse', 'responses_json', 'responses_sse',
            'messages_json', 'messages_sse', 'generate_content_json', 'generate_content_sse',
            'interactions_json', 'interactions_sse')
      )
    )
  )
ORDER BY CASE WHEN a.status = 'pending_test' THEN 0 ELSE 1 END,
  a.next_health_check_at ASC NULLS FIRST,
  a.last_health_check_at ASC NULLS FIRST,
  a.created_at ASC, a.id ASC
LIMIT $2`

type outcomeKind int

const (
	outcomeSkipped outcomeKind = iota
	outcomeSuccess
	outcomeAuthFailed
	outcomeTransient
	outcomeRestored
	outcomeStale
)

type candidateResult struct {
	outcome outcomeKind
}

// upstreamLimiter 实现已收敛到共享包 upstreamlimit.Limiter（2026-11-22）：
// 与 J1/accountprobe 共用同一实现，本通道保留「每轮新建、探测预算外排队」
// 的持有语义。

func (r *Runner) processCandidate(ctx context.Context, item candidate, schedule healthSchedule, limiter *upstreamlimit.Limiter) candidateResult {
	account, err := r.reader.LoadAccountForTest(ctx, item.ID)
	if err != nil {
		r.logger.Warn("load connectivity health account failed", "account_id", item.ID, "error", err)
		return candidateResult{outcome: outcomeSkipped}
	}
	if account == nil || strings.TrimSpace(account.BoundGroupID) == "" {
		return candidateResult{outcome: outcomeSkipped}
	}
	systemAccountID := strings.TrimSpace(account.OwnerSystemAccountID)
	if systemAccountID == "" {
		systemAccountID = strings.TrimSpace(account.SystemAccountID)
	}
	candidateAccount, err := r.reader.LoadAccountForGroup(ctx, account.BoundGroupID, item.ID, systemAccountID)
	if err != nil {
		r.logger.Warn("load connectivity health probe candidate failed", "account_id", item.ID, "error", err)
		return candidateResult{outcome: outcomeSkipped}
	}
	view := proberepo.AssembleProbeView(account, candidateAccount)
	if view == nil {
		return candidateResult{outcome: outcomeSkipped}
	}
	modes := make([]string, 0, len(view.NormalizeEndpointModes))
	for mode := range view.NormalizeEndpointModes {
		modes = append(modes, string(mode))
	}
	if !usesConnectionTest(item.CapabilityDomain, modes) {
		return candidateResult{outcome: outcomeSkipped}
	}
	if _, _, ok := accountprobe.ConnectivityProbeModeForView(view); !ok {
		// 没有可用探测规格时必须落健康事实并推进 next_health_check_at，
		// 否则 pending_test（last_health_check_at IS NULL）会每个 tick 被重新
		// 选中，批量无规格账户可占满 candidate LIMIT 造成饥饿。状态不变，
		// 只记录明确错误码等待注册表/连接配置修复后重新评估。
		now := r.now().UTC()
		nextDue, _ := nextHealthCheckAt(now, schedule, nil, false, false)
		failureCount, failureStartedAt := nextFailureState(item, now, false)
		update := healthUpdate{
			now:              now,
			nextDue:          nextDue,
			errorCode:        "connectivity_probe_spec_missing",
			errorMessage:     boundedMessage("账户没有可用于连接测试的请求形态"),
			failureCount:     failureCount,
			failureStartedAt: failureStartedAt,
			currentStatus:    item.Status,
			currentLastError: item.LastErrorCode,
			configRevision:   item.ConfigRevision,
			dispatchRevision: item.DispatchRevision,
			transient:        true,
		}
		affected, err := r.applyUpdate(ctx, item.ID, update)
		if err != nil {
			r.logger.Warn("record missing connectivity probe spec failed", "account_id", item.ID, "error", err)
			return candidateResult{outcome: outcomeSkipped}
		}
		if affected == 0 {
			return candidateResult{outcome: outcomeStale}
		}
		r.logger.Warn("connectivity probe spec missing", "account_id", item.ID, "preset", view.ConnectionPresetCode)
		return candidateResult{outcome: outcomeTransient}
	}

	// 同上游限流（2026-11-22 用户裁决）：探测请求发起前按 base_url origin
	// 抢同源桶——同一上游并发 ≤ perUpstreamConcurrency，不同上游之间并行，
	// 防止几十个并发探测触发同一家上游限频/风控。
	upstreamSem := limiter.Bucket(upstreamlimit.Origin(view.BaseURL))
	select {
	case upstreamSem <- struct{}{}:
	case <-ctx.Done():
		return candidateResult{outcome: outcomeSkipped}
	}
	defer func() { <-upstreamSem }()

	probeStartedAt := r.now().UTC()
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	observation, probeErr := r.prober.ManualConnectivityDiagnostics(probeCtx, view, true)
	cancel()
	now := r.now().UTC()
	if probeErr != nil {
		// 调度器停机/调用方取消不写健康事实；探测自身超时按上游不可达记录，
		// 否则 pending_test 账户会因一次挂起永久停在待检查。
		if ctx.Err() != nil && errors.Is(probeErr, context.Canceled) {
			return candidateResult{outcome: outcomeSkipped}
		}
		r.logger.Warn("connectivity health probe failed", "account_id", item.ID, "error", probeErr)
		observation = &accountquality.ProbeObservation{
			Result: accountquality.ProbeResult{
				Success:   false,
				ErrorCode: "connectivity_probe_error",
				Message:   "连接测试执行失败：" + probeErr.Error(),
			},
			Evidence: accountquality.ProbeEvidence{Connectivity: true},
		}
	}
	if observation == nil {
		return candidateResult{outcome: outcomeSkipped}
	}

	statusCode := 0
	if observation.Result.StatusCode != nil {
		statusCode = *observation.Result.StatusCode
	}
	authFailure := statusCode == 401 || statusCode == 403
	// 恢复态（T261）的认证失败不降级：不写 error、不按认证失败 24h 顺延，
	// 与瞬态失败同样按 5 分钟节奏复测——状态机归 J1，本通道只代跑探测。
	effectiveAuthFailure := authFailure && !isRecoveryCandidateStatus(item.Status)
	success := observation.Result.Success
	failureCount, failureStartedAt := nextFailureState(item, now, success)
	nextDue, _ := nextHealthCheckAt(now, schedule, item.ActivityAt, success, effectiveAuthFailure)
	update := healthUpdate{
		now:              now,
		probeStartedAt:   probeStartedAt,
		nextDue:          nextDue,
		statusCode:       statusCode,
		errorCode:        strings.TrimSpace(observation.Result.ErrorCode),
		errorMessage:     boundedMessage(observation.Result.Message),
		traceID:          strings.TrimSpace(observation.Result.TraceID),
		failureCount:     failureCount,
		failureStartedAt: failureStartedAt,
		currentStatus:    item.Status,
		currentLastError: item.LastErrorCode,
		configRevision:   item.ConfigRevision,
		dispatchRevision: item.DispatchRevision,
	}
	switch {
	case success:
		update.success = true
		update.restore = item.Status == "pending_test" ||
			(item.Status == "error" && isConnectivityAuthError(item.LastErrorCode)) ||
			isRecoveryCandidateStatus(item.Status)
		// 余额自动探测意图：资格硬条件照常生效，首次成功（pre
		// last_health_success_at 为空）或激活/恢复场景（豁免「从未成功」判定）
		// 其一成立即写——与标准投影链 activation_success / health_success 语义对齐。
		update.scheduleBalanceProbe = balanceProbeIntent(item, update.restore)
	case effectiveAuthFailure:
		update.authFailure = true
		update.errorCode = firstNonEmpty(update.errorCode, "connectivity_auth_failed")
	case probeErr != nil || statusCode >= 500 || statusCode == 0:
		update.transient = true
		update.errorCode = firstNonEmpty(update.errorCode, "connectivity_upstream_unavailable")
	default:
		// 非认证的 4xx：只记录健康事实，不改调度状态。
		update.transient = true
		update.errorCode = firstNonEmpty(update.errorCode, "connectivity_probe_failed")
	}
	affected, err := r.applyUpdate(ctx, item.ID, update)
	if err != nil {
		r.logger.Warn("write connectivity health outcome failed", "account_id", item.ID, "error", err)
		return candidateResult{outcome: outcomeSkipped}
	}
	if affected == 0 {
		return candidateResult{outcome: outcomeStale}
	}
	if r.stateVersion != nil {
		bumpCtx, bumpCancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := r.stateVersion.BumpAccountState(bumpCtx, item.ID); err != nil {
			r.logger.Warn("bump account state version failed", "account_id", item.ID, "error", err)
		}
		bumpCancel()
	}
	// 账户健康事实写入成功后写小时条带；stale / 健康事实写入失败 / 无规格
	// 分支已在上面提前返回，不写条带。写入失败只 warn，不阻塞状态结果。
	r.recordHourlyOutcome(item.ID, view.ProviderCode, systemAccountID, update)
	switch {
	case update.restore:
		return candidateResult{outcome: outcomeRestored}
	case update.success:
		return candidateResult{outcome: outcomeSuccess}
	case update.authFailure:
		return candidateResult{outcome: outcomeAuthFailed}
	default:
		return candidateResult{outcome: outcomeTransient}
	}
}

func usesConnectionTest(domain string, modes []string) bool {
	return capabilitydomain.TestKindForAccount(domain, modes) == capabilitydomain.TestKindConnection
}

func isConnectivityAuthError(code string) bool {
	code = strings.TrimSpace(code)
	return code == "connectivity_auth_failed"
}

func nextFailureState(item candidate, now time.Time, success bool) (int, any) {
	if success {
		return 0, nil
	}
	count := item.FailureCount + 1
	if item.FailureStartedAt.Valid && strings.TrimSpace(item.FailureStartedAt.String) != "" {
		return count, item.FailureStartedAt.String
	}
	return count, now.Format(time.RFC3339Nano)
}

// isRecoveryCandidateStatus 判定恢复态（T261）：temporary_unavailable /
// rate_limited 的状态机归 J1 冷却体系，本通道对其只代跑探测——成功写恢复、
// 失败（含 401/403）只记健康事实 + 5 分钟复测，不改写状态机。
func isRecoveryCandidateStatus(status string) bool {
	return status == "temporary_unavailable" || status == "rate_limited"
}

type healthUpdate struct {
	now              time.Time
	probeStartedAt   time.Time
	nextDue          *time.Time
	statusCode       int
	errorCode        string
	errorMessage     string
	traceID          string
	failureCount     int
	failureStartedAt any
	currentStatus    string
	currentLastError string
	configRevision   int64
	dispatchRevision int64
	success          bool
	authFailure      bool
	transient        bool
	restore          bool
	// scheduleBalanceProbe 是成功结果附带写出的余额自动探测意图
	//（《AI账户上游余额查询设计》§7 规则 1：首次成功健康检查在同一条件写入
	// 保存 balance_query_next_refresh_at）。只在 success 分支生效。
	scheduleBalanceProbe bool
}

// balanceProbeIntent 判定成功结果是否附带余额自动探测意图，镜像 accounthealth
// 投影链 shouldScheduleBalanceAutoDetection 的完整条件（《AI账户上游余额查询
// 设计》§7）：资格硬条件——非授权实例（账户唯一形态即 API Key）、用户未开启余额查询
// （enabled=0 且配置为空对象；空串与 '{}' 同为「未配置」口径，候选 SQL 已
// COALESCE(NULLIF…)，函数层再兜一次）——照常生效，激活/恢复也必须满足；
// 机会条件——首次成功（pre-update last_health_success_at 为空）或激活/恢复
// 场景（pending_test 激活、认证失败恢复）其一成立，后者豁免「从未成功」判定、
// 对齐标准链 activation_success 的既有语义。探针成功本身已隐含凭据可解密且
// 存在可用 Key（探测请求已发出），无需重复解密校验；无 Key/不支持上游的收口
// 由 balance-detect worker 执行核（ExecuteAccountBalanceQuery）兜底。
func balanceProbeIntent(item candidate, restore bool) bool {
	if !item.NonAuthorizedInstance || item.BalanceQueryEnabled != 0 {
		return false
	}
	if cfg := strings.TrimSpace(item.BalanceQueryConfigJSON); cfg != "" && cfg != "{}" {
		return false
	}
	if strings.TrimSpace(item.LastHealthSuccessAt.String) == "" {
		return true
	}
	return restore
}

func (r *Runner) applyUpdate(ctx context.Context, accountID string, update healthUpdate) (int64, error) {
	query, params := buildHealthUpdate(accountID, update)
	result, err := r.db.ExecContext(ctx, query, params...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// recordHourlyOutcome 把已落账户健康事实的连通性观测写入小时条带。条带写入
// 是 best-effort：缺席跳过，失败只 warn，不影响账户状态与调度结果。
func (r *Runner) recordHourlyOutcome(accountID, providerCode, systemAccountID string, update healthUpdate) {
	if r.hourly == nil {
		return
	}
	systemAccountID = strings.TrimSpace(systemAccountID)
	if systemAccountID == "" {
		r.logger.Warn("skip connectivity health hourly strip without system account", "account_id", accountID)
		return
	}
	observation := HourlyObservation{
		AccountID:       accountID,
		ProviderCode:    strings.TrimSpace(providerCode),
		SystemAccountID: systemAccountID,
		ObservedAt:      update.now.UTC(),
		OutcomeID:       fmt.Sprintf("connectivity:%d", update.now.UTC().UnixNano()),
		Success:         update.success,
		StatusCode:      update.statusCode,
		ErrorCode:       update.errorCode,
		ErrorMessage:    update.errorMessage,
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := r.hourly.RecordConnectivityHourly(writeCtx, observation); err != nil {
		r.logger.Warn("write connectivity health hourly strip failed", "account_id", accountID, "error", err)
	}
}

// buildHealthUpdate 生成健康事实写入语句：基础事实对全部结果都写；成功
// 额外写 last_health_success_at，并在待测试/连通性认证失败恢复场景回到
// active；认证失败写 error 且不写冷却；网络/5xx/其他 4xx 只记录事实。
// 状态写入始终带 status/config_revision/dispatch_revision CAS，避免覆盖
// 并发编辑或调度状态迁移。
func buildHealthUpdate(accountID string, update healthUpdate) (string, []any) {
	nowText := update.now.Format(time.RFC3339Nano)
	var nextDue any
	if update.nextDue != nil && !update.nextDue.IsZero() {
		nextDue = update.nextDue.UTC().Format(time.RFC3339Nano)
	}
	sets := []string{
		"last_health_check_at = $1",
		"next_health_check_at = $2",
		"last_health_check_status_code = $3",
		"last_health_check_error_code = $4",
		"last_health_check_error_message = $5",
		"last_health_check_trace_id = $6",
		"health_check_failure_count = $7",
		"health_check_failure_started_at = $8",
		"updated_at = $9",
	}
	params := []any{
		nowText,
		nextDue,
		nullableInt(update.statusCode),
		nullableText(update.errorCode),
		nullableText(update.errorMessage),
		nullableText(update.traceID),
		update.failureCount,
		update.failureStartedAt,
		nowText,
	}
	if update.success {
		sets = append(sets, "last_health_success_at = $10")
		params = append(params, nowText)
		if update.scheduleBalanceProbe {
			sets = append(sets, "balance_query_next_refresh_at = "+fmt.Sprint("$", len(params)+1))
			params = append(params, nowText)
		}
		if update.currentStatus == "pending_test" || update.restore || isConnectivityAuthError(update.currentLastError) {
			// status 参数号必须动态：意图列在前面按 len(params)+1 追加，硬编码
			// 会在「意图 + 恢复」组合（新账户 pending_test 首次成功的常态路径）
			// 下参数错位。
			sets = append(sets,
				"status = "+fmt.Sprint("$", len(params)+1),
				"schedulable = 1",
				"cooldown_until = NULL",
				"last_error_code = NULL",
				"last_error_message = NULL",
				"last_error_trace_id = NULL",
			)
			params = append(params, "active")
			if isRecoveryCandidateStatus(update.currentStatus) {
				// 恢复态（T261）恢复成功时同步清 J1 冷却复测观察窗残留，避免
				// 页面展示陈旧失败计数、以及日后状态再入 J1 体系时 fence 混入
				// 旧 generation。
				sets = append(sets,
					"cooldown_retest_failure_count = 0",
					"cooldown_retest_observation_started_at = NULL",
					"cooldown_retest_generation = NULL",
					"cooldown_retest_last_at = NULL",
					"cooldown_retest_last_status_code = NULL",
				)
			}
		}
	} else if update.authFailure {
		sets = append(sets,
			"status = $10",
			"schedulable = 0",
			"cooldown_until = NULL",
			"last_error_code = $11",
			"last_error_message = $12",
			"last_error_trace_id = NULL",
		)
		params = append(params, "error", "connectivity_auth_failed", nullableText(update.errorMessage))
	}
	guard := len(params)
	query := "UPDATE juhe_business.accounts SET " + strings.Join(sets, ", ") +
		" WHERE id = $" + fmt.Sprint(guard+1) +
		" AND deleted_at IS NULL AND status = $" + fmt.Sprint(guard+2) +
		" AND config_revision = $" + fmt.Sprint(guard+3) +
		" AND dispatch_revision = $" + fmt.Sprint(guard+4)
	params = append(params, accountID, update.currentStatus, update.configRevision, update.dispatchRevision)
	if !update.success {
		probeStartedAt := update.probeStartedAt.UTC()
		if probeStartedAt.IsZero() {
			probeStartedAt = update.now.UTC()
		}
		successColumn := healthschedule.SQLTimestamp("last_health_success_at")
		query += " AND (" + successColumn + " IS NULL OR " + successColumn + " <= $" + fmt.Sprint(guard+5) + "::timestamptz)"
		params = append(params, probeStartedAt)
	}
	return query, params
}

type healthSchedule struct {
	Interval time.Duration
}

var connectivityScheduleQuery = `SELECT key, value_json FROM juhe_business.system_settings
		 WHERE system_account_id = 'sys_admin'
		   AND key IN ('accountHealthCheckIntervalHours')`

func (r *Runner) loadSchedule(ctx context.Context) healthSchedule {
	schedule := healthSchedule{Interval: DefaultInterval}
	rows, err := r.db.QueryContext(ctx, connectivityScheduleQuery)
	if err != nil {
		r.logger.Warn("read account health schedule failed; using defaults", "error", err)
		return schedule
	}
	defer rows.Close()
	values := map[string]int{}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			continue
		}
		var value int
		if json.Unmarshal([]byte(raw), &value) == nil {
			values[key] = value
		}
	}
	if hours, ok := values["accountHealthCheckIntervalHours"]; ok && hours >= 1 && hours <= 168 {
		schedule.Interval = time.Duration(hours) * time.Hour
	}
	return schedule
}

func nextHealthCheckAt(now time.Time, schedule healthSchedule, activityAt *time.Time, success, authFailure bool) (*time.Time, bool) {
	if !success && !authFailure {
		// 瞬态失败固定按最多 5 分钟复测：jitter 只用于正常周期/认证失败的
		// 打散，叠加到 5 分钟上限上会把“最多 5 分钟”放大到设置上限。
		delay := schedule.Interval
		if delay > transientRetryDelay {
			delay = transientRetryDelay
		}
		if delay < time.Minute {
			delay = time.Minute
		}
		next := now.Add(delay)
		return &next, false
	}
	if success {
		return healthschedule.NextSuccessAt(schedule.Interval, activityAt, now)
	}
	interval := healthschedule.NormalizeBase(schedule.Interval)
	next := now.Add(schedulejitter.Delay(interval))
	return &next, false
}

func nullableText(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableInt(value int) any {
	if value == 0 {
		return nil
	}
	return value
}

func boundedMessage(value string) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) <= 1000 {
		return value
	}
	return string(runes[:1000]) + "…"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
