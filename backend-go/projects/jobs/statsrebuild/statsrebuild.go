// Package statsrebuild 是 jobs 模块的受控导出面：统计缓存离线重建编排
// （BUG-0182）。它只编排 internal/statsagg 的既有聚合与窗口刷新实现——
// 聚合口径、消费水位推进语义、窗口阶段全部复用 Aggregator /
// WindowRefresher，自身不含第二套口径 SQL；唯一消费方是 maintenance CLI
// 的 rebuild-usage-stats 子命令（基线受控例外登记见
// docs/architecture/Go三项目架构基线.md §2 与
// scripts/regression/go-project-boundary-regression.mjs 白名单）。
//
// 重建语义（对齐 BUG-0182 记载的 Node rebuild-usage-stats 归档脚本）：
//  0. 离线校验（CheckJobsOffline）：background_job_leases 存在未过期租约或
//     background_task_runs 在活动回看窗口内有心跳痕迹时拒绝（jobs 是统计
//     结果表唯一在线写入方），先于任何清空动作，零副作用；
//  1. 清空统计缓存面（本包 rebuildClearedStatsTables 清单，全部是
//     statsagg 实际写入的 usage 派生结果表）并重置 stats_job_state 中
//     usage_stats_aggregation（聚合游标回零重放）与
//     usage_quota_hourly_windows_expiry（配额小时窗 expiry 游标）两行；
//  2. 从 usage_records 逐批重放聚合（AggregateUsageStatsBatch，批间各自
//     提交，中断后重跑本编排即重新清空并从零重放）；
//  3. 重放排干后运行 WindowRefresher.RunStages 全部七个窗口/排行阶段
//     （授权范围窗口阶段已随日摘要直读退役；usage_scope_range_windows 阶段
//     已随 revision 44 表退役移除）
//     （usage_rank_snapshots、overview/model/error rank windows、
//     ai_performance_summary_windows），使统计缓存面在
//     一次离线执行内回到与在线收敛一致的状态（system metrics 任务族已于
//     2026-10-14 监控改造删除，不在重放阶段内）；
//  4. 绝不写业务库（juhe_business 只读）；usage_records 源表只写统计消费
//     水位列（把 usage_stats_aggregated_at 归零，见下），其余列只读。
//
// dirty 队列处置（显式契约，见 BUG-0182 验收记录；2026-10-17 起两表在线
// 消费方为窗口刷新 job 的同日增量轮，见 BUG-0327）：
//   - usage_overview_dirty_scopes / ai_performance_summary_dirty_system_accounts：
//     重放会再生标记，但窗口阶段已在同一次执行内按当前口径全量重建，标记
//     失去语义——完成路径末尾清空；
//   - usage_quota_hourly_window_dirty_scopes：保留重放再生的标记。离线不重刷
//     配额小时窗（增量路径消费这些标记即可把清空后的
//     usage_quota_hourly_windows 补建），
//     恢复在线后的首轮 usage-quota-hourly-windows-refresh 负责补齐；
//   - account_quality_dirty_accounts：保留（gateway 账号质量刷新按它重算
//     account_quality_scores，重放已为其再生标记）。
//
// 空源语义：usage_records 无可重放记录时（首批即空），历史统计明确放弃，
// 后续从新请求重新累计，正常完成（不作为错误）。
//
// 吞吐：BatchSize 默认 1000（钳 1..10000）、MaxBatches 默认 1000
// （钳 1..10000）；单轮达到批数上限时返回 Drained=false，由调用方提示
// 再次执行完成重建。批上限与在线聚合 job 同量级（50000 → 10000，T194）：
// 单批事务内的授权摘要已按输出行键预聚合，继续放大批次只会拉长事务持锁与
// WAL 窗口，收益有限。
package statsrebuild

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/statsagg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/sqldialect"
	"github.com/huanminabc/juhe-ai/backend-go-platform/statsprefix"
)

// bind 复用平台方言改写（statsagg.Dialect.bind 的共享实现，导出面不可引用
// 非导出方法）。
func bind(_ bool, query string) string {
	return sqldialect.BindSQL(query)
}

