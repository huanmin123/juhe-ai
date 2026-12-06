package gatewayusage

import (
	"strconv"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/version"
)

func TestBuildInfoMetric(t *testing.T) {
	t.Setenv("JUHE_AI_INSTANCE_ID", "gw-build-info-test")
	metrics := newPrometheusMetrics()
	render := metrics.gatherText()
	for _, want := range []string{
		"juhe_ai_build_info{",
		`instance_id="gw-build-info-test"`,
		`service="juhe-ai"`,
		`version="` + version.Version + `"`,
		`commit="` + version.Commit + `"`,
		`schema_revision="` + strconv.FormatInt(contracts.SchemaRevision, 10) + `"`,
		"} 1",
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("build_info missing %q in:\n%s", want, render)
		}
	}
}

// Golden shapes locked against
// Node 归档 shared/prometheus-metrics.ts
// (archive moved out of the repo; retrievable from git history). Rendering
// now comes from client_golang (via the platform prommetrics wrapper), so the
// bucket `le` label trails the family labels instead of joining their
// alphabetical sort; names, label sets, values and HELP/TYPE lines stay
// frozen.
//
// client_golang counters cannot be reset, so every test drives an isolated
// instance (independent registry) instead of the former global reset seam.

func TestClassifyHTTPMetricRouteGolden(t *testing.T) {
	golden := map[string]HTTPMetricRouteGroup{
		"/__aisys__/metrics":        HTTPMetricRouteObservability,
		"/health":                   HTTPMetricRouteHealth,
		"/__aisys__/health":         HTTPMetricRouteHealth,
		"/__aisys__/api/health":     HTTPMetricRouteHealth,
		"/__aipublic__":             HTTPMetricRoutePublicAPI,
		"/__aipublic__/v1/whatever": HTTPMetricRoutePublicAPI,
		"/__aisys__":                HTTPMetricRouteManagement,
		"/":                         HTTPMetricRouteGateway,
		"/v1":                       HTTPMetricRouteGateway,
		"/v1/chat/completions":      HTTPMetricRouteGateway,
		"/vX/unknown":               HTTPMetricRouteOther,
	}
	for path, want := range golden {
		if got := ClassifyHTTPMetricRoute(path); got != want {
			t.Errorf("ClassifyHTTPMetricRoute(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestHTTPMetricsStatReadDuration(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.recordStatReadDuration("stats/account-usage", 0.15)
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_stats_read_duration_seconds_bucket{endpoint="stats/account-usage",service="juhe-ai",le="0.1"} 0`,
		`juhe_ai_stats_read_duration_seconds_bucket{endpoint="stats/account-usage",service="juhe-ai",le="0.2"} 1`,
		`juhe_ai_stats_read_duration_seconds_sum{endpoint="stats/account-usage",service="juhe-ai"} 0.15`,
		`juhe_ai_stats_read_duration_seconds_count{endpoint="stats/account-usage",service="juhe-ai"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
}

// TestHTTPMetricsAccountConcurrencyWait 锁定 C308-8 并发槽短等观测：零等待
// 不产生序列；正等待同时产出按出口分类的计数与时长直方图。
func TestHTTPMetricsAccountConcurrencyWait(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.recordAccountConcurrencyWait(0, "acquired")
	if render := metrics.gatherText(); strings.Contains(render, "juhe_ai_gateway_account_concurrency_waits_total{") {
		t.Fatalf("零等待不得产生计数序列:\n%s", render)
	}
	metrics.recordAccountConcurrencyWait(240, "concurrency_exhausted")
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_account_concurrency_waits_total{outcome="concurrency_exhausted",service="juhe-ai"} 1`,
		`juhe_ai_gateway_account_concurrency_wait_ms_bucket{service="juhe-ai",le="240"} 1`,
		`juhe_ai_gateway_account_concurrency_wait_ms_sum{service="juhe-ai"} 240`,
		`juhe_ai_gateway_account_concurrency_wait_ms_count{service="juhe-ai"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
}

// TestHTTPMetricsT315Counters 锁定 64 次截断阶段与容量等待出口计数（T315）。
func TestHTTPMetricsT315Counters(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.recordRequestAttemptLimitExhausted("capacity_wait")
	metrics.recordCapacityWaitExit("reset_beyond_wall")
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_request_attempt_limit_exhausted_total{service="juhe-ai",stage="capacity_wait"} 1`,
		`juhe_ai_gateway_capacity_wait_exits_total{reason="reset_beyond_wall",service="juhe-ai"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
}

func TestHTTPMetricsRequestLifecycle(t *testing.T) {
	metrics := newPrometheusMetrics()
	request := metrics.startRequest("/v1/chat/completions", "POST", 1_000)
	if request == nil {
		t.Fatal("gateway request must be measured")
	}
	render := metrics.gatherText()
	if !strings.Contains(render, `juhe_ai_http_requests_in_flight{method="POST",route_group="gateway",service="juhe-ai",version="`+version.Version+`"} 1`) {
		t.Fatalf("in-flight gauge missing after start:\n%s", render)
	}
	metrics.finishRequest(request, intPtr(200), HTTPMetricOutcomeCompleted, 2_500, HTTPMetricFailureScopeNone)
	render = metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_http_requests_total{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `"} 1`,
		`juhe_ai_http_request_duration_seconds_bucket{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `",le="1"} 0`,
		`juhe_ai_http_request_duration_seconds_bucket{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `",le="2"} 1`,
		`juhe_ai_http_request_duration_seconds_bucket{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `",le="+Inf"} 1`,
		`juhe_ai_http_request_duration_seconds_sum{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `"} 1.5`,
		`juhe_ai_http_request_duration_seconds_count{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="` + version.Version + `"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
	// series 归零常驻（client_golang gauge 语义，不删除）。
	if !strings.Contains(render, `juhe_ai_http_requests_in_flight{method="POST",route_group="gateway",service="juhe-ai",version="`+version.Version+`"} 0`) {
		t.Fatalf("in-flight gauge must drain to a resident zero series:\n%s", render)
	}
	// Double finish stays single-shot.
	metrics.finishRequest(request, intPtr(500), HTTPMetricOutcomeCompleted, 3_000, HTTPMetricFailureScopeNone)
	if !strings.Contains(metrics.gatherText(), `juhe_ai_http_requests_total{failure_scope="none",method="POST",outcome="completed",route_group="gateway",service="juhe-ai",status_class="2xx",version="`+version.Version+`"} 1`) {
		t.Fatal("double finish must not double count")
	}
}

func TestHTTPMetricsFiveHundredDefaultsToGatewayScope(t *testing.T) {
	metrics := newPrometheusMetrics()
	request := metrics.startRequest("/v1/models", "GET", 0)
	metrics.finishRequest(request, intPtr(503), HTTPMetricOutcomeCompleted, 10, HTTPMetricFailureScopeNone)
	render := metrics.gatherText()
	if !strings.Contains(render, `juhe_ai_http_requests_total{failure_scope="gateway",method="GET",outcome="completed",route_group="gateway",service="juhe-ai",status_class="5xx",version="`+version.Version+`"} 1`) {
		t.Fatalf("5xx must default to gateway failure scope:\n%s", render)
	}
}

func TestHTTPMetricsAbortKeepsScopeNone(t *testing.T) {
	metrics := newPrometheusMetrics()
	request := metrics.startRequest("/v1/chat/completions", "POST", 0)
	metrics.finishRequest(request, nil, HTTPMetricOutcomeAborted, 5, HTTPMetricFailureScopeNone)
	render := metrics.gatherText()
	if !strings.Contains(render, `juhe_ai_http_requests_total{failure_scope="none",method="POST",outcome="aborted",route_group="gateway",service="juhe-ai",status_class="unknown",version="`+version.Version+`"} 1`) {
		t.Fatalf("abort contract mismatch:\n%s", render)
	}
}

func TestHTTPMetricsObservabilityRouteNotMeasured(t *testing.T) {
	metrics := newPrometheusMetrics()
	if request := metrics.startRequest("/__aisys__/metrics", "GET", 0); request != nil {
		t.Fatal("observability route must not be measured")
	}
	if strings.Contains(metrics.gatherText(), "juhe_ai_http_requests_in_flight{") {
		t.Fatal("observability route leaked into the gauges")
	}
}

func TestRecordGatewayUpstreamFailureMetric(t *testing.T) {
	metrics := newPrometheusMetrics()
	HTTPMetrics{}.recordUpstreamFailureOn(metrics, FailureClassTransport, intPtr(429), MetricReasonRateLimit)
	HTTPMetrics{}.recordUpstreamFailureOn(metrics, FailureClassTransport, nil, MetricReasonTimeout)
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_upstream_failures_total{failure_class="transport",reason_class="rate_limit",service="juhe-ai",status_class="4xx"} 1`,
		`juhe_ai_gateway_upstream_failures_total{failure_class="transport",reason_class="timeout",service="juhe-ai",status_class="unknown"} 1`,
		`juhe_ai_gateway_upstream_failure_metrics_enabled{service="juhe-ai"} 1`,
		`juhe_ai_gateway_upstream_failure_reason_metrics_enabled{service="juhe-ai"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
	// Node 兼容族删除契约：http_failure_scope_metrics_enabled 不再输出。
	if strings.Contains(render, "juhe_ai_http_failure_scope_metrics_enabled") {
		t.Fatal("deleted Node-compat family must not render")
	}
}

func TestRecordGatewayFirstOutputMetric(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.recordFirstOutput(2_500, "POST")
	metrics.recordFirstOutput(-1, "POST") // invalid, dropped
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_first_output_duration_seconds_bucket{method="POST",service="juhe-ai",le="5"} 1`,
		`juhe_ai_gateway_first_output_duration_seconds_count{method="POST",service="juhe-ai"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("render missing %q:\n%s", want, render)
		}
	}
}

func TestNormalizeHTTPMetricMethodGolden(t *testing.T) {
	golden := map[string]string{
		"get": "GET", "POST": "POST", "PATCH": "PATCH", "TRACE": "OTHER", "": "OTHER",
	}
	for input, want := range golden {
		if got := normalizeHTTPMetricMethod(input); got != want {
			t.Errorf("normalizeHTTPMetricMethod(%q) = %q, want %q", input, got, want)
		}
	}
}

func intPtr(value int) *int { return &value }
