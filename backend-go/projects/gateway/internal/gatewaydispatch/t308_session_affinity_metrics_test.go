package gatewaydispatch

// T308：会话-账户命中率指标的行为回归。hit/miss 只对 claim 前已有绑定的
// 既有会话（expectedOwnerEstablished=true）采样，且每次最终成功结算闭包
// 恰好计一次；新会话首次请求的 claim 占位不进入分母。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

const (
	sessionAffinityHitMetric  = "juhe_ai_gateway_session_affinity_account_hit_total"
	sessionAffinityMissMetric = "juhe_ai_gateway_session_affinity_account_miss_total"
)

// sessionAffinityMetricValue 从进程指标面读取指定计数器当前值（按 service
// 标签求和）。计数为单调累计，测试用前后差值断言单次结算的增量。
func sessionAffinityMetricValue(t *testing.T, metric string) float64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	gatewayusage.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/__aisys__/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics scrape status = %d", recorder.Code)
	}
	total := 0.0
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		if index := strings.IndexByte(name, '{'); index >= 0 {
			name = name[:index]
		}
		if name != metric {
			continue
		}
		value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil {
			t.Fatalf("parse %s value %q: %v", metric, fields[len(fields)-1], err)
		}
		total += value
	}
	return total
}

func sessionAffinityMetricDelta(t *testing.T, metric string, fn func()) float64 {
	t.Helper()
	before := sessionAffinityMetricValue(t, metric)
	fn()
	return sessionAffinityMetricValue(t, metric) - before
}

func t308RebindClosure(established bool, expectedOwner, newOwner string) func() {
	port := &fakeAffinity{}
	return newConfirmSessionAffinityRebindFunc(port, context.Background(), "aff-t308", expectedOwner, newOwner,
		established, false, false, false, true, AffinityScope{}, AuditCapture{})
}

func TestT308EstablishedSessionHitCountedOncePerSettlement(t *testing.T) {
	hitDelta := sessionAffinityMetricDelta(t, sessionAffinityHitMetric, func() {
		closure := t308RebindClosure(true, "a", "a")
		if closure == nil {
			t.Fatal("established same-owner settlement must not be nil")
		}
		closure()
	})
	if hitDelta != 1 {
		t.Fatalf("established same-owner hit delta = %v, want 1", hitDelta)
	}
	missDelta := sessionAffinityMetricDelta(t, sessionAffinityMissMetric, func() {
		t308RebindClosure(true, "a", "a")()
	})
	if missDelta != 0 {
		t.Fatalf("established same-owner must not count miss, delta = %v", missDelta)
	}
}

func TestT308EstablishedSessionMissCountedOncePerSettlement(t *testing.T) {
	missDelta := sessionAffinityMetricDelta(t, sessionAffinityMissMetric, func() {
		closure := t308RebindClosure(true, "a", "b")
		if closure == nil {
			t.Fatal("established owner-change settlement must not be nil")
		}
		closure()
	})
	if missDelta != 1 {
		t.Fatalf("established owner-change miss delta = %v, want 1", missDelta)
	}
	hitDelta := sessionAffinityMetricDelta(t, sessionAffinityHitMetric, func() {
		t308RebindClosure(true, "a", "b")()
	})
	if hitDelta != 0 {
		t.Fatalf("established owner-change must not count hit, delta = %v", hitDelta)
	}
}

func TestT308NewSessionNotSampled(t *testing.T) {
	hitDelta := sessionAffinityMetricDelta(t, sessionAffinityHitMetric, func() {
		t308RebindClosure(false, "a", "a")()
	})
	if hitDelta != 0 {
		t.Fatalf("new-session same-owner must not count hit, delta = %v", hitDelta)
	}
	missDelta := sessionAffinityMetricDelta(t, sessionAffinityMissMetric, func() {
		t308RebindClosure(false, "a", "b")()
	})
	if missDelta != 0 {
		t.Fatalf("new-session owner-change must not count miss, delta = %v", missDelta)
	}
}

func TestT308EachSettlementInvocationCountsExactlyOnce(t *testing.T) {
	hitDelta := sessionAffinityMetricDelta(t, sessionAffinityHitMetric, func() {
		closure := t308RebindClosure(true, "a", "a")
		closure()
		closure()
	})
	if hitDelta != 2 {
		t.Fatalf("two settlement invocations hit delta = %v, want 2", hitDelta)
	}
}