// 吞吐参数默认值与钳制边界。历史 Node 脚本缺省为 2000/50000（BUG-0182）；
// 2026-11-09 起默认下调到 1000、上限对齐在线聚合 job 的 10000，缩短单批
// 事务持锁与 WAL 窗口。
const (
	DefaultBatchSize  = 1000
	MinBatchSize      = 1
	MaxBatchSize      = 10000
	DefaultMaxBatches = 1000
	MinMaxBatches     = 1
	MaxMaxBatches     = 10000
)

// rebuildClearedStatsTables 是重建清空的统计结果表清单（以 statsagg 实际
// 写入面为准，rg 求证于 internal/statsagg 的 aggregate.go / upserts.go /
// stages_rank.go / stages_window_snapshots.go / stages_quota.go / dirty_scopes.go）。
// 只允许出现 stats 库结果表；usage_records 源表与业务库表绝不可加入。
var rebuildClearedStatsTables = []string{
	// usage_stats 汇总 + 5 时间桶（upsertUsageStatsTotals / upsertUsageStatsTimeBucket）
	"usage_stats_totals",
	"usage_stats_minute",
	"usage_stats_hourly",
	"usage_stats_daily",
	"usage_stats_weekly",
	"usage_stats_monthly",
	// usage_model_*（upsertUsageModelEntries）
	"usage_model_minute",
	"usage_model_hourly",
	"usage_model_daily",
	"usage_model_weekly",
	"usage_model_monthly",
	// usage_error_*（upsertUsageErrorEntries）
	"usage_error_minute",
	"usage_error_hourly",
	"usage_error_daily",
	"usage_error_weekly",
	"usage_error_monthly",
	// usage_latency_*（upsertUsageLatencyEntries）
	"usage_latency_minute",
	"usage_latency_hourly",
	"usage_latency_daily",
	"usage_latency_weekly",
	"usage_latency_monthly",
	// 账户质量/健康（upsertAccountQualityEntries / upsertAccountHealthEntries）
	"account_quality_minute_stats",
	"account_health_hourly",
	// 授权消耗日摘要（upsertAuthorizationUsageReportRows）
	"authorization_team_usage_summary_daily",
	"authorization_user_usage_summary_daily",
	// 排行快照（stages_rank.go）
	"usage_rank_snapshots",
	// 派生窗口（stages_window_snapshots.go）
	"ai_performance_summary_windows",
	"usage_overview_summary_windows",
	"usage_overview_trend_windows",
	"usage_model_rank_windows",
	"usage_error_rank_windows",
	// 滚动累计前缀（statsprefix；重放排干后由本包回填）
	"usage_scope_daily_prefix",
	"usage_scope_daily_prefix_dirty",
	// 配额小时窗结果（stages_quota.go；离线不重刷，恢复在线后补建，见包注释）
	"usage_quota_hourly_windows",
}

// rebuildResetJobStateNames 是重建时删除的 stats_job_state 游标行
// （scope_type='global', scope_id=”）：聚合游标回零重放 + 配额小时窗
// expiry 游标回零（其窗口表已清空，游标必须一并归零，否则 PG 增量路径
// 只会从旧水位向前补建）。其余 stats_job_state 行（client-ip 聚合游标、
// 排行刷新水位、配额刷新失败记录等）不动：client-ip 统计面不在本次重建
// 范围，水位行会因源表水位变化自然失效重刷。
var rebuildResetJobStateNames = []string{
	"usage_stats_aggregation",
	"usage_quota_hourly_windows_expiry",
}

// completionClearedDirtyTables 在窗口阶段全量重建完成后清空的脏队列
// （离线重建已在同一执行内按当前口径全量重建窗口，标记失去语义；在线
// 消费方是窗口刷新 job 的同日增量轮，见 BUG-0327；保留只会误导排障）。
// 前缀脏表不在此列：Backfill 已按「今日及以前且无未来日桶」清理，残留行
// 是未来/混合日期标记，清空会让未来日桶永久失去并入触发。
var completionClearedDirtyTables = []string{
	"usage_overview_dirty_scopes",
	"ai_performance_summary_dirty_system_accounts",
}

