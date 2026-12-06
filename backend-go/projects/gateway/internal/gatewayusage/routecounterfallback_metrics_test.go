package gatewayusage

import (
	"strings"
	"testing"
)

// TestRouteCounterFallbackMetricFamily：Redis 动态路由计数器降级计数器接入
// 既有 registry（策略路由设计 §3，/__aisys__/metrics 曝光面）。实例方法驱动
// 计数、初始不渲染子序列；mode 仅有界两值，标签按字母序与固定 service 常量
// 标签合并渲染。
func TestRouteCounterFallbackMetricFamily(t *testing.T) {
	metrics := newPrometheusMetrics()
	const family = "juhe_ai_gateway_route_counter_fallback_total"
	baseline := metrics.gatherText()
	if strings.Contains(baseline, family) {
		t.Fatalf("family %s must stay absent before the first event", family)
	}
	metrics.recordRouteCounterFallback("round-robin")
	metrics.recordRouteCounterFallback("weighted")
	metrics.recordRouteCounterFallback("weighted")
	text := metrics.gatherText()
	if !strings.Contains(text, family) {
		t.Fatalf("family %s missing from exposition after events", family)
	}
	for _, fragment := range []string{
		`juhe_ai_gateway_route_counter_fallback_total{mode="round-robin",service="juhe-ai"} 1`,
		`juhe_ai_gateway_route_counter_fallback_total{mode="weighted",service="juhe-ai"} 2`,
	} {
		if !strings.Contains(text, fragment) {
			t.Fatalf("exposition missing %q in:\n%s", fragment, text)
		}
	}
}

// TestRecordGatewayRouteCounterFallbackMetricExport：导出包装驱动进程单例
// （gatewayrouting 的指标缝默认绑定该导出函数，此处只验证调用路径不 panic
// 且家族被注册；client_golang 计数器不可重置，不做数值断言）。
func TestRecordGatewayRouteCounterFallbackMetricExport(t *testing.T) {
	RecordGatewayRouteCounterFallbackMetric("round-robin")
	if text := MetricsHandler(); text == nil {
		t.Fatal("metrics handler must stay available")
	}
	if !strings.Contains(prometheusDefault.gatherText(), "juhe_ai_gateway_route_counter_fallback_total") {
		t.Fatal("exported wrapper must register the family on the process singleton")
	}
}
