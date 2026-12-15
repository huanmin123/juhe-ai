package gatewayusage

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// T351 审计/操作日志写租约（F3/F4 keeper）与持久化失败指标面测试：
// 六个族进程启动即注册、不依赖首条记录；流级子序列按 cmd 装配注入出现
// （F4 关闭态整体缺席，不造零值假序列）；lease_valid / renew_age_seconds
// 抓取时计算，读注入的 keeper 访问器；计数打点经 keeper / reviver / producer
// 观察者进入本包。client_golang 注册不可撤销，测试绑定独立 Registry 的实例
// 构造（同 auditdrop 既有模式）。渲染文本的标签顺序依赖 client_golang 按
// 标签名字典序输出（result < service < stream）。

// metricLine 返回渲染文本中精确匹配一行的内容（缺行返回空串）。
func metricLine(render, line string) string {
	for _, candidate := range strings.Split(render, "\n") {
		if candidate == line {
			return candidate
		}
	}
	return ""
}

// metricValue 按行前缀解析指标数值（不依赖文本渲染是否使用科学计数法）。
func metricValue(render, prefix string) (float64, bool) {
	for _, candidate := range strings.Split(render, "\n") {
		if !strings.HasPrefix(candidate, prefix+" ") {
			continue
		}
		fields := strings.Fields(candidate)
		if len(fields) != 2 {
			return 0, false
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return 0, false
		}
		return value, true
	}
	return 0, false
}

// TestLogWriterMetricFamiliesZeroValuedAfterWiring 覆盖零值暴露契约：
// audit 流恒装配（F3 producer 恒存在），persist_failures 的 audit 子序列
// 启动即存在；probe / 计数观察者注入后六族全量出现；operation 流子序列
// 只随 F4 装配出现。
func TestLogWriterMetricFamiliesZeroValuedAfterWiring(t *testing.T) {
	metrics := newPrometheusMetrics()

	// 装配前：audit 持久化失败零值序列已存在（不依赖首条记录）。
	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_log_writer_persist_failures_total{result="error",service="juhe-ai",stream="audit"} 0`,
		`juhe_ai_log_writer_persist_failures_total{result="panic",service="juhe-ai",stream="audit"} 0`,
	} {
		if metricLine(render, want) == "" {
			t.Fatalf("装配前 audit 持久化失败零值序列缺失: %q\n%s", want, render)
		}
	}
	// 其余族在装配前不出现任何序列（client_golang 无子序列的族不渲染）。
	for _, family := range []string{
		"juhe_ai_log_writer_lease_valid",
		"juhe_ai_log_writer_lease_renew_age_seconds",
		"juhe_ai_log_writer_lease_renew_failures_total",
		"juhe_ai_log_writer_lease_lost_total",
		"juhe_ai_log_writer_lease_revives_total",
	} {
		if strings.Contains(render, family) {
			t.Fatalf("装配前不得输出 %s 序列:\n%s", family, render)
		}
	}

	// 模拟 cmd 装配：audit 流全量注入 + operation 流计数观察者与持久化
	// 观察者（probe 由 F4 keeper 存在时注入，这里同场景注入）。
	newLogWriterLeaseMetricsOn(metrics, "audit")
	newLogWriterLeaseReviveMetricsOn(metrics, "audit")
	newLogWriterLeaseMetricsOn(metrics, "operation")
	newLogWriterLeaseReviveMetricsOn(metrics, "operation")
	newOperationLogPersistFailureObserverOn(metrics)
	held := true
	renewedAt := time.Now()
	metrics.setLogWriterLeaseProbe("audit", func() bool { return held }, func() time.Time { return renewedAt })
	metrics.setLogWriterLeaseProbe("operation", func() bool { return held }, func() time.Time { return renewedAt })

	render = metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="audit"} 1`,
		`juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="operation"} 1`,
		`juhe_ai_log_writer_lease_renew_failures_total{service="juhe-ai",stream="audit"} 0`,
		`juhe_ai_log_writer_lease_renew_failures_total{service="juhe-ai",stream="operation"} 0`,
		`juhe_ai_log_writer_lease_lost_total{service="juhe-ai",stream="audit"} 0`,
		`juhe_ai_log_writer_lease_lost_total{service="juhe-ai",stream="operation"} 0`,
		`juhe_ai_log_writer_lease_revives_total{result="error",service="juhe-ai",stream="audit"} 0`,
		`juhe_ai_log_writer_lease_revives_total{result="success",service="juhe-ai",stream="audit"} 0`,
		`juhe_ai_log_writer_lease_revives_total{result="error",service="juhe-ai",stream="operation"} 0`,
		`juhe_ai_log_writer_lease_revives_total{result="success",service="juhe-ai",stream="operation"} 0`,
		`juhe_ai_log_writer_persist_failures_total{result="error",service="juhe-ai",stream="operation"} 0`,
		`juhe_ai_log_writer_persist_failures_total{result="panic",service="juhe-ai",stream="operation"} 0`,
	} {
		if metricLine(render, want) == "" {
			t.Fatalf("装配后零值序列缺失: %q\n%s", want, render)
		}
	}
	// renew_age 注入时刻即上次成功续租时刻，抓取值应为 0 附近的小数。
	// 按数值判定而非十进制前缀，避免极小正数被渲染为科学计数法（T369）。
	const renewAgePrefix = `juhe_ai_log_writer_lease_renew_age_seconds{service="juhe-ai",stream="audit"}`
	age, ok := metricValue(render, renewAgePrefix)
	if !ok || age < 0 || age >= 1 {
		t.Fatalf("renew_age 注入后应接近 0（解析值 %v，存在 %v）:\n%s", age, ok, render)
	}
	renewedAt = time.Now().Add(-2 * time.Second)
	oldAge, ok := metricValue(metrics.gatherText(), renewAgePrefix)
	if !ok || oldAge < 1 {
		t.Fatalf("renew_age 超过 1 秒必须被判定为超阈值（解析值 %v，存在 %v）:\n%s", oldAge, ok, metrics.gatherText())
	}
}