// Options 承载一次离线重建的依赖与吞吐参数。导出面不暴露 internal 类型：
// 窗口阶段结果用本包 WindowStageRun 承载。
type Options struct {
	// DB 是 stats 库句柄：传含 juhe_usage/juhe_stats/juhe_business schema
	// 的 PostgreSQL 连接。
	DB *sql.DB
	// Clock 解析统计时区；nil 时从业务库 system_settings 读取
	// usageStatsTimezone（与 statsverify.LoadUsageStatsTimezone 同源）。
	Clock statsagg.StatsTimezoneProvider
	// BusinessDB 是业务库句柄：PG 与 stats 同池时可留 nil（缺省复用 DB）。
	BusinessDB *sql.DB
	// Now 注入当前时间（测试用）；nil 时取 time.Now。
	Now func() time.Time
	// BatchSize/MaxBatches 吞吐参数；非零值按边界钳制，零值用默认。
	BatchSize  int
	MaxBatches int
	// Logf 接收进度输出；nil 时静默。
	Logf func(format string, args ...any)
	// AllowHistoryLoss 允许在 usage_records 保留窗口短于统计历史时继续重建。
	// 默认拒绝：重建会先清空统计面，只回放当前 raw，早于 raw 最旧日期的
	// 统计历史将永久丢失（DR-35）。
	AllowHistoryLoss bool
}

// WindowStageRun 是窗口阶段执行记录的导出面形态（内部对齐
// statsagg.UsageRankStageRun）。
type WindowStageRun struct {
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs"`
}

// Result 汇总一次重建执行的报告面（maintenance CLI 原样编码为 JSON）。
type Result struct {
	Dialect    string `json:"dialect"`
	BatchSize  int    `json:"batchSize"`
	MaxBatches int    `json:"maxBatches"`
	// ClearedTables 是清空阶段实际执行 DELETE 的统计结果表（含完成阶段
	// 清理的两个脏队列表）。
	ClearedTables []string `json:"clearedTables"`
	// ResetJobStates 是删除的 stats_job_state 游标行 job_name。
	ResetJobStates []string `json:"resetJobStates"`
	Batches        int      `json:"batches"`
	ProcessedRows  int      `json:"processedRows"`
	// Drained 表示重放已排干（usage_records 全部消费）。false = 达到
	// MaxBatches 上限，统计缓存处于部分重建状态，需再次执行完成。
	Drained bool `json:"drained"`
	// EmptySource 表示无可重放历史记录（首批即空）：历史统计放弃，后续
	// 从新请求重新累计。
	EmptySource bool `json:"emptySource"`
	// RawOldest / StatsOldest 是重建前的覆盖边界（usage_records 最旧记录
	// 日期 / usage_stats_daily 最早统计日期），供运维判断重建会丢掉多少历史。
	RawOldest   string `json:"rawOldest,omitempty"`
	StatsOldest string `json:"statsOldest,omitempty"`
	// HistoryLossAllowed 表示本次重建确实会丢弃 raw 覆盖之前的历史统计，
	// 且调用方显式传了 AllowHistoryLoss。
	HistoryLossAllowed bool             `json:"historyLossAllowed"`
	WindowStages       []WindowStageRun `json:"windowStages"`
	DurationMs         int64            `json:"durationMs"`
}

// ErrJobsNotOffline 是离线校验未通过（检测到 jobs 活动痕迹）的哨兵错误：
// Rebuild 在清空任何表之前拒绝，零副作用；CLI 据此映射专用退出码。
var ErrJobsNotOffline = errors.New("jobs 未离线")

// ErrHistoryLoss 是历史覆盖校验未通过的哨兵错误：usage_records 的保留窗口
// 短于既有统计历史，重建会先清空统计面、只回放 raw，早于 raw 最旧日期的
// 历史统计将永久丢失。默认拒绝，调用方须显式 AllowHistoryLoss 才继续。
var ErrHistoryLoss = errors.New("重建会丢失 usage_records 保留窗口之前的历史统计")

