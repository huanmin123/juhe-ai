package statsagg

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/prommetrics"
)

func TestUsageScopePrefixMetricsExposeBacklogAndLag(t *testing.T) {
	// 进程单例只绑定一次；测试使用独立 registry 验证指标名与取值渲染。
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
	registry := prommetrics.NewRegistry()
	BindUsageScopePrefixMetrics(registry)
	RecordUsageScopePrefixMetrics(PrefixRefreshResult{
		DirtyRemaining:    7,
		DirtyDeferred:     2,
		DirtyLagDays:      2,
		Rows:              70,
		DurationMs:        1500,
		FullRebuilds:      3,
		IncompleteScopes:  4,
		MissingAnchors:    2,
		VerifyDriftScopes: 1,
		Verified:          true,
		FinishedAtUnix:    1767225600,
	})
	RecordUsageScopePrefixFailure()
	text, err := registry.GatherText()
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"juhe_ai_usage_scope_prefix_dirty_rows 7",
		"juhe_ai_usage_scope_prefix_dirty_deferred_rows 2",
		"juhe_ai_usage_scope_prefix_dirty_lag_days 2",
		"juhe_ai_usage_scope_prefix_refresh_duration_seconds_count 1",
		"juhe_ai_usage_scope_prefix_refreshed_rows_total 70",
		"juhe_ai_usage_scope_prefix_full_rebuilds_total 3",
		"juhe_ai_usage_scope_prefix_incomplete_scopes 2",
		"juhe_ai_usage_scope_prefix_verify_drift_scopes 1",
		"juhe_ai_usage_scope_prefix_last_success_timestamp_seconds 1.7672256e+09",
		"juhe_ai_usage_scope_prefix_refresh_failures_total 1",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("缺少指标 %q:\n%s", expected, text)
		}
	}
	// 普通增量轮不执行 Verify，不得用默认 0 覆盖启动校验暴露的缺口。
	RecordUsageScopePrefixMetrics(PrefixRefreshResult{DirtyRemaining: 0, DirtyDeferred: 0})
	text, err = registry.GatherText()
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"juhe_ai_usage_scope_prefix_dirty_rows 0",
		"juhe_ai_usage_scope_prefix_dirty_deferred_rows 0",
		"juhe_ai_usage_scope_prefix_incomplete_scopes 2",
		"juhe_ai_usage_scope_prefix_verify_drift_scopes 1",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("缺少指标 %q:\n%s", expected, text)
		}
	}
}