// TestLogWriterLeaseMetricsCounters 覆盖计数打点：续租失败、放弃所有权、
// 复活成功/失败、持久化 error/panic 各自计数 +1，成功持久化（ok）不计。
func TestLogWriterLeaseMetricsCounters(t *testing.T) {
	metrics := newPrometheusMetrics()

	auditObserver := newLogWriterLeaseMetricsOn(metrics, "audit")
	auditObserver.ObserveLeaseRenewFailure()
	auditObserver.ObserveLeaseRenewFailure()
	auditObserver.ObserveLeaseLost()
	operationObserver := newLogWriterLeaseMetricsOn(metrics, "operation")
	operationObserver.ObserveLeaseRenewFailure()
	operationObserver.ObserveLeaseLost()

	auditRevive := newLogWriterLeaseReviveMetricsOn(metrics, "audit")
	auditRevive("success")
	auditRevive("error")
	auditRevive("error")

	operationPersist := newOperationLogPersistFailureObserverOn(metrics)
	operationPersist("error")
	operationPersist("panic")

	// F3 持久化失败经既有持久化耗时观察者路径进入同一计数点；ok 不计。
	metrics.recordAuditLogPersistDuration("error", 0.1)
	metrics.recordAuditLogPersistDuration("panic", 0.2)
	metrics.recordAuditLogPersistDuration("ok", 0.05)

	render := metrics.gatherText()
	for _, want := range []string{
		`juhe_ai_log_writer_lease_renew_failures_total{service="juhe-ai",stream="audit"} 2`,
		`juhe_ai_log_writer_lease_renew_failures_total{service="juhe-ai",stream="operation"} 1`,
		`juhe_ai_log_writer_lease_lost_total{service="juhe-ai",stream="audit"} 1`,
		`juhe_ai_log_writer_lease_lost_total{service="juhe-ai",stream="operation"} 1`,
		`juhe_ai_log_writer_lease_revives_total{result="error",service="juhe-ai",stream="audit"} 2`,
		`juhe_ai_log_writer_lease_revives_total{result="success",service="juhe-ai",stream="audit"} 1`,
		`juhe_ai_log_writer_persist_failures_total{result="error",service="juhe-ai",stream="audit"} 1`,
		`juhe_ai_log_writer_persist_failures_total{result="panic",service="juhe-ai",stream="audit"} 1`,
		`juhe_ai_log_writer_persist_failures_total{result="error",service="juhe-ai",stream="operation"} 1`,
		`juhe_ai_log_writer_persist_failures_total{result="panic",service="juhe-ai",stream="operation"} 1`,
	} {
		if metricLine(render, want) == "" {
			t.Fatalf("计数断言失败，缺失: %q\n%s", want, render)
		}
	}
}