// rebuildCoverage 读取重建前的两条边界：usage_records 最旧记录时间与
// usage_stats_daily 最早统计日期。空串表示该侧没有数据。
func rebuildCoverage(ctx context.Context, db *sql.DB) (rawOldest, statsOldest string, err error) {
	var raw, stats sql.NullString
	if err := db.QueryRowContext(ctx, bind(true, `SELECT MIN(created_at) FROM juhe_usage.usage_records`)).Scan(&raw); err != nil {
		return "", "", fmt.Errorf("读取 usage_records 最旧记录失败: %w", err)
	}
	if err := db.QueryRowContext(ctx, bind(true, `SELECT MIN(stat_date) FROM juhe_stats.usage_stats_daily`)).Scan(&stats); err != nil {
		return "", "", fmt.Errorf("读取 usage_stats_daily 最早统计失败: %w", err)
	}
	return strings.TrimSpace(raw.String), strings.TrimSpace(stats.String), nil
}

// statsHistoryPredatesRaw 判断统计面是否覆盖了 raw 保留窗口之前的日期。
// 日期取前 10 字符（YYYY-MM-DD）做字典序比较；raw 为空而统计非空时视为
// 会丢全部历史。
func statsHistoryPredatesRaw(statsOldest, rawOldest string) bool {
	statsDay := datePrefix(statsOldest)
	if statsDay == "" {
		return false
	}
	rawDay := datePrefix(rawOldest)
	if rawDay == "" {
		return true
	}
	return statsDay < rawDay
}

func datePrefix(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 10 {
		return value
	}
	return value[:10]
}

// jobsOfflineActivityWindow 是离线校验的任务活动回看窗口：jobs 存活时调度
// 任务最短节拍为 60s（usage-hot-window-refresh），窗口内必然留下
// background_task_runs 心跳痕迹；进程停止后等待至多一个窗口即可通过。
// 方向偏保守——误拒只是让运维稍等重试，漏放（jobs 活着放行重建）才会造成
// 统计结果面混写。
const jobsOfflineActivityWindow = 5 * time.Minute

// CheckJobsOffline 校验 jobs 已停止（统计结果表唯一在线写入方）。任一命中
// 即返回包裹 ErrJobsNotOffline 的错误——
//  1. background_job_leases 存在 lease_until > now 的未过期租约（任务运行中）；
//  2. background_task_runs 存在 heartbeat_at 在活动回看窗口内的行（运行心跳
//     或刚结束的任务；空闲期任务不持租约，单点租约检查不可靠，双信号把漏放
//     概率压到“jobs 存活却整个窗口无任何调度活动”以下）。
//
// 时间戳为写入方 UTC RFC3339 毫秒文本（taskruns.FormatInstant 同形），经
// statsagg.ParseRFC3339Instant 解析后按时刻比较，不可解析的旧行不参与判定；
// 空表视为离线。前提：执行重建的机器与 jobs 同源时钟（当前单机部署成立；
// 多机部署需改用数据库时钟重估）。
func CheckJobsOffline(ctx context.Context, db *sql.DB, now time.Time) error {
	dialect := statsagg.Dialect{}
	var maxLeaseUntil, maxHeartbeat sql.NullString
	if err := db.QueryRowContext(ctx, bind(true,
		`SELECT max(lease_until) FROM `+dialect.StatsTable("background_job_leases"),
	)).Scan(&maxLeaseUntil); err != nil {
		return fmt.Errorf("读取后台任务租约失败: %w", err)
	}
	if err := db.QueryRowContext(ctx, bind(true,
		`SELECT max(heartbeat_at) FROM `+dialect.StatsTable("background_task_runs"),
	)).Scan(&maxHeartbeat); err != nil {
		return fmt.Errorf("读取后台任务运行心跳失败: %w", err)
	}
	if maxLeaseUntil.Valid {
		if until, ok := statsagg.ParseRFC3339Instant(maxLeaseUntil.String); ok && until.After(now) {
			return fmt.Errorf("%w：background_job_leases 存在未过期租约（lease_until=%s，剩余约 %s）。jobs 是统计结果表唯一在线写入方，请先停止 jobs 再重试",
				ErrJobsNotOffline, maxLeaseUntil.String, until.Sub(now).Round(time.Second))
		}
	}
	if maxHeartbeat.Valid {
		if heartbeat, ok := statsagg.ParseRFC3339Instant(maxHeartbeat.String); ok && now.Sub(heartbeat) < jobsOfflineActivityWindow {
			return fmt.Errorf("%w：background_task_runs 最近活动心跳 %s（约 %s 前，回看窗口 %s）。jobs 是统计结果表唯一在线写入方，请先停止 jobs 并等待活动滑出窗口后重试",
				ErrJobsNotOffline, maxHeartbeat.String, now.Sub(heartbeat).Round(time.Second), jobsOfflineActivityWindow)
		}
	}
	return nil
}

