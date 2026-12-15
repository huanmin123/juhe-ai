package gatewayusage

import (
	"strings"
	"testing"
)

// T312：Key 模型前台许可的结算结果与失败计数族启动即暴露全部有界零值序列，
// 标签只接受枚举值，未知值收敛到 unknown / other，避免高基数或敏感值进入指标。
func TestT312KeyModelPermitMetricsExposedWithBoundedLabels(t *testing.T) {
	metrics := newPrometheusMetrics()
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="complete_success",service="juhe-ai"} 0`,
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="upstream_not_complete",service="juhe-ai"} 0`,
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="unknown",service="juhe-ai"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_failed"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_lost"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="precommit_release_failed"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="release_failed"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="main_probe_fence_write_failed"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="failure_intent_write_failed"} 0`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="other"} 0`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("启动零值序列缺失 %q:\n%s", want, render)
		}
	}

	metrics.recordKeyModelPermitSettlement("complete_success")
	metrics.recordKeyModelPermitSettlement("upstream_not_complete")
	metrics.recordKeyModelPermitSettlement("unknown")
	metrics.recordKeyModelPermitSettlement("capability-hash-should-not-leak")
	metrics.recordKeyModelPermitFailure("renew_failed")
	metrics.recordKeyModelPermitFailure("renew_lost")
	metrics.recordKeyModelPermitFailure("deployment-secret-should-not-leak")
	metrics.recordKeyModelPermitFailure("release_failed")
	render = metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="complete_success",service="juhe-ai"} 1`,
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="upstream_not_complete",service="juhe-ai"} 1`,
		`juhe_ai_gateway_key_model_permit_settlements_total{outcome="unknown",service="juhe-ai"} 2`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_failed"} 1`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="renew_lost"} 1`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="release_failed"} 1`,
		`juhe_ai_gateway_key_model_permit_failures_total{service="juhe-ai",stage="other"} 1`,
	} {
		if !strings.Contains(render, want) {
			t.Fatalf("计数断言缺失 %q:\n%s", want, render)
		}
	}
	if strings.Contains(render, "capability-hash-should-not-leak") ||
		strings.Contains(render, "deployment-secret-should-not-leak") {
		t.Fatalf("未知标签值必须收敛，不得进入指标:\n%s", render)
	}
}