// TestLogWriterLeaseValidGaugeReadAtScrapeTime 覆盖抓取时计算：probe 访问器
// 每次抓取调用，lease_valid 随持有状态变化，renew_age 随上次成功时刻增长；
// 后续注入只换访问器（注册恒一次）。
func TestLogWriterLeaseValidGaugeReadAtScrapeTime(t *testing.T) {
	metrics := newPrometheusMetrics()
	held := true
	renewedAt := time.Now().Add(-5 * time.Second)
	metrics.setLogWriterLeaseProbe("audit", func() bool { return held }, func() time.Time { return renewedAt })

	render := metrics.gatherText()
	if metricLine(render, `juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="audit"} 1`) == "" {
		t.Fatalf("持有态 lease_valid 必须为 1:\n%s", render)
	}
	if age := scrapeMetricValue(render, "juhe_ai_log_writer_lease_renew_age_seconds"); age < 4 || age > 6 {
		t.Fatalf("renew_age 必须为距上次成功续租的秒数（≈5）: got %v\n%s", age, render)
	}

	held = false
	renewedAt = time.Now().Add(-90 * time.Second)
	render = metrics.gatherText()
	if metricLine(render, `juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="audit"} 0`) == "" {
		t.Fatalf("失租态 lease_valid 必须为 0:\n%s", render)
	}
	if age := scrapeMetricValue(render, "juhe_ai_log_writer_lease_renew_age_seconds"); age < 89 || age > 91 {
		t.Fatalf("失租后 renew_age 必须继续增长（≈90）: got %v\n%s", age, render)
	}

	// 换访问器只影响取值，不影响注册（client_golang 重复注册会 panic）。
	metrics.setLogWriterLeaseProbe("audit", func() bool { return true }, func() time.Time { return time.Now() })
	render = metrics.gatherText()
	if metricLine(render, `juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="audit"} 1`) == "" {
		t.Fatalf("换访问器后 lease_valid 必须读到新值:\n%s", render)
	}
}

// TestLogWriterLeaseProbeRegistrationIsCopyOnWrite 注入新流不得原地修改已
// 发布的访问器表：抓取协程可能正在遍历旧快照，map 并发读写是运行时致命
// 错误（recover 不住）。
func TestLogWriterLeaseProbeRegistrationIsCopyOnWrite(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.setLogWriterLeaseProbe("audit", func() bool { return true }, func() time.Time { return time.Now() })
	published := metrics.logWriterLeaseProbeSlot.Load()
	metrics.setLogWriterLeaseProbe("operation", func() bool { return true }, func() time.Time { return time.Now() })
	if _, mutated := (*published)["operation"]; mutated {
		t.Fatal("二次注入不得修改已发布的访问器表")
	}
	current := metrics.logWriterLeaseProbeSlot.Load()
	if current == published || len(*current) != 2 {
		t.Fatalf("二次注入后必须发布包含两条流的新快照: %v", current)
	}
}

// TestLogWriterLeaseProbeAbsentWithoutWiring 覆盖 F4 关闭态契约：probe 未
// 注入的流不出 lease_valid / renew_age 序列（不造零值假序列）。
func TestLogWriterLeaseProbeAbsentWithoutWiring(t *testing.T) {
	metrics := newPrometheusMetrics()
	metrics.setLogWriterLeaseProbe("audit", func() bool { return true }, func() time.Time { return time.Now() })

	render := metrics.gatherText()
	if strings.Contains(render, `stream="operation"`) {
		t.Fatalf("F4 关闭态不得出现 operation 流序列:\n%s", render)
	}
	if metricLine(render, `juhe_ai_log_writer_lease_valid{service="juhe-ai",stream="audit"} 1`) == "" {
		t.Fatalf("audit 流 probe 注入后必须暴露:\n%s", render)
	}
}

// scrapeMetricValue 从渲染文本中取无前缀匹配的族最后一个样本值（单序列族
// 专用；解析失败返回 -1，让断言以清晰的差值失败）。
func scrapeMetricValue(render, family string) float64 {
	for _, line := range strings.Split(render, "\n") {
		if strings.HasPrefix(line, family) {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if parsed, err := strconv.ParseFloat(fields[len(fields)-1], 64); err == nil {
				return parsed
			}
		}
	}
	return -1
}