// Rebuild 执行一次离线重建编排。返回值总是可编码的报告；错误仅在离线校验
// 拒绝（ErrJobsNotOffline，零副作用）、清空、聚合或窗口阶段执行失败时返回。
// 达到批数上限不是错误（Drained=false）。
func Rebuild(ctx context.Context, options Options) (Result, error) {
	dialect := statsagg.Dialect{}
	startedAt := nowFunc(options.Now)
	result := Result{
		Dialect:        dialectName(dialect),
		BatchSize:      clampInt(options.BatchSize, DefaultBatchSize, MinBatchSize, MaxBatchSize),
		MaxBatches:     clampInt(options.MaxBatches, DefaultMaxBatches, MinMaxBatches, MaxMaxBatches),
		ClearedTables:  append([]string{}, rebuildClearedStatsTables...),
		ResetJobStates: append([]string{}, rebuildResetJobStateNames...),
	}
	logf := options.Logf
	if options.DB == nil {
		return Result{}, errors.New("统计缓存重建缺少 stats 库句柄")
	}
	clock := options.Clock
	if clock == nil {
		businessDB := options.BusinessDB
		if businessDB == nil {
			businessDB = options.DB
		}
		clock = settingsTimezoneSource{db: businessDB}
	}

	// 0. 离线校验：检测到 jobs 活动痕迹（未过期租约/近期任务心跳）时拒绝，
	// 先于任何清空动作，零副作用。
	if err := CheckJobsOffline(ctx, options.DB, startedAt); err != nil {
		return Result{}, err
	}

	// 0b. 历史覆盖校验（DR-35）：重建只回放当前 usage_records，早于其最旧
	// 记录的统计历史会被清空后永久丢失。raw 覆盖短于统计面时默认拒绝，
	// 必须先人工确认（AllowHistoryLoss）或先扩大 raw 保留窗口。
	rawOldest, statsOldest, coverageErr := rebuildCoverage(ctx, options.DB)
	if coverageErr != nil {
		return Result{}, coverageErr
	}
	result.RawOldest = rawOldest
	result.StatsOldest = statsOldest
	historyLoss := statsHistoryPredatesRaw(statsOldest, rawOldest)
	result.HistoryLossAllowed = historyLoss && options.AllowHistoryLoss
	if historyLoss && !options.AllowHistoryLoss {
		return result, fmt.Errorf("%w（统计最早 %s，usage_records 最旧 %s）；确认可丢弃该段历史后加 --allow-history-loss 重跑", ErrHistoryLoss, statsOldest, rawOldest)
	}

	// 1. 清空统计缓存面 + 重置游标（单事务：半清空状态不可见）。
	if err := clearStatsSurface(ctx, options.DB, dialect, logf); err != nil {
		return Result{}, fmt.Errorf("清空统计缓存面失败: %w", err)
	}

	// 2. 从 usage_records 逐批重放聚合（每批独立事务提交，复用
	// statsagg 消费水位推进语义）。
	aggregator := &statsagg.Aggregator{
		DB:         options.DB,
		Dialect:    dialect,
		Clock:      clock,
		BusinessDB: options.BusinessDB,
		Now:        options.Now,
	}
	for batch := 1; batch <= result.MaxBatches; batch++ {
		// 离线重建批预算放宽（15 分钟）：单批展开的表族 UPSERT 语句量随
		// batch-size 线性放大，跨网段 RTT 下默认 60s 预算会在几百行批上截断，
		// 事务回滚导致游标不推进、重建永远无法推进。在线聚合不传 TimeBudget
		// 仍走 60s 默认，不受影响。
		processed, err := aggregator.AggregateUsageStatsBatch(ctx, statsagg.AggregateOptions{
			BatchSize:  result.BatchSize,
			TimeBudget: 15 * time.Minute,
		})
		if err != nil {
			return Result{}, fmt.Errorf("统计聚合第 %d 批失败: %w", batch, err)
		}
		result.Batches = batch
		result.ProcessedRows += processed
		if logf != nil {
			logf("统计聚合批次 %d/%d 处理 %d 行（累计 %d 行）", batch, result.MaxBatches, processed, result.ProcessedRows)
		}
		if processed == 0 {
			result.Drained = true
			result.EmptySource = batch == 1
			break
		}
		if processed < result.BatchSize {
			result.Drained = true
			break
		}
	}

	// 3. 排干后全量重建窗口/排行阶段；未排干（达到上限）时保持部分重建
	// 状态返回，由调用方提示续跑。
	if result.Drained {
		refresher := &statsagg.WindowRefresher{
			DB:         options.DB,
			Dialect:    dialect,
			Clock:      clock,
			BusinessDB: options.BusinessDB,
			Now:        options.Now,
		}
		windowResult, err := refresher.RunStages(ctx, nil, statsagg.RefreshOptions{})
		if err != nil {
			return Result{}, fmt.Errorf("统计窗口阶段刷新失败: %w", err)
		}
		result.WindowStages = make([]WindowStageRun, 0, len(windowResult.Stages)+1)
		for _, stage := range windowResult.Stages {
			result.WindowStages = append(result.WindowStages, WindowStageRun{Name: stage.Name, DurationMs: stage.DurationMs})
		}
		// 前缀不参与 RunStages（其增量源是专用脏表，不适用 watermark skip），
		// 在统计桶与窗口重建完成后从日桶全量回填。
		prefixStarted := time.Now()
		timezone, err := clock.StatsTimezone(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("解析统计时区失败: %w", err)
		}
		updatedAt := statsagg.FormatRFC3339Millis(nowFunc(options.Now))
		timeKeys, err := statsagg.UsageStatsTimeKeysFor(updatedAt, timezone)
		if err != nil {
			return Result{}, fmt.Errorf("解析重建日期失败: %w", err)
		}
		prefixStore := statsprefix.NewStore(options.DB)
		if _, err := prefixStore.Backfill(ctx, timeKeys.StatDate, updatedAt); err != nil {
			return Result{}, fmt.Errorf("统计前缀回填失败: %w", err)
		}
		result.WindowStages = append(result.WindowStages, WindowStageRun{Name: "usage_scope_daily_prefix", DurationMs: time.Since(prefixStarted).Milliseconds()})
		if err := clearCompletionDirtyQueues(ctx, options.DB, dialect); err != nil {
			return Result{}, fmt.Errorf("清理已完成窗口脏队列失败: %w", err)
		}
	}
	result.DurationMs = nowFunc(options.Now).Sub(startedAt).Milliseconds()
	return result, nil
}

