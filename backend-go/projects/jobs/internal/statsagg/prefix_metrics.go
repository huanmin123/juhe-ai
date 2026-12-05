package statsagg

import (
	"github.com/huanminabc/juhe-ai/backend-go-platform/prommetrics"
)

// 前缀刷新任务的可观测面（jobs /__aisys__/metrics）：
//   - dirty_rows：本轮结束后到期待刷新脏行数（积压，不含未来日期推迟行）；
//   - dirty_deferred_rows：min_changed_date > today 的推迟行数（未来日桶待并入）；
//   - dirty_lag_days：最早到期脏日期距今天数（滞后）；
//   - refresh_duration_seconds：单轮刷新耗时；
//   - refreshed_rows_total：累计重算行数（含全量补与增量）；
//   - full_rebuilds_total：累计全量重建 scope 数（启动补缺/缺锚点回退）；
//   - incomplete_scopes：启动完整性检查后仍缺行的 scope 数；
//   - verify_drift_scopes：启动校验中 P(d)-P(d-1) 与日桶增量不一致的 scope 数；
//   - last_success_timestamp_seconds：最近一轮成功刷新的完成时间；
//   - refresh_failures_total：刷新任务失败轮数。
//
// 指标无标签，避免 scope_id 等高基数维度进入注册表。
var prefixMetrics struct {
	dirtyRows     prommetrics.GaugeVec
	dirtyDeferred prommetrics.GaugeVec
	dirtyLag      prommetrics.GaugeVec
	duration      prommetrics.HistogramVec
	rowsTotal     prommetrics.CounterVec
	fullRebuilds  prommetrics.CounterVec
	incomplete    prommetrics.GaugeVec
	driftScopes   prommetrics.GaugeVec
	lastSuccess   prommetrics.GaugeVec
	failuresTotal prommetrics.CounterVec
	bound         bool
}

// prefixMetricsBoundRegistry 记录当前句柄绑定的 registry；测试内多次 run
// 会创建新 registry，不能沿用旧的全局 bound 位。
var prefixMetricsBoundRegistry *prommetrics.Registry

// BindUsageScopePrefixMetrics 把前缀任务指标注册到 jobs 进程唯一 registry。
// 同一 registry 重复绑定直接返回；换 registry 时重建句柄，避免全局 bound 位
// 把后续进程的指标绑到已丢弃的 registry。
func BindUsageScopePrefixMetrics(registry *prommetrics.Registry) {
	if registry == nil || (prefixMetrics.bound && prefixMetricsBoundRegistry == registry) {
		return
	}
	if prefixMetrics.bound {
		prefixMetrics = struct {
			dirtyRows     prommetrics.GaugeVec
			dirtyDeferred prommetrics.GaugeVec
			dirtyLag      prommetrics.GaugeVec
			duration      prommetrics.HistogramVec
			rowsTotal     prommetrics.CounterVec
			fullRebuilds  prommetrics.CounterVec
			incomplete    prommetrics.GaugeVec
			driftScopes   prommetrics.GaugeVec
			lastSuccess   prommetrics.GaugeVec
			failuresTotal prommetrics.CounterVec
			bound         bool
		}{}
	}
	prefixMetricsBoundRegistry = registry
	labels := []string{}
	prefixMetrics.dirtyRows = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_dirty_rows",
		"Due usage_scope_daily_prefix dirty scopes (min_changed_date <= today) after one refresh run.", nil, labels)
	prefixMetrics.dirtyDeferred = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_dirty_deferred_rows",
		"Deferred usage_scope_daily_prefix dirty scopes (min_changed_date > today) after one refresh run.", nil, labels)
	prefixMetrics.dirtyLag = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_dirty_lag_days",
		"Days between today and the oldest dirty date after one refresh run.", nil, labels)
	prefixMetrics.duration = prommetrics.NewHistogramVec(registry,
		"juhe_ai_usage_scope_prefix_refresh_duration_seconds",
		"Usage scope prefix refresh run duration.", nil, labels,
		[]float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10})
	prefixMetrics.rowsTotal = prommetrics.NewCounterVec(registry,
		"juhe_ai_usage_scope_prefix_refreshed_rows_total",
		"Cumulative usage scope prefix rows recomputed (full rebuild plus incremental refresh).", nil, labels)
	prefixMetrics.fullRebuilds = prommetrics.NewCounterVec(registry,
		"juhe_ai_usage_scope_prefix_full_rebuilds_total",
		"Cumulative usage scope prefix full rebuilds (startup completeness, missing anchor, or window fallback).", nil, labels)
	prefixMetrics.incomplete = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_incomplete_scopes",
		"Scopes still missing prefix rows after the startup completeness pass.", nil, labels)
	prefixMetrics.driftScopes = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_verify_drift_scopes",
		"Scopes whose daily prefix deltas disagree with usage_stats_daily during startup verification.", nil, labels)
	prefixMetrics.lastSuccess = prommetrics.NewGaugeVec(registry,
		"juhe_ai_usage_scope_prefix_last_success_timestamp_seconds",
		"Unix timestamp of the last successful usage scope prefix refresh run.", nil, labels)
	prefixMetrics.failuresTotal = prommetrics.NewCounterVec(registry,
		"juhe_ai_usage_scope_prefix_refresh_failures_total",
		"Usage scope prefix refresh runs that failed before completing.", nil, labels)
	prefixMetrics.bound = true
}

// RecordUsageScopePrefixMetrics 记录一轮刷新结果；未绑定 registry 时为空操作。
func RecordUsageScopePrefixMetrics(result PrefixRefreshResult) {
	if !prefixMetrics.bound {
		return
	}
	prefixMetrics.dirtyRows.WithLabelValues().Set(float64(result.DirtyRemaining))
	prefixMetrics.dirtyDeferred.WithLabelValues().Set(float64(result.DirtyDeferred))
	prefixMetrics.dirtyLag.WithLabelValues().Set(float64(result.DirtyLagDays))
	prefixMetrics.duration.WithLabelValues().Observe(float64(result.DurationMs) / 1000)
	// 完整性/漂移只在真正执行过启动校验时更新；普通增量轮没有 Verify 结果，
	// 不能把上一轮暴露的缺口用默认 0 覆盖掉。
	if result.Verified {
		prefixMetrics.incomplete.WithLabelValues().Set(float64(result.MissingAnchors))
		prefixMetrics.driftScopes.WithLabelValues().Set(float64(result.VerifyDriftScopes))
	}
	if result.Rows > 0 {
		prefixMetrics.rowsTotal.WithLabelValues().Add(float64(result.Rows))
	}
	if result.FullRebuilds > 0 {
		prefixMetrics.fullRebuilds.WithLabelValues().Add(float64(result.FullRebuilds))
	}
	if result.FinishedAtUnix > 0 {
		prefixMetrics.lastSuccess.WithLabelValues().Set(float64(result.FinishedAtUnix))
	}
}

// RecordUsageScopePrefixFailure 记录一次未完成的刷新；失败轮不覆盖脏行/
// 滞后 gauge，避免零值结果把真实积压掩盖成 0。
func RecordUsageScopePrefixFailure() {
	if !prefixMetrics.bound {
		return
	}
	prefixMetrics.failuresTotal.WithLabelValues().Inc()
}