// clearStatsSurface 在单事务内清空全部统计结果表并重置游标行。
func clearStatsSurface(ctx context.Context, db *sql.DB, dialect statsagg.Dialect, logf func(format string, args ...any)) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range rebuildClearedStatsTables {
		if _, err := tx.ExecContext(ctx, clearTableSQL(dialect, table)); err != nil {
			return fmt.Errorf("DELETE FROM %s: %w", dialect.StatsTable(table), err)
		}
		if logf != nil {
			logf("已清空统计结果表 %s", dialect.StatsTable(table))
		}
	}
	// 统计消费水位回零：水位列是统计管线的消费标记（BUG-0345），重建后必须
	// 让它重新等于「全部待消费」，否则重放一条都读不到，重建结果会是空统计面。
	// 这是本编排对源表唯一的写：只动统计自己的水位列，不碰任何业务列。
	if _, err := tx.ExecContext(ctx, bind(true, `UPDATE juhe_usage.usage_records SET usage_stats_aggregated_at = NULL`)); err != nil {
		return fmt.Errorf("重置 usage_records 统计消费水位失败: %w", err)
	}
	if logf != nil {
		logf("已重置 usage_records 统计消费水位（usage_stats_aggregated_at）")
	}
	args := make([]any, 0, len(rebuildResetJobStateNames))
	for _, jobName := range rebuildResetJobStateNames {
		args = append(args, jobName)
	}
	if _, err := tx.ExecContext(ctx, resetJobStateSQL(dialect), args...); err != nil {
		return fmt.Errorf("重置 stats_job_state 游标失败: %w", err)
	}
	if logf != nil {
		logf("已重置 stats_job_state 游标：%v", rebuildResetJobStateNames)
	}
	return tx.Commit()
}

// clearTableSQL 生成单表清空语句（PG 形态带 juhe_stats. 前缀并经 $n 改写；
// 独立成纯函数供语句形态断言测试核对）。
func clearTableSQL(dialect statsagg.Dialect, table string) string {
	return bind(true, `DELETE FROM `+dialect.StatsTable(table))
}

// resetJobStateSQL 生成游标重置语句（形态契约同上）。
func resetJobStateSQL(dialect statsagg.Dialect) string {
	return bind(true, `DELETE FROM `+dialect.StatsTable("stats_job_state")+`
		WHERE scope_type = 'global' AND scope_id = ''
		  AND job_name IN (`+placeholders(len(rebuildResetJobStateNames))+`)`)
}

// clearCompletionDirtyQueues 清空窗口全量重建后已无语义的脏队列。
func clearCompletionDirtyQueues(ctx context.Context, db *sql.DB, dialect statsagg.Dialect) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range completionClearedDirtyTables {
		if _, err := tx.ExecContext(ctx, bind(true, `DELETE FROM `+dialect.StatsTable(table))); err != nil {
			return fmt.Errorf("DELETE FROM %s: %w", dialect.StatsTable(table), err)
		}
	}
	return tx.Commit()
}

// settingsTimezoneSource 是默认统计时区源：业务库 system_settings 的
// usageStatsTimezone（与 statsverify.LoadUsageStatsTimezone 同一查询语义；
// 不 import statsverify——它是 internal 包，此处只保留读模型）。
type settingsTimezoneSource struct {
	db *sql.DB
}

func (s settingsTimezoneSource) StatsTimezone(ctx context.Context) (*time.Location, error) {
	table := "juhe_business.system_settings"
	var rawValue sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM `+table+
		` WHERE system_account_id = 'sys_admin' AND key = 'usageStatsTimezone' LIMIT 1`).Scan(&rawValue)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("系统设置缺少 usageStatsTimezone")
	}
	if err != nil {
		return nil, fmt.Errorf("读取 usageStatsTimezone 失败: %w", err)
	}
	if !rawValue.Valid || rawValue.String == "" {
		return nil, errors.New("系统设置缺少 usageStatsTimezone")
	}
	var value string
	if err := json.Unmarshal([]byte(rawValue.String), &value); err != nil {
		return nil, fmt.Errorf("系统设置 usageStatsTimezone 无效: %w", err)
	}
	location, err := time.LoadLocation(value)
	if err != nil {
		return nil, fmt.Errorf("统计时区不存在：%s", value)
	}
	return location, nil
}

// placeholders 生成 n 个逗号分隔的 `?` 占位符（经 Dialect.bind 转成 PG
// 连续编号 $n），与 internal/statsagg 同名 helper 语义一致（该符号不导出，
// 此处按值复制以避免为导出而改动既有包）。
func placeholders(count int) string {
	result := ""
	for index := 0; index < count; index++ {
		if index > 0 {
			result += ", "
		}
		result += "?"
	}
	return result
}

func clampInt(value, defaultValue, minValue, maxValue int) int {
	if value == 0 {
		return defaultValue
	}
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

func dialectName(statsagg.Dialect) string {
	return "postgres"
}

func nowFunc(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
